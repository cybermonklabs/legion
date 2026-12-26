// Package convert turns the raw lines a recorded Go test binary wrote into the records of
// tools/reuse.
//
// Each process of a recorded run writes a raw file of its own and numbers declarations in an
// index space of its own. So a mark is resolved against the package lines of its own file alone,
// and the marks no test held join the records of the tests of their own file alone. Each test line
// becomes one record: its unit is the test, each question names a declaration the test marked, and
// each answer is the hash the package line gives that declaration.
//
// A unit is named by the target, the package the test belongs to, and one part for each test above
// it with its own last. The parts come from the run, which knows where each subtest sits, so a
// subtest whose own name holds a slash is not the test a nesting of that name would be.
//
// The answers of a run come from one of two places. A run given no answers file is answered by
// the binary itself, which can hash only each declaration's own syntax: that hash stays as it is
// when a constant, a type or a struct field the declaration refers to moves, so no such record
// may ever be reused. A run given the answers file of its commit is answered by the content key
// of each declaration, which closes over everything the declaration mentions, and a mark the
// file does not answer leaves that record incomplete rather than answering it loosely. Such a
// run also asks one question no mark names: what the binary ran before any test.
//
// Missing names what a Go test can use and no answer of this converter yet covers, and holds a
// record incomplete while it names anything. A record that misses something of its own is
// incomplete too: where its raw file was not read whole, a mark names no declaration of a package
// line, the test line names no package, the test marked no declaration of its own, or the run holds
// two test lines of the test. The notes name each such cause; they do not repeat what every record of
// the run misses alike, and they quote nothing a raw file holds but the names of tests and
// declarations, because they go to the log of a public run.
//
// A test that skipped itself ended as neither a pass, because its body did not run to its end, nor
// a failure, and the core has no kind for it. Its record holds the value skip and is incomplete.
//
// A result is only as good as the end of the run that gave it. A test line's result is what
// t.Failed() says as the test's record closes, and a body that panics or calls runtime.Goexit is
// not marked failed until after that, so its line says pass. Nothing in the process can see that,
// and its exit status shows it: where the test binary exited with anything but 0, no record of
// the run is complete, whatever its line says.
//
// A failed test gets a record too, so that the evidence of the run is complete: a reader can tell
// a test that failed from one that did not run, and see what the failing test read. Only a pass may
// stand in for a run, and the decision in tools/reuse does not hold that by itself: it returns a
// stored failure whose answers hold as it returns a stored pass, so its caller must read the
// result of the record it is given.
package convert

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/legion/tools/reusego/answers"

	"github.com/sjawhar/legion/tools/reuse"
)

// RawSuffix ends the name of each raw file in the directory a recorded run writes.
const RawSuffix = ".jsonl"

// SyntaxKind is the kind of the question a run with no answers file asks: the hash of the syntax
// of one Go declaration, which the question names by its declaration identity. An answer of it
// never closes over what the declaration refers to, so a record that holds one is never complete.
const SyntaxKind = "go-decl-syntax"

// Missing names what a Go test can use that no record of this converter yet names: the files and
// directories it read, the environment variables it read, the services it reached, and the
// programs it started. A program built from this repository, the test's own binary among them,
// writes no raw file unless it begins a test, so what it ran is in no record. While Missing names
// anything, no record is complete. A record that named only what the recorder can see would say
// that a changed data file left the test's inputs as they were, which is the one fault that lets
// a wrong skip through. The trace of a run closes these four.
var Missing = []string{"file", "env", "service", "process"}

// Options say which run wrote the raw files, and who writes the records. Target is the Bazel label
// of the test target, the first part of every unit name. Run names the run, and Commit is the
// commit it was made at. Writer names what writes the records, which a decision trusts or does not.
// Shard is the shard of the target that ran, counted from 1, and 0 where it has none: the run of a
// record names it and its unit never does, because a test moves between shards. Exit is the exit
// status of the test binary, and anything but 0 leaves every record incomplete.
// Answers are the answers of the run's commit, or nil where the run was given none: they answer each
// declaration a test marked, and say what the binary ran before any test.
type Options struct {
	Target  string
	Run     string
	Commit  string
	Writer  string
	Shard   int
	Exit    int
	Answers *answers.File
}

func (o Options) runName() string {
	if o.Shard == 0 {
		return o.Run
	}
	return fmt.Sprintf("%s/shard-%d", o.Run, o.Shard)
}

// Run writes to the store one record for each test line of the raw files, and to notes one line
// for each fault that leaves a record incomplete. A path that names a directory stands for every
// raw file directly in it. A fault in one file stops neither its other records nor the files after
// it. The error joins each path Run could not read, each line it could make no record of, and each
// record the store refused; every other record is in the store.
func Run(ctx context.Context, store reuse.Store, opts Options, paths []string, notes io.Writer) error {
	return run(ctx, store, opts, paths, notes, Missing)
}

func run(ctx context.Context, store reuse.Store, opts Options, paths []string, notes io.Writer, missing []string) error {
	expanded, failures := expand(paths)
	files := make([]*rawFile, 0, len(expanded))
	lines := map[testName][]string{}
	for _, path := range expanded {
		file, err := readFile(path)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		files = append(files, file)
		for _, line := range file.tests {
			lines[line.test] = append(lines[line.test], path)
		}
	}
	repeated := map[testName]bool{}
	written := 0
	for _, file := range files {
		for _, lost := range file.lost {
			failures = append(failures, fmt.Errorf("%s: %s", file.path, lost))
		}
		for _, fault := range file.faults {
			fmt.Fprintf(notes, "%s: %s\n", file.path, fault)
		}
		for _, line := range file.tests {
			where := lines[line.test]
			if len(where) > 1 && !repeated[line.test] {
				repeated[line.test] = true
				fmt.Fprintf(notes, "%s has %d test lines, in %s, so no record of it is complete\n", line.name(), len(where), strings.Join(slices.Compact(slices.Clone(where)), " and "))
			}
			reads, causes := file.reads(line, opts.Answers)
			for _, cause := range causes {
				fmt.Fprintf(notes, "%s: %s %s, so its record is incomplete\n", file.path, line.name(), cause)
			}
			complete := opts.Answers.Why() == "" && opts.Exit == 0 && file.whole() && len(causes) == 0 && len(where) == 1 && len(missing) == 0
			rec := reuse.NewRecord(unitOf(opts.Target, line), line.result, opts.runName(), opts.Commit, opts.Writer, reads, complete)
			if err := store.Add(ctx, rec); err != nil {
				failures = append(failures, fmt.Errorf("%s: the record of %s: %w", file.path, line.name(), err))
				continue
			}
			written++
		}
	}
	if opts.Exit != 0 {
		fmt.Fprintf(notes, "the test binary exited with status %d, so no record of the run is complete, of the %d it wrote\n", opts.Exit, written)
	}
	var reasons []string
	if len(missing) > 0 {
		reasons = append(reasons, "a Go test can use "+strings.Join(missing, ", ")+", and no answer of this converter names those")
	}
	if why := opts.Answers.Why(); why != "" {
		reasons = append(reasons, why+", so each declaration is answered by the hash of its own syntax, which closes over nothing it refers to")
	}
	if len(reasons) > 0 && written > 0 {
		fmt.Fprintf(notes, "no record of this run is complete: %s\n", strings.Join(reasons, "; and "))
	}
	return errors.Join(failures...)
}

func expand(paths []string) ([]string, []error) {
	var expanded []string
	var failures []error
	for _, path := range paths {
		info, err := os.Stat(path)
		var entries []os.DirEntry
		if err == nil && info.IsDir() {
			entries, err = os.ReadDir(path)
		}
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if !info.IsDir() {
			expanded = append(expanded, path)
			continue
		}
		before := len(expanded)
		for _, entry := range entries {
			if !entry.IsDir() && strings.HasSuffix(entry.Name(), RawSuffix) {
				expanded = append(expanded, filepath.Join(path, entry.Name()))
			}
		}
		if len(expanded) == before {
			failures = append(failures, fmt.Errorf("%s holds no *%s file, so the run recorded nothing", path, RawSuffix))
		}
	}
	return expanded, failures
}

func unitOf(target string, line testLine) reuse.Unit {
	return reuse.Unit{Kind: reuse.UnitTest, Name: append([]string{target, line.test.pkg}, line.parts...)}
}
