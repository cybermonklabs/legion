// Command verdict judges the files the edit-cost Job writes (scripts/edit-cost-job/job.sh).
// No server code reads it, and it reads no server state.
//
//	verdict outcomes --mode <baseline|acceptance> --out <dir> --base-dir <dir> --head-dir <dir>
//	verdict bench --mode <baseline|acceptance> --out <dir>
//	verdict bench-rows
//	verdict replay-compare <base.jsonl | base directory> <head.jsonl | head directory>
//	verdict equality-compare --base-source <R> --head-source <candidate> <inputs.jsonl> <base.jsonl> <head.jsonl>
//	verdict linear --head <head.txt> [--base <base.txt>]
//
// outcomes reads each tree's `go test -json` files and holds every test its table (table.go)
// names to the outcome the table expects in that tree and that mode. bench reads the benchmark
// lines out of the same files, takes each row's median over its runs (six at the head, one in
// another tree), and prints them, each tree's bounded rows less the rows their bounds subtract (the
// cold differences), and each tree's later passes, the passes an edit leaves for later run to their
// end. At the head of an acceptance run it holds the bounded rows to their allocation bounds,
// refusing a figure below zero, and requires every later pass. A run job.sh marks as a
// diagnostic, the whole benchmark in one process, is printed apart and held to no bound.
// bench-rows prints the rows the bounds read and the later passes' rows, one "<benchmark> <row>"
// line each, which job.sh runs each in a process of its own. replay-compare checks each replay
// file's digests, renames the ids the edits' generator minted, and compares the two trees' rows
// column by column; a directory is read as the union of its .jsonl files in name order. linear
// reads the scattered-replacement benchmarks' text output and holds each series to
// the linear-walk bound by its medians' confidence intervals (linear.go).
// equality-compare holds each frozen case to both trees' complete semantic output, without
// renaming identifiers or counting the measured whole-production reference as incremental parity.
//
// --out names the directory the Job wrote, which holds runs.jsonl, one JSON object per command the
// Job ran (runRecord), and the `go test -json` file each of them names. --base-dir and --head-dir
// name each tree's packages/envoy directory, which the outcome mode reads to check that every name
// of every anchored -run alternation is a test or a benchmark of the package the command runs.
// Where --out also holds missing-at-base.txt, outcomes names each explicitly absent observation
// without counting a parity pass. Required two-tree tests and corpus reads must remain executable;
// the runner supplies compatibility-only corpus helpers when the base needs them.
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
  verdict bench-rows
  verdict replay-compare <base.jsonl | base directory> <head.jsonl | head directory>
  verdict equality-compare --base-source <R> --head-source <candidate> <inputs.jsonl> <base.jsonl> <head.jsonl>
  verdict linear --head <head.txt> [--base <base.txt>]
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
	case "bench-rows":
		err = benchRowsMain(os.Args[2:])
	case "replay-compare":
		err = replayCompareMain(os.Args[2:])
	case "equality-compare":
		err = equalityCompareMain(os.Args[2:])
	case "linear":
		err = linearMain(os.Args[2:])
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
