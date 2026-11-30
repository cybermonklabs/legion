package evals

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
)

// checkpointTrace traces the statements a pass sends (dispatch://INFRA-2918, phase D; the
// architect's ruling dispatch://INFRA-2918/comment/b0fc2a92-62d9-46ea-846f-5c30454db472): it runs
// hook once, as the settings rewrite sends its first read of the deploy repository's runs (the
// push runs' list of rewriteCards, the deploy runs' of rewriteSettings), on a connection of the
// test's own, and it records in order each page write of day rows, as legion or delivery by the
// slugs of the evals its rows name (of a project or an owner key), and each publication of a
// settings rewrite, the mark its transaction sets before it writes anything (MarkSettingsRewrite);
// at the publication it calls cancel where that is set.
type checkpointTrace struct {
	mu     sync.Mutex
	hook   func()
	cancel func()
	events []string
}

func (c *checkpointTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.hook != nil && (strings.Contains(data.SQL, "run.event = 'push'") || strings.Contains(data.SQL, "kind = 'deploy' and head_branch = 'main' order by")):
		hook := c.hook
		c.hook = nil
		hook()
	case strings.Contains(data.SQL, "set_config('dispatch.eval_days_cause'") && slices.Contains(data.Args, any(delivery.EvalDaysWrittenBySettingsRewrite)):
		c.events = append(c.events, "publish")
		if c.cancel != nil {
			c.cancel()
		}
	case strings.HasPrefix(strings.TrimSpace(data.SQL), "insert into eval_days ("):
		for _, arg := range data.Args {
			ids, ok := arg.([]string)
			if !ok || len(ids) == 0 {
				continue
			}
			slug := ids[0][strings.LastIndex(ids[0], "/")+1:]
			switch {
			case slices.Contains(legionDaySlugs, slug):
				c.events = append(c.events, "legion")
			case slices.Contains(deliveryDaySlugs, slug):
				c.events = append(c.events, "delivery")
			default:
				continue
			}
			break
		}
	}
	return ctx
}

func (c *checkpointTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// take answers the events recorded since the last take, and forgets them.
func (c *checkpointTrace) take() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	taken := c.events
	c.events = nil
	return taken
}

// arm sets the hook the next rewrite's first read runs, and cancel, which its publication calls.
func (c *checkpointTrace) arm(hook, cancel func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hook, c.cancel = hook, cancel
}

// newCheckpointRig is a refresher over deliverytest's delivery history and legiontest's Legion
// history (seedHistories), settled, whose passes each walk walkBatch days. Every production job
// that succeeded records the apply step settingsApplyStep, skipped on the runs whose id ends in 3,
// as newSettingsHistory's do, so naming the step moves the production rule's verdicts.
func newCheckpointRig(t *testing.T) (*refresherRig, deliveryseed.Fixture, legionseed.Fixture) {
	t.Helper()
	r := newRefresherRig(t)
	r.batch = walkBatch
	deliveries, legion := r.seedHistories(t)
	r.exec(t, "record the production jobs' apply step", `
		update delivery_run_jobs
		set apply_step = $2, apply_step_conclusion = case when run_id % 10 = 3 then 'skipped' else 'success' end
		where repo = $1 and name = any($3) and conclusion = 'success'
	`, deliveries.DeployRepo, settingsApplyStep, deliveries.Settings.ProductionJobNames)
	r.settle(t)
	return r, deliveries, legion
}

// traceCheckpoints traces r's registry (checkpointTrace).
func (r *refresherRig) traceCheckpoints(t *testing.T) *checkpointTrace {
	t.Helper()
	trace := &checkpointTrace{}
	r.registry = r.tracedStore(t, trace)
	return trace
}

// moveClose moves the close of issue a day earlier in issue_facts, as the Legion facts consumer
// writes it, and moves the change log's outbox into the log, as its write does after its commit:
// a facts change that names the issue's close day before and after. It answers the change's seq.
func (r *refresherRig) moveClose(t *testing.T, issue string) int64 {
	t.Helper()
	r.exec(t, "move "+issue+"'s close", `update issue_facts set closed_at = closed_at - interval '1 day', updated_at = now() where issue_key = $1`, issue)
	return r.drainedHead(t, delivery.ChangeKindIssueFacts)
}

// drainedHead moves the change log's outbox into the log and answers the newest seq of kind.
func (r *refresherRig) drainedHead(t *testing.T, kind string) int64 {
	t.Helper()
	if _, err := delivery.DrainPending(t.Context(), r.database.Pool); err != nil {
		t.Fatalf("drain the change log's outbox: %v", err)
	}
	return int64(r.count(t, `select coalesce(max(seq), 0)::int from delivery_changes where kind = $1`, kind))
}

// changeCursor is the refresher's committed position in the change log.
func (r *refresherRig) changeCursor(t *testing.T) int64 {
	t.Helper()
	return int64(r.count(t, `select position::int from eval_days_cursor where name = 'delivery_changes'`))
}

// closedIssue is an issue of project that issue_facts holds closed, the one closed last.
func (r *refresherRig) closedIssue(t *testing.T, project string) string {
	t.Helper()
	var issue string
	if err := r.database.Pool.QueryRow(t.Context(), `select issue_key from issue_facts where project_key = $1 and closed_at is not null
		order by closed_at desc, issue_key limit 1`, project).Scan(&issue); err != nil {
		t.Fatalf("find a closed issue of %s: %v", project, err)
	}
	return issue
}

// expectWalked is expectSameAsWalk over the delivery and the Legion rows.
func (r *refresherRig) expectWalked(t *testing.T, what string, walk *refresherRig) {
	t.Helper()
	walk.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
	walk.settle(t)
	r.expectCutAsWalk(t, what, deliveryCut, walk)
	r.expectCutAsWalk(t, what, legionCut, walk)
}

// before reports whether events holds want before publish, the rewrite's publication, and none
// of avoid before it.
func before(events []string, want, avoid string) (bool, bool) {
	publish := slices.Index(events, "publish")
	if publish < 0 {
		return false, false
	}
	return slices.Contains(events[:publish], want), slices.Contains(events[:publish], avoid)
}

// TestALegionChangeDuringASettingsRewriteIsWrittenBeforeItsPublication (the architect's first
// test): two databases load one delivery and one Legion history and walk them whole. In the
// first, two settings changes are saved in turn, the staging gate renamed (rewriteCards) and then
// the production apply step named (rewriteSettings), and as each pass's rewrite sends its first
// read of the deploy repository's runs, a Legion issue's close moves, a facts change committed on
// another connection. Each pass writes that issue's Legion days before the rewrite's
// publication, writes no delivery day before it, and commits a change cursor that passes the facts
// change; the first then holds what the second's whole walk holds after the same changes.
func TestALegionChangeDuringASettingsRewriteIsWrittenBeforeItsPublication(t *testing.T) {
	t.Parallel()
	rewriting, deliveries, legion := newCheckpointRig(t)
	walking, _, _ := newCheckpointRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	for _, change := range []struct {
		what   string
		change func(*delivery.DeliverySettings)
	}{
		{"the staging gate renamed", func(s *delivery.DeliverySettings) { s.StagingE2EJobName = new("staging-e2e / run-v2") }},
		{"the apply step named", func(s *delivery.DeliverySettings) { s.ProductionApplyStepName = new(settingsApplyStep) }},
	} {
		change.change(&settings)
		issue := rewriting.closedIssue(t, legion.Project)
		rewriting.putSettings(t, settings, alice)
		walking.putSettings(t, settings, alice)
		var seq int64
		trace.arm(func() { seq = rewriting.moveClose(t, issue) }, nil)
		trace.take()
		rewriting.pass(t)
		events := trace.take()
		if seq == 0 {
			t.Fatalf("%s: the pass sent no read of the deploy repository's runs, so no facts change committed during its rewrite (it sent %v)", change.what, events)
		}
		legionFirst, deliveryFirst := before(events, "legion", "delivery")
		if !legionFirst || deliveryFirst {
			t.Errorf("%s: the pass wrote %v, want %s's Legion days before the rewrite's publication and no delivery day before it", change.what, events, issue)
		}
		if cursor := rewriting.changeCursor(t); cursor < seq {
			t.Errorf("%s: the pass committed the change cursor at %d, before the facts change at %d", change.what, cursor, seq)
		}
		walking.moveClose(t, issue)
		rewriting.expectWalked(t, change.what+", "+issue+"'s close moved during its rewrite", walking)
		t.Logf("%s: the pass wrote %v; the facts change at %d", change.what, events, seq)
	}
}

// TestAStopBetweenACheckpointsLegionWriteAndThePublicationLosesNothing (the architect's second
// test): over the same histories, the staging gate is renamed, a Legion issue's close moves during
// the rewrite's reads, and the pass is stopped as the rewrite publishes: its context ends,
// so the publication's transaction and the page's commit fail, after the checkpoint wrote the
// issue's Legion days. The change cursor stands before the facts change, and the Legion rows hold
// the change already. The next pass, the restart's, reads the change again and publishes the
// rewrite: the Legion rows are the same as after the stop, and the rows equal a whole walk's
// after the same changes; so the change is neither lost nor applied twice to a different result.
func TestAStopBetweenACheckpointsLegionWriteAndThePublicationLosesNothing(t *testing.T) {
	t.Parallel()
	rewriting, deliveries, legion := newCheckpointRig(t)
	walking, _, _ := newCheckpointRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new("staging-e2e / run-v2")
	issue := rewriting.closedIssue(t, legion.Project)
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	walking.moveClose(t, issue)
	stopped := rewriting.changeCursor(t)
	var seq int64
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	trace.arm(func() { seq = rewriting.moveClose(t, issue) }, cancel)
	if _, err := rewriting.horizon.Await(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rewriting.registry.refresh(ctx, RefresherDeps{Horizon: rewriting.horizon, Build: rewriting.build},
		refresherSchedule{gap: RefresherGap, page: refresherPage, batch: rewriting.batch, now: func() time.Time { return rewriting.now }}, rewriting.seeds, &gapBatch{}); err == nil {
		t.Fatal("the pass stopped at the rewrite's publication answered no error")
	}
	events := trace.take()
	if legionFirst, _ := before(events, "legion", "delivery"); !legionFirst || seq == 0 {
		t.Fatalf("the stopped pass wrote %v, want %s's Legion days before the publication it stopped at", events, issue)
	}
	if cursor := rewriting.changeCursor(t); cursor != stopped {
		t.Errorf("the stopped pass moved the change cursor from %d to %d", stopped, cursor)
	}
	afterStop := rewriting.valuesOf(t, legionCut)
	rewriting.pass(t)
	if cursor := rewriting.changeCursor(t); cursor < seq {
		t.Errorf("the restart's pass committed the change cursor at %d, before the facts change at %d", cursor, seq)
	}
	if differ := sameValues(rewriting.valuesOf(t, legionCut), afterStop, rowFacts); len(differ) > 0 {
		t.Errorf("the restart's pass wrote the Legion rows otherwise than the stopped pass's checkpoint, first ones:\n\t%s", strings.Join(differ, "\n\t"))
	}
	rewriting.expectWalked(t, "a stop between the checkpoint's Legion write and the publication, then a restart", walking)
}

// TestADeliveryChangeDuringASettingsRewriteWaitsForItsPublication (the architect's third test):
// over the same histories, the staging gate is renamed, and as the rewrite sends its first read of
// the deploy repository's runs, a production job of the deploy repository fails, a delivery change
// committed on another connection. The pass writes no delivery day before the rewrite's
// publication, and writes the job's days after it; the first then holds what the second's whole walk
// holds after the same changes.
func TestADeliveryChangeDuringASettingsRewriteWaitsForItsPublication(t *testing.T) {
	t.Parallel()
	rewriting, deliveries, _ := newCheckpointRig(t)
	walking, _, _ := newCheckpointRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new("staging-e2e / run-v2")
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	repo, run, job := firstProductionJob(t, rewriting)
	fail := func(r *refresherRig) int64 {
		r.exec(t, "fail a production job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = $3`, repo, run, job)
		return r.drainedHead(t, delivery.ChangeKindRunJob)
	}
	var seq int64
	trace.arm(func() { seq = fail(rewriting) }, nil)
	rewriting.pass(t)
	events := trace.take()
	if seq == 0 {
		t.Fatalf("the pass sent no read of the deploy repository's runs, so no job change committed during its rewrite (it sent %v)", events)
	}
	publish := slices.Index(events, "publish")
	if _, deliveryFirst := before(events, "", "delivery"); publish < 0 || deliveryFirst || !slices.Contains(events[publish:], "delivery") {
		t.Errorf("the pass wrote %v, want no delivery day before the rewrite's publication, and the failed job's days after it", events)
	}
	fail(walking)
	rewriting.expectWalked(t, "a production job failed during the rewrite", walking)
	t.Logf("the pass wrote %v; the job change at %d", events, seq)
}
