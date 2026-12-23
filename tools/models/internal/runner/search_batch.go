package runner

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/report"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

type searchBatch struct {
	rows         []report.Row
	kind, limits string
	elapsed      *time.Duration
	settled      string
	held         time.Duration
	completed    bool
}

func (q *search) holdBatch(ctx context.Context, tree string, props []manifest.Property, follows bool) searchBatch {
	out, seed := q.run(ctx, tree, check{flags: groupedFlags([]string{"--invariants"}, props), tlc: holdCheck(props)}, "hold", "")
	verdicts := verdict.QuintHolds(out, props, q.tlc(), q.bounds.Samples)
	batch := searchBatch{kind: "hold", elapsed: out.Elapsed, rows: make([]report.Row, 0, len(props))}
	if out.Elapsed != nil {
		batch.held = *out.Elapsed - meterOf(ctx).transpiled()
	}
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
		row := q.row(p.Name, "hold", "", v)
		row.Seed, row.Elapsed = seed, out.Elapsed
		batch.rows = append(batch.rows, row)
	}
	return batch
}

// witnessBatch runs the witnesses together. On a simulation it also checks the selected inductive
// holds as invariants, a second engine on what the inductive stage proves: a violation fails a hold
// here, and a clean run leaves the hold to its inductive row.
func (q *search) witnessBatch(ctx context.Context, tree string, props []manifest.Property) searchBatch {
	q = q.forProperty(props[0])
	flags := []string{"--no-invariant"}
	if len(q.inductive) != 0 {
		flags = groupedFlags([]string{"--invariants"}, q.inductive)
	}
	out, seed := q.run(ctx, tree, check{flags: groupedFlags(append(flags, "--witnesses"), props)}, "witness", "")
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
		row := q.row(p.Name, "witness", "", v)
		row.Seed, row.Elapsed = seed, out.Elapsed
		batch.rows = append(batch.rows, row)
	}
	if len(q.inductive) != 0 {
		holds := verdict.QuintHolds(out, q.inductive, false, q.bounds.Samples)
		for _, p := range q.inductive {
			if v := holds[p.Name]; v.Status == verdict.Fail {
				row := q.row(p.Name, "witness", "", v)
				row.Seed, row.Elapsed = seed, out.Elapsed
				batch.rows = append(batch.rows, row)
			}
		}
	}
	return batch
}

func (q *search) baseline(ctx context.Context, tree string, props []manifest.Property, follows bool, needs func(manifest.Property) (wait <-chan struct{}, needed func() bool)) map[string]report.Row {
	if interruptErr(ctx) != nil {
		return nil
	}
	if needs == nil {
		needs = func(manifest.Property) (<-chan struct{}, func() bool) { return nil, nil }
	}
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
	if groupedHolds {
		tasks = append(tasks, func(ctx context.Context) searchBatch { return q.holdBatch(ctx, tree, holds, follows) })
	}
	if groupedWitnesses {
		tasks = append(tasks, func(ctx context.Context) searchBatch { return q.witnessBatch(ctx, tree, witnesses) })
	}
	one := func(ctx context.Context, p manifest.Property) searchBatch {
		row := q.one(ctx, tree, p, searchKind(p), manifest.Fault{}, !q.tlc() && p.Kind != "hold")
		return searchBatch{rows: []report.Row{row}, kind: searchKind(p), elapsed: row.Elapsed}
	}
	var waiting []func(context.Context) searchBatch
	var waits []<-chan struct{}
	for _, p := range props {
		if groupedHolds && p.Kind == "hold" && !p.Temporal || groupedWitnesses && searchKind(p) == "witness" {
			continue
		}
		if wait, needed := needs(p); wait != nil {
			waiting, waits = append(waiting, func(ctx context.Context) searchBatch {
				if !needed() {
					return searchBatch{kind: searchKind(p), settled: p.Name}
				}
				return one(ctx, p)
			}), append(waits, wait)
			continue
		}
		tasks = append(tasks, func(ctx context.Context) searchBatch { return one(ctx, p) })
	}
	now := make(chan struct{})
	close(now)
	ready := make([]<-chan struct{}, len(tasks), len(tasks)+len(waiting)+1)
	for i := range ready {
		ready[i] = now
	}
	tasks, ready = append(tasks, waiting...), append(ready, waits...)
	var order []int
	if q.faultModule != nil {
		order = make([]int, 0, len(tasks)+1)
		order = append(order, len(tasks))
		for i := range tasks {
			order = append(order, i)
		}
		tasks = append(tasks, func(ctx context.Context) searchBatch { return q.faultModule.batch(ctx, tree) })
		ready = append(ready, now)
	}
	rows := make(map[string]report.Row, len(props))
	var faultRows []report.Row
	settled := make(map[string]bool)
	var held time.Duration
	collect := func(_ int, batch searchBatch, used report.Usage) {
		q.time(q.model.ID, q.stage, batch.kind+" "+cmp.Or(batch.limits, q.limits), batch.elapsed, used)
		for _, row := range batch.rows {
			if row.Fault != "" {
				faultRows = append(faultRows, row)
			} else {
				rows[row.Property] = row
			}
		}
		if batch.settled != "" {
			settled[batch.settled] = true
		}
		held += batch.held
	}
	finish := func(p manifest.Property, row report.Row) report.Row {
		if follows && p.ChecksStage("exhaustive") {
			row = deferSample(row)
			row.AwaitingTLC = row.Verdict.Status == verdict.Pass && (p.Kind == "hold" || q.backed == nil || !q.backed(p))
		}
		return row
	}
	publish := func(batch searchBatch) searchBatch {
		if q.decided == nil {
			return batch
		}
		for _, row := range batch.rows {
			if row.Fault != "" {
				continue
			}
			if i := slices.IndexFunc(props, func(p manifest.Property) bool { return p.Name == row.Property }); i >= 0 {
				final := finish(props[i], row)
				q.decided(row.Property, &final)
			}
		}
		if batch.settled != "" {
			q.decided(batch.settled, nil)
		}
		return batch
	}
	workers := max(1, q.workers)
	unfinished := func(batch searchBatch) bool {
		return batch.settled == "" && !batch.completed && unfinishedRows(batch.rows)
	}
	runCheckPoolWhenReady(ctx, q.options.Jobs, workers, ready, order, func(ctx context.Context, i int) searchBatch { return publish(tasks[i](ctx)) }, unfinished, collect)
	var unresolved []manifest.Property
	for _, p := range props {
		if _, ok := rows[p.Name]; !ok && !settled[p.Name] {
			unresolved = append(unresolved, p)
		}
	}
	rerun := func(ctx context.Context, i int) searchBatch { return one(ctx, unresolved[i]) }
	if q.tlc() && len(unresolved) != 0 {
		rerun = q.holdReruns(unresolved, held, one)
	}
	runCheckPool(ctx, q.options.Jobs, workers, len(unresolved), func(ctx context.Context, i int) searchBatch { return publish(rerun(ctx, i)) }, unfinished, collect)
	for _, p := range props {
		row, ok := rows[p.Name]
		if !ok {
			continue
		}
		row = finish(p, row)
		rows[p.Name] = row
		q.record(row)
	}
	for _, p := range q.inductive {
		if row, ok := rows[p.Name]; ok {
			q.record(row)
		}
	}
	for _, row := range faultRows {
		base, ok := rows[row.Property]
		if !ok {
			continue
		}
		if base.Verdict.Status != verdict.Pass {
			row.Verdict, row.Seed, row.Elapsed = noResult(limitDetail(ctx, unpatched)), "", nil
		}
		q.record(row)
	}
	return rows
}

func (q *search) holdReruns(holds []manifest.Property, held time.Duration, one func(context.Context, manifest.Property) searchBatch) func(context.Context, int) searchBatch {
	share := max(0, (parseBound(q.timeout("hold", ""))-held)/time.Duration(len(holds))).Truncate(time.Millisecond)
	return func(ctx context.Context, i int) searchBatch {
		p := holds[i]
		p.Timeout = share.String()
		var batch searchBatch
		if share > 0 {
			batch = one(ctx, p)
		} else {
			batch = searchBatch{kind: "hold", rows: []report.Row{q.row(p.Name, "hold", p.Timeout, noResult("no time was left of the hold bound"))}}
		}
		if v := &batch.rows[0].Verdict; v.Status == verdict.NoResult {
			v.Detail = "after a combined hold violation, " + v.Detail
		}
		return batch
	}
}
