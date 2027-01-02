// Command leaveout takes the test targets out of a list whose tests all have a record that still holds.
//
//	leaveout -list <file> -targets <file> -built <file> -status <file> [-says <file>] [-report <file>]
//
// The list is what `bazel test --target_pattern_file` reads, one label a line. It is rewritten in place, and only after everything was read and
// decided. Bazel then tests what is left as it always does. Where anything is not known, the target stays in the list. A -built file that cannot be
// read counts as empty, and the report says so: then no target is left out, and the next run of the command passed writes the file anew.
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
	From       string
	Gap        []string
	GapUnknown bool
}

// records are the tests that hold, and how each target was built and started when Bazel last saw it pass. Ended is the status of each target whose
// last run in Bazel gave it no way, and Unread says why the file of those ways could not be read.
type records struct {
	Tests  map[string]held
	Built  map[string]string
	Ended  map[string]string
	Unread string
}

// said is what a plug-in writes of one unit (-says of the Go plug-in).
type said struct {
	Tests   []string `json:"tests"`
	Commit  string   `json:"commit"`
	Gap     []string `json:"gap"`
	Unknown string   `json:"unknown"`
}

// heldIn gives the tests of each unit that holds by the engine's status. A test is named by the program of its unit and its own name. Where no
// plug-in said anything of a unit, the unit counts as one test, and nobody knows what changed behind it.
func heldIn(status string, units map[string]said) map[string]held {
	out := map[string]held{}
	for line := range strings.Lines(status) {
		word, rest, _ := strings.Cut(line, " ")
		if word != "holds" && word != "restores" {
			continue
		}
		unit, _, ok := strings.Cut(strings.TrimSpace(rest), ": ")
		if !ok {
			continue
		}
		unit, _, _ = strings.Cut(unit, " (")
		of, ok := units[unit]
		if !ok {
			out[unit] = held{From: "a commit that nobody noted", GapUnknown: true}
			continue
		}
		program, _, _ := strings.Cut(strings.TrimPrefix(unit, "maker "), " ")
		h := held{From: of.Commit, Gap: of.Gap, GapUnknown: of.Unknown != ""}
		if h.From == "" {
			h.From = "a commit that nobody noted"
		}
		for _, test := range of.Tests {
			out[program+" "+test] = h
		}
	}
	return out
}

type verdict struct {
	label string
	tests []string
	// why is empty for a target that is left out.
	why string
	// held are the tests that a target which runs in part leaves out.
	held []string
}

type decision struct {
	list           []string
	out, run, part []verdict
	// all is the line of the list that asks for more than one target.
	all      string
	recorded records
}

func decideIn(list []string, targets map[string]target, recorded records, parts bool) *decision {
	return decide(list, targets, recorded)
}

func (d *decision) lists() string { return "" }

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
	case !known && recorded.Ended[label] != "" && recorded.Ended[label] != "PASSED":
		return "Bazel's last run of it ended " + recorded.Ended[label]
	case !known:
		return "nobody noted how Bazel built and started it when it last passed"
	case was != of.Built:
		return "Bazel builds or starts it in another way than when it last passed"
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
	if d.recorded.Unread != "" {
		say("The file of how Bazel built and started each target that it saw pass cannot be read, so it counts as empty: %s", d.recorded.Unread)
	}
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

// files are the names of what the command reads and writes. Says and report can be missing.
type files struct {
	list, targets, built, report, parts string
	// status and says can be several, one of each for every start of the engine.
	status, says []string
}

func run(f files) error {
	text, err := os.ReadFile(f.list)
	if err != nil {
		return err
	}
	list := strings.Fields(string(text))
	if len(list) == 0 {
		return errors.New("the list is empty")
	}
	var targets map[string]target
	var recorded records
	var units map[string]said
	if err := readJSON(f.targets, &targets); err != nil {
		return err
	}
	if err := readBuilt(f.built, &recorded); err != nil {
		recorded.Unread = err.Error()
	}
	for _, name := range f.says {
		// Each file adds its units to those of the files before it.
		if err := readJSON(name, &units); err != nil {
			return err
		}
	}
	var status strings.Builder
	for _, name := range f.status {
		text, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		status.Write(append(text, '\n'))
	}
	recorded.Tests = heldIn(status.String(), units)
	d := decide(list, targets, recorded)
	told := d.report()
	fmt.Print(told)
	if f.report != "" {
		if err := os.WriteFile(f.report, []byte(told), 0o644); err != nil {
			return err
		}
	}
	if len(d.out) == 0 {
		return nil
	}
	return replace(f.list, strings.Join(append(d.list, ""), "\n"))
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

func readBuilt(name string, into *records) error {
	var built map[string]struct {
		Built  string `json:"built"`
		Status string `json:"status"`
	}
	err := readJSON(name, &built)
	if errors.Is(err, os.ErrNotExist) {
		err = nil
	}
	if err != nil {
		built = nil
	}
	into.Built, into.Ended = map[string]string{}, map[string]string{}
	for label, s := range built {
		if s.Built != "" {
			into.Built[label] = s.Built
		} else {
			into.Ended[label] = s.Status
		}
	}
	return err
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
	var f files
	flag.StringVar(&f.list, "list", "", "the file with the labels that Bazel would test")
	flag.StringVar(&f.targets, "targets", "", "what the command targets wrote: for each target its tests, and what stands for how Bazel builds and starts it")
	flag.StringVar(&f.built, "built", "", "what the command passed wrote: for each target what stood for that when Bazel last saw it pass")
	flag.Func("status", "what the engine's status printed. It can be given several times", func(name string) error { f.status = append(f.status, name); return nil })
	flag.Func("says", "what the plug-in wrote with -says: the tests of each unit, and what changed behind it. It can be given several times", func(name string) error { f.says = append(f.says, name); return nil })
	flag.StringVar(&f.report, "report", "", "a file for the report, which also goes to the output")
	flag.Parse()
	if f.list == "" || f.targets == "" || f.built == "" || len(f.status) == 0 || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := run(f); err != nil {
		fmt.Fprintln(os.Stderr, "leaveout: the list stays as it is:", err)
		os.Exit(1)
	}
}
