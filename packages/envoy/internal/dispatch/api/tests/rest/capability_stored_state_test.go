//go:build testhooks

package rest_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/issues/issuekit"
)

func TestNewLinksBesideAsManyAsABodyHoldsAreDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	person := rig.Class(t, "person-broker")
	nearTheBound := func(status int) apitest.MatrixWant {
		return apitest.MatrixWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: "REQUEST_TOO_LARGE", Status: status}
	}
	for _, row := range []struct {
		issue string
		held  int
		want  apitest.MatrixWant
	}{
		{apitest.CapabilityTitled, 0, apitest.WantAllowed()},
		{apitest.CapabilityPriorityTwo, 20, apitest.WantAllowed()},
		{apitest.CapabilityControlled, 980, nearTheBound(http.StatusOK)},
		{apitest.CapabilityKeyedPriority, 1100, nearTheBound(http.StatusRequestEntityTooLarge)},
	} {
		name := fmt.Sprintf("a link beside the %d that %s holds", row.held, row.issue)
		sent := make([]any, 0, row.held+1)
		for index := range row.held {
			sent = append(sent, map[string]any{"url": fmt.Sprintf("https://example.com/%s/%04d/%s", row.issue, index, strings.Repeat("x", 980)), "kind": "url"})
		}
		for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
			apitest.SeedExec(t, twin.Database, name, `insert into issue_external_links (issue_key, url, kind)
				select $1::text, format('https://example.com/%s/%s/%s', $1::text, lpad(nth::text, 4, '0'), repeat('x', 980)), 'url' from generate_series(0, $2::integer - 1) nth`,
				row.issue, row.held)
		}
		added := "https://example.com/added/" + row.issue
		step := apitest.OneStep(t, name, rig.Ask(t, person, "dispatch_issue_update", map[string]string{"issue": row.issue}, map[string]any{"external_links": []any{added}}).Answer)
		if step.Verdict != row.want.Verdict || step.Reason != row.want.Reason || step.Code != row.want.Code {
			t.Errorf("%s: the check answered %+v, want %s", name, step, row.want)
		}
		call := commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + row.issue,
			body: map[string]any{"external_links": append(sent, map[string]any{"url": added})}}.Serve(t, rig.Call, person)
		apitest.RequireStepAsCall(t, name, step, call, row.want)
	}
}

func leaveNoPeopleRow(t *testing.T, rig testserver.CapabilityRig) {
	t.Helper()
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "leave no people row", `delete from people where email = $1`, apitest.BrokerTestPerson)
		apitest.SeedExec(t, twin.Database, "leave no listing", `delete from project_access where principal = $1`, apitest.BrokerTestPerson)
		apitest.SeedExec(t, twin.Database, "leave no owned project", `update projects set owner = $1`, apitest.UnlistedPerson)
	}
}

func leaveNoPrivateProject(t *testing.T, rig testserver.CapabilityRig) {
	t.Helper()
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "leave no private project", `update projects set visibility = 'public'`)
		apitest.SeedExec(t, twin.Database, "and no switch to private that stands", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
			select project_key, max(revision) + 1, 'cancelled', 'alice', now() from project_privacy_preparations group by project_key`)
	}
}

func judgeWithNoPeopleRow(t *testing.T, name string, runs func(tool string) bool) {
	t.Helper()
	family := registeredCapabilityMatrixFamily(t, name)
	rig := newCapabilityMatrixRig(t, family, "writing-personal")
	leaveNoPeopleRow(t, rig.CapabilityRig)
	leaveNoPrivateProject(t, rig.CapabilityRig)
	for _, each := range family.cases {
		// These cases rest on a private project or on the people row.
		if !runs(each.tool) || strings.Contains(each.state, "private") || each.state == "no-default-assignee" ||
			matrixWantOf(each, rig.class).Reason == "TARGET_NOT_READABLE" {
			continue
		}
		if _, onIssue := each.targets["issue"]; onIssue && name == "uploads" {
			// The gate that refuses an upload to a closed issue reads the project by its name alone.
			each.want = matrixIssuesWant(apitest.MatrixWant{Verdict: "at-call", Reason: "TARGET_NOT_READABLE", Status: http.StatusNotFound, CallCode: "ISSUE_NOT_FOUND"}, nil)
		}
		rig.Run(t, each)
	}
}

func everyTool(string) bool { return true }

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnAsks(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	judgeWithNoPeopleRow(t, "asks", everyTool)
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnComments(t *testing.T) {
	fillCapabilityMatrixAlone(t, "comments")
	t.Parallel()
	judgeWithNoPeopleRow(t, "comments", everyTool)
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnDocuments(t *testing.T) {
	fillCapabilityMatrixAlone(t, "documents")
	t.Parallel()
	judgeWithNoPeopleRow(t, "documents", everyTool)
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnIssueCreates(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issue-creates")
	t.Parallel()
	judgeWithNoPeopleRow(t, "issue-creates", everyTool)
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnIssues(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	judgeWithNoPeopleRow(t, "issues", func(tool string) bool { return tool != "dispatch_issue_update" })
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnIssueUpdates(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	judgeWithNoPeopleRow(t, "issues", func(tool string) bool { return tool == "dispatch_issue_update" })
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnMessages(t *testing.T) {
	fillCapabilityMatrixAlone(t, "messages")
	t.Parallel()
	judgeWithNoPeopleRow(t, "messages", everyTool)
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnRecords(t *testing.T) {
	fillCapabilityMatrixAlone(t, "records")
	t.Parallel()
	judgeWithNoPeopleRow(t, "records", everyTool)
}

func TestAPersonWithNoPeopleRowIsJudgedAsOneWithARowOnUploads(t *testing.T) {
	fillCapabilityMatrixAlone(t, "uploads")
	t.Parallel()
	judgeWithNoPeopleRow(t, "uploads", everyTool)
}

func TestAnIssueIsReadForAPersonWithNoPeopleRowWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	personal := rig.Class(t, "writing-personal")
	leaveNoPeopleRow(t, rig)
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "link the issue to a GitHub issue", `insert into issue_external_links (issue_key, url, kind) values ($1, $2, 'github_issue')`,
			apitest.CapabilityTitled, issuekit.ExternalURLForTest("acme/matrix", "9"))
	}
	rename := map[string]any{"title": "Renamed by a person with no row"}
	requireRename := func(state string, want apitest.MatrixWant) {
		t.Helper()
		call := commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityTitled, body: rename}.Serve(t, rig.Call, personal)
		for _, issue := range []string{apitest.CapabilityTitled, "acme/matrix#9"} {
			name := issue + " " + state
			step := apitest.OneStep(t, name, rig.Ask(t, personal, "dispatch_issue_update", map[string]string{"issue": issue}, rename).Answer)
			if step.Verdict != want.Verdict || step.Reason != want.Reason || want.Verdict == "allowed" && step.Path != call.Path {
				t.Errorf("%s: the check answered %+v, want %s", name, step, want)
			}
			apitest.RequireStepAsCall(t, name, step, call, want)
		}
	}
	requireRename("beside a private project", wantTargetNotReadable())
	leaveNoPrivateProject(t, rig)
	requireRename("beside no private project", apitest.WantAllowed())
}

func askStateJudge(t *testing.T, rig testserver.CapabilityRig, class apitest.CredentialClass) func(ask, body string) core.CapabilityStepAnswerForTest {
	t.Helper()
	return itemRouteJudge(t, rig, class, "PUT /api/v2/asks/{id}/state")
}

func itemRouteJudge(t *testing.T, rig testserver.CapabilityRig, class apitest.CredentialClass, name string) func(id, body string) core.CapabilityStepAnswerForTest {
	t.Helper()
	var route *core.ApiRouteForTest
	for _, mounted := range api.ServerRoutesForTest(rig.Check.Served) {
		if mounted.Method+" "+mounted.Pattern == name {
			route = &mounted
		}
	}
	if route == nil {
		t.Fatalf("the table mounts no %s", name)
	}
	ctx := context.Background()
	tx, err := rig.Check.Database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the check's transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	var asked *http.Request
	api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, r *http.Request) { asked = r })(httptest.NewRecorder(), class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, nil))
	caller, err := testserver.CheckCaller(rig.Check.Served, asked)
	if err != nil {
		t.Fatalf("resolve the caller: %v", err)
	}
	if caller, err = core.RuleCallerWithViewerForTest(caller, ctx, tx); err != nil {
		t.Fatalf("read the projects its person reads: %v", err)
	}
	return func(id, body string) core.CapabilityStepAnswerForTest {
		t.Helper()
		step, err := api.ServerJudgeStepForTest(rig.Check.Served, ctx, tx, asked, caller, *requestkit.NewPlannedStepForTest(requestkit.PlannedStepFieldsForTest{
			Route: route, Path: strings.Replace(route.Pattern, "{id}", id, 1), Values: core.StepPathForTest{"id": id}, Body: []byte(body),
		}), core.JudgedRouteJudgeOfForTest(core.JudgedRoutesForTest[name]))
		if err != nil {
			t.Fatalf("judge %s of %s %s: %v", body, name, id, err)
		}
		return step
	}
}

func TestAnAnswerAndADeclineAreJudgedAsTheirCallInEachStateOfAnAsk(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, registeredCapabilityMatrixFamily(t, "asks"), "browser")
	rig, class := matrix.CapabilityRig, matrix.class
	judge := askStateJudge(t, rig, class)
	for _, row := range []struct {
		name, question, body string
		status               int
		code                 string
	}{
		{"a decline of an open ask that names an edit it never had", matrixAskFollow,
			`{"state":"declined","expected_edited_at":"2026-12-28T00:00:00Z"}`, http.StatusConflict, "ASK_EDITED"},
		{"a decline of an open ask", matrixAskFollow, `{"state":"declined"}`, http.StatusOK, ""},
		{"an answer of an open ask", matrixAskReword, `{"state":"answered","text":"West.","expected_edited_at":null}`, http.StatusOK, ""},
		{"an answer of an open ask that names a former answer", matrixAskResolveOpen,
			`{"state":"answered","text":"West.","expected_edited_at":null,"expected_answer_at":"2026-12-28T00:00:00Z"}`, http.StatusConflict, "ASK_ANSWER_CHANGED"},
		{"a decline of an answered ask with a stale revision", matrixAskAnswered,
			`{"state":"declined","expected_edited_at":"2026-12-28T00:00:00Z"}`, http.StatusConflict, "ASK_ANSWERED"},
		{"an answer of an answered ask that names no former answer", matrixAskAnswered,
			`{"state":"answered","text":"Another one.","expected_edited_at":null}`, http.StatusConflict, "ASK_ANSWERED"},
	} {
		ask := rig.RowID(t, matrixAskBy(row.question)["ask"])
		step := judge(ask, row.body)
		request := class.Request(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", json.RawMessage(row.body))
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := rig.Call.Serve(request)
		if response.Code != row.status {
			t.Errorf("%s: the call answered %d %s, want %d", row.name, response.Code, response.Body, row.status)
		}
		if row.status == http.StatusOK {
			if step.Verdict != requestkit.VerdictAllowedForTest {
				t.Errorf("%s: the check is %+v, and the call was taken", row.name, step)
			}
			continue
		}
		if refusal := apitest.GateRefusalOf(response); refusal.Code != row.code || step.Verdict != requestkit.VerdictDeniedForTest || step.Code != row.code {
			t.Errorf("%s: the check is %+v, and the call answered %d %s, want %s from both", row.name, step, response.Code, response.Body, row.code)
		}
	}
}

func TestAnEditOverWordsThatChangedIsJudgedAsItsCall(t *testing.T) {
	fillCapabilityMatrixAlone(t, "asks")
	t.Parallel()
	matrix := newCapabilityMatrixRig(t, registeredCapabilityMatrixFamily(t, "asks"), "browser")
	rig, class := matrix.CapabilityRig, matrix.class
	const comment = "ca5e0000-0000-4000-8000-000000000005"
	ask := rig.RowID(t, matrixAskBy(matrixAskReword)["ask"])
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'The words.')`,
			comment, apitest.CapabilityTitled, `{"kind":"user","id":"`+apitest.BrokerTestPerson+`"}`)
		apitest.SeedExec(t, twin.Database, "the comment's counter", `update comment_block_state set revision = 4 where comment_id = $1::uuid`, comment)
		apitest.SeedExec(t, twin.Database, "the ask's counter", `update ask_block_state set revision = 4 where ask_id = $1::uuid`, ask)
	}
	for _, row := range []struct{ route, path, id, field string }{
		{"PATCH /api/v2/comments/{id}", "/api/v2/comments/", comment, "body"},
		{"PATCH /api/v2/asks/{id}", "/api/v2/asks/", ask, "question"},
	} {
		judge := itemRouteJudge(t, rig, class, row.route)
		for _, sent := range []struct {
			revision string
			status   int
		}{{"3", http.StatusConflict}, {"4", http.StatusOK}} {
			body := fmt.Sprintf(`{%q:"Other words.","words_revision":%q}`, row.field, sent.revision)
			step := judge(row.id, body)
			response := rig.Call.Serve(class.Request(t, http.MethodPatch, row.path+row.id, json.RawMessage(body)))
			if response.Code != sent.status {
				t.Errorf("%s over revision %s answered %d %s, want %d", row.route, sent.revision, response.Code, response.Body, sent.status)
			}
			taken := sent.status == http.StatusOK && step.Verdict == requestkit.VerdictAllowedForTest
			refused := sent.status == http.StatusConflict && step.Verdict == requestkit.VerdictDeniedForTest && step.Code == "NODE_CHANGED"
			if !taken && !refused {
				t.Errorf("%s over revision %s: the check is %+v, and the call answered %d %s", row.route, sent.revision, step, response.Code, response.Body)
			}
		}
	}
}

func TestAnAnswerOfAnApproveOnlyTokenIsJudgedAsItsGateRefusesIt(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	const open, resolved, hidden, missing = "ca5e0000-0000-4000-8000-000000000001", "ca5e0000-0000-4000-8000-000000000002",
		"ca5e0000-0000-4000-8000-000000000003", "ca5e0000-0000-4000-8000-000000000004"
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "the asks", `insert into asks (id, issue_key, author, question, state, resolution)
			select id::uuid, issue_key, $1::jsonb, 'Which way?', state, resolution::jsonb from (values
				($2, $5, 'open', null),
				($3, $5, 'resolved', '{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-12-28T00:00:00Z"}'),
				($4, $6, 'open', null)) as ask(id, issue_key, state, resolution)`,
			apitest.IdPrefixAuthor, open, resolved, hidden, apitest.CapabilityTitled, apitest.CapabilityPrivateIssue)
	}
	class := rig.Class(t, "approve-only")
	judge := askStateJudge(t, rig, class)
	for ask, want := range map[string]string{open: "APPROVE_ONLY_TOKEN", resolved: "APPROVE_ONLY_TOKEN", hidden: "ASK_NOT_FOUND", missing: "ASK_NOT_FOUND"} {
		request := class.Request(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{"state": "answered", "text": "West."})
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := rig.Call.Serve(request)
		if code := apitest.GateRefusalOf(response).Code; code != want {
			t.Errorf("the answer of ask %s got %d %s, want %s", ask, response.Code, response.Body, want)
		}
		step := judge(ask, `{"state":"answered","text":"West."}`)
		if want == "ASK_NOT_FOUND" && step.Reason != requestkit.ReasonTargetNotReadableForTest || want != "ASK_NOT_FOUND" && (step.Verdict != requestkit.VerdictDeniedForTest || step.Code != want) {
			t.Errorf("the check of an answer of ask %s is %+v, and its call answers %s", ask, step, want)
		}
	}
}

func TestAValueTooLongForAnIndexIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	person, personal, shared, browser := rig.Class(t, "person-broker"), rig.Class(t, "writing-personal"), rig.Class(t, "shared-agent"), rig.Class(t, "browser")
	longLogin := strings.Repeat("abcdefgh", 30)
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		testserver.SeedMember(t, twin.Database, twin.Deps, longLogin, "full", "")
	}
	longNamed := browserClassOf(t, "browser-long-login", longLogin, rig.Check, rig.Call)
	random := rand.New(rand.NewPCG(1, 2))
	noise := func(length int) string {
		const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		text := make([]byte, length)
		for index := range text {
			text[index] = letters[random.IntN(len(letters))]
		}
		return string(text)
	}
	// PostgreSQL's lower() makes three bytes of each of these letters of two. With many more of them
	// it compresses the value, and the index holds it.
	growing := func(length int) string {
		const letters = 350
		text := []rune(noise(length - 2*letters))
		for range letters {
			text = slices.Insert(text, random.IntN(len(text)+1), []rune("ȺȾ")[random.IntN(2)])
		}
		return string(text)
	}
	atCall := func(code string, status int) apitest.MatrixWant {
		return apitest.MatrixWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: code, Status: status}
	}
	link := func(rest string) map[string]any {
		return map[string]any{"external_links": []any{"https://example.com/" + rest}}
	}
	issue := map[string]string{"issue": apitest.CapabilityTitled}
	reference := func(name string) map[string]any {
		return map[string]any{"project": apitest.BrokerTestProject, "title": "Imported", "external": "acme/" + name + "#9", "force": true}
	}
	session := func(id string) map[string]string { return map[string]string{"session": id} }
	message := map[string]any{"body": "To a session with a long name.", "delivery": "btw"}
	comment := map[string]any{"body": "From a session with a long name."}
	mentioning := func(target string) map[string]any {
		return map[string]any{"body": "To each of these.", "mentions": []any{target}}
	}
	// PostgreSQL names the index of a row of 6,000 bytes, and none for one of 20,000.
	for _, row := range []struct {
		name, command string
		class         apitest.CredentialClass
		targets       map[string]string
		policy        map[string]any
		actor         string
		want          apitest.MatrixWant
	}{
		{name: "a link that fits however little it compresses", command: "dispatch_issue_update", class: person, targets: issue, policy: link(noise(2400)), want: apitest.WantAllowed()},
		{name: "a long link that compresses", command: "dispatch_issue_update", class: person, targets: issue, policy: link(strings.Repeat("page=1&", 900)), want: atCall("INVALID_URL", http.StatusOK)},
		{name: "a long link", command: "dispatch_issue_update", class: person, targets: issue, policy: link(noise(6000)), want: atCall("INVALID_URL", http.StatusBadRequest)},
		{name: "a longer link", command: "dispatch_issue_update", class: person, targets: issue, policy: link(noise(20_000)), want: atCall("INVALID_URL", http.StatusBadRequest)},
		{name: "a link that grows past its index in lower case", command: "dispatch_issue_update", class: person, targets: issue, policy: link(growing(2400)), want: atCall("INVALID_URL", http.StatusBadRequest)},
		{name: "a link of 1,000 bytes, which fits however much it grows", command: "dispatch_issue_update", class: person, targets: issue, policy: link(growing(980)), want: apitest.WantAllowed()},
		{name: "a link of 1,001 bytes that may grow", command: "dispatch_issue_update", class: person, targets: issue, policy: link(growing(981)), want: atCall("INVALID_URL", http.StatusOK)},
		{name: "a reference that grows past its index in lower case", command: "dispatch_issue", class: person, policy: reference(growing(2400)), want: atCall("INVALID_ISSUE_REF", http.StatusBadRequest)},
		{name: "a reference of 1,000 bytes, which fits however much it grows", command: "dispatch_issue", class: person, policy: reference(growing(993)), want: apitest.WantAllowed()},
		{name: "a reference of 1,001 bytes that may grow", command: "dispatch_issue", class: person, policy: reference(growing(994)), want: atCall("INVALID_ISSUE_REF", http.StatusCreated)},
		{name: "a long reference that compresses", command: "dispatch_issue", class: person, policy: reference(strings.Repeat("matrix-", 900)), want: atCall("INVALID_ISSUE_REF", http.StatusCreated)},
		{name: "a long reference", command: "dispatch_issue", class: person, policy: reference(noise(6000)), want: atCall("INVALID_ISSUE_REF", http.StatusBadRequest)},
		{name: "a long path that spends a proof", command: "dispatch_send_to_agent", class: person, targets: session(noise(6000)), policy: message,
			want: atCall("PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable)},
		{name: "a long session of a browser's message", command: "dispatch_send_to_agent", class: browser, targets: session(noise(6000)), policy: message, want: atCall("MESSAGE_INPUT", http.StatusBadRequest)},
		{name: "a session that fits beside a long login", command: "dispatch_send_to_agent", class: longNamed, targets: session(noise(2000)), policy: message, want: apitest.WantAllowed()},
		{name: "a session that fits only beside a short login", command: "dispatch_send_to_agent", class: longNamed, targets: session(noise(2490)), policy: message, want: atCall("MESSAGE_INPUT", http.StatusBadRequest)},
		{name: "a long session that compresses", command: "dispatch_send_to_agent", class: personal, targets: session(strings.Repeat("ses_", 1500)), policy: message, want: atCall("MESSAGE_INPUT", http.StatusCreated)},
		{name: "a long actor of a comment", command: "dispatch_comment", class: personal, targets: issue, policy: comment, actor: noise(6000), want: apitest.WantDenied("ACTOR_KIND")},
		{name: "a longer actor of a comment", command: "dispatch_comment", class: shared, targets: issue, policy: comment, actor: noise(20_000), want: apitest.WantDenied("ACTOR_KIND")},
		{name: "an actor that fits", command: "dispatch_comment", class: personal, targets: issue, policy: comment, actor: noise(1024), want: apitest.WantAllowed()},
		{name: "a long actor that compresses", command: "dispatch_comment", class: personal, targets: issue, policy: comment, actor: strings.Repeat("ses_", 1500), want: apitest.WantDenied("ACTOR_KIND")},
		{name: "a mention that fits", command: "dispatch_comment", class: person, targets: issue, policy: mentioning("session:" + noise(2400)), want: apitest.WantAllowed()},
		{name: "a long mention that compresses", command: "dispatch_comment", class: person, targets: issue, policy: mentioning("session:" + strings.Repeat("a", 6000)), want: atCall("MENTION_INPUT", http.StatusCreated)},
		{name: "a long session mentioned", command: "dispatch_comment", class: person, targets: issue, policy: mentioning("session:" + noise(6000)), want: atCall("MENTION_INPUT", http.StatusBadRequest)},
		{name: "a longer session mentioned", command: "dispatch_comment", class: person, targets: issue, policy: mentioning("session:" + noise(20_000)), want: atCall("MENTION_INPUT", http.StatusBadRequest)},
		{name: "a long role mentioned", command: "dispatch_comment", class: browser, targets: issue, policy: mentioning("role:" + strings.ToLower(noise(6000))), want: atCall("MENTION_INPUT", http.StatusBadRequest)},
		{name: "a long actor of a question", command: "dispatch_ask", class: personal, targets: issue, policy: map[string]any{"question": "Does it fit?"}, actor: noise(6000), want: apitest.WantDenied("ACTOR_KIND")},
		{name: "a long actor of an update", command: "dispatch_issue_update", class: shared, targets: issue, policy: map[string]any{"title": "Named by a long session"}, actor: noise(6000), want: apitest.WantDenied("ACTOR_KIND")},
	} {
		policy, added := row.policy, map[string]any(nil)
		if row.actor != "" {
			added = map[string]any{"actor": map[string]any{"kind": "session", "id": row.actor}}
			policy = mergeMap(row.policy, added)
		}
		step := apitest.OneStep(t, row.name, rig.Ask(t, row.class, row.command, row.targets, policy).Answer)
		if step.Verdict != row.want.Verdict || step.Reason != row.want.Reason || step.Code != row.want.Code {
			t.Errorf("%s: the check answered %.400v, want %s", row.name, step, row.want)
		}
		var call apitest.CallResult
		if links, named := row.policy["external_links"].([]any); named {
			call = commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityTitled,
				body: map[string]any{"external_links": []any{map[string]any{"url": links[0]}}}}.Serve(t, rig.Call, row.class)
		} else if targets, named := row.policy["mentions"].([]any); named {
			call = commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + apitest.CapabilityTitled + "/comments",
				body: map[string]any{"body": row.policy["body"], "mentions": []any{map[string]any{"target": targets[0]}}}}.Serve(t, rig.Call, row.class)
		} else {
			call = rig.MakeCall(t, row.class, row.command, callArguments(row.targets, row.policy), added)
		}
		apitest.RequireStepAsCall(t, row.name, step, call, row.want)
	}
	// No command sends the target of an issue's message, so no check judges it.
	for _, target := range []struct {
		length, status int
		code           string
	}{{2400, http.StatusCreated, ""}, {6000, http.StatusBadRequest, "MESSAGE_INPUT"}, {20_000, http.StatusBadRequest, "MESSAGE_INPUT"}} {
		call := commandRequest{method: http.MethodPost, path: "/api/v2/issues/" + apitest.CapabilityTitled + "/messages",
			body: map[string]any{"body": "To a session with a long name.", "target": "session:" + noise(target.length), "delivery": "btw"}}.Serve(t, rig.Call, person)
		if call.Status != target.status || call.Code != target.code {
			t.Errorf("an issue's message to a target of %d bytes answered %d %s, want %d %s", target.length, call.Status, call.Body, target.status, target.code)
		}
	}
}

// lower() makes five bytes of an Ì of two under Lithuanian rules, so an index by them refuses a link
// of 1,666 bytes that an index by the test database's own rules holds.
func TestALinkThatOutgrowsALithuanianIndexIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := testserver.NewCapabilityRig(t, testserver.TestServerOptions{})
	for _, twin := range []*testserver.BrokerTokenRig{rig.Check, rig.Call} {
		apitest.SeedExec(t, twin.Database, "index the links by Lithuanian rules", `drop index issue_external_links_url_lower;
			create index issue_external_links_url_lower on issue_external_links (lower(url collate "lt-x-icu"))`)
	}
	var link strings.Builder
	link.WriteString("https://example.com/")
	for pair := range 300 {
		link.WriteString("-" + string(rune('a'+pair/26)) + string(rune('a'+pair%26)))
	}
	link.WriteString(strings.Repeat("Ì", 373))
	person := rig.Class(t, "person-broker")
	const name = "a link that grows by Lithuanian rules"
	want := apitest.MatrixWant{Verdict: "at-call", Reason: "RULE_AT_CALL", Code: "INVALID_URL", Status: http.StatusBadRequest}
	step := apitest.OneStep(t, name, rig.Ask(t, person, "dispatch_issue_update", map[string]string{"issue": apitest.CapabilityTitled},
		map[string]any{"external_links": []any{link.String()}}).Answer)
	if step.Verdict != want.Verdict || step.Reason != want.Reason || step.Code != want.Code {
		t.Errorf("%s: the check answered %.400v, want %s", name, step, want)
	}
	call := commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + apitest.CapabilityTitled,
		body: map[string]any{"external_links": []any{map[string]any{"url": link.String()}}}}.Serve(t, rig.Call, person)
	apitest.RequireStepAsCall(t, name, step, call, want)
}
