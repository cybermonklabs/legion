// Package reusesetup is what a test binary's shared set-up says about itself.
//
// A test binary does work that belongs to no test: it takes slots on a shared database server,
// makes a template, starts a server. In the engine's words that work is `shared` — of one process,
// counting for each of its units. Counting it is not the trouble. The trouble is what it reads: a
// lock on a file, a directory it shares with other processes, a dial. Go's test logger reports
// none of those, so every record of the process is incomplete while they are unexplained, and a
// measurement of two real targets put 100% of their tests beyond reuse for that reason alone
// (dispatch://INFRA-9656/artifact/recorder-headroom-md).
//
// A fixture wraps its own start in Shared and claims each unseen operation where it is made:
//
//	err := reusesetup.Shared("testdb.TakeSlots", func(s *reusesetup.Setup) error {
//		s.Lock("testdb.(take).keep", path)
//		s.Service("testdb.serverSlots", "postgres", endpoint)
//		return takeSlots(...)
//	})
//
// A claim says which declaration makes the operation and what it touched. The recorder of the
// language knows which declarations ran in the span and which of them make an operation its logger
// does not report; one that no claim names leaves every record of the process incomplete, and so
// does a claim that nothing used, which keeps the claims from rotting as the code moves.
//
// This package knows nothing of Go's recorder: the recorder registers itself with Use. With no
// recorder, Shared runs the function and nothing else, which is what an ordinary build does.
package reusesetup

import (
	"errors"
	"fmt"
	"sync"
)

// Kind is the kind of operation a claim is about. The kinds are the ones a recorder marks a
// declaration with, and they are a language's only through the declarations that carry them.
type Kind string

const (
	// Lock: a lock on a file that other processes take too.
	KindLock Kind = "lock"
	// Service: a connection to a server that the unit's target declares, counted by its image.
	KindService Kind = "service"
	// Directory: a directory this process shares with others, read or written.
	KindDirectory Kind = "directory"
	// Program: a program this process starts.
	KindProgram Kind = "program"
)

// Claim is one unseen operation of a shared set-up: the declaration that makes it, its kind, and
// what it touched — a path, a service and its address, a program.
type Claim struct {
	Declaration string
	Kind        Kind
	What        string
}

func (c Claim) String() string { return fmt.Sprintf("%s %s %s", c.Declaration, c.Kind, c.What) }

// Recorder is what the recorder of a language gives this package. Enter opens a span named name
// and answers the function that closes it with the claims the set-up made. The recorder decides
// what the claims mean for its records; this package only gathers them.
type Recorder interface {
	Enter(name string) func(claims []Claim, err error)
}

var (
	mu       sync.Mutex
	recorder Recorder
)

// Use names the recorder of this process. A recorder calls it as the process starts, before any
// test runs. A second call with another recorder is a mistake of the build, not of a test, so it
// panics rather than letting two recorders disagree.
func Use(r Recorder) {
	mu.Lock()
	defer mu.Unlock()
	if recorder != nil && r != nil && recorder != r {
		panic("reusesetup: two recorders in one process")
	}
	recorder = r
}

// Setup gathers the claims of one span. It is not safe for several goroutines at once: a set-up
// that starts goroutines claims what they do before it starts them.
type Setup struct {
	name   string
	claims []Claim
}

// Name is the name the span was opened under, for a fixture that reports its own work.
func (s *Setup) Name() string { return s.name }

// Claim records one unseen operation. Lock, Service, Directory and Program name the kinds.
func (s *Setup) Claim(c Claim) { s.claims = append(s.claims, c) }

// Lock claims a lock that declaration takes on path.
func (s *Setup) Lock(declaration, path string) {
	s.Claim(Claim{Declaration: declaration, Kind: KindLock, What: path})
}

// Service claims a connection that declaration opens to the named service at address.
func (s *Setup) Service(declaration, service, address string) {
	s.Claim(Claim{Declaration: declaration, Kind: KindService, What: service + " at " + address})
}

// Directory claims a directory that declaration reads or writes beside other processes.
func (s *Setup) Directory(declaration, path string) {
	s.Claim(Claim{Declaration: declaration, Kind: KindDirectory, What: path})
}

// Program claims a program that declaration starts.
func (s *Setup) Program(declaration, program string) {
	s.Claim(Claim{Declaration: declaration, Kind: KindProgram, What: program})
}

// Shared runs the set-up named name as one span, and gives the recorder the claims it made. The
// name is the fixture's own entry point, as a reader of a record would name it
// ("testdb.TakeSlots"). It answers what run answered.
//
// With no recorder it runs the function and does nothing else.
func Shared(name string, run func(*Setup) error) error {
	if name == "" {
		return errors.New("reusesetup: a shared set-up has no name")
	}
	mu.Lock()
	r := recorder
	mu.Unlock()
	if r == nil {
		return run(&Setup{name: name})
	}
	s := &Setup{name: name}
	close := r.Enter(name)
	err := run(s)
	close(s.claims, err)
	return err
}
