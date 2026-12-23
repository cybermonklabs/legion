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
	part := m.Part
	base, _ := manifest.ParseSeed(bounds.Seed)
	total, _ := strconv.ParseUint(bounds.Samples.String(), 10, 64)
	start, samples, ok := manifest.SampleShard(base, total, part.Shard, part.Shards)
	if !ok {
		return fmt.Errorf("invalid sample shard %d of %d for %d samples", part.Shard+1, part.Shards, total)
	}
	bounds.Seed = fmt.Sprintf("0x%x", start)
	bounds.Samples = json.Number(strconv.FormatUint(samples, 10))
	q, err := s.newSearch(ctx, m.Model, "simulate", bounds)
	if err != nil {
		return err
	}
	var holds, witnesses []manifest.Property
	for _, p := range m.Properties {
		if part.Part == "hold" && p.Kind == "hold" && p.ChecksStage("simulate") || part.Part == "witness" && p.Stage == "inductive" {
			holds = append(holds, p)
		}
		if part.Part == "witness" && p.Kind == "witness" {
			// This part's member list, not the property's stage, decides which misses fail.
			p.Stage = ""
			witnesses = append(witnesses, p)
		}
	}
	if part.Part == "witness" {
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
	out, used := measure(ctx, func(ctx context.Context) checker.Output {
		out, _ := q.run(ctx, tree, check{flags: flags}, part.Part, "")
		return out
	})
	q.limits += fmt.Sprintf(" shard=%d/%d", part.Shard+1, part.Shards)
	s.time(m.ID, "simulate", part.Part+" "+q.limits, out.Elapsed, used)
	explored := verdict.QuintExplored(out, false, "")
	if part.Part == "hold" && explored.Explored == nil {
		// Quint prints no sample count on this command without observations. Its successful
		// non-stopping completion is the runner's evidence that it exhausted the bound.
		explored = verdict.QuintExplored(out, false, bounds.Samples)
	}
	record := func(name string, v verdict.Verdict) {
		row := q.row(name, part.Part, "", v)
		row.Seed, row.Elapsed = bounds.Seed, out.Elapsed
		s.record(row)
	}
	holdRows := verdict.QuintHolds(out, holds, false, bounds.Samples)
	for _, p := range holds {
		if v := holdRows[p.Name]; v.Counterexample {
			record(p.Name, v)
		}
	}
	if out.Incomplete() || out.Code != 0 || explored.Explored == nil || *explored.Explored != samples {
		v := noResult(fmt.Sprintf("shard did not complete %d samples (exit %d; %s)", samples, out.Code, explored.Label()))
		v.Trace, v.Exploration = out.Text, explored
		record("", v)
		return interruptErr(ctx)
	}
	if part.Part == "hold" {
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
		if v.Status == "" {
			if !slices.Contains(part.Members, p.Name) {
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
	q, err := s.newSearch(ctx, m.Model, "simulate", bounds)
	if err != nil {
		return err
	}
	tasks := make(faultTasks, len(m.Part.Members))
	for _, f := range m.Faults {
		if !slices.Contains(m.Part.Members, f.Name) {
			continue
		}
		i := slices.IndexFunc(m.Properties, func(p manifest.Property) bool { return p.Name == f.Violates })
		if i < 0 {
			return fmt.Errorf("fault %s has no selected property %s", f.Name, f.Violates)
		}
		p := m.Properties[i]
		tasks[f.Name] = func(ctx context.Context) []faultCheck {
			return oneCheck(ctx, func(ctx context.Context) []report.Row {
				tree, err := s.faultTree(ctx, m.Model, f, treeOptions{})
				if err != nil {
					row := q.row(p.Name, "fault", f.Timeout, verdict.Verdict{})
					row.Fault = f.Name
					return faultTreeError(ctx, row, err)
				}
				defer s.removeTree(tree)
				return []report.Row{q.one(ctx, tree, p, "fault", f, f.Stage != "simulate")}
			})
		}
	}
	if len(tasks) != len(m.Part.Members) || len(tasks) == 0 {
		return fmt.Errorf("fault part %s has an incomplete fault inventory", m.Part.Name)
	}
	s.runFaults(ctx, m.Model, tasks, 1, nil)
	return interruptErr(ctx)
}
