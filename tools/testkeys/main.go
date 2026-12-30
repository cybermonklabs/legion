// Command testkeys keys each test, fuzz target and example of a Go package by what it can reach,
// so one needs to run again only when its key changes.
//
//	testkeys keys [flags] <package>
//	testkeys explain [flags] -against <commit> [-at <commit>] <package> [test]
//	testkeys check [flags] <package>
//	testkeys ci [flags] -target <label> -bep <file> -reports <dir> -bazel-cquery <file> -bazel-runfiles <file> -bazel-repos <file> -commit <sha>
//	testkeys answers [flags] -commit <sha> -target <label> -out <file> <package>
//
// keys prints each test's key, or why it has none. explain compares each test's key at -against
// with its key in the current tree, or at -at, and names what changed. check computes the keys
// from the store and again from nothing and fails when they differ. answers writes the file that
// answers the questions a recorded run of one Go test target asks: the content key of every
// declaration of its binary, and how the binary was built and what it ran before any test. ci
// writes the shadow report of one Bazel Go test target to a CI job's summary and stores a
// candidate pass for each test function that ran and passed; a test function whose result Bazel
// copied from its cache did not run. ci
// also compares the Go files of each package with those Bazel compiles, from the cquery output
// -bazel-cquery names, and takes a package that differs as one no test that links it can be keyed
// by, since the analysis would not see what the binary runs. Where no test of the target has a key,
// the report starts by saying so and why. A <package> is a directory from the
// repository's root, such as ./packages/envoy/internal/cistore. Summaries and keys are kept in the
// store -store names: a directory, or the HTTP address of a bazel-remote cache.
//
// Every key also covers the files of the checkout that decide how Bazel builds and runs every Go
// test binary and that no package's files show: the module file and the files it includes, its
// lock, the Bazel configuration and version, every patch, the files of the Go rules and of the test
// wrappers, the package of the checker of each test's cases, and each other .bzl file below bazel
// that the Go test macro loads. A macro elsewhere can only set attributes of the test's rules, which
// ci reads. Every key covers the platform too:
// CI's LEGION_PLATFORM digest of the system programs and libraries a test can read outside its
// declared inputs, libc and the dynamic loader among them. Without that digest the keys are local,
// a developer's own: keys, explain and check say so, and ci compares no key and writes no pass.
//
// ci lists the packages with cgo, as rules_go builds them unless a rule says pure, which testkeys
// does not model. It takes two more things from Bazel, each by a list of what it knows, so that something new
// leaves tests with no key until someone lists it. An attribute that a rule of the repository sets is
// read and compared with the go command, or is in every key with its value, or is on the list of
// those that change nothing, or leaves the binary with no key and is named; the rules of a module
// dependency need no check, since its version and MODULE.bazel, whose directives and patches shape
// them, are in every key. And of the options of the bazel test command, those that only select,
// schedule, cache or report are ignored, those that can change how a test runs and the linker's
// options join every key, and after any other, a Starlark flag included, no test has a key: Bazel
// may compile what the analysis does not read.
// --config is ignored because Bazel lists what it expands to, and --repo_env because it varies
// with each run: what it makes a repository rule write shows in the files Bazel compiles, which ci
// compares. Bazel leaves a Starlark flag that a --config or a flag sets out of the parsed options,
// so ci reads those from the canonical command line. A rule's build tags reach the go command only
// from the test rule, whose transition applies them to the whole binary.
//
// ci reads cquery and not query, because query gives every branch of a select together and every Go
// library of this repository chooses its sources by one. Bazel builds a library once for each
// configuration that takes it, so ci starts at the target in the configuration that the events say
// its test ran in, and follows the edges that --transitions=lite makes Bazel write, each with the
// configuration its rule takes the other in. It takes a group of sources for the files the group
// holds. It picks nothing where the output leaves a choice: a label that leads to no file of the
// source tree, a linked rule that is no go_library, an edge into two configurations, and a build
// option that neither the command nor the race and gotags attributes of the test's rule explain each
// leave no key and are named. The attributes are those of every rule from the public test to the
// binary, since the rule of a binary that several public tests run says nothing of what each passes,
// and a test with services has its deadline, its servers and its tools in a rule each.
//
// What a test gets when it runs comes from -bazel-runfiles, Bazel's own list of it. Each file on the list
// is in the keys by its declarations, where the go command compiles it into the binary, or in every key by
// its content, or leaves no key and is named; runfiles.go holds that rule. A compiled file that the test
// can read as text is in every key by its content too (source.go). ci reads the files that Bazel
// fetched from the directory that the build events name, by the names that -bazel-repos gives.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/sjawhar/legion/tools/testkeys/internal/golist"
	"github.com/sjawhar/legion/tools/testkeys/internal/keys"
	"github.com/sjawhar/legion/tools/testkeys/internal/store"
)

func main() {
	if err := run(context.Background(), os.Args[1:], os.Stdout, os.Stderr); err != nil {
		fmt.Fprintln(os.Stderr, "testkeys:", err)
		os.Exit(1)
	}
}

type listFlag []string

func (l *listFlag) String() string     { return strings.Join(*l, ",") }
func (l *listFlag) Set(v string) error { *l = append(*l, v); return nil }

type common struct {
	store    string
	tags     string
	race     bool
	settings listFlag
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.store, "store", "", "where summaries and keys are kept: a directory or http://host:port of a bazel-remote cache (default: none)")
	fs.StringVar(&c.tags, "tags", "", "comma-separated build tags the test binary is built with")
	fs.BoolVar(&c.race, "race", false, "the test binary is built with the race detector, as a Bazel target with race = \"on\" is")
	fs.Var(&c.settings, "setting", "a build setting the go command does not see, such as a Bazel x_def; repeatable")
}

func (c *common) engine(st store.Store) (*keys.Engine, error) {
	version, err := keys.AnalyserVersion()
	if err != nil {
		return nil, err
	}
	return &keys.Engine{Store: st, Analyser: version, Settings: append(slices.Clone(c.settings), "platform "+platform())}, nil
}

func platform() string {
	if p := os.Getenv("LEGION_PLATFORM"); p != "" {
		return p
	}
	return localPlatform
}

const localPlatform = "local"

func printLocal(w io.Writer) {
	if platform() == localPlatform {
		fmt.Fprintln(w, "testkeys: no LEGION_PLATFORM, so these keys are local: never compare them with CI's")
	}
}

func (c *common) tagList() []string {
	if c.tags == "" {
		return nil
	}
	return strings.Split(c.tags, ",")
}

func (c *common) options() golist.Options {
	return golist.Options{Tags: c.tagList(), Race: c.race}
}

func repositoryRoot() (string, error) {
	if root := os.Getenv("BUILD_WORKSPACE_DIRECTORY"); root != "" {
		return root, nil
	}
	out, err := exec.Command("git", "rev-parse", "--show-toplevel").Output()
	if err != nil {
		return "", fmt.Errorf("find the repository's root: %w", err)
	}
	return strings.TrimSpace(string(out)), nil
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) error {
	if len(args) == 0 {
		return errors.New("name a command: keys, explain, check, ci or answers")
	}
	root, err := repositoryRoot()
	if err != nil {
		return err
	}
	switch args[0] {
	case "keys":
		return keysCommand(ctx, root, args[1:], stdout, stderr)
	case "explain":
		return explainCommand(ctx, root, args[1:], stdout, stderr)
	case "check":
		return checkCommand(ctx, root, args[1:], stdout, stderr)
	case "ci":
		return ciCommand(ctx, root, args[1:], stdout, stderr)
	case "answers":
		return answersCommand(ctx, root, args[1:], stdout, stderr)
	}
	return fmt.Errorf("unknown command %q: name keys, explain, check, ci or answers", args[0])
}

func compute(ctx context.Context, e *keys.Engine, dir, pkg string, opt golist.Options) (*keys.Result, error) {
	bin, err := golist.Load(ctx, dir, pkg, opt)
	if err != nil {
		return nil, err
	}
	return runIn(ctx, e, dir, bin)
}

func runIn(ctx context.Context, e *keys.Engine, dir string, bin *golist.Binary) (*keys.Result, error) {
	inputs, err := buildInputs(dir)
	if err != nil {
		return nil, err
	}
	in := *e
	in.Settings = append(slices.Clone(e.Settings), inputs...)
	return in.Run(ctx, bin)
}

func printStats(w io.Writer, s keys.Stats) {
	source := "computed"
	if s.KeysFromStore {
		source = "read from the store"
	}
	fmt.Fprintf(w, "testkeys: %d packages, %d of them our own: %d parsed or type-checked, %d summaries read from the store; keys %s; %.1fs", s.Packages, s.Own, s.Analysed, s.FromStore, source, s.Seconds)
	if s.StoreErrors > 0 {
		fmt.Fprintf(w, "; %d store calls failed", s.StoreErrors)
	}
	fmt.Fprintln(w)
}

func keysCommand(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("keys", flag.ContinueOnError)
	var c common
	c.register(fs)
	asJSON := fs.Bool("json", false, "print the keys and the run's counts as JSON")
	decls := fs.Bool("decls", false, "also print the content key of each declaration of the package under test")
	analysed := fs.String("analysed", "", "write to this file the ID of each package the run parsed or type-checked, one per line")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: testkeys keys [flags] <package>")
	}
	st, err := store.Open(c.store)
	if err != nil {
		return err
	}
	e, err := c.engine(st)
	if err != nil {
		return err
	}
	e.NeedGraph = *decls
	res, err := compute(ctx, e, root, fs.Arg(0), c.options())
	if err != nil {
		return err
	}
	if *analysed != "" {
		if err := os.WriteFile(*analysed, []byte(strings.Join(append(slices.Clone(res.Analysed), ""), "\n")), 0o644); err != nil {
			return err
		}
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Tests    []keys.TestKey `json:"tests"`
			Groups   []keys.Group   `json:"groups"`
			Stats    keys.Stats     `json:"stats"`
			Analysed []string       `json:"analysed"`
		}{res.Tests, res.Groups, res.Stats, append([]string{}, res.Analysed...)})
	}
	for _, g := range res.Groups {
		fmt.Fprintf(stdout, "group %s\n", strings.Join(g.Tests, " "))
		for _, j := range g.Vars {
			fmt.Fprintf(stdout, "group joined by %s (%d tests)\n", j.ID, j.Tests)
		}
	}
	for _, t := range res.Tests {
		switch {
		case t.Key == "":
			fmt.Fprintf(stdout, "%s\tnot reusable: %s\n", t.Name, t.Unknown)
		default:
			fmt.Fprintf(stdout, "%s\t%s\n", t.Name, t.Key)
		}
	}
	if *decls {
		dk := res.Graph.DeclKeys()
		for _, s := range res.Summaries {
			if !testPackage(res, s.Path) {
				continue
			}
			for _, d := range s.Decls {
				fmt.Fprintf(stdout, "decl %s\t%s\n", d.ID, dk[d.ID])
			}
		}
	}
	printStats(stderr, res.Stats)
	printLocal(stderr)
	inGroups, largest := 0, 0
	for _, g := range res.Groups {
		inGroups += len(g.Tests)
		largest = max(largest, len(g.Tests))
	}
	fmt.Fprintf(stderr, "testkeys: %d tests, %d with a key; %d groups of top-level tests that share a written variable, %d tests in them, the largest %d\n",
		len(res.Tests), keyed(res.Tests), len(res.Groups), inGroups, largest)
	return nil
}

func testPackage(res *keys.Result, path string) bool {
	for _, s := range res.Summaries {
		if s.Path == path && len(s.Tests) > 0 {
			return true
		}
	}
	return false
}

func explainCommand(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("explain", flag.ContinueOnError)
	var c common
	c.register(fs)
	against := fs.String("against", "", "the commit whose keys are compared")
	at := fs.String("at", "", "the commit whose keys they are compared with (default: the current tree)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *against == "" || fs.NArg() < 1 || fs.NArg() > 2 {
		return errors.New("usage: testkeys explain [flags] -against <commit> [-at <commit>] <package> [test]")
	}
	pkg, only := fs.Arg(0), fs.Arg(1)
	st, err := store.Open(c.store)
	if err != nil {
		return err
	}
	e, err := c.engine(st)
	if err != nil {
		return err
	}
	e.NeedGraph = true
	before, err := computeAt(ctx, e, root, *against, pkg, c.options())
	if err != nil {
		return fmt.Errorf("at %s: %w", *against, err)
	}
	printStats(stderr, before.Stats)
	var after *keys.Result
	if *at == "" {
		after, err = compute(ctx, e, root, pkg, c.options())
	} else {
		after, err = computeAt(ctx, e, root, *at, pkg, c.options())
	}
	if err != nil {
		return err
	}
	printStats(stderr, after.Stats)
	printLocal(stderr)
	return explain(stdout, before, after, only)
}

func explain(w io.Writer, before, after *keys.Result, only string) error {
	old := map[string]keys.TestKey{}
	for _, t := range before.Tests {
		old[t.Name] = t
	}
	found, changed := false, 0
	for _, t := range after.Tests {
		if only != "" && t.Name != only {
			continue
		}
		found = true
		prev, existed := old[t.Name]
		switch {
		case !existed:
			fmt.Fprintf(w, "%s: new test\n", t.Name)
			changed++
			continue
		case t.Key != "" && t.Key == prev.Key:
			if only != "" {
				fmt.Fprintf(w, "%s: key unchanged\n", t.Name)
			}
			continue
		}
		changed++
		fmt.Fprintf(w, "%s: key changed\n", t.Name)
		for _, ch := range keys.Diff(before.Graph.Parts(t.Name), after.Graph.Parts(t.Name)) {
			where := ""
			if d := after.Graph.Decl(ch.What); d != nil && d.File != "" {
				where = " (" + d.File + ")"
			} else if d := before.Graph.Decl(ch.What); d != nil && d.File != "" {
				where = " (" + d.File + ")"
			}
			fmt.Fprintf(w, "  %s %s%s\n", ch.Kind, ch.What, where)
		}
	}
	if only != "" && !found {
		return fmt.Errorf("the package has no test %s", only)
	}
	if only == "" {
		fmt.Fprintf(w, "%d of %d tests changed key\n", changed, len(after.Tests))
	}
	return nil
}

func computeAt(ctx context.Context, e *keys.Engine, root, commit, pkg string, opt golist.Options) (*keys.Result, error) {
	tmp, err := os.MkdirTemp("", "testkeys-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmp)
	tree := filepath.Join(tmp, "tree")
	add := exec.CommandContext(ctx, "git", "worktree", "add", "--detach", "--quiet", tree, commit)
	add.Dir = root
	if out, err := add.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("git worktree add %s: %w: %s", commit, err, strings.TrimSpace(string(out)))
	}
	defer func() {
		remove := exec.Command("git", "worktree", "remove", "--force", tree)
		remove.Dir = root
		_ = remove.Run()
	}()
	return compute(ctx, e, tree, pkg, opt)
}

func checkCommand(ctx context.Context, root string, args []string, stdout, stderr io.Writer) error {
	fs := flag.NewFlagSet("check", flag.ContinueOnError)
	var c common
	c.register(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 1 {
		return errors.New("usage: testkeys check [flags] <package>")
	}
	st, err := store.Open(c.store)
	if err != nil {
		return err
	}
	e, err := c.engine(st)
	if err != nil {
		return err
	}
	e.NeedGraph = true
	stored, err := compute(ctx, e, root, fs.Arg(0), c.options())
	if err != nil {
		return err
	}
	printStats(stderr, stored.Stats)
	fresh := *e
	fresh.Fresh = true
	scratch, err := compute(ctx, &fresh, root, fs.Arg(0), c.options())
	if err != nil {
		return err
	}
	printStats(stderr, scratch.Stats)
	printLocal(stderr)
	differ := compare(stdout, stored, scratch)
	if differ > 0 {
		return fmt.Errorf("%d differences between the keys from the store and the keys from nothing", differ)
	}
	fmt.Fprintf(stdout, "the %d keys from the store equal the keys from nothing\n", len(stored.Tests))
	return nil
}

func compare(w io.Writer, stored, fresh *keys.Result) int {
	differ := 0
	freshSums := map[string][]byte{}
	for _, s := range fresh.Summaries {
		b, _ := json.Marshal(s)
		freshSums[s.Path] = b
	}
	var paths []string
	for _, s := range stored.Summaries {
		b, _ := json.Marshal(s)
		if string(b) != string(freshSums[s.Path]) {
			paths = append(paths, s.Path)
		}
	}
	sort.Strings(paths)
	for _, p := range paths {
		fmt.Fprintf(w, "summary of %s differs\n", p)
		differ++
	}
	freshKeys := map[string]keys.TestKey{}
	for _, t := range fresh.Tests {
		freshKeys[t.Name] = t
	}
	for _, t := range stored.Tests {
		if f := freshKeys[t.Name]; f != t {
			fmt.Fprintf(w, "%s: from the store %q %q, from nothing %q %q\n", t.Name, t.Key, t.Unknown, f.Key, f.Unknown)
			differ++
		}
	}
	if len(stored.Tests) != len(fresh.Tests) {
		fmt.Fprintf(w, "%d tests from the store, %d from nothing\n", len(stored.Tests), len(fresh.Tests))
		differ++
	}
	return differ
}

func keyed(tests []keys.TestKey) int {
	n := 0
	for _, t := range tests {
		if t.Key != "" {
			n++
		}
	}
	return n
}
