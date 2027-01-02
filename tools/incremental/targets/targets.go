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
//
// Bazel's answer can be kept for the next commit. With -answer the command writes it, with what each target's answer rests on, which -closure
// names (bazel query --output=streamed_jsonproto 'deps(set(<labels>))'), and what the repositories of this module that it holds files of read, as
// Bazel noted it in the output base of -base. There, -hold <kept answer> -ask <file> -out <file> writes the answers that still hold and the labels
// to ask Bazel about again; -kept <the answers that hold> gives them to the other uses, beside Bazel's answer for the rest.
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
	"path/filepath"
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
}

// programs gives for each set of options the packages that are tested with them.
func programs(answers map[string]said) map[string][]string {
	out := map[string][]string{}
	for _, a := range answers {
		if a.None != "" {
			continue
		}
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

// saidOf is what Bazel says of one target.
func saidOf(a *steps.Answer, environment string, settings []string) said {
	// What the files of the tests hold is not here: the record of a test names those that it opened.
	return said{Built: digest(slices.Concat([]string{a.Steps, environment}, settings, []string{""}, a.Files)...), Starts: a.Starts, Lists: a.Lists}
}

// targetOf says what one target runs. Tests holds the tests of each program by its name.
func targetOf(a *steps.Answer, environment string, settings []string, tests map[string][]string) target {
	return targetOfSaid(saidOf(a, environment, settings), tests)
}

func targetOfSaid(s said, tests map[string][]string) target {
	if s.Unknown != "" {
		return target{Unknown: s.Unknown}
	}
	path, how, err := programOf(s.Lists)
	if err != nil {
		return target{Unknown: err.Error()}
	}
	name := how.Name(path)
	all, known := tests[name]
	if !known {
		return target{Unknown: "nobody listed the tests of " + name}
	}
	only, without, err := chosen(s.Starts)
	if err != nil {
		return target{Unknown: err.Error()}
	}
	var t target
	for _, test := range all {
		if only.takes(test) && !without.takesWhole(test) {
			t.Tests = append(t.Tests, name+" "+test)
		}
	}
	t.Built = s.Built
	return t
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

// answersOf gives what Bazel says of each label of the list: the kept answer where it holds, and for the others what Bazel's steps and variables say
// now. Read are the files whose content the new answers hold. Without variables only the packages and their options are known. A label that
// Bazel's steps give no Go test program for is no Go test: it stays in the list.
func answersOf(list, listed, environment []byte, settings []string, tree steps.Tree, kept *answer) (out map[string]said, read, repos map[string][]string, err error) {
	out, read, repos = map[string]said{}, map[string][]string{}, map[string][]string{}
	var asked []string
	for _, label := range strings.Fields(string(list)) {
		if s, ok := kept.targets()[label]; ok {
			out[label] = s
			continue
		}
		asked = append(asked, label)
	}
	if len(asked) == 0 {
		return out, read, repos, nil
	}
	if len(listed) == 0 {
		return nil, nil, nil, fmt.Errorf("nobody asked Bazel how it builds %d targets, such as %s", len(asked), asked[0])
	}
	answers, err := steps.ReadAll(bytes.NewReader(listed), asked, tree)
	if answers == nil {
		return nil, nil, nil, err
	}
	given := map[string]string{}
	for line := range strings.Lines(string(environment)) {
		if label, says, ok := strings.Cut(strings.TrimSuffix(line, "\n"), "\t"); ok {
			given[plain(label)] = says
		}
	}
	for _, label := range asked {
		a, ok := answers[label]
		switch {
		case !ok:
			out[label] = said{None: "Bazel's steps give no Go test program for it"}
		case environment == nil:
			out[label] = said{Starts: a.Starts, Lists: a.Lists}
		case given[label] == "":
			out[label] = said{Starts: a.Starts, Lists: a.Lists, Unknown: "Bazel does not say which variables its test gets"}
		default:
			out[label] = saidOf(a, given[label], settings)
			read[label], repos[label] = a.Read, a.Repos
		}
	}
	return out, read, repos, nil
}

func run(answers map[string]said, tests []byte, notes io.Writer) (map[string]target, error) {
	of := testsIn(string(tests))
	if len(of) == 0 {
		return nil, errors.New("the list of tests is empty")
	}
	out := map[string]target{}
	for _, label := range slices.Sorted(maps.Keys(answers)) {
		if answers[label].None == "" {
			out[label] = targetOfSaid(answers[label], of)
		}
	}
	fmt.Fprintf(notes, "targets: %d of %d labels are Go tests\n", len(out), len(answers))
	return out, nil
}

// plain is a label of this repository as the list has it: bazel cquery writes @@ before it.
func plain(label string) string { return "//" + strings.TrimPrefix(strings.TrimLeft(label, "@"), "//") }

func main() {
	list := flag.String("list", "", "the file with the labels that Bazel would test")
	listed := flag.String("steps", "", "what bazel aquery --output=jsonproto --include_param_files --include_artifacts --include_file_write_contents says of them and all below them")
	environment := flag.String("environment", "", "a line for each of them, <label><tab><variables>, as package steps asks for them")
	tests := flag.String("tests", "", "what the Go plug-in's -list prints. Without it and -environment the answer is which packages to list, and with which options")
	root := flag.String("root", ".", "the directory of the workspace")
	base := flag.String("base", "", "Bazel's output base")
	runner := flag.String("runner", "", "a regular expression for files that only the program around the tests reads and that say nothing about them")
	out := flag.String("out", "", "the file for the answer")
	hold := flag.String("hold", "", "a kept answer: -out gets the answers of the list that still hold, and -ask the labels to ask Bazel about")
	ask := flag.String("ask", "", "with -hold, the file for the labels whose answer does not hold")
	kept := flag.String("kept", "", "the answers that hold, which nobody asks Bazel about again")
	keepAs := flag.String("answer", "", "the file for the answer to keep for a later commit. It needs -environment and, for what Bazel was asked, -closure")
	closure := flag.String("closure", "", "what bazel query --output=streamed_jsonproto says of deps(set(<the labels that Bazel was asked about>))")
	flags := flag.String("flags", "", "the flags with which Bazel tests")
	flag.Parse()
	bad := flag.NArg() > 0 || *list == ""
	if *hold != "" {
		bad = bad || *out == "" || *ask == ""
	} else {
		bad = bad || *out == "" && *keepAs == "" || *listed != "" && *base == "" || *tests != "" && *environment == "" ||
			*keepAs != "" && *environment == "" || *environment != "" && *tests == "" && *keepAs == ""
	}
	if bad {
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
		if *hold != "" {
			return holding(*hold, *root, *flags, strings.Fields(string(read[0])), *out, *ask)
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
		var held *answer
		if *kept != "" {
			if held, err = readAnswer(*kept); err != nil {
				return err
			}
		}
		answers, reads, repos, err := answersOf(read[0], read[1], read[2], settings, tree, held)
		if err != nil {
			return err
		}
		if *keepAs != "" {
			markers := ""
			if *base != "" {
				markers = filepath.Join(*base, "external")
			}
			if err := keeping(*keepAs, *closure, *root, *flags, markers, answers, reads, repos, held); err != nil {
				return err
			}
		}
		if *out == "" {
			return nil
		}
		if *tests == "" && *environment == "" {
			var text strings.Builder
			of := programs(answers)
			for _, options := range slices.Sorted(maps.Keys(of)) {
				fmt.Fprintf(&text, "%s\t%s\n", options, strings.Join(of[options], " "))
			}
			return os.WriteFile(*out, []byte(text.String()), 0o644)
		}
		if *tests == "" {
			return nil
		}
		all, err := run(answers, read[3], os.Stderr)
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

// holding writes the answers of a kept one that hold for these labels, and the labels to ask Bazel about. Where the kept answer can't be read,
// every label is asked.
func holding(name, root, flags string, labels []string, out, ask string) error {
	whole, err := global(root, flags)
	if err != nil {
		return err
	}
	kept, err := readAnswer(name)
	if err != nil {
		fmt.Fprintln(os.Stderr, "targets: no kept answer holds:", err)
		kept = &answer{}
	}
	held, asked, why := kept.hold(root, whole, labels)
	counts := map[string]int{}
	for _, label := range asked {
		reason, _, _ := strings.Cut(why[label], " is another")
		switch {
		case strings.HasPrefix(reason, "the package ") || strings.HasPrefix(reason, "the file "):
			reason = strings.Join(strings.Fields(reason)[:2], " ")
		case strings.HasPrefix(reason, "the input "):
			reason = "an input of a repository of this module"
		case strings.HasPrefix(reason, "it is never kept"):
			reason = "it is never kept"
		}
		counts[reason]++
	}
	fmt.Fprintf(os.Stderr, "targets: %d of %d answers hold", len(held.Targets), len(labels))
	for _, reason := range slices.Sorted(maps.Keys(counts)) {
		fmt.Fprintf(os.Stderr, "; %s: %d", reason, counts[reason])
	}
	fmt.Fprintln(os.Stderr)
	for _, label := range asked[:min(5, len(asked))] {
		fmt.Fprintf(os.Stderr, "targets: asks for %s: %s\n", label, why[label])
	}
	if err := writeAnswer(out, held); err != nil {
		return err
	}
	text := strings.Join(asked, "\n")
	if text != "" {
		text += "\n"
	}
	return os.WriteFile(ask, []byte(text), 0o644)
}

// keeping writes the answer to keep: the new answers with the packages that the query says they reach and what the repositories of this module
// that they hold files of read, as Bazel noted it in markers, and the held ones as they are.
func keeping(name, closure, root, flags, markers string, answers map[string]said, reads, repos map[string][]string, held *answer) error {
	whole, err := global(root, flags)
	if err != nil {
		return err
	}
	fresh := map[string]said{}
	for label, s := range answers {
		if _, ok := held.targets()[label]; !ok {
			s.Outside, s.Unkept = outsideRests(markers, root, repos[label])
			fresh[label] = s
		}
	}
	reached := map[string][]string{}
	if len(fresh) > 0 {
		f, err := os.Open(closure)
		if err != nil {
			return fmt.Errorf("what the new answers rest on: %w", err)
		}
		defer f.Close()
		if reached, err = closures(f, slices.Sorted(maps.Keys(fresh))); err != nil {
			return err
		}
	}
	a, err := keep(fresh, reads, reached, held, root, whole)
	if err != nil {
		return err
	}
	return writeAnswer(name, a)
}
