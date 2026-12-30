package web

// Voice-summary endpoints for the BentoLife app's per-session "Voice mode".
//
//   GET /api/mobile/session/{id}/voice
//       Extract the session's last assistant turn, hand it to the local voice
//       server (OpenAI summary → OmniVoice TTS), and return {summary, audioFile}.
//   POST /api/mobile/session/{id}/voice/say  {text}
//       Speak the given text verbatim (no summary step) and return its audio
//       file. This is what narrates a working session line by line: the agent's
//       own status updates are already short, and summarizing each one would
//       both reword it and add a round trip per line.
//   GET /api/mobile/session/{id}/voice/audio?f=<key>.wav
//       Proxy the generated wav from the voice server to the phone.
//
// agent-deck is the phone's tailscale gateway and the transcript authority; the
// voice server (engines/omnivoice/voice_server.py) is localhost-only and does
// the summary + TTS. The phone reaches the audio only through this proxy.

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// voiceServerBase is the local voice_server.py (summary + OmniVoice TTS).
const voiceServerBase = "http://127.0.0.1:8123"

// Summary + TTS for a fresh turn can take tens of seconds (model generation);
// give the round-trip generous headroom. Cached repeats return immediately.
var voiceHTTPClient = &http.Client{Timeout: 180 * time.Second}

// voiceFileRe guards the proxied filename against path traversal: the voice
// server names files <16-hex>.wav / .m4a.
var voiceFileRe = regexp.MustCompile(`^[A-Za-z0-9_-]+\.(wav|m4a)$`)

// ---- GET /api/mobile/session/{id}/voice ----

func (s *Server) handleMobileVoice(w http.ResponseWriter, r *http.Request) {
	if handledPreflight(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeMobileError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	id := r.PathValue("id")
	inst, err := s.loadMobileInstanceView(id)
	if err != nil {
		writeMobileError(w, http.StatusInternalServerError, "failed to load session")
		return
	}
	if inst == nil {
		writeMobileError(w, http.StatusNotFound, "session not found")
		return
	}
	inst.RefreshLiveSessionIDs()

	path := inst.GetTranscriptPathForInstance()
	if path == "" {
		writeMobileError(w, http.StatusNotFound, "no transcript for this session")
		return
	}
	text := lastAssistantText(cachedTranscriptTurns(path, inst.Tool))
	if strings.TrimSpace(text) == "" {
		writeMobileError(w, http.StatusNotFound, "no assistant turn to read yet")
		return
	}

	gen, err := requestVoiceGeneration(text)
	if err != nil {
		writeMobileError(w, http.StatusBadGateway, err.Error())
		return
	}
	// Cache it so a later /voice/latest (or the same turn via push) reuses it.
	storeVoiceLatest(id, gen.Summary, gen.AudioFile, voiceTurnKey(inst.ClaudeSessionID, text))

	writeJSON(w, http.StatusOK, map[string]any{
		"summary":   gen.Summary,
		"voice":     gen.Voice,
		"duration":  gen.Duration,
		"audioFile": gen.AudioFile,
	})
}

// ---- GET /api/mobile/session/{id}/voice/latest ----
//
// Returns the already-generated summary+audio for the session's CURRENT last
// turn, if one is cached (from the turn-end watcher or a prior read) - no fresh
// generation. The phone calls this on opening a session to preload the audio.

func (s *Server) handleMobileVoiceLatest(w http.ResponseWriter, r *http.Request) {
	if handledPreflight(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeMobileError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	id := r.PathValue("id")
	inst, err := s.loadMobileInstanceView(id)
	if err != nil {
		writeMobileError(w, http.StatusInternalServerError, "failed to load session")
		return
	}
	if inst == nil {
		writeMobileError(w, http.StatusNotFound, "session not found")
		return
	}
	inst.RefreshLiveSessionIDs()

	unavailable := func() {
		writeJSON(w, http.StatusOK, map[string]any{"available": false})
	}

	path := inst.GetTranscriptPathForInstance()
	if path == "" {
		unavailable()
		return
	}
	text := lastAssistantText(cachedTranscriptTurns(path, inst.Tool))
	if strings.TrimSpace(text) == "" {
		unavailable()
		return
	}
	entry, ok := getVoiceLatest(id)
	if !ok || entry.TurnKey != voiceTurnKey(inst.ClaudeSessionID, text) {
		// Nothing cached, or it's for a superseded turn.
		unavailable()
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"available": true,
		"summary":   entry.Summary,
		"audioFile": entry.AudioFile,
	})
}

// voiceGenResult is what the voice server returns for one summary+TTS request.
type voiceGenResult struct {
	Summary   string
	AudioFile string // bare "<key>.wav"; the phone/watcher build the audio URL
	Duration  float64
	Voice     string
}

// requestVoiceGeneration asks the local voice server to summarise text (OpenAI)
// and synthesise it (OmniVoice), returning the summary + generated wav filename.
// Shared by the on-demand endpoint and the turn-end watcher.
func requestVoiceGeneration(text string) (*voiceGenResult, error) {
	reqBody, _ := json.Marshal(map[string]string{"text": text})
	resp, err := voiceHTTPClient.Post(voiceServerBase+"/api/session-voice", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("voice server unavailable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("voice server error: %s", strings.TrimSpace(string(body)))
	}
	var vr struct {
		Summary  string  `json:"summary"`
		URL      string  `json:"url"` // /generated/<key>.wav
		Duration float64 `json:"duration"`
		Voice    string  `json:"voice"`
	}
	if json.Unmarshal(body, &vr) != nil || vr.URL == "" {
		return nil, fmt.Errorf("bad voice server response")
	}
	file := vr.URL
	if i := strings.LastIndex(file, "/"); i >= 0 {
		file = file[i+1:]
	}
	return &voiceGenResult{Summary: vr.Summary, AudioFile: file, Duration: vr.Duration, Voice: vr.Voice}, nil
}

// ---- POST /api/mobile/session/{id}/voice/say ----

// narrateVerbatimMax is the longest line on-the-go narration reads out as
// written. Past it (in practice a turn's final reply, not a status line) the
// text is a wall to sit through by ear, so it is summarised instead, by the
// same summary path the Voice button uses, which comes back well inside this.
const narrateVerbatimMax = 1000

func (s *Server) handleMobileVoiceSay(w http.ResponseWriter, r *http.Request) {
	if handledPreflight(w, r) {
		return
	}
	if r.Method != http.MethodPost {
		writeMobileError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	var req struct {
		Text string `json:"text"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeMobileError(w, http.StatusBadRequest, "invalid body")
		return
	}
	if strings.TrimSpace(req.Text) == "" {
		writeMobileError(w, http.StatusBadRequest, "no text to speak")
		return
	}

	summarized := utf8.RuneCountInString(strings.TrimSpace(req.Text)) > narrateVerbatimMax
	var gen *voiceGenResult
	var err error
	if summarized {
		gen, err = requestVoiceGeneration(req.Text)
	} else {
		gen, err = requestVoiceSpeech(req.Text)
	}
	if err != nil {
		writeMobileError(w, http.StatusBadGateway, err.Error())
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"audioFile":  gen.AudioFile,
		"duration":   gen.Duration,
		"summarized": summarized,
	})
}

// requestVoiceSpeech reads text out as written, skipping the summary model.
func requestVoiceSpeech(text string) (*voiceGenResult, error) {
	reqBody, _ := json.Marshal(map[string]string{"text": text})
	resp, err := voiceHTTPClient.Post(voiceServerBase+"/api/speak", "application/json", bytes.NewReader(reqBody))
	if err != nil {
		return nil, fmt.Errorf("voice server unavailable: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("voice server error: %s", strings.TrimSpace(string(body)))
	}
	var vr struct {
		Text     string  `json:"text"`
		URL      string  `json:"url"`
		Duration float64 `json:"duration"`
		Voice    string  `json:"voice"`
	}
	if json.Unmarshal(body, &vr) != nil || vr.URL == "" {
		return nil, fmt.Errorf("bad voice server response")
	}
	file := vr.URL
	if i := strings.LastIndex(file, "/"); i >= 0 {
		file = file[i+1:]
	}
	return &voiceGenResult{Summary: vr.Text, AudioFile: file, Duration: vr.Duration, Voice: vr.Voice}, nil
}

// ---- GET /api/mobile/session/{id}/voice/audio?f=<key>.wav ----

func (s *Server) handleMobileVoiceAudio(w http.ResponseWriter, r *http.Request) {
	if handledPreflight(w, r) {
		return
	}
	if r.Method != http.MethodGet {
		writeMobileError(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	f := r.URL.Query().Get("f")
	if !voiceFileRe.MatchString(f) {
		writeMobileError(w, http.StatusBadRequest, "invalid file")
		return
	}

	// #nosec G704 -- fixed loopback voice server; f matched voiceFileRe above.
	resp, err := voiceHTTPClient.Get(voiceServerBase + "/generated/" + f)
	if err != nil {
		writeMobileError(w, http.StatusBadGateway, "voice server unavailable")
		return
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		writeMobileError(w, http.StatusNotFound, "audio not found")
		return
	}

	ctype := "audio/wav"
	if strings.HasSuffix(f, ".m4a") {
		ctype = "audio/mp4"
	}
	w.Header().Set("Content-Type", ctype)
	w.Header().Set("Access-Control-Allow-Origin", "*")
	w.Header().Set("Accept-Ranges", "bytes")
	if cl := resp.Header.Get("Content-Length"); cl != "" {
		w.Header().Set("Content-Length", cl)
	}
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, resp.Body)
}

// lastAssistantText returns the text of the most recent non-empty assistant
// turn, i.e. the end-of-turn content to summarize.
func lastAssistantText(turns []mobileTurn) string {
	for i := len(turns) - 1; i >= 0; i-- {
		if turns[i].Role == "assistant" && strings.TrimSpace(turns[i].Text) != "" {
			return turns[i].Text
		}
	}
	return ""
}
