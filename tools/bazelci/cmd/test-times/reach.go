package main

import (
	"flag"
	"fmt"
	"io"
	"slices"
)

func runReach(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("test-times reach", flag.ContinueOnError)
	flags.SetOutput(stderr)
	labelsFile := flags.String("labels", "", "test labels, one a line, as bazel query --output=label writes them")
	timesFile := flags.String("times", "", "the test-times table, .github/ci/test-times.json")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() != 0 || *labelsFile == "" || *timesFile == "" {
		fmt.Fprint(stderr, "test-times reach: requires --labels and --times\n"+usage)
		return 2
	}
	labelsPath, timesPath := fromWorkingDirectory(*labelsFile), fromWorkingDirectory(*timesFile)
	labels, err := readLabels(labelsPath)
	if err != nil {
		fmt.Fprintln(stderr, "test-times reach:", err)
		return 2
	}
	// No label is no count: a query that loaded too little reaches no target, and 0 would read as a
	// change that reruns nothing.
	if len(labels) == 0 {
		fmt.Fprintf(stdout, "UNKNOWN: no labels read from %s\n", labelsPath)
		return 2
	}
	t, err := readTable(timesPath)
	if err != nil {
		fmt.Fprintln(stderr, "test-times reach:", err)
		return 2
	}
	var seconds float64
	var unmeasured []string
	for label := range labels {
		if r := t.Targets[label]; r != nil {
			seconds += r.UncachedSeconds
		} else {
			unmeasured = append(unmeasured, label)
		}
	}
	slices.Sort(unmeasured)
	fmt.Fprintf(stdout, "targets=%d measured=%d seconds=%.1f\n", len(labels), len(labels)-len(unmeasured), seconds)
	for _, label := range unmeasured {
		fmt.Fprintf(stdout, "UNMEASURED %s\n", label)
	}
	return 0
}
