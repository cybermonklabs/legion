package evals

import (
	"context"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/deliveryseed"
	"github.com/sjawhar/envoy/internal/dispatch/delivery/measures"
	"github.com/sjawhar/envoy/internal/dispatch/legion/legionseed"
)

// checkpointTrace traces the statements a pass sends (dispatch://INFRA-2918, phase D; the
// architect's rulings dispatch://INFRA-2918/comment/b0fc2a92-62d9-46ea-846f-5c30454db472 and
// dispatch://INFRA-2918/comment/7bef537c-74cd-4604-b94e-f1f240abb7cd): it runs hook once, as the
// settings rewrite sends its first read of the deploy repository's runs (the push runs' list of
// rewriteCards, the deploy runs' of rewriteSettings), or, where staged is set, as the rewrite
// first stages a row it built, after its reads and its first checkpoint, so its last checkpoint
// takes what the hook commits and the rows it built hold none of it; on a connection of the
// test's own. It records in order each page write of day rows, as legion or delivery by the slugs
// of the evals its rows name (of a project or an owner key), a delivery write with the slug of
// every eval it names (named), and each publication of a settings rewrite, the mark its
// transaction sets before it writes anything (MarkSettingsRewrite); at the publication it calls
// publish where that is set: a stop's cancel, or a read of the rows as they stand before the
// publication writes any. Where written is set (armWritten) it runs it once, as the first write of
// delivery day rows before the publication, a checkpoint's, sends its rows.
type checkpointTrace struct {
	mu      sync.Mutex
	hook    func()
	staged  bool
	publish func()
	written func()
	events  []string
	named   [][]string
}

// fires reports whether the statement is the one the hook runs at.
func (c *checkpointTrace) fires(statement string) bool {
	if c.staged {
		return strings.Contains(statement, "insert into eval_rebuild_days (")
	}
	return strings.Contains(statement, "run.event = 'push'") || strings.Contains(statement, "kind = 'deploy' and head_branch = 'main' order by")
}

func (c *checkpointTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case c.hook != nil && c.fires(data.SQL):
		hook := c.hook
		c.hook = nil
		hook()
	case strings.Contains(data.SQL, "set_config('dispatch.eval_days_cause'") && slices.Contains(data.Args, any(delivery.EvalDaysWrittenBySettingsRewrite)):
		c.note("publish", nil)
		if c.publish != nil {
			c.publish()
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
				c.note("legion", nil)
			case slices.Contains(deliveryDaySlugs, slug):
				slugs := map[string]bool{}
				for _, id := range ids {
					slugs[id[strings.LastIndex(id, "/")+1:]] = true
				}
				c.note("delivery", slices.Sorted(maps.Keys(slugs)))
				if c.written != nil && !slices.Contains(c.events, "publish") {
					written := c.written
					c.written = nil
					written()
				}
			default:
				continue
			}
			break
		}
	}
	return ctx
}

func (c *checkpointTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// note records one event, with the slugs a delivery write names.
func (c *checkpointTrace) note(event string, slugs []string) {
	c.events, c.named = append(c.events, event), append(c.named, slugs)
}

// take answers the events recorded since the last take, and forgets them.
func (c *checkpointTrace) take() []string {
	events, _ := c.takeNamed()
	return events
}

// takeNamed is take with, beside each event, the slugs of the evals a delivery write names, nil
// for any other event.
func (c *checkpointTrace) takeNamed() ([]string, [][]string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	events, named := c.events, c.named
	c.events, c.named = nil, nil
	return events, named
}

// arm sets the hook the next rewrite's first read runs, and publish, which its publication calls.
func (c *checkpointTrace) arm(hook, publish func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hook, c.staged, c.publish = hook, false, publish
}

// armStaged is arm with hook run as the next rewrite first stages a row it built: after its reads,
// its first checkpoint and its build, before the checkpoint that precedes its publication.
func (c *checkpointTrace) armStaged(hook, publish func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.hook, c.staged, c.publish = hook, true, publish
}

// armWritten sets the hook the next write of delivery day rows before the rewrite's publication,
// a checkpoint's, runs as it sends its first row insert: after the checkpoint read the change log
// and before it commits its write. It leaves what arm and armStaged set as it is.
func (c *checkpointTrace) armWritten(hook func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.written = hook
}

// deliveryWrites splits the delivery writes a pass sent (takeNamed) at its rewrite's first
// publication: the slugs of the evals the writes before it name, and of those after it, each
// sorted and once, and whether the pass published at all.
func deliveryWrites(events []string, named [][]string) (early, late []string, published bool) {
	publish := slices.Index(events, "publish")
	if publish < 0 {
		return nil, nil, false
	}
	sides := [2]map[string]bool{{}, {}}
	for i, event := range events {
		if event != "delivery" {
			continue
		}
		side := sides[0]
		if i > publish {
			side = sides[1]
		}
		for _, slug := range named[i] {
			side[slug] = true
		}
	}
	return slices.Sorted(maps.Keys(sides[0])), slices.Sorted(maps.Keys(sides[1])), true
}

// evalRows is r's stored rows of the evals slugs names, of every project and owner key, by
// rowKey, without the moment and the build of their last write (valuesOf); where day is not nil,
// those of that day alone.
func (r *refresherRig) evalRows(t *testing.T, slugs []string, day *time.Time) map[string]DayRow {
	t.Helper()
	rows := r.valuesOf(t, deliveryCut)
	maps.DeleteFunc(rows, func(_ string, row DayRow) bool {
		return !slices.Contains(slugs, row.EvalID[strings.LastIndex(row.EvalID, "/")+1:]) || day != nil && !row.Day.Equal(*day)
	})
	return rows
}

// unmovedSlugs is the delivery family's evals but those of moved.
func unmovedSlugs(moved []string) []string {
	return slices.DeleteFunc(slices.Clone(deliveryDaySlugs), func(slug string) bool { return slices.Contains(moved, slug) })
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

// failAProductionJob answers a write that fails the first production job of a deploy run that
// succeeded (firstProductionJob, read of r), a delivery change committed on a connection of the
// test's own, and the change's seq once the outbox is in the log.
func failAProductionJob(t *testing.T, r *refresherRig) func(*refresherRig) int64 {
	t.Helper()
	repo, run, job := firstProductionJob(t, r)
	return func(r *refresherRig) int64 {
		r.exec(t, "fail a production job", `update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and name = $3`, repo, run, job)
		return r.drainedHead(t, delivery.ChangeKindRunJob)
	}
}

// TestADeliveryChangeDuringACardRewriteIsWrittenBeforeItsPublicationButForTheMovedEvals (the
// architect's third test, as cut W changed it, dispatch://INFRA-2918/comment/7bef537c-74cd-4604-b94e-f1f240abb7cd):
// over the same histories, the staging gate is renamed, which moves the deploy cards alone
// (settingsMoves names no family), and as the rewrite sends its first read of the deploy
// repository's runs, a production job of the deploy repository fails, a delivery change committed
// on another connection. The pass writes that job's delivery days before the rewrite's
// publication, production-deploy's rows among them and no row of an eval the rename moves; as the
// publication begins, every row of the moved evals is what it was before the pass; the pass
// writes the days whole after the publication, the moved evals' rows among them; and the first
// then holds what the second's whole walk holds after the same changes. Red where a checkpoint
// writes no delivery day.
func TestADeliveryChangeDuringACardRewriteIsWrittenBeforeItsPublicationButForTheMovedEvals(t *testing.T) {
	t.Parallel()
	rewriting, deliveries, _ := newCheckpointRig(t)
	walking, _, _ := newCheckpointRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new("staging-e2e / run-v2")
	moved, families := settingsMoves(deliveries.Settings, settings)
	if len(moved) == 0 || len(families) > 0 {
		t.Fatalf("the rename moves the evals %v and the families %v, want some evals and no family", moved, families)
	}
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	fail := failAProductionJob(t, rewriting)
	stood := rewriting.evalRows(t, moved, nil)
	if len(stood) == 0 {
		t.Fatalf("the history holds no row of the evals %v the rename moves, and the check would show nothing", moved)
	}
	var seq int64
	var published map[string]DayRow
	trace.arm(func() { seq = fail(rewriting) }, func() {
		if published == nil {
			published = rewriting.evalRows(t, moved, nil)
		}
	})
	rewriting.pass(t)
	events, named := trace.takeNamed()
	if seq == 0 {
		t.Fatalf("the pass sent no read of the deploy repository's runs, so no job change committed during its rewrite (it sent %v)", events)
	}
	early, late, publication := deliveryWrites(events, named)
	if !publication || !slices.Contains(early, SlugProductionDeploy) {
		t.Errorf("the pass wrote %v, rows of %v before the rewrite's publication, want the failed job's days, %s's rows among them, before it", events, early, SlugProductionDeploy)
	}
	for _, slug := range moved {
		if slices.Contains(early, slug) {
			t.Errorf("the pass wrote rows of %s, which the rename moves, before the rewrite's publication (rows of %v)", slug, early)
		}
		if !slices.Contains(late, slug) {
			t.Errorf("the pass wrote rows of %v after the rewrite's publication, want the failed job's days whole, %s's rows among them", late, slug)
		}
	}
	if differ := sameValues(published, stood, rowFacts); len(differ) > 0 || published == nil {
		t.Errorf("as the publication began, the rows of %v differed from those before the pass, first ones:\n\t%s", moved, strings.Join(differ, "\n\t"))
	}
	if cursor := rewriting.changeCursor(t); cursor < seq {
		t.Errorf("the pass committed the change cursor at %d, before the job change at %d", cursor, seq)
	}
	if owed := rewriting.count(t, `select count(*) from eval_days_owed`); owed != 0 {
		t.Errorf("the pass left %d days owed a rewrite, want none: the page writes whole each day its checkpoint wrote", owed)
	}
	fail(walking)
	rewriting.expectWalked(t, "a production job failed during the rename's rewrite", walking)
	t.Logf("the pass wrote %v: rows of %v before the publication and of %v after it; the job change at %d", events, early, late, seq)
}

// TestAFactsChangeThatLandsWhileACheckpointWritesItsDeliveryDaysIsTakenBeforeThePublication
// (dispatch://INFRA-2918, phase D; the bench's server log, the architect's item 3 of
// dispatch://INFRA-2918/comment/7a84c0a6-200d-4acb-a18c-4697acde4a14): over the same histories,
// the staging gate is renamed (rewriteCards), a production job of the deploy repository fails,
// a delivery change committed on another connection, so a checkpoint takes it and writes its
// delivery days, and while that checkpoint writes those days a Legion issue's close moves, a
// facts change committed on another connection after the checkpoint read the change log. The
// pass writes that issue's Legion days before the rewrite's publication, after the delivery days
// the checkpoint wrote, commits a change cursor that passes the facts change, and the rows then
// equal what a whole walk's hold after the same changes. The job fails once as the rewrite sends
// its first read of the deploy repository's runs, where its first checkpoint takes it and its
// second, before the publication, takes the facts change, and once as the rewrite stages the
// rows it built, where the checkpoint before the publication, its last, takes the job change and
// no checkpoint follows it. Red in the second where a checkpoint reads the change log once: the
// facts change waits for the publication and the next pass.
func TestAFactsChangeThatLandsWhileACheckpointWritesItsDeliveryDaysIsTakenBeforeThePublication(t *testing.T) {
	t.Parallel()
	for _, timing := range []struct {
		what   string
		staged bool
	}{
		{"as the rewrite reads the runs", false},
		{"as the rewrite stages what it built", true},
	} {
		t.Run(timing.what, func(t *testing.T) {
			t.Parallel()
			rewriting, deliveries, legion := newCheckpointRig(t)
			walking, _, _ := newCheckpointRig(t)
			trace := rewriting.traceCheckpoints(t)
			settings := deliveries.Settings
			settings.StagingE2EJobName = new(stagingGateRenamed)
			issue := rewriting.closedIssue(t, legion.Project)
			rewriting.putSettings(t, settings, alice)
			walking.putSettings(t, settings, alice)
			fail := failAProductionJob(t, rewriting)
			var jobSeq, closeSeq int64
			arm := trace.arm
			if timing.staged {
				arm = trace.armStaged
			}
			arm(func() { jobSeq = fail(rewriting) }, nil)
			trace.armWritten(func() { closeSeq = rewriting.moveClose(t, issue) })
			rewriting.pass(t)
			events, named := trace.takeNamed()
			if jobSeq == 0 || closeSeq == 0 {
				t.Fatalf("the job change committed at %d and the facts change at %d, want both during the pass's rewrite (it wrote %v)", jobSeq, closeSeq, events)
			}
			early, _, publication := deliveryWrites(events, named)
			if !publication || !slices.Contains(early, SlugProductionDeploy) {
				t.Fatalf("the pass wrote %v, rows of %v before the rewrite's publication, want the failed job's days, %s's rows among them, before it", events, early, SlugProductionDeploy)
			}
			publish := slices.Index(events, "publish")
			if wrote, legionAt := slices.Index(events, "delivery"), slices.Index(events, "legion"); legionAt < wrote || legionAt > publish {
				t.Errorf("the pass wrote %v, want %s's Legion days after the delivery days its checkpoint wrote and before the rewrite's publication", events, issue)
			}
			if cursor := rewriting.changeCursor(t); cursor < closeSeq {
				t.Errorf("the pass committed the change cursor at %d, before the facts change at %d", cursor, closeSeq)
			}
			fail(walking)
			walking.moveClose(t, issue)
			rewriting.expectWalked(t, "a production job failed, and "+issue+"'s close moved while the checkpoint wrote the job's days, during the rename's rewrite", walking)
			t.Logf("the pass wrote %v; the job change at %d, the facts change at %d", events, jobSeq, closeSeq)
		})
	}
}

// TestADeliveryChangeDuringAProductionRuleRewriteWaitsForItsPublication: over the same histories,
// the production apply step is named, which moves the production rule's verdicts (settingsMoves
// names families), and the same production job fails as the rewrite sends its first read of the
// deploy repository's runs. The pass writes no delivery day before the rewrite's publication, and
// writes the job's days after it; the first then holds what the second's whole walk holds after
// the same changes.
func TestADeliveryChangeDuringAProductionRuleRewriteWaitsForItsPublication(t *testing.T) {
	t.Parallel()
	rewriting, deliveries, _ := newCheckpointRig(t)
	walking, _, _ := newCheckpointRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.ProductionApplyStepName = new(settingsApplyStep)
	if moved, families := settingsMoves(deliveries.Settings, settings); len(families) == 0 {
		t.Fatalf("naming the apply step moves the evals %v and no family, and the check needs a change that moves one", moved)
	}
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	fail := failAProductionJob(t, rewriting)
	var seq int64
	trace.arm(func() { seq = fail(rewriting) }, nil)
	rewriting.pass(t)
	events, named := trace.takeNamed()
	if seq == 0 {
		t.Fatalf("the pass sent no read of the deploy repository's runs, so no job change committed during its rewrite (it sent %v)", events)
	}
	early, late, publication := deliveryWrites(events, named)
	if !publication || len(early) > 0 || len(late) == 0 {
		t.Errorf("the pass wrote %v, rows of %v before the rewrite's publication and of %v after it, want no delivery day before it and the failed job's days after it",
			events, early, late)
	}
	if cursor := rewriting.changeCursor(t); cursor < seq {
		t.Errorf("the pass committed the change cursor at %d, before the job change at %d", cursor, seq)
	}
	fail(walking)
	rewriting.expectWalked(t, "a production job failed during the production rule's rewrite", walking)
	t.Logf("the pass wrote %v; the job change at %d", events, seq)
}

// stagingGateRenamed is the job some push runs hold that the tests below rename the staging gate
// to, so the gate's rows under the new rule read those runs' jobs.
const stagingGateRenamed = "staging-e2e / run-v2"

// newRenamedGateRig is newCheckpointRig over a history in which the push runs whose id is even
// name their staging gate's job stagingGateRenamed, which no card follows yet, settled again
// under the rules it records anew: a rename of the gate to that job then moves the gate's rows of
// the days those runs started on, by their jobs.
func newRenamedGateRig(t *testing.T) (*refresherRig, deliveryseed.Fixture) {
	t.Helper()
	r, deliveries, _ := newCheckpointRig(t)
	r.exec(t, "name the staging gate's job anew on the even runs", `
		update delivery_run_jobs job set name = $4
		from delivery_runs run
		where job.repo = $1 and job.name = $2 and run.repo = job.repo and run.run_id = job.run_id and run.kind = $3 and job.run_id % 2 = 0
	`, deliveries.DeployRepo, *deliveries.Settings.StagingE2EJobName, string(delivery.DeliveryRunKindDeploy), stagingGateRenamed)
	r.exec(t, "forget the rules the rows stand built under", `delete from eval_days_rules`)
	r.settle(t)
	return r, deliveries
}

// gateRun is a deploy run of the deploy repository, pushed to main, that holds the renamed gate's
// job and a production job, both succeeded, and its start's UTC day: the newest such run that
// started on a day between from and to (to excluded) on which another such run started too.
func gateRun(t *testing.T, r *refresherRig, deliveries deliveryseed.Fixture, from, to time.Time) (int64, time.Time) {
	t.Helper()
	var run int64
	var started time.Time
	if err := r.database.Pool.QueryRow(t.Context(), `
		with held as (
			select run.run_id, run.started_at, (run.started_at at time zone 'UTC')::date as day
			from delivery_runs run
			where run.repo = $1 and run.kind = 'deploy' and run.event = 'push' and run.head_branch = 'main'
				and run.started_at >= $4 and run.started_at < $5
				and exists (select 1 from delivery_run_jobs job where job.repo = run.repo and job.run_id = run.run_id
					and job.name = $2 and job.conclusion = 'success')
				and exists (select 1 from delivery_run_jobs job where job.repo = run.repo and job.run_id = run.run_id
					and job.name = any($3) and job.conclusion = 'success')
		)
		select run_id, started_at from held
		where (select count(*) from held other where other.day = held.day) > 1
		order by started_at desc, run_id limit 1
	`, deliveries.DeployRepo, stagingGateRenamed, deliveries.Settings.ProductionJobNames, from, to).Scan(&run, &started); err != nil {
		t.Fatalf("find a deploy run that holds the renamed gate's job and a production job, both succeeded: %v", err)
	}
	return run, measures.Midnight(started)
}

// TestADeliveryChangeOnAMovedCardsOwnDayKeepsItsOldRowUntilThePublication (the architect's second
// condition, dispatch://INFRA-2918/comment/7bef537c-74cd-4604-b94e-f1f240abb7cd): the staging gate
// is renamed to a job some push runs hold, and during the rewrite one of those runs' gate job and
// production job fail: a delivery change on a day the moved card's eval holds rows of, which
// moves that eval's row of the day under the new rule. Once as the rewrite sends its first read
// of the deploy repository's runs, so the rows it builds hold the failure, and once as it stages
// the rows it built, which hold none of it, so the page's write after the publication brings it.
// Either way: as the publication begins, the moved eval's rows of the day are the old ones,
// though production-deploy's rows of it already hold the failure, written before the
// publication. After the pass the moved eval's rows of the day hold the new rule and the change,
// as the whole walk's do, and every row equals the whole walk's.
func TestADeliveryChangeOnAMovedCardsOwnDayKeepsItsOldRowUntilThePublication(t *testing.T) {
	t.Parallel()
	for _, timing := range []struct {
		what   string
		staged bool
	}{
		{"as the rewrite reads the runs", false},
		{"as the rewrite stages what it built", true},
	} {
		t.Run(timing.what, func(t *testing.T) {
			t.Parallel()
			rewriting, deliveries := newRenamedGateRig(t)
			walking, _ := newRenamedGateRig(t)
			trace := rewriting.traceCheckpoints(t)
			settings := deliveries.Settings
			settings.StagingE2EJobName = new(stagingGateRenamed)
			moved, families := settingsMoves(deliveries.Settings, settings)
			if len(moved) == 0 || len(families) > 0 {
				t.Fatalf("the rename moves the evals %v and the families %v, want some evals and no family", moved, families)
			}
			rewriting.putSettings(t, settings, alice)
			walking.putSettings(t, settings, alice)
			run, day := gateRun(t, rewriting, deliveries, deliveries.From, deliveries.To)
			fail := func(r *refresherRig) int64 {
				r.exec(t, "fail the run's gate job and its production job", `
					update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and (name = $3 or name = any($4))
				`, deliveries.DeployRepo, run, stagingGateRenamed, deliveries.Settings.ProductionJobNames)
				return r.drainedHead(t, delivery.ChangeKindRunJob)
			}
			stood := rewriting.evalRows(t, moved, &day)
			deployed := rewriting.evalRows(t, []string{SlugProductionDeploy}, &day)
			if len(stood) == 0 || len(deployed) == 0 {
				t.Fatalf("on %s the history holds %d rows of %v and %d of %s, and the check needs some of each", day.Format(time.DateOnly), len(stood), moved, len(deployed), SlugProductionDeploy)
			}
			var seq int64
			var published, deployedEarly map[string]DayRow
			arm := trace.arm
			if timing.staged {
				arm = trace.armStaged
			}
			arm(func() { seq = fail(rewriting) }, func() {
				if published == nil {
					published, deployedEarly = rewriting.evalRows(t, moved, &day), rewriting.evalRows(t, []string{SlugProductionDeploy}, &day)
				}
			})
			rewriting.pass(t)
			events, named := trace.takeNamed()
			if seq == 0 || published == nil {
				t.Fatalf("no change committed during the pass's rewrite, or it published nothing, so the check shows nothing (it sent %v)", events)
			}
			if differ := sameValues(published, stood, rowFacts); len(differ) > 0 {
				t.Errorf("as the publication began, the rows of %v on %s differed from those before the pass, first ones:\n\t%s", moved, day.Format(time.DateOnly), strings.Join(differ, "\n\t"))
			}
			if differ := sameValues(deployedEarly, deployed, rowFacts); len(differ) == 0 {
				t.Errorf("as the publication began, the rows of %s on %s were those before the pass, want the failed production job in them (the pass wrote %v)",
					SlugProductionDeploy, day.Format(time.DateOnly), events)
			}
			early, _, _ := deliveryWrites(events, named)
			for _, slug := range moved {
				if slices.Contains(early, slug) {
					t.Errorf("the pass wrote rows of %s, which the rename moves, before the rewrite's publication (rows of %v)", slug, early)
				}
			}
			after := rewriting.evalRows(t, moved, &day)
			if differ := sameValues(after, stood, rowFacts); len(differ) == 0 {
				t.Errorf("after the pass the rows of %v on %s are those before it, want the new rule and the failed gate job in them", moved, day.Format(time.DateOnly))
			}
			if cursor := rewriting.changeCursor(t); cursor < seq {
				t.Errorf("the pass committed the change cursor at %d, before the job change at %d", cursor, seq)
			}
			fail(walking)
			rewriting.expectWalked(t, "a gate job and a production job failed on the moved card's own day during the rename's rewrite", walking)
			if differ := sameValues(after, walking.evalRows(t, moved, &day), rowFacts); len(differ) > 0 {
				t.Errorf("after the pass the rows of %v on %s differ from the whole walk's, first ones:\n\t%s", moved, day.Format(time.DateOnly), strings.Join(differ, "\n\t"))
			}
			t.Logf("run %d on %s: the pass wrote %v, rows of %v before the publication; the job change at %d", run, day.Format(time.DateOnly), events, early, seq)
		})
	}
}

// TestAStopBetweenACheckpointsDeliveryWriteAndThePublicationLosesNothing (the architect's third
// condition, dispatch://INFRA-2918/comment/7bef537c-74cd-4604-b94e-f1f240abb7cd; the twin of
// TestAStopBetweenACheckpointsLegionWriteAndThePublicationLosesNothing): the staging gate is
// renamed to a job some push runs hold, one of those runs' gate job and production job fail
// during the rewrite's reads, and the pass is stopped as the rewrite publishes, after the
// checkpoint wrote the job's delivery days but for the moved evals' rows. The change cursor
// stands before the job change, the days stand owed a rewrite, and no row of a moved eval moved.
// The next pass, the restart's, reads the change again, publishes the rewrite and writes the days
// whole: the rows of the evals the rename does not move are the same as after the stop, no day
// stands owed, and the rows equal a whole walk's after the same changes; so the change is neither
// lost nor applied twice to a different result.
func TestAStopBetweenACheckpointsDeliveryWriteAndThePublicationLosesNothing(t *testing.T) {
	t.Parallel()
	rewriting, deliveries := newRenamedGateRig(t)
	walking, _ := newRenamedGateRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new(stagingGateRenamed)
	moved, _ := settingsMoves(deliveries.Settings, settings)
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	run, day := gateRun(t, rewriting, deliveries, deliveries.From, deliveries.To)
	fail := func(r *refresherRig) int64 {
		r.exec(t, "fail the run's gate job and its production job", `
			update delivery_run_jobs set conclusion = 'failure' where repo = $1 and run_id = $2 and (name = $3 or name = any($4))
		`, deliveries.DeployRepo, run, stagingGateRenamed, deliveries.Settings.ProductionJobNames)
		return r.drainedHead(t, delivery.ChangeKindRunJob)
	}
	fail(walking)
	stopped := rewriting.changeCursor(t)
	stood := rewriting.evalRows(t, moved, nil)
	var seq int64
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	trace.arm(func() { seq = fail(rewriting) }, cancel)
	if _, err := rewriting.horizon.Await(ctx); err != nil {
		t.Fatal(err)
	}
	if _, _, err := rewriting.registry.refresh(ctx, RefresherDeps{Horizon: rewriting.horizon, Build: rewriting.build},
		refresherSchedule{gap: RefresherGap, page: refresherPage, batch: rewriting.batch, now: func() time.Time { return rewriting.now }}, rewriting.seeds, &gapBatch{}); err == nil {
		t.Fatal("the pass stopped at the rewrite's publication answered no error")
	}
	events, named := trace.takeNamed()
	early, _, publication := deliveryWrites(events, named)
	if !publication || seq == 0 || !slices.Contains(early, SlugProductionDeploy) {
		t.Fatalf("the stopped pass wrote %v, rows of %v before the publication it stopped at, want the failed job's days, %s's rows among them", events, early, SlugProductionDeploy)
	}
	if cursor := rewriting.changeCursor(t); cursor != stopped {
		t.Errorf("the stopped pass moved the change cursor from %d to %d", stopped, cursor)
	}
	if differ := sameValues(rewriting.evalRows(t, moved, nil), stood, rowFacts); len(differ) > 0 {
		t.Errorf("the stopped pass moved rows of %v, which the rename moves, first ones:\n\t%s", moved, strings.Join(differ, "\n\t"))
	}
	if owed := rewriting.count(t, `select count(*) from eval_days_owed where day = $1`, day); owed == 0 {
		t.Errorf("the stopped pass left %s owed no rewrite, though its checkpoint wrote the day but for the rows of %v", day.Format(time.DateOnly), moved)
	}
	afterStop := rewriting.evalRows(t, unmovedSlugs(moved), nil)
	rewriting.pass(t)
	if cursor := rewriting.changeCursor(t); cursor < seq {
		t.Errorf("the restart's pass committed the change cursor at %d, before the job change at %d", cursor, seq)
	}
	if differ := sameValues(rewriting.evalRows(t, unmovedSlugs(moved), nil), afterStop, rowFacts); len(differ) > 0 {
		t.Errorf("the restart's pass wrote the rows of the evals the rename does not move otherwise than the stopped pass's checkpoint, first ones:\n\t%s", strings.Join(differ, "\n\t"))
	}
	if owed := rewriting.count(t, `select count(*) from eval_days_owed`); owed != 0 {
		t.Errorf("the restart's pass left %d days owed a rewrite, want none", owed)
	}
	rewriting.expectWalked(t, "a stop between the checkpoint's delivery write and the publication, then a restart", walking)
}

// TestARunMovedDuringACardRewriteLeavesTheDayItLeftAsAWholeWalkHoldsIt: the staging gate is renamed
// to a job some push runs hold, and as the rewrite stages the rows it built, after its reads, one
// of those runs starts a day later, a delivery change that moves an item from one day to another
// and that the rows the rewrite built hold nothing of. The checkpoint before the publication
// writes both days but for the moved evals' rows, and its write moves the run's members to the
// new day, so no stored member names the day the run left any more; the publication then writes
// the gate's rows as the rewrite built them, the run still on its old day. Each day the
// checkpoint wrote stands owed a whole write (oweDays), which the page makes after the
// publication, and the first then holds what the second's whole walk holds. Red where the
// checkpoint's write leaves its days owed nothing: the page names the run's new day alone, and
// the day the run left keeps the gate's row that counts it.
func TestARunMovedDuringACardRewriteLeavesTheDayItLeftAsAWholeWalkHoldsIt(t *testing.T) {
	t.Parallel()
	rewriting, deliveries := newRenamedGateRig(t)
	walking, _ := newRenamedGateRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new(stagingGateRenamed)
	moved, _ := settingsMoves(deliveries.Settings, settings)
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	// A run that ships no pull request, so nothing but its own members names its day: a pull
	// request it shipped would name its merge day, which is most often the run's. And a run of a
	// day in the middle of the history that another gate run started on too, so neither its old
	// day nor its new one is a series' first or last day with input.
	var run int64
	var day time.Time
	if err := rewriting.database.Pool.QueryRow(t.Context(), `
		with held as (
			select run.run_id, run.started_at, (run.started_at at time zone 'UTC')::date as day,
				exists (select 1 from eval_day_members member where member.shipped_by = 'run:' || run.repo || '/' || run.run_id) as ships
			from delivery_runs run
			where run.repo = $1 and run.kind = 'deploy' and run.event = 'push' and run.head_branch = 'main'
				and run.started_at >= $3 and run.started_at < $4
				and exists (select 1 from delivery_run_jobs job where job.repo = run.repo and job.run_id = run.run_id
					and job.name = $2 and job.conclusion = 'success')
		)
		select run_id, started_at from held
		where not ships and (select count(*) from held other where other.day = held.day) > 1
		order by started_at, run_id limit 1
	`, deliveries.DeployRepo, stagingGateRenamed, deliveries.From.AddDate(0, 0, 2), deliveries.From.AddDate(0, 0, 3)).Scan(&run, &day); err != nil {
		t.Fatalf("find a deploy run that holds the renamed gate's job and ships no pull request: %v", err)
	}
	day = measures.Midnight(day)
	move := func(r *refresherRig) int64 {
		r.exec(t, "start the run a day later", `update delivery_runs set started_at = started_at + interval '1 day' where repo = $1 and run_id = $2`,
			deliveries.DeployRepo, run)
		return r.drainedHead(t, delivery.ChangeKindRun)
	}
	var seq int64
	trace.armStaged(func() { seq = move(rewriting) }, nil)
	rewriting.pass(t)
	events, named := trace.takeNamed()
	early, late, publication := deliveryWrites(events, named)
	if seq == 0 || !publication || len(early) == 0 {
		t.Fatalf("the pass wrote %v, rows of %v before the rewrite's publication, want the moved run's days before it: the check shows nothing otherwise", events, early)
	}
	for _, slug := range moved {
		if slices.Contains(early, slug) {
			t.Errorf("the pass wrote rows of %s, which the rename moves, before the rewrite's publication (rows of %v)", slug, early)
		}
	}
	if cursor := rewriting.changeCursor(t); cursor < seq {
		t.Errorf("the pass committed the change cursor at %d, before the run change at %d", cursor, seq)
	}
	if owed := rewriting.count(t, `select count(*) from eval_days_owed`); owed != 0 {
		t.Errorf("the pass left %d days owed a rewrite, want none", owed)
	}
	move(walking)
	rewriting.expectWalked(t, "a run started a day later during the rename's rewrite", walking)
	t.Logf("run %d moved off %s: the pass wrote %v, rows of %v before the publication and of %v after it", run, day.Format(time.DateOnly), events, early, late)
}

// TestADeliveryChangeThatMovesAFirstInputDayDuringACardRewriteWaitsForItsPublication (the
// architect's first condition, through a pass): the staging gate is renamed, and as the rewrite
// sends its first read of the deploy repository's runs, every pull request merged on the first
// day of the main project's pr-open-to-merge merges a day later, so that day holds no input of
// the series any more and its first input day moves: the days go in a span, which a checkpoint
// commits none of. The pass writes no delivery day before the rewrite's publication, and the
// first then holds what the second's whole walk holds after the same changes.
func TestADeliveryChangeThatMovesAFirstInputDayDuringACardRewriteWaitsForItsPublication(t *testing.T) {
	t.Parallel()
	rewriting, deliveries, _ := newCheckpointRig(t)
	walking, _, _ := newCheckpointRig(t)
	trace := rewriting.traceCheckpoints(t)
	settings := deliveries.Settings
	settings.StagingE2EJobName = new("staging-e2e / run-v2")
	rewriting.putSettings(t, settings, alice)
	walking.putSettings(t, settings, alice)
	days, _ := seriesDays(rewriting.readRows(t), deliveries.Project, SlugPROpenToMerge, measures.SeriesMinutes)
	if len(days) < 2 {
		t.Fatalf("%s's pr-open-to-merge holds rows of %v, and the check needs two days", deliveries.Project, days)
	}
	first := days[0]
	move := func(r *refresherRig) int64 {
		r.exec(t, "merge every pull request of "+first.Format(time.DateOnly)+" a day later", `
			update delivery_pull_requests set merged_at = merged_at + interval '1 day' where merged_at >= $1 and merged_at < $2
		`, first, first.AddDate(0, 0, 1))
		return r.drainedHead(t, delivery.ChangeKindPullRequest)
	}
	var seq int64
	trace.arm(func() { seq = move(rewriting) }, nil)
	rewriting.pass(t)
	events, named := trace.takeNamed()
	if seq == 0 {
		t.Fatalf("the pass sent no read of the deploy repository's runs, so no change committed during its rewrite (it sent %v)", events)
	}
	early, late, publication := deliveryWrites(events, named)
	if !publication || len(early) > 0 || len(late) == 0 {
		t.Errorf("the pass wrote %v, rows of %v before the rewrite's publication and of %v after it, want no delivery day before it, since the days move a first input day, and the days after it",
			events, early, late)
	}
	if cursor := rewriting.changeCursor(t); cursor < seq {
		t.Errorf("the pass committed the change cursor at %d, before the pull requests' changes at %d", cursor, seq)
	}
	move(walking)
	rewriting.expectWalked(t, "a series' first day lost its input during the rename's rewrite", walking)
	after, _ := seriesDays(rewriting.readRows(t), deliveries.Project, SlugPROpenToMerge, measures.SeriesMinutes)
	if len(after) == 0 || !after[0].After(first) {
		t.Errorf("%s's pr-open-to-merge holds rows of %v, want none on %s, which lost its input", deliveries.Project, after, first.Format(time.DateOnly))
	}
	t.Logf("the pass wrote %v; the pull requests' changes at %d", events, seq)
}

// TestOnlyARenameOfTheDeployCardsLetsACheckpointWriteDeliveryDays (the architect's first
// condition, dispatch://INFRA-2918/comment/7bef537c-74cd-4604-b94e-f1f240abb7cd): cardsAlone, the
// one judge of whether a page's rule changes move the deploy cards alone, answers the evals a
// staging gate's rename moves, of one repository or of two, and refuses a family moved (the
// production apply step named, alone or beside a rename), a new rule, a lost rule, another
// project reading the repository, a kept repository gained or whose start moved, a default
// repository moved, and rules that move no eval. It reads the default repositories only where
// everything else holds.
func TestOnlyARenameOfTheDeployCardsLetsACheckpointWriteDeliveryDays(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
	web := delivery.DeliverySettings{
		Project: "ALPHA", DeployRepo: "acme/web", ProductionJobNames: []string{"deploy / production"},
		StagingE2EJobName: new("staging-e2e / run"), StagingApplyJobName: new("deploy / staging"),
	}
	api := web
	api.DeployRepo = "acme/api"
	with := func(rule delivery.DeliverySettings, change func(*delivery.DeliverySettings)) delivery.DeliverySettings {
		change(&rule)
		return rule
	}
	renamed := func(rule *delivery.DeliverySettings) { rule.StagingE2EJobName = new("staging-e2e / run-v2") }
	stepped := func(rule *delivery.DeliverySettings) { rule.ProductionApplyStepName = new("terraform apply") }
	rules := func(all ...delivery.DeliverySettings) map[string]delivery.DeliverySettings {
		byKey := map[string]delivery.DeliverySettings{}
		for _, rule := range all {
			byKey[delivery.RuleKey(rule.DeployRepo)] = rule
		}
		return byKey
	}
	built := func(all ...delivery.DeliverySettings) map[string]builtRule {
		byKey := map[string]builtRule{}
		for _, rule := range all {
			byKey[delivery.RuleKey(rule.DeployRepo)] = builtRule{rule: rule, since: &since}
		}
		return byKey
	}
	kept := func(repos ...string) []keptRepo {
		var all []keptRepo
		for _, repo := range repos {
			all = append(all, keptRepo{name: repo, since: since, deploys: true})
		}
		return all
	}
	published := map[string]string{"ALPHA": "acme/web"}
	gate, families := settingsMoves(web, with(web, renamed))
	if !slices.Equal(gate, []string{SlugStagingE2E}) || len(families) > 0 {
		t.Fatalf("a staging gate's rename moves the evals %v and the families %v, want %s alone", gate, families, SlugStagingE2E)
	}
	for _, c := range []struct {
		what            string
		rules           map[string]delivery.DeliverySettings
		built           map[string]builtRule
		kept, keptUnder []keptRepo
		live            map[string]string
		want            []string
	}{
		{"a staging gate renamed", rules(with(web, renamed)), built(web), kept("acme/web"), kept("acme/web"), published, gate},
		{"two repositories' staging gates renamed", rules(with(web, renamed), with(api, renamed)), built(web, api),
			kept("acme/api", "acme/web"), kept("acme/api", "acme/web"), published, gate},
		{"a staging gate renamed beside a rule that stands", rules(with(web, renamed), api), built(web, api),
			kept("acme/api", "acme/web"), kept("acme/api", "acme/web"), published, gate},
		{"a family moved: the production apply step named", rules(with(web, stepped)), built(web), kept("acme/web"), kept("acme/web"), published, nil},
		{"a family moved beside a staging gate renamed", rules(with(web, renamed), with(api, stepped)), built(web, api),
			kept("acme/api", "acme/web"), kept("acme/api", "acme/web"), published, nil},
		{"a new rule", rules(with(web, renamed), api), built(web), kept("acme/web"), kept("acme/web"), published, nil},
		{"a lost rule", rules(with(web, renamed)), built(web, api), kept("acme/web"), kept("acme/web"), published, nil},
		{"another project reads the repository", rules(with(with(web, renamed), func(rule *delivery.DeliverySettings) { rule.Project = "BETA" })), built(web),
			kept("acme/web"), kept("acme/web"), published, nil},
		{"a kept repository gained", rules(with(web, renamed)), built(web), kept("acme/api", "acme/web"), kept("acme/web"), published, nil},
		{"a kept repository's start moved", rules(with(web, renamed)), built(web),
			[]keptRepo{{name: "acme/web", since: since.AddDate(0, 0, -1), deploys: true}}, kept("acme/web"), published, nil},
		{"a default repository moved", rules(with(web, renamed)), built(web), kept("acme/web"), kept("acme/web"), map[string]string{"ALPHA": "acme/api"}, nil},
		{"a default repository gained", rules(with(web, renamed)), built(web), kept("acme/web"), kept("acme/web"),
			map[string]string{"ALPHA": "acme/web", "BETA": "acme/api"}, nil},
		{"rules that stand", rules(web), built(web), kept("acme/web"), kept("acme/web"), published, nil},
	} {
		t.Run(c.what, func(t *testing.T) {
			reads := 0
			got, err := cardsAlone(c.rules, c.built, c.kept, c.keptUnder, func() (map[string]string, map[string]string, error) {
				reads++
				return c.live, published, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, c.want) {
				t.Errorf("cardsAlone answers %v, want %v", got, c.want)
			}
			// The defaults are read where the rules and the kept repositories let the cards move
			// alone, and nowhere else.
			defaults := strings.Contains(c.what, "default repository")
			if wantReads := len(c.want) > 0 || defaults; (reads == 1) != wantReads || reads > 1 {
				t.Errorf("cardsAlone read the default repositories %d times, want once: %t", reads, wantReads)
			}
		})
	}
}
