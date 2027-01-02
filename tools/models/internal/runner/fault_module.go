package runner

import (
	"context"
	"fmt"
	"slices"

	"github.com/cybermonklabs/legion/tools/models/internal/manifest"
	"github.com/cybermonklabs/legion/tools/models/internal/verdict"
)

type faultModule struct {
	*search
	faults []manifest.Fault
}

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

func (fm *faultModule) batch(ctx context.Context, tree string) searchBatch {
	witnesses := make([]manifest.Property, len(fm.faults))
	for i, f := range fm.faults {
		witnesses[i] = manifest.Property{Name: manifest.FaultWitness(f.Name), Kind: "witness"}
	}
	batch := fm.witnessBatch(ctx, tree, witnesses)
	batch.kind, batch.limits, batch.completed = "fault module", fm.limits, !unfinishedRows(batch.rows)
	for i, f := range fm.faults {
		row := &batch.rows[i]
		row.Property, row.Fault = f.Violates, f.Name
		switch row.Verdict.Status {
		case verdict.NotRun:
			row.Verdict.Status = verdict.NoResult
			row.Verdict.Detail = fmt.Sprintf("no trace reached %s in %s samples", witnesses[i].Name, fm.bounds.Samples)
		case verdict.Pass:
			row.Verdict.Detail = "caught: " + row.Verdict.Detail
		}
	}
	return batch
}
