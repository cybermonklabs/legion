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
	held         time.Duration // A combined hold run's own checker time, without the transpile it ran.
	group        int           // The selector group of a combined hold run's holds.
	completed    bool          // Its call completed, though a row may have no result: a witness no trace reached.
}

// holdBatch runs the holds of one selector group together, in one run of their entry.
func (q *search) holdBatch(ctx context.Context, tree string, props []manifest.Property, follows bool) searchBatch {
	q = q.forProperty(props[0])
	out, seed := q.run(ctx, tree, check{flags: groupedFlags([]string{"--invariants"}, props), tlc: holdCheck(props)}, "hold", "")
	verdicts := verdict.QuintHolds(out, props, q.tlc(), q.bounds.Samples)
	batch := searchBatch{kind: "hold", elapsed: out.Elapsed, rows: make([]report.Row, 0, len(props))}
	if out.Elapsed != nil {
		// The hold bound covers the TLC run alone, not the transpile its time includes.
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

func (q *search) witnessBatch(ctx context.Context, tree string, props []manifest.Property) searchBatch {
	q = q.forProperty(props[0])
	out, seed := q.run(ctx, tree, check{flags: groupedFlags([]string{"--no-invariant", "--witnesses"}, props)}, "witness", "")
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
	return batch
}

// baseline runs a stage's unpatched checks. needs returns a nil wait for a check this stage runs at
// once; otherwise it returns wait, closed once the stage can tell whether it still needs the check,
// and needed, which then tells. Such a check enters the pool once wait is closed, after every check
// that runs at once, so it holds no task worker while it waits.
func (q *search) baseline(ctx context.Context, tree string, props []manifest.Property, follows bool, needs func(manifest.Property) (wait <-chan struct{}, needed func() bool)) map[string]report.Row {
	if interruptErr(ctx) != nil {
		return nil
	}
	if needs == nil {
		needs = func(manifest.Property) (<-chan struct{}, func() bool) { return nil, nil }
	}
	// A combined hold run checks the holds of one entry from one initializer and step, so the holds
	// share a run only within such a selector group. A hold that Apalache checks runs alone. A hold
	// with induction proofs runs no TLC search here: its row stands on its proofs' rows.
	var holds [][]manifest.Property
	var witnesses []manifest.Property
	inducted := func(p manifest.Property) bool { return q.induction != nil && p.Induction != nil }
	grouped := func(p manifest.Property) bool {
		return p.Kind == "hold" && !p.Temporal && !q.byApalache(p) && !inducted(p)
	}
	for _, p := range props {
		switch {
		case grouped(p):
			entry := q.bounds.Entry(q.model.Quint, q.stage, p)
			i := slices.IndexFunc(holds, func(group []manifest.Property) bool {
				return q.bounds.Entry(q.model.Quint, q.stage, group[0]).Same(entry)
			})
			if i < 0 {
				i, holds = len(holds), append(holds, nil)
			}
			holds[i] = append(holds[i], p)
		case searchKind(p) == "witness":
			witnesses = append(witnesses, p)
		}
	}
	var tasks []func(context.Context) searchBatch
	groupedHolds := len(holds) != 0 && !q.unavailable()
	groupedWitnesses := len(witnesses) != 0 && !q.tlc()
	if groupedHolds {
		for i, group := range holds {
			tasks = append(tasks, func(ctx context.Context) searchBatch {
				batch := q.holdBatch(ctx, tree, group, follows)
				batch.group = i
				return batch
			})
		}
	}
	if groupedWitnesses {
		tasks = append(tasks, func(ctx context.Context) searchBatch { return q.witnessBatch(ctx, tree, witnesses) })
	}
	one := func(ctx context.Context, p manifest.Property) searchBatch {
		row := q.one(ctx, tree, p, searchKind(p), manifest.Fault{}, !q.tlc() && p.Kind != "hold")
		batch := searchBatch{rows: []report.Row{row}, kind: searchKind(p), elapsed: row.Elapsed}
		if q.byApalache(p) {
			batch.limits = q.forProperty(p).limits
		}
		return batch
	}
	var waiting []func(context.Context) searchBatch
	var waits []<-chan struct{}
	for _, p := range props {
		if groupedHolds && grouped(p) || groupedWitnesses && searchKind(p) == "witness" {
			continue
		}
		if inducted(p) {
			// It enters the pool once its proofs' rows are published, as a check waiting for its
			// simulated row does, so it holds no task worker while the proofs run.
			wait, row := q.induction(p)
			waiting, waits = append(waiting, func(ctx context.Context) searchBatch {
				return searchBatch{rows: []report.Row{row(ctx)}, kind: "induction"}
			}), append(waits, wait)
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
		// The fault module's one call is independent of the baseline, so it starts first, beside
		// the property checks. Collection, which an interrupt stops at a check it cut short, reaches
		// it last, so an interrupt during the stage's longest call keeps the property rows that
		// finished. Its rows wait for their properties' verdicts below.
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
	held := map[int]time.Duration{}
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
		held[batch.group] += batch.held
	}
	// finish gives a row the form the stage records: a simulated sample TLC follows is deferred
	// where it missed, and a simulated pass that only TLC can end awaits it.
	finish := func(p manifest.Property, row report.Row) report.Row {
		if follows && p.ChecksStage("exhaustive") {
			row = deferSample(row)
			// A simulated pass of a hold, or of a check another entry decides, ends no property.
			row.AwaitingTLC = row.Verdict.Status == verdict.Pass && (p.Kind == "hold" || q.backed == nil || !q.backed(p))
		}
		return row
	}
	// publish tells decided each row a batch decided as soon as the batch returns, before the
	// stage's other checks end; a hold a combined violation left undecided waits for its rerun.
	publish := func(batch searchBatch) searchBatch {
		if q.decided == nil {
			return batch
		}
		for _, row := range batch.rows {
			if row.Fault != "" {
				continue // A fault module's row names the property its fault breaks, but decides none.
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
	// A combined violation can leave holds undecided; only these need a second wave. A hold with
	// induction is in no combined run, so none leaves it undecided.
	var unresolved []manifest.Property
	for _, p := range props {
		if _, ok := rows[p.Name]; !ok && !settled[p.Name] && !inducted(p) {
			unresolved = append(unresolved, p)
		}
	}
	rerun := func(ctx context.Context, i int) searchBatch { return one(ctx, unresolved[i]) }
	if q.tlc() && len(unresolved) != 0 {
		rerun = q.holdReruns(unresolved, holds, held, one)
	}
	runCheckPool(ctx, q.options.Jobs, workers, len(unresolved), func(ctx context.Context, i int) searchBatch { return publish(rerun(ctx, i)) }, unfinished, collect)
	for _, p := range props {
		row, ok := rows[p.Name]
		if !ok {
			continue
		} // A plain interruption does not start queued checks.
		row = finish(p, row)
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

// holdReruns runs alone each hold that a combined TLC violation left undecided. The reruns of a
// selector group share evenly what that group's combined run left of the hold bound, so each
// group's hold runs together stay within the one hold bound that the deep budget and the Job
// deadline count for it, and no rerun's bound depends on how long another took.
func (q *search) holdReruns(holds []manifest.Property, groups [][]manifest.Property, held map[int]time.Duration, one func(context.Context, manifest.Property) searchBatch) func(context.Context, int) searchBatch {
	bound := parseBound(q.timeout("hold", ""))
	shares := make([]time.Duration, len(holds))
	for g, group := range groups {
		var undecided []int
		for i, p := range holds {
			if slices.ContainsFunc(group, func(member manifest.Property) bool { return member.Name == p.Name }) {
				undecided = append(undecided, i)
			}
		}
		for _, i := range undecided {
			shares[i] = max(0, (bound-held[g])/time.Duration(len(undecided))).Truncate(time.Millisecond)
		}
	}
	return func(ctx context.Context, i int) searchBatch {
		p, share := holds[i], shares[i]
		p.Timeout = share.String()
		var batch searchBatch
		if share > 0 {
			batch = one(ctx, p)
		} else {
			batch = searchBatch{kind: "hold", rows: []report.Row{q.forProperty(p).row(p.Name, "hold", p.Timeout, noResult("no time was left of the hold bound"))}}
		}
		if v := &batch.rows[0].Verdict; v.Status == verdict.NoResult {
			v.Detail = "after a combined hold violation, " + v.Detail
		}
		return batch
	}
}
