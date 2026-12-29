// Command verdict compares the semantic output of two document edit replays.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
)

const usage = "usage: verdict replay-compare [--allow-equal-breaks] <base.jsonl> <head.jsonl>\n"

var errUsage = errors.New("usage")

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 1 && (args[0] == "-h" || args[0] == "--help" || args[0] == "help") {
		fmt.Fprint(stdout, usage)
		return 0
	}
	if len(args) == 0 || args[0] != "replay-compare" {
		fmt.Fprint(stderr, usage)
		return 2
	}
	err := replayCompareMain(stdout, stderr, args[1:])
	if err == nil {
		return 0
	}
	fmt.Fprintf(stderr, "verdict replay-compare: %v\n", err)
	if errors.Is(err, errUsage) {
		return 2
	}
	return 1
}
