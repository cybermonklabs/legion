package delivery

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot/mergebotstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	endsTheCycle   = "100ms"
	leavesTheCycle = "1h"
)

type statementMatch func(sql string, args []any) bool

func statementWith(part string) statementMatch {
	return func(sql string, _ []any) bool { return strings.Contains(sql, part) }
}

type statementHold struct {
	mu      sync.Mutex
	at      statementMatch
	reached chan uint32
	release chan struct{}
}

func (h *statementHold) arm(at statementMatch) (reached <-chan uint32, release func()) {
	held, released := make(chan uint32, 1), make(chan struct{})
	h.mu.Lock()
	defer h.mu.Unlock()
	h.at, h.reached, h.release = at, held, released
	return held, sync.OnceFunc(func() { close(released) })
}

func (h *statementHold) pass(conn *pgx.Conn, sql string, args []any) {
	h.mu.Lock()
	if h.at == nil || !h.at(sql, args) {
		h.mu.Unlock()
		return
	}
	reached, release := h.reached, h.release
	h.at = nil
	h.mu.Unlock()
	reached <- conn.PgConn().PID()
	<-release
}

func (h *statementHold) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	h.pass(conn, data.SQL, data.Args)
	return ctx
}

func (h *statementHold) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (h *statementHold) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, statement := range data.Batch.QueuedQueries {
		h.pass(conn, statement.SQL, statement.Arguments)
	}
	return ctx
}

func (h *statementHold) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (h *statementHold) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func crossingPool(t *testing.T, pool *store.Pool, hold *statementHold, deadlockTimeout string) (*store.Pool, uint32) {
	t.Helper()
	one := storetest.Reopened(t, &store.Store{Pool: pool}, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.RuntimeParams["deadlock_timeout"] = deadlockTimeout
		if hold != nil {
			config.ConnConfig.Tracer = hold
		}
	}).Pool
	var pid uint32
	if err := one.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the backend of a crossing's connection: %v", err)
	}
	return one, pid
}

type crossingWriter struct {
	name string
	run  func(context.Context, *store.Pool) error
}

func runCrossing(t *testing.T, pool *store.Pool, held crossingWriter, at statementMatch, queued crossingWriter) {
	t.Helper()
	ctx := testwait.Context(t)
	hold := &statementHold{}
	heldPool, heldPID := crossingPool(t, pool, hold, endsTheCycle)
	queuedPool, queuedPID := crossingPool(t, pool, nil, leavesTheCycle)
	reached, release := hold.arm(at)
	defer release()
	heldDone, queuedDone := make(chan error, 1), make(chan error, 1)
	go func() { heldDone <- held.run(ctx, heldPool) }()
	testwait.UntilBeforeAnswer(t, held.name+" to reach its held statement", held.name, heldDone, func() (uint32, bool) {
		select {
		case pid := <-reached:
			return pid, true
		default:
			return 0, false
		}
	})
	go func() { queuedDone <- queued.run(ctx, queuedPool) }()
	queuedErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, heldPID, queuedPID, queuedDone)
	t.Logf("%s queued behind %s: %t", queued.name, held.name, !ended)
	release()
	heldErr := testwait.Receive(t, held.name+" to end", heldDone)
	if !ended {
		queuedErr = testwait.Receive(t, queued.name+" to end", queuedDone)
	}
	requireNotDeadlocked(t, held.name, heldErr)
	requireNotDeadlocked(t, queued.name, queuedErr)
	if heldErr != nil || queuedErr != nil {
		t.FailNow()
	}
}

func crossingHead(repo string, number int, issue, headSHA string, at time.Time) PullRequestHead {
	return PullRequestHead{
		Repo: repo, Number: number, HeadSHA: headSHA, HeadRef: "legion/work", BaseRef: "main", State: "open",
		IssueKey: &issue, AttributionSource: string(sourceBranch), AttributionReason: "the head branch legion/work",
		AttributionComplete: true, Title: issue + " the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", repo, number), EventAt: &at, CheckedAt: &at,
	}
}

func crossingRunBody(id int64, headSHA, status, conclusion string) string {
	answered, ended := "null", "null"
	if conclusion != "" {
		answered, ended = strconv.Quote(conclusion), `"2026-12-19T05:01:00Z"`
	}
	return fmt.Sprintf(`{"action":"completed","check_run":{"id":%d,"head_sha":%q,"name":"build","status":%q,`+
		`"conclusion":%s,"started_at":"2026-12-19T05:00:00Z","completed_at":%s,`+
		`"html_url":"https://github.com/octo-org/octo-repo/runs/%d","app":{"id":15368,"slug":"github-actions"},"check_suite":{"id":77}},`+
		`"repository":{"id":1,"full_name":"octo-org/octo-repo"}}`, id, headSHA, status, answered, ended, id)
}

func crossingCIIntake(pool *store.Pool) *CIIntake {
	return newCIIntake(newCIIntakeTuning(), nil, pool, nil, cievents.NewRegistry(cievents.CheckRunHandler()), nil)
}

func commitCI(ctx context.Context, pool *store.Pool, item contracts.Envelope, epoch int64, seq uint64, alone bool) error {
	data, err := json.Marshal(item)
	if err != nil {
		return err
	}
	results, err := crossingCIIntake(pool).commit(ctx, epoch, []cievents.Raw{{
		Stream: bus.Stream, Subject: item.Topic, Data: data, StreamEpoch: epoch, StreamSeq: seq, PublishedAt: parkedPublished(seq),
	}}, alone, seq, parkedPublished(seq))
	if err != nil {
		return err
	}
	if result := results[0]; result.Parked != "" || result.Refused != "" {
		return fmt.Errorf("the message was not applied (parked %q, refused %q): %w", result.Parked, result.Refused, result.Err)
	}
	return nil
}

func TestAPushAndTheCIOfItsOldHeadDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		repo   = "octo-org/octo-repo"
		number = 5
		runID  = 7001
		epoch  = 1
	)
	completed := ciEnvelope(contracts.GithubCheckRun, "crossing-completed", crossingRunBody(runID, formerH0, "completed", "success"))
	for _, path := range []struct {
		name  string
		setUp func(*testing.T, *store.Pool)
		apply func(context.Context, *store.Pool) error
	}{
		{name: "a batch", apply: func(ctx context.Context, pool *store.Pool) error {
			return commitCI(ctx, pool, completed, epoch, 2, false)
		}},
		{name: "a message applied alone", apply: func(ctx context.Context, pool *store.Pool) error {
			return commitCI(ctx, pool, completed, epoch, 2, true)
		}},
		{
			name: "a parked replay",
			setUp: func(t *testing.T, pool *store.Pool) {
				(&ciRig{t: t, pool: pool}).insertParked(contracts.GithubCheckRun, completed, epoch, 2, parkedPublished(2))
			},
			apply: func(ctx context.Context, pool *store.Pool) error {
				outcome, err := crossingCIIntake(pool).replayer.Batch(ctx, pool, time.Now())
				if err == nil && (outcome.Rows != 1 || outcome.Applied[contracts.GithubCheckRun] != 1) {
					err = fmt.Errorf("the replay did %+v, want its one row applied", outcome)
				}
				return err
			},
		},
	} {
		t.Run(path.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			issue := seedHeadIssue(t, ctx, pool, 41)
			if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(repo, number, issue, formerH0, formerHeadsAt(0))); err != nil {
				t.Fatalf("seed the head: %v", err)
			}
			started := ciEnvelope(contracts.GithubCheckRun, "crossing-started", crossingRunBody(runID, formerH0, "in_progress", ""))
			if err := commitCI(ctx, pool, started, epoch, 1, false); err != nil {
				t.Fatalf("seed the check run: %v", err)
			}
			if path.setUp != nil {
				path.setUp(t, pool)
			}

			pushedHead := crossingHead(repo, number, issue, formerH1, formerHeadsAt(20))
			pushedHead.Before, pushedHead.FromEvent = formerH0, true
			runCrossing(t, pool,
				crossingWriter{name: path.name, run: path.apply}, statementWith("insert into ci_check_runs ("),
				crossingWriter{name: "the push", run: func(ctx context.Context, pool *store.Pool) error {
					return UpsertPullRequestHead(ctx, pool, events.NewBroker(), pushedHead)
				}})

			var headSHA, former, conclusion string
			var targets []string
			var claims, parked int
			if err := pool.QueryRow(ctx, `select
					(select head_sha from pull_request_heads where repo = $1 and number = $2),
					(select coalesce(string_agg(head_sha, ','), '') from pull_request_former_heads where repo = $1 and number = $2),
					(select conclusion from ci_check_runs where check_run_id = $3),
					(select target_project_keys from ci_check_runs where check_run_id = $3),
					(select count(*) from applied_deliveries where delivery_id = 'crossing-completed'),
					(select count(*) from ci_event_parked)`, repo, number, int64(runID)).
				Scan(&headSHA, &former, &conclusion, &targets, &claims, &parked); err != nil {
				t.Fatalf("read what the crossing committed: %v", err)
			}
			if headSHA != formerH1 || former != formerH0 {
				t.Errorf("the head is at %.4s with the former heads %q, want %.4s and %.4s", headSHA, former, formerH1, formerH0)
			}
			if conclusion != "success" || !slices.Equal(targets, []string{deliveryProject}) {
				t.Errorf("the check run concluded %q for the projects %v, want success for %s", conclusion, targets, deliveryProject)
			}
			if claims != 1 || parked != 0 {
				t.Errorf("the message left %d claims and %d parked rows, want one and none", claims, parked)
			}
		})
	}
}

func seedOwedDeploy(t *testing.T, ctx context.Context, pool *store.Pool, settings DeliverySettings, pullRequest int) {
	t.Helper()
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
	if recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || recorded != 1 {
		t.Fatalf("record the first deploy = %d, %v, want 1", recorded, err)
	}
	seedDeployRun(t, ctx, pool, 200, base, base.Add(2*time.Hour), DeliveryJobConclusionSuccess)
	if _, err := pool.Exec(ctx, `update delivery_runs set pr_number = $1 where run_id = 200`, pullRequest); err != nil {
		t.Fatalf("name the pull request on the run: %v", err)
	}
	if recorded, err := RecordProductionDeploys(ctx, pool, events.NewBroker(), settings); err != nil || recorded != 1 {
		t.Fatalf("record the owed deploy = %d, %v, want 1", recorded, err)
	}
}

func fanOutOf(appended *int) func(context.Context, *store.Pool) error {
	return func(ctx context.Context, pool *store.Pool) error {
		n, err := FanOutDeploys(ctx, pool, events.NewBroker())
		*appended = n
		return err
	}
}

func requireFannedOutOnce(t *testing.T, ctx context.Context, pool *store.Pool, issue string) {
	t.Helper()
	if got := deployEventsOf(t, ctx, pool)[issue]; got != 1 {
		t.Errorf("%s holds %d deploy.recorded events, want 1", issue, got)
	}
	var owed int
	if err := pool.QueryRow(ctx, `select count(*) from deploys where fanned_out_at is null or fan_out_cursor is not null`).Scan(&owed); err != nil || owed != 0 {
		t.Errorf("%d deploys still owe events or hold a cursor (%v), want none", owed, err)
	}
}

func TestADeployFanOutAndAHeadsIssueMoveDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const number = 142
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	from := seedLiveCheck(t, ctx, pool, 42, "")
	to := seedGadgetsIssue(t, ctx, pool, 43)
	if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, from, formerH0, formerHeadsAt(0))); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	seedOwedDeploy(t, ctx, pool, settings, number)

	var appended int
	runCrossing(t, pool,
		crossingWriter{name: "the fan-out", run: fanOutOf(&appended)}, statementWith("public.owner_lock("),
		crossingWriter{name: "the head's issue move", run: func(ctx context.Context, pool *store.Pool) error {
			return UpsertPullRequestHead(ctx, pool, events.NewBroker(), crossingHead(deliveryRepo, number, to, formerH0, formerHeadsAt(20)))
		}})

	if appended != 1 {
		t.Errorf("the fan-out appended %d events, want 1", appended)
	}
	requireFannedOutOnce(t, ctx, pool, from)
	if got := creditedTo(readHead(t, ctx, pool, deliveryRepo, number).IssueKey); got != to {
		t.Errorf("the head is credited to %q, want %s", got, to)
	}
	var moves int
	if err := pool.QueryRow(ctx, `select count(*) from events where type = $1 and issue_key in ($2, $3)`, AttributionEventType, from, to).Scan(&moves); err != nil || moves != 2 {
		t.Errorf("the move appended %d attribution events (%v), want one on each issue", moves, err)
	}
}

func TestTwoFanOutsOfOneDeployAppendItsEventsOnce(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	issue := seedLiveCheck(t, ctx, pool, 44, "")
	seedOwedDeploy(t, ctx, pool, settings, 144)

	var first, second int
	runCrossing(t, pool,
		crossingWriter{name: "the first fan-out", run: fanOutOf(&first)}, statementWith("public.owner_lock("),
		crossingWriter{name: "the second fan-out", run: fanOutOf(&second)})

	if first+second != 1 {
		t.Errorf("the two fan-outs appended %d and %d events, want one between them", first, second)
	}
	requireFannedOutOnce(t, ctx, pool, issue)
}

func TestAFirstHeadTakesItsIssuesOwnerBeforeItsLinkReadRow(t *testing.T) {
	t.Parallel()
	const number = 145
	rig := newFormerHeadsRig(t, 45)
	if _, err := rig.pool.Exec(rig.ctx, `insert into pull_request_link_reads (repo, number, generation, due_at)
		values ($1, $2, nextval('pull_request_link_read_generations'), 'infinity')`, deliveryRepo, number); err != nil {
		t.Fatalf("seed the owed link read: %v", err)
	}
	payload := withTestIDs(envelopePayload(t, rig.webhook(deliveryRepo, number, opened(formerH0, formerHeadsAt(0)))), deliveryRepo, number)
	holder := holdIssueOwnerLock(t, rig.ctx, rig.pool, rig.issue)
	one, pid := oneConnectionPool(t, rig.pool)
	rig.intake.pool = one
	done := make(chan error, 1)
	go func() {
		_, err := rig.intake.handlePullRequestEnvelope(rig.ctx, nil, payload)
		done <- err
	}()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, pid, done); ended {
		t.Fatalf("the first head was written (%v) while its issue's owner lock was held", err)
	}
	if rowLockedByAnother(t, rig.ctx, rig.pool, `select 1 from pull_request_link_reads where repo = $1 and number = $2`, deliveryRepo, number) {
		t.Error("the first head holds its link-read row while it waits for its issue's owner lock")
	}
	if err := holder.Rollback(rig.ctx); err != nil {
		t.Fatalf("release the issue's owner lock: %v", err)
	}
	if err := testwait.Receive(t, "the first head to be written", done); err != nil {
		t.Fatalf("write the first head: %v", err)
	}
	if got := readHead(t, rig.ctx, rig.pool, deliveryRepo, number); got.HeadSHA != formerH0 || got.IssueKey == nil || *got.IssueKey != rig.issue {
		t.Errorf("the first head is %+v, want %.4s credited to %s", got, formerH0, rig.issue)
	}
}

func storeHeadTwice(t *testing.T, ctx context.Context, pool *store.Pool, number int, kept, left string) (survivor, dropped string) {
	t.Helper()
	return storeHeadSpellings(t, ctx, pool, [2]string{deliveryRepo, "Acme/Widgets"}, number, kept, left)
}

func storeHeadSpellings(t *testing.T, ctx context.Context, pool *store.Pool, spellings [2]string, number int, kept, left string) (survivor, dropped string) {
	t.Helper()
	at := formerHeadsAt(0)
	for _, repo := range spellings {
		if _, err := pool.Exec(ctx, insertHeadForAttribution, repo, number, formerH0, "legion/work", "main", "open",
			&at, &at, AttributionRuleVersion, kept, string(sourceBranch), AttributionRuleVersion); err != nil {
			t.Fatalf("store the head under %s: %v", repo, err)
		}
	}
	if err := pool.QueryRow(ctx, `select repo from pull_request_heads where lower(repo) = lower($1) and number = $2 order by repo limit 1`,
		spellings[0], number).Scan(&survivor); err != nil {
		t.Fatalf("read which spelling survives: %v", err)
	}
	dropped = spellings[0]
	if survivor == dropped {
		dropped = spellings[1]
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, dropped, number, left); err != nil {
		t.Fatalf("credit the head under %s to %s: %v", dropped, left, err)
	}
	return survivor, dropped
}

func writeIssueLinkInPatchOrder(ctx context.Context, pool *store.Pool, issue, url string) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		return err
	}
	if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
		b.Queue("", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'url')`, issue, url)
		windowAttributor().QueueLinkedReads(b, []string{url})
		return nil
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func crossWithLinkWrite(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string, head crossingWriter) {
	t.Helper()
	url := fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number)
	markLinks(t, ctx, pool, windowAttributor(), url)
	if !linkReadOwed(t, ctx, pool, deliveryRepo, number) {
		t.Fatalf("%s#%d has no link-read row before the crossing", deliveryRepo, number)
	}
	runCrossing(t, pool, head, statementWith("public.owner_lock("),
		crossingWriter{name: "the link write", run: func(ctx context.Context, pool *store.Pool) error {
			return writeIssueLinkInPatchOrder(ctx, pool, issue, url)
		}})
}

func requireLinkedHead(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) {
	t.Helper()
	url := fmt.Sprintf("https://github.com/%s/pull/%d", deliveryRepo, number)
	var credited string
	var due bool
	var links int
	if err := pool.QueryRow(ctx, `select
			(select issue_key from pull_request_heads where lower(repo) = $1 and number = $2),
			(select due_at < 'infinity' from pull_request_link_reads where repo = $1 and number = $2),
			(select count(*) from issue_external_links where issue_key = $3 and url = $4)`, deliveryRepo, number, issue, url).
		Scan(&credited, &due, &links); err != nil {
		t.Fatalf("read what the crossing committed: %v", err)
	}
	if credited != issue || !due || links != 1 {
		t.Errorf("the head is credited to %q, its link read is due %t and %s holds %d links, want %s, true and 1", credited, due, issue, links, issue)
	}
}

func TestALinkWriteAndAHeadWriteDoNotDeadlock(t *testing.T) {
	t.Parallel()
	t.Run("a stored head moves", func(t *testing.T) {
		t.Parallel()
		const number = 157
		pool, ctx := deliveryTestPool(t)
		from, to := seedHeadIssue(t, ctx, pool, 57), seedGadgetsIssue(t, ctx, pool, 58)
		if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, from, formerH0, formerHeadsAt(0))); err != nil {
			t.Fatalf("seed the head: %v", err)
		}
		crossWithLinkWrite(t, ctx, pool, number, to, crossingWriter{name: "the head write", run: func(ctx context.Context, pool *store.Pool) error {
			return UpsertPullRequestHead(ctx, pool, events.NewBroker(), crossingHead(deliveryRepo, number, to, formerH0, formerHeadsAt(20)))
		}})
		requireLinkedHead(t, ctx, pool, number, to)
	})
	t.Run("a head stored twice under one issue moves", func(t *testing.T) {
		t.Parallel()
		const number = 159
		pool, ctx := deliveryTestPool(t)
		from, to := seedHeadIssue(t, ctx, pool, 59), seedGadgetsIssue(t, ctx, pool, 60)
		survivor, dropped := storeHeadTwice(t, ctx, pool, number, from, from)
		crossWithLinkWrite(t, ctx, pool, number, to, crossingWriter{name: "the head write", run: func(ctx context.Context, pool *store.Pool) error {
			return UpsertPullRequestHead(ctx, pool, events.NewBroker(), crossingHead(dropped, number, to, formerH0, formerHeadsAt(20)))
		}})
		requireLinkedHead(t, ctx, pool, number, to)
		if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{survivor}) {
			t.Errorf("the head is stored under %v, want %s alone", repos, survivor)
		}
	})
	t.Run("a first head arrives", func(t *testing.T) {
		t.Parallel()
		const number = 161
		rig := newFormerHeadsRig(t, 61)
		payload := withTestIDs(envelopePayload(t, rig.webhook(deliveryRepo, number, opened(formerH0, formerHeadsAt(0)))), deliveryRepo, number)
		crossWithLinkWrite(t, rig.ctx, rig.pool, number, rig.issue, crossingWriter{name: "the first head write", run: func(ctx context.Context, pool *store.Pool) error {
			rig.intake.pool = pool
			_, err := rig.intake.handlePullRequestEnvelope(ctx, nil, payload)
			return err
		}})
		if got := readHead(t, rig.ctx, rig.pool, deliveryRepo, number); got.IssueKey != nil || got.CheckedAt != nil {
			t.Errorf("the write that the link overtook left the head credited to %q and read at %v, want it uncredited and unread",
				creditedTo(got.IssueKey), got.CheckedAt)
		}

		rig.fake.handle(fmt.Sprintf("GET /repos/%s/pulls/%d", deliveryRepo, number), func(w http.ResponseWriter, _ *http.Request) {
			mustEncode(t, w, rig.webhook(deliveryRepo, number, opened(formerH0, formerHeadsAt(0)))["pull_request"])
		})
		if err := rig.intake.attributor.RefreshPullRequestHead(rig.ctx, rig.pool, rig.fake.newTestClient(), events.NewBroker(), nil,
			deliveryRepo, number, time.Now()); err != nil {
			t.Fatalf("make the read the overtaken write owes: %v", err)
		}
		requireLinkedHead(t, rig.ctx, rig.pool, number, rig.issue)
		var moves int
		if err := rig.pool.QueryRow(rig.ctx, `select count(*) from events where type = $1`, AttributionEventType).Scan(&moves); err != nil || moves != 1 {
			t.Errorf("the first head's credit appended %d attribution events (%v), want 1", moves, err)
		}
	})
}

func TestAHeadWriteThatMovesNoIssueWaitsForNoOwnerLock(t *testing.T) {
	t.Parallel()
	const number = 162
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 62)
	if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, issue, formerH0, formerHeadsAt(0))); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	holdIssueOwnerLock(t, ctx, pool, issue)

	pushedHead := crossingHead(deliveryRepo, number, issue, formerH1, formerHeadsAt(20))
	pushedHead.Before, pushedHead.FromEvent = formerH0, true
	finishesWithoutWaiting(t, ctx, pool, "the push", func() error {
		return UpsertPullRequestHead(ctx, pool, events.NewBroker(), pushedHead)
	})
	if got := lifetimeOf(t, ctx, pool, deliveryRepo, number); got.head != formerH1 || got.state != "open" || got.headBefore == nil || *got.headBefore != formerH0 {
		t.Errorf("the head is %+v, want open at %.4s after %.4s", got, formerH1, formerH0)
	}
	if former := formerHeadsOf(t, ctx, pool, deliveryRepo, number); !slices.Equal(former, []string{formerAt(formerH0, formerHeadsAt(20))}) {
		t.Errorf("the push left the former heads %v, want %.4s once", former, formerH0)
	}
	var credited string
	var headKeyed, formerKeyed bool
	var moves int
	if err := pool.QueryRow(ctx, `select h.issue_key, $3 = any(h.target_project_keys), $3 = any(f.target_project_keys),
			(select count(*) from events where type = $4)
		from pull_request_heads h join pull_request_former_heads f on f.repo = h.repo and f.number = h.number
		where h.repo = $1 and h.number = $2`, deliveryRepo, number, deliveryProject, AttributionEventType).
		Scan(&credited, &headKeyed, &formerKeyed, &moves); err != nil {
		t.Fatalf("read what the push committed: %v", err)
	}
	if credited != issue || !headKeyed || !formerKeyed || moves != 0 {
		t.Errorf("the head is credited to %q with %s on its row %t and its former head %t after %d attribution events, want %s, true, true and 0",
			credited, deliveryProject, headKeyed, formerKeyed, moves, issue)
	}
}

func TestAMoveOrADropTakesItsIssuesOwnersBeforeTheHeadRow(t *testing.T) {
	t.Parallel()
	const number = 167
	for _, tc := range []struct {
		name                     string
		twice, moves, incomplete bool
		broker                   *events.Broker
	}{
		{name: "a move without a broker", moves: true},
		{name: "a drop without a broker", twice: true},
		{name: "a drop that moves without a broker", twice: true, moves: true},
		{name: "a drop", twice: true, broker: events.NewBroker()},
		{name: "a drop by an incomplete write", twice: true, incomplete: true, broker: events.NewBroker()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			from, to := seedHeadIssue(t, ctx, pool, 67), seedGadgetsIssue(t, ctx, pool, 68)
			survivor, written := deliveryRepo, deliveryRepo
			if tc.twice {
				survivor, written = storeHeadTwice(t, ctx, pool, number, from, from)
			} else if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, from, formerH0, formerHeadsAt(0))); err != nil {
				t.Fatalf("seed the head: %v", err)
			}
			want := from
			if tc.moves {
				want = to
			}
			head := crossingHead(written, number, want, formerH0, formerHeadsAt(20))
			head.AttributionComplete = !tc.incomplete

			holder := holdIssueOwnerLock(t, ctx, pool, want)
			one, pid := oneConnectionPool(t, pool)
			done := make(chan error, 1)
			go func() { done <- UpsertPullRequestHead(ctx, one, tc.broker, head) }()
			if err, ended := storetest.WaitForQueuedBehind(t, holder, pid, done); ended {
				t.Fatalf("the head was written (%v) while %s's owner lock was held", err, want)
			}
			if rowLockedByAnother(t, ctx, pool, `select 1 from pull_request_heads where lower(repo) = lower($1) and number = $2`, deliveryRepo, number) {
				t.Error("the write holds a head row while it waits for its issue's owner lock")
			}
			if err := holder.Rollback(ctx); err != nil {
				t.Fatalf("release %s's owner lock: %v", want, err)
			}
			if err := testwait.Receive(t, "the head to be written", done); err != nil {
				t.Fatalf("write the head: %v", err)
			}

			if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{survivor}) {
				t.Errorf("the head is stored under %v, want %s alone", repos, survivor)
			}
			if got := creditedTo(readHead(t, ctx, pool, survivor, number).IssueKey); got != want {
				t.Errorf("the head is credited to %q, want %s", got, want)
			}
			var appended int
			if err := pool.QueryRow(ctx, `select count(*) from events where type = $1`, AttributionEventType).Scan(&appended); err != nil || appended != 0 {
				t.Errorf("the write appended %d attribution events (%v), want none", appended, err)
			}
		})
	}
}

func TestADropWithoutABrokerStoresNothingWhenAnIssueChangedWhileItWaited(t *testing.T) {
	t.Parallel()
	const number = 169
	pool, ctx := deliveryTestPool(t)
	from, other := seedHeadIssue(t, ctx, pool, 69), seedHeadIssue(t, ctx, pool, 70)
	survivor, dropped := storeHeadTwice(t, ctx, pool, number, from, from)
	head := crossingHead(dropped, number, from, formerH1, formerHeadsAt(20))
	holder := holdIssueOwnerLock(t, ctx, pool, from)
	one, pid := oneConnectionPool(t, pool)
	done := make(chan error, 1)
	go func() { done <- UpsertPullRequestHead(ctx, one, nil, head) }()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, pid, done); ended {
		t.Fatalf("the second row was dropped (%v) while %s's owner lock was held", err, from)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, survivor, number, other); err != nil {
		t.Fatalf("change the surviving row's issue behind the drop: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release %s's owner lock: %v", from, err)
	}
	if err := testwait.Receive(t, "the drop to end", done); !errors.Is(err, ErrHeadNotStored) {
		t.Fatalf("the drop ended with %v, want %v", err, ErrHeadNotStored)
	}
	if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{survivor, dropped}) {
		t.Errorf("the refused drop left the rows %v, want %s and %s", repos, survivor, dropped)
	}

	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatalf("write the head again: %v", err)
	}
	if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{survivor}) {
		t.Errorf("the head is stored under %v, want %s alone", repos, survivor)
	}
	if got := readHead(t, ctx, pool, survivor, number); got.HeadSHA != formerH1 || creditedTo(got.IssueKey) != from {
		t.Errorf("the head is at %.4s credited to %q, want %.4s and %s", got.HeadSHA, creditedTo(got.IssueKey), formerH1, from)
	}
}

func TestAHeadWriteStoresNothingWhenItsIssueChangedWhileItWaited(t *testing.T) {
	t.Parallel()
	const number = 163
	pool, ctx := deliveryTestPool(t)
	from, to, other := seedHeadIssue(t, ctx, pool, 63), seedGadgetsIssue(t, ctx, pool, 64), seedHeadIssue(t, ctx, pool, 65)
	if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, from, formerH0, formerHeadsAt(0))); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	move := crossingHead(deliveryRepo, number, to, formerH1, formerHeadsAt(20))
	holder := holdIssueOwnerLock(t, ctx, pool, to)
	one, pid := oneConnectionPool(t, pool)
	moved := make(chan error, 1)
	go func() { moved <- UpsertPullRequestHead(ctx, one, events.NewBroker(), move) }()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, pid, moved); ended {
		t.Fatalf("the head moved (%v) while %s's owner lock was held", err, to)
	}
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, deliveryRepo, number, other); err != nil {
		t.Fatalf("change the head's issue behind the write: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release %s's owner lock: %v", to, err)
	}
	if err := testwait.Receive(t, "the head write to end", moved); !errors.Is(err, ErrHeadNotStored) {
		t.Fatalf("the head write ended with %v, want %v", err, ErrHeadNotStored)
	}
	requireMoves := func(step, head, issue string, want int) {
		t.Helper()
		if got := readHead(t, ctx, pool, deliveryRepo, number); got.HeadSHA != head || creditedTo(got.IssueKey) != issue {
			t.Errorf("%s: the head is at %.4s credited to %q, want %.4s and %s", step, got.HeadSHA, creditedTo(got.IssueKey), head, issue)
		}
		var moves int
		if err := pool.QueryRow(ctx, `select count(*) from events where type = $1`, AttributionEventType).Scan(&moves); err != nil || moves != want {
			t.Errorf("%s: %d attribution events (%v), want %d", step, moves, err, want)
		}
	}
	requireMoves("after the refused write", formerH0, other, 0)

	if err := UpsertPullRequestHead(ctx, pool, events.NewBroker(), move); err != nil {
		t.Fatalf("write the head again: %v", err)
	}
	requireMoves("after the write made again", formerH1, to, 2)
}

func TestADeployFanOutAndAHeadStoredTwiceDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const number = 152
	pool, ctx := deliveryTestPool(t)
	settings := seedDeliverySettings(t, ctx, pool)
	checked := seedLiveCheck(t, ctx, pool, 52, "")
	other := seedHeadIssue(t, ctx, pool, 53)
	to := seedGadgetsIssue(t, ctx, pool, 54)
	survivor, dropped := storeHeadTwice(t, ctx, pool, number, checked, other)
	seedOwedDeploy(t, ctx, pool, settings, number)

	var appended int
	runCrossing(t, pool,
		crossingWriter{name: "the fan-out", run: fanOutOf(&appended)}, statementWith("public.owner_lock("),
		crossingWriter{name: "the write that drops the second row", run: func(ctx context.Context, pool *store.Pool) error {
			return UpsertPullRequestHead(ctx, pool, events.NewBroker(), crossingHead(dropped, number, to, formerH0, formerHeadsAt(20)))
		}})

	if appended != 1 {
		t.Errorf("the fan-out appended %d events, want 1", appended)
	}
	requireFannedOutOnce(t, ctx, pool, checked)
	if repos := headRepos(t, ctx, pool, number); !slices.Equal(repos, []string{survivor}) {
		t.Errorf("the head is stored under %v, want %s alone", repos, survivor)
	}
	if got := creditedTo(readHead(t, ctx, pool, survivor, number).IssueKey); got != to {
		t.Errorf("the head is credited to %q, want %s", got, to)
	}
	var left, passed, reached int
	if err := pool.QueryRow(ctx, `select count(*) filter (where issue_key = $2), count(*) filter (where issue_key = $3),
			count(*) filter (where issue_key = $4) from events where type = $1`, AttributionEventType, other, checked, to).
		Scan(&left, &passed, &reached); err != nil {
		t.Fatalf("count the attribution events: %v", err)
	}
	if left != 1 || passed != 2 || reached != 1 {
		t.Errorf("%s, %s and %s hold %d, %d and %d attribution events, want 1, 2 and 1", other, checked, to, left, passed, reached)
	}
}

func TestAFanOutWhoseDeployAdvancedGoesOnFromItsNewCursor(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	var issues []string
	for number := range DeployFanOutBatch + 10 {
		issues = append(issues, seedLiveCheck(t, ctx, pool, 1000+number, ""))
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1)); err != nil {
		t.Fatalf("record the deploy: %v", err)
	}

	var appended, advanced int
	runCrossing(t, pool,
		crossingWriter{name: "the fan-out", run: fanOutOf(&appended)}, statementWith("public.owner_lock("),
		crossingWriter{name: "another fan-out's first batch", run: func(ctx context.Context, pool *store.Pool) error {
			n, _, err := fanOutBatch(ctx, pool, events.NewBroker())
			advanced = n
			return err
		}})

	if advanced != DeployFanOutBatch || appended != len(issues)-DeployFanOutBatch {
		t.Errorf("the other fan-out appended %d events and the one that waited %d, want %d and %d",
			advanced, appended, DeployFanOutBatch, len(issues)-DeployFanOutBatch)
	}
	got := deployEventsOf(t, ctx, pool)
	for _, issue := range issues {
		if got[issue] != 1 {
			t.Errorf("%s holds %d deploy.recorded events, want 1", issue, got[issue])
		}
	}
}

func TestAFanOutPassesOverADeployAnotherWriterHolds(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	ctx := testwait.Context(t)
	issue := seedLiveCheck(t, ctx, pool, 66, "")
	held, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
	if err != nil {
		t.Fatalf("record the deploy to hold: %v", err)
	}
	if _, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("worker", 1)); err != nil {
		t.Fatalf("record the next deploy: %v", err)
	}
	holder := holdOneRow(t, ctx, pool, `select 1 from deploys where id = $1`, held.ID)
	if appended, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || appended != 1 {
		t.Fatalf("beside the held deploy the fan-out appended %d events (%v), want the next deploy's 1", appended, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the held deploy: %v", err)
	}
	if appended, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || appended != 1 {
		t.Fatalf("once released the fan-out appended %d events (%v), want the held deploy's 1", appended, err)
	}
	if got := deployEventsOf(t, ctx, pool)[issue]; got != 2 {
		t.Errorf("%s holds %d deploy.recorded events, want one for each deploy", issue, got)
	}
}

func TestADeployRecorderAMergeBotGroupAndAHeadsIssueMoveDoNotDeadlock(t *testing.T) {
	t.Parallel()
	const (
		number = 155
		runID  = int64(100)
	)
	pool, _ := deliveryTestPool(t)
	ctx := testwait.Context(t)
	settings := seedDeliverySettings(t, ctx, pool)
	from, to := seedHeadIssue(t, ctx, pool, 55), seedGadgetsIssue(t, ctx, pool, 56)
	deployed := fmt.Sprintf("%040d", runID)
	if err := UpsertPullRequestHead(ctx, pool, nil, crossingHead(deliveryRepo, number, from, deployed, formerHeadsAt(0))); err != nil {
		t.Fatalf("seed the head: %v", err)
	}
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, runID, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
	passAt := base.Add(2 * time.Hour)
	group := mergebot.Group{
		Repo: deliveryRepo, ID: uuid.New(), PassAt: passAt, Judgement: storetest.Judgement(t, pool, passAt), BaseSHA: formerH2,
		Mode:    mergebot.ModeStage,
		LeftOut: []mergebot.LeftOut{{Number: number, Head: deployed, Reason: mergebot.LeftOutFromFork}},
	}

	hold := &statementHold{}
	recorderPool, recorderPID := crossingPool(t, pool, hold, endsTheCycle)
	moverPool, moverPID := crossingPool(t, pool, nil, leavesTheCycle)
	botPool, botPID := crossingPool(t, pool, nil, leavesTheCycle)
	reached, release := hold.arm(statementWith("public.owner_lock("))
	defer release()
	recorded, moved, grouped := make(chan error, 1), make(chan error, 1), make(chan error, 1)
	go func() {
		n, err := RecordProductionDeploys(ctx, recorderPool, events.NewBroker(), settings)
		if err == nil && n != 1 {
			err = fmt.Errorf("recorded %d deploys, want 1", n)
		}
		recorded <- err
	}()
	testwait.UntilBeforeAnswer(t, "the deploy recorder to reach its projects' owner lock", "the deploy recorder", recorded, func() (uint32, bool) {
		select {
		case pid := <-reached:
			return pid, true
		default:
			return 0, false
		}
	})

	database := &store.Store{Pool: pool}
	go func() {
		moved <- UpsertPullRequestHead(ctx, moverPool, events.NewBroker(), crossingHead(deliveryRepo, number, to, deployed, formerHeadsAt(20)))
	}()
	moveErr, moveEnded := storetest.WaitForQueuedBehindBackend(t, database, recorderPID, moverPID, moved)
	go func() {
		stored, err := mergebotstore.New(botPool).RecordGroup(ctx, group)
		if err == nil && !stored {
			err = errors.New("the group was not recorded")
		}
		grouped <- err
	}()
	groupErr, groupEnded := storetest.WaitForQueuedBehindBackend(t, database, moverPID, botPID, grouped)
	t.Logf("the head's issue move queued behind the deploy recorder: %t; the merge bot's group queued behind the move: %t", !moveEnded, !groupEnded)

	release()
	recordErr := testwait.Receive(t, "the deploy recorder to end", recorded)
	if !moveEnded {
		moveErr = testwait.Receive(t, "the head's issue move to end", moved)
	}
	if !groupEnded {
		groupErr = testwait.Receive(t, "the merge bot's group to end", grouped)
	}
	requireNotDeadlocked(t, "the deploy recorder", recordErr)
	requireNotDeadlocked(t, "the head's issue move", moveErr)
	requireNotDeadlocked(t, "the merge bot's group", groupErr)
	if recordErr != nil || moveErr != nil || groupErr != nil {
		t.FailNow()
	}

	var credited string
	var deploys, written, groups, departures int
	var deployReached bool
	if err := pool.QueryRow(ctx, `select
			(select issue_key from pull_request_heads where repo = $1 and number = $2),
			(select count(*) from deploys where source = 'delivery_run' and run_id = $3),
			(select count(*) from events where project_key = $4 and type = $5),
			(select count(*) from events where project_key = $4 and type = $6),
			(select count(*) from merge_bot_staging_left where repo = $1 and number = $2),
			(select coalesce('GDGT' = any(target_project_keys), false) from deploys where source = 'delivery_run' and run_id = $3)`,
		deliveryRepo, number, runID, deliveryProject, DeployWrittenEventType, mergebotstore.GroupRecordedEventType).
		Scan(&credited, &deploys, &written, &groups, &departures, &deployReached); err != nil {
		t.Fatalf("read what the crossing committed: %v", err)
	}
	if credited != to || !deployReached {
		t.Errorf("the head is credited to %q and its deploy carries the new project %t, want %s and true", credited, deployReached, to)
	}
	if deploys != 1 || written != 1 {
		t.Errorf("the recorder left %d deploys and %d %s events, want 1 of each", deploys, written, DeployWrittenEventType)
	}
	if groups != 1 || departures != 1 {
		t.Errorf("the merge bot left %d group events and %d departures, want 1 of each", groups, departures)
	}
}

func TestADeployRecorderStoresTheRunAsItStandsOnceItHoldsItsProject(t *testing.T) {
	t.Parallel()
	pool, _ := deliveryTestPool(t)
	ctx := testwait.Context(t)
	seedDeliveryProject(t, ctx, pool)
	settings := seedDeliverySettings(t, ctx, pool)
	base := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	seedDeployRun(t, ctx, pool, 100, base, base.Add(time.Hour), DeliveryJobConclusionSuccess)
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the project's holder: %v", err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if err := store.LockOwner(ctx, holder, store.ProjectOwner(deliveryProject)); err != nil {
		t.Fatalf("hold the project's owner lock: %v", err)
	}
	one, pid := oneConnectionPool(t, pool)
	recorded := make(chan error, 1)
	go func() {
		n, err := RecordProductionDeploys(ctx, one, events.NewBroker(), settings)
		if err == nil && n != 1 {
			err = fmt.Errorf("recorded %d deploys, want 1", n)
		}
		recorded <- err
	}()
	if err, ended := storetest.WaitForQueuedBehind(t, holder, pid, recorded); ended {
		t.Fatalf("the deploy was recorded (%v) while its project's owner lock was held", err)
	}
	if _, err := pool.Exec(ctx, `update delivery_runs set head_sha = $1 where run_id = 100`, formerH3); err != nil {
		t.Fatalf("change the run behind the recorder: %v", err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("release the project's owner lock: %v", err)
	}
	if err := testwait.Receive(t, "the deploy to be recorded", recorded); err != nil {
		t.Fatalf("record the deploy: %v", err)
	}
	var commit string
	if err := pool.QueryRow(ctx, `select commit_sha from deploys where source = 'delivery_run' and run_id = 100`).Scan(&commit); err != nil || commit != formerH3 {
		t.Errorf("the deploy is at %.4s (%v), want the run's newer %.4s", commit, err, formerH3)
	}
}

func TestAFinalHeadAndAnOwnerWriterKeepTheirLockOrder(t *testing.T) {
	for _, row := range []struct {
		name, state    string
		notices, cited bool
	}{
		{name: "closed", state: "closed"},
		{name: "merged", state: "merged"},
		{name: "protected_merge_notice", state: "merged", notices: true},
		{name: "closed_cited_link", state: "closed", cited: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			pool, ctx := deliveryTestPool(t)
			seedDefaultBranch(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, 97)
			dependent := seedHeadIssue(t, ctx, pool, 98)
			const number = 197
			open := attributedHeadRow(number, &issue, sourceBranch)
			if err := UpsertPullRequestHead(ctx, pool, nil, open); err != nil {
				t.Fatal(err)
			}
			final := open
			final.State = row.state
			if row.state == "merged" {
				final.MergeCommitSHA = finalizedMerge
			}
			url := open.URL
			if row.cited {
				url = "https://github.com/acme/widgets/issues/797"
				final.itemEvidence = &itemHeadEvidence{
					check:       headAttributionCheck{facts: attributionFacts{Repo: deliveryRepo}},
					inputs:      AttributionInputs{CitedIssues: []string{url}, HeadRepo: new(deliveryRepo)},
					commitsRead: true, whole: true,
				}
			}
			owner := issue
			if row.notices {
				owner = dependent
				if _, err := pool.Exec(ctx, `insert into issue_links (issue_key, target_key, kind)
					values ($1, $2, 'blocked_by')`, dependent, issue); err != nil {
					t.Fatal(err)
				}
			}
			hold := &statementHold{}
			writer, writerPID := crossingPool(t, pool, hold, endsTheCycle)
			reached, release := hold.arm(statementWith("public.owner_lock("))
			defer release()
			done := make(chan error, 1)
			go func() { done <- UpsertPullRequestHead(ctx, writer, events.NewBroker(), final) }()
			testwait.UntilBeforeAnswer(t, "the final head to request an event owner", "the final head", done, func() (bool, bool) {
				select {
				case <-reached:
					return true, true
				default:
					return false, false
				}
			})
			locked := rowLockedByAnother(t, ctx, pool,
				`select 1 from pull_request_heads where repo = $1 and number = $2`, deliveryRepo, number)
			other, otherPID := crossingPool(t, pool, nil, leavesTheCycle)
			linked := make(chan error, 1)
			go func() { linked <- writeIssueLinkInPatchOrder(ctx, other, owner, url) }()
			linkErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: pool}, writerPID, otherPID, linked)
			t.Logf("link writer queued behind final head: %t; head row already locked: %t", !ended, locked)
			release()
			headErr := testwait.Receive(t, "the finalized head", done)
			if !ended {
				linkErr = testwait.Receive(t, "the issue link writer", linked)
			}
			requireNotDeadlocked(t, "the issue link writer", linkErr)
			requireNotDeadlocked(t, "the final head", headErr)
			if locked {
				t.Error("the final head requested an event owner after locking its head row")
			}
			if headErr == nil {
				found := finalizedPayloads(t, ctx, pool, issue)
				if len(found) != 1 || found[0].State != row.state {
					t.Errorf("finalized events = %+v, want one %s", found, row.state)
				}
				if row.notices {
					var notices int
					if err := pool.QueryRow(ctx, `select count(*) from events where issue_key = $1 and type = $2`,
						dependent, model.IssueEligibilityChangedEventType).Scan(&notices); err != nil || notices != 1 {
						t.Errorf("eligibility notices = %d (%v), want one", notices, err)
					}
				}
			}
		})
	}
}

func TestABareHeadAndItsGitSpellingLockTheirRowsBeforeTheirCommits(t *testing.T) {
	t.Parallel()
	r := newItemProtectionRig(t)
	const number = 933
	for _, repo := range []string{gadgetsRepo, gadgetsRepo + ".git"} {
		head := crossingHead(repo, number, r.own, formerH0, formerHeadsAt(0))
		if err := UpsertPullRequestHead(r.ctx, r.pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	r.settle(t)
	push := func(repo string) crossingWriter {
		return crossingWriter{repo, func(ctx context.Context, pool *store.Pool) error {
			head := crossingHead(repo, number, r.own, formerH1, formerHeadsAt(20))
			head.Before, head.FromEvent = formerH0, true
			return UpsertPullRequestHead(ctx, pool, nil, head)
		}}
	}
	crossBehindALock(t, r.pool, fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, %s)`, store.ValueLockNamespace,
		store.ValueLockKey("pull_request_item_heads", "'"+formerH1+"'")), push(gadgetsRepo), push(gadgetsRepo+".git"))
	r.settle(t)
	var heads int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from pull_request_heads where number = $1 and head_sha = $2`, number, formerH1).Scan(&heads); err != nil || heads != 2 {
		t.Errorf("pushed heads = %d (%v), want both spellings", heads, err)
	}
}

type finalOwnerGrowth struct {
	t             *testing.T
	pool          *store.Pool
	issue, at     string
	added, limit  int
	observed      int
	firstObserved func()
}

func (g *finalOwnerGrowth) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	g.grow(ctx, data.SQL)
	return ctx
}

func (*finalOwnerGrowth) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (g *finalOwnerGrowth) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	for _, query := range data.Batch.QueuedQueries {
		g.grow(ctx, query.SQL)
	}
	return ctx
}

func (*finalOwnerGrowth) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*finalOwnerGrowth) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

func (g *finalOwnerGrowth) grow(ctx context.Context, sql string) {
	if sql == storedSpelling {
		g.observed++
		if g.observed == 1 && g.firstObserved != nil {
			g.firstObserved()
		}
	}
	if !strings.Contains(sql, cmp.Or(g.at, "public.owner_lock(")) || g.added >= g.limit {
		return
	}
	dependent := seedHeadIssue(g.t, ctx, g.pool, 980+g.added)
	g.added++
	if _, err := g.pool.Exec(ctx, `insert into issue_links (issue_key, target_key, kind)
		values ($1, $2, 'blocked_by')`, dependent, g.issue); err != nil {
		g.t.Fatal(err)
	}
}

func TestAFinalHeadRestartsWithNewOwnersAndStopsAtItsBound(t *testing.T) {
	t.Parallel()
	for _, growing := range []bool{false, true} {
		t.Run(fmt.Sprintf("owners_keep_growing_%t", growing), func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDefaultBranch(t, ctx, pool)
			issue := seedHeadIssue(t, ctx, pool, 979)
			head := attributedHeadRow(979, &issue, sourceBranch)
			if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
				t.Fatal(err)
			}
			head.State, head.MergeCommitSHA = "merged", finalizedMerge
			limit := 1
			if growing {
				limit = 3
			}
			growth := &finalOwnerGrowth{t: t, pool: pool, issue: issue, limit: limit}
			traced := storetest.Traced(t, pool, growth, nil)
			err := UpsertPullRequestHead(ctx, traced, events.NewBroker(), head)
			if growing {
				if !errors.Is(err, ErrHeadNotStored) || !strings.Contains(err.Error(), "3 attempts") {
					t.Fatalf("a changing owner set answered %v, want an unwritten head after three attempts", err)
				}
				if got := readHead(t, ctx, pool, head.Repo, head.Number); got.State != "open" {
					t.Errorf("the refused attempts left state %q, want open", got.State)
				}
			} else if err != nil {
				t.Fatal(err)
			}
			if growth.added != limit {
				t.Errorf("the write made %d attempts with a new owner, want %d", growth.added, limit)
			}
			want := 1
			if growing {
				want = 0
			}
			if got := finalizedPayloads(t, ctx, pool, issue); len(got) != want {
				t.Errorf("the attempts appended %d finalized events, want %d", len(got), want)
			}
		})
	}
}

func TestASettledClosedHeadNeedsNoOwnerLockOrExtraStatement(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	issue := seedHeadIssue(t, ctx, pool, 978)
	head := attributedHeadRow(978, &issue, sourceBranch)
	head.State = "closed"
	broker := events.NewBroker()
	if err := UpsertPullRequestHead(ctx, pool, broker, head); err != nil {
		t.Fatal(err)
	}
	recorder := &storetest.StatementRecorder{}
	traced := storetest.Traced(t, pool, recorder, nil)
	if err := UpsertPullRequestHead(ctx, traced, broker, head); err != nil {
		t.Fatal(err)
	}
	for _, sql := range recorder.Statements() {
		if strings.Contains(sql, "public.owner_lock(") || strings.Contains(sql, "h(repo, number, issue_key") {
			t.Errorf("the settled head took an owner lock or predicted an event: %s", sql)
		}
	}
	t.Logf("settled closed head statements: %d", len(recorder.Statements()))
	if got := finalizedPayloads(t, ctx, pool, issue); len(got) != 1 {
		t.Errorf("the repeat left %d finalized events, want one", len(got))
	}
}

func TestAStoredFinalizationAndACitedLinkWriterDoNotDeadlock(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	claimMarkExec(t, m.pool, `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/gadgets', 'main', 'base', '{}', now()) on conflict (repo) do update set default_branch = 'main'`)
	const number = 2391
	const cited = "https://github.com/acme/gadgets/issues/8391"
	pull := &firstSourcePull{title: "Work", body: "Dispatch: " + m.issues.bystander, branch: "topic", commits: []string{"Work"}}
	m.merge(number, pull)
	m.link(m.issues.own, firstSourceURL(number))
	dependent := seedGadgetsIssue(t, m.ctx, m.pool, 8392)
	claimMarkExec(t, m.pool, `insert into issue_links (issue_key, target_key, kind) values ($1, $2, 'blocked_by')`,
		dependent, m.issues.own)
	claimMarkExec(t, m.pool, `update delivery_pull_requests
		set attribution_cited_issues = array[$2::text], attribution_checked_at = null where number = $1`, number, cited)
	hold := &statementHold{}
	writer, writerPID := crossingPool(t, m.pool, hold, endsTheCycle)
	requests := 0
	reached, release := hold.arm(func(sql string, _ []any) bool {
		if !strings.Contains(sql, "public.owner_lock(") {
			return false
		}
		requests++
		return requests == 2
	})
	defer release()
	done := make(chan error, 1)
	go func() {
		_, err := NewAttributor().AttributePullRequests(m.ctx, writer, m.broker, AttributionResolveBatch)
		done <- err
	}()
	early := testwait.UntilBeforeAnswer(t, "the stored pass's second owner request or its end", "the stored pass", done,
		func() (bool, bool) {
			select {
			case <-reached:
				return false, true
			default:
			}
			select {
			case err := <-done:
				done <- err
				return true, true
			default:
				return false, false
			}
		})
	if early {
		if err := testwait.Receive(t, "the stored pass", done); err != nil {
			t.Fatal(err)
		}
	} else {
		other, otherPID := crossingPool(t, m.pool, nil, leavesTheCycle)
		linked := make(chan error, 1)
		go func() { linked <- writeIssueLinkInPatchOrder(m.ctx, other, dependent, cited) }()
		linkErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: m.pool}, writerPID, otherPID, linked)
		release()
		requireNotDeadlocked(t, "the stored finalization", testwait.Receive(t, "the stored pass", done))
		if !ended {
			linkErr = testwait.Receive(t, "the cited link writer", linked)
		}
		requireNotDeadlocked(t, "the cited link writer", linkErr)
	}
	m.credited(number, "the stored finalization", m.issues.own)
}

func TestAnObservedFinalHeadAndACitedLinkWriterDoNotDeadlock(t *testing.T) {
	t.Parallel()
	m := newEveryMove(t)
	const number = 2393
	const cited = "https://github.com/acme/gadgets/issues/8393"
	m.link(m.issues.own, firstSourceURL(number))
	head := crossingHead(gadgetsRepo, number, m.issues.own, firstSourceHead(number), formerHeadsAt(0))
	if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
		t.Fatal(err)
	}
	pull := &firstSourcePull{title: "Work", body: "Dispatch: " + m.issues.own + "\nFixes " + cited,
		branch: head.HeadRef, commits: []string{"Work"}, merged: true}
	serveFirstSourcePull(t, m.fake, number, pull)
	hold := &statementHold{}
	writer, writerPID := crossingPool(t, m.pool, hold, endsTheCycle)
	reached, release := hold.arm(statementWith("public.owner_lock("))
	defer release()
	done := make(chan error, 1)
	go func() {
		r := NewReconcile(writer, m.fake.newTestClient(), m.broker, NewAttributor())
		r.readsEveryWord = true
		done <- r.readObservedItemClaims(m.ctx, PullRequestKey{Repo: gadgetsRepo, Number: number},
			time.Now(), newCallBudget(attributionBackfillCalls))
	}()
	testwait.Receive(t, "the observed head's first owner acquisition", reached)
	if rowLockedByAnother(t, m.ctx, m.pool, `select 1 from pull_request_heads where repo=$1 and number=$2`, gadgetsRepo, number) {
		t.Error("the observed head locked its row before its event owners")
	}
	other, otherPID := crossingPool(t, m.pool, nil, leavesTheCycle)
	linked := make(chan error, 1)
	go func() { linked <- writeIssueLinkInPatchOrder(m.ctx, other, m.issues.own, cited) }()
	linkErr, ended := storetest.WaitForQueuedBehindBackend(t, &store.Store{Pool: m.pool}, writerPID, otherPID, linked)
	release()
	requireNotDeadlocked(t, "the observed finalization", testwait.Receive(t, "the observed head", done))
	if !ended {
		linkErr = testwait.Receive(t, "the observed head's cited link writer", linked)
	}
	requireNotDeadlocked(t, "the observed head's cited link writer", linkErr)
	if got := finalizedPayloads(t, m.ctx, m.pool, m.issues.own); len(got) != 1 || got[0].State != "merged" {
		t.Errorf("the observed final head appended %+v, want one merged event", got)
	}
}
