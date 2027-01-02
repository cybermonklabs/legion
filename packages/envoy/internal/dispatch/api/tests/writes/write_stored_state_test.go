//go:build testhooks

package writes_test

import (
	"encoding/json"
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestANewLinkBesideAsManyAsABodyHolds(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	person := rig.Class(t, "person-broker")
	for _, row := range []struct {
		issue string
		held  int
		want  apitest.CallWant
	}{
		{apitest.WriteIssueTitled, 0, apitest.CallTaken()},
		{apitest.WriteIssuePriorityTwo, 20, apitest.CallTaken()},
		{apitest.WriteIssueControlled, 980, apitest.CallAnswers(http.StatusOK, "")},
		{apitest.WriteIssueKeyed, 1100, apitest.CallAnswers(http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")},
	} {
		name := fmt.Sprintf("a link beside the %d that %s holds", row.held, row.issue)
		sent := make([]any, 0, row.held+1)
		for index := range row.held {
			sent = append(sent, map[string]any{"url": fmt.Sprintf("https://example.com/%s/%04d/%s", row.issue, index, strings.Repeat("x", 980)), "kind": "url"})
		}
		apitest.SeedExec(t, rig.Database, name, `insert into issue_external_links (issue_key, url, kind)
			select $1::text, format('https://example.com/%s/%s/%s', $1::text, lpad(nth::text, 4, '0'), repeat('x', 980)), 'url' from generate_series(0, $2::integer - 1) nth`,
			row.issue, row.held)
		added := "https://example.com/added/" + row.issue
		call := commandRequest{method: http.MethodPatch, pattern: "/api/v2/issues/{key}", ids: []string{row.issue},
			body: map[string]any{"external_links": append(sent, map[string]any{"url": added})}}.Serve(t, rig, person)
		apitest.RequireCall(t, name, call, row.want)
	}
}

func leaveNoPeopleRow(t *testing.T, rig testserver.WriteRig) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "leave no people row", `delete from people where email = $1`, apitest.BrokerTestPerson)
	apitest.SeedExec(t, rig.Database, "leave no listing", `delete from project_access where principal = $1`, apitest.BrokerTestPerson)
	apitest.SeedExec(t, rig.Database, "leave no owned project", `update projects set owner = $1`, apitest.UnlistedPerson)
}

func leaveNoPrivateProject(t *testing.T, rig testserver.WriteRig) {
	t.Helper()
	apitest.SeedExec(t, rig.Database, "leave no private project", `update projects set visibility = 'public'`)
	apitest.SeedExec(t, rig.Database, "and no switch to private that stands", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		select project_key, max(revision) + 1, 'cancelled', 'alice', now() from project_privacy_preparations group by project_key`)
}

func writeWithNoPeopleRow(t *testing.T, name string, runs func(tool string) bool) {
	t.Helper()
	family := registeredWriteMatrixFamily(t, name)
	rig := newWriteMatrixRig(t, family, "writing-personal")
	leaveNoPeopleRow(t, rig.WriteRig)
	leaveNoPrivateProject(t, rig.WriteRig)
	var cases []writeMatrixCase
	for _, each := range family.cases {
		want := matrixWantOf(each, rig.class)
		if !runs(each.tool) || strings.Contains(each.state, "private") || each.state == "no-default-assignee" || want == targetHidden {
			continue
		}
		if _, onIssue := each.targets["issue"]; onIssue && name == "uploads" {
			each.want = matrixIssuesWant(apitest.CallAnswers(http.StatusNotFound, "ISSUE_NOT_FOUND"), nil)
		}
		if seesNoIssueItCopies := each.state == "near-copy"; seesNoIssueItCopies {
			each.want = matrixCreateWant(apitest.CallTaken(), nil)
		}
		cases = append(cases, each)
	}
	rig.RunEach(t, cases)
}

func everyTool(string) bool { return true }

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnAsks(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	writeWithNoPeopleRow(t, "asks", everyTool)
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnComments(t *testing.T) {
	fillWriteMatrixAlone(t, "comments")
	t.Parallel()
	writeWithNoPeopleRow(t, "comments", everyTool)
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnDocuments(t *testing.T) {
	fillWriteMatrixAlone(t, "documents")
	t.Parallel()
	writeWithNoPeopleRow(t, "documents", everyTool)
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnIssueCreates(t *testing.T) {
	fillWriteMatrixAlone(t, "issue-creates")
	t.Parallel()
	writeWithNoPeopleRow(t, "issue-creates", everyTool)
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnIssues(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	writeWithNoPeopleRow(t, "issues", func(tool string) bool { return tool != "dispatch_issue_update" })
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnIssueUpdates(t *testing.T) {
	fillWriteMatrixAlone(t, "issues")
	t.Parallel()
	writeWithNoPeopleRow(t, "issues", func(tool string) bool { return tool == "dispatch_issue_update" })
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnMessages(t *testing.T) {
	fillWriteMatrixAlone(t, "messages")
	t.Parallel()
	writeWithNoPeopleRow(t, "messages", everyTool)
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnRecords(t *testing.T) {
	fillWriteMatrixAlone(t, "records")
	t.Parallel()
	writeWithNoPeopleRow(t, "records", everyTool)
}

func TestAPersonWithNoPeopleRowWritesAsOneWithARowOnUploads(t *testing.T) {
	fillWriteMatrixAlone(t, "uploads")
	t.Parallel()
	writeWithNoPeopleRow(t, "uploads", everyTool)
}

func TestAnIssueIsReadForAPersonWithNoPeopleRowWhileNoProjectIsPrivate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	personal := rig.Class(t, "writing-personal")
	leaveNoPeopleRow(t, rig)
	requireRename := func(state string, want apitest.CallWant) {
		t.Helper()
		call := commandRequest{method: http.MethodPatch, pattern: "/api/v2/issues/{key}", ids: []string{apitest.WriteIssueTitled}, body: map[string]any{"title": "Renamed by a person with no row"}}.Serve(t, rig, personal)
		apitest.RequireCall(t, apitest.WriteIssueTitled+" "+state, call, want)
	}
	requireRename("beside a private project", targetHidden)
	leaveNoPrivateProject(t, rig)
	requireRename("beside no private project", apitest.CallTaken())
}

func TestAnAnswerAndADeclineInEachStateOfAnAsk(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	matrix := newWriteMatrixRig(t, registeredWriteMatrixFamily(t, "asks"), "browser")
	rig, class := matrix.WriteRig, matrix.class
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
		request := class.Request(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", json.RawMessage(row.body))
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := rig.Serve(request)
		if code := apitest.GateRefusalOf(response).Code; response.Code != row.status || code != row.code {
			t.Errorf("%s: the call answered %d %s, want %d %s", row.name, response.Code, response.Body, row.status, row.code)
		}
	}
}

func TestAnEditOverWordsThatChangedIsRefused(t *testing.T) {
	fillWriteMatrixAlone(t, "asks")
	t.Parallel()
	matrix := newWriteMatrixRig(t, registeredWriteMatrixFamily(t, "asks"), "browser")
	rig, class := matrix.WriteRig, matrix.class
	const comment = "ca5e0000-0000-4000-8000-000000000005"
	ask := rig.RowID(t, matrixAskBy(matrixAskReword)["ask"])
	apitest.SeedExec(t, rig.Database, "the comment", `insert into comments (id, issue_key, author, body) values ($1::uuid, $2, $3::jsonb, 'The words.')`,
		comment, apitest.WriteIssueTitled, `{"kind":"user","id":"`+apitest.BrokerTestPerson+`"}`)
	apitest.SeedExec(t, rig.Database, "the comment's counter", `update comment_block_state set revision = 4 where comment_id = $1::uuid`, comment)
	apitest.SeedExec(t, rig.Database, "the ask's counter", `update ask_block_state set revision = 4 where ask_id = $1::uuid`, ask)
	for _, row := range []struct{ route, path, id, field string }{
		{"PATCH /api/v2/comments/{id}", "/api/v2/comments/", comment, "body"},
		{"PATCH /api/v2/asks/{id}", "/api/v2/asks/", ask, "question"},
	} {
		for _, sent := range []struct {
			revision, code string
			status         int
		}{{"3", "NODE_CHANGED", http.StatusConflict}, {"4", "", http.StatusOK}} {
			response := rig.Serve(class.Request(t, http.MethodPatch, row.path+row.id, map[string]any{row.field: "Other words.", "words_revision": sent.revision}))
			if code := apitest.GateRefusalOf(response).Code; response.Code != sent.status || code != sent.code {
				t.Errorf("%s over revision %s answered %d %s, want %d %s", row.route, sent.revision, response.Code, response.Body, sent.status, sent.code)
			}
		}
	}
}

func TestAnAnswerOfAnApproveOnlyTokenIsRefusedByItsGate(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	const open, resolved, hidden, missing = "ca5e0000-0000-4000-8000-000000000001", "ca5e0000-0000-4000-8000-000000000002",
		"ca5e0000-0000-4000-8000-000000000003", "ca5e0000-0000-4000-8000-000000000004"
	apitest.SeedExec(t, rig.Database, "the asks", `insert into asks (id, issue_key, author, question, state, resolution)
		select id::uuid, issue_key, $1::jsonb, 'Which way?', state, resolution::jsonb from (values
			($2, $5, 'open', null),
			($3, $5, 'resolved', '{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-12-28T00:00:00Z"}'),
			($4, $6, 'open', null)) as ask(id, issue_key, state, resolution)`,
		apitest.IdPrefixAuthor, open, resolved, hidden, apitest.WriteIssueTitled, apitest.WriteIssuePrivate)
	class := rig.Class(t, "approve-only")
	for ask, want := range map[string]string{open: "APPROVE_ONLY_TOKEN", resolved: "APPROVE_ONLY_TOKEN", hidden: "ASK_NOT_FOUND", missing: "ASK_NOT_FOUND"} {
		request := class.Request(t, http.MethodPut, "/api/v2/asks/"+ask+"/state", map[string]any{"state": "answered", "text": "West."})
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := rig.Serve(request)
		if code := apitest.GateRefusalOf(response).Code; code != want {
			t.Errorf("the answer of ask %s got %d %s, want %s", ask, response.Code, response.Body, want)
		}
	}
}

func TestAValueTooLongForAnIndexIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	person, personal, shared, browser := rig.Class(t, "person-broker"), rig.Class(t, "writing-personal"), rig.Class(t, "shared-agent"), rig.Class(t, "browser")
	longLogin := strings.Repeat("abcdefgh", 30)
	testserver.SeedMember(t, rig.Database, rig.Deps, longLogin, "full", "")
	longNamed := browserClassOf(t, "browser-long-login", longLogin, rig)
	random := rand.New(rand.NewPCG(1, 2))
	noise := func(length int) string {
		const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		text := make([]byte, length)
		for index := range text {
			text[index] = letters[random.IntN(len(letters))]
		}
		return string(text)
	}
	growing := func(length int) string {
		const letters = 350
		text := []rune(noise(length - 2*letters))
		for range letters {
			text = slices.Insert(text, random.IntN(len(text)+1), []rune("ȺȾ")[random.IntN(2)])
		}
		return string(text)
	}
	link := func(rest string) map[string]any {
		return map[string]any{"external_links": []any{"https://example.com/" + rest}}
	}
	issue := map[string]string{"issue": apitest.WriteIssueTitled}
	reference := func(name string) map[string]any {
		return map[string]any{"project": apitest.BrokerTestProject, "title": "Imported", "external": "acme/" + name + "#9", "force": true}
	}
	session := func(id string) map[string]string { return map[string]string{"session": id} }
	message := map[string]any{"body": "To a session with a long name.", "delivery": "btw"}
	comment := map[string]any{"body": "From a session with a long name."}
	mentioning := func(target string) map[string]any {
		return map[string]any{"body": "To each of these.", "mentions": []any{target}}
	}
	for _, row := range []struct {
		name, command string
		class         apitest.CredentialClass
		targets       map[string]string
		arguments     map[string]any
		actor         string
		want          apitest.CallWant
	}{
		{name: "a link that fits however little it compresses", command: "dispatch_issue_update", class: person, targets: issue, arguments: link(noise(2400)), want: apitest.CallTaken()},
		{name: "a long link that compresses", command: "dispatch_issue_update", class: person, targets: issue, arguments: link(strings.Repeat("page=1&", 900)), want: apitest.CallAnswers(http.StatusOK, "")},
		{name: "a long link", command: "dispatch_issue_update", class: person, targets: issue, arguments: link(noise(6000)), want: apitest.CallAnswers(http.StatusBadRequest, "INVALID_URL")},
		{name: "a longer link", command: "dispatch_issue_update", class: person, targets: issue, arguments: link(noise(20_000)), want: apitest.CallAnswers(http.StatusBadRequest, "INVALID_URL")},
		{name: "a link that grows past its index in lower case", command: "dispatch_issue_update", class: person, targets: issue, arguments: link(growing(2400)), want: apitest.CallAnswers(http.StatusBadRequest, "INVALID_URL")},
		{name: "a link of 1,000 bytes, which fits however much it grows", command: "dispatch_issue_update", class: person, targets: issue, arguments: link(growing(980)), want: apitest.CallTaken()},
		{name: "a link of 1,001 bytes that may grow", command: "dispatch_issue_update", class: person, targets: issue, arguments: link(growing(981)), want: apitest.CallAnswers(http.StatusOK, "")},
		{name: "a reference that grows past its index in lower case", command: "dispatch_issue", class: person, arguments: reference(growing(2400)), want: apitest.CallAnswers(http.StatusBadRequest, "INVALID_ISSUE_REF")},
		{name: "a reference of 1,000 bytes, which fits however much it grows", command: "dispatch_issue", class: person, arguments: reference(growing(993)), want: apitest.CallTaken()},
		{name: "a reference of 1,001 bytes that may grow", command: "dispatch_issue", class: person, arguments: reference(growing(994)), want: apitest.CallAnswers(http.StatusCreated, "")},
		{name: "a long reference that compresses", command: "dispatch_issue", class: person, arguments: reference(strings.Repeat("matrix-", 900)), want: apitest.CallAnswers(http.StatusCreated, "")},
		{name: "a long reference", command: "dispatch_issue", class: person, arguments: reference(noise(6000)), want: apitest.CallAnswers(http.StatusBadRequest, "INVALID_ISSUE_REF")},
		{name: "a long path that spends a proof", command: "dispatch_send_to_agent", class: person, targets: session(noise(6000)), arguments: message,
			want: apitest.CallAnswers(http.StatusServiceUnavailable, "PROOF_STORE_UNAVAILABLE")},
		{name: "a long session of a browser's message", command: "dispatch_send_to_agent", class: browser, targets: session(noise(6000)), arguments: message, want: apitest.CallAnswers(http.StatusBadRequest, "MESSAGE_INPUT")},
		{name: "a session of 1,024 bytes beside a long login", command: "dispatch_send_to_agent", class: longNamed, targets: session(noise(store.MaxSessionIDBytes)), arguments: message, want: apitest.CallTaken()},
		{name: "a session of 1,025 bytes", command: "dispatch_send_to_agent", class: longNamed, targets: session(noise(store.MaxSessionIDBytes + 1)), arguments: message, want: apitest.CallAnswers(http.StatusBadRequest, "MESSAGE_INPUT")},
		{name: "a long session that compresses", command: "dispatch_send_to_agent", class: personal, targets: session(strings.Repeat("ses_", 1500)), arguments: message, want: apitest.CallAnswers(http.StatusBadRequest, "MESSAGE_INPUT")},
		{name: "a long actor of a comment", command: "dispatch_comment", class: personal, targets: issue, arguments: comment, actor: noise(6000), want: apitest.CallRefused("ACTOR_KIND")},
		{name: "a longer actor of a comment", command: "dispatch_comment", class: shared, targets: issue, arguments: comment, actor: noise(20_000), want: apitest.CallRefused("ACTOR_KIND")},
		{name: "an actor that fits", command: "dispatch_comment", class: personal, targets: issue, arguments: comment, actor: noise(1024), want: apitest.CallTaken()},
		{name: "a long actor that compresses", command: "dispatch_comment", class: personal, targets: issue, arguments: comment, actor: strings.Repeat("ses_", 1500), want: apitest.CallRefused("ACTOR_KIND")},
		{name: "a session of 1,024 bytes mentioned", command: "dispatch_comment", class: person, targets: issue, arguments: mentioning("session:" + noise(store.MaxSessionIDBytes)), want: apitest.CallTaken()},
		{name: "a role mentioned that fits the index", command: "dispatch_comment", class: person, targets: issue, arguments: mentioning("role:" + strings.ToLower(noise(2400))), want: apitest.CallTaken()},
		{name: "a long role mentioned that compresses", command: "dispatch_comment", class: person, targets: issue, arguments: mentioning("role:" + strings.Repeat("a", 6000)), want: apitest.CallAnswers(http.StatusCreated, "")},
		{name: "a long session mentioned", command: "dispatch_comment", class: person, targets: issue, arguments: mentioning("session:" + noise(6000)), want: apitest.CallAnswers(http.StatusBadRequest, "MENTION_INPUT")},
		{name: "a longer session mentioned", command: "dispatch_comment", class: person, targets: issue, arguments: mentioning("session:" + noise(20_000)), want: apitest.CallAnswers(http.StatusBadRequest, "MENTION_INPUT")},
		{name: "a long role mentioned", command: "dispatch_comment", class: browser, targets: issue, arguments: mentioning("role:" + strings.ToLower(noise(6000))), want: apitest.CallAnswers(http.StatusBadRequest, "MENTION_INPUT")},
		{name: "a long actor of a question", command: "dispatch_ask", class: personal, targets: issue, arguments: map[string]any{"question": "Does it fit?"}, actor: noise(6000), want: apitest.CallRefused("ACTOR_KIND")},
		{name: "a long actor of an update", command: "dispatch_issue_update", class: shared, targets: issue, arguments: map[string]any{"title": "Named by a long session"}, actor: noise(6000), want: apitest.CallRefused("ACTOR_KIND")},
	} {
		var added map[string]any
		if row.actor != "" {
			added = map[string]any{"actor": map[string]any{"kind": "session", "id": row.actor}}
		}
		var call apitest.CallResult
		if links, named := row.arguments["external_links"].([]any); named {
			call = commandRequest{method: http.MethodPatch, pattern: "/api/v2/issues/{key}", ids: []string{apitest.WriteIssueTitled},
				body: map[string]any{"external_links": []any{map[string]any{"url": links[0]}}}}.Serve(t, rig, row.class)
		} else if targets, named := row.arguments["mentions"].([]any); named {
			call = commandRequest{method: http.MethodPost, pattern: "/api/v2/issues/{key}/comments", ids: []string{apitest.WriteIssueTitled},
				body: map[string]any{"body": row.arguments["body"], "mentions": []any{map[string]any{"target": targets[0]}}}}.Serve(t, rig, row.class)
		} else {
			call = rig.MakeCall(t, row.class, row.command, callArguments(row.targets, row.arguments), added)
		}
		apitest.RequireCall(t, row.name, call, row.want)
	}
	for _, target := range []struct {
		length, status int
		code           string
	}{{store.MaxSessionIDBytes, http.StatusCreated, ""}, {6000, http.StatusBadRequest, "MESSAGE_INPUT"}, {20_000, http.StatusBadRequest, "MESSAGE_INPUT"}} {
		call := commandRequest{method: http.MethodPost, pattern: "/api/v2/issues/{key}/messages", ids: []string{apitest.WriteIssueTitled},
			body: map[string]any{"body": "To a session with a long name.", "target": "session:" + noise(target.length), "delivery": "btw"}}.Serve(t, rig, person)
		if call.Status != target.status || call.Code != target.code {
			t.Errorf("an issue's message to a target of %d bytes answered %d %s, want %d %s", target.length, call.Status, call.Body, target.status, target.code)
		}
	}
}

// lower() makes five bytes of an Ì of two under Lithuanian rules, so an index by them refuses a link
// of 1,666 bytes that an index by the test database's own rules holds.
func TestALinkThatOutgrowsALithuanianIndexIsRefused(t *testing.T) {
	t.Parallel()
	rig := testserver.NewWriteRig(t, testserver.TestServerOptions{})
	apitest.SeedExec(t, rig.Database, "index the links by Lithuanian rules", `drop index issue_external_links_url_lower;
		create index issue_external_links_url_lower on issue_external_links (lower(url collate "lt-x-icu"))`)
	var link strings.Builder
	link.WriteString("https://example.com/")
	for pair := range 300 {
		link.WriteString("-" + string(rune('a'+pair/26)) + string(rune('a'+pair%26)))
	}
	link.WriteString(strings.Repeat("Ì", 373))
	call := commandRequest{method: http.MethodPatch, pattern: "/api/v2/issues/{key}", ids: []string{apitest.WriteIssueTitled},
		body: map[string]any{"external_links": []any{map[string]any{"url": link.String()}}}}.Serve(t, rig, rig.Class(t, "person-broker"))
	apitest.RequireCall(t, "a link that grows by Lithuanian rules", call, apitest.CallAnswers(http.StatusBadRequest, "INVALID_URL"))
}
