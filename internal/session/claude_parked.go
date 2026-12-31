package session

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

// A Claude conversation can be parked: the pane's interactive Claude hands it
// to a background job ("bg" worker) and the conversation carries on there,
// under a new session id and transcript file, while the pane shows it. The
// pane's own record in <config dir>/sessions/<pid>.json then names the job
// (parkedJobId) and the worker's record names the same job (jobId) with the
// conversation's live session id. The worker's hooks are dropped (#2683), so
// nothing else tells agent-deck the id moved; without this the phone kept
// reading the pre-park transcript.

// maxParkedRecords bounds the sessions dir scan.
const maxParkedRecords = 512

type claudeParkRecord struct {
	PID         int    `json:"pid"`
	Kind        string `json:"kind"`
	SessionID   string `json:"sessionId"`
	Tmux        string `json:"tmux"`
	ParkedJobID string `json:"parkedJobId"`
	JobID       string `json:"jobId"`
}

// parkedClaudeSessionID returns the session id of the conversation the
// interactive Claude in tmux session tmuxName has parked in a live background
// job, or "" when it has none. Only the pane's own record can name the job,
// so a worker started from another pane is never credited.
func parkedClaudeSessionID(configDirs []string, tmuxName string) string {
	if tmuxName == "" {
		return ""
	}
	for _, dir := range configDirs {
		if dir == "" {
			continue
		}
		recs := readParkRecords(filepath.Join(dir, "sessions"))
		var job string
		for _, r := range recs {
			if r.Kind == "interactive" && r.ParkedJobID != "" && strings.HasPrefix(r.Tmux, tmuxName+":") && parkedPIDAlive(r.PID) {
				job = r.ParkedJobID
				break
			}
		}
		if job == "" {
			continue
		}
		for _, r := range recs {
			if r.Kind == "bg" && r.JobID == job && validParkedSessionID(r.SessionID) && parkedPIDAlive(r.PID) {
				return r.SessionID
			}
		}
	}
	return ""
}

func readParkRecords(dir string) []claudeParkRecord {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []claudeParkRecord
	for n, e := range entries {
		if n >= maxParkedRecords {
			break
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		data, err := ReadHookMarker(filepath.Join(dir, e.Name()), 64<<10)
		if err != nil {
			continue
		}
		var r claudeParkRecord
		if json.Unmarshal(data, &r) != nil {
			continue
		}
		out = append(out, r)
	}
	return out
}

// parkedPIDAliveFn is a test seam.
var parkedPIDAliveFn = func(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || err == syscall.EPERM
}

func parkedPIDAlive(pid int) bool { return parkedPIDAliveFn(pid) }

func validParkedSessionID(id string) bool {
	if id == "" || len(id) > 128 {
		return false
	}
	for _, r := range id {
		if !(r == '-' || r >= '0' && r <= '9' || r >= 'a' && r <= 'f' || r >= 'A' && r <= 'F') {
			return false
		}
	}
	return true
}
