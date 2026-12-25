// Command testkeys keys each test function of a Go package by what the test can reach and by
// what it used when it ran, so a test needs to run again only when its key changes.
//
//	testkeys keys [flags] <package>
//	testkeys explain [flags] -against <commit> [-at <commit>] [-records <file> | -target <label>] <package> [test]
//	testkeys check [flags] <package>
//	testkeys record [flags] -- <test binary> [<argument>...]
//	testkeys ci [flags] -target <label> -bep <file> -reports <dir> -bazel-query <file> -commit <sha>
//
// keys prints each test's key, or why it has none. explain compares each test's key at -against
// with its key in the current tree, or at -at, and names what changed; with the records of a run
// at -against, from -records or from the stored passes of -target, it also compares the files
// each test used then with the same paths in the tree it compares with. check computes the keys
// from the store and again from nothing and fails when they differ. record runs a test binary
// under strace and writes what each test used: the files and directories it looked for, found
// or not, its environment and the services it connected to. ci writes the shadow report of one
// Bazel Go test target to a CI job's summary and stores a candidate pass for each test function
// that ran and passed, with what it used when the run recorded it; a test function whose result
// Bazel copied from its cache did not run. ci also compares the Go files of each package with
// those Bazel compiles, from the query output -bazel-query names, and takes a package that
// differs as one no test that links it can be keyed by, since the analysis would not see what the
// binary runs. A <package> is a directory from the repository's root, such as
// ./packages/envoy/internal/cistore. Summaries and keys are kept in the store -store names: a
// directory, or the HTTP address of a bazel-remote cache.
//
// Every key also covers the files of the checkout that decide how Bazel builds and runs every Go
// test binary and that no package's files show: the module graph with rules_go's version, the
// patches to rules_go's test main and runner, the Bazel configuration, and the repository's Go test
// macro and wrapper.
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
	"github.com/sjawhar/legion/tools/testkeys/internal/record"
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
	settings listFlag
}

func (c *common) register(fs *flag.FlagSet) {
	fs.StringVar(&c.store, "store", "", "where summaries and keys are kept: a directory or http://host:port of a bazel-remote cache (default: none)")
	fs.StringVar(&c.tags, "tags", "", "comma-separated build tags the test binary is built with")
	fs.Var(&c.settings, "setting", "a build setting the go command does not see, such as a Bazel x_def; repeatable")
}

func (c *common) engine(st store.Store) (*keys.Engine, error) {
	version, err := keys.AnalyserVersion()
	if err != nil {
		return nil, err
	}
	return &keys.Engine{Store: st, Analyser: version, Settings: c.settings}, nil
}

func (c *common) tagList() []string {
	if c.tags == "" {
		return nil
	}
	return strings.Split(c.tags, ",")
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
		return errors.New("name a command: keys, explain, check, record or ci")
	}
	root, err := repositoryRoot()
	if args[0] == "record" && err != nil {
		root, err = os.Getwd()
	}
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
	case "record":
		return recordCommand(ctx, root, args[1:], stdout, stderr)
	case "ci":
		return ciCommand(ctx, root, args[1:], stdout, stderr)
	}
	return fmt.Errorf("unknown command %q: name keys, explain, check, record or ci", args[0])
}

func compute(ctx context.Context, e *keys.Engine, dir, pkg string, tags []string) (*keys.Result, error) {
	bin, err := golist.Load(ctx, dir, pkg, tags)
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

var buildFiles = []string{"MODULE.bazel", "MODULE.bazel.lock", ".bazelrc", "bazel/go/defs.bzl", "bazel/go/test_pipeline.bzl", "bazel/go/wrapper.sh"}

var buildFilePatterns = []string{"patches/rules_go-*.patch", "bazel/patches/rules_go-*.patch"}

func buildInputs(dir string) ([]string, error) {
	files := slices.Clone(buildFiles)
	for _, pattern := range buildFilePatterns {
		matches, err := filepath.Glob(filepath.Join(dir, pattern))
		if err != nil {
			return nil, err
		}
		for _, m := range matches {
			rel, err := filepath.Rel(dir, m)
			if err != nil {
				return nil, err
			}
			files = append(files, filepath.ToSlash(rel))
		}
	}
	sort.Strings(files)
	var out []string
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(f)))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out = append(out, "input "+f+" "+store.Key(string(b)))
	}
	return out, nil
}

func printStats(w io.Writer, s keys.Stats) {
	source := "computed"
	if s.KeysFromStore {
		source = "read from the store"
	}
	fmt.Fprintf(w, "testkeys: %d packages: %d analysed, %d read from the store; keys %s; %.1fs", s.Packages, s.Analysed, s.FromStore, source, s.Seconds)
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
	res, err := compute(ctx, e, root, fs.Arg(0), c.tagList())
	if err != nil {
		return err
	}
	if *asJSON {
		enc := json.NewEncoder(stdout)
		enc.SetIndent("", "  ")
		return enc.Encode(struct {
			Tests  []keys.TestKey `json:"tests"`
			Groups []keys.Group   `json:"groups"`
			Stats  keys.Stats     `json:"stats"`
		}{res.Tests, res.Groups, res.Stats})
	}
	for _, g := range res.Groups {
		fmt.Fprintf(stdout, "group %s\n", strings.Join(g.Tests, " "))
		for _, j := range g.Vars {
			fmt.Fprintf(stdout, "group joined by %s (%d tests)\n", j.ID, j.Tests)
		}
	}
	for _, t := range res.Tests {
		if t.Key == "" {
			fmt.Fprintf(stdout, "%s\tnot reusable: %s\n", t.Name, t.Unknown)
		} else {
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
	recordsPath := fs.String("records", "", "the records file of a run at -against, as testkeys record writes it")
	target := fs.String("target", "", "the Bazel label of the test target whose stored passes hold the records of a run at -against")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *against == "" || fs.NArg() < 1 || fs.NArg() > 2 || *recordsPath != "" && *target != "" {
		return errors.New("usage: testkeys explain [flags] -against <commit> [-at <commit>] [-records <file> | -target <label>] <package> [test]")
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
	var recordOf func(test, key string) (*record.Inputs, string)
	switch {
	case *recordsPath != "":
		recs, err := record.Read(*recordsPath)
		if err != nil {
			return err
		}
		recordOf = func(test, _ string) (*record.Inputs, string) {
			if in := recs.For(test); in != nil {
				return in, ""
			}
			return nil, "the records hold no run of it"
		}
	case *target != "":
		recordOf = func(test, key string) (*record.Inputs, string) {
			return storedInputs(ctx, st, *target, test, key)
		}
	}
	var before *keys.Result
	err = atCommit(ctx, root, *against, func(tree string) error {
		var err error
		before, err = compute(ctx, e, tree, pkg, c.tagList())
		return err
	})
	if err != nil {
		return fmt.Errorf("at %s: %w", *against, err)
	}
	printStats(stderr, before.Stats)
	compareWith := func(tree string) error {
		after, err := compute(ctx, e, tree, pkg, c.tagList())
		if err != nil {
			return err
		}
		printStats(stderr, after.Stats)
		return explain(stdout, before, after, only, recordOf, record.Tree{Root: tree})
	}
	if *at == "" {
		return compareWith(root)
	}
	return atCommit(ctx, root, *at, compareWith)
}

func explain(w io.Writer, before, after *keys.Result, only string, recordOf func(test, key string) (*record.Inputs, string), tree record.Tree) error {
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
		if !existed {
			fmt.Fprintf(w, "%s: new test\n", t.Name)
			changed++
			continue
		}
		var lines []string
		if t.Key == "" || t.Key != prev.Key {
			for _, ch := range keys.Diff(before.Graph.Parts(t.Name), after.Graph.Parts(t.Name)) {
				where := ""
				if d := after.Graph.Decl(ch.What); d != nil && d.File != "" {
					where = " (" + d.File + ")"
				} else if d := before.Graph.Decl(ch.What); d != nil && d.File != "" {
					where = " (" + d.File + ")"
				}
				lines = append(lines, fmt.Sprintf("  %s %s%s", ch.Kind, ch.What, where))
			}
			switch {
			case len(lines) > 0:
			case t.Key == "":
				lines = append(lines, "  not reusable: "+t.Unknown)
			default:
				lines = append(lines, "  the static key changed")
			}
		}
		if recordOf != nil && prev.Key != "" {
			in, why := recordOf(t.Name, prev.Key)
			switch {
			case in == nil:
				lines = append(lines, "  not reusable: "+why)
			case !in.Complete:
				lines = append(lines, "  not reusable: "+in.Reason)
			default:
				changes, _ := record.Compare(in, record.Now{Tree: tree, Env: in.EnvMap(), Services: in.ServiceMap()})
				for _, ch := range changes {
					lines = append(lines, fmt.Sprintf("  %s %s: %s -> %s", ch.Kind, ch.What, stateText(ch.Was), stateText(ch.Now)))
				}
			}
		}
		if len(lines) == 0 {
			if only != "" {
				fmt.Fprintf(w, "%s: key unchanged\n", t.Name)
			}
			continue
		}
		changed++
		fmt.Fprintf(w, "%s: key changed\n", t.Name)
		for _, line := range lines {
			fmt.Fprintln(w, line)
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

func stateText(s string) string {
	if s == "" {
		return "(none)"
	}
	return s
}

func atCommit(ctx context.Context, root, commit string, fn func(tree string) error) error {
	tmp, err := os.MkdirTemp("", "testkeys-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	tree := filepath.Join(tmp, "tree")
	add := exec.CommandContext(ctx, "git", "worktree", "add", "--detach", "--quiet", tree, commit)
	add.Dir = root
	if out, err := add.CombinedOutput(); err != nil {
		return fmt.Errorf("git worktree add %s: %w: %s", commit, err, strings.TrimSpace(string(out)))
	}
	defer func() {
		remove := exec.Command("git", "worktree", "remove", "--force", tree)
		remove.Dir = root
		_ = remove.Run()
	}()
	return fn(tree)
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
	stored, err := compute(ctx, e, root, fs.Arg(0), c.tagList())
	if err != nil {
		return err
	}
	printStats(stderr, stored.Stats)
	fresh := *e
	fresh.Fresh = true
	scratch, err := compute(ctx, &fresh, root, fs.Arg(0), c.tagList())
	if err != nil {
		return err
	}
	printStats(stderr, scratch.Stats)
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
