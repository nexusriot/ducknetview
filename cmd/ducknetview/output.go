package main

import (
	"fmt"
	"os"
)

// stdout is where every non-interactive mode writes its result. fmt.Print and
// friends discard the error, so `ducknetview --json > snapshot.json` on a full
// disk left a truncated file, said nothing, and exited 0 — a script had no way
// to know the snapshot it was about to diff or archive was incomplete. A write
// that fails ends the run with the reason and status 2.
//
// A closed pipe (`| head -1`) is not reported here: Go ends the process with
// SIGPIPE before a write can return, which is what a shell user expects.
//
// The daemon's event echo does not go through this. A daemon outlives its
// stdout, and losing the journal must not stop it watching.
var stdout = stdoutWriter{}

type stdoutWriter struct{}

func (stdoutWriter) Write(p []byte) (int, error) {
	n, err := os.Stdout.Write(p)
	if err != nil {
		fmt.Fprintf(os.Stderr, "ducknetview: writing output: %v\n", err)
		os.Exit(exitUsage)
	}
	return n, err
}
