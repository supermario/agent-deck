package session

import "bytes"

// Fork: a remote attach names its host in the terminal title.
//
// The remote's tmux sets the outer terminal title the same way a local one
// does ("[project] name"), so once a remote session is open the title reads
// exactly like a local session with that name. remoteTitleHost rewrites the
// title sequences (OSC 0, 1 and 2) in the attach output so that title reads
// "<remote>: [project] name". Local attaches never pass through here.

// remoteTitleHost inserts prefix at the start of every non-empty title the
// remote sets. It is fed the output stream in arbitrary chunks, so a title
// introducer split across writes is held back until it is complete.
type remoteTitleHost struct {
	prefix []byte
	// held is the start of a possible title sequence not yet written: ESC,
	// ESC ], ESC ] Ps or ESC ] Ps ; (at most four bytes).
	held []byte
}

func newRemoteTitleHost(remote string) *remoteTitleHost {
	clean := stripControls(remote)
	if clean == "" {
		return nil
	}
	return &remoteTitleHost{prefix: []byte(clean + ": ")}
}

// rewrite returns p with the host inserted into each title it sets. Bytes
// that may start a title sequence are kept for the next call.
func (t *remoteTitleHost) rewrite(p []byte) []byte {
	if len(t.held) == 0 && bytes.IndexByte(p, 0x1b) < 0 {
		return p
	}
	out := make([]byte, 0, len(p)+len(t.held)+len(t.prefix))
	for _, b := range p {
		switch len(t.held) {
		case 0:
			if b == 0x1b {
				t.held = append(t.held, b)
				continue
			}
			out = append(out, b)
			continue
		case 1: // ESC
			if b == ']' {
				t.held = append(t.held, b)
				continue
			}
		case 2: // ESC ]
			if b == '0' || b == '1' || b == '2' {
				t.held = append(t.held, b)
				continue
			}
		case 3: // ESC ] Ps
			if b == ';' {
				t.held = append(t.held, b)
				continue
			}
		case 4: // ESC ] Ps ; then the first byte of the title
			out = append(out, t.held...)
			t.held = t.held[:0]
			if b != 0x07 && b != 0x1b {
				out = append(out, t.prefix...)
			}
			if b == 0x1b {
				// The terminator (ESC \) of an empty title.
				t.held = append(t.held, b)
				continue
			}
			out = append(out, b)
			continue
		}
		// Not a title sequence: write what was held and look at b afresh.
		out = append(out, t.held...)
		t.held = t.held[:0]
		if b == 0x1b {
			t.held = append(t.held, b)
			continue
		}
		out = append(out, b)
	}
	return out
}
