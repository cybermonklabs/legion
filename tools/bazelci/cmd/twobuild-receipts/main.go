// Command twobuild-receipts holds the current-build receipts of a two-build run to the commit the
// run tested.
//
//	twobuild-receipts --commit <sha> <directory>...
//
// A two-build run that builds this checkout's envoy-dispatch and dispatch.js inside its own test
// spawn (a `go test -tags twobuild` with no DISPATCH_CURRENT_BUILD, as a local run is) writes a
// receipt for each built file, twobuild-current-build-<uuid>.json, among its evidence
// (twoBuildCurrentBuild in packages/envoy/cmd/dispatch/twobuild_consumption_test.go). The receipt
// names the commit the checkout stood on, which its caller passes as the commit the run tested.
// The declared-build Bazel targets (//packages/envoy/cmd/dispatch:dispatch_twobuild_previous_test
// and :dispatch_twobuild_same_test) write none: this tree's builds are inputs of their action, whose
// digests are in its key. The dispatch_build_test targets build in the spawn and write them.
//
// It reads every receipt below each directory and refuses one that names no commit, one that
// names another commit (which is also what a result served from the cache at another commit
// holds), one whose checkout had changes (a non-empty git status), and one it cannot read. It
// prints a line for each receipt, and exits 0 when it read at least one receipt and refused none,
// 1 when it refused one or found none (a reader that read nothing has checked nothing), and 2 on a
// usage error.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

type receipt struct {
	Schema          int     `json:"schema"`
	Kind            string  `json:"kind"`
	Component       string  `json:"component"`
	Commit          *string `json:"commit"`
	TreeStatusBytes *int    `json:"tree_status_bytes"`
}

var commitPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("twobuild-receipts", flag.ContinueOnError)
	flags.SetOutput(stderr)
	commit := flags.String("commit", "", "the commit the run tested, 40 lowercase hex")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if !commitPattern.MatchString(*commit) {
		fmt.Fprintf(stderr, "twobuild-receipts: --commit %q is no commit: give the run's commit, 40 lowercase hex\n", *commit)
		return 2
	}
	if flags.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: twobuild-receipts --commit <sha> <directory>...")
		return 2
	}
	var read, refused int
	for _, root := range flags.Args() {
		err := filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if entry.IsDir() || !strings.HasPrefix(entry.Name(), "twobuild-current-build-") || !strings.HasSuffix(entry.Name(), ".json") {
				return nil
			}
			read++
			if problem := check(path, *commit); problem != "" {
				refused++
				fmt.Fprintf(stdout, "refused %s: %s\n", path, problem)
			} else {
				fmt.Fprintf(stdout, "bound %s: it names commit %s, the run's\n", path, *commit)
			}
			return nil
		})
		if err != nil {
			fmt.Fprintf(stderr, "twobuild-receipts: reading %s: %v\n", root, err)
			return 1
		}
	}
	switch {
	case read == 0:
		fmt.Fprintf(stdout, "twobuild-receipts: found no current-build receipt below %s, so no receipt is bound to %s\n", strings.Join(flags.Args(), " "), *commit)
		return 1
	case refused > 0:
		fmt.Fprintf(stdout, "twobuild-receipts: refused %d of %d receipt(s)\n", refused, read)
		return 1
	}
	fmt.Fprintf(stdout, "twobuild-receipts: %d receipt(s), each bound to %s\n", read, *commit)
	return 0
}

func check(path, commit string) string {
	content, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	var r receipt
	decoder := json.NewDecoder(bytes.NewReader(content))
	if err := decoder.Decode(&r); err != nil {
		return "it is no JSON receipt: " + err.Error()
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return "it holds more than one JSON value"
	}
	switch {
	case r.Schema != 1 || r.Kind != "current-build":
		return fmt.Sprintf("it is schema %d kind %q, not schema 1 kind \"current-build\"", r.Schema, r.Kind)
	case r.Commit == nil || *r.Commit == "":
		return fmt.Sprintf("it names no commit, so its %s build is bound to none", r.Component)
	case *r.Commit != commit:
		return fmt.Sprintf("it names commit %s, and the run tested %s: its %s build is evidence of that other commit", *r.Commit, commit, r.Component)
	case r.TreeStatusBytes == nil:
		return "it records no tree status, so whether its checkout had changes is unknown"
	case *r.TreeStatusBytes != 0:
		return fmt.Sprintf("its checkout had changes (git status held %d bytes), so it built more than commit %s", *r.TreeStatusBytes, commit)
	}
	return ""
}
