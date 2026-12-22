package runner

import (
	"context"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// faultModule decides a depth's planted faults in one simulator call over the module that declares
// each fault's witness (decision 25), in place of a patched tree and a call for each fault.
type faultModule struct {
	*search                  // The module's main file and module, its bounds and the depth's seed.
	faults  []manifest.Fault // In manifest order.
}

// newFaultModule takes each selected fault that a patch would run in simulate and the module may
// decide (manifest.FaultModuleDecides).
func (s *session) newFaultModule(ctx context.Context, m manifest.Model, d manifest.Depth, props []manifest.Property) (*faultModule, error) {
	if d.Faults == nil || d.Simulate == nil {
		return nil, nil
	}
	var faults []manifest.Fault
	for _, f := range m.Faults {
		if slices.ContainsFunc(props, func(p manifest.Property) bool {
			return p.Name == f.Violates && manifest.FaultModuleDecides(p, f)
		}) {
			faults = append(faults, f)
		}
	}
	if len(faults) == 0 {
		return nil, nil
	}
	q, err := s.newSearch(ctx, m, "simulate", manifest.Search{Main: d.Faults.Main, Module: d.Faults.Module, Seed: d.Simulate.Seed, Samples: d.Faults.Samples, Steps: d.Faults.Steps, SimulateTimeout: d.Simulate.SimulateTimeout})
	if err != nil {
		return nil, err
	}
	return &faultModule{search: q, faults: faults}, nil
}

func (fm *faultModule) decides(f manifest.Fault) bool {
	return fm != nil && slices.ContainsFunc(fm.faults, func(g manifest.Fault) bool { return g.Name == f.Name })
}

// batch makes the witness call of the simulate stage over the fault module, in the baseline's tree.
// Its rows hold each fault's verdict before baseline applies the unpatched-property gate.
func (fm *faultModule) batch(ctx context.Context, tree string) searchBatch {
	witnesses := make([]manifest.Property, len(fm.faults))
	for i, f := range fm.faults {
		witnesses[i] = manifest.Property{Name: manifest.FaultWitness(f.Name), Kind: "witness"}
	}
	batch := fm.witnessBatch(ctx, tree, witnesses)
	// Read before an unreached witness's row turns NORESULT, so an interrupt still collects the call.
	batch.kind, batch.limits, batch.completed = "fault module", fm.limits, !unfinishedRows(batch.rows)
	for i, f := range fm.faults {
		row := &batch.rows[i]
		row.Property, row.Fault = f.Violates, f.Name
		switch row.Verdict.Status {
		case verdict.NotRun: // The call completed, and no trace reached the witness.
			row.Verdict.Status = verdict.NoResult
			row.Verdict.Detail = fmt.Sprintf("no trace reached %s in %s samples", witnesses[i].Name, fm.bounds.Samples)
		case verdict.Pass:
			row.Verdict.Detail = "caught: " + row.Verdict.Detail
		}
	}
	return batch
}
