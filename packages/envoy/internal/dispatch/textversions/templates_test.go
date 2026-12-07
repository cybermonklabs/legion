package textversions

import (
	"context"
	"fmt"
	"os"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// kindsTemplate is the template TestTheSpecVectorPassNarrowsInBatchesAndBlocksNoReadOrWrite and
// TestTheRestoreWritesInBatchesWithinItsBounds clone, and sweepTemplate copies: project ACME, the
// short specs that hold each kind of version the pass handles (textversionstest.WriteVersionKinds),
// and the fill of their events with every row whole (FillToHorizon). TestMain names it
// (storetest.MainEager), so the binary writes it once, before the tests.
var kindsTemplate = storetest.Filled{Key: "the short specs of each version kind", Fill: fillKindsTemplate}

// kindsWritten is what kindsTemplate's Fill wrote: the writer's answer for the short specs. The
// Fill sets it once, as sweepWritten's sets that, so a test that reads it after its OpenFilled of
// kindsTemplate, or of a template that copies it, reads what the Fill set. No test changes it.
var kindsWritten textversionstest.VersionKinds

// sweepTemplate is the template TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce clones: a
// copy of kindsTemplate (storetest.Filled.From), and after its short specs an issue whose replaced
// version is the halved spec (textversionstest.WriteHalvedVersion), the one version whose parts
// pass the pass's size guard, with the fill of its events with every row whole (FillToHorizon).
// Writing and filling the halved spec alone takes more than a second, and it is in the template so
// that the sweep test's own time leaves it out. TestMain names it (storetest.MainEager), so the
// binary writes it once, before the tests.
var sweepTemplate = storetest.Filled{Key: "the sweep test's versions", From: &kindsTemplate, Fill: fillSweepTemplate}

// sweepVersions is what sweepTemplate's Fill wrote that its test needs to know: the writer's answer
// for the short specs, and the halved spec's version.
type sweepVersions struct {
	kinds  textversionstest.VersionKinds
	halved textversionstest.SpecVersion
}

// sweepWritten is what sweepTemplate's Fill wrote. The Fill sets it, once: storetest runs a
// Filled's Fill once per test binary, before m.Run under MainEager, and otherwise inside the
// sync.Once that each OpenFilled of the template waits on, so a test that reads it after its
// OpenFilled of the template reads what the Fill set. No test changes it.
var sweepWritten sweepVersions

// sizeTemplate is the template the first leaf of
// TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion clones, and sweptSizeTemplate
// copies: project ACME, a fixture of production's shape at sizeScale
// (textversionstest.WriteProductionShape), and the fill of its events with every row whole
// (FillToHorizon). TestMain names it (storetest.MainEager), so the binary writes it once, before
// the tests.
var sizeTemplate = storetest.Filled{Key: "the size test's production shape", Fill: fillSizeTemplate}

// sweptSizeTemplate is the template the size test's later leaves read: a copy of sizeTemplate
// (storetest.Filled.From) after one whole sweep of the pass (SweepToEnd), or, with
// specVectorsHeldSwitch set, the copy with no sweep, every row whole, as a pass held by a process
// of an earlier build leaves it. The sweep takes most of a second on the scale-24 rows, and it is
// in the template so that the size test's own time leaves it out: the size test reads what the
// sweep leaves, and TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce and
// TestTheSpecVectorPassNarrowsInBatchesAndBlocksNoReadOrWrite hold how it sweeps. TestMain names
// it (storetest.MainEager), so the binary sweeps once, before the tests.
var sweptSizeTemplate = storetest.Filled{Key: "the size test's production shape, swept", From: &sizeTemplate, Fill: fillSweptSizeTemplate}

// sizeSweep is what sweptSizeTemplate's Fill did: whether specVectorsHeldSwitch held the pass, so
// it did not sweep, and what the sweep answered where it did.
type sizeSweep struct {
	held  bool
	swept SpecVectorSweep
}

// sizeSwept is what sweptSizeTemplate's Fill did. The Fill sets it once, as sweepWritten's sets
// that, so a test that reads it after its OpenFilled of sweptSizeTemplate reads what the Fill set.
// No test changes it.
var sizeSwept sizeSweep

// fillKindsTemplate is kindsTemplate's Fill. Its writers fail through a templateFailer
// (writeTemplate), and take no connection they do not give back: textversionstest's writers run
// each statement on database's pool and each transaction through textversionstest.Commit, which
// rolls it back on every way out, its failer's panic included. The broker and the horizon hold no
// connection of their own between their reads, so there is nothing to close. It keeps what the
// writer answered in kindsWritten once the fill has returned.
func fillKindsTemplate(ctx context.Context, database *store.Store) error {
	var kinds textversionstest.VersionKinds
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		kinds = textversionstest.WriteVersionKinds(t, database, events.NewBroker())
	}); err != nil {
		return fmt.Errorf("write the versions of each kind: %w", err)
	}
	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	kindsWritten = kinds
	return nil
}

// fillSweepTemplate is sweepTemplate's Fill, which writes and fills as fillKindsTemplate does, on
// kindsTemplate's rows. The halved spec's issue is numbered after the short specs' issues, and it
// keeps what the two writers answered in sweepWritten once the fill has returned.
func fillSweepTemplate(ctx context.Context, database *store.Store) error {
	written := sweepVersions{kinds: kindsWritten}
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		written.halved = textversionstest.WriteHalvedVersion(t, database, events.NewBroker(), len(written.kinds.Issues)+1)
	}); err != nil {
		return fmt.Errorf("write the halved spec: %w", err)
	}
	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		return fmt.Errorf("fill the halved spec's events: %w", err)
	}
	sweepWritten = written
	return nil
}

// fillSizeTemplate is sizeTemplate's Fill, which writes and fills as fillKindsTemplate does.
func fillSizeTemplate(ctx context.Context, database *store.Store) error {
	var shape textversionstest.ProductionShape
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		shape = textversionstest.WriteProductionShape(t, database, events.NewBroker(), sizeScale)
	}); err != nil {
		return fmt.Errorf("write the production shape at scale %d: %w", sizeScale, err)
	}
	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		return fmt.Errorf("fill the fixture's %d events: %w", shape.Events, err)
	}
	return nil
}

// fillSweptSizeTemplate is sweptSizeTemplate's Fill: on sizeTemplate's rows it runs one whole sweep
// (SweepToEnd), which holds no connection once it returns, and keeps what it answered in
// sizeSwept. With specVectorsHeldSwitch set to 1 it sweeps nothing and keeps that the pass was
// held: the template is built once per run of the binary, and the switch is read once per run, so
// the template and the test it serves see the same switch.
func fillSweptSizeTemplate(ctx context.Context, database *store.Store) error {
	if os.Getenv(specVectorsHeldSwitch) == "1" {
		sizeSwept = sizeSweep{held: true}
		return nil
	}
	swept, err := SweepToEnd(ctx, database)
	if err != nil {
		return fmt.Errorf("sweep the production shape: %w", err)
	}
	sizeSwept = sizeSweep{swept: swept}
	return nil
}

// writeTemplate runs write, a template's writes of its fixture, through a templateFailer on ctx,
// and answers the error that failer's Fatalf panicked with, nil where write returned. Any other
// panic goes on.
func writeTemplate(ctx context.Context, write func(t textversionstest.Failer)) (err error) {
	defer func() {
		recovered := recover()
		if recovered == nil {
			return
		}
		failure, ok := recovered.(templateFailure)
		if !ok {
			panic(recovered)
		}
		err = failure.err
	}()
	write(templateFailer{ctx: ctx})
	return nil
}

// templateFailer is the textversionstest.Failer a template's Fill writes its fixture through, since
// a Fill has a context and a store and no test: its Context is the Fill's, and its Fatalf panics
// with a templateFailure, which writeTemplate recovers and answers as the Fill's error, so the
// write stops at its first failure as a test's Fatalf stops it.
type templateFailer struct{ ctx context.Context }

func (templateFailer) Helper() {}

func (f templateFailer) Context() context.Context { return f.ctx }

func (templateFailer) Fatalf(format string, args ...any) {
	panic(templateFailure{err: fmt.Errorf(format, args...)})
}

// templateFailure is the panic of templateFailer's Fatalf.
type templateFailure struct{ err error }
