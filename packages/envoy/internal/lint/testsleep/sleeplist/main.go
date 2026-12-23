// Command sleeplist judges the repository's Go tests by testsleep's rule: no real-clock sleep past
// the list packages/envoy/internal/lint/testsleep/sleeps.txt, which only gets shorter.
//
// Usage:
//
//	sleeplist check -root <dir> [-base <name> -base-list <file> [-base-seed <file>] [-moves <file>]]
//	sleeplist census -root <dir>
//	sleeplist rows -dir <dir> [-subpackages <dir,...>] -list <file> -out <file>
//	sleeplist, as a package's go_sleep_test
//
// check judges the checkout whose root is root as a whole (testsleep.Run): each file against the
// list's lines for it, and the list and the seed by their form and, with -base-list, against the
// list and the seed at a change's base, which -base-list and -base-seed give as files (no
// -base-seed: the base holds no seed) and -base names in findings, through the maps since the base
// that -moves gives in the order they apply, as @moves_since_base's moves.json holds them (no
// -moves: no map); without -base-list, the list against the seed alone, which proves no
// shrink-only result.
//
// census prints each file the rule reads that holds a real-clock sleep, "<path> <count>", sorted by
// path: the form of seed.txt. Run over a checkout of a change's base, it gives the census the
// first seed was bound by.
//
// rows writes to -out the lines of the list -list whose file is in the Bazel package whose
// directory is -dir ("." for the root package) and whose subpackages, the packages directly below
// it, -subpackages names, comma-separated (testsleep.Rows): the slice a package's sleep test judges
// its files against, which Bazel cuts for each package
// (packages/envoy/internal/lint/testsleep/defs.bzl).
//
// With no arguments, under bazel test, it is the sleep test of one package, which
// packages/envoy/internal/lint/testsleep/defs.bzl declares in each package that holds a Go file, in
// its own directory or in a subdirectory that no package of its own holds: TESTSLEEP_PACKAGE names
// the package's directory, TESTSLEEP_ROWS its rows as a path of the test's runfiles,
// TESTSLEEP_DIRS the directories of its Go files and TESTSLEEP_HELPERS those of them whose non-test
// Go files the test took, each comma-separated (testsleep.JudgePackage).
//
// Each finding is one line, "<file>[:<line>[:<column>]]: testsleep: <detail>", on standard error.
// It exits 0 with no finding, 1 with one, and 2 when it cannot read the tree, a map, the rows or
// the base's list or seed, when the base's list is neither of the list's forms, or when it is used
// wrongly.
package main

import (
	"cmp"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/testsleep"
)

const usage = "usage: sleeplist check -root <dir> [-base <name> -base-list <file> [-base-seed <file>] [-moves <file>]] | sleeplist census -root <dir> | sleeplist rows -dir <dir> [-subpackages <dir,...>] -list <file> -out <file>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		if dir, ok := os.LookupEnv("TESTSLEEP_PACKAGE"); ok {
			return packageTest(dir, stderr)
		}
	}
	if len(args) == 0 || args[0] != "check" && args[0] != "census" && args[0] != "rows" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("sleeplist "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	if args[0] == "rows" {
		dir := flags.String("dir", "", "the package's directory, relative to the repository root, . for the root package")
		subpackages := flags.String("subpackages", "", "the packages directly below it, comma-separated")
		list := flags.String("list", "", "the list, as a file")
		out := flags.String("out", "", "the file it writes")
		if err := flags.Parse(args[1:]); err != nil || *dir == "" || *list == "" || *out == "" || flags.NArg() > 0 {
			fmt.Fprintln(stderr, usage)
			return 2
		}
		content, err := os.ReadFile(*list)
		if err == nil {
			err = os.WriteFile(*out, []byte(testsleep.Rows(string(content), *dir, commaList(*subpackages))), 0o644)
		}
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist rows:", err)
			return 2
		}
		return 0
	}
	root := flags.String("root", "", "the repository's root")
	var base, baseList, baseSeed, baseMoves *string
	if args[0] == "check" {
		base = flags.String("base", "", "the change's base, as findings name it")
		baseList = flags.String("base-list", "", "the list at the base, as a file")
		baseSeed = flags.String("base-seed", "", "the seed at the base, as a file")
		baseMoves = flags.String("moves", "", "the maps since the base in the order they apply, as a file")
	}
	if err := flags.Parse(args[1:]); err != nil || *root == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "sleeplist: -root names the repository's root")
		return 2
	}
	if args[0] == "census" {
		tree, err := testsleep.ReadScope(*root)
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist: cannot read the tree:", err)
			return 2
		}
		census, err := tree.Census(tree.ReadFiles())
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist: cannot read the tree:", err)
			return 2
		}
		for _, file := range slices.Sorted(maps.Keys(census)) {
			fmt.Fprintf(stdout, "%s %d\n", file, len(census[file]))
		}
		return 0
	}
	if (*base == "") != (*baseList == "") || (*baseSeed != "" || *baseMoves != "") && *baseList == "" {
		fmt.Fprintln(stderr, "sleeplist check: give -base <name> with -base-list <file>, and -base-seed <file> and -moves <file> where the base holds a seed or maps came since, or none of them for a run with no base")
		return 2
	}
	judged := testsleep.Run{Root: *root}
	if *baseMoves != "" {
		content, err := os.ReadFile(*baseMoves)
		if err != nil {
			fmt.Fprintf(stderr, "sleeplist: cannot read -moves %s: %v\n", *baseMoves, err)
			return 2
		}
		judged.Moves = string(content)
	}
	if *baseList != "" {
		at := testsleep.Base{Commit: *base}
		for _, each := range []struct {
			name, from string
			text       *string
			has        *bool
		}{{"-base-list", *baseList, &at.List, &at.HasList}, {"-base-seed", *baseSeed, &at.Seed, &at.HasSeed}} {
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
		judged.Base = &at
	}
	report, err := judged.Judge()
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist:", err)
		return 2
	}
	return result(report, stderr)
}

// packageTest is the sleep test of the package whose directory is dir, as Bazel runs it: it judges
// the package's files in the test's runfiles against its rows (testsleep.JudgePackage).
func packageTest(dir string, stderr io.Writer) int {
	srcdir, workspace := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR")), os.Getenv("TEST_WORKSPACE")
	if srcdir == "" || workspace == "" {
		fmt.Fprintln(stderr, "sleeplist: TESTSLEEP_PACKAGE is set outside bazel test, which sets TEST_SRCDIR and TEST_WORKSPACE")
		return 2
	}
	data := filepath.Join(srcdir, workspace)
	rows, err := os.ReadFile(filepath.Join(data, filepath.FromSlash(os.Getenv("TESTSLEEP_ROWS"))))
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist: cannot read the package's rows:", err)
		return 2
	}
	report, err := testsleep.JudgePackage(data, dir, string(rows), commaList(os.Getenv("TESTSLEEP_DIRS")), commaList(os.Getenv("TESTSLEEP_HELPERS")))
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist:", err)
		return 2
	}
	return result(report, stderr)
}

// commaList answers the items of a comma-separated list, none for "".
func commaList(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(text, ",")
}

// result prints the report's notes and findings, and its census where it found nothing, and
// answers the exit code: 1 with a finding, 0 without.
func result(report testsleep.Report, stderr io.Writer) int {
	for _, note := range report.Notes {
		fmt.Fprintln(stderr, "sleeplist:", note)
	}
	for _, finding := range report.Findings {
		fmt.Fprintln(stderr, finding)
	}
	if len(report.Findings) > 0 {
		fmt.Fprintf(stderr, "sleeplist: %d findings\n", len(report.Findings))
		return 1
	}
	fmt.Fprintf(stderr, "sleeplist: %d files hold %d real-clock sleeps, each on the list\n", report.Files, report.Sleeps)
	return 0
}
