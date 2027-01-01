//go:build testhooks

package routes_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type marksOnProject struct{ issue, document, unread, session, ask string }

func (w *callerWorld) markProject(t *testing.T, project string) marksOnProject {
	t.Helper()
	issue := apitest.RequireCreatedIssue(t, apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues",
		map[string]any{"project": project, "title": "The marks of " + project, "force": true}, "alice")).Key
	document := func(name string) string {
		t.Helper()
		return testserver.CreateIssueDocument(t, w.handler, issue, name, "# "+name+"\n\nStep one.\n").ID
	}
	marked := marksOnProject{issue: issue, document: document("Plan"), unread: document("Notes"), session: "ses_marked_" + uuid.NewString()[:8]}
	w.placeSession(t, marked.session, project)
	marked.ask = w.answeredByAlice(t, issue, "Which way does "+project+" go?")
	return marked
}

func (w *callerWorld) answeredByAlice(t *testing.T, issue, question string) string {
	t.Helper()
	opened := apitest.DispatchRequest(t, w.handler, http.MethodPost, "/api/v1/issues/"+issue+"/asks", map[string]any{"question": question}, "alice")
	apitest.RequireTaken(t, "open a question of "+issue, opened, http.StatusCreated)
	return apitest.AnswerPartAsk(t, w.handler, apitest.DecodeBody[model.Ask](t, opened), "alice", nil, "Left.").ID
}

func (w *callerWorld) markSessionFile(t *testing.T, session string) marksOnProject {
	t.Helper()
	file := w.strings(t, `insert into artifacts (session_id, slug, name, kind, created_by)
		values ($1, 'cover-png', 'cover.png', 'image', jsonb_build_object('kind', 'session', 'id', $1::text)) returning id::text`, session)[0]
	ask := w.strings(t, `
		with asked as (
			insert into asks (artifact_id, author, question, state, answer)
			values ($1::uuid, jsonb_build_object('kind', 'session', 'id', $2::text), 'Which photo goes on the cover?', 'answered',
				jsonb_build_object('user', 'alice', 'text', 'The red one.', 'at', now())) returning *
		)
		insert into events (artifact_id, seq, type, actor, payload, notify, published_at, published_destinations)
		select artifact_id, 1, 'ask.answered', '{"kind":"user","id":"alice"}', to_jsonb(asked), true, now(), array[$3::text] from asked
		returning payload->>'id'`, file, session, contracts.LegacyAgentSubject(session))[0]
	return marksOnProject{document: file, ask: ask}
}

func (w *callerWorld) storeMarks(t *testing.T, login string, marked marksOnProject) {
	t.Helper()
	for statement, id := range map[string]string{
		`insert into user_issue_state (login, issue_key, pinned, last_read_seq, dismissed, seq) values ($1, $2, true, 3, '["pinned_items:event:1"]', 5)`: marked.issue,
		`insert into user_document_reads (login, artifact_id, version) values ($1, $2::uuid, 1)`:                                                         marked.document,
		`insert into user_agent_pin (login, session_id, pinned_at) values ($1, $2, now())`:                                                               marked.session,
		`insert into answer_agreements (login, ask_id, answer_event_id, answer_at)
			select $1, $2::uuid, id, (payload->'answer'->>'at')::timestamptz from events where type = 'ask.answered' and payload->>'id' = $2::text`: marked.ask,
	} {
		if id != "" {
			apitest.SeedExec(t, w.database, "store a mark of "+login, statement, login, id)
		}
	}
}

type marksSeen struct {
	refused string
	total   int
	rows    map[string]string
}

func markMember(value any) string {
	if text, isText := value.(string); isText {
		if at, err := time.Parse(time.RFC3339, text); err == nil {
			return at.UTC().Format(time.RFC3339Nano)
		}
	}
	if items, isList := value.([]any); isList {
		for index, item := range items {
			if pinned, isItem := item.(map[string]any); isItem {
				items[index] = fmt.Sprintf("pinned_items:%v:%v", pinned["kind"], pinned["id"])
			}
		}
	}
	return fmt.Sprint(value)
}

func marksSeenIn(t *testing.T, response *httptest.ResponseRecorder, list string, members ...string) marksSeen {
	t.Helper()
	if response.Code != http.StatusOK {
		return marksSeen{refused: fmt.Sprint(response.Code, " ", apitest.GateRefusalOf(response).Code)}
	}
	var items []map[string]any
	seen := marksSeen{rows: map[string]string{}}
	if list == "" {
		for id, row := range apitest.DecodeBody[map[string]map[string]any](t, response) {
			row["id"] = id
			items = append(items, row)
		}
		seen.total = len(items)
	} else {
		page := apitest.DecodeBody[map[string]json.RawMessage](t, response)
		for member, into := range map[string]any{list: &items, "total": &seen.total} {
			if err := json.Unmarshal(page[member], into); err != nil {
				t.Fatalf("decode %s of %s: %v", member, response.Body, err)
			}
		}
	}
	for _, row := range items {
		var held []string
		for _, member := range members[1:] {
			held = append(held, markMember(row[member]))
		}
		seen.rows[fmt.Sprint(row[members[0]])] = strings.Join(held, " ")
	}
	return seen
}

func (w *callerWorld) requireMarksDifferAsWanted(t *testing.T, events []string, get func(target string) *httptest.ResponseRecorder) {
	t.Helper()
	rowsOf := func(target, list string) (rows []map[string]any, members []string) {
		t.Helper()
		page := apitest.DecodeBody[map[string]json.RawMessage](t, apitest.WantStatus(t, "GET "+target, get(target), http.StatusOK))
		if err := json.Unmarshal(page[list], &rows); err != nil {
			t.Fatalf("decode %s of GET %s: %v", list, target, err)
		}
		named := map[string]bool{}
		for _, row := range rows {
			for member := range row {
				named[member] = true
			}
		}
		return rows, slices.Sorted(maps.Keys(named))
	}
	agreements, was := rowsOf("/api/v1/me/agreements", "rows")
	_, is := rowsOf("/api/v2/me/marks?kind=answer", "items")
	without := func(from, members []string) []string {
		return slices.DeleteFunc(slices.Clone(from), func(member string) bool { return slices.Contains(members, member) })
	}
	if gone, come := without(was, is), without(is, was); !slices.Equal(gone, []string{"answer_event_id", "change"}) || !slices.Equal(come, []string{"agreed", "id", "kind"}) {
		t.Errorf("a row of the old list of agreements alone has the members %v and a mark alone has %v, want answer_event_id, which a mark names id, and change, and for a mark agreed, id and kind", gone, come)
	}
	for _, agreement := range agreements {
		if fmt.Sprintf("%.0f", agreement["answer_event_id"]) != events[0] {
			continue
		}
		change, _ := agreement["change"].(map[string]any)
		ask := apitest.DecodeBody[map[string]any](t, apitest.WantStatus(t, "read the question", get(fmt.Sprint("/api/v2/asks/", agreement["ask_id"])), http.StatusOK))
		if held, _ := ask["answer"].(map[string]any); fmt.Sprintf("%.0f", change["answer_event_id"]) != events[1] || held == nil || markMember(held["at"]) != markMember(change["at"]) {
			t.Errorf("the old list gives the change %v of a replaced answer, and the question holds %v, want the answer of event %s in both", change, held, events[1])
		}
		return
	}
	t.Errorf("the old list of agreements has no row for the replaced answer of event %s: %v", events[0], agreements)
}

// TestEveryCallerListsTheMarksThatTheOldListsHold stores the same marks for each person that a caller of capturedCallers acts
// for: on things of a private project that alice reads, of the one that the limited member reads, of a public one, on a file of
// an agent's conversation with a question on it, on things that were made after the moment of the token that has one, and on
// both answers of a question whose first answer was replaced. Each caller then gets from GET /me/marks the rows and the total of
// the old list, or the refusal of the old list. An agent mark names only the session, so a person keeps theirs on every agent.
// Three differences are wanted. A limited member reads what they have read of a document at the old route, and /me/marks
// refuses them, as it does every mark of theirs. The old list of agreements gives in change the answer that replaced the agreed
// one, and a mark does not: the ask holds it. It takes ask=, which the Done page (myAgreementsQuery) and marksOn in
// packages/dispatch/e2e/done-seed.ts send, and /me/marks does not: kind=answer with ids= of the ask's answers gives the marks
// on them.
func TestEveryCallerListsTheMarksThatTheOldListsHold(t *testing.T) {
	t.Parallel()
	_, logs := apitest.ServerLog()
	w := newCallerWrites(t, callerServer{}, apitest.NewServiceTokenIssuer(t), newCallerIAP(t), logs)
	private := w.tour.Project(t)
	marked := []marksOnProject{w.markProject(t, private), w.markProject(t, callerOtherProject)}
	marked = append(marked, w.markSessionFile(t, marked[0].session))
	w.privatize(t)
	w.cut = apitest.DatabaseCut(t, w.database).String()
	marked = append(marked, w.markProject(t, private), w.markProject(t, w.tour.Project(t)))
	changedAsk := marked[len(marked)-1].ask
	replaced := w.strings(t, `select payload->'answer'->>'at' from events where type = 'ask.answered' and payload->>'id' = $1`, changedAsk)[0]
	apitest.RequireTaken(t, "replace the answer of a question", apitest.DispatchRequest(t, w.handler, http.MethodPut, "/api/v2/asks/"+changedAsk+"/state", map[string]any{
		"state": "answered", "expected_edited_at": nil, "expected_answer_at": replaced, "text": "Right."}, "alice"), http.StatusOK)
	changedEvents := w.strings(t, `select id::text from events where type = 'ask.answered' and payload->>'id' = $1 order by id`, changedAsk)
	people := []string{"alice", callerRestricted, callerOutsider}
	documents := []string{uuid.NewString()}
	for _, things := range marked {
		for _, login := range people {
			w.storeMarks(t, login, things)
		}
		documents = append(documents, things.document)
		if things.unread != "" {
			documents = append(documents, things.unread)
		}
	}
	all := map[string]map[string]int{
		"issue":    {"cookie": 4, "outsider": 1},
		"agent":    {"cookie": 4, "outsider": 4},
		"answer":   {"cookie": 6, "outsider": 2},
		"artifact": {"cookie": 9, "outsider": 2},
	}
	for _, caller := range capturedCallers {
		if caller.only != nil {
			continue
		}
		get := func(target string) *httptest.ResponseRecorder {
			t.Helper()
			response := httptest.NewRecorder()
			w.handler.ServeHTTP(response, caller.present(t, w, callerSend{method: http.MethodGet, target: target},
				callerTarget{project: private, projects: []string{private}, person: true}))
			return response
		}
		read := marksSeen{rows: map[string]string{}}
		for _, document := range documents {
			response := get("/api/v1/me/documents/" + document + "/read")
			if response.Code == http.StatusNotFound {
				continue
			}
			if response.Code != http.StatusOK {
				read = marksSeen{refused: fmt.Sprint(response.Code, " ", apitest.GateRefusalOf(response).Code)}
				break
			}
			mark := apitest.DecodeBody[map[string]any](t, response)
			read.rows[document] = markMember(mark["version"]) + " " + markMember(mark["read_at"])
			read.total++
		}
		if caller.id == "cookie" {
			w.requireMarksDifferAsWanted(t, changedEvents, get)
		}
		marks := "/api/v2/me/marks?kind="
		agreements, answers := []string{"answer_event_id", "ask_id", "agreed_at", "answer_at", "current", "through_token"}, []string{"id", "ask_id", "agreed_at", "answer_at", "current", "through_token"}
		for kind, lists := range map[string][2]marksSeen{
			"issue": {marksSeenIn(t, get("/api/v1/me/state"), "", "id", "pinned", "last_read_seq", "dismissed", "seq"),
				marksSeenIn(t, get(marks+"issue"), "items", "id", "pinned", "last_read_seq", "pinned_items", "seq")},
			"agent": {marksSeenIn(t, get("/api/v1/me/agents/state"), "", "id", "pinned_at", "cleared_before", "read_through", "unread_replies"),
				marksSeenIn(t, get(marks+"agent"), "items", "id", "pinned_at", "cleared_before", "read_through", "unread_replies")},
			"answer": {marksSeenIn(t, get("/api/v1/me/agreements"), "rows", agreements...), marksSeenIn(t, get(marks+"answer"), "items", answers...)},
			"answer of one ask": {marksSeenIn(t, get("/api/v1/me/agreements?ask="+changedAsk), "rows", agreements...),
				marksSeenIn(t, get(marks+"answer&ids="+strings.Join(changedEvents, ",")), "items", answers...)},
			"artifact": {read, marksSeenIn(t, get(marks+"artifact&ids="+strings.Join(documents, ",")), "items", "id", "read_version", "read_at")},
		} {
			was, is := lists[0], lists[1]
			if kind == "artifact" && caller.id == "restricted" && was.total > 0 {
				was = marksSeen{refused: "403 RESTRICTED_MEMBER"}
			}
			if was.refused != is.refused || was.total != is.total || !maps.Equal(was.rows, is.rows) {
				t.Errorf("the %s marks as %s are\n%+v at the old list and\n%+v at /me/marks", kind, caller.id, was, is)
			}
			if want, known := all[kind][caller.id]; known && is.total != want {
				t.Errorf("the %s marks as %s are %d, want %d: %v", kind, caller.id, is.total, want, is.rows)
			}
		}
	}
}
