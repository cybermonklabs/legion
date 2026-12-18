// Command sleeplist judges the repository's Go tests by testsleep's rule: no real-clock sleep past
// the list packages/envoy/internal/lint/testsleep/sleeps.txt, which only gets shorter.
//
// Usage, from anywhere, with the repository's root:
//
//	sleeplist check -root <dir> [-data <dir>] -base <commit> -base-list <file> [-base-seed <file>] [-base-tree <dir>] [-renames <file>]
//	sleeplist check -root <dir> [-data <dir>] -no-base
//	sleeplist census -root <dir>
//
// check reads the scope (testsleep.ReadScope: the modules of go.work and the moves of
// tools/moves/registry), the tree (Scope.Census), the list and the seed at the head, and judges the
// tree against the list (testsleep.Check), a file and the paths the moves carried it to as one, and
// the modules it read (Scope.Coverage): go.work keeps the four the rule was widened to, each module
// gave it a test file, with -data, the directory of a Bazel test's data, each is there too, and no
// map of tools/moves/registry takes a file it reads to a path it does not read. With -base it also
// judges the list against the list and the seed at that commit, which -base-list and -base-seed
// give as files (an absent -base-seed: the base holds no seed), each renamed file's lines against
// the base's lines of its old path, which -renames gives as git diff -M --name-status prints them,
// refusing a rename that takes a file it reads to a path it does not read (Scope.RenamesCovered),
// and, where the base holds #6934's list, the seed against the census of the base's tree, a
// directory that -base-tree names (testsleep.Compare); with -no-base, for a run that has no base,
// it judges the list against the seed alone and says that this proves no shrink-only result.
// Each finding is one line, "<file>:<line>[:<column>]: testsleep: <detail>", on standard error. It
// exits 0 with no finding, 1 with one, and 2 when it cannot read the scope, the tree, the base's
// list, seed or tree, or the renames, when the base holds no list, or when it is used wrongly.
// .github/scripts/check-test-sleeps.sh runs it, as the Bazel test //.github/scripts:check_test_sleeps.
//
// census prints each file that holds a real-clock sleep, "<path> <count>", sorted by path: the
// form of seed.txt.
package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 || args[0] != "check" && args[0] != "census" {
		fmt.Fprintln(stderr, "usage: sleeplist check -root <dir> [-data <dir>] (-base <commit> -base-list <file> [-base-seed <file>] [-base-tree <dir>] [-renames <file>] | -no-base) | sleeplist census -root <dir>")
		return 2
	}
	flags := flag.NewFlagSet("sleeplist "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "the repository's root")
	base := flags.String("base", "", "the change's base commit")
	baseList := flags.String("base-list", "", "the list at the base, as a file")
	baseSeed := flags.String("base-seed", "", "the seed at the base, as a file")
	baseTree := flags.String("base-tree", "", "the base's tree of Go files, as a directory")
	renames := flags.String("renames", "", "the renames between the base and the head, as git diff -M --name-status prints them, as a file")
	data := flags.String("data", "", "the directory of the Bazel test's data, which holds each module root")
	noBase := flags.Bool("no-base", false, "the run has no base")
	if err := flags.Parse(args[1:]); err != nil || *root == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "sleeplist: -root names the repository's root")
		return 2
	}
	scope, err := testsleep.ReadScope(*root)
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist: cannot read the scope:", err)
		return 2
	}
	census, tests, err := scope.Census()
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist: cannot read the tree:", err)
		return 2
	}
	if args[0] == "census" {
		for _, file := range slices.Sorted(maps.Keys(census)) {
			fmt.Fprintf(stdout, "%s %d\n", file, len(census[file]))
		}
		return 0
	}
	if (*base == "") == !*noBase || *noBase && (*baseList != "" || *baseSeed != "" || *baseTree != "" || *renames != "") {
		fmt.Fprintln(stderr, "sleeplist check: give -base <commit> with -base-list, and -base-seed, -base-tree and -renames where the run has them, or -no-base")
		return 2
	}

	list, listErr := readHead(*root, testsleep.ListPath, scope.ParseList)
	seed, seedErr := readHead(*root, testsleep.SeedPath, scope.ParseSeed)
	if listErr != nil || seedErr != nil {
		for _, each := range []struct {
			file string
			err  error
		}{{testsleep.ListPath, listErr}, {testsleep.SeedPath, seedErr}} {
			if each.err != nil {
				fmt.Fprintf(stderr, "%s: testsleep: %v\n", each.file, each.err)
			}
		}
		return 1
	}
	groups := scope.Groups(census)
	findings := testsleep.Check(census, list, seed, groups)
	covered, err := scope.Coverage(tests, *data)
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist: cannot read the tree:", err)
		return 2
	}
	findings = append(findings, covered...)
	if *noBase {
		fmt.Fprintln(stderr, "sleeplist: no base (CI_COMPARISON_KIND=none): the list is judged against the seed alone, which proves no shrink-only result")
		if seed != nil {
			findings = append(findings, testsleep.SeedBound(list, seed, groups)...)
		}
	} else {
		at := testsleep.Base{Commit: *base}
		for _, each := range []struct {
			name string
			text *string
			has  *bool
			from string
		}{{"-base-list", &at.List, &at.HasList, *baseList}, {"-base-seed", &at.Seed, &at.HasSeed, *baseSeed}} {
			if each.from == "" {
				continue
			}
			content, err := os.ReadFile(each.from)
			if err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read %s %s: %v\n", each.name, each.from, err)
				return 2
			}
			*each.text, *each.has = string(content), true
		}
		if *baseTree != "" {
			baseScope, err := testsleep.ReadScope(*baseTree)
			var found map[string][]testsleep.Sleep
			if err == nil {
				found, _, err = baseScope.Census()
			}
			if err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read -base-tree %s: %v\n", *baseTree, err)
				return 2
			}
			at.Census = map[string]int{}
			for file, sleeps := range found {
				at.Census[file] = len(sleeps)
			}
		}
		if *renames != "" {
			content, err := os.ReadFile(*renames)
			if err == nil {
				at.Renames, err = testsleep.ParseRenames(string(content))
			}
			if err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read -renames %s: %v\n", *renames, err)
				return 2
			}
			findings = append(findings, scope.RenamesCovered(at.Renames)...)
		}
		compared, err := testsleep.Compare(list, seed, at, groups)
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist:", err)
			return 2
		}
		findings = append(findings, compared...)
	}
	for _, finding := range findings {
		fmt.Fprintln(stderr, finding)
	}
	if len(findings) > 0 {
		fmt.Fprintf(stderr, "sleeplist: %d findings\n", len(findings))
		return 1
	}
	fmt.Fprintf(stderr, "sleeplist: %d files hold %d real-clock sleeps, each on the list\n", len(census), total(census))
	return 0
}

// readHead reads and parses the file at file, relative to root; a missing file is (zero, nil).
func readHead[T any](root, file string, parse func(string) (T, error)) (T, error) {
	var zero T
	content, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(file)))
	if errors.Is(err, fs.ErrNotExist) {
		return zero, nil
	}
	if err != nil {
		return zero, err
	}
	return parse(string(content))
}

func total(census map[string][]testsleep.Sleep) int {
	sum := 0
	for _, found := range census {
		sum += len(found)
	}
	return sum
}
