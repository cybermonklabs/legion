// Package refuse is how legion-carry stops: a refusal before anything is written, a failure after
// writing began, and the one printer of both, so every package returns the same error types and
// the command prints them in one format.
package refuse

import (
	"errors"
	"fmt"
	"io"
)

// Refusal is a checkout, a history or a tree the carry will not touch, found before anything is
// written: Kind names the case (dirty-tree, multiple-merge-bases, occupied-destination, ...),
// Subject the path, symbol or commit it is about, Reason why, and Next the exact command or edit
// that lets the author go on.
type Refusal struct {
	Kind, Subject, Reason, Next string
}

func (r *Refusal) Error() string {
	return fmt.Sprintf("REFUSED [%s]: %s: %s", r.Kind, r.Subject, r.Reason)
}

// Failure is an error after writing began: What was being done, the cause, and Next, the
// commands that undo what was written.
type Failure struct {
	What string
	Err  error
	Next string
}

func (f *Failure) Error() string { return f.What + ": " + f.Err.Error() }

func (f *Failure) Unwrap() error { return f.Err }

// Print writes err as legion-carry reports it and returns the exit code it stands for: 0 for nil;
// 1 for a refusal, in the form "legion-carry: REFUSED [<kind>]: <subject>: <reason>"; 3 for a
// Failure; and 1 for any other error, which the carry returns only before its first write. Each
// report ends with a "Next: " line.
func Print(w io.Writer, err error) int {
	if err == nil {
		return 0
	}
	var refusal *Refusal
	if errors.As(err, &refusal) {
		fmt.Fprintf(w, "legion-carry: REFUSED [%s]: %s: %s\nNext: %s\n", refusal.Kind, refusal.Subject, refusal.Reason, refusal.Next)
		return 1
	}
	var failure *Failure
	if errors.As(err, &failure) {
		fmt.Fprintf(w, "legion-carry: FAILED: %s\nNext: %s\n", failure.Error(), failure.Next)
		return 3
	}
	fmt.Fprintf(w, "legion-carry: FAILED: %s\nNext: nothing was written; fix the cause above and run the same command again\n", err)
	return 1
}

// Code is the exit code Print would return for err, without printing it.
func Code(err error) int {
	var refusal *Refusal
	var failure *Failure
	switch {
	case err == nil:
		return 0
	case errors.As(err, &refusal):
		return 1
	case errors.As(err, &failure):
		return 3
	}
	return 1
}
