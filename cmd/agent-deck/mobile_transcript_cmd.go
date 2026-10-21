package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/asheshgoplani/agent-deck/internal/web"
)

// handleMobileTranscript prints one of this machine's conversations as JSON, in
// the shape the phone client reads.
//
// A controller runs this over SSH when the phone opens a conversation that
// lives on another machine. The transcript is rendered here, by the machine
// that owns the file, so the controller never needs a copy of it or of the
// rules for finding it.
//
// Read-only, and it needs no TUI or web server running.
func handleMobileTranscript(profile string, args []string) {
	fs := flag.NewFlagSet("mobile-transcript", flag.ContinueOnError)
	after := fs.Int("after", 0, "Only return turns after this index (0 = the whole conversation)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck mobile-transcript <session-id> [--after N]")
		fmt.Println()
		fmt.Println("Print one session's conversation in the shape the phone client reads.")
		fmt.Println("--after returns only the turns past an index the caller already has,")
		fmt.Println("which is how a live conversation is followed without refetching it.")
	}

	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(1)
	}
	id := fs.Arg(0)
	if id == "" {
		fs.Usage()
		exitCLI(2)
	}

	out, err := web.BuildMobileTranscriptJSON(profile, id, *after)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	fmt.Println(string(out))
}
