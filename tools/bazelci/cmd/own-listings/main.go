// Command own-listings prints each call in a Go file of the checkout that lists the directory its
// test runs in (sourceListings, listings.go). A Go test's data leaves out its package's BUILD file
// and top-level documents (bazel/go/defs.bzl, test_files), so such a listing sees fewer files than
// the package holds; bazel/test-inventory.sh asks Bazel which Go tests compile each file it prints
// and refuses each one that does not hold its package's all_files.
//
// Usage:
//
//	own-listings [--workspace <checkout>]
//
// The checkout defaults to BUILD_WORKSPACE_DIRECTORY, which `bazel run` sets. It reads every Go
// file git tracks there, under testdata too, parses each that names ReadDir, Walk or Glob (and the
// files of its Go package beside it, for their constants), and prints one line `listing
// <path>:<line>` for each listing, then `read <n> Go files; parsed <m> that name a listing call`.
// A tracked Go file it cannot read, or one of those it cannot parse, is a scan it cannot vouch for:
// it names each on stderr and exits 1, as it does when git cannot list the checkout's files. It
// exits 0 otherwise, and 2 on a wrong usage.
package main

import (
	"bytes"
	"flag"
	"fmt"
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

// The files of a package a Go test's data leaves out (bazel/go/defs.bzl, TEST_EXCLUDED).
var leftOutName = regexp.MustCompile(`^(BUILD|BUILD\.bazel|[^/]*\.md)$`)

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
	return report(find(*workspace, tracked), stdout, stderr)
}

// report prints the listings and the counts, or the files the scan could not read or parse.
func report(result found, stdout, stderr io.Writer) int {
	for _, listing := range result.listings {
		fmt.Fprintf(stdout, "listing %s\n", listing)
	}
	fmt.Fprintf(stdout, "read %d Go files; parsed %d that name a listing call\n", result.read, result.parsed)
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

func find(workspace string, tracked []string) found {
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
		if leftOutName.MatchString(base) {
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
		var candidates []string
		for _, p := range files {
			source, err := os.ReadFile(filepath.Join(workspace, p))
			if err != nil {
				out.failures = append(out.failures, fmt.Sprintf("%s: %v", p, err))
				continue
			}
			out.read++
			sources[p] = source
			if bytes.Contains(source, []byte("ReadDir")) || bytes.Contains(source, []byte("Walk")) || bytes.Contains(source, []byte("Glob")) {
				candidates = append(candidates, p)
			}
		}
		if len(candidates) == 0 {
			continue
		}
		// The constants of each Go package of the directory (p and its external test p_test
		// apart), each name with every value its files give it.
		packageOf := map[string]string{}
		constants := map[string]map[string][]string{}
		for _, p := range files {
			source, ok := sources[p]
			if !ok {
				continue
			}
			pkg, declared, err := fileConstants(p, source)
			if err != nil {
				continue
			}
			packageOf[p] = pkg
			if constants[pkg] == nil {
				constants[pkg] = map[string][]string{}
			}
			for name, value := range declared {
				if !slices.Contains(constants[pkg][name], value) {
					constants[pkg][name] = append(constants[pkg][name], value)
				}
			}
		}
		// A test runs in its Bazel package's directory, the nearest with a BUILD file.
		names := leftOut[bazelPackageOf(directory, packages)]
		for _, p := range candidates {
			out.parsed++
			lines, err := sourceListings(p, sources[p], names, constants[packageOf[p]])
			if err != nil {
				out.failures = append(out.failures, fmt.Sprintf("%s does not parse: %v", p, err))
				continue
			}
			for _, line := range lines {
				out.listings = append(out.listings, p+":"+strconv.Itoa(line))
			}
		}
	}
	return out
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
