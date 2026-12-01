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

// newFaultModule takes each selected fault that a patch would run in simulate.
func (s *session) newFaultModule(ctx context.Context, m manifest.Model, sim manifest.Search, module manifest.FaultModule, props []manifest.Property) (*faultModule, error) {
	var faults []manifest.Fault
	for _, f := range m.Faults {
		if f.Stage != "exhaustive" && slices.ContainsFunc(props, func(p manifest.Property) bool {
			return p.Name == f.Violates && p.ChecksStage("simulate") && p.Kind != "witness"
		}) {
			faults = append(faults, f)
		}
	}
	if len(faults) == 0 {
		return nil, nil
	}
	q, err := s.newSearch(ctx, m, "simulate", manifest.Search{Main: module.Main, Module: module.Module, Seed: sim.Seed, Samples: module.Samples, Steps: module.Steps})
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
	out, seed := fm.run(ctx, tree, groupedFlags([]string{"--no-invariant", "--witnesses"}, witnesses), "witness")
	verdicts := verdict.QuintWitnesses(out, witnesses, fm.bounds.Samples)
	batch := searchBatch{kind: "fault module", limits: fm.limits, elapsed: out.Elapsed}
	var unreached verdict.Exploration
	if len(verdicts) < len(witnesses) {
		unreached = verdict.QuintExplored(out, false, fm.bounds.Samples)
	}
	for i, f := range fm.faults {
		witness := witnesses[i].Name
		v, ok := verdicts[witness]
		switch {
		case !ok: // The call completed, and no trace reached the witness.
			v = verdict.Verdict{Status: verdict.NoResult, Detail: fmt.Sprintf("no trace reached %s in %s samples", witness, fm.bounds.Samples), Searched: true, Exploration: unreached}
		case v.Status == verdict.Pass:
			v.Detail = "caught: " + v.Detail
		}
		row := fm.row(f.Violates, "witness", v)
		row.Fault, row.Seed, row.Elapsed = f.Name, seed, out.Elapsed
		batch.rows = append(batch.rows, row)
	}
	return batch
}
