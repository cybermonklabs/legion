//go:build testhooks

package access_test

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	pastSeenSession  = "session-in-seen-0001"
	pastMovedSession = "session-that-moves-to-hidden-0001"
	pastHiddenTitle  = "The title of a hidden agent's session"
	pastMovedTitle   = "The title of an agent that moves"
	pastRemark       = "The hidden agent's remark."
)

type pastRead struct {
	what, path   string
	keeps, moves bool
	deliveries   bool
}

func pastDocumentReads(document string, version int) []pastRead {
	on := "/api/v2/artifacts/" + document
	return []pastRead{
		{what: "the document", path: on + "?include=text,blocks", keeps: true},
		{what: "the document's asks", path: on + "/asks?state=all&include=thread&limit=20", keeps: true, moves: true, deliveries: true},
		{what: "the document's comments", path: on + "/comments?limit=100", keeps: true, moves: true, deliveries: true},
		{what: "the document's events", path: on + "/events?limit=200", keeps: true, moves: true},
		{what: "the document's versions", path: on + "/versions?limit=100", keeps: true, moves: true},
		{what: "one version of the document", path: fmt.Sprintf("%s/versions/%d?include=blocks", on, version), keeps: true, moves: true},
	}
}

func pastFileReads(file string) []pastRead {
	on := "/api/v2/artifacts/" + file
	return []pastRead{
		{what: "the file", path: on, moves: true},
		{what: "the file's versions", path: on + "/versions?limit=100", keeps: true, moves: true},
		{what: "one version of the file", path: on + "/versions/1"},
	}
}

func (read pastRead) at(cut asof.Cut) pastRead {
	joint := "?"
	if strings.Contains(read.path, "?") {
		joint = "&"
	}
	read.path += joint + "as_of=" + strings.ReplaceAll(cut.String(), "+", "%2B")
	return read
}

type pastWorld struct {
	f                       *testserver.SightFixture
	document, seenFile      string
	hiddenRemark, hiddenAsk string
	agent                   func(method, path string, body any) *httptest.ResponseRecorder
}

func (w *pastWorld) read(t *testing.T, reader eventReader, read pastRead) *httptest.ResponseRecorder {
	t.Helper()
	request := reader.request(read.path)
	request.Header.Set(texttrees.Header, "1")
	response := httptest.NewRecorder()
	w.f.Rig.Handler.ServeHTTP(response, request)
	return response
}

func pastLeaves(document any, at string, into map[string]bool) {
	switch value := document.(type) {
	case map[string]any:
		if len(value) == 0 {
			into[at+" = {}"] = true
		}
		for name, member := range value {
			if at == "" && name == "as_of" {
				continue
			}
			pastLeaves(member, at+"/"+name, into)
		}
	case []any:
		if len(value) == 0 {
			into[at+" = []"] = true
		}
		for index, element := range value {
			place := fmt.Sprint(index)
			if row, ok := element.(map[string]any); ok {
				for _, name := range []string{"id", "number"} {
					if key, held := row[name]; held {
						place = fmt.Sprint(name, "=", key)
						break
					}
				}
			}
			pastLeaves(element, at+"/"+place, into)
		}
	default:
		encoded, _ := json.Marshal(value)
		into[at+" = "+string(encoded)] = true
	}
}

func pastLeavesOf(t *testing.T, what string, response *httptest.ResponseRecorder) map[string]bool {
	t.Helper()
	leaves := map[string]bool{}
	if !strings.Contains(response.Header().Get("Content-Type"), "json") {
		leaves["the body = "+response.Body.String()] = true
		return leaves
	}
	var document any
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil {
		t.Fatalf("%s: %v in %s", what, err, response.Body)
	}
	pastLeaves(document, "", leaves)
	return leaves
}

func seedPastWorld(t *testing.T, w *pastWorld) {
	t.Helper()
	f := w.f
	handler, database := f.Rig.Handler, f.Rig.Database
	apitest.SeedExec(t, database, "place two agents", `insert into session_projects (session_id, project_key) values ($1, $3), ($2, $3)`,
		pastSeenSession, pastMovedSession, f.Seen.Key)
	caller := testserver.NewBrokerCaller(t)
	answer := apitest.PersonScopedTokenAnswer(caller.Jkt)
	answer.Session, answer.Person, answer.Projects = f.HiddenSession, "alice", []string{f.Hidden.Key}
	const token = "the hidden agent's own token"
	f.Rig.Broker.Says(token, answer)
	w.agent = func(method, path string, body any) *httptest.ResponseRecorder {
		return f.Rig.Serve(caller.Presenting(t, method, path, token, body))
	}
	taken := func(what string, answer *httptest.ResponseRecorder) string {
		t.Helper()
		if answer.Code != http.StatusOK && answer.Code != http.StatusCreated {
			t.Fatalf("%s: %d %s", what, answer.Code, answer.Body)
		}
		var row struct {
			ID string `json:"id"`
		}
		_ = json.Unmarshal(answer.Body.Bytes(), &row)
		return row.ID
	}
	w.document = f.Seen.Document
	link := "See dispatch://" + f.Hidden.Issue + " and dispatch://" + f.Hidden.Key + "/artifact/notes-md."
	agentOf := func(session, project, title string) map[string]any {
		return map[string]any{"kind": "session", "id": session, "project": project, "origin": map[string]any{"cwd": "/srv/" + title, "session_title": title}}
	}
	placed, mover := agentOf(f.HiddenSession, f.Hidden.Key, pastHiddenTitle), agentOf(pastMovedSession, f.Seen.Key, pastMovedTitle)

	on := "/api/v1/artifacts/" + w.document
	taken("the hidden agent edits the document", w.agent(http.MethodPost, on+"/edits", map[string]any{
		"ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "A line of the hidden agent. " + link}},
	}))
	testserver.AwaitSettled(t, database, w.document)
	apitest.WaitForArtifactVersion(t, handler, w.document, 2)

	w.hiddenAsk = taken("the hidden agent asks", w.agent(http.MethodPost, on+"/asks", map[string]any{"question": "Which way, asks the hidden agent? " + link}))
	ask := taken("a person asks", f.Rig.AsPerson(t, http.MethodPost, on+"/asks", map[string]any{"question": "Which way, asks a person?"}))
	taken("the hidden agent replies to the ask", w.agent(http.MethodPost, on+"/comments", map[string]any{"body": "The hidden agent's reply. " + link, "ask_id": ask}))
	w.hiddenRemark = taken("the hidden agent comments", w.agent(http.MethodPost, on+"/comments", map[string]any{"body": pastRemark + " " + link}))
	remark := taken("a person comments", f.Rig.AsPerson(t, http.MethodPost, on+"/comments", map[string]any{"body": "A person's remark. " + link}))
	taken("the hidden agent replies", w.agent(http.MethodPost, on+"/comments", map[string]any{"body": "The hidden agent's answer.", "reply_to": remark}))
	mention := taken("a person names agents", f.Rig.AsPerson(t, http.MethodPost, on+"/comments", map[string]any{"body": "A remark to agents."}))

	status, threaded := uuid.NewString(), uuid.NewString()
	system := `{"kind":"system","id":"` + contracts.DispatchStatusCommentActor + `"}`
	body := contracts.DispatchStatusCommentRepairPrefix + f.Hidden.Issue + " is done, so this issue is done.\n\n" +
		contracts.DispatchStatusCommentBulletPrefix + f.Hidden.Issue + " " + contracts.DispatchStatusCommentMovePrefix + "todo` to `done`"
	apitest.SeedExec(t, database, "a status comment that names a hidden issue",
		`insert into comments (id, artifact_id, author, body) values ($1::uuid, $2::uuid, $3::text::jsonb, $4)`, status, w.document, system, body)
	apitest.SeedExec(t, database, "a status comment that names a hidden issue in the thread of an ask",
		`insert into comments (id, artifact_id, ask_id, author, body) values ($5::uuid, $1::uuid, $2::uuid, $3::text::jsonb, $4)`, w.document, ask, system, body, threaded)

	threadMention := taken("a person names agents in the ask's thread", f.Rig.AsPerson(t, http.MethodPost, on+"/comments", map[string]any{"body": "A reply to agents.", "ask_id": ask}))
	issueMention := taken("a person names agents on the issue", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+f.Seen.Issue+"/comments", map[string]any{"body": "A remark to agents."}))
	taken("a person quotes the status comment", f.Rig.AsPerson(t, http.MethodPost, on+"/comments", apitest.WithQuote(map[string]any{"body": "On that change.", "reply_to": status}, "reply_to_block", "b1", f.Hidden.Issue+" is done", -1)))
	refused := func(session, title string) string {
		return "session " + session + " (" + title + ") does not advertise btw"
	}
	delivery := func(comment, session, title string) map[string]any {
		return map[string]any{"comment_id": comment, "target": "session:" + session, "attempt": 1, "delivery": "btw", "session_id": session,
			"envelope_id": uuid.NewString(), "title": title, "state": "failed", "error": refused(session, title)}
	}
	role := "legion-" + strings.ToLower(f.Hidden.Key) + "-controller"
	cited := map[string]any{"references_changed": []map[string]any{
		{"kind": "issue", "id": f.Hidden.Issue, "ref": "dispatch://" + f.Hidden.Issue, "project": f.Hidden.Key},
		{"kind": "issue", "id": f.Hidden.Issue}, {"kind": "issue", "id": f.Seen.Issue},
		{"kind": "artifact", "id": f.Hidden.Document, "ref": "dispatch://" + f.Hidden.Key + "/artifact/notes-md", "project": f.Hidden.Key},
	}}
	generated := map[string]any{"id": status, "artifact_id": w.document, "author": json.RawMessage(system), "body": body}
	quoted := map[string]any{"id": uuid.NewString(), "artifact_id": w.document, "author": map[string]any{"kind": "user", "id": "alice"}, "body": "On your change.",
		"reply_block": map[string]any{"node": "comment/" + status + "/b1", "ref": "dispatch://" + status, "block_id": "b1", "text": body}, "reply_block_projects": []string{f.Hidden.Key}}
	planted := []plantedEvent{}
	for _, comment := range []string{mention, threadMention, issueMention} {
		for session, title := range map[string]string{f.HiddenSession: pastHiddenTitle, pastMovedSession: pastMovedTitle} {
			apitest.SeedExec(t, database, "a refused delivery to "+session, `insert into comment_deliveries
				(comment_id, target, attempt, delivery, session_id, state, error, resolve_error, created_at)
				values ($1::uuid, 'session:' || $2, 1, 'btw', $2, 'failed', $3, $3, now())`, comment, session, refused(session, title))
			receipt := plantedEvent{name: "a refused delivery", kind: "comment.delivery", payload: delivery(comment, session, title)}
			if comment == issueMention {
				receipt.issue = f.Seen.Issue
			}
			planted = append(planted, receipt)
		}
	}
	apitest.SeedExec(t, database, "a refused delivery to a role of the hidden project", `insert into comment_deliveries
		(comment_id, target, attempt, delivery, state, error, created_at) values ($1::uuid, 'role:' || $2, 1, 'btw', 'failed', 'no live session holds ' || $2, now())`, mention, role)
	for _, author := range []map[string]any{placed, mover, {"kind": "system", "id": contracts.DispatchStatusCommentActor}} {
		written, _ := json.Marshal(author)
		for column, on := range map[string]string{"issue_key": f.Seen.Issue, "artifact_id": w.document} {
			remark := map[string]any{"id": uuid.NewString(), "author": author, "body": body, column: on}
			event := plantedEvent{name: "a comment by an agent", kind: "comment.created", actor: author, payload: remark}
			if column == "issue_key" {
				event.issue = on
			}
			apitest.SeedExec(t, database, "a comment by an agent", `insert into comments (id, issue_key, artifact_id, author, body)
				values ($1::uuid, nullif($2, ''), nullif($3, '')::uuid, $4::text::jsonb, $5)`, remark["id"], event.issue, strings.TrimPrefix(on, f.Seen.Issue), string(written), body)
			planted = append(planted, event)
		}
	}
	planted = append(planted, []plantedEvent{
		{name: "the rows a version cites", kind: "artifact.version", payload: cited, actor: placed},
		{name: "a version's authors", kind: "artifact.version", payload: map[string]any{"number": 2, "authors": []any{placed, mover}}, actor: placed},
		{name: "a rename by the agent that moves", kind: "artifact.renamed", actor: mover, payload: map[string]any{"created_by": mover}},
		{name: "a rename by the hidden agent", kind: "artifact.renamed", actor: placed, payload: map[string]any{"created_by": placed}},
		{name: "a delete by an agent that acts for a person", kind: "artifact.deleted", payload: map[string]any{"deleted_by": placed},
			actor: map[string]any{"kind": "user", "id": "alice", "act": map[string]any{"session": f.HiddenSession}}},
		{name: "a result of a hidden issue", kind: model.CheckStateChangedEventType, payload: map[string]any{"issue": f.Seen.Issue, "state": "yes", "results": []string{f.Hidden.Result}, "roles": []string{"tester"}}},
		{name: "a result that a hidden issue recorded", kind: "result.recorded", payload: map[string]any{contracts.DispatchSecondIssueField("result.recorded"): f.Hidden.Issue, "note": "the hidden result's note"}},
		{name: "the followers of a question", kind: "comment.answered", payload: map[string]any{"ask_sessions": []string{f.HiddenSession, pastSeenSession, pastMovedSession}}},
		{name: "the followers of an approval", kind: "artifact.approved", payload: map[string]any{"approval_followers": map[string]any{f.HiddenSession: 1, pastSeenSession: 2, pastMovedSession: 3}}},
		{name: "a new follower", kind: "ask.follower_added", payload: map[string]any{"ask_id": ask, "session_id": f.HiddenSession}},
		{name: "a new follower that moves", kind: "ask.follower_added", payload: map[string]any{"ask_id": ask, "session_id": pastMovedSession}},
		{name: "the session that worked a step", kind: model.StepRecordedEventType, payload: map[string]any{"issue": f.Seen.Issue, "session": f.HiddenSession}},
		{name: "a mention of a role of the hidden project", kind: "comment.delivery", payload: map[string]any{"comment_id": mention, "target": "role:" + role, "attempt": 1, "delivery": "btw", "session_id": nil, "state": "failed", "error": "no live session holds " + role}},
		{name: "a message with its deliveries", kind: "message.created", payload: map[string]any{"target": "session:" + f.HiddenSession, "body": "A note", "deliveries": []any{delivery(mention, f.HiddenSession, pastHiddenTitle)}}},
		{name: "a status comment", kind: "comment.created", payload: generated, actor: map[string]any{"kind": "system", "id": contracts.DispatchStatusCommentActor}},
		{name: "a status comment in the thread of an ask", kind: "comment.created", actor: map[string]any{"kind": "system", "id": contracts.DispatchStatusCommentActor},
			payload: map[string]any{"id": threaded, "artifact_id": w.document, "ask_id": ask, "author": json.RawMessage(system), "body": body}},
		{name: "a reply to a status comment", kind: "comment.created", payload: quoted},
		{name: "a rename of an unplaced agent", kind: "artifact.renamed", actor: map[string]any{"kind": "session", "id": f.HiddenSession}},
	}...)
	for index := range planted {
		if planted[index].issue == "" {
			planted[index].document = w.document
		}
		if planted[index].payload == nil {
			planted[index].payload = map[string]any{}
		}
	}
	file := func(session string, by map[string]any) string {
		t.Helper()
		created, _ := json.Marshal(by)
		var id string
		if err := database.Pool.QueryRow(t.Context(), `insert into artifacts (session_id, slug, name, kind, created_by)
			values ($1, 'report-txt', 'report.txt', 'file', $2::text::jsonb) returning id::text`, session, string(created)).Scan(&id); err != nil {
			t.Fatalf("store a file of %s: %v", session, err)
		}
		return id
	}
	w.seenFile = file(pastSeenSession, mover)
	writers, _ := json.Marshal([]any{placed, mover, map[string]any{"kind": "user", "id": "alice"}})
	for _, id := range []string{w.seenFile, f.HiddenFile} {
		apitest.SeedExec(t, database, "a version of the file "+id, `insert into artifact_versions (artifact_id, number, content, mime, size, sha256, authors)
			values ($1::uuid, 1, 'words'::bytea, 'text/plain', 5, repeat('0', 64), $2::text::jsonb)`, id,
			string(writers))
	}
	written, _ := json.Marshal(placed)
	apitest.SeedExec(t, database, "a version of the document by an agent that names the hidden project",
		`update artifact_versions set authors = $2::text::jsonb where artifact_id = $1::uuid and number = 2`, w.document, string(writers))
	apitest.SeedExec(t, database, "a document that an agent of the hidden project made",
		`update artifacts set created_by = $2::text::jsonb where id = $1::uuid`, w.document, string(written))
	plantEvents(t, f, planted)
	apitest.SeedExec(t, database, "the followers that the planted events add", `insert into ask_followers (ask_id, session_id, since)
		select (payload->>'ask_id')::uuid, payload->>'session_id', created_at from events where artifact_id = $1::uuid and type = 'ask.follower_added' and seq >= 1000
		on conflict do nothing`, w.document)
	apitest.SeedExec(t, database, "count the planted events of the issue", `update issues set last_seq = 5000 where key = $1`, f.Seen.Issue)
	apitest.SeedExec(t, database, "count the planted events", `update artifacts set last_seq = 5000 where id = $1::uuid`, w.document)
	testserver.AwaitSettled(t, database, w.document)
	testserver.SettleServed(t, f.Rig.Served)
}

func pastCut(t *testing.T, w *pastWorld) asof.Cut {
	t.Helper()
	testserver.SettleServed(t, w.f.Rig.Served)
	cut := apitest.DatabaseCut(t, w.f.Rig.Database)
	apitest.AwaitDatabasePast(t, w.f.Rig.Database, cut.Time())
	return cut
}

func checkPastReasons(t *testing.T, what, body string, sees bool) {
	t.Helper()
	whole := strings.Contains(body, `error":"session `+apitest.SightHiddenSession+" ("+pastHiddenTitle+`) does not advertise btw"`)
	if whole != sees {
		t.Errorf("%s: the reason of the refused delivery stands in the answer: %t, want %t", what, whole, sees)
	}
	for _, field := range []string{"error", "resolve_error"} {
		if hidden := strings.Contains(body, `"`+field+`":"`+contracts.HiddenDeliveryCause+`"`); hidden == sees {
			t.Errorf("%s: %s says %q: %t, want %t", what, field, contracts.HiddenDeliveryCause, hidden, !sees)
		}
	}
}

// TestAReadAtAPastTimeShowsNoMoreThanTheLiveReadShowed seeds a visible document, a visible issue and a file of a visible agent's
// conversation with rows that hold something of a hidden project: its agent as author with an origin, its issue in status comments and
// in a quote of one, its results, and deliveries that its agent and its role refused. It records what each read answers each reader
// while the project is hidden. Rows then change, and an agent whose title they hold moves into the hidden project. Each read at a cut,
// also at one from before the project was hidden, gives a reader no value that a live read did not, and none of the agent that moved
// that the live read now lacks. No past answer holds the title of the hidden agent's session, and a delivery that it refused gives no
// reason. A hidden document, a hidden agent's file and a hidden issue answer at each cut as one that nobody holds. Control: a member on the project's
// list gets at the cut each value that the live reads kept from the others, but the text of a quoted block, which no past read gives.
func TestAReadAtAPastTimeShowsNoMoreThanTheLiveReadShowed(t *testing.T) {
	t.Parallel()
	const left = "left@example.com"
	w := &pastWorld{}
	var whilePublic asof.Cut
	w.f = testserver.SightFixtureOn(t, testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true}), func(f *testserver.SightFixture) {
		w.f = f
		seedPastWorld(t, w)
		testserver.SeedMember(t, f.Rig.Database, f.Rig.Deps, left, "full", f.Hidden.Key)
		whilePublic = pastCut(t, w)
	})
	f := w.f
	listed := pastCut(t, w)
	apitest.AccessWrite(t, f.Rig.Database, "take a member off the project's list", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, f.Rig.Deps.Events, f.Hidden.Key, access.PrincipalPerson, left, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	control := personReader(t, apitest.SightControl)
	unseen := []eventReader{personReader(t, apitest.SightOutsider), personReader(t, left), tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key)}
	reads := slices.Concat(pastDocumentReads(w.document, 2), pastFileReads(w.seenFile), []pastRead{
		{what: "the issue's comments", path: "/api/v2/issues/" + f.Seen.Issue + "/comments?limit=100", keeps: true, moves: true, deliveries: true},
	})
	type key struct{ reader, read string }
	answersOf := func(when string, reader eventReader) map[key]map[string]bool {
		answers := map[key]map[string]bool{}
		for _, read := range reads {
			what := fmt.Sprintf("%s, %s, as %s", read.what, when, reader.name)
			answer := w.read(t, reader, read)
			if answer.Code != http.StatusOK {
				t.Fatalf("%s: %d %s", what, answer.Code, answer.Body)
			}
			if read.deliveries {
				checkPastReasons(t, what, answer.Body.String(), reader.name == control.name)
			}
			answers[key{reader.name, read.what}] = pastLeavesOf(t, what, answer)
		}
		return answers
	}
	then, now := map[key]map[string]bool{}, map[key]map[string]bool{}
	for _, reader := range append(slices.Clone(unseen), control) {
		maps.Copy(then, answersOf("live", reader))
	}
	kept := map[string][]string{}
	for _, read := range reads {
		for _, reader := range unseen {
			var hidden []string
			for leaf := range then[key{control.name, read.what}] {
				if !then[key{reader.name, read.what}][leaf] {
					hidden = append(hidden, leaf)
				}
			}
			if read.keeps && len(hidden) == 0 {
				t.Errorf("the live read of %s keeps no value from %s that %s gets, so the comparison proves nothing there", read.what, reader.name, control.name)
			}
			kept[read.what] = append(kept[read.what], hidden...)
		}
	}
	whilePrivate := pastCut(t, w)

	apitest.RequireTaken(t, "delete the hidden agent's remark", w.agent(http.MethodDelete, "/api/v1/comments/"+w.hiddenRemark, nil), http.StatusOK)
	apitest.RequireTaken(t, "answer the hidden agent's ask", f.Rig.AsPerson(t, http.MethodPost, "/api/v1/asks/"+w.hiddenAsk+"/answer", map[string]any{"text": "North.", "expected_edited_at": nil}), http.StatusOK)
	apitest.SeedExec(t, f.Rig.Database, "move an agent into the hidden project", `update session_projects set project_key = $2 where session_id = $1`, pastMovedSession, f.Hidden.Key)
	testserver.SettleServed(t, f.Rig.Served)
	for _, reader := range unseen {
		maps.Copy(now, answersOf("live after the changes", reader))
	}
	moved := func(leaf string) bool {
		return strings.Contains(leaf, pastMovedTitle) || strings.Contains(leaf, pastMovedSession)
	}
	gone := func(leaf string) bool {
		return moved(leaf) || strings.Contains(leaf, "/project = ") || strings.Contains(leaf, pastRemark)
	}

	for _, read := range reads {
		for _, reader := range unseen {
			is, left := key{reader.name, read.what}, 0
			for leaf := range then[is] {
				if moved(leaf) && !now[is][leaf] {
					left++
				}
			}
			if read.moves && left == 0 {
				t.Errorf("the live read of %s still gives %s all that it held of the agent that moved, so the comparison proves nothing of the move", read.what, reader.name)
			}
		}
	}

	cuts := []struct {
		name string
		cut  asof.Cut
	}{{"while the project was public", whilePublic}, {"while the member was listed", listed}, {"while the project was hidden", whilePrivate}}
	for _, read := range reads {
		for _, at := range cuts {
			for _, reader := range unseen {
				what := fmt.Sprintf("%s, %s, as %s", read.what, at.name, reader.name)
				answer := w.read(t, reader, read.at(at.cut))
				if answer.Code != http.StatusOK {
					t.Errorf("%s: %d %s, and live it was 200", what, answer.Code, apitest.AbbreviateAnswer(answer.Body.Bytes()))
					continue
				}
				if read.deliveries {
					checkPastReasons(t, what, answer.Body.String(), false)
				}
				is := key{reader.name, read.what}
				var more []string
				for leaf := range pastLeavesOf(t, what, answer) {
					if !now[is][leaf] && (!then[is][leaf] || gone(leaf)) || strings.Contains(leaf, pastHiddenTitle) {
						more = append(more, leaf)
					}
				}
				slices.Sort(more)
				if len(more) > 0 {
					t.Errorf("%s gives %d values that the live read does not:\n%s", what, len(more), strings.Join(more[:min(len(more), 12)], "\n"))
				}
			}
			what := fmt.Sprintf("%s, %s, as %s", read.what, at.name, control.name)
			past := w.read(t, control, read.at(at.cut))
			if past.Code != http.StatusOK {
				t.Errorf("%s: %d %s, and live it was 200", what, past.Code, apitest.AbbreviateAnswer(past.Body.Bytes()))
				continue
			}
			if read.deliveries {
				checkPastReasons(t, what, past.Body.String(), true)
			}
			if got := past.Header().Get(contracts.DispatchAsOfHeader); got != at.cut.String() {
				t.Errorf("%s says that it answers for %q, want %q", what, got, at.cut)
			}
			leaves := pastLeavesOf(t, what, past)
			slices.Sort(kept[read.what])
			lost := slices.DeleteFunc(slices.Compact(slices.Clone(kept[read.what])), func(leaf string) bool { return leaves[leaf] || strings.Contains(leaf, "/reply_block/text") })
			if len(lost) > 0 {
				t.Errorf("%s lacks %d of the %d values that the live read keeps from the others, so the comparison proves less there:\n%s", what, len(lost), len(kept[read.what]), strings.Join(lost[:min(len(lost), 6)], "\n"))
			}
		}
	}

	issueComments := func(issue string) pastRead {
		return pastRead{what: "the comments", path: "/api/v2/issues/" + issue + "/comments?limit=100"}
	}
	missing := uuid.NewString()
	for _, target := range []struct {
		what, hidden, missing string
		reads                 []pastRead
	}{
		{"document", f.Hidden.Document, missing, pastDocumentReads(f.Hidden.Document, 1)},
		{"conversation's file", f.HiddenFile, missing, pastDocumentReads(f.HiddenFile, 1)},
		{"issue", f.Hidden.Issue, f.Hidden.Key + "-999999", []pastRead{issueComments(f.Hidden.Issue)}},
	} {
		for _, read := range target.reads {
			absent := read
			absent.path = strings.Replace(read.path, target.hidden, target.missing, 1)
			held := http.StatusOK
			if target.hidden == f.HiddenFile && slices.Contains([]string{"the document's asks", "the document's comments", "the document's events"}, read.what) {
				held = http.StatusBadRequest
			}
			for _, at := range cuts {
				for _, reader := range unseen {
					got, want := w.read(t, reader, read.at(at.cut)), w.read(t, reader, absent.at(at.cut))
					if got.Code != http.StatusNotFound || got.Code != want.Code || strings.ReplaceAll(got.Body.String(), target.hidden, target.missing) != want.Body.String() {
						t.Errorf("%s of a hidden %s, %s, as %s: %d %s, and of one that nobody holds %d %s", read.what, target.what, at.name, reader.name,
							got.Code, apitest.AbbreviateAnswer(got.Body.Bytes()), want.Code, apitest.AbbreviateAnswer(want.Body.Bytes()))
					}
				}
				if past := w.read(t, control, read.at(at.cut)); past.Code != held {
					t.Errorf("%s of a hidden %s, %s, as %s: %d %s, want %d", read.what, target.what, at.name, control.name, past.Code, apitest.AbbreviateAnswer(past.Body.Bytes()), held)
				}
			}
		}
	}
}
