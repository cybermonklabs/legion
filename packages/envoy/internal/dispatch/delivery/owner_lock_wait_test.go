package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func issueWindowEvents(t *testing.T, pool *store.Pool) map[string]int {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(issue_key, ''), coalesce(artifact_id::text, ''), coalesce(project_key, ''), type, actor, payload, notify from events`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	found := map[string]int{}
	for rows.Next() {
		var issue, artifact, project, kind string
		var actor, payload []byte
		var notify bool
		if err := rows.Scan(&issue, &artifact, &project, &kind, &actor, &payload, &notify); err != nil {
			t.Fatal(err)
		}
		found[issueWindowEventKey(t, issue, artifact, project, kind, actor, payload, notify)]++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return found
}

func issueWindowEventKey(t *testing.T, issue, artifact, project, kind string, actor, payload []byte, notify bool) string {
	t.Helper()
	canonical := func(raw []byte) string {
		var value any
		if err := json.Unmarshal(raw, &value); err != nil {
			t.Fatal(err)
		}
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatal(err)
		}
		return string(encoded)
	}
	return fmt.Sprintf("%s|%s|%s|%s|%s|%s|%t", issue, artifact, project, kind, canonical(actor), canonical(payload), notify)
}

func requireIssueWindowEvents(t *testing.T, pool *store.Pool, before map[string]int, added ...model.Event) {
	t.Helper()
	want := maps.Clone(before)
	for _, event := range added {
		actor, err := json.Marshal(event.Actor)
		if err != nil {
			t.Fatal(err)
		}
		payload, err := json.Marshal(event.Payload)
		if err != nil {
			t.Fatal(err)
		}
		want[issueWindowEventKey(t, creditedTo(event.IssueKey), creditedTo(event.ArtifactID), creditedTo(event.ProjectKey), event.Type, actor, payload, events.NewBroker().Notify(event))]++
	}
	if got := issueWindowEvents(t, pool); !maps.Equal(got, want) {
		t.Fatalf("event multiset = %v, want %v", got, want)
	}
}

func requireIssueWindowWithoutXID(t *testing.T, pool *store.Pool, holder pgx.Tx, pid uint32, done <-chan error) {
	t.Helper()
	if err, early := storetest.WaitForQueuedBehind(t, holder, pid, done); early {
		t.Fatalf("backend %d answered before waiting for the sole owner holder: %v", pid, err)
	}
	var holders int
	if err := holder.QueryRow(t.Context(), `select count(*) from pg_locks where pid = pg_backend_pid() and locktype = 'advisory' and granted`+advisorystore.WithoutRequestKeyHolder).Scan(&holders); err != nil || holders != 1 {
		t.Fatalf("the holder has %d granted advisory locks, %v; want exactly the target owner", holders, err)
	}
	var xid *string
	var sameDatabase bool
	if err := pool.QueryRow(t.Context(), `select datname = current_database(), backend_xid::text from pg_stat_activity where pid = $1`, pid).Scan(&sameDatabase, &xid); err != nil || !sameDatabase {
		t.Fatalf("identify backend %d in current_database: same database %v, %v", pid, sameDatabase, err)
	}
	holds, err := storetest.HoldsTransactionID(t.Context(), &store.Store{Pool: pool}, pid)
	if err != nil {
		t.Fatal(err)
	}
	if holds || xid != nil {
		t.Fatalf("backend %d waits on the owner with a permanent transactionid lock %v and backend_xid %v; want neither", pid, holds, xid)
	}
}

func runIssueOwnerWindow(t *testing.T, pool *store.Pool, issue string, call func(*store.Pool) error) {
	t.Helper()
	holder := holdIssueOwnerLock(t, t.Context(), pool, issue)
	writer, pid := oneConnectionPool(t, pool)
	done := make(chan error, 1)
	go func() { done <- call(writer) }()
	requireIssueWindowWithoutXID(t, pool, holder, pid, done)
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the owner-first writer", done); err != nil {
		t.Fatal(err)
	}
}

func TestPullRequestHeadWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, wrapper := range []string{"upsert", "stored commit pulls", "refresh", "envelope"} {
		for _, held := range []string{"previous", "new"} {
			t.Run(wrapper+"/"+held, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				left, reached := seedHeadIssue(t, ctx, pool, 70), seedHeadIssue(t, ctx, pool, 71)
				const number = 2701
				head := attributedHeadRow(number, &left, sourceTitleBody)
				if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
					t.Fatal(err)
				}
				head.IssueKey, head.HeadRef, head.AttributionSource = &reached, "legion/"+reached, string(sourceBranch)
				head.AttributionReason = "the head branch " + head.HeadRef
				broker := events.NewBroker()
				fake := newFakeGitHub(t)
				fake.handle("GET /repos/acme/widgets/pulls/2701", func(w http.ResponseWriter, _ *http.Request) {
					mustEncode(t, w, map[string]any{
						"number": number, "title": head.Title, "body": "", "html_url": head.URL, "state": "open",
						"head": map[string]any{"sha": head.HeadSHA, "ref": head.HeadRef, "repo": map[string]any{"full_name": head.Repo}},
						"base": map[string]any{"ref": head.BaseRef, "repo": map[string]any{"full_name": head.Repo}},
					})
				})
				owner := left
				if held == "new" {
					owner = reached
				}
				before := issueWindowEvents(t, pool)
				runIssueOwnerWindow(t, pool, owner, func(writer *store.Pool) error {
					switch wrapper {
					case "stored commit pulls":
						_, err := StoreCommitPulls(ctx, writer, broker, CommitPulls{Heads: []PullRequestHead{head}})
						return err
					case "refresh":
						return NewAttributor().RefreshPullRequestHead(ctx, writer, fake.newTestClient(), broker, nil, head.Repo, number, time.Now())
					case "envelope":
						in := newIntake(tuningFor(t), nil, writer, nil, fake.newTestClient(), broker, nil, NewAttributor())
						_, err := in.recordPullRequestHead(withDeliveryID(ctx, "owner-window-envelope"), map[string]string{
							"repo": head.Repo, "head_repo": head.Repo, "url": head.URL, "title": head.Title,
							"state": head.State, "head_sha": head.HeadSHA, "head_ref": head.HeadRef, "base_ref": head.BaseRef,
						}, number)
						return err
					default:
						return UpsertPullRequestHead(withDeliveryID(ctx, "owner-window-head"), writer, broker, head)
					}
				})
				if got := readHead(t, ctx, pool, head.Repo, number); creditedTo(got.IssueKey) != reached {
					t.Fatalf("head issue = %q, want %q", creditedTo(got.IssueKey), reached)
				}
				requireIssueWindowEvents(t, pool, before, attributionMoveEvents(head.Repo, number, head.URL, &left, &reached, head.AttributionSource, head.AttributionReason)...)
			})
		}
	}
}

func TestDroppedHeadWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, wrapper := range []string{"spelling", "parent row", "parent pass"} {
		for _, held := range []string{"previous", "new"} {
			t.Run(wrapper+"/"+held, func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				left, reached := seedHeadIssue(t, ctx, pool, 70), seedHeadIssue(t, ctx, pool, 71)
				const number = 2702
				dropped, survivor := forkRepo, parentRepo
				if wrapper == "spelling" {
					dropped, survivor = "acme/widgets", "Acme/Widgets"
				}
				for _, repo := range []string{dropped, survivor} {
					if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, attribution_source)
						values ($1, $2, $3, 'legion/work', 'main', 'open', 'none')`, repo, number, firstSourceHead(number)); err != nil {
						t.Fatal(err)
					}
				}
				if wrapper == "spelling" {
					if err := pool.QueryRow(ctx, `select repo from pull_request_heads where lower(repo) = 'acme/widgets' and number = $1 order by repo limit 1`, number).Scan(&survivor); err != nil {
						t.Fatal(err)
					}
					if survivor == dropped {
						dropped = "Acme/Widgets"
					}
				}
				url := fmt.Sprintf("https://github.com/%s/pull/%d", survivor, number)
				for _, row := range []struct{ repo, issue string }{{dropped, left}, {survivor, reached}} {
					if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3, attribution_source = 'branch', url = $4 where repo = $1 and number = $2`,
						row.repo, number, row.issue, url); err != nil {
						t.Fatal(err)
					}
				}
				broker := events.NewBroker()
				owner := left
				if held == "new" {
					owner = reached
				}
				before := issueWindowEvents(t, pool)
				runIssueOwnerWindow(t, pool, owner, func(writer *store.Pool) error {
					if wrapper == "spelling" {
						head := attributedHeadRow(number, &reached, sourceBranch)
						head.Repo, head.URL = dropped, url
						return UpsertPullRequestHead(ctx, writer, broker, head)
					}
					fake := newFakeGitHub(t)
					fake.answerInstallation(parentRepo, http.StatusNotFound)
					serveForkOf(t, fake, forkRepo, parentRepo)
					fake.handle("GET /repos/upstream/widgets/pulls/2702", func(w http.ResponseWriter, _ *http.Request) {
						mustEncode(t, w, parentPullJSON(number, "the work", "legion/work", firstSourceHead(number), "open"))
					})
					r := NewReconcile(writer, fake.newTestClient(), broker, NewAttributor())
					if wrapper == "parent pass" {
						_, err := r.moveParentPullRequests(ctx)
						return err
					}
					moved, err := r.moveParentRow(ctx, parentRowCandidate{repo: dropped, number: number, urlRepo: survivor})
					if err == nil && !moved {
						return fmt.Errorf("parent row did not move")
					}
					return err
				})
				if got := headRepos(t, ctx, pool, number); !slices.Equal(got, []string{survivor}) {
					t.Fatalf("head repositories = %v, want only %s", got, survivor)
				}
				reason := "the head row stored as " + dropped + " was dropped for the one stored as " + survivor
				requireIssueWindowEvents(t, pool, before, attributionMoveEvents(survivor, number, url, &left, &reached, string(sourceBranch), reason)...)
			})
		}
	}
}

func seedStoredIssueWindow(t *testing.T, headed bool) (*everyMove, int, firstSourcePull) {
	t.Helper()
	m := newEveryMove(t)
	const number = 2703
	return m, number, storeMergedStoredMove(t, m, number, headed)
}

func TestStoredAttributionWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, headed := range []bool{false, true} {
		for _, held := range []string{"previous", "new"} {
			t.Run(fmt.Sprintf("headed=%t/%s", headed, held), func(t *testing.T) {
				t.Parallel()
				m, number, pull := seedStoredIssueWindow(t, headed)
				owner := m.issues.bystander
				if held == "new" {
					owner = m.issues.own
				}
				before := issueWindowEvents(t, m.pool)
				runIssueOwnerWindow(t, m.pool, owner, func(writer *store.Pool) error {
					_, err := NewAttributor().AttributePullRequests(m.ctx, writer, m.broker, AttributionResolveBatch)
					return err
				})
				if got := storedIssueKey(t, m.ctx, m.pool, gadgetsRepo, number); got != m.issues.own {
					t.Fatalf("stored attribution = %s, want %s", got, m.issues.own)
				}
				reason := "the head branch names " + m.issues.own
				if headed {
					reason = "the head branch " + pull.branch
				}
				requireIssueWindowEvents(t, m.pool, before, attributionMoveEvents(gadgetsRepo, number, firstSourceURL(number), &m.issues.bystander, &m.issues.own,
					string(sourceBranch), reason)...)
			})
		}
	}
}

func deployIssueWindowEvent(issue string, deploy displaymodel.Deploy) model.Event {
	return model.Event{IssueKey: &issue, Type: "deploy.recorded", Actor: deploy.RecordedBy, Payload: struct {
		Repo       string    `json:"repo"`
		Program    string    `json:"program"`
		Commit     string    `json:"commit"`
		DeployedAt time.Time `json:"deployed_at"`
		Source     string    `json:"source"`
	}{deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.Source}}
}

func TestDeployFanOutWaitsForEveryIssueOwnerWithoutXID(t *testing.T) {
	t.Parallel()
	for _, wrapper := range []string{"batch", "all"} {
		for _, held := range []int{0, 1} {
			t.Run(fmt.Sprintf("%s/owner=%d", wrapper, held), func(t *testing.T) {
				t.Parallel()
				pool, ctx := deliveryTestPool(t)
				issues := []string{seedLiveCheck(t, ctx, pool, 2704, ""), seedLiveCheck(t, ctx, pool, 2705, "renderer")}
				if _, err := pool.Exec(ctx, `update issues set repo = 'acme/widgets' where key = $1`, issues[1]); err != nil {
					t.Fatal(err)
				}
				deploy, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
				if err != nil {
					t.Fatal(err)
				}
				before := issueWindowEvents(t, pool)
				runIssueOwnerWindow(t, pool, issues[held], func(writer *store.Pool) error {
					if wrapper == "all" {
						_, err := FanOutDeploys(ctx, writer, events.NewBroker())
						return err
					}
					_, _, err := fanOutBatch(ctx, writer, events.NewBroker())
					return err
				})
				requireIssueWindowEvents(t, pool, before, deployIssueWindowEvent(issues[0], deploy), deployIssueWindowEvent(issues[1], deploy))
				var finished bool
				if err := pool.QueryRow(ctx, `select fanned_out_at is not null and fan_out_cursor is null from deploys where id = $1`, deploy.ID).Scan(&finished); err != nil || !finished {
					t.Fatalf("fanout finished = %v, %v", finished, err)
				}
			})
		}
	}
}

type issueCapturePause struct {
	fragment string
	once     sync.Once
	paused   chan struct{}
	release  chan struct{}
}

type issueCapturePauseKey struct{}

func (p *issueCapturePause) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, p.fragment) {
		return context.WithValue(ctx, issueCapturePauseKey{}, true)
	}
	return ctx
}

func (p *issueCapturePause) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	if ctx.Value(issueCapturePauseKey{}) != nil {
		p.once.Do(func() {
			close(p.paused)
			<-p.release
		})
	}
}

func TestPullRequestHeadRevalidatesItsOwnersAfterWaiting(t *testing.T) {
	t.Parallel()
	for _, headed := range []bool{false, true} {
		t.Run(fmt.Sprintf("headed=%t", headed), func(t *testing.T) {
			t.Parallel()
			m, number, pull := seedStoredIssueWindow(t, headed)
			third := seedGadgetsIssue(t, m.ctx, m.pool, 2707)
			head := attributedHeadRow(number, &m.issues.own, sourceBranch)
			head.Repo, head.URL, head.State, head.HeadRef = gadgetsRepo, firstSourceURL(number), "merged", pull.branch
			head.AttributionReason = "the head branch " + pull.branch
			before := issueWindowEvents(t, m.pool)
			holder := holdIssueOwnerLock(t, m.ctx, m.pool, m.issues.own)
			uncaptured := holdIssueOwnerLock(t, m.ctx, m.pool, third)
			one, _ := oneConnectionPool(t, m.pool)
			recorder := &storetest.StatementRecorder{}
			writer := storetest.Traced(t, one, recorder, nil)
			var pid uint32
			if err := writer.QueryRow(m.ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			firstStatement := len(recorder.Statements())
			ctx, cancel := context.WithCancel(withDeliveryID(m.ctx, "owner-revalidation-head"))
			done, finished := make(chan error, 1), make(chan struct{})
			go func() {
				defer close(finished)
				done <- UpsertPullRequestHead(ctx, writer, m.broker, head)
			}()
			t.Cleanup(func() {
				cancel()
				testwait.Receive(t, "the canceled direct head writer", finished)
			})
			requireIssueWindowWithoutXID(t, m.pool, holder, pid, done)
			table := "delivery_pull_requests"
			if headed {
				table = "pull_request_heads"
			}
			if _, err := m.pool.Exec(m.ctx, `update `+table+` set issue_key = $3
				where repo = $1 and number = $2`, gadgetsRepo, number, third); err != nil {
				t.Fatal(err)
			}
			storedState := func() string {
				t.Helper()
				var state string
				if err := m.pool.QueryRow(m.ctx, `
					select jsonb_build_object(
						'head', (select to_jsonb(h) from pull_request_heads h where repo = $1 and number = $2),
						'stored', (select to_jsonb(pr) from delivery_pull_requests pr where repo = $1 and number = $2)
					)::text`, gadgetsRepo, number).Scan(&state); err != nil {
					t.Fatal(err)
				}
				return state
			}
			competingState := storedState()
			if err := holder.Commit(m.ctx); err != nil {
				t.Fatal(err)
			}
			err, answered := storetest.WaitForQueuedBehind(t, uncaptured, pid, done)
			if !answered {
				t.Fatal("the direct head writer waited on an uncaptured issue owner instead of refusing its changed capture")
			}
			if !errors.Is(err, ErrHeadNotStored) || !errors.Is(err, errEventOwnerChanged) {
				t.Fatalf("the overtaken direct head write = %v, want ErrHeadNotStored wrapping errEventOwnerChanged", err)
			}
			for _, sql := range recorder.Statements()[firstStatement:] {
				if strings.Contains(strings.ToLower(sql), "insert into applied_deliveries") {
					t.Fatalf("the overtaken direct head writer claimed an effect before refusing its changed capture: %s", sql)
				}
			}
			if got := storedState(); got != competingState {
				t.Fatalf("the refused direct head write changed stored state: before=%s after=%s", competingState, got)
			}
			if got := appliedEffects(t, m.ctx, m.pool, "owner-revalidation-head"); len(got) != 0 {
				t.Fatalf("the refused direct head write kept effects: %v", got)
			}
			requireIssueWindowEvents(t, m.pool, before)
			var outside bool
			if err := writer.QueryRow(m.ctx, `select pg_current_xact_id_if_assigned() is null`).Scan(&outside); err != nil || !outside {
				t.Fatalf("the refused direct head writer left its transaction: %t, %v", outside, err)
			}
			if err := uncaptured.Commit(m.ctx); err != nil {
				t.Fatal(err)
			}
			if err := UpsertPullRequestHead(ctx, writer, m.broker, head); err != nil {
				t.Fatalf("the next direct head write: %v", err)
			}
			if got := readHead(t, m.ctx, m.pool, gadgetsRepo, number); creditedTo(got.IssueKey) != m.issues.own || got.HeadSHA != head.HeadSHA {
				t.Fatalf("the next direct head write stored %+v, want issue %s and head %s", got, m.issues.own, head.HeadSHA)
			}
			if got := storedIssueKey(t, m.ctx, m.pool, gadgetsRepo, number); got != m.issues.own {
				t.Fatalf("the next direct head write credits the stored pull request to %s, want %s", got, m.issues.own)
			}
			requireIssueWindowEvents(t, m.pool, before, headMoveWindowEvents(head, third)...)
			wantEffects := map[string]int{effectPullRequestHead: 1, effectAttribution: 1}
			if got := appliedEffects(t, m.ctx, m.pool, "owner-revalidation-head"); !maps.Equal(got, wantEffects) {
				t.Fatalf("the next direct head write kept effects %v, want %v", got, wantEffects)
			}
			if err := UpsertPullRequestHead(ctx, writer, m.broker, head); err != nil {
				t.Fatalf("the repeated direct head write: %v", err)
			}
			requireIssueWindowEvents(t, m.pool, before, headMoveWindowEvents(head, third)...)
		})
	}
}

func TestParentHeadDropRevalidatesItsOwnersAfterWaiting(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	left, reached, third := seedHeadIssue(t, ctx, pool, 70), seedHeadIssue(t, ctx, pool, 71), seedHeadIssue(t, ctx, pool, 72)
	const number = 2708
	storeParentDropRows(t, ctx, pool, number, left, reached)
	row := parentRowCandidate{repo: forkRepo, number: number, urlRepo: parentRepo}
	if err := pool.QueryRow(ctx, `select revision from pull_request_moves_owed where repo = $1 and number = $2`,
		forkRepo, number).Scan(&row.revision); err != nil {
		t.Fatal(err)
	}
	before := issueWindowEvents(t, pool)
	holder := holdIssueOwnerLock(t, ctx, pool, reached)
	uncaptured := holdIssueOwnerLock(t, ctx, pool, third)
	one, _ := oneConnectionPool(t, pool)
	recorder := &storetest.StatementRecorder{}
	writer := storetest.Traced(t, one, recorder, nil)
	var pid uint32
	if err := writer.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	reconcile := NewReconcile(writer, nil, events.NewBroker(), NewAttributor())
	callCtx, cancel := context.WithCancel(ctx)
	done, finished := make(chan error, 1), make(chan struct{})
	go func() {
		defer close(finished)
		moved, err := reconcile.moveParentRow(callCtx, row)
		if moved && err == nil {
			err = fmt.Errorf("the overtaken parent head drop reported a committed move")
		}
		done <- err
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the canceled parent head drop", finished)
	})
	requireIssueWindowWithoutXID(t, pool, holder, pid, done)
	if _, err := pool.Exec(ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`,
		forkRepo, number, third); err != nil {
		t.Fatal(err)
	}
	storedState := func() string {
		t.Helper()
		var state string
		if err := pool.QueryRow(ctx, `select jsonb_build_object(
			'heads', (select jsonb_agg(to_jsonb(h) order by repo) from pull_request_heads h where number = $1),
			'owed', (select to_jsonb(o) from pull_request_moves_owed o where repo = $2 and number = $1)
		)::text`, number, forkRepo).Scan(&state); err != nil {
			t.Fatal(err)
		}
		return state
	}
	competingState := storedState()
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	err, answered := storetest.WaitForQueuedBehind(t, uncaptured, pid, done)
	if !answered {
		t.Fatal("the parent head drop waited on an uncaptured issue owner instead of refusing its changed capture")
	}
	if !errors.Is(err, errEventOwnerChanged) {
		t.Fatalf("the overtaken parent head drop = %v, want errEventOwnerChanged", err)
	}
	for _, sql := range recorder.Statements() {
		if sql == settleMoveQuery {
			t.Fatal("the overtaken parent head drop settled its owed move before refusing its changed capture")
		}
	}
	if got := storedState(); got != competingState {
		t.Fatalf("the refused parent head drop changed stored state: before=%s after=%s", competingState, got)
	}
	requireIssueWindowEvents(t, pool, before)
	if err := uncaptured.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if moved, err := reconcile.moveParentRow(ctx, row); err != nil || !moved {
		t.Fatalf("the next parent head drop moved=%t error=%v, want a committed move", moved, err)
	}
	if got := headRepos(t, ctx, pool, number); !slices.Equal(got, []string{parentRepo}) {
		t.Fatalf("the next parent head drop kept repositories %v, want only %s", got, parentRepo)
	}
	var owed bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from pull_request_moves_owed where repo = $1 and number = $2)`,
		forkRepo, number).Scan(&owed); err != nil || owed {
		t.Fatalf("the committed parent head drop left its move owed=%t error=%v", owed, err)
	}
	url := fmt.Sprintf("https://github.com/%s/pull/%d", parentRepo, number)
	moved := attributionMoveEvents(parentRepo, number, url, &third, &reached, string(sourceBranch),
		"the head row stored as "+forkRepo+" was dropped for the one stored as "+parentRepo)
	requireIssueWindowEvents(t, pool, before, moved...)
	if again, err := reconcile.moveParentRow(ctx, row); err != nil || again {
		t.Fatalf("the repeated parent head drop moved=%t error=%v, want no move", again, err)
	}
	requireIssueWindowEvents(t, pool, before, moved...)
}

func TestAttributionRevalidatesItsOwnersAfterWaiting(t *testing.T) {
	t.Parallel()
	for _, headed := range []bool{false, true} {
		t.Run(fmt.Sprintf("headed=%t", headed), func(t *testing.T) {
			t.Parallel()
			m, number, _ := seedStoredIssueWindow(t, headed)
			third := seedGadgetsIssue(t, m.ctx, m.pool, 2706)
			before := issueWindowEvents(t, m.pool)
			holder := holdIssueOwnerLock(t, m.ctx, m.pool, m.issues.own)
			attributor := NewAttributor()
			pause := &pauseAfterQuery{sql: attributor.batchQuery, paused: make(chan struct{}), release: make(chan struct{})}
			release := sync.OnceFunc(func() { close(pause.release) })
			t.Cleanup(release)
			one, _ := oneConnectionPool(t, m.pool)
			writer := storetest.Traced(t, one, pause, nil)
			var pid uint32
			if err := writer.QueryRow(m.ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			done := make(chan error, 1)
			go func() {
				_, err := attributor.AttributePullRequests(m.ctx, writer, m.broker, AttributionResolveBatch)
				done <- err
			}()
			testwait.Receive(t, "the stored pass's captured attribution", pause.paused)
			if headed {
				if _, err := m.pool.Exec(m.ctx, `update pull_request_heads set issue_key = $3 where repo = $1 and number = $2`, gadgetsRepo, number, third); err != nil {
					t.Fatal(err)
				}
			} else if _, err := m.pool.Exec(m.ctx, `update delivery_pull_requests set issue_key = $3, updated_at = greatest(clock_timestamp(), updated_at + interval '1 microsecond') where repo = $1 and number = $2`, gadgetsRepo, number, third); err != nil {
				t.Fatal(err)
			}
			release()
			requireIssueWindowWithoutXID(t, m.pool, holder, pid, done)
			if err := holder.Commit(m.ctx); err != nil {
				t.Fatal(err)
			}
			if err := testwait.Receive(t, "the overtaken stored pass", done); err != nil {
				t.Fatal(err)
			}
			requireIssueWindowEvents(t, m.pool, before)
			m.stored()
			if got := storedIssueKey(t, m.ctx, m.pool, gadgetsRepo, number); got != m.issues.own {
				t.Fatalf("the next stored pass credits %s, want %s", got, m.issues.own)
			}
			if headed {
				m.credited(number, "the next stored pass", m.issues.own)
			}
			reason := "the head branch names " + m.issues.own
			if headed {
				reason = "the head branch legion/gdgt-48"
			}
			final := attributionMoveEvents(gadgetsRepo, number, firstSourceURL(number), &third, &m.issues.own, string(sourceBranch), reason)
			requireIssueWindowEvents(t, m.pool, before, final...)
		})
	}
}

func TestConcurrentDeployFanOutRevalidatesItsCursor(t *testing.T) {
	t.Parallel()
	for name, count := range map[string]int{"the cursor moved": DeployFanOutBatch + 10, "the deploy was finished": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			requireFanOutRevalidates(t, count)
		})
	}
}

func requireFanOutRevalidates(t *testing.T, count int) {
	t.Helper()
	pool, ctx := deliveryTestPool(t)
	issues := make([]string, count)
	first := min(count, DeployFanOutBatch)
	for i := range issues {
		issues[i] = seedLiveCheck(t, ctx, pool, 2800+i, "")
	}
	deploy, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
	if err != nil {
		t.Fatal(err)
	}
	before := issueWindowEvents(t, pool)
	pause := &issueCapturePause{fragment: "where i.key in (select key from subjects)", paused: make(chan struct{}), release: make(chan struct{})}
	release := sync.OnceFunc(func() { close(pause.release) })
	t.Cleanup(release)
	writer := storetest.Traced(t, pool, pause, nil)
	done := make(chan error, 1)
	go func() {
		_, err := FanOutDeploys(ctx, writer, events.NewBroker())
		done <- err
	}()
	testwait.Receive(t, "the first fanout's captured recipients", pause.paused)
	if appended, worked, err := fanOutBatch(ctx, pool, events.NewBroker()); err != nil || !worked || appended != first {
		t.Fatalf("the competing fanout = %d, %v, %v; want a committed batch of %d", appended, worked, err, first)
	}
	var cursor, want *string
	if count > first {
		want = &issues[first-1]
	}
	if err := pool.QueryRow(ctx, `select fan_out_cursor from deploys where id = $1`, deploy.ID).Scan(&cursor); err != nil || !sameText(cursor, want) {
		t.Fatalf("cursor after the competing commit = %v, %v; want %v", cursor, err, want)
	}
	release()
	if err := testwait.Receive(t, "the first fanout after the competing commit", done); err != nil {
		t.Fatal(err)
	}
	var added []model.Event
	for _, issue := range issues {
		added = append(added, deployIssueWindowEvent(issue, deploy))
	}
	requireIssueWindowEvents(t, pool, before, added...)
	if got, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil || got != 0 {
		t.Fatalf("the next pass = %d, %v; want no repeated recipient", got, err)
	}
	var finished bool
	if err := pool.QueryRow(ctx, `select fanned_out_at is not null and fan_out_cursor is null from deploys where id = $1`, deploy.ID).Scan(&finished); err != nil || !finished {
		t.Fatalf("final cursor state = %v, %v", finished, err)
	}
}

func precedingHeadMove(ctx context.Context, pool *store.Pool, broker *events.Broker, head PullRequestHead, beforeOwners func()) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	if _, err := claimEffect(ctx, tx, effectPullRequestHead); err != nil {
		return err
	}
	if err := lockHeadLinkReadOf(ctx, tx, head.Repo, head.Number); err != nil {
		return err
	}
	if err := endCommitPullReads(ctx, tx, head.Repo, head.HeadSHA); err != nil {
		return err
	}
	if head.Repo, err = storedHeadSpelling(ctx, tx, head.Repo, head.Number); err != nil {
		return err
	}
	left, _, err := headIssueBefore(ctx, tx, head.Repo, head.Number)
	if err != nil {
		return err
	}
	if _, err := upsertHeadRow(ctx, tx, head); err != nil {
		return err
	}
	if _, err := claimEffect(ctx, tx, effectAttribution); err != nil {
		return err
	}
	changes := attributionMoveEvents(head.Repo, head.Number, head.URL, left, head.IssueKey, head.AttributionSource, head.AttributionReason)
	beforeOwners()
	if err := broker.LockOwners(ctx, tx, changes...); err != nil {
		return err
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, event := range changes {
			if err := broker.QueueAppend(batch, event, func(model.Event) {}); err != nil {
				return err
			}
		}
		batch.Queue("unpark the linked read", unparkLinkedRead, head.Repo, head.Number)
		return nil
	}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, followHeadIssue, head.Repo, head.Number, head.IssueKey); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func precedingMoveParentRow(ctx context.Context, pool *store.Pool, broker *events.Broker, number int, beforeOwners func()) error {
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return err
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	for _, repo := range []string{forkRepo, parentRepo} {
		if err := lockHeadLinkReadOf(ctx, tx, repo, number); err != nil {
			return err
		}
	}
	if _, err := tx.Exec(ctx, settleMoveQuery, forkRepo, number, int64(0)); err != nil {
		return err
	}
	if err := lockHeadLinkReadOf(ctx, tx, parentRepo, number); err != nil {
		return err
	}
	rows, err := tx.Query(ctx, `
		select repo, issue_key, attribution_source, url from pull_request_heads
		where number = $1 and repo in ($2, $3)
		order by repo collate "C"
		for no key update`, number, forkRepo, parentRepo)
	if err != nil {
		return err
	}
	type row struct {
		issue       *string
		source, url string
	}
	found := map[string]row{}
	for rows.Next() {
		var repo string
		var r row
		if err := rows.Scan(&repo, &r.issue, &r.source, &r.url); err != nil {
			rows.Close()
			return err
		}
		found[repo] = r
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	left, kept := found[forkRepo], found[parentRepo]
	moved := attributionMoveEvents(parentRepo, number, kept.url, left.issue, kept.issue, kept.source,
		"the head row stored as "+forkRepo+" was dropped for the one stored as "+parentRepo)
	beforeOwners()
	if err := broker.LockOwners(ctx, tx, moved...); err != nil {
		return err
	}
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for _, event := range moved {
			if err := broker.QueueAppend(batch, event, func(model.Event) {}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select check_states_rekey_former_heads($1, $2, $3)`, forkRepo, parentRepo, number); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `delete from pull_request_heads where repo = $1 and number = $2`, forkRepo, number); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `
		update pull_request_heads set read_via = $3 where repo = $1 and number = $2 and read_via is null
	`, parentRepo, number, forkRepo); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `select check_states_owe_pull_request($1, $2)`, parentRepo, number); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func precedingAttributePullRequests(ctx context.Context, pool *store.Pool, broker *events.Broker, beforeOwners func()) (int64, error) {
	a, limit := NewAttributor(), AttributionResolveBatch
	tx, err := pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.ReadCommitted})
	if err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	defer rollbackOnItsOwnContext(ctx, tx)
	judged, err := a.judgeStoredPullRequests(ctx, tx, limit)
	if err != nil {
		return 0, err
	}
	if err := precedingLockStoredPullRequests(ctx, tx, judged); err != nil {
		return 0, err
	}
	decideStoredWrites(judged)
	var moved []model.Event
	if broker != nil {
		for i := range judged {
			moved = append(moved, judged[i].moveEvents()...)
		}
		if len(moved) > 0 {
			beforeOwners()
			if err := broker.LockOwners(ctx, tx, moved...); err != nil {
				return 0, fmt.Errorf("attribute stored pull requests: %w", err)
			}
		}
	}
	if err := lockWrittenDeliveryRows(ctx, tx, judged); err != nil {
		return 0, err
	}
	if broker != nil {
		moved = moved[:0]
		for i := range judged {
			moved = append(moved, judged[i].moveEvents()...)
		}
	}
	writes := storedWrites(judged)
	if err := store.RunWrite(ctx, tx, func(batch *store.WriteBatch) error {
		for i, event := range moved {
			if err := broker.QueueAppend(batch, event, func(written model.Event) { moved[i] = written }); err != nil {
				return fmt.Errorf("record a stored pull request's attribution move: %w", err)
			}
		}
		for _, j := range judged {
			if j.write == writeMoveHead {
				issue, source := j.verdict()
				batch.Queue("move the head row", `update pull_request_heads set issue_key = $3, attribution_source = $4 where repo = $1 and number = $2`,
					j.head.repo, j.number, issue, string(source))
			}
		}
		batch.Queue("write the stored rows", writeStoredRows,
			writes.repos, writes.numbers, writes.issues, writes.write, writes.readAt)
		return nil
	}); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, fmt.Errorf("attribute stored pull requests: %w", err)
	}
	for _, event := range moved {
		broker.Publish(event)
	}
	return writes.changed, nil
}

func precedingLockStoredPullRequestHeads(ctx context.Context, tx pgx.Tx, repos []string, numbers []int) error {
	return store.ExecLockWait(ctx, tx, `
		select pg_advisory_xact_lock(key)
		from (select distinct hashtextextended('pull-request-link-read:' || lower(pr.repo) || '#' || number::text, 0) as key
			from unnest($1::text[], $2::bigint[]) as pr(repo, number) order by key offset 0) keys`,
		repos, numbers)
}

func precedingLockStoredPullRequests(ctx context.Context, tx pgx.Tx, judged []storedJudgement) error {
	writing := map[pullRequestKey]bool{}
	for _, j := range judged {
		if j.write != writeNothing {
			writing[pullRequestKey{strings.ToLower(j.repo), j.number}] = true
		}
	}
	var repos, headRepos []string
	var numbers, headNumbers []int
	for i := range judged {
		j := &judged[i]
		if !writing[pullRequestKey{strings.ToLower(j.repo), j.number}] {
			continue
		}
		j.locked = true
		repos, numbers = append(repos, j.repo), append(numbers, j.number)
		if j.head != nil {
			headRepos, headNumbers = append(headRepos, j.head.repo), append(headNumbers, j.number)
		}
	}
	if len(repos) == 0 {
		return nil
	}
	if err := precedingLockStoredPullRequestHeads(ctx, tx, repos, numbers); err != nil {
		return fmt.Errorf("lock the stored pull requests the pass writes: %w", err)
	}
	heads := map[pullRequestKey]followedHead{}
	if len(headRepos) > 0 {
		rows, err := tx.Query(ctx, `
			select h.repo, h.number, h.issue_key, h.state, h.attribution_complete from pull_request_heads h
			join unnest($1::text[], $2::int[]) as locked(repo, number) on h.repo = locked.repo and h.number = locked.number
			order by h.repo collate "C", h.number
			for no key update of h`, headRepos, headNumbers)
		if err != nil {
			return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
		}
		for rows.Next() {
			var k pullRequestKey
			var head followedHead
			if err := rows.Scan(&k.repo, &k.number, &head.issue, &head.state, &head.complete); err != nil {
				rows.Close()
				return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
			}
			heads[k] = head
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return fmt.Errorf("lock the head rows stored pull requests follow: %w", err)
		}
	}
	type stored struct {
		issue, headRepo *string
		unread          bool
		followed        *string
		readAt          time.Time
		owner           ownerRow
	}
	again := map[pullRequestKey]stored{}
	rows, err := tx.Query(ctx, `
		select pr.repo, pr.number, pr.issue_key, pr.attribution_head_repo, `+attributionInputsUnread+`, pr.updated_at,
			h.repo, r.repo, r.issue_key
		from delivery_pull_requests pr
			join unnest($1::text[], $2::int[]) as judged(repo, number) on pr.repo = judged.repo and pr.number = judged.number
			`+followedHeadJoin("pr")+`
			`+ownerRowJoin("pr"), repos, numbers)
	if err != nil {
		return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	for rows.Next() {
		var k pullRequestKey
		var row stored
		if err := rows.Scan(&k.repo, &k.number, &row.issue, &row.headRepo, &row.unread, &row.readAt,
			&row.followed, &row.owner.repo, &row.owner.issue); err != nil {
			rows.Close()
			return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
		}
		again[k] = row
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("read the stored pull requests the pass writes again: %w", err)
	}
	for i := range judged {
		j := &judged[i]
		if !j.locked {
			continue
		}
		row, found := again[pullRequestKey{j.repo, j.number}]
		if !found || !row.readAt.Equal(j.readAt) || !sameText(row.followed, j.followedRepo()) {
			j.locked = false
			continue
		}
		j.issue, j.headRepo, j.unread, j.owner = row.issue, row.headRepo, row.unread, row.owner
		if j.head != nil {
			head, found := heads[pullRequestKey{j.head.repo, j.number}]
			if !found {
				j.locked = false
				continue
			}
			j.head.issue, j.head.state, j.head.complete = head.issue, head.state, head.complete
		}
	}
	return nil
}

func precedingFanOutBatch(ctx context.Context, pool *store.Pool, broker *events.Broker, beforeOwners func()) (appended int, worked bool, err error) {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var cursor *string
	deploy, err := scanDeploy(tx.QueryRow(ctx, `select `+deployColumns+`, fan_out_cursor from deploys
		where fanned_out_at is null order by id limit 1 for no key update skip locked`), &cursor)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	after := ""
	if cursor != nil {
		after = *cursor
	}
	issues, err := liveCheckIssues(ctx, tx, deploy.Repo, deploy.Program, after, DeployFanOutBatch)
	if err != nil {
		return 0, false, err
	}
	owners := make([]model.Event, len(issues))
	for index := range issues {
		owners[index].IssueKey = &issues[index]
	}
	beforeOwners()
	if err := broker.LockOwners(ctx, tx, owners...); err != nil {
		return 0, false, err
	}
	recorded := make([]model.Event, 0, len(owners))
	for _, owner := range owners {
		owner.Type, owner.Actor = "deploy.recorded", deploy.RecordedBy
		owner.Payload = struct {
			Repo       string    `json:"repo"`
			Program    string    `json:"program"`
			Commit     string    `json:"commit"`
			DeployedAt time.Time `json:"deployed_at"`
			Source     string    `json:"source"`
		}{deploy.Repo, deploy.Program, deploy.Commit, deploy.DeployedAt, deploy.Source}
		event, err := broker.Append(ctx, tx, owner)
		if err != nil {
			return 0, false, err
		}
		recorded = append(recorded, event)
	}
	if len(issues) < DeployFanOutBatch {
		_, err = tx.Exec(ctx, `update deploys set fanned_out_at = now(), fan_out_cursor = null where id = $1`, deploy.ID)
	} else {
		_, err = tx.Exec(ctx, `update deploys set fan_out_cursor = $2 where id = $1`, deploy.ID, issues[len(issues)-1])
	}
	if err != nil {
		return 0, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, false, err
	}
	for _, event := range recorded {
		broker.Publish(event)
	}
	return len(recorded), true, nil
}

type successorWrite struct {
	run    func(*store.Pool) error
	paused string
	events []model.Event
}

type precedingWrite struct {
	run    func(*store.Pool, func()) error
	events []model.Event
}

func storeHeadCreditedTo(t *testing.T, ctx context.Context, pool *store.Pool, number int, issue string) PullRequestHead {
	t.Helper()
	head := attributedHeadRow(number, &issue, sourceTitleBody)
	if err := UpsertPullRequestHead(ctx, pool, nil, head); err != nil {
		t.Fatal(err)
	}
	return head
}

func movedHead(head PullRequestHead, to string) PullRequestHead {
	head.IssueKey, head.AttributionSource, head.AttributionReason = &to, string(sourceBranch), "the head branch "+head.HeadRef
	return head
}

func headMoveWindowEvents(head PullRequestHead, from string) []model.Event {
	return attributionMoveEvents(head.Repo, head.Number, head.URL, &from, head.IssueKey, head.AttributionSource, head.AttributionReason)
}

func storeParentDropRows(t *testing.T, ctx context.Context, pool *store.Pool, number int, left, kept string) []model.Event {
	t.Helper()
	url := fmt.Sprintf("https://github.com/%s/pull/%d", parentRepo, number)
	for _, row := range []struct{ repo, issue string }{{forkRepo, left}, {parentRepo, kept}} {
		if _, err := pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, url)
			values ($1, $2, $3, 'legion/work', 'main', 'open', $4, 'branch', $5)`, row.repo, number, firstSourceHead(number), row.issue, url); err != nil {
			t.Fatal(err)
		}
	}
	return attributionMoveEvents(parentRepo, number, url, &left, &kept, string(sourceBranch),
		"the head row stored as "+forkRepo+" was dropped for the one stored as "+parentRepo)
}

func storeMergedStoredMove(t *testing.T, m *everyMove, number int, headed bool) firstSourcePull {
	t.Helper()
	pull := firstSourcePull{title: "the work", branch: "legion/gdgt-48", commits: []string{"the work"}, merged: true}
	storeFirstSourceDelivery(t, m.ctx, m.pool, number, pull, &m.issues.bystander)
	if headed {
		head := attributedHeadRow(number, &m.issues.bystander, sourceTitleBody)
		head.Repo, head.URL, head.State, head.HeadRef = gadgetsRepo, firstSourceURL(number), "merged", pull.branch
		if err := UpsertPullRequestHead(m.ctx, m.pool, nil, head); err != nil {
			t.Fatal(err)
		}
	}
	return pull
}

func successorTracedPool(t *testing.T, pool *store.Pool, fragment string) (*store.Pool, *issueCapturePause, uint32) {
	t.Helper()
	one, _ := oneConnectionPool(t, pool)
	pause := &issueCapturePause{fragment: fragment, paused: make(chan struct{}), release: make(chan struct{})}
	traced := storetest.Traced(t, one, pause, nil)
	var pid uint32
	if err := traced.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	return traced, pause, pid
}

func awaitBlockedOrAnswered(t *testing.T, pool *store.Pool, pid uint32, done chan error) {
	t.Helper()
	testwait.Until(t, "the other build's write to queue or answer", func() (string, bool) {
		if len(done) > 0 {
			return "answered", true
		}
		var blocked bool
		if err := pool.QueryRow(t.Context(), `select cardinality(pg_blocking_pids($1)) > 0`, pid).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		return "running", blocked
	})
}

func requireDeadlockOrSuccess(t *testing.T, build string, err error, repeat func() error) {
	t.Helper()
	if err == nil {
		return
	}
	var refused *pgconn.PgError
	if !errors.As(err, &refused) || refused.Code != pgerrcode.DeadlockDetected {
		t.Fatalf("the %s build's write = %v, want success or a rolled-back 40P01", build, err)
	}
	if err := repeat(); err != nil {
		t.Fatalf("the %s build's repeated write = %v", build, err)
	}
}

func runAcrossBuilds(t *testing.T, pool *store.Pool, precedingFirst bool, old precedingWrite, next successorWrite) {
	t.Helper()
	ctx := t.Context()
	before := issueWindowEvents(t, pool)
	oldPool, oldPID := oneConnectionPool(t, pool)
	nextPool, pause, nextPID := successorTracedPool(t, pool, next.paused)
	oldDone, nextDone := make(chan error, 1), make(chan error, 1)
	if precedingFirst {
		reached, release := make(chan struct{}), make(chan struct{})
		releaseOld := sync.OnceFunc(func() { close(release) })
		t.Cleanup(releaseOld)
		close(pause.release)
		go func() { oldDone <- old.run(oldPool, func() { close(reached); <-release }) }()
		testwait.Until(t, "the preceding operation to reach its owner locks", func() (string, bool) {
			select {
			case <-reached:
				return "captured", true
			case err := <-oldDone:
				t.Fatalf("the preceding operation ended before its owner locks: %v", err)
			default:
			}
			return "running", false
		})
		go func() { nextDone <- next.run(nextPool) }()
		awaitBlockedOrAnswered(t, pool, nextPID, nextDone)
		releaseOld()
	} else {
		releaseNext := sync.OnceFunc(func() { close(pause.release) })
		t.Cleanup(releaseNext)
		go func() { nextDone <- next.run(nextPool) }()
		testwait.Receive(t, "the successor write to reach its first statement after its owner locks", pause.paused)
		go func() { oldDone <- old.run(oldPool, func() {}) }()
		awaitBlockedOrAnswered(t, pool, oldPID, oldDone)
		releaseNext()
	}
	requireDeadlockOrSuccess(t, "preceding", testwait.Receive(t, "the preceding build's write", oldDone),
		func() error { return old.run(oldPool, func() {}) })
	requireDeadlockOrSuccess(t, "successor", testwait.Receive(t, "the successor build's write", nextDone),
		func() error { return next.run(nextPool) })
	if _, err := FanOutDeploys(ctx, pool, events.NewBroker()); err != nil {
		t.Fatal(err)
	}
	requireIssueWindowEvents(t, pool, before, append(slices.Clone(old.events), next.events...)...)
}

func TestIssueOwnerWritesAcrossSupportedBuildsPreserveTheirOutcome(t *testing.T) {
	t.Parallel()
	for _, pair := range []struct{ preceding, successor string }{
		{"head", "head"}, {"head", "drop"}, {"head", "stored"}, {"head", "fanout"},
		{"drop", "head"}, {"stored", "head"}, {"fanout", "fanout"},
	} {
		for _, precedingFirst := range []bool{true, false} {
			t.Run(fmt.Sprintf("preceding %s, successor %s, preceding first=%t", pair.preceding, pair.successor, precedingFirst), func(t *testing.T) {
				t.Parallel()
				m := newEveryMove(t)
				pool, ctx := m.pool, m.ctx
				left, reached := m.issues.bystander, m.issues.own
				var deployed []model.Event
				if pair.preceding == "fanout" || pair.successor == "fanout" {
					left, reached = seedLiveCheck(t, ctx, pool, 2704, ""), seedLiveCheck(t, ctx, pool, 2705, "renderer")
					deploy, _, err := RecordDeploy(ctx, pool, events.NewBroker(), routeDeploy("renderer", 1))
					if err != nil {
						t.Fatal(err)
					}
					deployed = []model.Event{deployIssueWindowEvent(left, deploy), deployIssueWindowEvent(reached, deploy)}
				}
				var old precedingWrite
				switch pair.preceding {
				case "head":
					head := movedHead(storeHeadCreditedTo(t, ctx, pool, 2801, left), reached)
					old = precedingWrite{events: headMoveWindowEvents(head, left), run: func(writer *store.Pool, hook func()) error {
						return precedingHeadMove(ctx, writer, events.NewBroker(), head, hook)
					}}
				case "drop":
					old = precedingWrite{events: storeParentDropRows(t, ctx, pool, 2802, left, reached), run: func(writer *store.Pool, hook func()) error {
						return precedingMoveParentRow(ctx, writer, events.NewBroker(), 2802, hook)
					}}
				case "stored":
					pull := storeMergedStoredMove(t, m, 2703, true)
					old = precedingWrite{events: attributionMoveEvents(gadgetsRepo, 2703, firstSourceURL(2703), &left, &reached, string(sourceBranch), "the head branch "+pull.branch),
						run: func(writer *store.Pool, hook func()) error {
							_, err := precedingAttributePullRequests(ctx, writer, events.NewBroker(), hook)
							return err
						}}
				case "fanout":
					old = precedingWrite{events: deployed, run: func(writer *store.Pool, hook func()) error {
						once := sync.OnceFunc(hook)
						for {
							_, worked, err := precedingFanOutBatch(ctx, writer, events.NewBroker(), once)
							if err != nil || !worked {
								return err
							}
						}
					}}
				}
				var next successorWrite
				switch pair.successor {
				case "head":
					head := movedHead(storeHeadCreditedTo(t, ctx, pool, 2803, left), reached)
					next = successorWrite{paused: "from commit_pull_reads where sha", events: headMoveWindowEvents(head, left), run: func(writer *store.Pool) error {
						return UpsertPullRequestHead(ctx, writer, events.NewBroker(), head)
					}}
				case "drop":
					next = successorWrite{paused: "delete from pull_request_moves_owed", events: storeParentDropRows(t, ctx, pool, 2804, left, reached), run: func(writer *store.Pool) error {
						_, err := NewReconcile(writer, nil, events.NewBroker(), NewAttributor()).moveParentRow(ctx, parentRowCandidate{repo: forkRepo, number: 2804, urlRepo: parentRepo})
						return err
					}}
				case "stored":
					pull := storeMergedStoredMove(t, m, 2705, true)
					next = successorWrite{paused: "for no key update of h", events: attributionMoveEvents(gadgetsRepo, 2705, firstSourceURL(2705), &left, &reached, string(sourceBranch), "the head branch "+pull.branch),
						run: func(writer *store.Pool) error {
							_, err := NewAttributor().AttributePullRequests(ctx, writer, events.NewBroker(), AttributionResolveBatch)
							return err
						}}
				case "fanout":
					next = successorWrite{paused: "for no key update skip locked", run: func(writer *store.Pool) error {
						_, err := FanOutDeploys(ctx, writer, events.NewBroker())
						return err
					}}
					if pair.preceding != "fanout" {
						next.events = deployed
					}
				}
				runAcrossBuilds(t, pool, precedingFirst, old, next)
			})
		}
	}
}
