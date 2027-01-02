package slotwait

import (
	"flag"
	"os"
	"testing"
)

var frames = os.Stdout

// ForSlot runs wait framed for the case cap. For a Dispatch test process slot, and for a template
// that storetest makes beside the tests (storetest.RunBesideFrom, storetest.RunFromBeside), the
// check subtracts the measured time in which every running test of the case was waiting in ForSlot,
// and names that wait with the seconds left. A parent outside ForSlot counts as waiting only after
// a parallel subtest that the converter can identify as its child starts.
func ForSlot(t testing.TB, wait func()) {
	if verbosity := flag.Lookup("test.v"); verbosity == nil || verbosity.Value.String() != "test2json" {
		wait()
		return
	}
	name := t.Name()
	_, _ = frames.WriteString("\x16=== WAIT  " + name + "\n")
	defer func() { _, _ = frames.WriteString("\x16=== WAKE  " + name + "\n") }()
	wait()
}
