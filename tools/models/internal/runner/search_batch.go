package runner

import (
	"cmp"
	"context"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type searchBatch struct {
	rows         []report.Row
	kind, limits string // limits replaces the stage's own in the batch's timing label.
	elapsed      *time.Duration
}

func (q *search) holdBatch(ctx context.Context, tree string, props []manifest.Property, follows bool) searchBatch {
	out, seed := q.run(ctx, tree, groupedFlags([]string{"--invariants"}, props), "hold")
	verdicts := verdict.QuintHolds(out, props, q.tlc(), q.bounds.Samples)
	batch := searchBatch{kind: "hold", elapsed: out.Elapsed, rows: make([]report.Row, 0, len(props))}
	var unresolved verdict.Exploration
	if len(verdicts) < len(props) {
		unresolved = verdict.QuintExplored(out, q.tlc(), q.bounds.Samples)
	}
	for _, p := range props {
		v, ok := verdicts[p.Name]
		if !ok {
			if !follows || !p.ChecksStage("exhaustive") {
				continue
			}
			v = sampledMiss("simulation stopped at a violation")
			v.Exploration = unresolved
		}
		row := q.row(p.Name, "hold", v)
		row.Seed, row.Elapsed = seed, out.Elapsed
		batch.rows = append(batch.rows, row)
	}
	return batch
}

func (q *search) witnessBatch(ctx context.Context, tree string, props []manifest.Property) searchBatch {
	q = q.forProperty(props[0])
	out, seed := q.run(ctx, tree, groupedFlags([]string{"--no-invariant", "--witnesses"}, props), "witness")
	verdicts := verdict.QuintWitnesses(out, props, q.bounds.Samples)
	batch := searchBatch{kind: "witness", elapsed: out.Elapsed, rows: make([]report.Row, 0, len(props))}
	var unresolved verdict.Exploration
	if len(verdicts) < len(props) {
		unresolved = verdict.QuintExplored(out, false, q.bounds.Samples)
	}
	for _, p := range props {
		v, ok := verdicts[p.Name]
		if !ok {
			v = sampledMiss("sampling found no deciding trace")
			v.Exploration = unresolved
		}
		row := q.row(p.Name, "witness", v)
		row.Seed, row.Elapsed = seed, out.Elapsed
		batch.rows = append(batch.rows, row)
	}
	return batch
}

func (q *search) baseline(ctx context.Context, tree string, props []manifest.Property, follows bool) map[string]report.Row {
	var holds, witnesses []manifest.Property
	for _, p := range props {
		switch {
		case p.Kind == "hold" && !p.Temporal:
			holds = append(holds, p)
		case searchKind(p) == "witness":
			witnesses = append(witnesses, p)
		}
	}
	var tasks []func(context.Context) searchBatch
	groupedHolds := len(holds) != 0 && !q.unavailable()
	groupedWitnesses := len(witnesses) != 0 && !q.tlc()
	if q.faultModule != nil {
		// The fault module's one call is independent of the baseline, so it starts first,
		// beside the property checks; its rows wait for their properties' verdicts below.
		tasks = append(tasks, func(ctx context.Context) searchBatch { return q.faultModule.batch(ctx, tree) })
	}
	if groupedHolds {
		tasks = append(tasks, func(ctx context.Context) searchBatch { return q.holdBatch(ctx, tree, holds, follows) })
	}
	if groupedWitnesses {
		tasks = append(tasks, func(ctx context.Context) searchBatch { return q.witnessBatch(ctx, tree, witnesses) })
	}
	one := func(ctx context.Context, p manifest.Property) searchBatch {
		row := q.one(ctx, tree, p, searchKind(p), "", !q.tlc() && p.Kind != "hold")
		return searchBatch{rows: []report.Row{row}, kind: searchKind(p), elapsed: row.Elapsed}
	}
	for _, p := range props {
		if groupedHolds && p.Kind == "hold" && !p.Temporal || groupedWitnesses && searchKind(p) == "witness" {
			continue
		}
		tasks = append(tasks, func(ctx context.Context) searchBatch { return one(ctx, p) })
	}
	rows := make(map[string]report.Row, len(props))
	var faultRows []report.Row
	collect := func(_ int, batch searchBatch) {
		q.results.Time(q.model.ID, q.stage, batch.kind+" "+cmp.Or(batch.limits, q.limits), batch.elapsed)
		for _, row := range batch.rows {
			if row.Fault != "" {
				faultRows = append(faultRows, row)
			} else {
				rows[row.Property] = row
			}
		}
	}
	workers := max(1, q.workers)
	runCheckPool(ctx, q.options.Jobs, workers, len(tasks), func(ctx context.Context, i int) searchBatch { return tasks[i](ctx) }, collect)
	// A combined violation can leave holds undecided; only these need a second wave.
	var unresolved []manifest.Property
	for _, p := range props {
		if _, ok := rows[p.Name]; !ok {
			unresolved = append(unresolved, p)
		}
	}
	runCheckPool(ctx, q.options.Jobs, workers, len(unresolved), func(ctx context.Context, i int) searchBatch { return one(ctx, unresolved[i]) }, collect)
	for _, p := range props {
		row, ok := rows[p.Name]
		if !ok {
			continue
		} // A plain interruption does not start queued checks.
		if follows && p.ChecksStage("exhaustive") {
			row = deferSample(row)
		}
		rows[p.Name] = row
		q.record(row)
	}
	for _, row := range faultRows {
		base, ok := rows[row.Property]
		if !ok {
			continue // A plain interruption left the property unchecked.
		}
		if base.Verdict.Status != verdict.Pass {
			row.Verdict, row.Seed, row.Elapsed = noResult(limitDetail(ctx, unpatched)), "", nil
		}
		q.record(row)
	}
	return rows
}
