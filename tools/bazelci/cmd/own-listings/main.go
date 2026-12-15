// Command own-listings prints each call in a Go file of the checkout that lists the directory its
// test runs in (listings.go). A Go test's data leaves out the files of its package that
// bazel/go/defs.bzl's TEST_EXCLUDED names (its BUILD file and top-level documents), so such a
// listing sees fewer files than the package holds; bazel/test-inventory.sh asks Bazel which Go
// tests compile each file it prints and refuses each one that does not hold its package's
// all_files. It reads TEST_EXCLUDED itself, so the two cannot name different files.
//
// Usage:
//
//	own-listings [--workspace <checkout>]
//
// The checkout defaults to BUILD_WORKSPACE_DIRECTORY, which `bazel run` sets. It reads every Go
// file git tracks there, under testdata too. In each directory where a file names ReadDir,
// Readdir, Walk or Glob, it parses every Go file, since a call in one file reaches a helper or a
// constant of another file of its Go package, and prints one line `listing <path>:<line>` for each
// listing, then `read <n> Go files; parsed <m> in directories that name a listing call`. A tracked
// Go file it cannot read, or one of those it cannot parse, is a scan it cannot vouch for: it names
// each on stderr and exits 1, as it does when git cannot list the checkout's files or
// TEST_EXCLUDED cannot be read. It exits 0 otherwise, and 2 on a wrong usage.
package main

import (
	"bytes"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// testExcludedOf is the list of glob patterns bazel/go/defs.bzl's TEST_EXCLUDED holds: the files
// at a package's top that a Go test's data leaves out. The tool reads the macros' own list, so it
// checks the set they leave out. A list it cannot read, an empty one, or a pattern with a slash
// (one that reaches below the package's top, which the tool does not model) is an error.
func testExcludedOf(workspace string) ([]string, error) {
	const defs = "bazel/go/defs.bzl"
	source, err := os.ReadFile(filepath.Join(workspace, defs))
	if err != nil {
		return nil, err
	}
	list := regexp.MustCompile(`(?m)^TEST_EXCLUDED = \[([^\]]*)\]`).FindSubmatch(source)
	if list == nil {
		return nil, fmt.Errorf("%s holds no line TEST_EXCLUDED = [...]", defs)
	}
	var patterns []string
	for _, quoted := range regexp.MustCompile(`"([^"]*)"`).FindAllSubmatch(list[1], -1) {
		pattern := string(quoted[1])
		if _, err := path.Match(pattern, ""); err != nil || pattern == "" || strings.Contains(pattern, "/") {
			return nil, fmt.Errorf("%s's TEST_EXCLUDED holds %q, not a pattern of a package's top-level names", defs, pattern)
		}
		patterns = append(patterns, pattern)
	}
	if len(patterns) == 0 {
		return nil, fmt.Errorf("%s's TEST_EXCLUDED names no pattern", defs)
	}
	return patterns, nil
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("own-listings", flag.ContinueOnError)
	flags.SetOutput(stderr)
	workspace := flags.String("workspace", os.Getenv("BUILD_WORKSPACE_DIRECTORY"), "the checkout to read")
	if err := flags.Parse(args); err != nil || flags.NArg() != 0 || *workspace == "" {
		fmt.Fprintln(stderr, "usage: own-listings [--workspace <checkout>]")
		return 2
	}
	out, err := exec.Command("git", "-C", *workspace, "ls-files", "-z").Output()
	if err != nil {
		fmt.Fprintf(stderr, "own-listings: git ls-files in %s: %v\n", *workspace, err)
		return 1
	}
	tracked := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
	excluded, err := testExcludedOf(*workspace)
	if err != nil {
		fmt.Fprintf(stderr, "own-listings: %v\n", err)
		return 1
	}
	return report(find(*workspace, tracked, excluded), stdout, stderr)
}

// report prints the listings and the counts, or the files the scan could not read or parse.
func report(result found, stdout, stderr io.Writer) int {
	for _, listing := range result.listings {
		fmt.Fprintf(stdout, "listing %s\n", listing)
	}
	fmt.Fprintf(stdout, "read %d Go files; parsed %d in directories that name a listing call\n", result.read, result.parsed)
	for _, failure := range result.failures {
		fmt.Fprintf(stderr, "own-listings: %s\n", failure)
	}
	if len(result.failures) > 0 {
		fmt.Fprintf(stderr, "own-listings: %d Go files could not be read or parsed, so the scan names no listing of theirs\n", len(result.failures))
		return 1
	}
	return 0
}

// found is each listing, as `<path>:<line>`, in the Go files of tracked; how many Go files were
// read and parsed for listings; and each file that could not be read or parsed, with why.
type found struct {
	listings     []string
	read, parsed int
	failures     []string
}

// find reads the Go files of tracked in workspace; excluded is TEST_EXCLUDED (testExcludedOf).
func find(workspace string, tracked, excluded []string) found {
	packages := map[string]bool{}
	byDirectory := map[string][]string{}
	leftOut := map[string][]string{}
	for _, p := range tracked {
		base := path.Base(p)
		if base == "BUILD.bazel" || base == "BUILD" {
			packages[dirOf(p)] = true
		}
		if strings.HasSuffix(p, ".go") {
			byDirectory[dirOf(p)] = append(byDirectory[dirOf(p)], p)
		}
		if slices.ContainsFunc(excluded, func(pattern string) bool { matched, _ := path.Match(pattern, base); return matched }) {
			leftOut[dirOf(p)] = append(leftOut[dirOf(p)], base)
		}
	}
	var out found
	directories := make([]string, 0, len(byDirectory))
	for directory := range byDirectory {
		directories = append(directories, directory)
	}
	sort.Strings(directories)
	for _, directory := range directories {
		files := byDirectory[directory]
		sort.Strings(files)
		sources := map[string][]byte{}
		candidate := false
		for _, p := range files {
			source, err := os.ReadFile(filepath.Join(workspace, p))
			if err != nil {
				out.failures = append(out.failures, fmt.Sprintf("%s: %v", p, err))
				continue
			}
			out.read++
			sources[p] = source
			for _, word := range listingWords {
				candidate = candidate || bytes.Contains(source, []byte(word))
			}
		}
		if !candidate {
			continue
		}
		// Each Go package of the directory (p and its external test p_test apart), with its
		// constants, each name with every value its files give it.
		fset := token.NewFileSet()
		pathOf := map[*ast.File]string{}
		var packageNames []string
		byPackage := map[string][]*ast.File{}
		constants := map[string]map[string][]string{}
		for _, p := range files {
			source, ok := sources[p]
			if !ok {
				continue
			}
			out.parsed++
			file, err := parser.ParseFile(fset, p, source, 0)
			if err != nil {
				out.failures = append(out.failures, fmt.Sprintf("%s does not parse: %v", p, err))
				continue
			}
			pkg := file.Name.Name
			pathOf[file] = p
			if byPackage[pkg] == nil {
				packageNames = append(packageNames, pkg)
				constants[pkg] = map[string][]string{}
			}
			byPackage[pkg] = append(byPackage[pkg], file)
			for name, value := range constantsOf(file) {
				if !slices.Contains(constants[pkg][name], value) {
					constants[pkg][name] = append(constants[pkg][name], value)
				}
			}
		}
		// A test runs in its Bazel package's directory, the nearest with a BUILD file.
		names := leftOut[bazelPackageOf(directory, packages)]
		for _, pkg := range packageNames {
			found := packageListings(fset, byPackage[pkg], names, constants[pkg])
			for _, file := range byPackage[pkg] {
				for _, line := range found[file] {
					out.listings = append(out.listings, pathOf[file]+":"+strconv.Itoa(line))
				}
			}
		}
	}
	sort.SliceStable(out.listings, func(i, j int) bool { return listingLess(out.listings[i], out.listings[j]) })
	return out
}

// The words a Go file holds where it can list a directory itself; a directory with none is not
// parsed, since a listing through a helper needs the helper's own listing call in the package.
var listingWords = []string{"ReadDir", "Readdir", "Walk", "Glob"}

// listingLess orders `<path>:<line>` by path, then by line as a number.
func listingLess(a, b string) bool {
	pa, la, _ := strings.Cut(a, ":")
	pb, lb, _ := strings.Cut(b, ":")
	if pa != pb {
		return pa < pb
	}
	na, _ := strconv.Atoi(la)
	nb, _ := strconv.Atoi(lb)
	return na < nb
}

func dirOf(p string) string {
	if d := path.Dir(p); d != "." {
		return d
	}
	return ""
}

func bazelPackageOf(directory string, packages map[string]bool) string {
	for {
		if packages[directory] || directory == "" {
			return directory
		}
		directory = dirOf(directory)
	}
}
