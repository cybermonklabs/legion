package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/deliveryrank"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	orderSeed       = 10403
	generatedWrites = 50
	generatedMoves  = 10
)

func TestNoWriteMovesTheOrderAtTheSameRevisionWithPlannedDeliveryOff(t *testing.T) {
	t.Parallel()
	holdOrderRevisions(t, false)
}

func TestNoWriteMovesTheOrderAtTheSameRevisionWithPlannedDeliveryOn(t *testing.T) {
	t.Parallel()
	holdOrderRevisions(t, true)
}

func holdOrderRevisions(t *testing.T, plannedDelivery bool) {
	rig := newOrderRig(t, plannedDelivery)
	for index, listed := range orderWrites {
		t.Run(listed.name, func(t *testing.T) {
			near, far := listedProjects(index)
			pair := pairOf(near, far)
			storedSQL(orderPair)(t, rig, pair)
			for _, arrange := range listed.before {
				arrange(t, rig, pair)
			}
			before := rig.orders(t, near, far)
			listed.write(t, rig, pair)
			moved := requireHigherRevisions(t, listed.name, before, rig.orders(t, near, far))
			want := listed.off
			if plannedDelivery {
				want = listed.on
			}
			if got := strings.Join(moved, " "); got != pair.Replace(want) {
				t.Errorf("%s moved the orders of [%s], want [%s]: the orders were %s", listed.name, got, pair.Replace(want), describeOrders(before))
			}
		})
	}
	t.Run("generated writes", func(t *testing.T) { holdGeneratedOrders(t, rig) })
}

func holdGeneratedOrders(t *testing.T, rig *orderRig) {
	const left, right = "LEFT", "RIGHT"
	storedSQL(generatedPair, plannedMerge, boundPull, mergedPull, finalizedMerge)(t, rig, pairOf(left, right))
	draw := rand.New(rand.NewPCG(orderSeed, 0))
	orders := rig.orders(t, left, right)
	taken, refused, moves := 0, 0, 0
	for step := 1; taken < generatedWrites; step++ {
		method, target, body := drawOrderWrite(draw, left, right)
		name := fmt.Sprintf("seed %d, step %d: %s %s %s", orderSeed, step, method, target, body)
		response := send(t, rig.handler, method, target, json.RawMessage(body), false)
		after := rig.orders(t, left, right)
		moved := requireHigherRevisions(t, name, orders, after)
		orders = after
		switch {
		case response.Code < http.StatusBadRequest:
			taken++
			if len(moved) != 0 {
				moves++
			}
		case refused < generatedWrites && refusesTheDraw(response):
			refused++
		default:
			t.Fatalf("%s: %d %s", name, response.Code, response.Body.String())
		}
	}
	t.Logf("seed %d: %d of %d writes moved an order, and %d more were refused", orderSeed, moves, taken, refused)
	if moves < generatedMoves {
		t.Errorf("seed %d: %d of %d writes moved an order, want at least %d", orderSeed, moves, taken, generatedMoves)
	}
}

func refusesTheDraw(response *httptest.ResponseRecorder) bool {
	var refusal struct{ Code string }
	return response.Code == http.StatusConflict && json.Unmarshal(response.Body.Bytes(), &refusal) == nil &&
		(refusal.Code == "DEPENDENCY_CYCLE" || refusal.Code == "ISSUE_CLOSED")
}

func drawOrderWrite(draw *rand.Rand, left, right string) (method, target, body string) {
	const issues = 16
	key := func(index int) string { return fmt.Sprintf("%s-%d", []string{left, right}[index%2], index/2+1) }
	subject := draw.IntN(issues)
	target = "/api/v1/issues/" + key(subject)
	switch kind := draw.IntN(10); {
	case kind < 3:
		status := []string{"backlog", "todo", "in_progress", "testing", "done"}[draw.IntN(5)]
		if draw.IntN(2) == 0 {
			return http.MethodPut, "/api/v2/issues/" + key(subject) + "/state", fmt.Sprintf(`{"state":%q}`, status)
		}
		return http.MethodPatch, target, fmt.Sprintf(`{"status":%q}`, status)
	case kind < 6:
		neighbour := (subject + 2*(1+draw.IntN(issues/2-1))) % issues
		return http.MethodPatch, target, fmt.Sprintf(`{"rank":{%q:%q}}`, []string{"before", "after"}[draw.IntN(2)], key(neighbour))
	case kind == 6:
		if above := draw.IntN(subject + 1); above < subject {
			return http.MethodPatch, target, fmt.Sprintf(`{"parent":%q}`, key(above))
		}
		return http.MethodPatch, target, `{"parent":null}`
	case kind == 7:
		return http.MethodPatch, target, fmt.Sprintf(`{"priority":%d}`, 1+draw.IntN(3))
	default:
		blockers := []string{}
		for index := subject + 1; index < issues && len(blockers) < 2; index++ {
			if draw.IntN(4) == 0 {
				blockers = append(blockers, fmt.Sprintf("%q", key(index)))
			}
		}
		return http.MethodPatch, target, `{"blocked_by":[` + strings.Join(blockers, ",") + `]}`
	}
}

func requireHigherRevisions(t *testing.T, write string, before, after []projectOrder) []string {
	t.Helper()
	var moved []string
	for index, was := range before {
		is := after[index]
		differs := !slices.Equal(was.Keys, is.Keys)
		if differs {
			moved = append(moved, was.project)
		}
		if is.Revision < was.Revision || differs && is.Revision == was.Revision {
			t.Errorf("%s: two orders of %s can share a revision: revision %d held %v, then revision %d held %v",
				write, was.project, was.Revision, was.Keys, is.Revision, is.Keys)
		}
	}
	return moved
}

type projectOrder struct {
	project string
	deliveryrank.ProjectOrder
}

func describeOrders(orders []projectOrder) string {
	described := make([]string, len(orders))
	for index, order := range orders {
		described[index] = fmt.Sprintf("%s at revision %d %v", order.project, order.Revision, order.Keys)
	}
	return strings.Join(described, ", ")
}

type orderRig struct {
	db      *store.Store
	handler http.Handler
	broker  *ciphertokentest.StubBroker
	daemon  *ciphertokentest.Caller
}

func newOrderRig(t *testing.T, plannedDelivery bool) *orderRig {
	t.Helper()
	db := storetest.Open(t)
	rig := &orderRig{db: db, broker: ciphertokentest.NewStubBroker(t), daemon: ciphertokentest.NewCaller(t)}
	if _, err := db.Pool.Exec(t.Context(), fmt.Sprintf(`create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select %t $$`, plannedDelivery)); err != nil {
		t.Fatal(err)
	}
	account := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(account, []byte("dispatch-account-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	tokens, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: rig.broker.Server.URL, Account: ciphertoken.NewAccountToken("the account token of the test", account),
		Origins: []string{"https://dispatch.example"}, Replay: dpopreplay.NewDPoPProofs(db.Pool), Address: auth.ForwardedAddress,
	})
	if err != nil {
		t.Fatal(err)
	}
	var ruled []string
	for index := range orderWrites {
		near, _ := listedProjects(index)
		ruled = append(ruled, near)
	}
	rig.handler = serveDispatch(t, db, func(input *api.DepsInput) {
		input.BrokerTokens = tokens
		input.ParentStatusRule.Projects = ruled
	})
	return rig
}

func (rig *orderRig) orders(t *testing.T, projects ...string) []projectOrder {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.db.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	orders := make([]projectOrder, len(projects))
	for index, project := range projects {
		order, err := deliveryrank.ReadProjectOrder(ctx, tx, project)
		if err != nil || order.Unread != nil {
			t.Fatalf("read the order of %s: %v, unread %+v", project, err, order.Unread)
		}
		orders[index] = projectOrder{project, order}
	}
	return orders
}

func listedProjects(index int) (near, far string) {
	return fmt.Sprintf("NEAR%02d", index), fmt.Sprintf("FAR%02d", index)
}

func pairOf(near, far string) *strings.Replacer {
	return strings.NewReplacer("NEAR", near, "FAR", far, "acme/pair", "acme/"+strings.ToLower(near),
		"@alice", `{"kind":"user","id":"alice"}`, "@run", "00000000-0000-4000-8000-0000000000b1")
}

type orderWrite func(t *testing.T, rig *orderRig, pair *strings.Replacer)

func routed(method, target, body string) orderWrite {
	return func(t *testing.T, rig *orderRig, pair *strings.Replacer) {
		t.Helper()
		if response := send(t, rig.handler, method, pair.Replace(target), json.RawMessage(pair.Replace(body)), false); response.Code >= http.StatusBadRequest {
			t.Fatalf("%s %s %s: %d %s", method, pair.Replace(target), pair.Replace(body), response.Code, response.Body.String())
		}
	}
}

func patched(issue, body string) orderWrite {
	return routed(http.MethodPatch, "/api/v1/issues/"+issue, body)
}

func storedSQL(statements ...string) orderWrite {
	return func(t *testing.T, rig *orderRig, pair *strings.Replacer) {
		t.Helper()
		for _, statement := range statements {
			if _, err := rig.db.Pool.Exec(t.Context(), pair.Replace(statement)); err != nil {
				t.Fatalf("%s: %v", pair.Replace(statement), err)
			}
		}
	}
}

func outage(action, rest string) orderWrite {
	return func(t *testing.T, rig *orderRig, pair *strings.Replacer) {
		t.Helper()
		project, body := pair.Replace("NEAR"), fmt.Sprintf(`{"action":%q,%s}`, action, rest)
		path, token := "/api/v2/projects/"+project+"/legion-outages", "the daemon of "+project
		rig.broker.Says(token, ciphertoken.Introspection{
			Active: true, Session: contracts.LegionDaemonSessionPrefix + project, Person: "alice",
			ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{project}, Scope: ciphertoken.ScopeLegionStatus,
			ExpiresAt: time.Now().Add(time.Hour).Unix(), ValidFor: new(int64(6)),
			ClientID: ciphertoken.ExchangeClientID, Thumbprint: rig.daemon.JKT(),
		})
		signed := rig.daemon.Signed(t, http.MethodPost, "https://dispatch.example"+path, token)
		request := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		request.Header = signed.Header.Clone()
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, project+"-"+action)
		response := httptest.NewRecorder()
		rig.handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("outage %s: %d %s", body, response.Code, response.Body.String())
		}
	}
}

func mergeOfTheJoinedPull(t *testing.T, rig *orderRig, pair *strings.Replacer) {
	t.Helper()
	issue, at := pair.Replace("FAR-4"), time.Now().UTC()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.db.Pool, events.NewBroker(), delivery.PullRequestHead{
		Repo: pair.Replace("acme/pair"), Number: 8, HeadSHA: "joined-head", HeadRef: "legion/joined", BaseRef: "main", State: "merged",
		IssueKey: &issue, AttributionSource: "branch", AttributionReason: "the head branch legion/joined", AttributionComplete: true,
		MergeCommitSHA: "main-merge", MergedAt: &at, EventAt: &at, PullRepositoryID: 31, PullRequestID: 3108,
	}); err != nil {
		t.Fatal(err)
	}
}

const orderPair = `
	insert into projects (key, name, default_assignee, next_number) values ('NEAR', 'NEAR', 'alice', 20), ('FAR', 'FAR', 'alice', 20);
	insert into issues (key, project_key, number, title, created_by, rank, status, closed_at)
		select project || '-' || number, project, number, 'Issue ' || number, '@alice', rank, status, case when status = 'done' then now() end
		from (values
			('NEAR', 1, 'd', 'todo'), ('NEAR', 2, 'f', 'todo'), ('NEAR', 3, 'h', 'todo'), ('NEAR', 4, 'h', 'in_progress'),
			('NEAR', 5, 'k', 'backlog'), ('NEAR', 6, 'm', 'done'), ('NEAR', 7, 'n', 'done'), ('NEAR', 8, 'p', 'todo'), ('NEAR', 9, 'p', 'todo'),
			('NEAR', 10, 's', 'backlog'), ('NEAR', 11, 't', 'todo'),
			('FAR', 1, 'b', 'todo'), ('FAR', 2, 'c', 'in_progress'), ('FAR', 3, 'q', 'todo'), ('FAR', 4, 'j', 'todo'), ('FAR', 5, 'x', 'backlog')
		) seeded (project, number, rank, status);
	update issues set parent_key = 'NEAR-6' where key = 'NEAR-7';
	insert into issue_links (issue_key, kind, target_key) values ('NEAR-4', 'blocked_by', 'FAR-3'), ('FAR-5', 'blocked_by', 'NEAR-9')`

const generatedPair = `
	insert into projects (key, name, default_assignee, next_number) values ('NEAR', 'NEAR', 'alice', 20), ('FAR', 'FAR', 'alice', 20);
	insert into issues (key, project_key, number, title, created_by, rank, status, closed_at)
		select project || '-' || number, project, number, 'Issue ' || number, '@alice', chr((97 + 2 * number + side)::int), status, case when status = 'done' then now() end
		from (values ('NEAR', 0), ('FAR', 1)) projects (project, side),
			unnest(array['todo', 'in_progress', 'todo', 'backlog', 'testing', 'todo', 'done', 'todo']) with ordinality issues (status, number);
	insert into issue_links (issue_key, kind, target_key) values
		('NEAR-1', 'blocked_by', 'FAR-3'), ('FAR-1', 'blocked_by', 'NEAR-6'), ('NEAR-2', 'blocked_by', 'NEAR-8'), ('FAR-2', 'blocked_by', 'FAR-8')`

const (
	plannedMerge = `insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ('FAR-3', 'default/work', 'work', true)`
	boundPull    = `insert into workflow_task_pull_requests (repo, number, issue_key, task_key) values ('acme/pair', 7, 'FAR-3', 'default/work')`
	mergedPull   = `insert into pull_request_heads (repo, number, head_sha, base_ref, state, merge_commit_sha, issue_key, pull_repository_id, pull_request_id)
		values ('acme/pair', 7, 'work-head', 'main', 'merged', 'joined-head', 'FAR-3', 31, 3107)`
	finalizedMerge = `with numbered as (update issues set last_seq = last_seq + 1 where key = 'FAR-3' returning key, last_seq)
		insert into events (issue_key, seq, type, actor, payload, notify)
		select key, last_seq, 'pull_request.finalized', '@alice', '{"repository": "acme/pair", "number": 7, "state": "merged", "head": "work-head",
			"merge": "joined-head", "base": "main", "protected": true}', false from numbered`
	mainBranch = `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ('acme/pair', 'main', 'base', '{}', now())`

	takenTask = `update workflow_task_slots set attempt = '@run' where issue_key = 'FAR-3' and task_key = 'default/work'`
	placedRun = `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id, placement)
		values ('FAR-3', '@run', 1, 'work', 'step', 0, 1, 'worker', gen_random_uuid(), '{"repository": "acme/pair", "pull_request": 7}')`
	unplacedRun = `insert into workflow_run_launches (issue_key, run_id, launch, task, kind, place, start_no, session, binding_id)
		values ('FAR-3', '@run', 1, 'work', 'step', 0, 1, 'worker', gen_random_uuid())`
	acceptedReport = `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks, pull_repository_id, pull_request_id)
		values ('FAR-3', '@run', 1, 'Done', 'pass', 'work-head', '{}', 31, 3107)`

	secondMerge      = `insert into workflow_task_slots (issue_key, task_key, task_id, merges) values ('FAR-3', 'default/rest', 'rest', true)`
	secondMergeTaken = `
		insert into workflow_task_slots (issue_key, task_key, task_id, merges, attempt) values ('FAR-3', 'default/rest', 'rest', true, '@run');
		insert into workflow_task_attempts (issue_key, id, task_key, task_id, team_run, team_project, plan_id, plan_version, task)
			values ('FAR-3', '@run', 'default/rest', 'rest', gen_random_uuid(), 'FAR', 'FAR-3/plan', 1, '{}');
		insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
			values ('plan', 'FAR-3/plan', 'plan', 'public', 'current', '{"generation": 1, "tasks": [{"id": "work"}, {"id": "rest"}]}', now(), '@alice', 0);
		insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('plan', 'FAR-3/plan', 'part_of', 'issue', 'FAR-3', now(), '@alice', 0)`
	reportWithNoCommit = `insert into workflow_run_reports (issue_key, run_id, launch, summary, verdict, commit_id, failed_tasks)
		values ('FAR-3', '@run', 1, 'Nothing to change', 'pass', '', '{}')`
	passedWithNoCommit = `update workflow_run_reports set task_decision = 'pass' where issue_key = 'FAR-3'`
)

var orderWrites = []struct {
	name    string
	before  []orderWrite
	write   orderWrite
	off, on string
}{
	{name: "a status moves an issue into the order", write: patched("NEAR-5", `{"status":"todo"}`), off: "NEAR", on: "NEAR"},
	{name: "a status moves an issue out of the order", write: patched("NEAR-1", `{"status":"backlog"}`), off: "NEAR", on: "NEAR"},
	{name: "a start moves an issue inside the order", write: patched("NEAR-9", `{"status":"in_progress"}`), off: "NEAR", on: "NEAR"},
	{name: "a status of the same group", write: patched("NEAR-4", `{"status":"testing"}`)},
	{name: "a close takes an issue out of the order", write: patched("NEAR-8", `{"status":"done"}`), off: "NEAR", on: "NEAR"},
	{name: "an ordinary close of a blocker", write: patched("FAR-3", `{"status":"done"}`), off: "NEAR FAR", on: "FAR"},
	{name: "a reopened child reopens the closed issue above it", write: patched("NEAR-7", `{"status":"backlog"}`), off: "NEAR", on: "NEAR"},
	{name: "a place inside the order", write: patched("NEAR-2", `{"rank":{"before":"NEAR-1"}}`), off: "NEAR", on: "NEAR"},
	{name: "a place in one project moves the order of another", write: patched("FAR-5", `{"rank":{"before":"FAR-1"}}`), off: "NEAR", on: "NEAR"},
	{name: "a blocker added in one project moves the order of another", write: patched("FAR-1", `{"needs_add":["NEAR-2"]}`), off: "NEAR", on: "NEAR"},
	{name: "a blocker removed", write: patched("NEAR-4", `{"needs_remove":["FAR-3"]}`), off: "NEAR FAR", on: "NEAR FAR"},
	{name: "a list of blockers replaced", write: patched("NEAR-4", `{"blocked_by":["FAR-1"]}`), off: "FAR", on: "FAR"},
	{name: "a delivered blocker leaves the parent that waits for it",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, `update issues set parent_key = 'NEAR-4' where key = 'FAR-3'`)},
		write:  patched("FAR-3", `{"parent":null}`), on: "NEAR"},
	{name: "a priority alone", write: patched("NEAR-2", `{"priority":1}`)},
	{name: "the end of an outage",
		before: []orderWrite{
			outage("join", `"item":1,"effect":1,"kind":"step","subject":"dispatch","episode":1,"last_error":"start failed"`),
			patched("NEAR-20", `{"status":"todo"}`),
		},
		write: outage("end", `"item":1,"effect":2`), off: "NEAR", on: "NEAR"},
	{name: "a state", write: routed(http.MethodPut, "/api/v2/issues/NEAR-1/state", `{"state":"backlog"}`), off: "NEAR", on: "NEAR"},
	{name: "a state that takes the children with it",
		before: []orderWrite{storedSQL(`update issues set parent_key = 'NEAR-5' where key = 'NEAR-11'`)},
		write:  routed(http.MethodPut, "/api/v2/issues/NEAR-5/state", `{"state":"icebox","include_children":true}`), off: "NEAR", on: "NEAR"},
	{name: "a new issue with a blocker", write: routed(http.MethodPost, "/api/v1/issues",
		`{"project":"FAR","title":"Waits","parent":"FAR-1","blocked_by":["NEAR-2"]}`), off: "NEAR", on: "NEAR"},
	{name: "a new issue with no blocker", write: routed(http.MethodPost, "/api/v1/issues", `{"project":"FAR","title":"Alone","parent":"FAR-1"}`)},
	{name: "a plan drops the merge that was left",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, secondMerge)},
		write:  storedSQL(`update workflow_task_slots set cancelled = true where issue_key = 'FAR-3' and task_key = 'default/rest'`), on: "NEAR FAR"},
	{name: "a launch gets its pull request",
		before: []orderWrite{storedSQL(plannedMerge, mergedPull, finalizedMerge, takenTask, unplacedRun, acceptedReport)},
		write:  storedSQL(`update workflow_run_launches set placement = '{"repository": "acme/pair", "pull_request": 7}' where issue_key = 'FAR-3'`),
		on:     "NEAR FAR"},
	{name: "a pull request merges",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, `update pull_request_heads set state = 'open' where repo = 'acme/pair'`)},
		write:  storedSQL(`update pull_request_heads set state = 'merged' where repo = 'acme/pair'`), on: "NEAR FAR"},
	{name: "a merge is finalized",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull)},
		write:  storedSQL(finalizedMerge), on: "NEAR FAR"},
	{name: "a correction judges the merge unprotected",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge)},
		write:  storedSQL(strings.Replace(finalizedMerge, `"protected": true`, `"protected": false`, 1)), on: "NEAR FAR"},
	{name: "a task is bound to its pull request",
		before: []orderWrite{storedSQL(plannedMerge, mergedPull, finalizedMerge)},
		write:  storedSQL(boundPull), on: "NEAR FAR"},
	{name: "a run reports",
		before: []orderWrite{storedSQL(plannedMerge, mergedPull, finalizedMerge, takenTask, placedRun)},
		write:  storedSQL(acceptedReport), on: "NEAR FAR"},
	{name: "a task passes with no commit",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, secondMergeTaken, unplacedRun, reportWithNoCommit)},
		write:  storedSQL(passedWithNoCommit), on: "NEAR FAR"},
	{name: "a failure round takes that pass back",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, secondMergeTaken, unplacedRun, reportWithNoCommit, passedWithNoCommit)},
		write:  storedSQL(`insert into workflow_task_failure_rounds (issue_key, inputs, members, failed, reports) values ('FAR-3', '{}', '{}', array['@run']::uuid[], '{}')`),
		on:     "NEAR FAR"},
	{name: "a delivered blocker gets a blocker of its own",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, secondMergeTaken, unplacedRun, reportWithNoCommit, passedWithNoCommit)},
		write:  patched("FAR-3", `{"needs_add":["FAR-1"]}`), on: "NEAR FAR"},
	{name: "a delivered blocker loses its last blocker",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, secondMergeTaken, unplacedRun, reportWithNoCommit, passedWithNoCommit), patched("FAR-3", `{"needs_add":["FAR-1"]}`)},
		write:  patched("FAR-3", `{"needs_remove":["FAR-1"]}`), on: "NEAR FAR"},
	{name: "a repository changes its default branch",
		before: []orderWrite{storedSQL(plannedMerge, boundPull, mergedPull, finalizedMerge, mainBranch)},
		write:  storedSQL(`update merge_window_repositories set default_branch = 'trunk' where repo = 'acme/pair'`)},
	{name: "a merge that carries the work of several issues",
		before: []orderWrite{storedSQL(plannedMerge, mergedPull, takenTask, unplacedRun, acceptedReport, mainBranch)},
		write:  mergeOfTheJoinedPull, on: "NEAR FAR"},
	{name: "a project's visibility", write: storedSQL(`update projects set visibility = 'private' where key = 'NEAR'`)},
	{name: "a project's rank setting", write: storedSQL(`insert into project_rank_orders (project_key, rank_order) values ('NEAR', 'board_rank_alone')`)},
}
