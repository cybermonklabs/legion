// Command stallcontrols runs the stall-notice model's daemon conformance negative controls in
// private copies of the repository, never the checkout (tests/models/stall-notice/README.md).
//
// Set LEGION_TEST_PG_DSN and put the pinned Quint on PATH, then run, from the repository:
//
//	go -C tools run ./stallcontrols CONTROL --output NEW_DIRECTORY [--test REPLAY]
//
// A caught control needs a failing named test and a numbered model state. A build error, missing
// prerequisite, timeout or passing mutant fails this command instead of counting as a caught
// fault. The output directory keeps commands, heads, logs and verdicts.
//
// old-main copies the literal historical tree; current replay APIs can be absent there, which is
// NORESULT, never a caught rule. old-policy instead restores that commit's conflict and base-read
// rules on the current storage/API and runs all three replays. The other controls each plant one
// fault and run the replay that reads it: the engine's for a workflow rule, the delivery's for the
// outbox.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
)

func main() {
	os.Exit(execute(os.Args[1:], os.Stdout, os.Stderr))
}

func execute(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("stallcontrols", flag.ContinueOnError)
	flags.SetOutput(stderr)
	output := flags.String("output", "", "new directory for preserved logs and verdicts")
	test := flags.String("test", "", "run one replay; old-main and old-policy default to all three")
	usage := func(reason string) int {
		fmt.Fprintf(stderr, "usage: stallcontrols {%s} --output NEW_DIRECTORY [--test REPLAY]\nstallcontrols: %s\n",
			strings.Join(controls, ","), reason)
		return 2
	}
	control, rest := "", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		control, rest = args[0], args[1:]
	}
	if err := flags.Parse(rest); err != nil {
		return 2
	}
	if control == "" && flags.NArg() == 1 {
		control = flags.Arg(0)
	} else if flags.NArg() > 0 {
		return usage("unexpected arguments " + strings.Join(flags.Args(), " "))
	}
	if !slices.Contains(controls, control) {
		return usage(fmt.Sprintf("control %q is not one of %s", control, strings.Join(controls, ", ")))
	}
	if *output == "" {
		return usage("--output is required")
	}
	if *test != "" && !slices.ContainsFunc(replays, func(r replay) bool { return r.test == *test }) {
		return usage(fmt.Sprintf("--test %q is not a replay", *test))
	}
	if _, err := exec.LookPath("quint"); os.Getenv("LEGION_TEST_PG_DSN") == "" || err != nil {
		return usage("set LEGION_TEST_PG_DSN and put the pinned Quint on PATH; controls never skip")
	}
	var names []string
	switch {
	case *test != "":
		names = []string{*test}
	case control == "old-main" || control == "old-policy":
		for _, r := range replays {
			names = append(names, r.test)
		}
	default:
		names = []string{plantedReplay[control]}
	}
	ok, err := run(control, *output, names, stdout)
	if err != nil {
		fmt.Fprintf(stderr, "NORESULT: %v\n", err)
		return 1
	}
	if !ok {
		return 1
	}
	return 0
}

func run(control, output string, names []string, stdout io.Writer) (bool, error) {
	root, err := repositoryRoot()
	if err != nil {
		return false, err
	}
	directory, err := filepath.Abs(output)
	if err != nil {
		return false, err
	}
	return runControl(root, control, directory, names, stdout)
}

// repositoryRoot is the repository the controls copy, found from the working directory upward.
func repositoryRoot() (string, error) {
	directory, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if info, err := os.Stat(filepath.Join(directory, modelPath)); err == nil && info.IsDir() {
			return directory, nil
		}
		parent := filepath.Dir(directory)
		if parent == directory {
			return "", errors.New("no " + modelPath + " at or above the working directory")
		}
		directory = parent
	}
}
