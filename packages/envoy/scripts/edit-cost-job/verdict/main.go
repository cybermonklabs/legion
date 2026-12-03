// Command verdict judges what the edit-cost Job's runs left behind (scripts/edit-cost-job/job.sh,
// dispatch://INFRA-7453's plan, section 10). No server code reads it, and it reads nothing of the
// server: its inputs are the files the Job writes.
//
//	verdict outcomes --mode <baseline|acceptance> --out <dir> --base-dir <dir> --head-dir <dir>
//	verdict bench --mode <baseline|acceptance> --out <dir>
//	verdict replay-compare <base.jsonl> <head.jsonl>
//
// outcomes reads each tree's `go test -json` files and holds every test the plan's section 9 names
// to the outcome its table expects in that tree and that mode. bench reads the benchmark lines out
// of the same files, takes each row's median over its six runs, prints them, and at the head of an
// acceptance run holds the rows R1 bounds to those bounds. replay-compare checks each replay file's
// digests, renames the ids the edits' generator minted, and compares the two files column by
// column.
//
// --out names the directory the Job wrote, which holds runs.jsonl, one JSON object per command the
// Job ran (runRecord), and the `go test -json` file each of them names. --base-dir and --head-dir
// name each tree's packages/envoy directory, which the outcome mode reads to check that every name
// of every anchored -run alternation is a test or a benchmark of the package the command runs.
//
// Each mode prints its table and exits 0 where it found nothing wrong, and exits 1 naming what it
// found where it did. An argument it cannot read exits 2.
package main

import (
	"errors"
	"flag"
	"fmt"
	"os"
)

// usage is the whole command's, since a mode's own flag set prints its flags.
const usage = `usage:
  verdict outcomes --mode <baseline|acceptance> --out <dir> --base-dir <dir> --head-dir <dir>
  verdict bench --mode <baseline|acceptance> --out <dir>
  verdict replay-compare <base.jsonl> <head.jsonl>
`

func main() {
	if len(os.Args) < 2 {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(2)
	}
	mode := os.Args[1]
	var err error
	switch mode {
	case "outcomes":
		err = outcomesMain(os.Args[2:])
	case "bench":
		err = benchMain(os.Args[2:])
	case "replay-compare":
		err = replayCompareMain(os.Args[2:])
	case "-h", "--help", "help":
		fmt.Print(usage)
		return
	default:
		fmt.Fprintf(os.Stderr, "verdict: %s is no mode of this command\n%s", mode, usage)
		os.Exit(2)
	}
	if err == nil {
		return
	}
	fmt.Fprintf(os.Stderr, "verdict %s: %v\n", mode, err)
	if errors.Is(err, errUsage) {
		os.Exit(2)
	}
	os.Exit(1)
}

// errUsage marks an argument the command could not read, which exits 2, from a judgment it made,
// which exits 1.
var errUsage = errors.New("usage")

// flagsOf parses args for one mode, turning a usage error into errUsage.
func flagsOf(name string, args []string, bind func(*flag.FlagSet)) (*flag.FlagSet, error) {
	set := flag.NewFlagSet("verdict "+name, flag.ContinueOnError)
	bind(set)
	if err := set.Parse(args); err != nil {
		return nil, fmt.Errorf("%w: %w", errUsage, err)
	}
	return set, nil
}
