package main

import (
	"bytes"
	"context"
	"runtime/trace"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mdengine"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// elTestTrace runs work under an execution trace of this process and reads the trace's engine
// calls as the drive reads Dispatch's.
func elTestTrace(t *testing.T, work func()) ([]elEngineCall, []string) {
	t.Helper()
	var raw bytes.Buffer
	if err := trace.Start(&raw); err != nil {
		t.Fatal(err)
	}
	func() {
		defer trace.Stop()
		work()
	}()
	calls, diagnostics, err := elReadEngineTrace(bytes.NewReader(raw.Bytes()))
	if err != nil {
		t.Fatalf("read the trace: %v", err)
	}
	return calls, diagnostics
}

// elTestEngine is the process's engine with pmdoc's block schema installed, so each read below
// is one engine call.
func elTestEngine(t *testing.T) *mdengine.Engine {
	t.Helper()
	if _, err := pmdoc.Parse("Warm the engine.\n"); err != nil {
		t.Fatal(err)
	}
	engine, err := mdengine.Shared()
	if err != nil {
		t.Fatal(err)
	}
	return engine
}

var elTestPolicy = mdengine.ReadPolicy{SoftBreaks: mdengine.SoftBreaksSpace, RawHTML: mdengine.RawHTMLRefuse, TypedBlocks: mdengine.TypedBlocksStrict}

func elTestCall(engine *mdengine.Engine, text string) error {
	_, err := engine.Read(context.Background(), text, elTestPolicy, false)
	return err
}

// TestAnEngineCallIsUnderAGateOnlyOnTheGoroutineThatHoldsIt: a call made while its goroutine holds
// the writer slot is under it; a call another goroutine makes at the same time is not, and is
// marked as made while another goroutine held a gate; a call after the release is not.
func TestAnEngineCallIsUnderAGateOnlyOnTheGoroutineThatHoldsIt(t *testing.T) {
	engine := elTestEngine(t)
	var errs []error
	calls, diagnostics := elTestTrace(t, func() {
		held := mdengine.TakeGate(mdengine.WriterGate, "room-1")
		done := make(chan error, 1)
		go func() { done <- elTestCall(engine, "A call beside the holder.\n") }()
		errs = append(errs, <-done, elTestCall(engine, "The holder's call.\n"))
		held.Release()
		errs = append(errs, elTestCall(engine, "A call after the release.\n"))
	})
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(diagnostics) != 0 || len(calls) != 3 {
		t.Fatalf("%d calls, diagnostics %q; want 3 calls and none", len(calls), diagnostics)
	}
	if calls[0].Gate != elGateNone || !calls[0].OtherHeld || calls[1].Gate != mdengine.WriterGate || calls[2].Gate != elGateNone || calls[2].OtherHeld {
		t.Fatalf("calls %+v; want the call beside the holder none while another goroutine held a gate, the holder's under writer, the last none", calls)
	}
	if calls[0].Goroutine == calls[1].Goroutine || calls[1].Goroutine != calls[2].Goroutine {
		t.Fatalf("calls %+v; want the call beside the holder on a goroutine of its own", calls)
	}
	for _, call := range calls {
		if call.Op != "read" || call.EndNs <= call.StartNs || call.ElapsedMs <= 0 {
			t.Errorf("call %+v; want a read with its time", call)
		}
	}
}

// TestGateHoldingsReleasedInTheOrderTakenPairByTheirIDs: a transaction lets go of its documents'
// writer slots in the order it took them, and a close gate taken inside one ends after it; each
// call is under exactly the holdings that cover it.
func TestGateHoldingsReleasedInTheOrderTakenPairByTheirIDs(t *testing.T) {
	engine := elTestEngine(t)
	var errs []error
	calls, diagnostics := elTestTrace(t, func() {
		first := mdengine.TakeGate(mdengine.WriterGate, "room-1")
		second := mdengine.TakeGate(mdengine.WriterGate, "room-2")
		errs = append(errs, elTestCall(engine, "Two writer slots.\n"))
		first.Release()
		errs = append(errs, elTestCall(engine, "The second writer slot.\n"))
		closing := mdengine.TakeGate(mdengine.CloseGate, "room-2")
		errs = append(errs, elTestCall(engine, "A writer slot and a close gate.\n"))
		second.Release()
		errs = append(errs, elTestCall(engine, "The close gate.\n"))
		closing.Release()
		errs = append(errs, elTestCall(engine, "No gate.\n"))
	})
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(diagnostics) != 0 {
		t.Fatalf("diagnostics %q; want none", diagnostics)
	}
	var gates []string
	for _, call := range calls {
		gates = append(gates, call.Gate)
	}
	if want := []string{"writer", "writer", "close+writer", "close", "none"}; !slices.Equal(gates, want) {
		t.Fatalf("gates %q; want %q", gates, want)
	}
}

// TestAGateReleasedOnAnotherGoroutineClaimsNoCall: a holding taken on one goroutine and released on
// another leaves the call made inside it unattributed, never under the gate, and is named.
func TestAGateReleasedOnAnotherGoroutineClaimsNoCall(t *testing.T) {
	engine := elTestEngine(t)
	var err error
	calls, diagnostics := elTestTrace(t, func() {
		held := mdengine.TakeGate(mdengine.WriterGate, "room-crossed")
		err = elTestCall(engine, "A call inside a holding another goroutine releases.\n")
		released := make(chan struct{})
		go func() {
			held.Release()
			close(released)
		}()
		<-released
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Gate != elGateUnattributed || elHeldCalls(calls) != 0 {
		t.Fatalf("calls %+v; want one unattributed call and none under a gate", calls)
	}
	if len(diagnostics) != 1 || !strings.Contains(diagnostics[0], "room-crossed was taken on goroutine") || !strings.Contains(diagnostics[0], "released on goroutine") {
		t.Fatalf("diagnostics %q; want the crossed holding named", diagnostics)
	}
}

// TestAGateTheTraceHoldsPartOfClaimsNoCall: a holding taken before the trace began, and one released
// after it ended, leave the calls on their goroutine that they meet unattributed, and are named.
func TestAGateTheTraceHoldsPartOfClaimsNoCall(t *testing.T) {
	engine := elTestEngine(t)
	before := mdengine.TakeGate(mdengine.CloseGate, "room-before")
	var errs []error
	var after mdengine.GateHold
	calls, diagnostics := elTestTrace(t, func() {
		errs = append(errs, elTestCall(engine, "A call under a gate taken before the trace.\n"))
		before.Release()
		after = mdengine.TakeGate(mdengine.WriterGate, "room-after")
		errs = append(errs, elTestCall(engine, "A call under a gate released after the trace.\n"))
	})
	after.Release()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if len(calls) != 2 || calls[0].Gate != elGateUnattributed || calls[1].Gate != elGateUnattributed {
		t.Fatalf("calls %+v; want both unattributed", calls)
	}
	named := strings.Join(diagnostics, "\n")
	if len(diagnostics) != 2 || !strings.Contains(named, "room-before released on goroutine") || !strings.Contains(named, "room-after taken on goroutine") {
		t.Fatalf("diagnostics %q; want both holdings named", diagnostics)
	}
}

// TestTheEngineCallRowsReadEveryCall: a row's count, percentiles and largest time are read from
// every call of its op and gate.
func TestTheEngineCallRowsReadEveryCall(t *testing.T) {
	var calls []elEngineCall
	for i := 20; i >= 1; i-- {
		calls = append(calls, elEngineCall{Op: "read", Gate: mdengine.WriterGate, ElapsedMs: float64(i)})
	}
	calls = append(calls, elEngineCall{Op: "write", Gate: mdengine.CloseGate, ElapsedMs: 99})
	rows := elSummarizeEngineCalls([]elEngineTrace{{Doc: "spec-1048569", Calls: calls}})
	if len(rows) != 2 || rows[0].N != 20 || rows[0].P50 != 10 || rows[0].P95 != 19 || rows[0].Max != 20 || rows[1].N != 1 || rows[1].Max != 99 {
		t.Fatalf("rows %+v; want read under writer 20 calls, p50 10, p95 19, max 20, and write under close 1 call, max 99", rows)
	}
}
