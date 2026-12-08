// Command ci-jobs preserves and scrubs the inputs used to measure CI jobs.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"

	"github.com/sjawhar/envoy/loadtest/cijobs"
)

const usage = "usage: ci-jobs <population|census|collect|upload|next-at|sweep-readings|summarize|verify|projection|reread|scrub> [flags]"

func main() { os.Exit(run(os.Args[1:], os.Stderr)) }
func run(args []string, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprintln(stderr, usage)
		return 0
	case "population", "census", "collect", "upload", "next-at", "reread":
		return collectionCommand(args, os.Stdout, stderr)
	case "sweep-readings":
		return sweepCommand(args, os.Stdout, stderr)
	case "summarize":
		return summarizeCommand(args, os.Stdout, stderr)
	case "verify":
		return verifyCommand(args, os.Stdout, stderr)
	case "projection":
		return projectionCommand(args, os.Stdout, stderr)
	case "scrub":
		flags := flag.NewFlagSet("scrub", flag.ContinueOnError)
		flags.SetOutput(stderr)
		kind := flags.String("kind", "", "fixture kind")
		input := flags.String("in", "", "input file")
		output := flags.String("out", "", "scrubbed output file")
		if e := flags.Parse(args[1:]); e != nil {
			if e == flag.ErrHelp {
				return 0
			}
			return 2
		}
		if *kind == "" || *input == "" || *output == "" || flags.NArg() != 0 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		raw, e := os.ReadFile(*input)
		if e != nil {
			fmt.Fprintln(stderr, e)
			return 1
		}
		scrubbed, e := cijobs.Scrub(*kind, raw)
		if e != nil {
			fmt.Fprintln(stderr, e)
			return 1
		}
		if e := os.WriteFile(*output, scrubbed, 0600); e != nil {
			fmt.Fprintln(stderr, e)
			return 1
		}
		return 0
	default:
		fmt.Fprintf(stderr, "unknown command %q\n%s\n", args[0], usage)
		return 2
	}
}
