// Package rechook records which declarations each test of a process ran.
//
// A rewritten package registers its declaration table with [Package] and calls [Pkg.F] at the
// start of each body of every declaration the table names: the function's own, and that of each
// function literal written in it. A test wrapper opens a record around each test and subtest with
// [Enter]. A mark lands in the record the goroutine's profile label holds, and the
// runtime gives a new goroutine the label of the goroutine that started it, so work a test starts
// is in the test's record and work started before it is not.
//
// The process records only where the environment variable LEGION_RECORD_RAW names a directory as
// the process starts; the directory is made where it is absent. Each process writes one file of
// its own there, named by its process id and ending in .jsonl, because each process numbers its
// declarations for itself. A process that begins no test writes no file, so what a program that a
// test starts ran is in none: a reader has to learn of such a process from outside this package.
// Where LEGION_RECORD_WHOLE is set as well, a process writes what no test holds from its start on,
// so also one that begins no test has a file.
//
// Each line of a file is one JSON object. A pkg line gives one package's declaration table, the
// index its first declaration holds and how many of its declarations carry no mark; a test line
// gives a test's name, one part for each test above it and its own last, the package it belongs
// to, its result and the declarations it marked; an unattributed line gives declarations that ran
// where no record was held. Both can name what code asked ([Saw]). A package's line comes before the first line that names a declaration
// of it, and before the first test line where a declaration of it carries no mark. A package no
// line names has neither.
//
// A process given LEGION_RECORD_WHOLE writes one limit line as its first test begins. It gives how many
// tests that call t.Parallel run beside each other in the process.
//
// The line of a test holds what the test ran, what the tests under it ran and what each test above
// it ran itself, and nothing of the tests beside it. A test's result follows the results of the
// tests under it, and a subtest runs a body and on a set-up that belong to the tests above it.
//
// Nothing of this package runs as a process ends. So a declaration that runs where no record is
// held is written as it is first marked, once the first test of the process has begun, and the
// initialization that runs before that test is written at its end, before its line. Each
// unattributed line holds the declarations no unattributed line before it held, and a reader
// unions them. Such a declaration waits for no test to end, because with t.Parallel any test can be
// the last, and after the last one no line would ever carry it.
//
// Work that cannot be tied to a test counts for every test. That includes the rest of a test that
// calls runtime/pprof's Do or SetGoroutineLabels: Do puts back the label set of the context it was
// given, not the label it replaced, so the goroutine has lost its record from that call until the
// test ends, and every mark it makes is unattributed. It includes too each function that a
// goroutine with no open record is still running as a test ends, because a function marks itself
// only as it is entered, and one that a worker loops on in can serve a later test.
//
// As a test ends, the stack of every goroutine that holds no open record is read, not only of those
// that held this one: a goroutine that dropped its label by pprof.Do is in the same place. A test
// that started no goroutine skips the read. A goroutine that has told its test it is done can still
// be on its way out, so a function counts only where the goroutine has stayed for a moment. A frame
// that names no declaration of its package, such as a literal of a package variable, which the
// runtime names after the package's initialization, stands for everything the test ran. That holds
// the variable, because the literal marked it as it was entered.
//
// The end of a record closes it and then reads its marks. So a mark looks at whether its record is
// open before it sets its bit and again after, and one that finds the record closed the second
// time is unattributed: with one look, a mark that races the end could be in no line.
//
// A label set of this package begins as the runtime's own does, because tracebacks and profiles
// read one through the label pointer of any goroutine. The runtime keeps the functions that read
// and set the pointer for packages that link to them (go.dev/issue/67401). The sets stand in arenas
// that are never freed. An address in an arena is how the package knows a set of its own, and a
// goroutine can outlive its test, so memory given back could hold a set that other code made.
//
// A reader cannot see that a line is missing. So a process that fails to write one records nothing
// more and removes its file, and a process whose file is there already, from an earlier one of the
// same id, writes none. A test with no record is only run again.
package rechook

import (
	"slices"
	"strings"
	"unsafe"
)

// Pkg is one rewritten package's place among the declarations of the process. A nil *Pkg is the
// handle of a package that registered nothing, as every package of a process that does not record
// did, and marks nothing.
type Pkg struct {
	base   int
	path   string
	decls  []string
	hashes []string
	// unseen[i] is the comma-separated kinds of operation declaration i makes that Go's test
	// logger does not report, and is empty where it makes none (tools/incremental/gotests/reusego/rewrite/unseen.go).
	unseen []string

	skipped int

	unheld bitmap

	reported []uint64
	written  bool

	names map[string]int
}

// Package registers the declaration table of one rewritten package and returns the handle its
// marks go through, or nil where the process does not record. Index i of the table is the
// declaration decls[i], whose answer is hashes[i] and whose unseen operations, those Go's test
// logger does not report, are the comma-separated kinds of unseen[i] (empty where it makes none:
// a shared set-up span must claim each declaration with a kind that ran in it). skipped is how many declarations of the
// package the rewriter left without a mark: they run without a trace, so a reader holds every
// record of a file that names such a package to be incomplete. The slices are held, not copied, and
// must not change afterwards.
func Package(importPath string, decls, hashes, unseen []string, skipped int) *Pkg {
	if !Recording() {
		return nil
	}
	p := &Pkg{
		path:     importPath,
		decls:    decls,
		hashes:   hashes,
		unseen:   unseen,
		skipped:  skipped,
		unheld:   newBitmap(len(decls)),
		reported: make([]uint64, words(len(decls))),
	}
	register(p)
	return p
}

// F marks that the declaration of index i in p ran in the record the current goroutine holds, or
// outside every record where it holds none. It may be called from any goroutine at any time, and
// an index outside p's table marks nothing.
func (p *Pkg) F(i int) {
	if p != nil {
		p.mark(i)
	}
}

func (p *Pkg) mark(i int) {
	if uint(i) >= uint(len(p.decls)) {
		return
	}
	if l := ownLabels(getProfLabel()); l != nil && l.mark(p.base+i) {
		return
	}
	if p.unheld.set(i) && started.Load() {
		reportUnheld(p, i)
	}
}

// Result is how a test ended, in the word its line gives.
type Result string

// The results a test line holds. The testing package reports a test that failed and then skipped
// itself as failed.
const (
	Pass Result = "pass"
	Fail Result = "fail"
	Skip Result = "skip"
)

// Enter starts a record for a test of the package p and returns the function that ends it and
// writes its line. name is the test's full name, and result gives how the test ended when the
// end function runs. A nil p is a package that registered nothing: the record holds the test's
// marks, and its line names no package, which a reader takes as a record that is not whole.
//
// A subtest takes its package from the record of the test around it and not from p, which is the
// registration of the file that registers it: a helper that registers subtests often belongs to
// another package than the test. Two more kinds of record name no package. One is a subtest whose
// parent held no record, because nothing says where it belongs. The other is a test that another
// calls as a function, because its name is not under the caller's and no run has a unit of it.
//
// The record is held by the current goroutine and every goroutine it starts from here on. A mark
// one of them makes after the end is outside every record, and so is what it is running then.
//
// The end function must run once, on the goroutine that called Enter. It gives that goroutine
// back the label it had, and so the record of the test around this one.
//
// Where the process does not record, Enter and the function it returns do nothing.
func Enter(p *Pkg, name string, result func() Result) func() {
	if !Recording() {
		return func() {}
	}
	limited.Do(writeLimit)
	around := getProfLabel()
	var up *record
	if l := ownLabels(around); l != nil {
		up = l.held.Load()
	}
	r := newRecord(p, name, up)
	r.created = goroutinesCreated()
	l := newLabels(around, name, r)
	setProfLabel(unsafe.Pointer(l))
	started.Store(true)
	return func() {
		l.held.Store(nil)
		setProfLabel(around)
		shareRunning(r)
		writeTest(r, result())
	}
}

func newRecord(p *Pkg, name string, up *record) *record {
	r := &record{marks: newMarks(), up: up, name: name, parts: []string{name}}
	switch {
	case up != nil:
		own, under := strings.CutPrefix(name, up.name+"/")
		if under {
			r.path = up.path
		}
		r.parts = append(slices.Clone(up.parts), own)
	case p != nil && !strings.Contains(name, "/"):
		r.path = p.path
	}
	return r
}

// Recording reports whether this process records.
func Recording() bool {
	return raw.dir != ""
}
