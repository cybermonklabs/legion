package docs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/graphcensus"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const catchUpCommit = "1150115011501150115011501150115011501150"

const catchUpFixCommit = "5570557055705570557055705570557055705570"

var catchUpAlice = model.Actor{Kind: "user", ID: "alice"}

const catchUpSession = "session-catch-up-follower"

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
		insert into asks (issue_key, author, question) values ($1, '{"kind":"user","id":"alice"}', 'Ship it?')
		returning id::text
	`, issue).Scan(&ask); err != nil {
		t.Fatalf("seed the ask of %s: %v", issue, err)
	}
	return ask, issue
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
		ProjectKey: &key, Type: "project.created", Actor: catchUpAlice, Payload: map[string]string{"key": key},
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
	if _, err := graphcensus.BackfillAsks(ctx, issue.database); err != nil {
		t.Fatalf("state the issue and its spec on their nodes: %v", err)
	}
	if owed, err := graphcensus.AsksOwed(ctx, issue.database); err != nil || owed {
		t.Fatalf("phase 1 owes a row %t (%v) after it ran, want none, so the pass the tick waits in on the issue is phase 3's", owed, err)
	}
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
	if owed, err := graphcensus.AsksOwed(ctx, issue.database); err != nil || !owed {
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
	if !askMarked(t, issue.database, owedAsk) {
		t.Fatal("the boot answered with the release before's ask unmarked, want its phase 1 to have marked it")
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

// On the smallest shared pool, a pass of the step and another caller are served while meaning graphs
// build, however long the builds run: a transaction older than the builds holds each in its wait
// before its index turns valid. The step has an ask to state, whose row the test holds, so it holds
// its lock's connection and its statement's at once, and the caller gets a connection once the
// step's statement ends. A second build in flight would take the connection of the step's statement:
// with one CPU it could start once the first build only waits, and with two at once.
func TestTheStepAndACallerAreServedWhileMeaningGraphsBuild(t *testing.T) {
	t.Parallel()
	const phaseRead = 10 * time.Second
	shared := store.PoolTable()[slices.IndexFunc(store.PoolTable(), func(row store.PoolRow) bool { return row.Name == "shared" })].Floor
	for _, cpus := range []int{1, 2} {
		t.Run(fmt.Sprintf("%d CPUs", cpus), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := storetest.Open(t)
			ask, _ := seedUnmarkedAsk(t, database, "OWED")
			seedUnmarkedAsk(t, database, "OTHER")
			if err := database.EnsureMeaningVectorPartitions(ctx); err != nil {
				t.Fatal(err)
			}
			if _, err := database.Pool.Exec(ctx, `update meaning_vectors_fill set done = true, paused = false, requires_backup = false`); err != nil {
				t.Fatal(err)
			}
			process := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns, config.MinConns, config.MinIdleConns = int32(shared), 0, 0
			})
			fake := clocktest.New(time.Unix(0, 0).UTC())
			process.SetClockForTest(fake)
			older, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = older.Rollback(context.Background()) }()
			if _, err := older.Exec(ctx, `select 1`); err != nil {
				t.Fatal(err)
			}
			built := make(chan error, 1)
			go func() {
				_, err := process.BuildMeaningVectorIndexes(ctx, store.GraphBuildBudget{CPUs: cpus})
				built <- err
			}()
			reading := testwait.ReadingContext(t)
			read := func(query string, args ...any) int {
				t.Helper()
				var count int
				if err := database.Pool.QueryRow(reading, query, args...).Scan(&count); err != nil {
					t.Fatalf("read the graph builds: %v", err)
				}
				return count
			}
			const building = `select count(*) from pg_stat_progress_create_index where datname = current_database()`
			fake.AwaitArmedAt(t, "the pass to start every build it may at once", fake.Now().Add(phaseRead))
			testwait.Until(t, "a build to wait for the older transaction", func() (int, bool) {
				waiting := read(building + ` and phase = 'waiting for old snapshots'`)
				return waiting, waiting > 0
			})
			if cpus == 1 {
				fake.Advance(phaseRead)
				testwait.Until(t, "the pass to read that its build only waits", func() (int, bool) {
					passed := read(`select count(*) from pg_stat_activity where datname = current_database() and application_name = $1
						and state = 'idle' and query like '%pg_stat_progress_create_index%'`, store.MaintenanceIndexBuildApplication)
					return passed, passed > 0 || read(building) > 1
				})
			}

			row, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = row.Rollback(context.Background()) }()
			if _, err := row.Exec(ctx, `select 1 from asks where id = $1::uuid for update`, ask); err != nil {
				t.Fatal(err)
			}
			ticked, served := make(chan error, 1), make(chan error, 1)
			go func() { ticked <- NewDecisionStep(process, catchUpCommit, nil).Tick(ctx) }()
			testwait.Until(t, "the step's statement to wait for the ask's row", func() (int, bool) {
				waiting, err := storetest.LockWaiters(reading, row)
				if err != nil {
					t.Fatal(err)
				}
				locked := read(`select count(*) from pg_locks where locktype = 'advisory' and granted and objsubid = 1
					and database = (select oid from pg_database where datname = current_database())
					and (classid::bigint << 32) + objid::bigint = $1`, decisionStepLock)
				if builds := read(building); waiting == 0 && locked > 0 && builds+2 >= shared {
					t.Fatalf("the step holds its lock's connection and its statement can get none of the pool's %d: the graph pass and its builds in flight (%d) hold the others until they end", shared, builds)
				}
				return waiting, waiting > 0
			})
			go func() { served <- process.Pool.QueryRow(ctx, `select 1`).Scan(new(int)) }()
			if err := row.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the step's pass beside the graph builds", ticked); err != nil {
				t.Errorf("the step's pass beside the graph builds: %v", err)
			}
			if err := testwait.Receive(t, "another caller beside the step and the graph builds", served); err != nil {
				t.Errorf("another caller beside the step and the graph builds: %v", err)
			}
			if !askMarked(t, database, ask) {
				t.Error("the step's pass left the ask unmarked")
			}
			select {
			case err := <-built:
				t.Fatalf("control: the graph pass ended (%v) before the older transaction did", err)
			default:
			}
			if err := older.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the graph pass once the older transaction ended", built); err != nil {
				t.Errorf("the graph pass once the older transaction ended: %v", err)
			}
		})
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
	if _, err := holder.Exec(ctx, `select pg_advisory_lock($1)`, decisionStepLock); err != nil {
		t.Fatalf("take the step's lock: %v", err)
	}
	if owed, err := graphcensus.AsksOwed(ctx, database); err != nil || owed {
		t.Fatalf("phase 1 owes a row %t (%v) on an empty database, want nothing owed", owed, err)
	}
	started := time.Now()
	if err := NewDecisionStep(database, catchUpCommit, nil).Boot(testwait.Context(t)); err != nil {
		t.Fatalf("a boot with nothing owed answered %v after %s while another session held the step's lock, want nil: it waits for no lock", err, time.Since(started))
	}
	t.Logf("the boot with nothing owed answered in %s while another session held the step's lock", time.Since(started))

	ask, issue := seedUnmarkedAsk(t, database, "OWED")
	if owed, err := graphcensus.AsksOwed(ctx, database); err != nil || !owed {
		t.Fatalf("phase 1 owes a row %t (%v) once the release before wrote an ask, want one owed", owed, err)
	}
	owedCtx := testwait.Context(t)
	owedDeadline, _ := owedCtx.Deadline()
	bounds := &waitBounds{wait: &lockWaitBounds{lock: `select pg_advisory_lock($1)`}}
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
	if err := holder.QueryRow(ctx, `select pg_advisory_unlock($1)`, decisionStepLock).Scan(&released); err != nil || !released {
		t.Fatalf("let the step's lock go: released %t (%v)", released, err)
	}
	if err := testwait.Receive(t, "the boot to answer once the step's lock was let go", booted); err != nil {
		t.Fatalf("the boot answered %v once the step's lock was let go, want nil", err)
	}
	bounds.wait.requireNone(t, "the boot's wait for the step's lock")
	if !askMarked(t, database, ask) {
		t.Fatalf("the ask of %s names no node after the boot, want its phase 1 to have marked it", issue)
	}
	if owed, err := graphcensus.AsksOwed(ctx, database); err != nil || owed {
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

func TestABootRunsTheAskPassesPastARowWhoseNodeStandsInAnotherProject(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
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
		if _, err := tx.Exec(ctx, `
			insert into artifacts (issue_key, project_key, slug, name, kind, created_by)
			values ($1, 'MOVED', 'moved-md', 'Moved', 'doc', '{"kind":"user","id":"alice"}')
		`, issue); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into ask_followers (ask_id, session_id) values ($1::uuid, $2)`, ask, catchUpSession)
		return err
	}); err != nil {
		t.Fatalf("seed the document whose node stands in another project and the ask's follower: %v", err)
	}
	for boot := 1; boot <= 2; boot++ {
		if err := NewDecisionStep(database, catchUpCommit, nil).Boot(ctx); err != nil {
			t.Fatalf("boot %d answered %v, want nil: a row no run cures stops no boot", boot, err)
		}
		if !askMarked(t, database, ask) {
			t.Fatalf("the ask of %s names no node after boot %d, want the asks pass to have marked it", issue, boot)
		}
		var followed bool
		if err := database.Pool.QueryRow(ctx, `
			select node_kind is not null from ask_followers where ask_id = $1::uuid and session_id = $2
		`, ask, catchUpSession).Scan(&followed); err != nil || !followed {
			t.Fatalf("the follower row of %s names its node %t (%v) after boot %d, want the follower pass to have marked it",
				catchUpSession, followed, err, boot)
		}
		if owed, err := graphcensus.AsksOwed(ctx, database); err != nil || owed {
			t.Fatalf("phase 1 owes a row %t (%v) after boot %d, want nothing owed: the one row left is one no run cures", owed, err, boot)
		}
	}
}
