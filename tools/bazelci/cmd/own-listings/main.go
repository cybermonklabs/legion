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
// files beside it, for their constants), and prints one line `listing <path>:<line>` for each
// listing, then `read <n> Go files; parsed <m> that name a listing call, <k> of which do not parse;
// <u> could not be read`. It exits 0, 1 when git cannot list the checkout's files, and 2 on a wrong
// usage.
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
	result := find(*workspace, tracked)
	for _, listing := range result.listings {
		fmt.Fprintf(stdout, "listing %s\n", listing)
	}
	fmt.Fprintf(stdout, "read %d Go files; parsed %d that name a listing call, %d of which do not parse; %d could not be read\n",
		result.read, result.parsed, result.unparsed, result.unreadable)
	return 0
}

// found is each listing, as `<path>:<line>`, in the Go files of tracked, and how many Go files were
// read, parsed for listings, not parsed, and not read.
type found struct {
	listings                           []string
	read, parsed, unparsed, unreadable int
}

func find(workspace string, tracked []string) found {
	packages := map[string]bool{}
	byDirectory := map[string][]string{}
	for _, p := range tracked {
		base := path.Base(p)
		if base == "BUILD.bazel" || base == "BUILD" {
			packages[dirOf(p)] = true
		}
		if strings.HasSuffix(p, ".go") {
			byDirectory[dirOf(p)] = append(byDirectory[dirOf(p)], p)
		}
	}
	leftOut := map[string][]string{}
	for _, p := range tracked {
		if leftOutName.MatchString(path.Base(p)) {
			leftOut[dirOf(p)] = append(leftOut[dirOf(p)], path.Base(p))
		}
	}
	var out found
	directories := make([]string, 0, len(byDirectory))
	for directory := range byDirectory {
		directories = append(directories, directory)
	}
	sort.Strings(directories)
	for _, directory := range directories {
		sources := map[string][]byte{}
		var candidates []string
		for _, p := range byDirectory[directory] {
			source, err := os.ReadFile(filepath.Join(workspace, p))
			if err != nil {
				out.unreadable++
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
		constants := map[string]string{}
		for p, source := range sources {
			declared, err := fileConstants(p, source)
			if err != nil {
				continue
			}
			for name, value := range declared {
				constants[name] = value
			}
		}
		// A test runs in its Bazel package's directory, the nearest with a BUILD file.
		names := leftOut[packageOf(directory, packages)]
		sort.Strings(candidates)
		for _, p := range candidates {
			out.parsed++
			lines, err := sourceListings(p, sources[p], names, constants)
			if err != nil {
				out.unparsed++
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

func packageOf(directory string, packages map[string]bool) string {
	for {
		if packages[directory] || directory == "" {
			return directory
		}
		directory = dirOf(directory)
	}
}
