//go:build testhooks

package inbox_test

import (
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/inbox"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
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

func (rig markRig) ownDirectThread(t *testing.T) (root, reply string) {
	t.Helper()
	root = rig.directMessage(t, markRigReader, "s1")
	replied := apitest.ReplyTo(t, rig.handler, root, "In the wiki.")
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
	ownRoot, ownReply := rig.ownDirectThread(t)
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
	drawn := testserver.SeenRepliesOf(t, rig.database, markRigReader, []string{inbox.InboxDismissReplyPrefixForTest + hidden, inbox.InboxDismissReplyPrefixForTest + stale})
	apitest.CreateThreadComment(t, rig.handler, public, map[string]any{"body": "One more thing.", "reply_to": stale}, "alice")
	rig.revoke(t)
	mute := func(thread, root string) *httptest.ResponseRecorder {
		rows := []string{inbox.InboxDismissReplyPrefixForTest + thread, inbox.InboxDismissReplyPrefixForTest + stale, inbox.InboxDismissAgentPrefixForTest + root}
		return apitest.DispatchRequest(t, rig.handler, http.MethodPost, apitest.MuteRoute, map[string]any{"threads": rows, "seen_replies": map[string]any{
			rows[0]: drawn[inbox.InboxDismissReplyPrefixForTest+hidden],
			rows[1]: drawn[inbox.InboxDismissReplyPrefixForTest+stale],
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
	apitest.RequireMuteCount(t, rig.handler, markRigReader, testserver.DismissBody(t, rig.database, markRigReader, []string{inbox.InboxDismissReplyPrefixForTest + stale}), 1)
}
