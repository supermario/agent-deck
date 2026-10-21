package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/asheshgoplani/agent-deck/internal/web"
)

// handleMobileSessions prints this machine's mobile session rows as JSON.
//
// A controller runs this over SSH so the phone can list every machine's
// sessions, not just the one the mobile backend happens to run on. It emits the
// same rows the /api/mobile/sessions endpoint would serve for this machine, so
// idle seconds, cache TTL, needs-input and priority are computed here, against
// this machine's transcripts and hook state, rather than guessed by the
// controller from a session list.
//
// Read-only, and it needs no TUI or web server running.
func handleMobileSessions(profile string, args []string) {
	fs := flag.NewFlagSet("mobile-sessions", flag.ContinueOnError)
	jsonOutput := fs.Bool("json", true, "Output as JSON (the only supported format)")

	fs.Usage = func() {
		fmt.Println("Usage: agent-deck mobile-sessions [--json]")
		fmt.Println()
		fmt.Println("Print this machine's sessions in the shape the phone client reads,")
		fmt.Println("including idle seconds, cache TTL, needs-input and priority.")
		fmt.Println()
		fmt.Println("Intended for a controller serving a phone the whole fleet:")
		fmt.Println("  agent-deck remote add work mario@workbox")
		fmt.Println("  # the mobile backend then runs this over SSH every few seconds")
	}

	if err := parseCLIFlags(fs, args); err != nil {
		exitCLI(1)
	}
	_ = jsonOutput

	out, err := web.BuildMobileSessionsJSON(profile)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Error: %v\n", err)
		exitCLI(1)
	}
	fmt.Println(string(out))
}
