package tmux

// MarkStatusCaptureDue makes the next status check capture the pane even if
// window_activity has not moved, as a send does. Fork: the web service keeps
// its loaded sessions between snapshot builds, so a Session can outlive the
// evidence it last judged; a new pane title or foreground command (neither
// moves window_activity) must still reach a capture.
func (s *Session) MarkStatusCaptureDue() {
	s.invalidateAfterSend()
}
