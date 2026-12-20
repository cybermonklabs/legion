// Command sleeplist judges the repository's Go tests by testsleep's rule: no real-clock sleep past
// the list packages/envoy/internal/lint/testsleep/sleeps.txt, which only gets shorter.
//
// Usage, from anywhere, with the repository's root, a git checkout:
//
//	sleeplist check -root <dir> [-data <dir>] -base <commit> -base-list <file> -base-tree <dir> -base-files <file> [-base-seed <file>] [-renames <file>] [-entry <commit> -entry-list <file> -entry-seed <file> -entry-tree <dir> -entry-files <file> -entry-renames <file> -after-entry-renames <file> [-census <commit> -census-tree <dir> -census-files <file>]]
//	sleeplist check -root <dir> [-data <dir>] -no-base
//	sleeplist census -root <dir>
//
// check reads the head's tree (testsleep.ReadScope: its files, the modules of go.work, and the maps
// of tools/moves/registry in the order HEAD's first-parent history adds them, which it reads with
// git), the list and the seed at the head, and judges the tree against the list (testsleep.Check),
// a file and the paths the head's maps took it to as one, and the modules it read
// (Scope.Coverage): go.work keeps the four the rule was widened to, each module gave it a test
// file, and, with -data, the directory of a Bazel test's data, each is there too. With -base it
// reads the base's tree too: -base-files lists its paths as git ls-tree -r --name-only prints
// them, and -base-tree holds its go.work, go.mod files and maps (and, at the list's first
// expansion, the seed's files). It composes the relation from the base to the head over each file
// the rule read at the base: the maps the base did not hold, in apply order, and the renames git
// reports, which -renames gives as git diff -M --name-status prints them (Scope.CarryFrom). It
// counts each sleep where the relation put it, refuses each such place the head does not read
// (Scope.Unread), and judges the list against the list and the seed at that commit, which
// -base-list and -base-seed give as files (an absent -base-seed: the base holds no seed), and,
// where the base holds #6934's list, the seed against the census of the base's tree
// (testsleep.Compare). With -entry, in a merged range whose base holds #6934's list, that first
// expansion is the entry's own: the list and the seed at the entry, which -entry-list and
// -entry-seed give as files, are judged against the base along the relation from the base to the
// entry (its tree, which -entry-files and -entry-tree give as -base-files and -base-tree give the
// base's, and git's renames, -entry-renames), the entry's seed against the census of the tree it was
// merged onto (-census, -census-files and -census-tree, in the same form; the base's tree where
// -census is absent), and the head's list and seed against the entry's, which only get shorter,
// along the relation from the entry to the head (-after-entry-renames). It reads the moved files'
// sleeps at the base with git, and refuses a
// change whose move group lost a sleep while a new file the rule does not read holds one
// (Scope.Unrecorded). With -no-base, for a run that has no base, it judges the list against the
// seed alone and says that this proves no shrink-only result. Each finding is one line,
// "<file>:<line>[:<column>]: testsleep: <detail>", on standard error. It exits 0 with no finding,
// 1 with one, and 2 when it cannot read the trees, their maps' order, the base's list, seed or
// moved files, or the renames, when the base holds no list, or when it is used wrongly.
// .github/scripts/check-test-sleeps.sh runs it, as the Bazel test //.github/scripts:check_test_sleeps.
//
// census prints each file the rule reads that holds a real-clock sleep, "<path> <count>", sorted by
// path: the form of seed.txt.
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
		fmt.Fprintln(stderr, "usage: sleeplist check -root <dir> [-data <dir>] (-base <commit> -base-list <file> -base-tree <dir> -base-files <file> [-base-seed <file>] [-renames <file>] [-entry <commit> -entry-list <file> -entry-seed <file> -entry-tree <dir> -entry-files <file> -entry-renames <file> -after-entry-renames <file> [-census <commit> -census-tree <dir> -census-files <file>]] | -no-base) | sleeplist census -root <dir>")
		return 2
	}
	flags := flag.NewFlagSet("sleeplist "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "the repository's root, a git checkout")
	base := flags.String("base", "", "the change's base commit")
	baseList := flags.String("base-list", "", "the list at the base, as a file")
	baseSeed := flags.String("base-seed", "", "the seed at the base, as a file")
	baseTree := flags.String("base-tree", "", "the base's go.work, go.mod files and maps, as a directory")
	baseFiles := flags.String("base-files", "", "the base's paths, as git ls-tree -r --name-only prints them, as a file")
	renames := flags.String("renames", "", "the renames between the base and the head, as git diff -M --name-status prints them, as a file")
	entry := flags.String("entry", "", "in a merged range whose base holds #6934's list, the first first-parent entry that adds the seed")
	entryList := flags.String("entry-list", "", "the list at that entry, as a file")
	entrySeed := flags.String("entry-seed", "", "the seed at that entry, as a file")
	entryTree := flags.String("entry-tree", "", "that entry's go.work, go.mod files and maps, as a directory")
	entryFiles := flags.String("entry-files", "", "that entry's paths, as git ls-tree -r --name-only prints them, as a file")
	entryRenames := flags.String("entry-renames", "", "the renames between the base and that entry, as git diff -M --name-status prints them, as a file")
	afterEntryRenames := flags.String("after-entry-renames", "", "the renames between that entry and the head, as git diff -M --name-status prints them, as a file")
	censusAt := flags.String("census", "", "the commit that entry was merged onto, where it is not the base")
	censusTree := flags.String("census-tree", "", "that commit's go.work, go.mod files, maps and seed's files, as a directory")
	censusFiles := flags.String("census-files", "", "that commit's paths, as git ls-tree -r --name-only prints them, as a file")
	data := flags.String("data", "", "the directory of the Bazel test's data, which holds each module root")
	noBase := flags.Bool("no-base", false, "the run has no base")
	if err := flags.Parse(args[1:]); err != nil || *root == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "sleeplist: -root names the repository's root")
		return 2
	}
	head, err := readTree(*root, "HEAD", "", func(order []string) (testsleep.Scope, error) { return testsleep.ReadScope(*root, order) })
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist: cannot read the head's tree:", err)
		return 2
	}
	if args[0] == "census" {
		census, _, err := head.Census(head.ReadFiles())
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist: cannot read the tree:", err)
			return 2
		}
		for _, file := range slices.Sorted(maps.Keys(census)) {
			fmt.Fprintf(stdout, "%s %d\n", file, len(census[file]))
		}
		return 0
	}
	entryFlags := []string{*entry, *entryList, *entrySeed, *entryTree, *entryFiles, *entryRenames, *afterEntryRenames}
	entryGiven := slices.ContainsFunc(entryFlags, func(value string) bool { return value != "" })
	censusGiven := *censusAt != "" || *censusTree != "" || *censusFiles != ""
	withBase := *baseList != "" || *baseSeed != "" || *baseTree != "" || *baseFiles != "" || *renames != "" || entryGiven || censusGiven
	if *noBase == (*base != "") || *noBase && withBase || *base != "" && (*baseList == "" || *baseTree == "" || *baseFiles == "") ||
		entryGiven && slices.Contains(entryFlags, "") ||
		censusGiven && (!entryGiven || *censusAt == "" || *censusTree == "" || *censusFiles == "") {
		fmt.Fprintln(stderr, "sleeplist check: give -base <commit> with -base-list, -base-tree and -base-files, -base-seed and -renames where the run has them, every -entry flag where a merged range adds the seed, and -census with -census-tree and -census-files where that entry was merged onto another commit than the base; or -no-base")
		return 2
	}

	files := head.ReadFiles()
	var since *testsleep.Since
	var carry testsleep.Carry
	var baseScope testsleep.Scope
	if *base != "" {
		baseScope, err = readBase(*root, *base, *baseTree, *baseFiles)
		if err != nil {
			fmt.Fprintf(stderr, "sleeplist: cannot read the base's tree %s: %v\n", *baseTree, err)
			return 2
		}
		renamed, err := readRenames(*renames)
		if err != nil {
			fmt.Fprintf(stderr, "sleeplist: cannot read -renames %s: %v\n", *renames, err)
			return 2
		}
		relation := testsleep.SinceBase(head, baseScope, renamed)
		since = &relation
		carry = head.CarryFrom(relation)
		files = slices.Compact(slices.Sorted(slices.Values(append(files, carry.Carried()...))))
	}
	census, tests, err := head.Census(files)
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist: cannot read the tree:", err)
		return 2
	}

	list, listErr := readHead(*root, testsleep.ListPath, head.ParseList)
	seed, seedErr := readHead(*root, testsleep.SeedPath, head.ParseSeed)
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
	groups := head.Groups(since)
	findings := testsleep.Check(census, list, seed, groups)
	findings = append(findings, head.Coverage(tests, *data)...)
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
		at.CensusAt = *base
		censusScope, censusDir := baseScope, "-base-tree "+*baseTree
		if *censusAt != "" {
			at.CensusAt, censusDir = *censusAt, "-census-tree "+*censusTree
			if censusScope, err = readBase(*root, *censusAt, *censusTree, *censusFiles); err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read %s: %v\n", censusDir, err)
				return 2
			}
		}
		found, _, err := censusScope.Census(censusScope.ReadFiles())
		if err != nil {
			fmt.Fprintf(stderr, "sleeplist: cannot read %s: %v\n", censusDir, err)
			return 2
		}
		at.Census = map[string]int{}
		for file, sleeps := range found {
			at.Census[file] = len(sleeps)
		}
		findings = append(findings, head.Unread(carry)...)
		judged := []judgment{{list, seed, at, groups}}
		if *entry != "" {
			entryScope, err := readBase(*root, *entry, *entryTree, *entryFiles)
			if err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read the entry's tree %s: %v\n", *entryTree, err)
				return 2
			}
			toEntry, err := readRenames(*entryRenames)
			if err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read -entry-renames %s: %v\n", *entryRenames, err)
				return 2
			}
			afterEntry, err := readRenames(*afterEntryRenames)
			if err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read -after-entry-renames %s: %v\n", *afterEntryRenames, err)
				return 2
			}
			entryLines, entrySeeded, was, err := readEntry(entryScope, *entry, *entryList, *entrySeed)
			if err != nil {
				fmt.Fprintf(stderr, "sleeplist: cannot read the list and the seed at the entry %s: %v\n", *entry, err)
				return 2
			}
			sinceBase, sinceEntry := testsleep.SinceBase(entryScope, baseScope, toEntry), testsleep.SinceBase(head, entryScope, afterEntry)
			judged = []judgment{
				{entryLines, entrySeeded, at, entryScope.Groups(&sinceBase)},
				{list, seed, was, head.Groups(&sinceEntry)},
			}
		}
		for _, each := range judged {
			compared, err := testsleep.Compare(each.list, each.seed, each.base, each.groups)
			if err != nil {
				fmt.Fprintln(stderr, "sleeplist:", err)
				return 2
			}
			findings = append(findings, compared...)
		}
		moved, err := baseSleeps(*root, *base, carry.MovedFiles())
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist: cannot read the base's moved files:", err)
			return 2
		}
		unrecorded, err := head.Unrecorded(carry, moved, census)
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist: cannot read the tree:", err)
			return 2
		}
		findings = append(findings, unrecorded...)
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

// readTree reads a tree whose maps are those of the registry at dir ("" for root), ordered as the
// first-parent history of commit adds them, which the git repository at root holds; read builds
// the tree from that order.
func readTree(root, commit, dir string, read func([]string) (testsleep.Scope, error)) (testsleep.Scope, error) {
	if dir == "" {
		dir = root
	}
	ids, err := testsleep.RegistryIDs(dir)
	if err != nil {
		return testsleep.Scope{}, err
	}
	order, err := ordered(root, commit, "", ids)
	if err != nil {
		return testsleep.Scope{}, err
	}
	return read(order)
}

// readBase reads the tree of commit as ReadBaseScope does: files names a file of its paths, and
// dir holds its go.work, go.mod files and maps.
func readBase(root, commit, dir, files string) (testsleep.Scope, error) {
	paths, err := os.ReadFile(files)
	if err != nil {
		return testsleep.Scope{}, err
	}
	return readTree(root, commit, dir, func(order []string) (testsleep.Scope, error) {
		return testsleep.ReadBaseScope(dir, string(paths), order)
	})
}

// judgment is a list and a seed, the base testsleep.Compare judges them against, and the groups of
// the relation from that base to the list's own commit.
type judgment struct {
	list   []testsleep.Line
	seed   testsleep.Seed
	base   testsleep.Base
	groups *testsleep.Groups
}

// readRenames reads the renames in file, as git diff -M --name-status prints them; "" names none.
func readRenames(file string) (map[string]string, error) {
	if file == "" {
		return map[string]string{}, nil
	}
	content, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	return testsleep.ParseRenames(string(content))
}

// readEntry reads the list and the seed at the entry commit, whose tree is scope, from the files
// list and seed: parsed, to be judged themselves, and as a base, for the head's list and seed to be
// judged against.
func readEntry(scope testsleep.Scope, commit, list, seed string) ([]testsleep.Line, testsleep.Seed, testsleep.Base, error) {
	listText, err := os.ReadFile(list)
	if err != nil {
		return nil, nil, testsleep.Base{}, err
	}
	seedText, err := os.ReadFile(seed)
	if err != nil {
		return nil, nil, testsleep.Base{}, err
	}
	lines, err := scope.ParseList(string(listText))
	if err != nil {
		return nil, nil, testsleep.Base{}, fmt.Errorf("%s: %w", testsleep.ListPath, err)
	}
	seeded, err := scope.ParseSeed(string(seedText))
	if err != nil {
		return nil, nil, testsleep.Base{}, fmt.Errorf("%s: %w", testsleep.SeedPath, err)
	}
	return lines, seeded, testsleep.Base{Commit: commit, List: string(listText), Seed: string(seedText), HasList: true, HasSeed: true}, nil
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
