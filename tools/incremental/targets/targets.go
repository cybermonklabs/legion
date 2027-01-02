// Command targets says for each Go test target of a list which tests it runs, and what stands for how Bazel builds and starts it.
//
//	targets -list <file> -steps <file> -environment <file> -tests <file> -root <dir> -base <dir> -out <file>
//
// It reads what others said and starts nothing: Bazel's steps for all targets (bazel aquery), the variables of each (bazel cquery) and the tests of
// each package (the Go plug-in's -list). One question to Bazel serves every target. The command leaveout reads the answer. A label that is no Go
// test is not in it.
//
// Which packages the plug-in has to list, and with which options, Bazel's steps say too. Without -tests the command writes that alone, a line for
// each: the options of go test, a tab, and the packages.
package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/incremental/gotests/steps"
	"github.com/sjawhar/legion/tools/incremental/gotests/testkeys/analysis"
)

// target is what leaveout reads of one.
type target struct {
	Tests   []string `json:"tests"`
	Built   string   `json:"built"`
	Unknown string   `json:"unknown,omitempty"`
	Whole   string   `json:"whole,omitempty"`
}

// programs gives for each set of options the packages that are tested with them.
func programs(answers map[string]*steps.Answer) map[string][]string {
	out := map[string][]string{}
	for _, a := range answers {
		path, how, err := programOf(a.Lists)
		if err != nil {
			continue
		}
		var options []string
		if how.Race {
			options = append(options, "-race")
		}
		if len(how.Tags) > 0 {
			options = append(options, "-tags="+strings.Join(how.Tags, ","))
		}
		of := strings.Join(options, " ")
		out[of] = append(out[of], path)
	}
	for of, paths := range out {
		slices.Sort(paths)
		out[of] = slices.Compact(paths)
	}
	return out
}

// harmless are the flags of a test program that change for no test what it does, only how long it may take and what it prints. The recorded run has
// -test.paniconexit0 as well, as go test gives it.
var harmless = []string{"-test.timeout", "-test.v", "-test.paniconexit0", "-test.run", "-test.skip"}

// targetOf says what one target runs. Tests holds the tests of each program by its name.
func targetOf(a *steps.Answer, environment string, settings []string, tests map[string][]string) target {
	path, how, err := programOf(a.Lists)
	if err != nil {
		return target{Unknown: err.Error()}
	}
	name := how.Name(path)
	all, known := tests[name]
	if !known {
		return target{Unknown: "nobody listed the tests of " + name}
	}
	only, without, err := chosen(a.Starts)
	if err != nil {
		return target{Unknown: err.Error()}
	}
	var t target
	for _, test := range all {
		if only.takes(test) && !without.takesWhole(test) {
			t.Tests = append(t.Tests, name+" "+test)
		}
	}
	// What the files of the tests hold is not here: the record of a test names those that it opened.
	t.Built = digest(slices.Concat([]string{a.Steps, environment}, settings, []string{""}, a.Files)...)
	t.Whole = whole(a.Starts)
	return t
}

// names is the form of -test.skip that wrapper.sh can add names to.
var names = regexp.MustCompile(`^\^\([A-Za-z0-9_]+(\|[A-Za-z0-9_]+)*\)\$$`)

// whole says why wrapper.sh runs every test of a target in spite of stored passes, as it says it in its log, or nothing where it can leave out
// tests. It leaves none out where something else chooses or reads the tests that run.
func whole(starts []string) string {
	skips, skip := 0, ""
	for i := 0; i < len(starts); i++ {
		name, value, joined := strings.Cut(starts[i], "=")
		switch strings.TrimLeft(name, "-") {
		case "":
			return skipsWhole(skips, skip)
		case "check":
			return "its check reads the tests that ran"
		case "tagged":
			return "it runs the tests of a tag"
		case "native":
			return "it runs through an adapter"
		case "test.run":
			return "its tests are chosen by name"
		case "test.skip":
			if !joined && i+1 < len(starts) {
				i++
				value = starts[i]
			}
			skips, skip = skips+1, value
		}
	}
	return skipsWhole(skips, skip)
}

func skipsWhole(skips int, skip string) string {
	switch {
	case skips > 1:
		return "it has more than one -test.skip"
	case skips == 1 && !names.MatchString(skip):
		return "its own -test.skip is no list of names"
	}
	return ""
}

// programOf gives the package of a test program, and how it is built. The plug-in names the program by both.
func programOf(args []string) (path string, how analysis.Options, err error) {
	for i := 0; i+1 < len(args); i++ {
		switch args[i] {
		case "-pkgname":
			path = args[i+1]
		case "-tags":
			for tag := range strings.SplitSeq(args[i+1], ",") {
				switch tag {
				case "":
				case "race":
					how.Race = true
				default:
					how.Tags = append(how.Tags, tag)
				}
			}
		}
	}
	if path == "" {
		return "", how, errors.New("bazel does not say of which package its tests are")
	}
	return path, how, nil
}

// chosen reads which tests the arguments choose. Shards are not read: a shard counts as if it ran every test, so it runs too often and never too
// seldom.
func chosen(args []string) (only, without patterns, err error) {
	for i := 0; i < len(args); i++ {
		name, value, joined := strings.Cut(args[i], "=")
		if !strings.HasPrefix(name, "-test.") {
			continue
		}
		if !slices.Contains(harmless, name) {
			return nil, nil, fmt.Errorf("it starts with %s, and the recorded run did not", name)
		}
		if name == "-test.v" || name == "-test.paniconexit0" {
			continue
		}
		if !joined {
			if i++; i == len(args) {
				return nil, nil, fmt.Errorf("its argument %s has no value", name)
			}
			value = args[i]
		}
		switch name {
		case "-test.run":
			only, err = patternsOf(value)
		case "-test.skip":
			without, err = patternsOf(value)
		}
		if err != nil {
			return nil, nil, err
		}
	}
	return only, without, nil
}

// patterns is what go test makes of -run or -skip: one of several, each with a part for the test and parts for what is below it.
type patterns []pattern

type pattern struct {
	test  *regexp.Regexp
	below bool
}

// takes says whether a test is chosen. No patterns choose all.
func (p patterns) takes(test string) bool {
	return len(p) == 0 || slices.ContainsFunc(p, func(one pattern) bool { return one.test.MatchString(test) })
}

// takesWhole says whether a test is chosen with all that is below it.
func (p patterns) takesWhole(test string) bool {
	return slices.ContainsFunc(p, func(one pattern) bool { return !one.below && one.test.MatchString(test) })
}

// patternsOf splits as package testing does: at each | and / outside of brackets.
func patternsOf(text string) (patterns, error) {
	if text == "" {
		return nil, nil
	}
	var out patterns
	var parts []string
	add := func() error {
		test, err := regexp.Compile(strings.ReplaceAll(parts[0], " ", "_"))
		if err != nil {
			return fmt.Errorf("nobody can read which tests %q chooses: %w", text, err)
		}
		out, parts = append(out, pattern{test: test, below: len(parts) > 1}), nil
		return nil
	}
	from, square, round := 0, 0, 0
	for i := 0; i < len(text); i++ {
		switch c := text[i]; c {
		case '[':
			square++
		case ']':
			square = max(square-1, 0)
		case '(':
			if square == 0 {
				round++
			}
		case ')':
			if square == 0 {
				round--
			}
		case '\\':
			i++
		case '/', '|':
			if square > 0 || round > 0 {
				continue
			}
			parts, from = append(parts, text[from:i]), i+1
			if c == '|' {
				if err := add(); err != nil {
					return nil, err
				}
			}
		}
	}
	parts = append(parts, text[from:])
	return out, add()
}

func digest(parts ...string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(strings.Join(parts, "\x00"))))
}

// testsIn reads the plug-in's list: a line for each process, "<program> <its first test>: <its tests>".
func testsIn(text string) map[string][]string {
	out := map[string][]string{}
	for line := range strings.Lines(text) {
		unit, tests, ok := strings.Cut(strings.TrimSpace(line), ": ")
		if !ok {
			continue
		}
		name, _, _ := strings.Cut(strings.TrimPrefix(unit, "maker "), " ")
		out[name] = append(out[name], strings.Fields(tests)...)
	}
	return out
}

// answersIn reads Bazel's steps for the labels of the list. What it says of those that are no Go test goes nowhere: they stay in the list.
func answersIn(list, listed []byte, tree steps.Tree) (map[string]*steps.Answer, int, error) {
	labels := strings.Fields(string(list))
	answers, err := steps.ReadAll(bytes.NewReader(listed), labels, tree)
	if answers == nil {
		return nil, 0, err
	}
	return answers, len(labels), nil
}

func run(list, listed, environment, tests, settings []byte, tree steps.Tree, notes io.Writer) (map[string]target, error) {
	given := map[string]string{}
	for line := range strings.Lines(string(environment)) {
		if label, says, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t"); ok {
			given[plain(label)] = says
		}
	}
	answers, labels, err := answersIn(list, listed, tree)
	if err != nil {
		return nil, err
	}
	of := testsIn(string(tests))
	if len(of) == 0 {
		return nil, errors.New("the list of tests is empty")
	}
	out := map[string]target{}
	for _, label := range slices.Sorted(maps.Keys(answers)) {
		says, ok := given[label]
		if !ok {
			out[label] = target{Unknown: "Bazel does not say which variables its test gets"}
			continue
		}
		out[label] = targetOf(answers[label], says, strings.Split(string(settings), "\n"), of)
	}
	fmt.Fprintf(notes, "targets: %d of %d labels are Go tests\n", len(out), labels)
	return out, nil
}

// plain is a label of this repository as the list has it: bazel cquery writes @@ before it.
func plain(label string) string { return "//" + strings.TrimPrefix(strings.TrimLeft(label, "@"), "//") }

func main() {
	list := flag.String("list", "", "the file with the labels that Bazel would test")
	listed := flag.String("steps", "", "what bazel aquery --output=jsonproto --include_param_files --include_artifacts --include_file_write_contents says of them and all below them")
	environment := flag.String("environment", "", "a line for each of them, <label><tab><variables>, as package steps asks for them")
	tests := flag.String("tests", "", "what the Go plug-in's -list prints. Without it the answer is which packages to list, and with which options")
	root := flag.String("root", ".", "the directory of the workspace")
	base := flag.String("base", "", "Bazel's output base")
	runner := flag.String("runner", "", "a regular expression for files that only the program around the tests reads and that say nothing about them")
	out := flag.String("out", "", "the file for the answer")
	flag.Parse()
	if *list == "" || *listed == "" || (*environment == "") != (*tests == "") || *base == "" || *out == "" || flag.NArg() > 0 {
		flag.Usage()
		os.Exit(2)
	}
	if err := func() error {
		var read [4][]byte
		for i, name := range []string{*list, *listed, *environment, *tests} {
			if name == "" {
				continue
			}
			text, err := os.ReadFile(name)
			if err != nil {
				return err
			}
			read[i] = text
		}
		settings, err := steps.Settings(*root)
		if err != nil {
			return err
		}
		tree := steps.Tree{Root: *root, Base: *base}
		if *runner != "" {
			if tree.Runner, err = regexp.Compile(*runner); err != nil {
				return err
			}
		}
		if *tests == "" {
			answers, _, err := answersIn(read[0], read[1], tree)
			if err != nil {
				return err
			}
			var text strings.Builder
			of := programs(answers)
			for _, options := range slices.Sorted(maps.Keys(of)) {
				fmt.Fprintf(&text, "%s\t%s\n", options, strings.Join(of[options], " "))
			}
			return os.WriteFile(*out, []byte(text.String()), 0o644)
		}
		all, err := run(read[0], read[1], read[2], read[3], []byte(strings.Join(settings, "\n")), tree, os.Stderr)
		if err != nil {
			return err
		}
		text, err := json.MarshalIndent(all, "", " ")
		if err != nil {
			return err
		}
		return os.WriteFile(*out, text, 0o644)
	}(); err != nil {
		fmt.Fprintln(os.Stderr, "targets:", err)
		os.Exit(1)
	}
}
