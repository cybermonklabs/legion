package textversions

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/textversions/textversionstest"
)

// sizeTemplate is the template TestTheSpecVectorIsStoredOnceAndTheTableKeepsItsSizePerVersion
// clones: project ACME, a fixture of production's shape at sizeScale
// (textversionstest.WriteProductionShape), and the fill of its events with every row whole
// (FillToHorizon). TestMain names it (storetest.MainEager), so the binary writes it once, before
// the tests.
var sizeTemplate = storetest.Filled{Key: "the size test's production shape", Fill: fillSizeTemplate}

// sweepTemplate is the template TestTheSweepStoresAReplacedIssueVersionsSpecVectorOnce clones:
// project ACME, the short specs that hold each kind of version the pass handles
// (textversionstest.WriteVersionKinds), an issue after them whose replaced version is the halved
// spec (textversionstest.WriteHalvedVersion), the one version whose parts pass the pass's size
// guard, and the fill of their events with every row whole (FillToHorizon). Writing and filling
// the halved spec alone takes more than a second, and it is in the template so that the sweep
// test's own time leaves it out. TestMain names it (storetest.MainEager), so the binary writes it
// once, before the tests.
var sweepTemplate = storetest.Filled{Key: "the sweep test's versions", Fill: fillSweepTemplate}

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

// fillSizeTemplate is sizeTemplate's Fill. Its writers fail through a templateFailer
// (writeTemplate), and take no connection they do not give back: textversionstest's writers run
// each statement on database's pool and each transaction through textversionstest.Commit, which
// rolls it back on every way out, its failer's panic included. The broker and the horizon hold no
// connection of their own between their reads, so there is nothing to close.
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

// fillSweepTemplate is sweepTemplate's Fill, which writes and fills as fillSizeTemplate does. The
// halved spec's issue is numbered after the short specs' issues, and it keeps what the two writers
// answered in sweepWritten once the fill has returned.
func fillSweepTemplate(ctx context.Context, database *store.Store) error {
	var written sweepVersions
	broker := events.NewBroker()
	if err := writeTemplate(ctx, func(t textversionstest.Failer) {
		textversionstest.SeedProject(t, database)
		written.kinds = textversionstest.WriteVersionKinds(t, database, broker)
		written.halved = textversionstest.WriteHalvedVersion(t, database, broker, len(written.kinds.Issues)+1)
	}); err != nil {
		return fmt.Errorf("write the versions of each kind and the halved spec: %w", err)
	}
	if err := FillToHorizon(ctx, database, events.NewHorizon(database.Pool)); err != nil {
		return fmt.Errorf("fill the versions' events: %w", err)
	}
	sweepWritten = written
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
