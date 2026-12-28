package main

import (
	"bytes"
	"cmp"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/testsleep"
)

const usage = "usage: sleeplist check -root <dir> [-base <commit>] [-moves <file>] | sleeplist prune -root <dir> | sleeplist census -root <dir>"

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		if dir, ok := os.LookupEnv("TESTSLEEP_PACKAGE"); ok {
			return packageTest(dir, stderr)
		}
	}
	if len(args) == 0 || args[0] != "check" && args[0] != "prune" && args[0] != "census" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	flags := flag.NewFlagSet("sleeplist "+args[0], flag.ContinueOnError)
	flags.SetOutput(stderr)
	root := flags.String("root", "", "the repository's root")
	var base, moves *string
	if args[0] == "check" {
		base = flags.String("base", "", "the change's base, a commit of the checkout")
		moves = flags.String("moves", "", "the maps since the base in the order they apply, as a file")
	}
	if err := flags.Parse(args[1:]); err != nil || *root == "" || flags.NArg() > 0 {
		fmt.Fprintln(stderr, "sleeplist: -root names the repository's root")
		return 2
	}
	switch args[0] {
	case "census":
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
	case "prune":
		changes, err := testsleep.Prune(*root)
		for _, change := range changes {
			fmt.Fprintln(stdout, change)
		}
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist prune:", err)
			return 2
		}
		return 0
	}
	if *moves != "" && *base == "" {
		fmt.Fprintln(stderr, "sleeplist check: -moves gives the maps since -base, which it needs")
		return 2
	}
	judged := testsleep.Run{Root: *root}
	if *moves != "" {
		content, err := os.ReadFile(*moves)
		if err != nil {
			fmt.Fprintf(stderr, "sleeplist: cannot read -moves %s: %v\n", *moves, err)
			return 2
		}
		judged.Moves = string(content)
	}
	if *base != "" {
		at, err := baseOf(*root, *base)
		if err != nil {
			fmt.Fprintln(stderr, "sleeplist:", err)
			return 2
		}
		judged.Base = at
	}
	report, err := judged.Judge()
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist:", err)
		return 2
	}
	return result(report, stderr)
}

func baseOf(root, commit string) (*testsleep.Base, error) {
	listing, err := git(root, "ls-tree", "-r", "-z", "--full-tree", commit)
	if err != nil {
		return nil, fmt.Errorf("cannot list the base %s: %w", commit, err)
	}
	at := &testsleep.Base{Commit: commit, Lists: map[string]string{}}
	for _, entry := range strings.Split(strings.TrimSuffix(string(listing), "\x00"), "\x00") {
		meta, file, ok := strings.Cut(entry, "\t")
		fields := strings.Fields(meta)
		if !ok || len(fields) != 3 || fields[1] != "blob" {
			continue
		}
		listed := path.Base(file) == testsleep.ListName && !slices.Contains(strings.Split(file, "/"), "testdata")
		if !listed && file != testsleep.CentralList && file != testsleep.SeedPath {
			continue
		}
		content, err := git(root, "cat-file", "blob", fields[2])
		if err != nil {
			return nil, fmt.Errorf("cannot read %s at the base %s: %w", file, commit, err)
		}
		switch file {
		case testsleep.CentralList:
			at.Central, at.HasCentral = string(content), true
		case testsleep.SeedPath:
			at.Seed, at.HasSeed = string(content), true
		default:
			at.Lists[file] = string(content)
		}
	}
	return at, nil
}

func git(root string, args ...string) ([]byte, error) {
	var stderr bytes.Buffer
	command := exec.Command("git", append([]string{"-C", root}, args...)...)
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

func packageTest(dir string, stderr io.Writer) int {
	srcdir, workspace := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR")), os.Getenv("TEST_WORKSPACE")
	if srcdir == "" || workspace == "" {
		fmt.Fprintln(stderr, "sleeplist: TESTSLEEP_PACKAGE is set outside bazel test, which sets TEST_SRCDIR and TEST_WORKSPACE")
		return 2
	}
	report, err := testsleep.JudgePackage(filepath.Join(srcdir, workspace), dir, os.Getenv("TESTSLEEP_LIST"), commaList(os.Getenv("TESTSLEEP_STRAYS")), commaList(os.Getenv("TESTSLEEP_DIRS")), commaList(os.Getenv("TESTSLEEP_HELPERS")), commaList(os.Getenv("TESTSLEEP_SUBPACKAGES")))
	if err != nil {
		fmt.Fprintln(stderr, "sleeplist:", err)
		return 2
	}
	return result(report, stderr)
}

func commaList(text string) []string {
	if text == "" {
		return nil
	}
	return strings.Split(text, ",")
}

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
	fmt.Fprintf(stderr, "sleeplist: %d files hold %d real-clock sleeps, each on its package's list\n", report.Files, report.Sleeps)
	return 0
}
