// Command mutate proves that the exhaustive enumeration of tools/reuse/proof can fail.
//
// A mutant is one change to one byte span of tools/reuse/decide.go or tools/reuse/record.go: a
// comparison swapped for another of its family, a condition negated or replaced by a literal, a
// clause of a switch dropped, a loop cut to one turn or started at its second element, a return
// removed. The tool builds the checker with that one change in place and gives it the whole bound
// of tools/reuse/proof/enum to walk against a golden oracle: the outcome the proved rule gives
// every line of the bound, pinned by the SHA-256 of the body of the golden file, by the declared
// size of the bound and by its count of lines. A mutant the walk disagrees with is killed; one the
// whole bound cannot tell from the original survives, and EQUIVALENT.md argues for each survivor
// that no request of the bound can tell it from the original.
//
// The golden oracle is built once per run, because the proved rule reads only the rendered line,
// and the lines come from the bound and the harness, never from the decision. A mutant therefore
// costs a Go compile and a walk, and never a Lean build. A mutant that does not compile is not a
// mutant: it is reported and left out of the count.
//
// -mutate-harness mutates tools/reuse/proof/enum/gate.go, the harness that renders what the proved
// rule sees, leaving Describe alone because it renders a message for a reader and decides nothing.
// A harness mutant that changes what the proved rule answers for a request of the bound, or what
// a verdict on one is held to, must make the enumeration fail: that is the control that the
// instrument can fail at its root. One that changes neither for any request of the bound survives,
// and EQUIVALENT.md says why for each. A harness mutant can render lines the golden does not hold;
// the run proves those with the live oracle, extends the golden and asks the mutant again, so an
// unknown line is never read as a kill of its own.
//
// Run it from the tools module, with lean on PATH or LEGION_LEAN naming it:
//
//	go run ./reuse/mutate -list
//	go run ./reuse/mutate -run
//	go run ./reuse/mutate -run -only decide:142:2:loop-once
//	go run ./reuse/mutate -mutate-harness
//	go run ./reuse/mutate -write-oracle oracle.txt
//	go run ./reuse/mutate -run -oracle oracle.txt
//
// A mutant's position is the first byte it changes, and its id is
// `<file stem>:<line>:<column>:<operator>`. CONTROLS.md maps the negative controls of the approved
// check to the mutants that are them. The run exits 0 when no mutant survived, 1 when one did, and
// 2 when a mutant could not be judged. The -check mode each mutant's own binary runs in exits 0
// when the whole bound agrees with the golden oracle, 1 on a disagreement or any other failure of
// the walk, 3 when the golden does not hold every line the walk rendered, and 2 on an error.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

var rootMarkers = []string{"reuse/decide.go", "reuse/record.go", "reuse/proof/enum/gate.go"}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	os.Exit(command(ctx, os.Args[1:], os.Stdout, os.Stderr))
}

func command(ctx context.Context, args []string, out, progress io.Writer) int {
	flags := flag.NewFlagSet("mutate", flag.ContinueOnError)
	flags.SetOutput(progress)
	list := flags.Bool("list", false, "print one line per mutant and do nothing else")
	run := flags.Bool("run", false, "build and run every mutant")
	harness := flags.Bool("mutate-harness", false, "mutate the enumeration harness instead of the shipped decision")
	only := flags.String("only", "", "run the named mutants alone, comma separated")
	jobs := flags.Int("jobs", 6, "how many mutants to build and run at once")
	oracle := flags.String("oracle", "", "read the golden oracle from this path instead of building it")
	writeOracle := flags.String("write-oracle", "", "build the golden oracle, write it to this path and do nothing else")
	check := flags.Bool("check", false, "walk the bound against the golden oracle and exit 0 agree, 1 disagree, 3 unknown lines (the mode a mutant's binary runs in)")
	unknownOut := flags.String("unknown-out", "", "with -check, write the lines the golden oracle does not hold to this path")
	if err := flags.Parse(args); err != nil {
		return codeError
	}
	if flags.NArg() > 0 {
		fmt.Fprintf(progress, "mutate takes no arguments, and was given %q\n", flags.Args())
		return codeError
	}
	targets := DecisionTargets
	if *harness {
		targets = HarnessTargets
	}
	switch {
	case *check:
		return checkAgainstGolden(*oracle, *unknownOut, out)
	case *writeOracle != "":
		return writeGoldenOracle(ctx, *writeOracle, out)
	case *list:
		return listMutants(targets, named(*only), out)
	case *run || *harness || *only != "":
		return runMutants(ctx, runOptions{targets: targets, harness: *harness, only: named(*only), jobs: *jobs, oracle: *oracle}, out, progress)
	default:
		fmt.Fprintln(progress, "mutate needs one of -list, -run, -only, -mutate-harness, -write-oracle or -check")
		flags.Usage()
		return codeError
	}
}

func named(only string) []string {
	var ids []string
	for id := range strings.SplitSeq(only, ",") {
		if id = strings.TrimSpace(id); id != "" {
			ids = append(ids, id)
		}
	}
	return ids
}

func fail(out io.Writer, err error) int {
	fmt.Fprintln(out, err)
	return codeError
}

func findRoot(markers ...string) (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		found := true
		for _, marker := range markers {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(marker))); err != nil {
				found = false
				break
			}
		}
		if found {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no directory above the working directory holds %s", strings.Join(markers, ", "))
		}
		dir = parent
	}
}

func selectOnly(mutants []Mutant, only []string) ([]Mutant, error) {
	if len(only) == 0 {
		return mutants, nil
	}
	wanted := map[string]bool{}
	for _, id := range only {
		wanted[id] = true
	}
	var chosen []Mutant
	for _, mutant := range mutants {
		if wanted[mutant.ID] {
			chosen = append(chosen, mutant)
			delete(wanted, mutant.ID)
		}
	}
	if len(wanted) > 0 {
		return nil, fmt.Errorf("the mutator makes no mutant named %s", strings.Join(slices.Sorted(maps.Keys(wanted)), ", "))
	}
	return chosen, nil
}

func listMutants(targets []Target, only []string, out io.Writer) int {
	root, err := findRoot(rootMarkers...)
	if err != nil {
		return fail(out, err)
	}
	mutants, err := Mutants(root, targets)
	if err != nil {
		return fail(out, err)
	}
	mutants, err = selectOnly(mutants, only)
	if err != nil {
		return fail(out, err)
	}
	for _, mutant := range mutants {
		fmt.Fprintln(out, mutant.Listing())
	}
	return 0
}

func writeGoldenOracle(ctx context.Context, path string, out io.Writer) int {
	dir, err := os.MkdirTemp("", "reuse-oracle-")
	if err != nil {
		return fail(out, err)
	}
	defer os.RemoveAll(dir)
	oracle, err := buildLeanOracle(ctx, dir)
	if err != nil {
		return fail(out, err)
	}
	golden, err := buildGolden(ctx, oracle)
	if err != nil {
		return fail(out, err)
	}
	if err := WriteGolden(path, golden); err != nil {
		return fail(out, err)
	}
	fmt.Fprintf(out, "%s holds %d lines of a bound of %d requests\n", path, len(golden.Lines), golden.Product)
	return 0
}

type runOptions struct {
	targets []Target
	harness bool
	only    []string
	jobs    int
	oracle  string
}

func runMutants(ctx context.Context, options runOptions, out, progress io.Writer) int {
	started := time.Now()
	root, err := findRoot(append(slices.Clone(rootMarkers), "go.mod")...)
	if err != nil {
		return fail(out, err)
	}
	dir, err := os.MkdirTemp("", "reuse-mutate-")
	if err != nil {
		return fail(out, err)
	}
	defer os.RemoveAll(dir)
	snap, err := takeSnapshot(root, filepath.Join(dir, "snapshot"))
	if err != nil {
		return fail(out, err)
	}
	mutants, err := Mutants(snap.Dir, options.targets)
	if err != nil {
		return fail(out, err)
	}
	if mutants, err = selectOnly(mutants, options.only); err != nil {
		return fail(out, err)
	}
	if len(mutants) == 0 {
		return fail(out, errors.New("the mutator made no mutant"))
	}
	loop := &killLoop{snap: snap, dir: dir, jobs: options.jobs, progress: progress}
	golden := Golden{}
	if options.oracle == "" {
		if loop.oracle, err = buildLeanOracle(ctx, filepath.Join(dir, "proof")); err != nil {
			return fail(out, err)
		}
		if golden, err = buildGolden(ctx, loop.oracle); err != nil {
			return fail(out, err)
		}
		loop.golden = filepath.Join(dir, "oracle.txt")
		if err := WriteGolden(loop.golden, golden); err != nil {
			return fail(out, err)
		}
	} else {
		if golden, err = ReadGolden(options.oracle); err != nil {
			return fail(out, err)
		}
		loop.golden = options.oracle
	}
	loop.lines, loop.probe = golden.Lines, slices.Min(slices.Collect(maps.Keys(golden.Lines)))
	fmt.Fprintf(progress, "the golden oracle holds %d lines of a bound of %d requests (%s)\n",
		len(golden.Lines), golden.Product, time.Since(started).Round(time.Second))
	if code := baseline(ctx, loop, dir, out, progress); code != codeAgree {
		return code
	}
	verdicts := loop.walk(ctx, mutants)
	fmt.Fprintf(progress, "%d mutants in %s\n", len(mutants), time.Since(started).Round(time.Second))
	return report(out, options.harness, mutants, verdicts)
}

func baseline(ctx context.Context, loop *killLoop, dir string, out, progress io.Writer) int {
	started := time.Now()
	overlay := filepath.Join(dir, "baseline-overlay.json")
	if err := loop.snap.writeOverlay(overlay, nil); err != nil {
		return fail(out, err)
	}
	bin := filepath.Join(dir, "baseline")
	if text, err := buildChecker(ctx, loop.snap.Root, overlay, bin); err != nil {
		return fail(out, fmt.Errorf("the unmutated snapshot did not build: %s", firstLine(text, err)))
	}
	text, code := runChecker(ctx, bin, loop.snap.Root, loop.currentGolden(), filepath.Join(dir, "baseline-unknown.txt"))
	if code != codeAgree {
		fmt.Fprintf(out, "the unmutated snapshot does not agree with the proved rule (exit %d):\n%s", code, text)
		return codeError
	}
	fmt.Fprintf(progress, "the unmutated snapshot agrees: %s (%s)\n", strings.TrimSpace(text), time.Since(started).Round(time.Second))
	return codeAgree
}

func report(out io.Writer, harness bool, mutants []Mutant, verdicts []verdict) int {
	var refused, killed, surviving, unresolved []string
	for at, mutant := range mutants {
		where := fmt.Sprintf("%s %s %s", mutant.ID, mutant.Where(), mutant.Operator)
		switch verdicts[at].state {
		case stateNoCompile:
			refused = append(refused, fmt.Sprintf("  %s %s", mutant.ID, verdicts[at].reason))
		case stateKilled:
			killed = append(killed, fmt.Sprintf("KILLED %s %s", where, verdicts[at].reason))
		case stateSurvivor:
			surviving = append(surviving, "SURVIVOR "+where)
		default:
			unresolved = append(unresolved, fmt.Sprintf("UNRESOLVED %s %s\n%s", where, verdicts[at].reason, verdicts[at].detail))
		}
	}
	if len(refused) > 0 {
		fmt.Fprintf(out, "%d did not compile\n%s\n", len(refused), strings.Join(refused, "\n"))
	}
	if harness {
		for _, line := range killed {
			fmt.Fprintln(out, line)
		}
	}
	for _, line := range unresolved {
		fmt.Fprintln(out, line)
	}
	for _, line := range surviving {
		fmt.Fprintln(out, line)
	}
	noun := "mutants"
	if harness {
		noun = "harness mutants"
	}
	fmt.Fprintf(out, "%d %s, %d killed, %d surviving\n", len(mutants)-len(refused), noun, len(killed), len(surviving))
	switch {
	case len(unresolved) > 0:
		return codeError
	case len(surviving) > 0:
		return codeDisagree
	default:
		return codeAgree
	}
}
