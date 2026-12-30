//go:build testhooks

package conversations_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type noticeReceiverRig struct {
	t *testing.T
	*testserver.BrokerTokenRig
	caller *testserver.BrokerCaller
	issue  string
}

func newNoticeReceiverRig(t *testing.T) *noticeReceiverRig {
	t.Helper()
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true})
	caller := testserver.NewBrokerCaller(t)
	rig.Broker.Says("notice-daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "TEST"))
	withoutStatus := testserver.LiveDaemonTokenOf(caller.Jkt, "TEST")
	withoutStatus.Scope = ""
	rig.Broker.Says("notice-daemon-no-status", withoutStatus)
	ordinary := apitest.LiveNamedToken(caller.Jkt)
	ordinary.Projects = []string{"TEST"}
	rig.Broker.Says("notice-session", ordinary)
	rig.Broker.Says("notice-other-daemon", testserver.LiveDaemonTokenOf(caller.Jkt, "OTHER"))
	misnamed := testserver.LiveDaemonTokenOf(caller.Jkt, "OTHER")
	misnamed.Projects = []string{"TEST"}
	rig.Broker.Says("notice-misnamed-daemon", misnamed)
	issue := apitest.CreateInteractionIssue(t, rig.Handler, "TEST", "Notice receiver", "the source")
	return &noticeReceiverRig{t: t, BrokerTokenRig: rig, caller: caller, issue: issue.Key}
}

func (rig *noticeReceiverRig) input(body string) map[string]any {
	return map[string]any{"body": body, "actor": model.Actor{Kind: "session", ID: "legion-daemon:TEST"}}
}

func (rig *noticeReceiverRig) Send(token, key string, input any) *httptest.ResponseRecorder {
	rig.t.Helper()
	request := rig.caller.Presenting(rig.t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/notice-comments", token, input)
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	return rig.Serve(request)
}

func (rig *noticeReceiverRig) raw(key string, data []byte) *http.Request {
	rig.t.Helper()
	request := rig.caller.Presenting(rig.t, http.MethodPost, "/api/v2/issues/"+rig.issue+"/notice-comments", "notice-daemon", nil)
	request.Body = io.NopCloser(bytes.NewReader(data))
	request.ContentLength = int64(len(data))
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	return request
}

func (rig *noticeReceiverRig) fingerprint() string {
	rig.t.Helper()
	var fingerprint string
	if err := rig.Database.Pool.QueryRow(context.Background(), `select concat(
		(select count(*) from comments), ':', (select count(*) from events), ':',
		(select count(*) from comment_mentions), ':', (select count(*) from comment_deliveries), ':',
		(select count(*) from item_person_mentions), ':', (select count(*) from user_threads))`).Scan(&fingerprint); err != nil {
		rig.t.Fatal(err)
	}
	return fingerprint
}

func requireNoticeAnswer(t *testing.T, response *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	if response.Code != status {
		t.Fatalf("answer = %d %s, want %d %s", response.Code, response.Body.String(), status, code)
	}
	if code != "" && apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != code {
		t.Fatalf("answer = %s, want code %s", response.Body.String(), code)
	}
}

func TestANoticeRouteRequiresAProvenDaemon(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	const body = "A notice.\n\n<!-- legion-outbox:7 -->"
	for _, token := range []string{"notice-daemon", "notice-daemon-no-status"} {
		response := rig.Send(token, "", rig.input(body))
		requireNoticeAnswer(t, response, http.StatusCreated, "")
		comment := apitest.DecodeBody[model.Comment](t, response)
		if comment.Body != body || comment.Author.ID != "legion-daemon:TEST" || len(comment.Mentions) != 0 || len(comment.Deliveries) != 0 {
			t.Fatalf("notice = %#v", comment)
		}
	}
	for _, row := range []struct{ name, token, actor, code string }{
		{"ordinary session", "notice-session", apitest.BrokerTestSession, "NOTICE_DAEMON_REQUIRED"},
		{"other project", "notice-other-daemon", "legion-daemon:OTHER", "PROJECT_SCOPE"},
		{"wrong actor", "notice-daemon", "ses_impostor", "ACTOR_SESSION_MISMATCH"},
		{"other project's daemon naming this project", "notice-misnamed-daemon", "legion-daemon:OTHER", "NOTICE_DAEMON_REQUIRED"},
	} {
		t.Run(row.name, func(t *testing.T) {
			before := rig.fingerprint()
			input := rig.input(body)
			input["actor"] = model.Actor{Kind: "session", ID: row.actor}
			requireNoticeAnswer(t, rig.Send(row.token, "", input), http.StatusForbidden, row.code)
			if after := rig.fingerprint(); before != after {
				t.Fatalf("refusal changed content fingerprint: %s -> %s", before, after)
			}
		})
	}
	before := rig.fingerprint()
	response := apitest.SessionRequest(t, rig.Handler, http.MethodPost, "/api/v2/issues/"+rig.issue+"/notice-comments", rig.input(body))
	requireNoticeAnswer(t, response, http.StatusForbidden, "NOTICE_DAEMON_REQUIRED")
	if after := rig.fingerprint(); before != after {
		t.Fatalf("unproven actor changed content fingerprint: %s -> %s", before, after)
	}

	t.Run("private project", func(t *testing.T) {
		const person = "notice-writer@example.com"
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
		apitest.SeedExec(t, rig.Database, "make the notice project private",
			`update projects set owner='alice',visibility='private' where key='TEST'`)
		ordinary := apitest.LiveNamedToken(rig.caller.Jkt)
		ordinary.Person, ordinary.Projects = person, []string{"TEST"}
		rig.Broker.Says("notice-unlisted-session", ordinary)
		daemon := testserver.LiveDaemonTokenOf(rig.caller.Jkt, "TEST")
		daemon.Person, daemon.Scope = person, ""
		rig.Broker.Says("notice-unlisted-daemon", daemon)
		const missing = "TEST-999999999"
		for _, row := range []struct{ name, token, actor, code string }{
			{"ordinary session", "notice-unlisted-session", apitest.BrokerTestSession, "NOTICE_DAEMON_REQUIRED"},
			{"proven daemon", "notice-unlisted-daemon", "legion-daemon:TEST", "PROJECT_SCOPE"},
		} {
			t.Run(row.name, func(t *testing.T) {
				input := rig.input(body)
				input["actor"] = model.Actor{Kind: "session", ID: row.actor}
				send := func(issue string) *httptest.ResponseRecorder {
					return rig.Serve(rig.caller.Presenting(t, http.MethodPost,
						"/api/v2/issues/"+issue+"/notice-comments", row.token, input))
				}
				before := rig.fingerprint()
				hidden := send(rig.issue)
				if after := rig.fingerprint(); after != before {
					t.Errorf("private issue refusal changed content fingerprint: %s -> %s", before, after)
				}
				absent := send(missing)
				if after := rig.fingerprint(); after != before {
					t.Errorf("missing issue refusal changed content fingerprint: %s -> %s", before, after)
				}
				requireNoticeAnswer(t, absent, http.StatusForbidden, row.code)
				want := strings.ReplaceAll(absent.Body.String(), missing, rig.issue)
				if hidden.Code != absent.Code || hidden.Body.String() != want {
					t.Errorf("private issue answered %d %s; missing issue answered %d %s, want the same refusal apart from the issue key",
						hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
				}
			})
		}
		granted := rig.AsPerson(t, http.MethodPut, "/api/v2/projects/TEST/access/persons/"+person, nil)
		requireNoticeAnswer(t, granted, http.StatusOK, "")
		posted := rig.Send("notice-unlisted-daemon", "", rig.input(body))
		requireNoticeAnswer(t, posted, http.StatusCreated, "")
		comment := apitest.DecodeBody[model.Comment](t, posted)
		if comment.Body != body || comment.Author.ID != "legion-daemon:TEST" || comment.IssueKey == nil || *comment.IssueKey != rig.issue {
			t.Fatalf("notice after granting its person read access = %#v", comment)
		}
	})
}

func TestANoticeKeyServesOnlyTheIssuesDaemon(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	apitest.SeedExec(t, rig.Database, "make the notice project private", `update projects set owner=$1,visibility='private' where key='TEST'`, apitest.BrokerTestPerson)
	unscoped := apitest.MintPersonalToken(t, rig.Handler, apitest.BrokerTestPerson, "names no project", nil).Token
	input := rig.input("A notice.\n\n<!-- legion-outbox:7 -->")
	withoutAccess := func(issue, key string) *httptest.ResponseRecorder {
		request := apitest.BrokerRequest(t, http.MethodPost, "/api/v2/issues/"+issue+"/notice-comments", input, "Bearer "+unscoped, "")
		request.Header.Set("Idempotency-Key", key)
		return rig.Serve(request)
	}

	requireNoticeAnswer(t, rig.Send("notice-daemon", "posted", input), http.StatusCreated, "")
	before := rig.fingerprint()
	t.Run("another session of the daemon's person repeats the notice", func(t *testing.T) {
		requireNoticeAnswer(t, rig.Send("notice-session", "posted", input), http.StatusForbidden, "NOTICE_DAEMON_REQUIRED")
	})
	t.Run("that person's token without access to the project repeats it", func(t *testing.T) {
		const missing = "TEST-999999999"
		hidden, absent := withoutAccess(rig.issue, "posted"), withoutAccess(missing, "posted")
		requireNoticeAnswer(t, hidden, http.StatusForbidden, "NOTICE_DAEMON_REQUIRED")
		if want := strings.ReplaceAll(absent.Body.String(), missing, rig.issue); absent.Code != hidden.Code || hidden.Body.String() != want {
			t.Fatalf("the hidden issue answers %d %s and a missing one %d %s", hidden.Code, hidden.Body.String(), absent.Code, absent.Body.String())
		}
	})
	t.Run("refused callers send it before the daemon does", func(t *testing.T) {
		requireNoticeAnswer(t, withoutAccess(rig.issue, "early"), http.StatusForbidden, "NOTICE_DAEMON_REQUIRED")
		requireNoticeAnswer(t, rig.Send("notice-session", "early", input), http.StatusForbidden, "NOTICE_DAEMON_REQUIRED")
		requireNoticeAnswer(t, rig.Send("notice-other-daemon", "early", input), http.StatusForbidden, "PROJECT_SCOPE")
		if after := rig.fingerprint(); after != before {
			t.Fatalf("a refused caller changed content fingerprint: %s -> %s", before, after)
		}
		if held := apitest.CountRows(t, rig.Database, "select count(*) from request_keys where idempotency_key='early'"); held != 0 {
			t.Fatalf("the refusals left %d answers under the daemon's key, want none", held)
		}
		posted := rig.Send("notice-daemon", "early", input)
		requireNoticeAnswer(t, posted, http.StatusCreated, "")
		if posted.Header().Get("Idempotency-Replayed") != "" {
			t.Fatal("the daemon's first post was answered from another caller's request")
		}
	})
}

func TestANoticeNamingAHiddenIssueTellsNoMoreOfItThanAComment(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	const owner, outsider = "notice-blocker-owner@example.com", "notice-outsider@example.com"
	for _, person := range []string{owner, outsider} {
		testserver.SeedMember(t, rig.Database, rig.Deps, person, "full", "")
	}
	visible := apitest.CreateInteractionIssue(t, rig.Handler, "SEEN", "A blocker everyone reads", "the source").Key
	hidden := apitest.CreateInteractionIssue(t, rig.Handler, "HIDE", "A blocker its owner reads", "the source").Key
	twin := apitest.AsOfIssue(t, rig.Handler, map[string]any{"project": "TEST", "title": "Notice receiver", "spec": "the source"}).Key
	apitest.MakeProjectPrivateTo(t, rig.Database, rig.Deps.Events, "HIDE", owner)
	input := rig.input("Blocked by " + visible + " and " + hidden + ".\n\n<!-- legion-outbox:7 -->")

	type post struct{ issue, id, event, answer string }
	alike := func(posted post, response *httptest.ResponseRecorder) string {
		return strings.NewReplacer(posted.issue, "ISSUE", `"source_seq":`+posted.event, `"source_seq":0`).
			Replace(testserver.CompatibilityAnswer(t, core.ApiRouteForTest{}, response))
	}
	send := func(issue, route string) post {
		t.Helper()
		response := rig.Serve(rig.caller.Presenting(t, http.MethodPost, "/api/v2/issues/"+issue+"/"+route, "notice-daemon", input))
		requireNoticeAnswer(t, response, http.StatusCreated, "")
		posted := post{issue: issue, id: apitest.DecodeBody[model.Comment](t, response).ID}
		var cited []string
		if err := rig.Database.Pool.QueryRow(t.Context(), `select
			(select id::text from events where issue_key = $1 and type = 'comment.created'),
			(select coalesce(array_agg(to_id order by to_id), '{}') from refs
				where from_kind = 'comment' and from_id = $2 and to_kind = 'issue' and source_seq is not null)`,
			issue, posted.id).Scan(&posted.event, &cited); err != nil {
			t.Fatalf("read what POST %s stored: %v", route, err)
		}
		if want := []string{hidden, visible}; !slices.Equal(cited, want) {
			t.Errorf("POST %s stored references to %v, want %v", route, cited, want)
		}
		posted.answer = alike(posted, response)
		return posted
	}
	notice, comment := send(rig.issue, "notice-comments"), send(twin, "comments")
	if notice.answer != comment.answer {
		t.Errorf("the notice answers\n%s\nand a comment of its body\n%s", notice.answer, comment.answer)
	}

	for _, path := range []string{
		"/api/v2/comments/{id}",
		"/api/v2/issues/{key}/comments",
		"/api/v2/issues/{key}/events?ids={event}",
		"/api/v2/references?from=dispatch%3A%2F%2F{key}%2Fcomment%2F{id}",
	} {
		read := func(posted post) string {
			t.Helper()
			target := strings.NewReplacer("{key}", posted.issue, "{id}", posted.id, "{event}", posted.event).Replace(path)
			response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, target, nil, outsider)
			apitest.RequireTaken(t, "GET "+target, response, http.StatusOK)
			return alike(posted, response)
		}
		if got, want := read(notice), read(comment); got != want {
			t.Errorf("GET %s answers an outsider\n%s\nof the notice and of a comment of its body\n%s", path, got, want)
		}
	}
	for person, want := range map[string][]string{outsider: {visible}, owner: {hidden, visible}} {
		response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/references?"+
			url.Values{"from": {"dispatch://" + notice.issue + "/comment/" + notice.id}}.Encode(), nil, person)
		apitest.RequireTaken(t, "read what the notice cites as "+person, response, http.StatusOK)
		var cited []string
		for _, edge := range apitest.DecodeBody[model.GraphReferences](t, response).Edges {
			if edge.SourceSeq != nil {
				cited = append(cited, edge.Node.ID)
			}
		}
		slices.Sort(cited)
		if !slices.Equal(cited, want) {
			t.Errorf("%s reads that the notice cites %v, want %v: %s", person, cited, want, response.Body)
		}
	}
}

func noticeCanonicalBoundary(t *testing.T, rig *noticeReceiverRig, bytes int) string {
	t.Helper()
	body := strings.Repeat(strings.Repeat("x", 30000)+"\n\n", 34) + "\n\n<!-- legion-outbox:9223372036854775807 -->"
	encoded, err := json.Marshal(rig.input(body))
	if err != nil {
		t.Fatal(err)
	}
	body = strings.Repeat("y", bytes-len(encoded)-4) + "\n\n" + body
	encoded, err = json.Marshal(rig.input(body))
	if err != nil || len(encoded) != bytes {
		t.Fatalf("canonical boundary = %d bytes (%v), want %d", len(encoded), err, bytes)
	}
	return body
}

func TestANoticeRouteChecksRawInputBeforeEscaping(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	const suffix = "\n\n<!-- legion-outbox:7 -->"
	const annotation = "\n\nDispatch refused the full list that this comment links, with status 599 and code Z."
	for _, row := range []struct {
		name, raw, want string
		refusal         any
		status          int
		code            string
	}{
		{"party growth", strings.Repeat("dispatch://role/a ", 1760) + suffix, strings.Repeat(`dispatch\://role/a `, 1760) + suffix, nil, 201, ""},
		{"astral units", strings.Repeat("😀", 16000) + suffix, strings.Repeat("😀", 16000) + suffix, nil, 201, ""},
		{"astral units plus one", strings.Repeat("😀", 16000) + "x" + suffix, "", nil, 400, "CAP_EXCEEDED"},
		{"line endings once", "one\r\ntwo\r\n\r\n<!-- legion-outbox:7 -->", "one\ntwo" + suffix, nil, 201, ""},
		{"annotation", "keep the whole text" + suffix, "keep the whole text" + annotation + suffix, map[string]any{"status": 599, "code": "Z"}, 201, ""},
		{"empty", suffix, "", nil, 400, "INVALID_COMMENT"},
		{"zero marker", "body\n\n<!-- legion-outbox:0 -->", "", nil, 400, "INVALID_COMMENT"},
		{"overflow marker", "body\n\n<!-- legion-outbox:9223372036854775808 -->", "", nil, 400, "INVALID_COMMENT"},
		{"malformed marker", "body\n\n<!-- legion-outbox:7 -->\n", "", nil, 400, "INVALID_COMMENT"},
		{"decision", ":::ask{urgency=\"med\"}\nWhich transport?\n\n- A: first\n- B: second\n:::" + suffix, "", nil, 400, "DECISION_BLOCK_IN_BODY"},
	} {
		t.Run(row.name, func(t *testing.T) {
			input := rig.input(row.raw)
			if row.refusal != nil {
				input["artifact_refusal"] = row.refusal
			}
			before := rig.fingerprint()
			response := rig.Send("notice-daemon", "", input)
			requireNoticeAnswer(t, response, row.status, row.code)
			if row.status == 201 {
				if got := apitest.DecodeBody[model.Comment](t, response).Body; got != row.want {
					t.Fatalf("stored source = %q, want %q", got, row.want)
				}
			} else if after := rig.fingerprint(); after != before {
				t.Fatalf("refusal changed content: %s -> %s", before, after)
			}
		})
	}
	for _, field := range []string{"anchor", "reply_to", "reply_to_block", "quote", "occurrence", "ask_id", "mentions", "delivery", "turn", "suggestion", "visibility"} {
		for _, value := range []any{nil, "forbidden"} {
			input := rig.input("body" + suffix)
			input[field] = value
			before := rig.fingerprint()
			requireNoticeAnswer(t, rig.Send("notice-daemon", "", input), 400, "INVALID_COMMENT")
			if before != rig.fingerprint() {
				t.Fatalf("forbidden %s wrote content", field)
			}
		}
	}
	for index, metadata := range []any{nil, "bad", []any{}, map[string]any{}, map[string]any{"status": "400", "code": "BAD"}, map[string]any{"status": 399, "code": "BAD"}, map[string]any{"status": 600, "code": "BAD"}, map[string]any{"status": 400, "code": strings.Repeat("Z", 129)}, map[string]any{"status": 400, "code": "bad-token"}, map[string]any{"status": 400, "code": "BAD\x00CODE"}, map[string]any{"status": 400, "code": "BAD", "message": "extra"}} {
		key := fmt.Sprintf("metadata-%d", index)
		input := rig.input("metadata preserved" + suffix)
		input["artifact_refusal"] = metadata
		before := rig.fingerprint()
		requireNoticeAnswer(t, rig.Send("notice-daemon", key, input), 400, "NOTICE_ARTIFACT_REFUSAL_INVALID")
		if before != rig.fingerprint() {
			t.Fatalf("metadata %d wrote content", index)
		}
		if apitest.CountRows(t, rig.Database, "select count(*) from request_keys where idempotency_key=$1", key) != 0 {
			t.Fatalf("metadata %d claimed a key", index)
		}
		delete(input, "artifact_refusal")
		again := rig.Send("notice-daemon", key, input)
		requireNoticeAnswer(t, again, 201, "")
		if again.Header().Get("Idempotency-Replayed") != "" {
			t.Fatal("decoder refusal was replayed")
		}
	}
	for _, additive := range []bool{false, true} {
		input := rig.input(noticeCanonicalBoundary(t, rig, (1<<20)+1))
		if additive {
			input["unknown"] = true
		}
		before := rig.fingerprint()
		requireNoticeAnswer(t, rig.Send("notice-daemon", "", input), 413, "REQUEST_TOO_LARGE")
		if before != rig.fingerprint() {
			t.Fatal("canonical base overflow wrote content")
		}
	}
	for _, delta := range []int{0, 1} {
		body := noticeCanonicalBoundary(t, rig, (1<<20)+delta)
		input := rig.input(body)
		input["artifact_refusal"] = map[string]any{"status": 599, "code": strings.Repeat("Z", 128)}
		encoded, _ := json.Marshal(input)
		if len(encoded) != (1<<20)+delta+172 {
			t.Fatalf("maximum metadata overhead = %d, want 172", len(encoded)-(1<<20)-delta)
		}
		response := rig.Send("notice-daemon", "", input)
		if delta == 0 {
			requireNoticeAnswer(t, response, 201, "")
			want := strings.TrimSuffix(body, "\n\n<!-- legion-outbox:9223372036854775807 -->") + "\n\nDispatch refused the full list that this comment links, with status 599 and code " + strings.Repeat("Z", 128) + ".\n\n<!-- legion-outbox:9223372036854775807 -->"
			if got := apitest.DecodeBody[model.Comment](t, response).Body; got != want {
				t.Fatal("full base plus annotation was not stored whole")
			}
		} else {
			requireNoticeAnswer(t, response, 413, "REQUEST_TOO_LARGE")
		}
	}
	const (
		wireHead  = `{"body":"`
		wireActor = `","actor":{"kind":"session","id":"legion-daemon:TEST"}`
	)
	for _, extra := range []int{0, 1} {
		const body = "wire-only boundary" + suffix
		encoded, err := json.Marshal(rig.input(body))
		if err != nil {
			t.Fatal(err)
		}
		wire := append(encoded, bytes.Repeat([]byte(" "), 1048748+extra-len(encoded))...)
		before := rig.fingerprint()
		response := rig.Serve(rig.raw("", wire))
		if extra == 0 {
			requireNoticeAnswer(t, response, http.StatusCreated, "")
			if got := apitest.DecodeBody[model.Comment](t, response).Body; got != body {
				t.Fatal("the wire-bound request did not store its complete small canonical body")
			}
		} else {
			requireNoticeAnswer(t, response, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE")
			if before != rig.fingerprint() {
				t.Fatal("wire-only overflow wrote content")
			}
		}
	}
	expanded := strings.Repeat(strings.Repeat("&", 30000)+"\n\n", 5) + strings.Repeat("&", 24000) + "\n\na<>\\\u2028\u2029\\" + suffix
	canonical := len(wireHead) + len(wireActor) + len("}")
	for _, char := range expanded {
		switch char {
		case '&', '<', '>', '\u2028', '\u2029':
			canonical += len(`\u0026`)
		case '\\':
			canonical += len(`\\`)
		case '\n':
			canonical += len(`\n`)
		default:
			canonical++
		}
	}
	padding := (1 << 20) - canonical - len(`\n\n`)
	for _, row := range []struct {
		name, metadata string
		over           int
	}{
		{"at the base", "", 0},
		{"one byte over the base", "", 1},
		{"one byte over the base inside the metadata reserve", `,"artifact_refusal":{"status":400,"code":"A"}`, 1},
	} {
		body := strings.Repeat("y", padding+row.over) + "\n\n" + expanded
		wireBody := strings.ReplaceAll(body, `\`, `\\`)
		wire := wireHead + strings.ReplaceAll(wireBody, "\n", `\n`) + wireActor + row.metadata + "}"
		if len(wire) >= 1<<19 {
			t.Fatalf("%s: the wire request is %d bytes, want one far under the physical ceiling", row.name, len(wire))
		}
		encoded, err := json.Marshal(rig.input(body))
		if err != nil || len(encoded) != (1<<20)+row.over {
			t.Fatalf("%s: the default Go encoding is %d bytes (%v), want %d", row.name, len(encoded), err, (1<<20)+row.over)
		}
		before := rig.fingerprint()
		response := rig.Serve(rig.raw("", []byte(wire)))
		if row.over == 0 {
			requireNoticeAnswer(t, response, 201, "")
			if got := apitest.DecodeBody[model.Comment](t, response).Body; got != body {
				t.Fatalf("%s: the stored body is not the submitted one", row.name)
			}
			continue
		}
		requireNoticeAnswer(t, response, 413, "REQUEST_TOO_LARGE")
		if before != rig.fingerprint() {
			t.Fatalf("%s: the refusal wrote content", row.name)
		}
	}
	const (
		badMetadata  = `,"artifact_refusal":{"status":399,"code":"BAD"}}`
		goodMetadata = `,"artifact_refusal":{"status":400,"code":"BAD"}}`
		plainBody    = `kept\n\n<!-- legion-outbox:7 -->`
		nulBody      = `ke\u0000pt\n\n<!-- legion-outbox:7 -->`
	)
	for index, row := range []struct{ name, wire, code string }{
		{"malformed metadata before a second JSON value", wireHead + plainBody + wireActor + badMetadata + ` {}`, "NOTICE_ARTIFACT_REFUSAL_INVALID"},
		{"malformed metadata beside a stored NUL", wireHead + nulBody + wireActor + badMetadata, "NOTICE_ARTIFACT_REFUSAL_INVALID"},
		{"valid metadata before a second JSON value", wireHead + plainBody + wireActor + goodMetadata + ` {}`, "INVALID_JSON"},
		{"valid metadata beside a stored NUL", wireHead + nulBody + wireActor + goodMetadata, "NUL_CHARACTER"},
	} {
		key := fmt.Sprintf("decoder-order-%d", index)
		before := rig.fingerprint()
		response := rig.Serve(rig.raw(key, []byte(row.wire)))
		if response.Code != http.StatusBadRequest || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != row.code {
			t.Fatalf("%s: %d %s, want 400 %s", row.name, response.Code, response.Body.String(), row.code)
		}
		if before != rig.fingerprint() {
			t.Fatalf("%s wrote content", row.name)
		}
		if apitest.CountRows(t, rig.Database, "select count(*) from request_keys where idempotency_key=$1", key) != 0 {
			t.Fatalf("%s claimed a key", row.name)
		}
	}
	for _, count := range []int{32767, 32768} {
		body := strings.Repeat("x\n\n", count) + "<!-- legion-outbox:7 -->"
		input := rig.input(body)
		input["artifact_refusal"] = map[string]any{"status": 599, "code": "Z"}
		before := rig.fingerprint()
		response := rig.Send("notice-daemon", "", input)
		if count == 32767 {
			requireNoticeAnswer(t, response, 201, "")
		} else {
			requireNoticeAnswer(t, response, 400, "CAP_EXCEEDED")
			if after := rig.fingerprint(); after != before {
				t.Fatalf("raw block-count refusal changed content: %s -> %s", before, after)
			}
		}
	}
	const additiveBody = "<>&\\😀\u2028\u2029" + suffix
	input := rig.input(additiveBody)
	input["unknown_additive"] = map[string]any{"kept": true}
	response := rig.Send("notice-daemon", "", input)
	requireNoticeAnswer(t, response, 201, "")
	if got := apitest.DecodeBody[model.Comment](t, response).Body; got != additiveBody {
		t.Fatalf("ignored additive member changed the stored body to %q, want %q", got, additiveBody)
	}
}

func TestANoticeRouteRecoversOneCommentAfterALostAnswer(t *testing.T) {
	t.Parallel()
	rig := newNoticeReceiverRig(t)
	ctx := context.Background()
	if _, err := rig.Database.Pool.Exec(ctx, `create function lose_notice_answer() returns trigger language plpgsql as $$ begin raise exception 'the test loses the answer'; end $$;
		create trigger lose_notice_answer before update on request_keys for each row when (new.idempotency_key='lost-notice' and new.status is not null) execute function lose_notice_answer()`); err != nil {
		t.Fatal(err)
	}
	input := rig.input("one complete notice\n\n<!-- legion-outbox:7 -->")
	first := rig.Send("notice-daemon", "lost-notice", input)
	requireNoticeAnswer(t, first, 201, "")
	id := apitest.DecodeBody[model.Comment](t, first).ID
	if _, err := rig.Database.Pool.Exec(ctx, `drop trigger lose_notice_answer on request_keys; update request_keys set leased_at=now()-interval '1 hour' where idempotency_key='lost-notice'`); err != nil {
		t.Fatal(err)
	}
	again := rig.Send("notice-daemon", "lost-notice", input)
	requireNoticeAnswer(t, again, 201, "")
	if got := apitest.DecodeBody[model.Comment](t, again).ID; got != id {
		t.Fatalf("recovered comment = %s, want %s", got, id)
	}
	if apitest.CountRows(t, rig.Database, "select count(*) from comments where issue_key=$1", rig.issue) != 1 {
		t.Fatal("recovery duplicated the comment")
	}
	if apitest.CountRows(t, rig.Database, "select count(*) from events where issue_key=$1 and type='comment.created'", rig.issue) != 1 {
		t.Fatal("recovery duplicated its event")
	}
	original := (*api.ServerEscapeNoticePartiesForTest(rig.Served))
	for index, render := range []func(string) string{
		func(body string) string { return body },
		func(body string) string {
			return body + "\n\n:::ask{urgency=\"med\"}\nWhich transport?\n\n- A: first\n- B: second\n:::"
		},
	} {
		key := fmt.Sprintf("render-fault-%d", index)
		before := rig.fingerprint()
		(*api.ServerEscapeNoticePartiesForTest(rig.Served)) = render
		input := rig.input("Ask [@O'Connor](dispatch://person/o'connor@example.co.uk)now.\n\n<!-- legion-outbox:8 -->")
		failed := rig.Send("notice-daemon", key, input)
		requireNoticeAnswer(t, failed, 500, "NOTICE_RENDER_FAILED")
		if before != rig.fingerprint() {
			t.Fatal("render failure wrote comment content, events or recipients")
		}
		if apitest.CountRows(t, rig.Database, "select count(*) from request_keys where idempotency_key=$1", key) != 0 {
			t.Fatal("render500 did not release its request key")
		}
		(*api.ServerEscapeNoticePartiesForTest(rig.Served)) = original
		recovered := rig.Send("notice-daemon", key, input)
		requireNoticeAnswer(t, recovered, 201, "")
		if recovered.Header().Get("Idempotency-Replayed") != "" {
			t.Fatal("render500 was cached")
		}
	}
}
