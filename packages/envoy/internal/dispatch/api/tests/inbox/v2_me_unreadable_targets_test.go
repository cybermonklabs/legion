//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const markRigReader = "bob@example.com"

const markRigNewestReply = "00000000-0000-4000-8000-000000000001"

var callerMarkTables = []string{
	"user_threads", "user_agent_thread_dismissed", "user_ask_snooze", "user_document_reads", "user_issue_state",
	"user_agent_state", "user_agent_read", "user_agent_reply_read", "user_agent_pin",
}

func callerMarkRows(t *testing.T, database *store.Store, login string) map[string]string {
	t.Helper()
	rows := map[string]string{}
	for _, table := range callerMarkTables {
		var held string
		if err := database.Pool.QueryRow(t.Context(),
			`select coalesce(string_agg(t::text, ' ' order by t::text), '') from `+table+` t where t.login = $1`, login,
		).Scan(&held); err != nil {
			t.Fatalf("read %s's rows of %s: %v", login, table, err)
		}
		rows[table] = held
	}
	var events int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from events where actor->>'id' = $1`, login).Scan(&events); err != nil {
		t.Fatalf("count %s's events: %v", login, err)
	}
	rows["events"] = strconv.Itoa(events)
	return rows
}

type markRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
}

func newMarkRig(t *testing.T, options testserver.TestServerOptions) markRig {
	t.Helper()
	live := true
	sent := []map[string]any{}
	listener := apitest.SessionListener(t, &live, &sent)
	testcleanup.Add(t, listener.Close)
	options.EnvoyURL = listener.URL
	handler, database, deps := testserver.NewTestServer(t, options)
	apitest.CreateTestProject(t, handler, countsPublicProject, countsPrivateProject)
	apitest.SeedExec(t, database, "the sessions' projects", `insert into session_projects (session_id, project_key) values ('s1', $1), ('s2', $2)`,
		countsPublicProject, countsPrivateProject)
	apitest.SeedExec(t, database, "the reader's own session", `insert into session_owners (session_id, login) values ('s1', $1)`, markRigReader)
	apitest.SeedExec(t, database, "the filled session pairs", `insert into session_projects_filled default values on conflict do nothing`)
	return markRig{handler: handler, database: database, deps: deps}
}

func (rig markRig) makePrivate(t *testing.T) {
	t.Helper()
	makeInboxFixtureProjectPrivate(t, rig.database, rig.deps)
	testserver.SeedMember(t, rig.database, rig.deps, markRigReader, "full", countsPrivateProject)
}

func (rig markRig) issue(t *testing.T, project string) string {
	t.Helper()
	return apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "A release checklist"}, markRigReader)).Key
}

func (rig markRig) commentThread(t *testing.T, issue string) string {
	t.Helper()
	root := apitest.CreateThreadComment(t, rig.handler, issue, map[string]any{"body": "Is it ready?"}, markRigReader).ID
	apitest.CreateThreadComment(t, rig.handler, issue, map[string]any{"body": "Yes.", "reply_to": root}, "alice")
	return root
}

func (rig markRig) messageThread(t *testing.T, issue string) (root, reply string) {
	t.Helper()
	root = apitest.CreateIssueMessage(t, rig.handler, issue, map[string]any{"body": "Who signs the release?"}, markRigReader).ID
	reply = apitest.CreateIssueMessage(t, rig.handler, issue, map[string]any{"body": "Alice does.", "in_reply_to": root}, "alice").ID
	return root, reply
}

func (rig markRig) directMessage(t *testing.T, login, session string) string {
	t.Helper()
	created := apitest.PostAgentMessage(t, rig.handler, session, map[string]any{"body": "Where is the runbook?", "delivery": "aside"}, login)
	if created.Code != http.StatusCreated {
		t.Fatalf("%s's direct message to %s: status=%d body=%s", login, session, created.Code, created.Body.String())
	}
	root := apitest.DecodeBody[model.Message](t, created).ID
	testserver.AwaitIntentsSettled(t, rig.database, root)
	return root
}

func (rig markRig) ownDirectThread(t *testing.T, session string) (root, reply string) {
	t.Helper()
	root = rig.directMessage(t, markRigReader, session)
	replied := apitest.BearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply?follow_up=true", map[string]any{
		"actor": map[string]any{"kind": "session", "id": session}, "attempt": 1, "body": "In the wiki.",
	})
	if replied.Code != http.StatusCreated {
		t.Fatalf("the session's reply to the reader: status=%d body=%s", replied.Code, replied.Body.String())
	}
	return root, apitest.DecodeBody[model.Message](t, replied).ID
}

func (rig markRig) revoke(t *testing.T) {
	t.Helper()
	apitest.AccessWrite(t, rig.database, "remove the reader from the private project's access list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, countsPrivateProject, access.PrincipalPerson,
			markRigReader, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
}

type markTarget struct {
	name, kind, id string
}

func (target markTarget) path() string {
	return "/api/v2/me/marks/" + target.kind + "/" + target.id
}

func (target markTarget) body(readThrough string) map[string]any {
	if target.kind == "message" {
		return map[string]any{"dismissed": true, "newest_reply": markRigNewestReply, "unread_replies": []string{}}
	}
	return map[string]any{"read_through": readThrough}
}

func (target markTarget) item(readThrough string) map[string]any {
	return markItem(target.kind, target.id, target.body(readThrough))
}

func (target markTarget) notFound() string {
	if target.kind == "message" {
		return "MESSAGE_NOT_FOUND"
	}
	return "THREAD_NOT_FOUND"
}

func markItem(kind, id string, fields map[string]any) map[string]any {
	item := maps.Clone(fields)
	item["kind"], item["id"] = kind, id
	return item
}

func (rig markRig) requireMarksAnswer(t *testing.T, target markTarget, readThrough string) {
	t.Helper()
	answers := map[string]*httptest.ResponseRecorder{
		"GET one":   apitest.DispatchRequest(t, rig.handler, http.MethodGet, target.path(), nil, markRigReader),
		"PATCH one": apitest.DispatchRequest(t, rig.handler, http.MethodPatch, target.path(), target.body(readThrough), markRigReader),
		"PATCH many": apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks",
			map[string]any{"items": []map[string]any{target.item(readThrough)}}, markRigReader),
	}
	for name, answer := range answers {
		if answer.Code != http.StatusOK {
			t.Errorf("%s of the readable %s: %d %s, want 200", name, target.name, answer.Code, answer.Body.String())
		}
	}
}

// TestMarksAnswerAThreadOrMessageTheCallerCannotReadAsAMissingOneAndWriteNothing holds the marks routes to
// one answer for a thread or message the caller cannot read and for an id nothing holds: the bulk
// PATCH /api/v2/me/marks at each place in its items, the single GET and PATCH, and the stored
// answer of a keyed PATCH replayed after the caller lost access. No refused request writes a mark
// or an event. The readable controls keep their 200, and the last control shows that the snapshot
// sees a write the refused requests would have made.
func TestMarksAnswerAThreadOrMessageTheCallerCannotReadAsAMissingOneAndWriteNothing(t *testing.T) {
	t.Parallel()
	rig := newMarkRig(t, testserver.TestServerOptions{})
	othersRoot := rig.directMessage(t, "alice", "s2")
	ownRoot, ownReply := rig.ownDirectThread(t, "s1")
	public, private := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	hiddenAsk := apitest.CreateAnswerListAsk(t, rig.handler, private, "Which day do we ship?").ID
	document := testserver.CreateProjectDocument(t, rig.handler, countsPublicProject, "Runbook", "# Runbook\n\nStep one.\n").ID
	rig.makePrivate(t)
	hiddenComment, readableComment := rig.commentThread(t, private), rig.commentThread(t, public)
	hiddenRoot, hiddenReply := rig.messageThread(t, private)
	readableRoot, readableReply := rig.messageThread(t, public)
	readThrough := time.Now().UTC().Format(time.RFC3339Nano)
	snooze := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)

	revoked := []markTarget{
		{"comment thread", "thread", hiddenComment},
		{"message root", "message", hiddenRoot},
		{"message reply", "message", hiddenReply},
	}
	for i, target := range revoked {
		stored := apitest.KeyedRequest(t, rig.handler, http.MethodPatch, target.path(), target.body(readThrough), markRigReader, fmt.Sprintf("stored-%d", i))
		if stored.Code != http.StatusOK {
			t.Fatalf("the keyed %s mark while the reader could read it: %d %s", target.name, stored.Code, stored.Body.String())
		}
	}
	for _, target := range []markTarget{
		{"own Agent thread", "thread", ownRoot},
		{"own direct Agent message", "message", ownRoot},
		{"own direct Agent reply", "message", ownReply},
	} {
		t.Run("readable "+target.name, func(t *testing.T) { rig.requireMarksAnswer(t, target, readThrough) })
	}
	rig.revoke(t)

	hidden := []markTarget{
		{"comment thread", "thread", hiddenComment},
		{"issue message thread", "thread", hiddenRoot},
		{"Agent thread", "thread", othersRoot},
		{"message root", "message", hiddenRoot},
		{"message reply", "message", hiddenReply},
		{"another person's direct Agent message", "message", othersRoot},
	}
	missingAsk, missingDocument := uuid.NewString(), uuid.NewString()
	ask := func(id string) map[string]any { return markItem("ask", id, map[string]any{"snoozed_until": snooze}) }
	readable := markItem("thread", readableComment, map[string]any{"read_through": readThrough})
	positions := []struct {
		name  string
		items func(item map[string]any) []map[string]any
		code  func(target markTarget) string
	}{
		{"alone", func(item map[string]any) []map[string]any { return []map[string]any{item} }, markTarget.notFound},
		{"after a readable thread mark", func(item map[string]any) []map[string]any { return []map[string]any{readable, item} }, markTarget.notFound},
		{"before a missing ask", func(item map[string]any) []map[string]any { return []map[string]any{item, ask(missingAsk)} },
			func(markTarget) string { return "ASK_NOT_FOUND" }},
		{"after a missing ask", func(item map[string]any) []map[string]any { return []map[string]any{ask(missingAsk), item} },
			func(markTarget) string { return "ASK_NOT_FOUND" }},
		{"before a hidden ask", func(item map[string]any) []map[string]any { return []map[string]any{item, ask(hiddenAsk)} },
			func(markTarget) string { return "ASK_NOT_FOUND" }},
		{"before a missing document", func(item map[string]any) []map[string]any {
			return []map[string]any{item, markItem("document", missingDocument, map[string]any{"read_version": 1})}
		}, func(markTarget) string { return "ARTIFACT_NOT_FOUND" }},
		{"before a refused document mark", func(item map[string]any) []map[string]any {
			return []map[string]any{item, markItem("document", document, map[string]any{"read_version": -1})}
		}, markTarget.notFound},
	}
	for _, target := range hidden {
		for _, position := range positions {
			t.Run(target.name+"/"+position.name, func(t *testing.T) {
				missing := target
				missing.id = uuid.NewString()
				before := callerMarkRows(t, rig.database, markRigReader)
				refused := apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks",
					map[string]any{"items": position.items(target.item(readThrough))}, markRigReader)
				absent := apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks",
					map[string]any{"items": position.items(missing.item(readThrough))}, markRigReader)
				if code, _ := testserver.RefusalOf(t, absent); absent.Code != http.StatusNotFound || code != position.code(target) {
					t.Errorf("marks naming a missing %s %s: %d %s, want 404 %s", target.name, position.name,
						absent.Code, absent.Body.String(), position.code(target))
				}
				for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(missing.id, target.id)) {
					t.Errorf("marks naming the unreadable %s %s: %s", target.name, position.name, difference)
				}
				if after := callerMarkRows(t, rig.database, markRigReader); !maps.Equal(after, before) {
					t.Errorf("the refused marks changed the reader's rows from %v to %v", before, after)
				}
			})
		}
	}
	for _, target := range hidden {
		t.Run(target.name+"/one mark", func(t *testing.T) {
			missing := target
			missing.id = uuid.NewString()
			before := callerMarkRows(t, rig.database, markRigReader)
			for _, method := range []string{http.MethodGet, http.MethodPatch} {
				var body any
				if method == http.MethodPatch {
					body = target.body(readThrough)
				}
				refused := apitest.DispatchRequest(t, rig.handler, method, target.path(), body, markRigReader)
				absent := apitest.DispatchRequest(t, rig.handler, method, missing.path(), body, markRigReader)
				if code, _ := testserver.RefusalOf(t, absent); absent.Code != http.StatusNotFound || code != target.notFound() {
					t.Errorf("%s of a missing %s: %d %s, want 404 %s", method, target.name, absent.Code, absent.Body.String(), target.notFound())
				}
				for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(missing.id, target.id)) {
					t.Errorf("%s of the unreadable %s: %s", method, target.name, difference)
				}
			}
			if after := callerMarkRows(t, rig.database, markRigReader); !maps.Equal(after, before) {
				t.Errorf("the refused marks changed the reader's rows from %v to %v", before, after)
			}
		})
	}
	for i, target := range revoked {
		t.Run(target.name+"/stored answer", func(t *testing.T) {
			missing := target
			missing.id = uuid.NewString()
			key, missingKey := fmt.Sprintf("stored-%d", i), fmt.Sprintf("absent-%d", i)
			before := callerMarkRows(t, rig.database, markRigReader)
			refused := apitest.KeyedRequest(t, rig.handler, http.MethodPatch, target.path(), target.body(readThrough), markRigReader, key)
			absent := apitest.KeyedRequest(t, rig.handler, http.MethodPatch, missing.path(), missing.body(readThrough), markRigReader, missingKey)
			if apitest.Replayed(refused) {
				t.Errorf("the keyed %s mark replayed its stored answer after the reader lost access: %d %s",
					target.name, refused.Code, refused.Body.String())
			}
			if code, _ := testserver.RefusalOf(t, absent); absent.Code != http.StatusNotFound || code != target.notFound() {
				t.Errorf("the keyed mark of a missing %s: %d %s, want 404 %s", target.name, absent.Code, absent.Body.String(), target.notFound())
			}
			for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(missingKey, key, missing.id, target.id)) {
				t.Errorf("the keyed mark of the unreadable %s: %s", target.name, difference)
			}
			if after := callerMarkRows(t, rig.database, markRigReader); !maps.Equal(after, before) {
				t.Errorf("the refused keyed mark changed the reader's rows from %v to %v", before, after)
			}
		})
	}
	for _, target := range []markTarget{
		{"comment thread", "thread", readableComment},
		{"issue message thread", "thread", readableRoot},
		{"message root", "message", readableRoot},
		{"message reply", "message", readableReply},
	} {
		t.Run("readable "+target.name, func(t *testing.T) { rig.requireMarksAnswer(t, target, readThrough) })
	}
	t.Run("a readable mark writes", func(t *testing.T) {
		before := callerMarkRows(t, rig.database, markRigReader)
		later := markItem("thread", readableComment, map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)})
		answer := apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{later}}, markRigReader)
		if after := callerMarkRows(t, rig.database, markRigReader); answer.Code != http.StatusOK || maps.Equal(after, before) {
			t.Errorf("the readable thread's later read mark: %d %s, and the reader's rows did not change: the snapshot sees no write",
				answer.Code, answer.Body.String())
		}
	})
}

// TestMuteAnswersAHiddenThreadAsAMissingOneBesideAStaleOne holds POST /api/v2/me/inbox/mute to one
// answer for several threads, one the caller cannot read, one stale and an Agent thread of another
// person, and for the same call with ids nothing holds in place of the first and the last; neither
// writes anything, and the stale thread muted with its current version shows the call can write.
func TestMuteAnswersAHiddenThreadAsAMissingOneBesideAStaleOne(t *testing.T) {
	t.Parallel()
	rig := newMarkRig(t, testserver.TestServerOptions{InboxMuteEnabled: true})
	othersRoot := rig.directMessage(t, "alice", "s2")
	rig.makePrivate(t)
	public, private := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	hidden, stale := rig.commentThread(t, private), rig.commentThread(t, public)
	drawn := testserver.SeenRepliesOf(t, rig.database, markRigReader, []string{api.InboxDismissReplyPrefixForTest + hidden, api.InboxDismissReplyPrefixForTest + stale})
	apitest.CreateThreadComment(t, rig.handler, public, map[string]any{"body": "One more thing.", "reply_to": stale}, "alice")
	rig.revoke(t)
	mute := func(thread, root string) *httptest.ResponseRecorder {
		rows := []string{api.InboxDismissReplyPrefixForTest + thread, api.InboxDismissReplyPrefixForTest + stale, api.InboxDismissAgentPrefixForTest + root}
		return apitest.DispatchRequest(t, rig.handler, http.MethodPost, apitest.MuteRoute, map[string]any{"threads": rows, "seen_replies": map[string]any{
			rows[0]: drawn[api.InboxDismissReplyPrefixForTest+hidden],
			rows[1]: drawn[api.InboxDismissReplyPrefixForTest+stale],
			rows[2]: map[string]any{"newest_reply": markRigNewestReply, "unread_replies": []string{}},
		}}, markRigReader)
	}
	before := callerMarkRows(t, rig.database, markRigReader)
	missingThread, missingRoot := uuid.NewString(), uuid.NewString()
	refused, absent := mute(hidden, othersRoot), mute(missingThread, missingRoot)
	if absent.Code != http.StatusOK || apitest.DismissedBy(t, absent) != 0 {
		t.Errorf("mute of a missing thread beside a stale one: %d %s, want 200 with nothing muted", absent.Code, absent.Body.String())
	}
	for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(missingThread, hidden, missingRoot, othersRoot)) {
		t.Errorf("mute of the unreadable thread beside a stale one: %s", difference)
	}
	if after := callerMarkRows(t, rig.database, markRigReader); !maps.Equal(after, before) {
		t.Errorf("the mutes that named no thread the reader may mute changed the reader's rows from %v to %v", before, after)
	}
	apitest.RequireMuteCount(t, rig.handler, markRigReader, testserver.DismissBody(t, rig.database, markRigReader, []string{api.InboxDismissReplyPrefixForTest + stale}), 1)
}

// TestMarksAnswerADocumentOrIssueTheCallerCannotReadAsAMissingOneAndWriteNothing holds the marks routes
// to one answer for a document or issue the caller can no longer read and for one nothing holds: the
// single GET and PATCH, the bulk PATCH alone and after a readable mark, and v1's write of an issue's
// state. The marks the caller wrote while they could read both stay as they were.
func TestMarksAnswerADocumentOrIssueTheCallerCannotReadAsAMissingOneAndWriteNothing(t *testing.T) {
	t.Parallel()
	rig := newMarkRig(t, testserver.TestServerOptions{})
	public, private := rig.issue(t, countsPublicProject), rig.issue(t, countsPrivateProject)
	hiddenDocument := testserver.CreateProjectDocument(t, rig.handler, countsPrivateProject, "Runbook", "# Runbook\n\nStep one.\n").ID
	rig.makePrivate(t)
	bodies := map[string]map[string]any{"document": {"read_version": 1}, "issue": {"last_read_seq": 1, "seq": 1}}
	send := func(method, path string, body any) *httptest.ResponseRecorder {
		return apitest.DispatchRequest(t, rig.handler, method, path, body, markRigReader)
	}
	targets := []struct{ hidden, missing markTarget }{
		{markTarget{"document", "document", hiddenDocument}, markTarget{"document", "document", uuid.NewString()}},
		{markTarget{"issue", "issue", private}, markTarget{"issue", "issue", countsPublicProject + "-9999"}},
	}
	for _, target := range targets {
		if marked := send(http.MethodPatch, target.hidden.path(), bodies[target.hidden.kind]); marked.Code != http.StatusOK {
			t.Fatalf("mark the %s while the reader could read it: %d %s", target.hidden.name, marked.Code, marked.Body.String())
		}
	}
	rig.revoke(t)
	readable := markItem("issue", public, map[string]any{"last_read_seq": 1, "seq": 1})
	for _, target := range targets {
		written := map[string]any{"document": map[string]any{"read_version": 2}, "issue": map[string]any{"last_read_seq": 2, "seq": 2}}[target.hidden.kind]
		item := func(id string) map[string]any { return markItem(target.hidden.kind, id, written.(map[string]any)) }
		requests := map[string]func(of markTarget) *httptest.ResponseRecorder{
			"GET one":   func(of markTarget) *httptest.ResponseRecorder { return send(http.MethodGet, of.path(), nil) },
			"PATCH one": func(of markTarget) *httptest.ResponseRecorder { return send(http.MethodPatch, of.path(), written) },
			"PATCH many": func(of markTarget) *httptest.ResponseRecorder {
				return send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{item(of.id)}})
			},
			"PATCH many after a readable one": func(of markTarget) *httptest.ResponseRecorder {
				return send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{readable, item(of.id)}})
			},
		}
		if target.hidden.kind == "issue" {
			requests["PUT /api/v1/me/issues/{key}/state"] = func(of markTarget) *httptest.ResponseRecorder {
				return send(http.MethodPut, "/api/v1/me/issues/"+of.id+"/state", map[string]any{"pinned": true})
			}
		}
		for name, request := range requests {
			t.Run(target.hidden.name+"/"+strings.ReplaceAll(name, "/", " "), func(t *testing.T) {
				before := callerMarkRows(t, rig.database, markRigReader)
				refused, absent := request(target.hidden), request(target.missing)
				if absent.Code != http.StatusNotFound {
					t.Errorf("%s of a missing %s: %d %s, want 404", name, target.hidden.name, absent.Code, absent.Body.String())
				}
				for _, difference := range apitest.AnswerDifferences(refused, absent, strings.NewReplacer(target.missing.id, target.hidden.id)) {
					t.Errorf("%s of the unreadable %s: %s", name, target.hidden.name, difference)
				}
				if after := callerMarkRows(t, rig.database, markRigReader); !maps.Equal(after, before) {
					t.Errorf("the refused marks changed the reader's rows from %v to %v", before, after)
				}
			})
		}
	}
	if answer := send(http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{readable}}); answer.Code != http.StatusOK {
		t.Errorf("the readable issue's mark alone: %d %s, want 200", answer.Code, answer.Body.String())
	}
}

// TestTheMarksPageLeavesOutTheMarksOnWhatItsCallerCannotRead holds GET /api/v2/me/marks to the marks on
// what the caller reads now, in the page and in its total: of each kind, of all kinds, and by id.
func TestTheMarksPageLeavesOutTheMarksOnWhatItsCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newMarkRig(t, testserver.TestServerOptions{})
	marked := map[string]map[string]string{"issue": {}, "document": {}, "thread": {}, "message": {}, "ask": {}}
	snooze := time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	for project, session := range map[string]string{countsPublicProject: "s1", countsPrivateProject: "s2"} {
		issue := rig.issue(t, project)
		document := testserver.CreateProjectDocument(t, rig.handler, project, "Runbook", "# Runbook\n\nStep one.\n").ID
		thread := rig.commentThread(t, issue)
		ask := apitest.CreateAnswerListAsk(t, rig.handler, issue, "Which day do we ship?").ID
		message, _ := rig.ownDirectThread(t, session)
		if dismissed := testserver.DismissRows(t, rig.handler, rig.database, markRigReader, api.InboxDismissAgentPrefixForTest+message); dismissed != 1 {
			t.Fatalf("dismissed %d threads with %s, want 1", dismissed, session)
		}
		answer := apitest.DispatchRequest(t, rig.handler, http.MethodPatch, "/api/v2/me/marks", map[string]any{"items": []map[string]any{
			markItem("issue", issue, map[string]any{"last_read_seq": 1, "seq": 1}),
			markItem("document", document, map[string]any{"read_version": 1}),
			markItem("thread", thread, map[string]any{"read_through": time.Now().UTC().Format(time.RFC3339Nano)}),
			markItem("ask", ask, map[string]any{"snoozed_until": snooze}),
		}}, markRigReader)
		if answer.Code != http.StatusOK {
			t.Fatalf("mark %s's items: %d %s", project, answer.Code, answer.Body.String())
		}
		for kind, id := range map[string]string{"issue": issue, "document": document, "thread": thread, "message": message, "ask": ask} {
			marked[kind][project] = id
		}
	}
	rig.makePrivate(t)
	require := func(when string, projects ...string) {
		t.Helper()
		var all, everyID []string
		read := func(query string, want []string) {
			t.Helper()
			response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/marks?"+query, nil, markRigReader)
			if response.Code != http.StatusOK {
				t.Fatalf("%s, GET /api/v2/me/marks?%s: %d %s", when, query, response.Code, response.Body.String())
			}
			page := apitest.DecodeBody[struct {
				Items []struct {
					Kind string `json:"kind"`
					ID   string `json:"id"`
				} `json:"items"`
				Total int `json:"total"`
			}](t, response)
			got := []string{}
			for _, item := range page.Items {
				if item.Kind != "agent" {
					got = append(got, item.ID)
				}
			}
			slices.Sort(got)
			want = slices.Sorted(slices.Values(want))
			if !slices.Equal(got, want) || page.Total != len(page.Items) {
				t.Errorf("%s, GET /api/v2/me/marks?%s names %v, total %d of %d items, want %v and its own count",
					when, query, got, page.Total, len(page.Items), want)
			}
		}
		for kind, ids := range marked {
			var want, asked []string
			for project, id := range ids {
				asked = append(asked, id)
				if slices.Contains(projects, project) {
					want = append(want, id)
				}
			}
			read(url.Values{"kind": {kind}}.Encode(), want)
			read(url.Values{"kind": {kind}, "id": asked}.Encode(), want)
			all, everyID = append(all, want...), append(everyID, asked...)
		}
		read("", all)
		read(url.Values{"id": everyID}.Encode(), all)
		texts, readable := []string{}, []string{}
		for project, id := range marked["issue"] {
			texts = append(texts, id)
			if slices.Contains(projects, project) {
				readable = append(readable, id)
			}
		}
		read(url.Values{"id": texts}.Encode(), readable)
	}
	require("while the reader reads both projects", countsPublicProject, countsPrivateProject)
	rig.revoke(t)
	require("after the reader lost "+countsPrivateProject, countsPublicProject)
}

// TestTheThreadListsLeaveOutAnAgentConversationTheirCallerCannotRead holds GET /api/v1/me/replies and
// GET /api/v2/me/threads to the caller's direct conversations that they read now: in each state, in the
// counts, and in the dismissed view's pages before and after a position. The hidden conversation is
// the newest but one of the dismissed, so a page of one row has to pass over it.
func TestTheThreadListsLeaveOutAnAgentConversationTheirCallerCannotRead(t *testing.T) {
	t.Parallel()
	rig := newMarkRig(t, testserver.TestServerOptions{})
	open, _ := rig.ownDirectThread(t, "s1")
	openHidden, _ := rig.ownDirectThread(t, "s2")
	var dismissed []string
	for _, session := range []string{"s1", "s2", "s1"} {
		root, _ := rig.ownDirectThread(t, session)
		if count := testserver.DismissRows(t, rig.handler, rig.database, markRigReader, api.InboxDismissAgentPrefixForTest+root); count != 1 {
			t.Fatalf("dismissed %d threads with %s, want 1", count, session)
		}
		dismissed = append(dismissed, root)
	}
	oldest, hidden, newest := dismissed[0], dismissed[1], dismissed[2]
	rig.makePrivate(t)
	v1 := func(query string) displaymodel.MyRepliesResponse {
		t.Helper()
		return apitest.GetMyReplies(t, rig.handler, markRigReader, "?kind=agent&"+query)
	}
	threadsOf := func(rows []displaymodel.MyReplyRow) []string {
		threads := make([]string, len(rows))
		for index, row := range rows {
			threads[index] = row.ThreadID
		}
		return threads
	}
	v2 := func(query string) (threads []string, total *int) {
		t.Helper()
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/me/threads?kind=agent&"+query, nil, markRigReader)
		if response.Code != http.StatusOK {
			t.Fatalf("GET /api/v2/me/threads?kind=agent&%s: %d %s", query, response.Code, response.Body.String())
		}
		page := apitest.DecodeBody[struct {
			Items []displaymodel.MyReplyRow `json:"items"`
			Total *int                      `json:"total"`
		}](t, response)
		return threadsOf(page.Items), page.Total
	}
	require := func(when string, inbox, view []string) {
		t.Helper()
		for _, state := range []string{"unread", "inbox"} {
			for _, limit := range []string{"", "&limit=50"} {
				page := v1("state=" + state + limit)
				if got := threadsOf(page.Rows); !slices.Equal(got, inbox) || page.Total != len(inbox) {
					t.Errorf("%s, v1 state=%s%s: %v, total %d, want %v", when, state, limit, got, page.Total, inbox)
				}
			}
			if got, total := v2("state=" + state); !slices.Equal(got, inbox) || total == nil || *total != len(inbox) {
				t.Errorf("%s, v2 state=%s: %v, total %v, want %v", when, state, got, total, inbox)
			}
		}
		if got := threadsOf(v1("state=dismissed").Rows); !slices.Equal(got, view) {
			t.Errorf("%s, v1 state=dismissed: %v, want %v", when, got, view)
		}
		if got, _ := v2("state=dismissed"); !slices.Equal(got, view) {
			t.Errorf("%s, v2 state=dismissed: %v, want %v", when, got, view)
		}
	}
	require("while the reader reads both projects", []string{openHidden, open}, []string{newest, hidden, oldest})
	position := func(thread string) string {
		t.Helper()
		row := apitest.ReplyRow(t, v1("state=dismissed"), thread)
		return url.QueryEscape(row.DismissedAt.Format(time.RFC3339Nano) + "," + thread)
	}
	fromNewest, fromOldest := position(newest), position(oldest)
	rig.revoke(t)
	require("after the reader lost "+countsPrivateProject, []string{open}, []string{newest, oldest})

	first := v1("state=dismissed&limit=1")
	if got := threadsOf(first.Rows); !slices.Equal(got, []string{newest}) || first.NextCursor == "" {
		t.Fatalf("v1's first dismissed thread: %v, next cursor %q, want %s and a cursor", got, first.NextCursor, newest)
	}
	if got := threadsOf(v1("state=dismissed&limit=1&cursor=" + url.QueryEscape(first.NextCursor)).Rows); !slices.Equal(got, []string{oldest}) {
		t.Errorf("v1's next dismissed thread: %v, want %s", got, oldest)
	}
	for query, want := range map[string]string{
		"before=" + fromNewest: oldest, "after=" + fromOldest: newest, "after=" + fromOldest + "&before=" + fromNewest: "",
	} {
		got, _ := v2("state=dismissed&limit=1&" + query)
		if strings.Join(got, ",") != want {
			t.Errorf("v2 state=dismissed&limit=1&%s: %v, want [%s]", query, got, want)
		}
	}
}
