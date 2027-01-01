package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const catchUpCommit = "1150115011501150115011501150115011501150"

const catchUpFixCommit = "5570557055705570557055705570557055705570"

var catchUpAlice = model.Actor{Kind: "user", ID: "alice"}

const catchUpSession = "session-catch-up-follower"

// seedUnmarkedAsk stores an ask without a node, as the release before left it, so the database must let
// its rows differ from the graph (facts.LetRowsDiffer).
func seedUnmarkedAsk(t *testing.T, database *store.Store, project string) (string, string) {
	t.Helper()
	ctx := context.Background()
	issue := project + "-1"
	if _, err := database.Pool.Exec(ctx, `
		insert into projects (key, name, default_assignee) values ($1, $1, 'alice')
	`, project); err != nil {
		t.Fatalf("seed project %s: %v", project, err)
	}
	if _, err := database.Pool.Exec(ctx, `
		insert into issues (key, project_key, number, title, created_by, rank)
		values ($1, $2, 1, 'One', '{"kind":"user","id":"alice"}', 'U')
	`, issue, project); err != nil {
		t.Fatalf("seed issue %s: %v", issue, err)
	}
	var ask string
	if err := database.Pool.QueryRow(ctx, `
		insert into asks (issue_key, author, question, node_kind, node_address)
		values ($1, '{"kind":"user","id":"alice"}', 'Ship it?', null, null)
		returning id::text
	`, issue).Scan(&ask); err != nil {
		t.Fatalf("seed the ask of %s: %v", issue, err)
	}
	if askNodeStands(t, database, ask) {
		t.Fatalf("the ask of %s has a node before the step ran, want none, as the release before left it", issue)
	}
	return ask, issue
}

func askNodeStands(t *testing.T, database *store.Store, ask string) bool {
	t.Helper()
	var stands bool
	if err := database.Pool.QueryRow(context.Background(), `select exists (select 1 from graph_nodes where kind = 'ask' and id = $1)`, ask).Scan(&stands); err != nil {
		t.Fatalf("read whether ask %s has a node: %v", ask, err)
	}
	return stands
}

func askMarked(t *testing.T, database *store.Store, ask string) bool {
	t.Helper()
	var marked bool
	if err := database.Pool.QueryRow(context.Background(), `select node_kind is not null from asks where id = $1::uuid`, ask).Scan(&marked); err != nil {
		t.Fatalf("read whether ask %s names its node: %v", ask, err)
	}
	return marked
}

func storeGatedProject(t *testing.T, database *store.Store, key string) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the project's write: %v", err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `
		insert into projects (key, name, default_assignee, gated_steps) values ($1, $1, 'alice', '{decisions,spec}')
	`, key); err != nil {
		t.Fatalf("store a list of gated steps holding decisions: %v", err)
	}
	if _, err := events.NewBroker().Append(ctx, tx, model.Event{
		ProjectKey: &key, Type: "project.created", Actor: catchUpAlice, Payload: model.ProjectCreatedPayload{Project: model.Project{Key: key}},
	}); err != nil {
		t.Fatalf("append the project.created of %s: %v", key, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the project's write: %v", err)
	}
}

func TestTheDecisionsStepKeepsTickingAfterATickWithNoWork(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	probes := &tickProbes{}
	step := NewDecisionStep(storetest.TracedStore(t, database, probes), catchUpCommit, nil)
	const interval = 20 * time.Millisecond
	if BlockIndexReconcileInterval != 30*time.Second {
		t.Fatalf("the production interval is %v, want 30s", BlockIndexReconcileInterval)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() {
		step.Run(ctx, interval)
		close(stopped)
	}()
	testcleanup.Add(t, func() {
		cancel()
		<-stopped
	})
	waitFor(t, 10*time.Second, "the step's first tick to count", func() bool { return step.Owed() != nil })
	const idleTicks = 50
	first := probes.ticks.Load()
	testwait.Until(t, fmt.Sprintf("Run to tick %d times after its first tick", idleTicks), func() (string, bool) {
		select {
		case <-stopped:
			t.Fatal("Run returned once its ticks found nothing to do, want it to keep ticking")
		default:
		}
		ticked := probes.ticks.Load() - first
		return fmt.Sprintf("%d ticks after the first", ticked), ticked >= idleTicks
	})
	storeGatedProject(t, database, "GATE")
	waitFor(t, 10*time.Second, "the step's ticks to count the list of gated steps holding decisions", func() bool {
		return *step.Owed() == DecisionStepOwed{GatedStepsLists: 1, Total: 1}
	})
}

type tickProbes struct{ ticks atomic.Int64 }

func (p *tickProbes) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == recountProbe {
		p.ticks.Add(1)
	}
	return ctx
}

func (*tickProbes) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// If this test fails because it is brittle, delete it.
func TestDecisionStepRunRefusesNonpositiveInterval(t *testing.T) {
	t.Parallel()
	for _, interval := range []time.Duration{0, -time.Nanosecond} {
		t.Run(interval.String(), func(t *testing.T) {
			defer func() {
				if got := recover(); got != "decisions step interval must be positive" {
					t.Errorf("Run(%s) panicked with %v, want the interval refusal", interval, got)
				}
			}()
			new(DecisionStep).Run(context.Background(), interval)
		})
	}
}

func TestATickGivesEachConnectionBackAsNew(t *testing.T) {
	t.Parallel()
	for name, held := range map[string]bool{"with the step's lock": false, "while another session holds the step's lock": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			database := storetest.Open(t)
			if held {
				holder, err := database.Pool.Begin(ctx)
				if err != nil {
					t.Fatal(err)
				}
				testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
				if _, err := holder.Exec(ctx, `select pg_advisory_xact_lock($1)`, advisorystore.DecisionStepKey); err != nil {
					t.Fatal(err)
				}
			}
			ticking := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = 3, 0, 0
			})
			storetest.RequireSameConnections(t, ticking.Pool, func() {
				if err := NewDecisionStep(ticking, catchUpCommit, nil).Tick(ctx); err != nil {
					t.Fatal(err)
				}
			})
		})
	}
}

//nolint:paralleltest // it installs the process's lock timers (advisorystore.Instrument), which every registry take of the test binary reaches.
func TestATickEndsItsLocksHoldOnTheConnectionItGivesBack(t *testing.T) {
	database := storetest.Open(t)
	ticking := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 3, 0, 0
	})
	registry := metrics.New()
	advisorystore.Instrument(registry)
	storetest.RequireSameConnections(t, ticking.Pool, func() {
		if err := NewDecisionStep(ticking, catchUpCommit, nil).Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
	})
	const metric = "envoy_dispatch_advisory_lock_hold_seconds"
	want := metric + `_count{lock="decision-step"} 1`
	if text := string(registry.Text(metric)); !strings.Contains(text, want+"\n") {
		t.Errorf("%s has no line %q after one tick; it reads:\n%s", metric, want, text)
	}
}

func specVersions(t *testing.T, database *store.Store, document string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from artifact_versions where artifact_id = $1`, document).Scan(&count); err != nil {
		t.Fatalf("count the versions of %s: %v", document, err)
	}
	return count
}

func TestATickRunsNoRestoreAfterACatchUpThatFailed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issue := newRestoreIssue(t, "# Spec\n\n:::ask{#q-tick urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n")
	issue.answer(issue.spec, "q-tick", "The base release.")
	issue.replace(issue.spec, "# Spec\n\nThe corpus.\n")
	caught, other := seedCatchUpAsk(t, issue.database, "CATCH")
	answered := answerAsThePreviousBuild(t, issue.database, other, caught, "Ship")
	if _, err := issue.database.Pool.Exec(ctx, failFirstAskWrite); err != nil {
		t.Fatalf("install the trigger that fails the first write of an asks row: %v", err)
	}
	before := specVersions(t, issue.database, issue.spec)
	step := NewDecisionStep(issue.database, catchUpCommit, nil)
	step.UseDocuments(issue.service)

	if err := step.Tick(ctx); err != nil {
		t.Fatalf("run the tick whose catch-up fails: %v", err)
	}
	if _, event := newestAnswerState(t, issue.database, caught); event == answered {
		t.Fatalf("the first tick's catch-up stated the previous build's ask.answered %d, want its write to have failed", answered)
	}
	if owed := step.Owed(); owed == nil || owed.AnswersLeftSpec != 1 {
		t.Fatalf("the step's count reads %+v, want the spec's answer that left it owed", owed)
	}
	if got := specVersions(t, issue.database, issue.spec); got != before {
		t.Fatalf("the tick whose catch-up failed wrote the spec %d versions, want none: no restore after a failed catch-up", got-before)
	}
	if err := step.Tick(ctx); err != nil {
		t.Fatalf("run the tick after the failed catch-up: %v", err)
	}
	if state, event := newestAnswerState(t, issue.database, caught); state != asks.StateAnswered || event != answered {
		t.Fatalf("the next tick's catch-up left answer_state %q under event %d, want answered under the previous build's ask.answered %d", state, event, answered)
	}
	if spec := issue.latest(issue.spec); !strings.Contains(spec, "#q-tick urgency=") {
		t.Fatalf("the tick after a catch-up that went through restored no ask:\n%s", spec)
	}
}

func TestABootWaitsForNoPassOfTheThirdPhase(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	issue := newRestoreIssue(t, "# Spec\n\n:::ask{#q-boot urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n")
	issue.answer(issue.spec, "q-boot", "The base release.")
	issue.replace(issue.spec, "# Spec\n\nThe corpus.\n")
	if _, err := graphcensus.BackfillObjects(ctx, issue.database); err != nil {
		t.Fatalf("state the issue and its spec on their nodes: %v", err)
	}
	if owed, err := graphcensus.ObjectsOwed(ctx, issue.database); err != nil || owed {
		t.Fatalf("phase 1 owes a row %t (%v) after it ran, want none, so the pass the tick waits in on the issue is phase 3's", owed, err)
	}
	facts.LetRowsDiffer(t, issue.database.Pool)
	holder, err := issue.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the issue: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Rollback(context.Background()) })
	if _, err := holder.Exec(ctx, `select 1 from issues where key = 'DOC-1' for no key update`); err != nil {
		t.Fatalf("take the issue's row: %v", err)
	}
	step := NewDecisionStep(issue.database, catchUpCommit, nil)
	step.UseDocuments(issue.service)
	ticked := make(chan error, 1)
	go func() { ticked <- step.Tick(ctx) }()
	storetest.WaitForLockWaiters(t, holder, 1)
	owedAsk, _ := seedUnmarkedAsk(t, issue.database, "OWED")
	if owed, err := graphcensus.ObjectsOwed(ctx, issue.database); err != nil || !owed {
		t.Fatalf("phase 1 owes a row %t (%v) once the release before wrote an ask, want one owed, so the boot takes the step's lock", owed, err)
	}

	booting := NewDecisionStep(issue.database, catchUpCommit, nil)
	bootCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	started := time.Now()
	if err := booting.Boot(bootCtx); err != nil {
		t.Fatalf("a boot while a pass of phase 3 waits answered %v after %s, want it to wait for no part of that pass", err, time.Since(started))
	}
	t.Logf("the boot answered in %s while the pass of phase 3 waited on the issue", time.Since(started))
	if !askNodeStands(t, issue.database, owedAsk) {
		t.Fatal("the boot answered with no node for the release before's ask, want its phase 1 to have written it")
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the issue go: %v", err)
	}
	if err := testwait.Receive(t, "the tick to answer once the issue was let go", ticked); err != nil {
		t.Fatalf("the tick answered %v", err)
	}
	if spec := issue.latest(issue.spec); !strings.Contains(spec, "#q-boot urgency=") {
		t.Fatalf("the pass restored no ask once the issue was let go:\n%s", spec)
	}
}

func TestABootWaitsForTheStepsLockOnlyWhilePhaseOneOwesARow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	conn, err := database.Pool.Dedicated(ctx, "test-stalled-decision-step")
	if err != nil {
		t.Fatalf("open the connection that holds the step's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = conn.Close(context.Background()) })
	holder, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the step's lock: %v", err)
	}
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, advisorystore.DecisionStepKey); err != nil {
		t.Fatalf("take the step's lock: %v", err)
	}
	if owed, err := graphcensus.ObjectsOwed(ctx, database); err != nil || owed {
		t.Fatalf("phase 1 owes a row %t (%v) on an empty database, want nothing owed", owed, err)
	}
	started := time.Now()
	if err := NewDecisionStep(database, catchUpCommit, nil).Boot(testwait.Context(t)); err != nil {
		t.Fatalf("a boot with nothing owed answered %v after %s while another session held the step's lock, want nil: it waits for no lock", err, time.Since(started))
	}
	t.Logf("the boot with nothing owed answered in %s while another session held the step's lock", time.Since(started))

	facts.LetRowsDiffer(t, database.Pool)
	ask, issue := seedUnmarkedAsk(t, database, "OWED")
	if owed, err := graphcensus.ObjectsOwed(ctx, database); err != nil || !owed {
		t.Fatalf("phase 1 owes a row %t (%v) once the release before wrote an ask, want one owed", owed, err)
	}
	owedCtx := testwait.Context(t)
	owedDeadline, _ := owedCtx.Deadline()
	bounds := &waitBounds{wait: &lockWaitBounds{lock: sentStatement(stepPhasesLock.take(advisorystore.Exclusive))}}
	traced := storetest.TracedStore(t, database, bounds)
	requireSessionTimeouts(t, traced.Pool, "a session of the step's pool", store.RoleStatementTimeout)
	since := bounds.mark()
	booted := make(chan error, 1)
	go func() { booted <- NewDecisionStep(traced, catchUpCommit, nil).Boot(owedCtx) }()
	reading := testwait.ReadingContext(t)
	var waiting int
	var readErr error
	testwait.Until(t, "the boot with phase 1 owed to queue behind the held step's lock", func() (string, bool) {
		if readErr == nil {
			waiting, readErr = storetest.LockWaiters(reading, holder)
		}
		if bound := bounds.earlyEnd(since, owedDeadline); waiting > 0 && bound != "" {
			t.Fatalf("a boot with phase 1 owed %s while another session held the step's lock: that can end its wait for the lock before its own context does; want it to wait for the lock", bound)
		}
		select {
		case err := <-booted:
			t.Fatalf("a boot with phase 1 owed answered %v while another session held the step's lock, want it to wait for the lock", err)
		default:
		}
		return fmt.Sprintf("%d backends queued behind the step's lock (read error: %v)", waiting, readErr), readErr == nil && waiting > 0
	})
	if waiting != 1 {
		t.Fatalf("%d backends wait behind the session that holds the step's lock, want the boot's", waiting)
	}
	var released bool
	if err := holder.QueryRow(ctx, `select pg_advisory_unlock($1)`, advisorystore.DecisionStepKey).Scan(&released); err != nil || !released {
		t.Fatalf("let the step's lock go: released %t (%v)", released, err)
	}
	if err := testwait.Receive(t, "the boot to answer once the step's lock was let go", booted); err != nil {
		t.Fatalf("the boot answered %v once the step's lock was let go, want nil", err)
	}
	bounds.wait.requireNone(t, "the boot's wait for the step's lock")
	if !askNodeStands(t, database, ask) {
		t.Fatalf("the ask of %s has no node after the boot, want its phase 1 to have written it", issue)
	}
	if owed, err := graphcensus.ObjectsOwed(ctx, database); err != nil || owed {
		t.Fatalf("phase 1 owes a row %t (%v) after the boot, want nothing owed", owed, err)
	}
}

func registerTheReleaseBefore(t *testing.T, database *store.Store) string {
	t.Helper()
	var instance string
	if err := database.Pool.QueryRow(context.Background(), `
		insert into server_processes (instance, commit, schema_version, schema_creatable, heartbeat_at, owner_lock_protocol)
		values (gen_random_uuid(), 'the-release-before', $1, $2, now() + interval '1 hour', $3)
		returning instance::text
	`, pmdoctest.MarkdownAnswersSchemaVersion, pmdoctest.MarkdownAnswersSchemaCreatable, store.OwnerLockProtocol).Scan(&instance); err != nil {
		t.Fatalf("register a live process of the release before: %v", err)
	}
	return instance
}

func leaveTheFleet(t *testing.T, database *store.Store, instance string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `delete from server_processes where instance = $1::uuid`, instance); err != nil {
		t.Fatalf("take process %s out of the fleet: %v", instance, err)
	}
}

type joiningBuild struct {
	t        *testing.T
	database *store.Store
	issue    string
	joined   bool
}

func (j *joiningBuild) Enabled(context.Context, slog.Level) bool { return true }

func (j *joiningBuild) Handle(_ context.Context, record slog.Record) error {
	if j.joined || record.Message != "dispatch: decisions step restored and converted an issue" {
		return nil
	}
	record.Attrs(func(attr slog.Attr) bool {
		j.joined = attr.Key == "issue" && attr.Value.String() == j.issue
		return !j.joined
	})
	if j.joined {
		registerTheReleaseBefore(j.t, j.database)
	}
	return nil
}

func (j *joiningBuild) WithAttrs([]slog.Attr) slog.Handler { return j }

func (j *joiningBuild) WithGroup(string) slog.Handler { return j }

func readRetired(t *testing.T, database *store.Store, document string) bool {
	t.Helper()
	retired, err := documentRetired(context.Background(), database.Pool, document)
	if err != nil {
		t.Fatalf("read whether %s is retired: %v", document, err)
	}
	return retired
}

// A take of the decision step's lock that fails closes its connection's session, the wait and the
// try alike: the server can grant the lock as the take fails, as when a cancel races the grant, and
// the shared pool keeps a connection whose request's client ended its statement, so a connection
// that went back to the pool could hold the lock. Here the wait fails under a lock_timeout while
// another session holds the lock, and the try on a context that has ended.
func TestAFailedTakeOfTheDecisionStepsLockClosesItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	holder, err := database.Pool.Dedicated(ctx, "test-decision-step-holder")
	if err != nil {
		t.Fatalf("open the connection that holds the step's lock: %v", err)
	}
	testcleanup.Add(t, func() { _ = holder.Close(context.Background()) })
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, advisorystore.DecisionStepKey); err != nil {
		t.Fatalf("take the step's lock: %v", err)
	}
	step := NewDecisionStep(database, catchUpCommit, nil)
	ended, cancel := context.WithCancel(ctx)
	cancel()
	for _, take := range []struct {
		name string
		wait bool
		ctx  context.Context
	}{
		{"a wait that its lock_timeout ends", true, ctx},
		{"a try on an ended context", false, ended},
	} {
		conn, err := step.acquireStepConn(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.conn.Exec(ctx, `set lock_timeout = '100ms'`); err != nil {
			t.Fatalf("bound the step's lock wait: %v", err)
		}
		if locked, err := conn.lock(take.ctx, &stepPhasesLock, take.wait); err == nil {
			t.Fatalf("%s answered locked=%t and no error, want a failure", take.name, locked)
		}
		if !conn.conn.Conn().IsClosed() {
			t.Errorf("%s left its connection's session open, so the pool could take it back holding the lock", take.name)
		}
		conn.release(ctx, nil)
	}
}

// If this test fails because it is brittle, delete it.
func TestAPassOfTheThirdPhaseStopsWhereAProcessOfAnotherBuildGoesLiveDuringIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const section = "# Decisions\n\n## Files stay out of the corpus\n\nWe write no file beside the database.\n"
	first := newRestoreIssue(t, "# Spec\n\nThe corpus.\n")
	firstDecisions := first.document("decisions-md", "decisions.md", false, "decisions", section)
	second := first.another(2, "# Spec\n\nThe corpus.\n")
	secondDecisions := second.document("decisions-md", "decisions.md", false, "decisions", section)
	database := first.database
	specBefore := specVersions(t, database, second.spec)
	joining := &joiningBuild{t: t, database: database, issue: "DOC-1"}
	step := NewDecisionStep(database, catchUpCommit, slog.New(joining))
	step.UseDocuments(first.service)

	pass, err := step.RestoreAndConvert(ctx, "DOC", true, false)
	done, failed := pass.Done, pass.Failed
	if !joining.joined {
		t.Fatalf("the pass answered %v having touched %+v, and never logged DOC-1 converted, so no process of another build joined it", err, done)
	}
	if !errors.Is(err, ErrAnotherBuildLive) || len(failed) != 0 || len(done) != 1 || done[0].Issue != "DOC-1" || !done[0].Retired {
		t.Fatalf("the pass a process of another build joined after DOC-1 answered %v, touched %+v and failed %+v, want ErrAnotherBuildLive with DOC-1 alone converted and retired",
			err, done, failed)
	}
	if !readRetired(t, database, firstDecisions) {
		t.Errorf("DOC-1's decisions document stands after the pass converted it, want it retired")
	}
	if readRetired(t, database, secondDecisions) {
		t.Fatalf("DOC-2's decisions document was retired after a process of another build joined the pass, want it standing")
	}
	if versions := specVersions(t, database, secondDecisions); versions != 1 {
		t.Errorf("DOC-2's decisions document holds %d versions after the pass stopped, want the one it was written at", versions)
	}
	if versions := specVersions(t, database, second.spec); versions != specBefore {
		t.Errorf("DOC-2's spec holds %d versions after the pass stopped, want the %d it held before", versions, specBefore)
	}

	if _, err := database.Pool.Exec(ctx, `delete from server_processes where commit = 'the-release-before'`); err != nil {
		t.Fatalf("take the release before out of the fleet: %v", err)
	}
	pass, err = step.RestoreAndConvert(ctx, "DOC", true, false)
	done, failed = pass.Done, pass.Failed
	if err != nil || len(failed) != 0 || len(done) != 1 || done[0].Issue != "DOC-2" || done[0].Decisions != 1 || !done[0].Retired {
		t.Fatalf("the pass on a fleet of one build again answered %v, touched %+v and failed %+v, want DOC-2's section a decision and its document retired",
			err, done, failed)
	}
	if !readRetired(t, database, secondDecisions) {
		t.Errorf("DOC-2's decisions document stands after the later pass converted it, want it retired")
	}
}

func announceBuild(t *testing.T, database *store.Store, commit string) {
	t.Helper()
	if _, err := database.Pool.Exec(context.Background(), `insert into server_build_announcements (commit) values ($1)`, commit); err != nil {
		t.Fatalf("announce %s: %v", commit, err)
	}
}

func TestTheReleaseBeforesAnswerReachesTheNodeAfterARollBackAndAnotherRollForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const head = "# Spec\n\n:::requirement{#r1}\nThe corpus is written once.\n:::\n"
	issue := newRestoreIssue(t, head+"\n:::ask{#q-roll urgency=\"med\" multiple=\"false\"}\nWhich build writes the corpus?\n:::\n")
	database := issue.database
	ask := blockAskOn(t, issue.service, issue.spec, "q-roll").ID
	if !askMarked(t, database, ask) {
		t.Fatalf("ask %s names no node, want this build to have marked it as it opened it", ask)
	}
	announceBuild(t, database, "the-release-before")
	announceBuild(t, database, catchUpCommit)
	first := NewDecisionStep(database, catchUpCommit, nil)
	first.UseDocuments(issue.service)
	if err := first.Tick(ctx); err != nil {
		t.Fatalf("tick on a fleet of this build: %v", err)
	}
	instance := registerTheReleaseBefore(t, database)
	if err := first.Tick(ctx); err != nil {
		t.Fatalf("tick once the release before is live: %v", err)
	}
	answered := answerAsThePreviousBuild(t, database, issue.key, ask, "The base release")
	issue.replace(issue.spec, head)
	announceBuild(t, database, "the-release-before")
	leaveTheFleet(t, database, instance)
	announceBuild(t, database, catchUpCommit)

	second := NewDecisionStep(database, catchUpCommit, nil)
	second.UseDocuments(issue.service)
	for ticks := 1; ; ticks++ {
		if err := second.Tick(ctx); err != nil {
			t.Fatalf("tick %d of the process of the roll forward: %v", ticks, err)
		}
		if owed := second.Owed(); owed != nil && owed.Total == 0 && strings.Contains(issue.latest(issue.spec), "#q-roll urgency=") {
			t.Logf("the process of the roll forward owed nothing after %d ticks", ticks)
			break
		}
		if ticks == 5 {
			state, event := newestAnswerState(t, database, ask)
			t.Fatalf("after %d ticks the step owes %+v, the ask's node holds answer_state %q under event %d, and the spec reads:\n%s\nwant the release before's ask.answered %d stated, the ask restored and nothing owed",
				ticks, second.Owed(), state, event, issue.latest(issue.spec), answered)
		}
	}
	if state, event := newestAnswerState(t, database, ask); state != asks.StateAnswered || event != answered {
		t.Errorf("the ask's node holds answer_state %q under event %d, want answered under the release before's ask.answered %d", state, event, answered)
	}
	if total := second.OwedTotal(); total == nil || *total != 0 {
		t.Errorf("decisions_step_owed reads %v, want 0", total)
	}
}

func TestABootWritesNodesPastARowWhoseNodeStandsInAnotherProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	facts.LetRowsDiffer(t, database.Pool)
	ask, issue := seedUnmarkedAsk(t, database, "MOVED")
	at := time.Now().UTC().Add(-time.Hour)
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `insert into projects (key, name, default_assignee) values ('ELSEWHERE', 'Elsewhere', 'alice')`); err != nil {
			return err
		}
		moved := graphstore.ArtifactNode(issue+"/moved-md", "ELSEWHERE", "", catchUpAlice, at)
		if err := graphstore.Write(ctx, tx, []graphstore.Node{moved}, nil); err != nil {
			return err
		}
		moved.State, moved.MadeAt = graphstore.StateGone, at.Add(time.Minute)
		if err := graphstore.Write(ctx, tx, []graphstore.Node{moved}, nil); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'MOVED', 'moved-md', 'Moved', 'doc', '{"kind":"user","id":"alice"}')
		`, issue)
		return err
	}); err != nil {
		t.Fatalf("seed the document whose node stands in another project: %v", err)
	}
	for boot := 1; boot <= 2; boot++ {
		if err := NewDecisionStep(database, catchUpCommit, nil).Boot(ctx); err != nil {
			t.Fatalf("boot %d answered %v, want nil: a row no run cures stops no boot", boot, err)
		}
		if !askNodeStands(t, database, ask) {
			t.Fatalf("the ask of %s has no node after boot %d, want phase 1 to have written it", issue, boot)
		}
		if owed, err := graphcensus.ObjectsOwed(ctx, database); err != nil || owed {
			t.Fatalf("phase 1 owes a row %t (%v) after boot %d, want nothing owed: the one row left is one no run cures", owed, err, boot)
		}
	}
}
