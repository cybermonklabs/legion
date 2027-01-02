//go:build testhooks

package inbox_test

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/labelfold"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type gateSeed struct {
	project, parent    string
	gated              bool
	spec, verification string
}

type gateSeededLine struct {
	step, document, state string
	latest                int
}

type gateSeeded struct {
	issue model.Issue
	lines []gateSeededLine
}

func seedGateIssue(t *testing.T, handler http.Handler, seed gateSeed, title string) gateSeeded {
	t.Helper()
	input := map[string]any{"project": seed.project, "title": title, "spec": "# Spec\n\n" + title + ".\n"}
	if seed.parent != "" {
		input["parent"] = seed.parent
	}
	issue := apitest.AsOfIssue(t, handler, input)
	document := func(step, name, state string) gateSeededLine {
		line := gateSeededLine{step: step, state: state}
		if state == "" {
			return line
		}
		line.document, line.latest = issue.PrimaryArtifactID, 1
		if name != "" {
			line.document = testserver.UploadIssueDocument(t, handler, issue.Key, name, "# Document\n\n"+title+".\n").ID
		}
		switch state {
		case "approved", "stale":
			apitest.ReviewDocument(t, handler, line.document, "alice", "approved", "")
		case "changes_requested":
			apitest.ReviewDocument(t, handler, line.document, "alice", state, "Name the rollback path.")
		}
		if state == "stale" {
			apitest.ReviseDocument(t, handler, line.document, title+".", "A later paragraph.", 2)
			line.latest = 2
		}
		return line
	}
	verification := document(model.GatedStepCriteria, "verification.md", seed.verification)
	primary := document(model.GatedStepSpec, "", seed.spec)
	if seed.spec == "awaiting" {
		response := apitest.SessionRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests", map[string]any{
			"actor": apitest.SessionActor(), "summary": "The spec is ready to read.", "include_verification": seed.verification == "awaiting",
		})
		apitest.RequireGateStatus(t, response, http.StatusCreated)
	} else {
		apitest.CreateIssueAsk(t, handler, issue.Key, "What does the reader need to check for "+title+"?")
	}
	if seed.gated {
		return gateSeeded{issue: issue, lines: []gateSeededLine{primary, verification}}
	}
	primary.step = ""
	return gateSeeded{issue: issue, lines: []gateSeededLine{primary}}
}

func seedGateReply(t *testing.T, handler http.Handler, issue, kind string) string {
	t.Helper()
	owner := "/api/v2/issues/" + issue
	switch kind {
	case "ask":
		asked := apitest.DispatchRequest(t, handler, http.MethodPost, owner+"/asks", map[string]any{
			"question": "May it ship?", "options": []map[string]string{{"label": "Yes"}, {"label": "No"}},
		}, "alice")
		apitest.RequireGateStatus(t, asked, http.StatusCreated)
		id := apitest.DecodeBody[model.Ask](t, asked).ID
		apitest.AnswerAskV2(t, handler, id, "bob", map[string]any{"selected": []string{"Yes"}})
		return id
	case "message":
		root := apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "Ready to ship?"}, "alice")
		apitest.CreateIssueMessage(t, handler, issue, map[string]any{"body": "Ready.", "in_reply_to": root.ID}, "bob")
		return root.ID
	case "comment":
		root := apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "Ready to ship?"}, "alice")
		apitest.CreateThreadComment(t, handler, issue, map[string]any{"body": "Ready.", "reply_to": root.ID}, "bob")
		return root.ID
	default:
		t.Fatalf("unknown gate fixture row kind %q", kind)
		return ""
	}
}

func readIssueApprovalGate(t *testing.T, handler http.Handler, key string) json.RawMessage {
	t.Helper()
	read := func(target string) json.RawMessage {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		apitest.RequireGateStatus(t, response, http.StatusOK)
		_, documents := apitest.DecodeBody[map[string]json.RawMessage](t, response)["artifacts"]
		if left := strings.Contains(target, "exclude=artifacts"); documents == left {
			t.Fatalf("GET %s: answers artifacts = %t, want %t", target, documents, !left)
		}
		return apitest.DecodeBody[apitest.GateReadRow](t, response).Gate
	}
	gate := read("/api/v1/issues/" + key)
	for _, query := range []string{"?include=approval_gate", "?exclude=artifacts&include=approval_gate"} {
		target := "/api/v2/issues/" + key + query
		if got := read(target); !bytes.Equal(got, gate) {
			t.Fatalf("GET %s: gate = %s, want the /api/v1 read's %s", target, got, gate)
		}
	}
	return gate
}

func requireSeededGate(t *testing.T, surface string, seeded gateSeeded, gate json.RawMessage) {
	t.Helper()
	var lines []displaymodel.ApprovalGateLine
	if err := json.Unmarshal(gate, &lines); err != nil {
		t.Fatalf("%s: %s has no readable gate: %v, body %s", surface, seeded.issue.Key, err, gate)
	}
	got := make([]gateSeededLine, len(lines))
	for index, line := range lines {
		got[index].step = line.Step
		if line.ArtifactID != nil {
			got[index].document = *line.ArtifactID
		}
		if line.Approval != nil {
			got[index].state = line.Approval.State
			got[index].latest = line.Approval.LatestVersion
		}
	}
	if !slices.Equal(got, seeded.lines) {
		t.Fatalf("%s: %s gate = %+v, want %+v", surface, seeded.issue.Key, got, seeded.lines)
	}
}

func createGateProjects(t *testing.T, handler http.Handler, database *store.Store) {
	t.Helper()
	apitest.CreateReferenceAPIProject(t, handler, "GATE")
	apitest.SetGatedSteps(t, database, "GATE", []string{model.GatedStepSpec, model.GatedStepCriteria})
	apitest.CreateReferenceAPIProject(t, handler, "FREE")
}

// Each surface reads the same kinds at 3 and 12 rows, including an answer row in the Replies
// page. Every row's gate has the expected steps and states, and exactly the issue read's bytes.
// Count both individual statements and round trips so an N+1 read fails even inside one batch.
func TestTheInboxReadsCarryTheGateInAFixedNumberOfStatements(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, database := testserver.TracedIssueReadOptions(t, counter)
	handler, _, _ := testserver.NewTestServer(t, options)
	createGateProjects(t, handler, database)

	seeded := map[string]gateSeeded{}
	kindOf := map[string]string{}
	var threads []apitest.MarkedV2
	add := func(seed gateSeed, title, kind string) string {
		t.Helper()
		item := seedGateIssue(t, handler, seed, title)
		key := item.issue.Key
		seeded[key], kindOf[key] = item, kind
		if kind == "message" {
			kindOf[key] = "comment"
		}
		threads = append(threads, apitest.ThreadV2(seedGateReply(t, handler, key, kind)))
		return key
	}
	add(gateSeed{project: "FREE", spec: "approved"}, "An approved spec", "comment")
	root := add(gateSeed{project: "GATE", gated: true, spec: "awaiting", verification: "awaiting"},
		"A root under request", "ask")
	add(gateSeed{project: "GATE", parent: root, spec: "changes_requested"}, "A child sent back", "message")

	type sent struct {
		trips, batched, statements []string
	}
	read := func() map[string]sent {
		t.Helper()
		issueGates := map[string]json.RawMessage{}
		for key, want := range seeded {
			gate := readIssueApprovalGate(t, handler, key)
			requireSeededGate(t, "issue detail", want, gate)
			issueGates[key] = gate
		}
		counts := map[string]sent{}
		readPage := func(target string, kinds ...string) {
			t.Helper()
			rows := apitest.GateRows(t, apitest.CountedGet(t, handler, target), target)
			trips, batched := counter.TakeBatched()
			statements := slices.Clone(batched)
			for _, trip := range trips {
				if !strings.HasPrefix(trip, "batch of ") {
					statements = append(statements, trip)
				}
			}
			counts[target] = sent{trips, batched, statements}
			if len(rows) != len(seeded) {
				t.Fatalf("GET %s returned %d rows, want %d", target, len(rows), len(seeded))
			}
			seen := map[string]bool{}
			seenKinds := map[string]bool{}
			for _, row := range rows {
				if row.Issue == nil {
					t.Fatalf("GET %s returned a row without an issue: %+v", target, row)
				}
				key := row.Issue.Key
				if _, ok := seeded[key]; !ok || seen[key] {
					t.Fatalf("GET %s returned an unexpected or repeated issue %s", target, key)
				}
				seen[key], seenKinds[row.Kind] = true, true
				requireSeededGate(t, target, seeded[key], row.Gate)
				if !bytes.Equal(row.Gate, issueGates[key]) {
					t.Fatalf("GET %s: %s gate = %s; issue detail answered %s", target, key, row.Gate, issueGates[key])
				}
			}
			if len(seenKinds) != len(kinds) {
				t.Fatalf("GET %s returned kinds %v, want %v", target, seenKinds, kinds)
			}
			for _, kind := range kinds {
				if !seenKinds[kind] {
					t.Fatalf("GET %s returned no %q row", target, kind)
				}
			}
		}
		readPage("/api/v2/me/inbox?waiting_on=anyone", "question", "approval")
		readPage("/api/v2/me/threads?state=inbox", "ask", "comment")
		if got := testserver.DismissV2(t, handler, database, "alice", threads...); got != len(threads) {
			t.Fatalf("dismissed %d threads, want %d", got, len(threads))
		}
		readPage("/api/v2/me/threads?state=dismissed", "ask", "comment")
		if got := apitest.RestoreV2(t, handler, "alice", threads...); got != len(threads) {
			t.Fatalf("restored %d threads, want %d", got, len(threads))
		}
		return counts
	}

	three := read()
	add(gateSeed{project: "FREE", spec: "draft"}, "A spec nobody asked about", "comment")
	add(gateSeed{project: "FREE", spec: "awaiting", verification: "draft"}, "An ungated spec under request", "ask")
	add(gateSeed{project: "FREE", spec: "changes_requested", verification: "approved"}, "An ungated spec sent back", "message")
	add(gateSeed{project: "GATE", gated: true, spec: "draft"}, "A root nobody asked about", "comment")
	add(gateSeed{project: "GATE", gated: true, spec: "approved", verification: "approved"}, "A root approved on all steps", "ask")
	add(gateSeed{project: "GATE", gated: true, spec: "awaiting", verification: "approved"}, "A root whose spec waits", "message")
	add(gateSeed{project: "GATE", gated: true, spec: "stale", verification: "changes_requested"}, "A root changed after approval", "comment")
	add(gateSeed{project: "GATE", parent: root, spec: "approved"}, "An approved child", "ask")
	add(gateSeed{project: "GATE", parent: root, spec: "draft", verification: "draft"}, "A child nobody asked about", "message")
	twelve := read()
	for target, small := range three {
		large := twelve[target]
		if len(small.statements) != len(large.statements) || len(small.trips) != len(large.trips) {
			t.Fatalf("GET %s: 3 rows took %d statements in %d round trips; 12 rows took %d statements in %d round trips, want the same",
				target, len(small.statements), len(small.trips), len(large.statements), len(large.trips))
		}
		t.Logf("GET %s: 3 and 12 rows each took %d statements in %d round trips", target, len(small.statements), len(small.trips))
	}
	for key, kind := range kindOf {
		for _, route := range []string{"/api/v1/me/replies", "/api/v2/me/threads"} {
			target := route + "?state=inbox&issue=" + key
			response := apitest.CountedGet(t, handler, target)
			apitest.RequireGateStatus(t, response, http.StatusOK)
			body := apitest.DecodeBody[struct {
				Rows  []apitest.GateReadRow `json:"rows"`
				Items []apitest.GateReadRow `json:"items"`
			}](t, response)
			rows := append(body.Rows, body.Items...)
			trips, batched := counter.TakeBatched()
			if len(rows) != 1 || rows[0].Kind != kind {
				t.Fatalf("GET %s returned %+v, want one %q row", target, rows, kind)
			}
			sent := slices.Contains(batched, inboxsql.PageCheckIns) || slices.Contains(trips, inboxsql.PageCheckIns)
			if want := kind == "comment"; sent != want {
				t.Fatalf("GET %s, a page of one %s thread, sent the check-in lookup: %v, want %v", target, kind, sent, want)
			}
		}
	}
}

func TestTheInboxGateReadsOneReviewPerDocumentWithHistory(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	createGateProjects(t, handler, database)
	seeded := seedGateIssue(t, handler, gateSeed{
		project: "GATE", gated: true, spec: "draft", verification: "draft",
	}, "Two gate documents with review histories")
	documents := make([]string, 0, len(seeded.lines))
	for _, line := range seeded.lines {
		documents = append(documents, line.document)
	}
	const history = 1000
	apitest.SeedExec(t, database, "a long review history per gate document", `
		insert into artifact_reviews (artifact_id, version, state, actor, event_seq)
		select d.id::uuid, 1, 'approved', '{"kind":"user","id":"alice"}', n
		from unnest($1::text[]) as d(id) cross join generate_series(1, $2::int) as series(n)
	`, documents, history)
	if err := testdb.ExecSetupMaintenance(t.Context(), database.Pool, `analyze artifact_reviews`); err != nil {
		t.Fatalf("seed review statistics: %v", err)
	}

	ctx := t.Context()
	connection, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the connection for the gate plans: %v", err)
	}
	defer connection.Release()
	generic := func(name, statement string) json.RawMessage {
		return explaintest.AnalyzedGenericPlan(t, ctx, connection, name, statement,
			[]string{"text[]"}, []string{"array['" + seeded.issue.Key + "']::text[]"})
	}
	want := float64(len(documents))
	check := func(t testing.TB, name string, plan json.RawMessage) {
		t.Helper()
		nodes := explaintest.Nodes(t, plan)
		var visits, rows float64
		for _, node := range nodes {
			if node.Relation == "artifact_reviews" && strings.HasSuffix(node.Type, " Scan") {
				visits += node.Loops
				rows += rowsVisitedByScan(node)
			}
		}
		t.Logf("%s: %.0f review rows read in %.0f visits with %d reviews per document", name, rows, visits, history)
		if rows != want {
			t.Errorf("%s: want one review read per document; read %.0f in %.0f visits:\n%s",
				name, rows, visits, plan)
		}
		if top := nodes[0]; top.Rows*top.Loops != want {
			t.Errorf("%s: answered %.0f reviews, want %.0f", name, top.Rows*top.Loops, want)
		}
	}
	custom := explaintest.AnalyzedPlanUnder(t, ctx, connection, inboxsql.GateReviews, nil, []string{seeded.issue.Key})
	check(t, "custom plan", custom)
	check(t, "generic plan", generic("gate_reviews", inboxsql.GateReviews))

	control := generic("gate_reviews_control", inboxsql.GateArtifactsTerms+core.LatestReviewsSelectForTest+
		`array(select id from gate_artifacts where kind = 'doc')`+core.LatestReviewsOrderForTest)
	top := explaintest.Nodes(t, control)[0]
	if top.Rows*top.Loops != want {
		t.Fatalf("the DISTINCT ON control answered %.0f reviews, want %.0f like the gate", top.Rows*top.Loops, want)
	}
	explaintest.RequireControlFails(t, "gate reviews", "DISTINCT ON", "reading the history from reading only the newest review",
		control, func(t testing.TB) { check(t, "DISTINCT ON control", control) })
}

// If this test fails because it is brittle, delete it.
func TestTheRepliesPageBatchesGateAndStoredSessionTitlesTogether(t *testing.T) {
	t.Parallel()
	counter := &testserver.RoundTrips{}
	options, database := testserver.TracedIssueReadOptions(t, counter)
	seed := testserver.SeedInboxReadOn(t, options)
	const target = "/api/v2/me/threads?kind=reply,agent&state=inbox&limit=10"
	const titleQuery = "from session_titles "
	read := func(target string) (apitest.MyThreadsV2, []string, []string) {
		t.Helper()
		response := apitest.CountedGet(t, seed.Handler, target)
		apitest.RequireGateStatus(t, response, http.StatusOK)
		trips, batched := counter.TakeBatched()
		return apitest.DecodeBody[apitest.MyThreadsV2](t, response), trips, batched
	}
	details := func(trips, batched, want []string, labeled bool) []string {
		t.Helper()
		extra := 0
		if labeled {
			if len(batched) == 0 || batched[len(batched)-1] != labelfold.IssueLabelsQuery {
				t.Fatalf("want the page's details batch to end with the statement of its issues' labels; got %q", batched)
			}
			batched, extra = batched[:len(batched)-1], 1
		}
		if len(batched) < len(want)+1 || !slices.Equal(batched[len(batched)-len(want)-1:len(batched)-1], want) ||
			!strings.Contains(batched[len(batched)-1], titleQuery) {
			t.Fatalf("want the page's details batch to end with %q and the title statement; got %q", want, batched)
		}
		var batches []string
		for _, trip := range trips {
			if strings.Contains(trip, titleQuery) {
				t.Fatalf("the title lookup ran on its own: %q", trips)
			}
			if strings.HasPrefix(trip, "batch of ") {
				batches = append(batches, trip)
			}
		}
		if len(batches) != 2 || batches[1] != "batch of "+strconv.Itoa(len(want)+1+extra)+" statements" {
			t.Fatalf("want the page's batch and one details batch of %d statements, got %q", len(want)+1+extra, trips)
		}
		return slices.DeleteFunc(trips, func(sql string) bool { return strings.HasPrefix(sql, "batch of ") })
	}
	mixed := func(name string) []string {
		t.Helper()
		page, trips, batched := read(target)
		agent := slices.IndexFunc(page.Items, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == seed.Agent })
		issue := slices.IndexFunc(page.Items, func(row displaymodel.MyReplyRow) bool { return row.ThreadID == seed.First })
		if agent < 0 || page.Items[agent].Session == nil || page.Items[agent].Session.Name != name ||
			issue < 0 || len(page.Items[issue].ApprovalGate) == 0 {
			t.Fatalf("want the titled Agent row %q and an issue row with its gate: %+v", name, page.Items)
		}
		return details(trips, batched, []string{inboxsql.MyReplyAnswers, inboxsql.GateReviews, inboxsql.GateOpenAsks,
			inboxsql.GateVersions, inboxsql.PageCheckIns}, true)
	}
	mixed("s1")
	const title = "The canary checker"
	apitest.SeedExec(t, database, "the Agent session's stored title",
		`insert into session_titles (session_id, title, titled_at) values ('s1', $1, now())`, title)
	withoutBatch := mixed(title)

	empty, trips, batched := read(target + "&offset=10")
	if total := apitest.ThreadsTotalV2(t, empty); len(empty.Items) != 0 || total == 0 {
		t.Fatalf("want an empty cut of a mixed list: rows=%d total=%d", len(empty.Items), total)
	}
	if unbatched := details(trips, batched, []string{inboxsql.MyReplyAnswers}, false); !slices.Equal(unbatched, withoutBatch) {
		t.Fatalf("the empty cut of a mixed list must read no gate and send what the full page sends besides: trips=%q, want %q",
			unbatched, withoutBatch)
	}
}

func TestAnIssueUnderAnIssueOfAnotherProjectIsARootOfItsOwnProjectsGate(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	createGateProjects(t, handler, database)
	elsewhere := seedGateIssue(t, handler, gateSeed{project: "FREE", spec: "approved"}, "A parent in another project")
	own := seedGateIssue(t, handler, gateSeed{project: "GATE", gated: true, spec: "approved", verification: "approved"}, "A parent in its own project")
	cases := []gateSeeded{
		elsewhere, own,
		seedGateIssue(t, handler, gateSeed{project: "GATE", parent: elsewhere.issue.Key, gated: true, spec: "awaiting", verification: "draft"}, "A root under another project's issue"),
		seedGateIssue(t, handler, gateSeed{project: "GATE", parent: own.issue.Key, spec: "changes_requested", verification: "draft"}, "A child under its own project's issue"),
		seedGateIssue(t, handler, gateSeed{project: "FREE", parent: own.issue.Key, spec: "draft"}, "An ungated issue under the gating project's issue"),
	}
	issueGates := map[string]json.RawMessage{}
	for _, want := range cases {
		key := want.issue.Key
		seedGateReply(t, handler, key, "comment")
		gate := readIssueApprovalGate(t, handler, key)
		requireSeededGate(t, "issue detail", want, gate)
		issueGates[key] = gate
	}
	for _, target := range []string{"/api/v2/me/inbox?waiting_on=anyone", "/api/v2/me/threads?state=inbox"} {
		rows := apitest.GateRows(t, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), target)
		if len(rows) != len(cases) {
			t.Fatalf("GET %s returned %d rows, want %d", target, len(rows), len(cases))
		}
		seen := map[string]bool{}
		for _, row := range rows {
			if row.Issue == nil {
				t.Fatalf("GET %s returned a row with no issue: %+v", target, row)
			}
			key := row.Issue.Key
			if want := issueGates[key]; seen[key] || want == nil || !bytes.Equal(row.Gate, want) {
				t.Fatalf("GET %s: %s's gate = %s, want %s once", target, key, row.Gate, want)
			}
			seen[key] = true
		}
	}
}

func TestOnlyIssueRowsInTheInboxAndDismissedCarryApprovalGates(t *testing.T) {
	t.Parallel()
	seed := testserver.SeedInboxRead(t)
	handler := seed.Handler
	document := testserver.CreateProjectDocument(t, handler, "TEST", "Checklist", "# Checklist\n\nOne check.\n")
	projectAsk := apitest.CreateSnoozeAsk(t, handler, "/api/v2/artifacts/"+document.ID+"/asks", "Is the check current?")
	issueAsk := apitest.CreateIssueAsk(t, handler, seed.FirstIssue, "Is the issue ready?")
	askRows := apitest.GateRows(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil, "alice"), "/api/v2/me/inbox")
	if len(askRows) != 2 {
		t.Fatalf("Inbox has %d asks, want one of a project document and one of an issue", len(askRows))
	}
	wantAsks := map[string]bool{projectAsk: false, issueAsk: true}
	for _, row := range askRows {
		want, held := wantAsks[row.ID]
		delete(wantAsks, row.ID)
		if !held || (row.Gate != nil) != want {
			t.Errorf("unexpected Inbox ask or gate: %s/%s has gate %s", row.Kind, row.ID, row.Gate)
		}
	}
	read := func(state string, want map[string]bool) {
		t.Helper()
		target := "/api/v2/me/threads?kind=reply,agent&state=" + state
		rows := apitest.GateRows(t, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), target)
		if len(rows) != len(want) {
			t.Fatalf("GET %s returned %d rows, want %d", target, len(rows), len(want))
		}
		for _, row := range rows {
			gate, held := want[row.ThreadID]
			delete(want, row.ThreadID)
			if !held || (row.Gate != nil) != gate {
				t.Errorf("GET %s: unexpected row or gate: %s/%s has gate %s", target, row.Kind, row.ThreadID, row.Gate)
			}
		}
	}
	read("unread", map[string]bool{seed.First: false, seed.Second: false, seed.Other: false, seed.Document: false, seed.Agent: false})
	read("inbox", map[string]bool{seed.First: true, seed.Second: true, seed.Other: true, seed.Document: false, seed.Agent: false})
	if n := testserver.DismissV2(t, handler, seed.Database, "alice", apitest.ThreadV2(seed.First), apitest.ThreadV2(seed.Document), apitest.MessageV2(seed.Agent)); n != 3 {
		t.Fatalf("dismissed %d threads, want an issue, a project document and an Agent thread", n)
	}
	read("dismissed", map[string]bool{seed.First: true, seed.Document: false, seed.Agent: false})
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+seed.FirstIssue, nil, "alice")
	apitest.RequireGateStatus(t, response, http.StatusOK)
	if gate := apitest.DecodeBody[apitest.GateReadRow](t, response).Gate; gate != nil {
		t.Errorf("v2 issue detail answered approval_gate %s, want the key absent", gate)
	}
}

func TestMyRepliesApprovalGatesUseThePageSnapshot(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	commits := storetest.NewCommitBetweenReads("from user_threads u")
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{Store: storetest.TracedStore(t, database, batchedCommitBetweenReads{commits})})
	const project = "SNAP"
	apitest.CreateReferenceAPIProject(t, handler, project)
	seeded := seedGateIssue(t, handler, gateSeed{project: project, spec: "draft"}, "A gate that moves between reads")
	seedGateReply(t, handler, seeded.issue.Key, "comment")
	commits.Arm(func() {
		if _, err := database.Pool.Exec(t.Context(), `update projects set gated_steps = $1 where key = $2`,
			[]string{model.GatedStepCriteria}, project); err != nil {
			t.Fatalf("change the gate after reading the reply row: %v", err)
		}
	})
	const target = "/api/v2/me/threads?state=inbox"
	read := func() json.RawMessage {
		t.Helper()
		rows := apitest.GateRows(t, apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice"), target)
		if len(rows) != 1 || rows[0].Issue == nil || rows[0].Issue.Key != seeded.issue.Key {
			t.Fatalf("GET %s: rows = %+v, want the reply row of %s", target, rows, seeded.issue.Key)
		}
		return rows[0].Gate
	}
	during := read()
	if !commits.Fired() {
		t.Fatal("the gate update did not commit between the page read and its gate read")
	}
	requireSeededGate(t, "read that started before the gate changed", seeded, during)
	seeded.lines = []gateSeededLine{{step: model.GatedStepCriteria}}
	requireSeededGate(t, "next read", seeded, read())
}

type batchedCommitBetweenReads struct{ *storetest.CommitBetweenReads }

func (batchedCommitBetweenReads) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (c batchedCommitBetweenReads) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	ctx = c.TraceQueryStart(ctx, conn, pgx.TraceQueryStartData{SQL: data.SQL, Args: data.Args})
	c.TraceQueryEnd(ctx, conn, pgx.TraceQueryEndData{CommandTag: data.CommandTag, Err: data.Err})
}

func (batchedCommitBetweenReads) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A stored list that holds the retired `decisions` step reads without it in the gate, as every
// read of a stored list does (gatedStepsWithout): the issue read and the Inbox draw no line of
// that step, and a list of that step alone gates the spec.
func TestTheApprovalGateReadsAStoredListWithoutTheDecisionsStep(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	for _, held := range []struct {
		project string
		stored  []string
	}{
		{"GATEHELD", []string{inboxsql.RetiredDecisionsStep, model.GatedStepSpec, model.GatedStepCriteria}},
		{"GATEALONE", []string{inboxsql.RetiredDecisionsStep}},
	} {
		apitest.CreateReferenceAPIProject(t, handler, held.project)
		if _, err := database.Pool.Exec(t.Context(), `update projects set gated_steps = $1 where key = $2`, held.stored, held.project); err != nil {
			t.Fatalf("store %v on %s as the release before published it: %v", held.stored, held.project, err)
		}
		seeded := seedGateIssue(t, handler, gateSeed{project: held.project, gated: true, spec: "draft", verification: "draft"},
			"A root of a project that stores "+strings.Join(held.stored, ", "))
		if len(held.stored) == 1 {
			seeded.lines = seeded.lines[:1]
		}
		requireSeededGate(t, "issue detail", seeded, readIssueApprovalGate(t, handler, seeded.issue.Key))
		rows := apitest.GateRows(t, apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/inbox?waiting_on=anyone", nil, "alice"), "/api/v2/me/inbox")
		row := slices.IndexFunc(rows, func(row apitest.GateReadRow) bool { return row.Issue != nil && row.Issue.Key == seeded.issue.Key })
		if row < 0 {
			t.Fatalf("the Inbox holds no row of %s: %+v", seeded.issue.Key, rows)
		}
		requireSeededGate(t, "Inbox", seeded, rows[row].Gate)
	}
}

func TestWorkflowSnapshotShowsTheCurrentRequiredApprovalGate(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	const project = "WFGATE"
	apitest.CreateReferenceAPIProject(t, handler, project)
	root := seedGateIssue(t, handler, gateSeed{project: project, spec: "draft"}, "Workflow gate root").issue
	child := seedGateIssue(t, handler, gateSeed{project: project, parent: root.Key, spec: "draft"}, "Workflow gate child").issue

	type citation struct {
		ArtifactID string `json:"artifact_id"`
		Name       string `json:"name"`
		Version    int    `json:"version"`
		Approved   bool   `json:"approved"`
	}
	type approval struct {
		Required bool       `json:"required"`
		Approved bool       `json:"approved"`
		Revision int64      `json:"revision"`
		Cited    []citation `json:"cited"`
	}
	readApproval := func(key string) approval {
		t.Helper()
		response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/issues/"+key+"/workflow", nil, "alice")
		apitest.RequireGateStatus(t, response, http.StatusOK)
		answer := apitest.DecodeBody[struct {
			Approval *approval `json:"approval"`
		}](t, response)
		if answer.Approval == nil {
			t.Fatalf("the workflow snapshot for %s omitted approval: %s", key, response.Body.String())
		}
		return *answer.Approval
	}

	before := readApproval(root.Key)
	if before.Required || !before.Approved || before.Cited == nil || len(before.Cited) != 0 {
		t.Fatalf("the informational spec became a gate: %+v", before)
	}

	apitest.SetGatedSteps(t, database, project, []string{model.GatedStepCriteria})
	missing := readApproval(root.Key)
	if !missing.Required || missing.Approved || len(missing.Cited) != 0 || missing.Revision <= before.Revision {
		t.Fatalf("the new gate without a Verification document = %+v, before %+v", missing, before)
	}
	if got := readApproval(child.Key); got.Required || !got.Approved || len(got.Cited) != 0 {
		t.Fatalf("the same-project child took its root's approval gate: %+v", got)
	}

	doc := testserver.UploadIssueDocument(t, handler, root.Key, "verification.md", "# Verification\n\nExercise the changed route.\n")
	apitest.ReviewDocument(t, handler, doc.ID, "alice", "approved", "")
	standing := readApproval(root.Key)
	if !standing.Required || !standing.Approved || standing.Revision <= missing.Revision ||
		!slices.Equal(standing.Cited, []citation{{ArtifactID: doc.ID, Name: doc.Name, Version: 1, Approved: true}}) {
		t.Fatalf("the standing approval = %+v, previous %+v", standing, missing)
	}

	apitest.ReviseDocument(t, handler, doc.ID, "Exercise the changed route.", "Exercise the changed route and its refusal.", 2)
	stale := readApproval(root.Key)
	if !stale.Required || stale.Approved || stale.Revision <= standing.Revision ||
		!slices.Equal(stale.Cited, []citation{{ArtifactID: doc.ID, Name: doc.Name, Version: 2}}) {
		t.Fatalf("after editing the approved document, got %+v, previous %+v", stale, standing)
	}
}
