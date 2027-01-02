//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/facts"
	"github.com/sjawhar/envoy/internal/explaintest"
)

// Historical reads keep the request's membership, versions and turn at each cut,
// even after another document joins the request and the request is answered.
func TestTheHistoricalApprovalReadKeepsItsAnswer(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "ACME")
	database := api.ServerDepsForTest(world.Served).Store
	issue := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ACME", "title": "Approval history", "spec": "# Spec\n\nThe first version.\n",
	})
	owner := "/api/v1/issues/" + issue.Key
	verification := apitest.UploadDocument(t, world.Handler, owner, "verification.md", "# Verification\n\nCheck the spec.\n").Artifact
	unrelated := apitest.UploadDocument(t, world.Handler, owner, "notes.md", "# Notes\n\nNo approval requested.\n").Artifact
	ids := []string{issue.PrimaryArtifactID, verification.ID, unrelated.ID, "00000000-0000-4000-8000-000000000099"}
	request := func(both bool) model.Ask {
		t.Helper()
		return apitest.DecodeBody[struct {
			Ask model.Ask `json:"ask"`
		}](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost,
			"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
			map[string]any{"include_verification": both})).Ask
	}
	type snapshot struct {
		name     string
		cut      asof.Cut
		requests map[string]core.OpenApprovalRequestForTest
		answers  []apitest.AsOfAnswer
	}
	reads := []struct{ route, target string }{
		{"GET /api/v1/artifacts/{id}", "/api/v1/artifacts/" + issue.PrimaryArtifactID},
		{"GET /api/v1/artifacts/{id}", "/api/v1/artifacts/" + verification.ID},
		{"GET /api/v1/issues/{key}/artifacts", owner + "/artifacts"},
		{"GET /api/v1/issues/{key}", owner},
	}
	var snapshots []snapshot
	capture := func(name, turn string, documents int) {
		t.Helper()
		world.Settle(t)
		requests := historicalApprovalRequests(t, database, core.OpenApprovalAsksStatementForTest, ids)
		if got := requests[issue.PrimaryArtifactID]; core.OpenApprovalRequestIdForTest(&got) == "" || core.OpenApprovalRequestWaitingOnForTest(&got) != turn || len((*core.OpenApprovalRequestDocumentsForTest(&got))) != documents {
			t.Fatalf("%s: spec request = %#v, want turn %s and %d named documents", name, got, turn, documents)
		}
		if _, found := requests[verification.ID]; found != (documents == 2) {
			t.Fatalf("%s: verification request present = %t, want %t", name, found, documents == 2)
		}
		wantRequests := 1
		if documents == 2 {
			wantRequests = 2
		}
		if _, found := requests[unrelated.ID]; found || len(requests) != wantRequests {
			t.Fatalf("%s: requests = %#v, want only matching documents", name, requests)
		}
		answers := make([]apitest.AsOfAnswer, len(reads))
		for i, read := range reads {
			answers[i] = apitest.DocumentRead(t, world.Handler, read.target)
			if answers[i].Status != http.StatusOK {
				t.Fatalf("%s: GET %s: status=%d body=%s", name, read.target, answers[i].Status, answers[i].Body)
			}
		}
		cut := apitest.CutAfterSettling(t, database, func() { world.Settle(t) })
		snapshots = append(snapshots, snapshot{name, cut, requests, answers})
	}

	beforeOpening := apitest.CutAfterSettling(t, database, func() { world.Settle(t) })
	opened := request(false)
	capture("one document", "human", 0)
	apitest.UploadDocument(t, world.Handler, owner, "spec.md", "# Spec\n\nThe second version.\n")
	capture("version moved", "agent", 0)
	if expanded := request(true); expanded.ID != opened.ID {
		t.Fatalf("expanded request = %s, want original %s", expanded.ID, opened.ID)
	}
	capture("second document and handback", "human", 2)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, owner+"/comments", map[string]any{
		"body": "Please check the rollback too.", "ask_id": opened.ID,
	}, "alice")
	capture("human reply", "agent", 2)
	request(true)
	capture("rewordless handback", "human", 2)
	if _, err := database.Pool.Exec(context.Background(), `
		with changed as (
			update asks set approval = approval - 'documents' where id = $1::uuid returning *
		), logged as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select a.issue_key, i.last_seq + 1, 'ask.edited', a.author,
				jsonb_set(e.payload, '{approval}', a.approval - 'documents'), false
			from changed a join issues i on i.key = a.issue_key
			cross join lateral (
				select payload from events where payload->>'id' = a.id::text
				and type in ('ask.opened', 'ask.answered', 'ask.edited', 'ask.resolved', 'ask.handed_back', 'ask.asked_of', 'ask.anchor_refreshed')
				order by id desc limit 1
			) e returning issue_key, seq
		)
		update issues i set last_seq = e.seq from logged e where i.key = e.issue_key`, opened.ID); err != nil {
		t.Fatalf("write a legacy first-document-only approval: %v", err)
	}
	if current := historicalApprovalRequests(t, database, core.OpenApprovalAsksStatementForTest, []string{verification.ID}); len(current) != 0 {
		t.Fatalf("legacy writer kept secondary membership: %#v", current)
	}
	if _, err := database.Pool.Exec(context.Background(), `
		with logged as (
			insert into events (issue_key, seq, type, actor, payload, notify)
			select e.issue_key, i.last_seq + 1, e.type, e.actor,
				jsonb_set(e.payload, '{id}', '"not-an-ask-uuid"'::jsonb), false
			from issues i cross join lateral (
				select * from events where issue_key = i.key and payload->>'id' = $1
				order by id desc limit 1
			) e where i.key = $2 returning issue_key, seq
		)
		update issues i set last_seq = e.seq from logged e where i.key = e.issue_key`, opened.ID, issue.Key); err != nil {
		t.Fatalf("write an unrelated malformed event ID: %v", err)
	}
	legacyCut := apitest.CutAfterSettling(t, database, func() { world.Settle(t) })
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews",
		map[string]any{"state": "approved"}, "alice")
	world.Settle(t)
	if current := historicalApprovalRequests(t, database, core.OpenApprovalAsksStatementForTest, ids); len(current) != 0 {
		t.Fatalf("answered request still open now: %#v", current)
	}
	if got := historicalApprovalRequests(t, database, apitest.BoundAtCut(t, core.OpenApprovalAsksAtCutStatementForTest, beforeOpening), ids); len(got) != 0 {
		t.Errorf("before opening: requests = %#v, want none", got)
	}
	legacy := historicalApprovalRequests(t, database, apitest.BoundAtCut(t, core.OpenApprovalAsksAtCutStatementForTest, legacyCut), ids)
	if got := legacy[issue.PrimaryArtifactID]; len(legacy) != 1 || core.OpenApprovalRequestIdForTest(&got) != opened.ID || !core.OpenApprovalRequestDocumentsUnknownForTest(&got) {
		t.Errorf("legacy cut: requests = %#v, want the first document with unknown documents", legacy)
	}

	for _, before := range snapshots {
		t.Run(before.name, func(t *testing.T) {
			for _, form := range []struct {
				name, statement string
				arguments       []string
			}{
				{"document IDs", core.OpenApprovalAsksAtCutStatementForTest, ids},
				{"issue keys", inboxsql.OpenApprovalAsksAtCutFor(`array(select id::text from artifacts where issue_key = any($1::text[]) and kind = 'doc')`), []string{issue.Key}},
			} {
				got := historicalApprovalRequests(t, database, apitest.BoundAtCut(t, form.statement, before.cut), form.arguments)
				if !reflect.DeepEqual(got, before.requests) {
					t.Errorf("%s at %s: requests = %#v, want %#v", form.name, before.cut, got, before.requests)
				}
			}
			for i, read := range reads {
				got := apitest.DocumentRead(t, world.Handler, testserver.WithAsOf(t, read.target, before.cut))
				comparison := testserver.AsOfComparison{Route: apptest.TableRoute(t, read.route), Cut: before.cut, World: &testserver.AsOfWorld{}}
				for _, problem := range comparison.Problems(before.answers[i], got) {
					t.Errorf("GET %s: %s", read.target, problem)
				}
			}
		})
	}
}

func historicalApprovalRequests(t testing.TB, database *store.Store, statement string, arguments []string) map[string]core.OpenApprovalRequestForTest {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), statement, arguments)
	if err != nil {
		t.Fatalf("read approval requests: %v", err)
	}
	defer rows.Close()
	requests := map[string]core.OpenApprovalRequestForTest{}
	if err := core.ScanOpenApprovalRequestsForTest(rows, requests); err != nil {
		t.Fatalf("scan approval requests: %v", err)
	}
	return requests
}

// The cut answer and its event reads stay fixed while unrelated approvals and
// their histories grow, including approvals of other documents on the same owner.
func TestTheHistoricalApprovalReadReadsOnlyMatchingAsks(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "ACME")
	database := api.ServerDepsForTest(world.Served).Store
	issue := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ACME", "title": "Approval lookup cost", "spec": "# Spec\n\nRead only its approval.\n",
	})
	apitest.RequestApproval(t, world.Handler, issue.PrimaryArtifactID)
	cut := apitest.CutAfterSettling(t, database, func() { world.Settle(t) })
	statement := apitest.BoundAtCut(t, core.OpenApprovalAsksAtCutStatementForTest, cut)
	ids := []string{issue.PrimaryArtifactID}
	want := historicalApprovalRequests(t, database, statement, ids)
	if len(want) != 1 {
		t.Fatalf("matching requests = %#v, want the spec's open request", want)
	}
	before, beforePlan := apitest.SharedBlocks(t, database, statement, ids)
	eventReads := func(plan json.RawMessage) float64 {
		var total float64
		for _, read := range explaintest.ScanReads(t, plan) {
			if read.Relation == "events" && read.Node.Type != "Bitmap Index Scan" {
				total += read.RowsRead
			}
		}
		return total
	}
	beforeEvents := eventReads(beforePlan)
	seedUnrelatedApprovalHistory(t, database, issue.Key, cut, 256, 32)
	for _, table := range []string{"artifacts", "asks", "events"} {
		if _, err := database.Pool.Exec(context.Background(), "vacuum analyze "+table); err != nil {
			t.Fatalf("analyze %s: %v", table, err)
		}
	}
	after, afterPlan := apitest.SharedBlocks(t, database, statement, ids)
	afterEvents := eventReads(afterPlan)
	t.Logf("historical approval blocks/call: before=%.0f after=%.0f; event rows/call: before=%.0f after=%.0f; matching asks=1 unrelated asks=256 unrelated events=8192",
		before, after, beforeEvents, afterEvents)
	if got := historicalApprovalRequests(t, database, statement, ids); !reflect.DeepEqual(got, want) {
		t.Errorf("after unrelated history: requests = %#v, want %#v", got, want)
	}
	if afterEvents > beforeEvents || beforeEvents == 0 {
		t.Errorf("event rows/call grew from %.0f to %.0f with one matching ask\n%s", beforeEvents, afterEvents, explaintest.Outline(t, afterPlan))
	}
	if bound := before*1.2 + 100; after > bound {
		t.Errorf("historical approval blocks/call = %.0f, want <= %.0f (before %.0f)\n%s", after, bound, before, explaintest.Outline(t, afterPlan))
	}
}

func seedUnrelatedApprovalHistory(t testing.TB, database *store.Store, key string, cut asof.Cut, count, history int) {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, statement, args...); err != nil {
			t.Fatalf("seed unrelated approval history: %v", err)
		}
	}
	exec(`create temporary table approval_noise (ask_id uuid, document_id uuid, n int) on commit drop`)
	exec(`insert into approval_noise select gen_random_uuid(), gen_random_uuid(), n from generate_series(1, $1::int) n`, count)
	exec(`insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
		select n.document_id, i.key, i.project_key, 'noise-' || n.n, 'noise-' || n.n || '.md', 'doc', i.created_by, $2::timestamptz - interval '1 second'
		from approval_noise n cross join issues i where i.key = $1`, key, cut.Time())
	exec(`insert into asks (id, issue_key, author, question, options, urgency, state, kind, approval, created_at)
		select n.ask_id, $1, a.author, 'Approve another document?', a.options, a.urgency, 'open', 'approval',
			jsonb_set(jsonb_set(a.approval, '{artifact_id}', to_jsonb(n.document_id::text)), '{documents}',
				jsonb_build_array(jsonb_build_object('artifact_id', n.document_id::text, 'name', 'noise-' || n.n || '.md', 'version', 1, 'requested_version', 1))),
			$2::timestamptz - interval '1 second'
		from approval_noise n cross join lateral (select * from asks where issue_key = $1 and kind = 'approval' limit 1) a`, key, cut.Time())
	exec(`insert into events (issue_key, seq, type, actor, payload, notify, created_at)
		select $1, i.last_seq + row_number() over (order by n.n, h),
			case when h = 1 then 'ask.opened' else 'ask.edited' end, a.author,
			jsonb_build_object('id', a.id::text, 'issue_key', $1, 'kind', 'approval', 'state', 'open',
				'author', a.author, 'question', a.question, 'options', a.options, 'urgency', a.urgency, 'approval', a.approval),
			false, $2::timestamptz - interval '1 second'
		from approval_noise n join asks a on a.id = n.ask_id cross join generate_series(1, $3::int) h
		join issues i on i.key = $1`, key, cut.Time(), history)
	exec(`update issues set last_seq = (select max(seq) from events where issue_key = $1) where key = $1`, key)
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// Present reads keep each request's complete documents, the documents it names, and its turn for
// narrow and wide target sets, whether the caller supplies document IDs or asks the approval gate to
// resolve them.
func TestThePresentApprovalReadKeepsItsAnswerWithManyTargets(t *testing.T) {
	t.Parallel()
	world, _ := testserver.NewAsOfThreadWorld(t, "ACME")
	database := api.ServerDepsForTest(world.Served).Store
	issue := apitest.AsOfIssue(t, world.Handler, map[string]any{
		"project": "ACME", "title": "Present approval membership", "spec": "# Spec\n\nReview this version.\n",
	})
	owner := "/api/v1/issues/" + issue.Key
	verification := apitest.UploadDocument(t, world.Handler, owner, "verification.md", "# Verification\n\nOne.\n")
	unrelated := apitest.UploadDocument(t, world.Handler, owner, "notes.md", "# Notes\n\nNot requested.\n")
	apitest.PublishGatedSteps(t, world.Handler, "ACME", []string{model.GatedStepCriteria})
	plans := []struct {
		name     string
		database *store.Store
	}{
		{"custom", apitest.PlanCacheStore(t, database, "force_custom_plan", 1)},
		{"generic", apitest.PlanCacheStore(t, database, "force_generic_plan", 1)},
	}
	missing := make([]string, 4096)
	for i := range missing {
		missing[i] = fmt.Sprintf("00000000-0000-4000-8000-%012d", i)
	}
	wide := func(ids ...string) []string {
		return append(append([]string(nil), missing...), ids...)
	}
	request := func(both bool) model.Ask {
		t.Helper()
		ask := apitest.DecodeBody[struct {
			Ask model.Ask `json:"ask"`
		}](t, apitest.AsOfSessionWrite(t, world.Handler, http.MethodPost,
			"/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
			map[string]any{"include_verification": both})).Ask
		want := 1
		if both {
			want = 2
		}
		if ask.Approval == nil || len(ask.Approval.Documents) != want {
			t.Fatalf("approval request = %#v, want %d documents", ask, want)
		}
		return ask
	}
	check := func(name string, ask model.Ask, turn string, documents []model.AskApprovalDocument, open bool) {
		t.Helper()
		world.Settle(t)
		for _, plan := range plans {
			for _, targets := range []struct {
				name, statement string
				arguments       []string
				matches         []string
			}{
				{"nil", core.OpenApprovalAsksStatementForTest, nil, nil},
				{"empty", core.OpenApprovalAsksStatementForTest, []string{}, nil},
				{"unrelated", core.OpenApprovalAsksStatementForTest, []string{unrelated.Artifact.ID}, nil},
				{"missing", core.OpenApprovalAsksStatementForTest, missing[:1], nil},
				{"wide missing", core.OpenApprovalAsksStatementForTest, missing, nil},
				{"primary", core.OpenApprovalAsksStatementForTest, []string{issue.PrimaryArtifactID}, []string{issue.PrimaryArtifactID}},
				{"secondary", core.OpenApprovalAsksStatementForTest, []string{verification.Artifact.ID}, []string{verification.Artifact.ID}},
				{"both repeated", core.OpenApprovalAsksStatementForTest,
					[]string{verification.Artifact.ID, issue.PrimaryArtifactID, verification.Artifact.ID, issue.PrimaryArtifactID},
					[]string{issue.PrimaryArtifactID, verification.Artifact.ID}},
				{"wide secondary repeated", core.OpenApprovalAsksStatementForTest,
					wide(verification.Artifact.ID, verification.Artifact.ID), []string{verification.Artifact.ID}},
				{"wide both repeated", core.OpenApprovalAsksStatementForTest,
					wide(verification.Artifact.ID, issue.PrimaryArtifactID, verification.Artifact.ID),
					[]string{issue.PrimaryArtifactID, verification.Artifact.ID}},
				{"gate secondary", inboxsql.GateOpenAsks, []string{issue.Key, issue.Key, "ACME-999999"}, []string{verification.Artifact.ID}},
				{"gate missing", inboxsql.GateOpenAsks, []string{"ACME-999999"}, nil},
			} {
				want := map[string]core.OpenApprovalRequestForTest{}
				if open {
					for _, id := range targets.matches {
						for _, document := range documents {
							if document.ArtifactID == id {
								expected := *core.NewOpenApprovalRequestForTest(core.OpenApprovalRequestFieldsForTest{Id: ask.ID, Author: ask.Author, WaitingOn: turn})
								(*core.OpenApprovalRequestAskedForTest(&expected)) = documents
								if len(documents) > 1 {
									(*core.OpenApprovalRequestDocumentsForTest(&expected)) = documents
								}
								want[id] = expected
							}
						}
					}
				}
				got := historicalApprovalRequests(t, plan.database, targets.statement, targets.arguments)
				if !reflect.DeepEqual(got, want) {
					t.Errorf("%s / %s / %s: requests = %#v, want %#v", name, plan.name, targets.name, got, want)
				}
			}
		}
	}

	opened := request(false)
	check("one document", opened, "human", opened.Approval.Documents, true)
	spec := apitest.UploadDocument(t, world.Handler, owner, "spec.md", "# Spec\n\nReview the second version.\n")
	specMoved := append([]model.AskApprovalDocument(nil), opened.Approval.Documents...)
	specMoved[0].Version = spec.Version.Number
	check("spec version moved", opened, "agent", specMoved, true)
	expanded := request(true)
	if expanded.ID != opened.ID {
		t.Fatalf("expanded request = %s, want original %s", expanded.ID, opened.ID)
	}
	check("two documents", expanded, "human", expanded.Approval.Documents, true)
	moved := apitest.UploadDocument(t, world.Handler, owner, "verification.md", "# Verification\n\nTwo.\n")
	documents := append([]model.AskApprovalDocument(nil), expanded.Approval.Documents...)
	documents[1].Version = moved.Version.Number
	check("secondary version moved", expanded, "agent", documents, true)
	handedBack := request(true)
	check("version handback", handedBack, "human", handedBack.Approval.Documents, true)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, owner+"/comments", map[string]any{
		"body": "Please check the rollback too.", "ask_id": opened.ID,
	}, "alice")
	check("human reply", handedBack, "agent", handedBack.Approval.Documents, true)
	handedBack = request(true)
	check("reply handback", handedBack, "human", handedBack.Approval.Documents, true)
	apitest.AsOfWrite(t, world.Handler, http.MethodPost, "/api/v1/asks/"+opened.ID+"/answer",
		map[string]any{
			"selected": []string{"Request changes"}, "text": "Include the rollback.",
			"expected_edited_at": handedBack.EditedAt,
		}, "alice")
	check("answered", handedBack, "", handedBack.Approval.Documents, false)
	facts.LetRowsDiffer(t, database.Pool)
	if tag, err := database.Pool.Exec(context.Background(), `update asks set state = 'open', answer = null where id = $1`, opened.ID); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("reopen only the request row: affected=%d error=%v", tag.RowsAffected(), err)
	}
	check("row open but node answered", handedBack, "", handedBack.Approval.Documents, false)
}
