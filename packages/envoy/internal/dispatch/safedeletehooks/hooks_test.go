package safedeletehooks

import (
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Production holds no switches (a nil *Switches), and every check of the safe delete runs there
// with no delay. A test's switches read the same until the test turns a check off, and read each
// setting it sends, which a setting that leaves a member out turns back on.
func TestANilSwitchesReadsEveryCheckOn(t *testing.T) {
	t.Parallel()
	read := func(switches *Switches) Settings {
		return Settings{
			CapabilityCheckOff:  !switches.CapabilityCheckOn(),
			DeleteCountFenceOff: !switches.DeleteCountFenceOn(),
			EarlierPageListsOff: !switches.EarlierPageListsOn(),
			EventOmissionOff:    !switches.EventOmissionOn(),
			GenerationCheckOff:  !switches.GenerationCheckOn(),
			StoreDelayMS:        switches.StoreDelay().Milliseconds(),
			ObserverDelayMS:     switches.ObserverDelay().Milliseconds(),
		}
	}
	var production *Switches
	if got := read(production); got != (Settings{}) {
		t.Fatalf("a nil *Switches reads %+v, want every check on and no delay", got)
	}
	switches := &Switches{}
	if got := read(switches); got != (Settings{}) {
		t.Fatalf("new switches read %+v, want every check on and no delay", got)
	}
	off := Settings{
		CapabilityCheckOff: true, DeleteCountFenceOff: true, EarlierPageListsOff: true, EventOmissionOff: true,
		GenerationCheckOff: true, StoreDelayMS: 3000, ObserverDelayMS: 250,
	}
	switches.Set(off)
	if got := read(switches); got != off {
		t.Fatalf("switches set to %+v read %+v", off, got)
	}
	if got := switches.StoreDelay(); got != 3*time.Second {
		t.Fatalf("a store delay of 3000 ms reads %s, want 3s", got)
	}
	if got := switches.ObserverDelay(); got != 250*time.Millisecond {
		t.Fatalf("an observer delay of 250 ms reads %s, want 250ms", got)
	}
	switches.Set(Settings{EventOmissionOff: true})
	if got := read(switches); got != (Settings{EventOmissionOff: true}) {
		t.Fatalf("switches set again to the event omission alone read %+v", got)
	}
}

// fail_next_append fails the next append of the one document it names, once: another document's
// appends run and leave it set, the named document's appends after it run, and of appends of the
// named document that ask at once exactly one fails. Production's nil, and a setting that names
// none, fail no append.
func TestFailNextAppendFailsTheNamedDocumentsNextAppend(t *testing.T) {
	t.Parallel()
	const named, other = "0193b4c2-7d1e-7a00-8000-000000000001", "0193b4c2-7d1e-7a00-8000-000000000002"
	var production *Switches
	if production.FailNextAppend(named) {
		t.Fatal("a nil *Switches fails an append")
	}
	switches := &Switches{}
	if switches.FailNextAppend(named) || switches.FailNextAppend("") {
		t.Fatal("new switches fail an append")
	}
	switches.Set(Settings{FailNextAppend: named})
	if switches.FailNextAppend(other) || switches.FailNextAppend("") {
		t.Fatalf("fail_next_append %s fails another document's append", named)
	}
	if !switches.FailNextAppend(named) {
		t.Fatalf("the next append of %s after fail_next_append names it runs, want it failed", named)
	}
	if switches.FailNextAppend(named) {
		t.Fatalf("the second append of %s after fail_next_append names it fails, want it run", named)
	}
	switches.Set(Settings{FailNextAppend: named})
	switches.Set(Settings{})
	if switches.FailNextAppend(named) {
		t.Fatal("an append fails after a setting that leaves fail_next_append out")
	}
	switches.Set(Settings{FailNextAppend: named})
	var failed atomic.Int32
	var appends sync.WaitGroup
	for range 64 {
		appends.Go(func() {
			if switches.FailNextAppend(named) {
				failed.Add(1)
			}
		})
	}
	appends.Wait()
	if got := failed.Load(); got != 1 {
		t.Fatalf("of 64 appends of %s that asked at once, %d failed, want 1", named, got)
	}
}

// hold_off_artifact turns the hold off for the one document it names, and every other document
// keeps it; production's nil, and a setting that names none, hold every document.
func TestHoldOffArtifactTurnsTheHoldOffForThatDocumentAlone(t *testing.T) {
	t.Parallel()
	const named, other = "0193b4c2-7d1e-7a00-8000-000000000001", "0193b4c2-7d1e-7a00-8000-000000000002"
	var production *Switches
	if !production.HoldOn(named) {
		t.Fatal("a nil *Switches holds no document's messages")
	}
	switches := &Switches{}
	if !switches.HoldOn(named) || !switches.HoldOn("") {
		t.Fatal("new switches turn a document's hold off")
	}
	switches.Set(Settings{HoldOffArtifact: named})
	if switches.HoldOn(named) {
		t.Fatalf("hold_off_artifact %s leaves that document's hold on", named)
	}
	if !switches.HoldOn(other) || !switches.HoldOn("") {
		t.Fatalf("hold_off_artifact %s turns another document's hold off", named)
	}
	switches.Set(Settings{})
	if !switches.HoldOn(named) {
		t.Fatal("a setting that leaves hold_off_artifact out leaves the hold off")
	}
}

// retirement_after_s takes the place of the hour a build retires after, so a test retires a build
// in seconds; production's nil, and a setting of 0, keep the hour the caller passes.
func TestRetirementAfterReplacesTheRetirementHour(t *testing.T) {
	t.Parallel()
	var production *Switches
	if got := production.RetiredAfter(time.Hour); got != time.Hour {
		t.Fatalf("a nil *Switches retires a build after %s, want the hour", got)
	}
	switches := &Switches{}
	if got := switches.RetiredAfter(time.Hour); got != time.Hour {
		t.Fatalf("new switches retire a build after %s, want the hour", got)
	}
	switches.Set(Settings{RetirementAfterS: 5})
	if got := switches.RetiredAfter(time.Hour); got != 5*time.Second {
		t.Fatalf("retirement_after_s 5 retires a build after %s, want 5s", got)
	}
	switches.Set(Settings{})
	if got := switches.RetiredAfter(time.Hour); got != time.Hour {
		t.Fatalf("a setting that leaves retirement_after_s out retires a build after %s, want the hour", got)
	}
}
