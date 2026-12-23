package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strconv"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// ciSample runs a complete disjoint share of one CI simulation batch. Every hold and witness
// expression in that batch is checked on every share. Each witness has one share whose test
// requires a hit; the other shares can miss it, but must finish and cannot hide a violation.
func (s *session) ciSample(ctx context.Context, m selection.Model, bounds manifest.Search) error {
	part := m.Leg
	bounds.Seed = part.Seed
	bounds.Samples = json.Number(strconv.FormatUint(part.Samples, 10))
	q, err := s.newSearch(ctx, m.Model, "simulate", bounds)
	if err != nil {
		return err
	}
	var holds, witnesses []manifest.Property
	for _, p := range m.Properties {
		if p.Kind == "witness" {
			witnesses = append(witnesses, p)
		} else {
			holds = append(holds, p)
		}
	}
	if len(witnesses) != 0 {
		q = q.forProperty(witnesses[0])
	}
	flags := []string{"--no-invariant"}
	if len(holds) != 0 {
		flags = groupedFlags([]string{"--invariants"}, holds)
	}
	if len(witnesses) != 0 {
		flags = groupedFlags(append(flags, "--witnesses"), witnesses)
	}
	tree, err := s.quintTree(ctx, m.Model, treeOptions{})
	if err != nil {
		return err
	}
	defer os.RemoveAll(tree)
	var seed string
	out, used := measure(ctx, func(ctx context.Context) checker.Output {
		out, actualSeed := q.run(ctx, tree, check{flags: flags}, string(part.Part), "")
		seed = actualSeed
		return out
	})
	q.limits += fmt.Sprintf(" shard=%d/%d", part.Shard+1, part.Shards)
	s.time(m.ID, "simulate", string(part.Part)+" "+q.limits, out.Elapsed, used)
	explored := verdict.QuintExplored(out, false, "")
	if part.Part == manifest.PartHold && explored.Explored == nil {
		// Quint prints no sample count on this command without observations. Its successful
		// non-stopping completion is the runner's evidence that it exhausted the bound.
		explored = verdict.QuintExplored(out, false, bounds.Samples)
	}
	record := func(name string, v verdict.Verdict) {
		row := q.row(name, string(part.Part), "", v)
		row.Seed, row.Elapsed = seed, out.Elapsed
		s.record(row)
	}
	holdRows := verdict.QuintHolds(out, holds, false, bounds.Samples)
	for _, p := range holds {
		if v := holdRows[p.Name]; v.Counterexample {
			record(p.Name, v)
		}
	}
	if out.Incomplete() || out.Code != 0 || explored.Explored == nil || *explored.Explored != part.Samples {
		v := noResult(fmt.Sprintf("shard did not complete %d samples (exit %d; %s)", part.Samples, out.Code, explored.Label()))
		v.Trace, v.Exploration = out.Text, explored
		record("", v)
		return interruptErr(ctx)
	}
	if part.Part == manifest.PartHold {
		for _, p := range holds {
			v, ok := holdRows[p.Name]
			if !ok {
				v = noResult("no decision for " + p.Name)
			}
			record(p.Name, v)
		}
		return interruptErr(ctx)
	}
	observed := verdict.QuintWitnesses(out, witnesses)
	for _, p := range witnesses {
		v := observed[p.Name]
		if v.Status != verdict.Pass && v.Status != verdict.NoResult {
			if !part.Decides(p) {
				continue
			}
			v = verdict.Verdict{Status: verdict.Fail, Detail: "no trace reached required witness " + p.Name, Exploration: explored}
		}
		record(p.Name, v)
	}
	// A shard with no assigned witness still has to complete its entire sample budget.
	record("", verdict.Verdict{Status: verdict.Pass, Detail: "sample shard completed", Exploration: explored})
	return interruptErr(ctx)
}

// ciFaults runs the original patch, property, seed and limits for each named fault. Its clean
// baseline is required in a separate target in the same CI inventory, not repeated here.
func (s *session) ciFaults(ctx context.Context, m selection.Model, bounds manifest.Search) error {
	if len(m.Faults) == 0 {
		return fmt.Errorf("fault part %s has no selected faults", m.Leg.Name)
	}
	q, err := s.newSearch(ctx, m.Model, "simulate", bounds)
	if err != nil {
		return err
	}
	tasks := make(faultTasks, len(m.Faults))
	for _, f := range m.Faults {
		i := slices.IndexFunc(m.Properties, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i < 0 {
			return fmt.Errorf("fault %s has no selected property %s", f.Name, f.Violates)
		}
		p := m.Properties[i]
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			return oneCheck(ctx, func(ctx context.Context) []report.Row {
				tree, err := s.faultTree(ctx, m.Model, f, treeOptions{})
				if err != nil {
					row := q.forProperty(p).row(p.Name, "fault", f.Timeout, verdict.Verdict{})
					row.Fault = f.Name
					return faultTreeError(ctx, row, err)
				}
				defer s.removeTree(tree)
				return []report.Row{q.one(ctx, tree, p, "fault", f, f.Stage != "simulate")}
			})
		}
	}
	s.runFaults(ctx, m.Model, tasks, 1, nil)
	return interruptErr(ctx)
}
