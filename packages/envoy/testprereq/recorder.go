package testprereq

import (
	"fmt"
	"strings"
	"testing"
)

// Recorder is a testing.TB that keeps what Require asked of it instead of ending the test, so a
// test of Require, or of a helper that calls it, reads the failure or the skip a real test would
// have been given. The embedded TB is the running test, which serves every method but the ones
// below; a Recorder is made with it (&testprereq.Recorder{TB: t}) and read after the call. It
// keeps each call that would end the test, whichever form a helper uses (Fatal, Fatalf, FailNow,
// Skip, Skipf, SkipNow), so a helper that skips with a plain t.Skip where it must fail, as the
// helpers did before testprereq, reads as a skip here rather than skipping the test that reads it.
//
// FailedWith holds the one failure the helper gave, formatted as testing formats it, and
// SkippedWith the one skip; a FailNow or a SkipNow carries no message of its own and is kept as
// the text FailNow or SkipNow, so neither call leaves its field empty. Each field is empty where
// the helper gave none, which is how a test reads that a prerequisite that is there did neither.
// They are not named Failed and Skipped because testing.TB holds both names already, for the
// running test's own verdict.
type Recorder struct {
	testing.TB
	FailedWith, SkippedWith string
}

// Helper does nothing. Require calls it, and the embedded test's own Helper would declare
// Require a helper of that test, which moves the line a later failure of it is reported at.
func (r *Recorder) Helper() {}

// Fatalf keeps the failure instead of ending the test.
func (r *Recorder) Fatalf(format string, args ...any) { r.FailedWith = fmt.Sprintf(format, args...) }

// Fatal keeps the failure instead of ending the test.
func (r *Recorder) Fatal(args ...any) { r.FailedWith = strings.TrimSuffix(fmt.Sprintln(args...), "\n") }

// FailNow keeps the text FailNow, since the call carries no message, instead of ending the test.
func (r *Recorder) FailNow() { r.FailedWith = "FailNow" }

// Skipf keeps the skip instead of skipping the test.
func (r *Recorder) Skipf(format string, args ...any) { r.SkippedWith = fmt.Sprintf(format, args...) }

// Skip keeps the skip instead of skipping the test.
func (r *Recorder) Skip(args ...any) { r.SkippedWith = strings.TrimSuffix(fmt.Sprintln(args...), "\n") }

// SkipNow keeps the text SkipNow, since the call carries no message, instead of skipping the test.
func (r *Recorder) SkipNow() { r.SkippedWith = "SkipNow" }
