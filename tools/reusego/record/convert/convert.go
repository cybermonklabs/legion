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
// No record this converter writes today can be reused, by design. A record is complete only where
// it names every input that affects the run, and the answers of today do not: each is the hash of
// a declaration's own syntax, which stays as it is when a constant, a type or a struct field the
// declaration refers to moves, and none says what the initializers that ran before any test hold.
// ClosesOverReferences holds that rule. Under it a record is complete where its raw file was read
// whole, each mark names a declaration of a package line, the test line names its package, and the
// run holds one test line of the test. The test must have marked a declaration of its own, not
// only what the whole file shares, or it ran nothing the recorder can see. A record that misses one
// of those is written with Complete false, and the notes name the cause; they do not repeat the
// rule of the answers, which every record misses alike. The notes quote nothing a raw file holds
// but the names of tests and declarations, because they go to the log of a public run.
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

	"github.com/sjawhar/legion/tools/reuse"
)

// RawSuffix ends the name of each raw file in the directory a recorded run writes.
const RawSuffix = ".jsonl"

// QuestionKind is the kind of every question a converted record asks: the hash of the syntax of
// one Go declaration, which the question names by its declaration identity.
const QuestionKind = "go-decl-syntax"

// ClosesOverReferences reports whether an answer of that question kind moves whenever anything its
// declaration refers to moves. A record is complete only where this holds for each of its reads.
// It holds for no kind today: QuestionKind sees a declaration's own syntax and nothing it names.
func ClosesOverReferences(_ string) bool { return false }

// Options say which run wrote the raw files, and who writes the records. Target is the Bazel label
// of the test target, the first part of every unit name. Run names the run, and Commit is the
// commit it was made at. Writer names what writes the records, which a decision trusts or does not.
// Shard is the shard of the target that ran, counted from 1, and 0 where it has none: the run of a
// record names it and its unit never does, because a test moves between shards. Exit is the exit
// status of the test binary, and anything but 0 leaves every record incomplete.
type Options struct {
	Target string
	Run    string
	Commit string
	Writer string
	Shard  int
	Exit   int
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
	return run(ctx, store, opts, paths, notes, ClosesOverReferences)
}

func run(ctx context.Context, store reuse.Store, opts Options, paths []string, notes io.Writer, closes func(kind string) bool) error {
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
			reads, causes := file.reads(line)
			for _, cause := range causes {
				fmt.Fprintf(notes, "%s: %s %s, so its record is incomplete\n", file.path, line.name(), cause)
			}
			open := func(read reuse.Read) bool { return !closes(read.Question.Kind) }
			complete := opts.Exit == 0 && file.whole() && len(causes) == 0 && len(where) == 1 && !slices.ContainsFunc(reads, open)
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
