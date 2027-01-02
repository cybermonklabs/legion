//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	kindOpenQuestion     = "open question"
	kindDecision         = "decision"
	kindApproval         = "approval"
	kindAnsweredQuestion = "answered question"
	kindAnswer           = "answer"
	kindReply            = "reply"
	kindQuestionThread   = "question of a thread"
	kindCommentThread    = "comment of a thread"
	kindMessageThread    = "message of a thread"
	kindSessionQuestion  = "question of its agent"
)

func everyKindWords(places []string, kinds ...string) []string {
	var words []string
	for _, kind := range kinds {
		for _, place := range places {
			words = append(words, "HIDDEN's "+kind+" on its "+place)
		}
	}
	return words
}

type everyKind struct {
	issue, document, conversation string
	rows                          map[string]string
}

func seedEveryKind(t *testing.T, f *routedrives.SightFixture, login string) everyKind {
	t.Helper()
	handler, database := f.Rig.Handler, f.Rig.Database
	testserver.SeedMember(t, database, f.Rig.Deps, login, "full", "")
	created := func(path string, body map[string]any, as string) string {
		t.Helper()
		return writtenID(t, writtenAs(t, handler, http.StatusCreated, http.MethodPost, path, body, as))
	}
	seeded := everyKind{rows: map[string]string{}, conversation: seedConversation(t, f, login)}
	seeded.issue = apitest.CreatedIssue(t, "file HIDDEN's issue with every kind of row for "+login, f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": apitest.SightHidden, "title": "Every kind for " + login, "spec": "# Spec\n\nA passage.", "force": true})).Key
	uploaded := writtenAs(t, handler, http.StatusCreated, http.MethodPost, "/api/v1/projects/"+apitest.SightHidden+"/artifacts",
		map[string]any{"name": "kinds-" + strings.ReplaceAll(login, "@", "-") + ".md", "content": "# Kinds\n\nA passage."}, "alice")
	artifact, _ := uploaded["artifact"].(map[string]any)
	seeded.document = writtenID(t, artifact)
	for _, place := range []struct{ name, path, document string }{
		{"issue", "/api/v1/issues/" + seeded.issue, f.Lookup(`select id::text from artifacts where issue_key = $1 order by created_at limit 1`, seeded.issue)},
		{"document", "/api/v1/artifacts/" + seeded.document, seeded.document},
	} {
		word := func(kind string) string { return everyKindWords([]string{place.name}, kind)[0] }
		ask := func(kind, of, by string) string {
			id := created(place.path+"/asks", map[string]any{"question": word(kind), "asked_of": of}, by)
			seeded.rows[word(kind)] = id
			return id
		}
		ask(kindOpenQuestion, login, "alice")
		answered := ask(kindAnsweredQuestion, login, "alice")
		writtenAs(t, handler, http.StatusOK, http.MethodPost, "/api/v1/asks/"+answered+"/answer",
			map[string]any{"text": word(kindAnswer), "expected_edited_at": nil}, login)
		created(place.path+"/comments", map[string]any{"body": word(kindReply), "ask_id": answered}, login)
		apitest.SeedExec(t, database, "set the decision in a document",
			`update asks set block_id = 'kind-1', block_artifact_id = $2 where id = $1`, ask(kindDecision, login, "alice"), place.document)
		approval := apitest.RequestApproval(t, handler, place.document).ID
		apitest.SeedExec(t, database, "ask the person for the approval, in words of its own",
			`update asks set asked_of = $2, question = $3 where id = $1`, approval, login, word(kindApproval))
		seeded.rows[word(kindApproval)] = approval
		created(place.path+"/comments", map[string]any{"body": "Read this.", "ask_id": ask(kindQuestionThread, "alice", login)}, "alice")
		thread := created(place.path+"/comments", map[string]any{"body": word(kindCommentThread)}, login)
		seeded.rows[word(kindCommentThread)] = thread
		created(place.path+"/comments", map[string]any{"body": "Read this.", "reply_to": thread}, "alice")
		if place.name == "issue" {
			message := created(place.path+"/messages", map[string]any{"body": word(kindMessageThread)}, login)
			seeded.rows[word(kindMessageThread)] = message
			created(place.path+"/messages", map[string]any{"body": "Read this.", "in_reply_to": message}, "alice")
		}
		bySession := apitest.BearerRequest(t, handler, http.MethodPost, place.path+"/asks", map[string]any{
			"question": word(kindSessionQuestion), "asked_of": login, "actor": map[string]any{"kind": "session", "id": f.HiddenSession},
		})
		if bySession.Code != http.StatusCreated {
			t.Fatalf("HIDDEN's agent asks on its %s: %d %s", place.name, bySession.Code, bySession.Body.String())
		}
	}
	return seeded
}

// TestAPersonsListsShowNoKindOfRowOfAProjectTheyDoNotRead reads every kind of row that a person's lists
// can hold, each in words of its own. The sight walk asks only that a list hold something of HIDDEN, so
// it cannot tell a kind that the list leaves out from one that nobody seeded.
func TestAPersonsListsShowNoKindOfRowOfAProjectTheyDoNotRead(t *testing.T) {
	t.Parallel()
	seeded := map[string]everyKind{}
	f := routedrives.SightFixtureOn(t, sightTourRig(testserver.NewRouteTourServing(t, apptest.RegisterModules)), func(f *routedrives.SightFixture) {
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			seeded[login] = seedEveryKind(t, f, login)
		}
	})
	readers := sightReaders(t, f)
	held := []string{"issue", "document"}
	waiting := everyKindWords(held, kindOpenQuestion, kindDecision, kindApproval, kindSessionQuestion)
	threads := append(everyKindWords(held, kindQuestionThread, kindCommentThread), everyKindWords([]string{"issue"}, kindMessageThread)...)
	threads = append(threads, ownMessage, ownReply)
	answered := everyKindWords(held, kindAnsweredQuestion, kindAnswer, kindReply)
	var every []string
	every = append(append(append(every, waiting...), threads...), answered...)
	for _, list := range []struct {
		path  string
		words []string
	}{
		{"/api/v2/me/inbox?state=inbox", append(append([]string{}, waiting...), threads...)},
		{"/api/v2/me/inbox?state=unread", threads},
		{"/api/v1/inbox?assignee=me", waiting},
		{"/api/v1/inbox", waiting},
		{"/api/v2/asks?limit=100", append(append([]string{}, waiting...), everyKindWords(held, kindQuestionThread)...)},
		{"/api/v2/asks?limit=100&waiting_on=me", waiting},
		{"/api/v2/asks?limit=100&state=answered", everyKindWords(held, kindAnsweredQuestion)},
		{"/api/v2/asks?limit=20&state=answered&include=thread", everyKindWords(held, kindAnsweredQuestion, kindReply)},
		{"/api/v2/asks?limit=100&state=all&author_session=" + url.QueryEscape(f.HiddenSession), everyKindWords(held, kindSessionQuestion)},
		{"/api/v1/asks/open?project=" + apitest.SightHidden, waiting},
		{"/api/v1/asks/open?author_session=" + url.QueryEscape(f.HiddenSession), everyKindWords(held, kindSessionQuestion)},
		{"/api/v2/me/asks/by-session", nil},
		{"/api/v1/me/answers?limit=100", answered},
		{"/api/v2/me/answers?limit=100", answered},
	} {
		for _, reader := range readers {
			response := reader.send(http.MethodGet, list.path, nil)
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s as %s: %d %s", list.path, reader.name, response.Code, response.Body.String())
			}
			body := strings.ReplaceAll(response.Body.String(), `\u0027`, "'")
			if strings.Contains(list.path, "author_session=") {
				body = strings.Replace(body, `"session_id":"`+f.HiddenSession+`","as_of"`, `"session_id":"<asked for>","as_of"`, 1)
			}
			var wrong []string
			if reader.hidden {
				for _, word := range list.words {
					if !strings.Contains(body, word) {
						wrong = append(wrong, word)
					}
				}
				if len(wrong) > 0 {
					t.Errorf("GET %s as %s, who reads HIDDEN, leaves out %q", list.path, reader.name, wrong)
				}
				continue
			}
			for _, marker := range append([]string{apitest.SightHidden, f.HiddenSession, f.HiddenFile, seeded[reader.login].document}, every...) {
				if strings.Contains(body, marker) {
					wrong = append(wrong, marker)
				}
			}
			if len(wrong) > 0 {
				t.Errorf("GET %s as %s shows %q: %s", list.path, reader.name, wrong, body)
			}
		}
	}
	for word, id := range seeded[apitest.SightControl].rows {
		kind := "ask"
		switch {
		case strings.Contains(word, kindCommentThread):
			kind = "comment"
		case strings.Contains(word, kindMessageThread):
			kind = "message"
		}
		for _, reader := range readers {
			if reader.hidden {
				continue
			}
			source := func(id string) string {
				response := reader.send(http.MethodGet, "/api/v2/asks?source="+kind+":"+id, nil)
				return fmt.Sprintf("%d %s", response.Code, strings.ReplaceAll(response.Body.String(), id, "<id>"))
			}
			if hidden, missing := source(id), source("00000000-0000-4000-8000-000000000000"); hidden != missing {
				t.Errorf("GET /api/v2/asks?source=%s: of %q as %s: %s, and of one that nobody holds: %s", kind, word, reader.name, hidden, missing)
			}
		}
	}
}

var ownWrite = regexp.MustCompile(`"pinned_at":"[^"]*",|,"event_ids":\[\d+\]`)

const everyMark = `select jsonb_build_object(
	'threads', (select jsonb_agg(jsonb_build_array(thread_id, read_through, dismissed_at) order by thread_id) from user_threads where login = $1),
	'conversations', (select jsonb_agg(comment_id order by comment_id) from user_agent_comment_thread_dismissed where login = $1),
	'replies', (select jsonb_agg(reply_id order by reply_id) from user_agent_reply_read where login = $1),
	'agents', (select jsonb_agg(jsonb_build_array(session_id, read_through)) from user_agent_read where login = $1),
	'cleared', (select jsonb_agg(jsonb_build_array(session_id, cleared_before)) from user_agent_state where login = $1),
	'pins', (select jsonb_agg(session_id) from user_agent_pin where login = $1),
	'snoozes', (select jsonb_agg(thread_id order by thread_id) from user_threads where login = $1 and snoozed_until is not null),
	'documents', (select jsonb_agg(jsonb_build_array(artifact_id, version)) from user_document_reads where login = $1),
	'issues', (select jsonb_agg(jsonb_build_array(issue_key, pinned)) from user_issue_state where login = $1))::text`

// TestAPersonsMarksLeaveAProjectTheyDoNotReadAlone holds the writes of a person's own marks to a row of
// HIDDEN: a write that names one answers as one that names a row nobody holds, a write over a whole
// Inbox counts none, and neither changes a stored mark. A person's own pin of an agent is written at their
// own sign-in alone. The same write changes a mark of a person who reads HIDDEN. Of the fields of
// PUT /api/v1/me/agents/{session_id}/state it sends pinned alone: read_through, cleared_before and
// read_replies are not among its calls.
func TestAPersonsMarksLeaveAProjectTheyDoNotReadAlone(t *testing.T) {
	t.Parallel()
	seeded := map[string]everyKind{}
	f := routedrives.SightFixtureOn(t, sightTourRig(testserver.NewRouteTourServing(t, apptest.RegisterModules)), func(f *routedrives.SightFixture) {
		for _, login := range []string{apitest.SightOutsider, apitest.SightControl} {
			seeded[login] = seedEveryKind(t, f, login)
		}
	})
	readers, database, handler := sightReaders(t, f), f.Rig.Database, f.Rig.Handler
	agents := sightAgents(t, f, apitest.SightOutsider)
	f.Rig.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.Header.Set("Prefer", core.RecipientPreference)
		handler.ServeHTTP(w, r)
	})
	now := time.Now().UTC().Format(time.RFC3339Nano)
	types := []string{"question", "decision", "approval", "comment", "message", "agent"}
	question, missingID := everyKindWords([]string{"issue"}, kindOpenQuestion)[0], "00000000-0000-4000-8000-0000000000ff"
	named := func(prefix string, id func(everyKind) string, restore bool) func(string) any {
		return func(login string) any {
			rows := []string{prefix + id(seeded[login])}
			if restore {
				return map[string]any{"threads": rows, "restore": true}
			}
			return testserver.DismissBody(t, database, login, rows)
		}
	}
	thread := func(kind string) func(everyKind) string {
		return func(rows everyKind) string { return rows.rows[everyKindWords([]string{"issue"}, kind)[0]] }
	}
	conversation := func(rows everyKind) string { return rows.conversation }
	fixed := func(body any) func(string) any { return func(string) any { return body } }
	const dismiss = "/api/v1/me/inbox/dismiss"
	for _, write := range []struct {
		name, method, path string
		names              func(everyKind) string
		missing            string
		body               func(login string) any
		dismissed          bool
		own                bool
	}{
		{"mark the Inbox read", http.MethodPost, "/api/v1/me/inbox/read", nil, "", fixed(map[string]any{"read_through": now}), false, false},
		{"mark every type read", http.MethodPost, "/api/v1/me/inbox/read-by-type", nil, "", fixed(map[string]any{"read_through": now, "type": types}), false, false},
		{"mark the conversations read", http.MethodPost, "/api/v1/me/inbox/read-by-type", nil, "", fixed(map[string]any{"read_through": now, "type": []string{"agent"}}), false, false},
		{"dismiss the Inbox", http.MethodPost, dismiss, nil, "", fixed(map[string]any{"dismiss_through": now}), false, false},
		{"dismiss every type", http.MethodPost, dismiss + "-by-type", nil, "", fixed(map[string]any{"dismiss_through": now, "type": types}), false, false},
		{"dismiss the conversations", http.MethodPost, dismiss + "-by-type", nil, "", fixed(map[string]any{"dismiss_through": now, "type": []string{"agent"}}), false, false},
		{"restore the Inbox", http.MethodPost, dismiss, nil, "", fixed(map[string]any{"dismiss_through": now, "restore": true}), true, false},
		{"restore the conversations", http.MethodPost, dismiss + "-by-type", nil, "", fixed(map[string]any{"dismiss_through": now, "restore": true, "type": []string{"agent"}}), true, false},
		{"dismiss a question's thread", http.MethodPost, dismiss, thread(kindQuestionThread), missingID, named("reply:", thread(kindQuestionThread), false), false, false},
		{"dismiss a comment's thread", http.MethodPost, dismiss, thread(kindCommentThread), missingID, named("reply:", thread(kindCommentThread), false), false, false},
		{"dismiss a message's thread", http.MethodPost, dismiss, thread(kindMessageThread), missingID, named("reply:", thread(kindMessageThread), false), false, false},
		{"dismiss a conversation", http.MethodPost, dismiss, conversation, missingID, named("agent:", conversation, false), false, false},
		{"restore a comment's thread", http.MethodPost, dismiss, thread(kindCommentThread), missingID, named("reply:", thread(kindCommentThread), true), true, false},
		{"restore a conversation", http.MethodPost, dismiss, conversation, missingID, named("agent:", conversation, true), true, false},
		{"snooze a question", http.MethodPatch, "/api/v2/me/marks/ask/{id}", thread(kindOpenQuestion), missingID,
			fixed(map[string]any{"snoozed_until": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}), false, false},
		{"end a question's snooze", http.MethodPatch, "/api/v2/me/marks/ask/{id}", thread(kindOpenQuestion), missingID,
			fixed(map[string]any{"snoozed_until": nil}), true, false},
		{"read a question's thread", http.MethodPut, "/api/v1/me/threads/{id}/read", thread(kindQuestionThread), missingID, fixed(map[string]any{"read_through": now}), false, false},
		{"read a comment's thread", http.MethodPut, "/api/v1/me/threads/{id}/read", thread(kindCommentThread), missingID, fixed(map[string]any{"read_through": now}), false, false},
		{"read a message's thread", http.MethodPut, "/api/v1/me/threads/{id}/read", thread(kindMessageThread), missingID, fixed(map[string]any{"read_through": now}), false, false},
		{"read a document", http.MethodPut, "/api/v1/me/documents/{id}/read", func(rows everyKind) string { return rows.document }, missingID,
			fixed(map[string]any{"version": 1}), false, false},
		{"read an agent's file", http.MethodPut, "/api/v1/me/documents/{id}/read", func(everyKind) string { return f.HiddenFile }, missingID,
			fixed(map[string]any{"version": 1}), false, false},
		{"pin an issue", http.MethodPut, "/api/v1/me/issues/{id}/state", func(rows everyKind) string { return rows.issue }, apitest.SightHidden + "-1999999999",
			fixed(map[string]any{"pinned": true}), false, false},
		{"pin an agent", http.MethodPut, "/api/v1/me/agents/{id}/state", func(everyKind) string { return f.HiddenSession }, missingID,
			fixed(map[string]any{"pinned": true}), false, true},
	} {
		callers := readers
		if write.own {
			callers = append(slices.Clip(readers), agents...)
		}
		for _, reader := range callers {
			login := reader.login
			apitest.SeedExec(t, database, "set the person's marks back", `
				with replies as (delete from user_agent_reply_read where login = $1), conversations as (delete from user_agent_comment_thread_dismissed where login = $1),
					agents as (delete from user_agent_read where login = $1), cleared as (delete from user_agent_state where login = $1),
					pins as (delete from user_agent_pin where login = $1), snoozes as (delete from user_threads where login = $1 and read_through is null),
					documents as (delete from user_document_reads where login = $1), issues as (delete from user_issue_state where login = $1)
				update user_threads set read_through = now() - interval '1 day', dismissed_at = case when $2 then now() - interval '1 hour' end, snoozed_until = null
				where login = $1 and read_through is not null`,
				login, write.dismissed)
			if write.dismissed {
				apitest.SeedExec(t, database, "dismiss the person's conversation",
					`insert into user_agent_comment_thread_dismissed (login, comment_id, dismissed_at) values ($1, $2::uuid, now() - interval '1 hour')`,
					login, seeded[login].conversation)
				storetest.PutAside(t, database.Pool, login, seeded[login].rows[question], time.Now().Add(24*time.Hour))
			}
			encoded, err := json.Marshal(write.body(login))
			if err != nil {
				t.Fatal(err)
			}
			id := ""
			if write.names != nil {
				id = write.names(seeded[login])
			}
			send := func(id string, body string) string {
				response := reader.send(write.method, strings.ReplaceAll(write.path, "{id}", id), json.RawMessage(body))
				return fmt.Sprintf("%d %s", response.Code, strings.TrimSpace(response.Body.String()))
			}
			compared := func(answer string) string {
				if write.own {
					return ownWrite.ReplaceAllString(answer, "")
				}
				return answer
			}
			before := f.Lookup(everyMark, login)
			answer := send(id, string(encoded))
			changed := f.Lookup(everyMark, login) != before
			if shown := strings.Contains(answer, `"pinned_at":"`); write.own && shown != reader.own {
				t.Errorf("%s as %s answered with the person's pin %t: %s", write.name, reader.name, shown, answer)
			}
			if refused := strings.HasPrefix(answer, "403 ") && strings.Contains(answer, `"`+apicode.SessionScope.Name()+`"`); write.own && refused == reader.own {
				t.Errorf("%s as %s: %s, want 403 %s only away from the person's own sign-in", write.name, reader.name, answer, apicode.SessionScope.Name())
			}
			answer = compared(answer)
			if reader.hidden {
				if !changed || !strings.HasPrefix(answer, "20") {
					t.Errorf("%s as %s, who reads HIDDEN: changed a mark %t and answered %s, want a change", write.name, reader.name, changed, answer)
				}
				continue
			}
			if changed != (write.own && reader.own) {
				t.Errorf("%s as %s changed a mark %t: %s, from %s", write.name, reader.name, changed, f.Lookup(everyMark, login), before)
			}
			if write.names == nil {
				if !strings.HasPrefix(answer, `200 {"marked":0,`) && !strings.HasPrefix(answer, `200 {"dismissed":0,`) {
					t.Errorf("%s as %s answered %s, want none", write.name, reader.name, answer)
				}
				continue
			}
			if missing := send(write.missing, strings.ReplaceAll(string(encoded), id, write.missing)); strings.ReplaceAll(answer, id, write.missing) != compared(missing) {
				t.Errorf("%s as %s answered %s, and for a row that nobody holds %s", write.name, reader.name, answer, missing)
			}
		}
	}
}
