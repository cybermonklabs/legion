package safedeletehooks

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// Production holds no switches (a nil *Switches), and every check of the safe delete runs there
// with no delay. A test's switches read the same until the test turns a check off, and read each
// setting it sends, which a setting that leaves a member out turns back on.
func TestANilSwitchesReadsEveryCheckOn(t *testing.T) {
	t.Parallel()
	read := func(switches *Switches) Settings {
		return Settings{
			CapabilityCheckOff:   !switches.CapabilityCheckOn(),
			DeleteCountFenceOff:  !switches.DeleteCountFenceOn(),
			GenerationCheckOff:   !switches.GenerationCheckOn(),
			StoreDelayMS:         switches.StoreDelay().Milliseconds(),
			ObserverDelayMS:      switches.ObserverDelay().Milliseconds(),
			EarlierPageClose4410: switches.EarlierPageClosedWith4410(),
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
		CapabilityCheckOff: true, DeleteCountFenceOff: true, GenerationCheckOff: true, StoreDelayMS: 3000,
		ObserverDelayMS: 250, EarlierPageClose4410: true,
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
	switches.Set(Settings{GenerationCheckOff: true})
	if got := read(switches); got != (Settings{GenerationCheckOff: true}) {
		t.Fatalf("switches set again to the generation check alone read %+v", got)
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

// settlement_commit_pause holds the named document's settlement, and parked_append_pause its
// room's appender of parked bytes, until a setting no longer names it: another document's, one
// under production's nil and one under a setting that names none pass at once, a document one
// pause names passes the other, and a held one also ends with its context.
func TestEachPauseHoldsTheNamedDocumentUntilASettingLetsItGo(t *testing.T) {
	t.Parallel()
	const named, other = "0193b4c2-7d1e-7a00-8000-000000000001", "0193b4c2-7d1e-7a00-8000-000000000002"
	for _, pause := range []struct {
		name   string
		naming func(artifactID string) Settings
		await  func(switches *Switches, ctx context.Context, artifactID string)
	}{
		{
			name:   "settlement_commit_pause",
			naming: func(artifactID string) Settings { return Settings{SettlementCommitPause: artifactID} },
			await:  (*Switches).AwaitSettlementCommit,
		},
		{
			name:   "parked_append_pause",
			naming: func(artifactID string) Settings { return Settings{ParkedAppendPause: artifactID} },
			await:  (*Switches).AwaitParkedAppend,
		},
	} {
		t.Run(pause.name, func(t *testing.T) {
			t.Parallel()
			var production *Switches
			pause.await(production, context.Background(), named)
			switches := &Switches{}
			pause.await(switches, context.Background(), named)
			switches.Set(pause.naming(named))
			pause.await(switches, context.Background(), other)

			passed := make(chan struct{})
			go func() {
				defer close(passed)
				pause.await(switches, context.Background(), named)
			}()
			testwait.Quiet(t, pause.name+" holding the named document", passed, 50*time.Millisecond,
				"a pause that lets the document pass ends its await, which closes passed at once; no later state shows a pass that has not happened")
			// A setting that still names the document keeps it held.
			again := pause.naming(named)
			again.StoreDelayMS = 1
			switches.Set(again)
			testwait.Quiet(t, pause.name+" holding the document a setting names again", passed, 50*time.Millisecond,
				"a pause that lets the document pass ends its await, which closes passed at once; no later state shows a pass that has not happened")
			switches.Set(Settings{})
			testwait.Receive(t, "a setting that leaves "+pause.name+" out letting the document go", passed)

			switches.Set(pause.naming(named))
			ctx, cancel := context.WithCancel(context.Background())
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				pause.await(switches, ctx, named)
			}()
			cancel()
			testwait.Receive(t, "a document "+pause.name+" held ending with its context", ended)
		})
	}
	// Each pause names its own step: naming a document in one lets the other pass.
	switches := &Switches{}
	switches.Set(Settings{SettlementCommitPause: named})
	switches.AwaitParkedAppend(context.Background(), named)
	switches.Set(Settings{ParkedAppendPause: named})
	switches.AwaitSettlementCommit(context.Background(), named)
}
