// Package rechook records which declarations each test of a process ran.
//
// A rewritten package registers its declaration table with [Package] and calls [Pkg.F] at the
// start of every declaration the table names. A test wrapper opens a record around each test and
// subtest with [Enter]. A mark lands in the record the goroutine's profile label holds, and the
// runtime gives a new goroutine the label of the goroutine that started it, so work a test starts
// is in the test's record and work started before it is not.
//
// The process records only where the environment variable LEGION_RECORD_RAW names a directory as
// the process starts; the directory is made where it is absent. Each process writes one file of
// its own there, named by its process id and ending in .jsonl, because each process numbers its
// declarations for itself. A process that ends no test writes no file.
//
// Each line of a file is one JSON object. A pkg line gives one package's declaration table and
// the index its first declaration holds; a test line gives a test's name, the package it belongs
// to, its result and the declarations it marked; an unattributed line gives declarations that ran
// where no record was held. A package's line comes before the first line that names a declaration
// of it, and a package no line names has none.
//
// Nothing of this package runs as a process ends, so the marks no record held are written each
// time a test ends, before that test's line. Each unattributed line holds the declarations no
// unattributed line before it held, and a reader unions them. What is first marked after the last
// test of the process has ended is in no line.
//
// Work that cannot be tied to a test counts for every test. That includes the rest of a test that
// calls runtime/pprof's Do or SetGoroutineLabels: Do puts back the label set of the context it was
// given, not the label it replaced, so the goroutine has lost its record from that call until the
// test ends, and every mark it makes is unattributed.
package rechook

import "unsafe"

// Pkg is one rewritten package's place among the declarations of the process. A nil *Pkg is the
// handle of a package that registered nothing, as every package of a process that does not record
// did, and marks nothing.
type Pkg struct {
	base   int
	path   string
	decls  []string
	hashes []string

	// unheld are the package's declarations that ran where no record was held, by their index in
	// the package.
	unheld bitmap

	// reported are the bits of unheld that an unattributed line holds, and written says the
	// package's line is in the file. The lock of raw guards both.
	reported []uint64
	written  bool
}

// Package registers the declaration table of one rewritten package and returns the handle its
// marks go through, or nil where the process does not record. Index i of the table is the
// declaration decls[i], whose answer is hashes[i]. The slices are held, not copied, and must not
// change afterwards.
func Package(importPath string, decls, hashes []string) *Pkg {
	if !Recording() {
		return nil
	}
	p := &Pkg{
		path:     importPath,
		decls:    decls,
		hashes:   hashes,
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
	p.unheld.set(i)
}

// Enter starts a record for a test of the package p and returns the function that ends it and
// writes its line. name is the test's full name, and failed reports the test's result when the
// end function runs. A nil p is a package that registered nothing: the record holds the test's
// marks, and its line names no package, which a reader takes as a record that is not whole.
//
// The record is held by the current goroutine and every goroutine it starts from here on. A mark
// one of them makes after the end is outside every record.
//
// The end function must run once, on the goroutine that called Enter. It gives that goroutine
// back the label it had, and so the record of the test around this one.
//
// Where the process does not record, Enter and the function it returns do nothing.
func Enter(p *Pkg, name string, failed func() bool) func() {
	if !Recording() {
		return func() {}
	}
	path := ""
	if p != nil {
		path = p.path
	}
	r := newRecord()
	around := getProfLabel()
	l := newLabels(around, name, r)
	setProfLabel(unsafe.Pointer(l))
	return func() {
		l.held.Store(nil)
		setProfLabel(around)
		result := "pass"
		if failed() {
			result = "fail"
		}
		writeTest(name, path, result, r)
	}
}

// Recording reports whether this process records.
func Recording() bool {
	return raw.dir != ""
}
