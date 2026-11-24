package web

import (
	"bytes"
	"io"
	"os"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The voice watcher only needs a session's latest assistant text, and
// transcripts run to hundreds of MB. Reading from the end keeps the cost tied
// to the size of the last few records, not the whole conversation, and keeps
// nothing in memory between ticks.
const (
	tailFirstWindow = 256 << 10
	tailMaxWindow   = 32 << 20
)

// lastAssistantTextTail is lastAssistantText(cachedTranscriptTurns(path, tool))
// without parsing or caching the whole file: it reads a window from the end,
// walks its complete lines backwards and stops at the first assistant turn
// with text. A window holding no such turn doubles, up to tailMaxWindow.
func lastAssistantTextTail(path, tool string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return ""
	}
	size := fi.Size()
	codex := session.IsCodexCompatible(tool)

	for window := int64(tailFirstWindow); ; window *= 2 {
		if window > size {
			window = size
		}
		start := size - window
		buf := make([]byte, window)
		n, err := f.ReadAt(buf, start)
		if err != nil && err != io.EOF {
			return ""
		}
		buf = buf[:n]

		// Only complete lines: drop a record still being written at the end,
		// and the cut-off record at the front of a window mid-file.
		body := buf
		if end := bytes.LastIndexByte(body, '\n'); end >= 0 {
			body = body[:end+1]
		} else {
			body = nil
		}
		if start > 0 && len(body) > 0 {
			body = body[bytes.IndexByte(body, '\n')+1:]
		}

		for len(body) > 0 {
			j := bytes.LastIndexByte(body[:len(body)-1], '\n')
			line := body[j+1:]
			body = body[:j+1]
			if turn, ok := parseTurnLineKind(line, codex); ok &&
				turn.Role == "assistant" && strings.TrimSpace(turn.Text) != "" {
				return turn.Text
			}
		}

		if start == 0 || window >= tailMaxWindow {
			return ""
		}
	}
}
