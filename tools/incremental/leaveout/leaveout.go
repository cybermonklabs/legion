// Command leaveout takes the test targets out of a list whose tests all have a record that still holds.
//
//	leaveout -list <file> -targets <file> -records <file> [-report <file>]
//
// The list is what `bazel test --target_pattern_file` reads, one label a line. It is rewritten in place, and only after everything was read and
// decided. Bazel then tests what is left as it always does. Where anything is not known, the target stays in the list.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
)

// target is what a test target runs. Built stands for how Bazel builds and starts it, without the code that the records of its tests cover.
// Unknown says why nobody can tell what it runs.
type target struct {
	Tests   []string `json:"tests"`
	Built   string   `json:"built"`
	Unknown string   `json:"unknown,omitempty"`
}

// held is a test whose record holds now. From is the commit of the recorded run. Gap names the changed code that the test can reach and that
// its run did not run, and GapUnknown says that nobody can tell.
type held struct {
	From       string   `json:"from"`
	Gap        []string `json:"gap,omitempty"`
	GapUnknown bool     `json:"gap_unknown,omitempty"`
}

// records are the tests that hold, and how each target was built and started in the run that recorded it.
type records struct {
	Tests map[string]held   `json:"tests"`
	Built map[string]string `json:"built"`
}

type verdict struct {
	label string
	tests []string
	// why is empty for a target that is left out.
	why string
}

type decision struct {
	list     []string
	out, run []verdict
	// all is the line of the list that asks for more than one target.
	all      string
	recorded records
}

// decide goes through the list in its order. A label that is no target with known tests stays, such as that of a library.
func decide(list []string, targets map[string]target, recorded records) *decision {
	d := &decision{recorded: recorded}
	for _, line := range list {
		if manyTargets(line) {
			d.list, d.all = list, line
			return d
		}
	}
	for _, label := range list {
		of, known := targets[label]
		if !known {
			d.list = append(d.list, label)
			continue
		}
		v := verdict{label: label, tests: of.Tests, why: whyItRuns(label, of, recorded)}
		if v.why == "" {
			d.out = append(d.out, v)
			continue
		}
		d.list, d.run = append(d.list, label), append(d.run, v)
	}
	return d
}

// manyTargets says whether a line of the list can stand for more than one target, or takes some away. A run that asks for everything runs
// everything.
func manyTargets(line string) bool {
	_, name, _ := strings.Cut(line, ":")
	return strings.HasPrefix(line, "-") || strings.Contains(line, "...") || strings.Contains(line, "*") || name == "all" || name == "all-targets"
}

func whyItRuns(label string, of target, recorded records) string {
	was, known := recorded.Built[label]
	switch {
	case of.Unknown != "":
		return of.Unknown
	case len(of.Tests) == 0:
		return "nobody could say which tests it runs"
	case of.Built == "":
		return "nobody knows how Bazel builds and starts it"
	case !known:
		return "no run recorded how Bazel builds and starts it"
	case was != of.Built:
		return "Bazel builds or starts it in another way than in the recorded run"
	}
	var missing []string
	for _, test := range of.Tests {
		if _, holds := recorded.Tests[test]; !holds {
			missing = append(missing, test)
		}
	}
	switch len(missing) {
	case 0:
		return ""
	case 1:
		return "no record holds of " + missing[0]
	}
	return fmt.Sprintf("no record holds of %s and of %d more of its %d tests", missing[0], len(missing)-1, len(of.Tests))
}

// report says for a person what was left out and by which record, what such a record cannot show, and why each other target runs.
func (d *decision) report() string {
	var b strings.Builder
	say := func(format string, args ...any) { fmt.Fprintf(&b, format+"\n", args...) }
	if d.all != "" {
		say("Nothing is left out: the list holds %s, which asks for all.", d.all)
		return b.String()
	}
	if len(d.out)+len(d.run) == 0 {
		say("Nothing is left out: nobody listed the tests of any target in the list.")
		return b.String()
	}
	say("%d of %d targets with known tests are left out, because a record of each of their tests still holds.", len(d.out), len(d.out)+len(d.run))
	gaps, unknown := map[string]bool{}, map[string]bool{}
	for _, v := range d.out {
		var from []string
		for _, test := range v.tests {
			from = append(from, d.recorded.Tests[test].From)
		}
		slices.Sort(from)
		say("left out  %s: %d tests, recorded at %s", v.label, len(v.tests), strings.Join(slices.Compact(from), ", "))
		for _, test := range v.tests {
			h := d.recorded.Tests[test]
			switch {
			case h.GapUnknown:
				unknown[test] = true
				say("          %s (recorded at %s): nobody knows whether it can reach changed code that its run did not run", test, h.From)
			case len(h.Gap) > 0:
				gaps[test] = true
				say("          %s (recorded at %s) can reach %s, which changed and which its run did not run", test, h.From, strings.Join(h.Gap, ", "))
			}
		}
	}
	for _, v := range d.run {
		say("runs      %s: %s", v.label, v.why)
	}
	if len(gaps)+len(unknown) > 0 {
		say("In short: of the left-out tests %d can reach changed code that their run did not run, and of %d nobody knows.", len(gaps), len(unknown))
	}
	return b.String()
}

func run(listFile, targetsFile, recordsFile, reportFile string) error {
	text, err := os.ReadFile(listFile)
	if err != nil {
		return err
	}
	list := strings.Fields(string(text))
	if len(list) == 0 {
		return errors.New("the list is empty")
	}
	var targets map[string]target
	var recorded records
	if err := readJSON(targetsFile, &targets); err != nil {
		return err
	}
	if err := readJSON(recordsFile, &recorded); err != nil {
		return err
	}
	d := decide(list, targets, recorded)
	said := d.report()
	fmt.Print(said)
	if reportFile != "" {
		if err := os.WriteFile(reportFile, []byte(said), 0o644); err != nil {
			return err
		}
	}
	if len(d.out) == 0 {
		return nil
	}
	return replace(listFile, strings.Join(append(d.list, ""), "\n"))
}

func readJSON(name string, into any) error {
	text, err := os.ReadFile(name)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(text, into); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}

// replace puts the new text in the place of the file at once, so that a stop in between leaves the whole list.
func replace(name, text string) error {
	beside, err := os.CreateTemp(filepath.Dir(name), filepath.Base(name)+".*")
	if err != nil {
		return err
	}
	_, err = beside.WriteString(text)
	if err := errors.Join(err, beside.Close()); err != nil {
		return errors.Join(err, os.Remove(beside.Name()))
	}
	return os.Rename(beside.Name(), name)
}

func main() {
	list := flag.String("list", "", "the file with the labels that Bazel would test")
	targets := flag.String("targets", "", "a JSON file: for each target its tests, and what stands for how Bazel builds and starts it")
	recorded := flag.String("records", "", "a JSON file: the tests whose record holds, and how each target was built and started when they were recorded")
	report := flag.String("report", "", "a file for the report, which also goes to the output")
	flag.Parse()
	if *list == "" || *targets == "" || *recorded == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(*list, *targets, *recorded, *report); err != nil {
		fmt.Fprintln(os.Stderr, "leaveout: the list stays as it is:", err)
		os.Exit(1)
	}
}
