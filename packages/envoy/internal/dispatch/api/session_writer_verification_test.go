package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func mintSessionWriter(t *testing.T, rig *privateProjectRig, person, project string) string {
	t.Helper()
	minted := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
		"name": "session-writer-" + person, "projects": []string{project}, "scopes": []string{model.ScopePerson},
	}, person)
	requireTaken(t, "mint the single-project session writer", minted, http.StatusCreated)
	return decodeBody[agentTokenResponse](t, minted).Token
}

func requireStoredSessionComment(t *testing.T, rig *privateProjectRig, id, project, person string) {
	t.Helper()
	var held *string
	var parties []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, parties from comments where id = $1`, id).Scan(&held, &parties); err != nil {
		t.Fatal(err)
	}
	if deref(held) != project || person != "" && !slices.Contains(parties, "person:"+person) {
		t.Fatalf("stored comment %s: project=%q parties=%v; want project=%q person=%q", id, deref(held), parties, project, person)
	}
}

func TestALimitedMembersWordsStayInTheirProjectAfterAColleagueUsesTheSession(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	const writerPerson = "carol@example.com"
	seedMember(t, rig.database, rig.deps, writerPerson, "full", "")
	file := uploadConversationFile(t, rig, writerPerson, "shared-writer.txt", "A conversation file for its participants.")
	requireTaken(t, "place the session in its first broker project", rig.send(t, scopedToken, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	carol := mintSessionWriter(t, rig, writerPerson, privateTestProject)
	const words = "Carol's words belong only to her writing project."
	id := createdID(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments", map[string]any{
		"body": words, "actor": model.Actor{Kind: "session", ID: brokerTestSession},
	}, carol))
	requireStoredSessionComment(t, rig, id, privateTestProject, "")
	seedMember(t, rig.database, rig.deps, "dave", "full", "")
	dave := mintPersonalToken(t, rig.handler, "dave", "colleague-session-user", nil).Token
	createdID(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v1/artifacts/"+file.Artifact.ID+"/comments", map[string]any{
		"body": "Dave uses the same session under a different credential.", "actor": model.Actor{Kind: "session", ID: brokerTestSession},
	}, dave))
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	wantSessionUse(t, rig.database, brokerTestSession, brokerTestProject, "broker", "", brokerTestProject, privateTestProject)
	requireStoredSessionComment(t, rig, id, privateTestProject, "")
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/comments/" + id
		inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, writerPerson)
		requireTaken(t, "the limited writer still reads their words", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the writer lost their original words: %s", inside.Body)
		}
		outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "bob")
		requireTaken(t, "the session's first project does not grant its private words", outside, http.StatusNotFound)
		if strings.Contains(outside.Body.String(), words) {
			t.Errorf("the colleague's session use exposed the original words: %s", outside.Body)
		}
	}
}

func TestNoLimitedMemberReadsWhatAnotherPersonWroteAsTheirSession(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	const writerPerson = "carol@example.com"
	seedMember(t, rig.database, rig.deps, writerPerson, "full", "")
	seedMember(t, rig.database, rig.deps, "dave", "full", "")
	file := uploadConversationFile(t, rig, writerPerson, "person-writer.txt", "A conversation file.")
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	carol := mintSessionWriter(t, rig, writerPerson, privateTestProject)
	const session = "personally-placed-shared-session"
	path := "/api/v1/artifacts/" + file.Artifact.ID + "/comments"
	createdID(t, agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
		"body": "Carol places her previously unused session.", "actor": model.Actor{Kind: "session", ID: session},
	}, carol))
	wantSessionUse(t, rig.database, session, privateTestProject, "personal", writerPerson, privateTestProject)
	dave := mintPersonalToken(t, rig.handler, "dave", "other-person-session-writer", nil).Token
	const words = "Only Dave's credential wrote these projectless words."
	id := createdID(t, agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
		"body": words, "actor": model.Actor{Kind: "session", ID: session},
	}, dave))
	wantSessionUse(t, rig.database, session, privateTestProject, "personal", "", privateTestProject)
	requireStoredSessionComment(t, rig, id, "", "dave")
	for _, version := range []string{"v1", "v2"} {
		readPath := "/api/" + version + "/comments/" + id + "?session=" + session
		inside := dispatchRequest(t, rig.handler, http.MethodGet, readPath, nil, "dave")
		requireTaken(t, "the actual writer reads the projectless row", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the actual writer lost their words: %s", inside.Body)
		}
		for _, response := range []*httptest.ResponseRecorder{
			dispatchRequest(t, rig.handler, http.MethodGet, readPath, nil, writerPerson),
			agentRequest(t, rig.handler, http.MethodGet, readPath, nil, carol),
		} {
			requireTaken(t, "naming the writer's session grants no other person's words", response, http.StatusNotFound)
			if strings.Contains(response.Body.String(), words) {
				t.Errorf("the limited member read another writer's words: %s", response.Body)
			}
		}
	}
}

func TestNoLimitedMemberReadsWhatACredentialWithNoPersonWroteAsTheirSession(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{files: filestest.NewMemory()})
	const writerPerson = "carol@example.com"
	seedMember(t, rig.database, rig.deps, writerPerson, "full", "")
	file := uploadConversationFile(t, rig, writerPerson, "personless-writer.txt", "A conversation file.")
	seedMember(t, rig.database, rig.deps, writerPerson, "restricted", privateTestProject)
	carol := mintSessionWriter(t, rig, writerPerson, privateTestProject)
	const session = "session-later-used-without-a-person"
	path := "/api/v1/artifacts/" + file.Artifact.ID + "/comments"
	createdID(t, agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
		"body": "Carol places her session personally.", "actor": model.Actor{Kind: "session", ID: session},
	}, carol))
	const words = "A credential of no person wrote these words."
	id := createdID(t, agentRequest(t, rig.handler, http.MethodPost, path, map[string]any{
		"body": words, "actor": model.Actor{Kind: "session", ID: session},
	}, "agent-token"))
	wantSessionUse(t, rig.database, session, privateTestProject, "personal", "", privateTestProject)
	requireStoredSessionComment(t, rig, id, "", "")
	var parties []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select parties from comments where id = $1`, id).Scan(&parties); err != nil {
		t.Fatal(err)
	}
	if len(parties) != 0 {
		t.Fatalf("a personless writer acquired person parties: %v", parties)
	}
	for _, version := range []string{"v1", "v2"} {
		readPath := "/api/" + version + "/comments/" + id + "?session=" + session
		inside := rig.asPerson(t, http.MethodGet, readPath, nil)
		requireTaken(t, "a full member reads the personless writer's row", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the full-member control lacks the stored words: %s", inside.Body)
		}
		hidden := agentRequest(t, rig.handler, http.MethodGet, readPath, nil, carol)
		requireTaken(t, "a limited member's session name grants no personless words", hidden, http.StatusNotFound)
		if strings.Contains(hidden.Body.String(), words) {
			t.Errorf("the limited member read personless words: %s", hidden.Body)
		}
	}
}

func TestALimitedMemberReadsTheReplyToTheirMessage(t *testing.T) {
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	seedMember(t, rig.database, rig.deps, "carol", "restricted", "")
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	const session = "projectless-reply-session"
	const words = "The reply remains readable by the person who began this thread."
	root := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages", map[string]any{
		"body": "Please reply to my message.", "delivery": "btw",
	}, "carol"))
	reply := createdID(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+root+"/reply", map[string]any{
		"actor": model.Actor{Kind: "session", ID: session}, "attempt": 1, "body": words,
	}, "agent-token"))
	var project *string
	var parties []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, parties from messages where id = $1`, reply).Scan(&project, &parties); err != nil {
		t.Fatal(err)
	}
	if project != nil || !slices.Contains(parties, "person:carol") || slices.Contains(parties, "session:"+session) {
		t.Fatalf("reply ownership project=%v parties=%v; want no project and the original person party", project, parties)
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + reply
		inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, "carol")
		requireTaken(t, "the limited sender reads their reply", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the thread party's reply lacks its body: %s", inside.Body)
		}
		hidden := dispatchRequest(t, rig.handler, http.MethodGet, path+"?session="+session, nil, "bob")
		requireTaken(t, "an unrelated limited person cannot read the reply", hidden, http.StatusNotFound)
	}
}

func TestWhatARecipientWritesOnADeliveryStaysInItsProject(t *testing.T) {
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const session = "delivery-error-writer"
	const writerPerson = "recipient@example.com"
	seedExec(t, rig.database, "the recipient's immutable public project", `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, $3)`, session, brokerTestProject, writerPerson)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	seedMember(t, rig.database, rig.deps, writerPerson, "full", privateTestProject)
	caller := newBrokerCaller(t)
	const writer = "recipient-private-project-token"
	answer := liveNamedToken(caller.jkt)
	answer.Session, answer.Person, answer.Projects = session, writerPerson, []string{privateTestProject}
	rig.broker.Says(writer, answer)
	const failure = "A private-project diagnostic from the recipient."
	type delivered struct{ version, id string }
	var deliveries []delivered
	for _, version := range []string{"v1", "v2"} {
		root := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/"+version+"/agents/"+session+"/messages", map[string]any{
			"body": "A public-project delivery awaiting its recipient.", "delivery": "btw",
		}, "bob"))
		replyPath := "/api/" + version + "/messages/" + root + "/reply"
		if version == "v2" {
			replyPath = "/api/v2/messages/" + root + "/replies"
		}
		answered := rig.serve(caller.presenting(t, http.MethodPost, replyPath, writer, map[string]any{
			"actor": model.Actor{Kind: "session", ID: session}, "attempt": 1, "error": failure,
		}))
		requireTaken(t, "record the recipient's delivery error", answered, http.StatusOK)
		deliveries = append(deliveries, delivered{version, root})
		var project, storedError string
		var targets []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, target_project_keys, error from message_deliveries where message_id = $1 and attempt = 1`, root).Scan(&project, &targets, &storedError); err != nil {
			t.Fatal(err)
		}
		if project != brokerTestProject || !slices.Contains(targets, privateTestProject) || storedError != failure {
			t.Fatalf("delivery project=%q targets=%v error=%q; want original project plus the error writer's project", project, targets, storedError)
		}
	}
	rig.makePrivate(t)
	for _, row := range deliveries {
		for _, reader := range []struct {
			person string
			sees   []string
			want   int
		}{
			{"alice", []string{brokerTestProject, privateTestProject}, 1},
			{"bob", []string{brokerTestProject}, 0},
		} {
			ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: reader.person, Sees: reader.sees})
			var role string
			var count int
			if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text, (select count(*) from message_deliveries where message_id = $1 and error = $2)`, row.id, failure).Scan(&role, &count); err != nil {
				t.Fatal(err)
			}
			if role != store.RequestRole || count != reader.want {
				t.Fatalf("%s raw delivery read: role=%s count=%d; want dispatch_app count=%d", reader.person, role, count, reader.want)
			}
			read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+row.version+"/messages/"+row.id, nil, reader.person)
			requireTaken(t, "read the delivery's still-visible parent message", read, http.StatusOK)
			if strings.Contains(read.Body.String(), failure) != (reader.want == 1) {
				t.Errorf("%s reads the recipient's diagnostic outside its project: %s", reader.person, read.Body)
			}
		}
	}
}

func TestTheBackfillGivesAStoredTitleAndSessionTheirProjects(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	const stored = "legacy-stored-title-session"
	const absent = "legacy-missing-title-session"
	const title = "The last title writer's private words"
	storetest.ReopenKeyFills(t, rig.database)
	var keyCheck string
	if err := rig.database.Pool.QueryRow(t.Context(), `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'session_titles'::regclass and conname = 'session_titles_row_security_key_check'`).Scan(&keyCheck); err != nil {
		t.Fatal(err)
	}
	seedExec(t, rig.database, "the earlier release's titles, which had no key check", `alter table session_titles drop constraint session_titles_row_security_key_check`)
	seedExec(t, rig.database, "immutable broker session projects", `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
		select id, $1, true, 'alice', array[$1] from unnest($2::text[]) id`, brokerTestProject, []string{stored, absent})
	tx, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	for _, statement := range []string{
		`alter table events disable trigger events_session_title`,
		`alter table session_titles disable trigger user`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	for _, session := range []string{stored, absent} {
		for index, project := range []string{brokerTestProject, privateTestProject} {
			actor, err := json.Marshal(map[string]any{
				"kind": "session", "id": session, "project": project,
				"origin": map[string]string{"session_title": title},
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := tx.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at) values (0, 'user_state.updated', $1::jsonb, '{}', false, '2020-01-01'::timestamptz + $2::int * interval '1 hour')`, actor, index); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := tx.Exec(t.Context(), `insert into session_titles (session_id, title, titled_at) values ($1, $2, '2020-01-01T01:00:00Z')`, stored, title); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`alter table events enable trigger events_session_title`,
		`alter table session_titles enable trigger user`,
		`insert into session_titles_backfill (singleton, session_id) values (true, '') on conflict (singleton) do update set session_id = ''`,
	} {
		if _, err := tx.Exec(t.Context(), statement); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	log := slog.New(slog.DiscardHandler)
	if err := rig.database.FillKeys(t.Context(), log); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.database.FillSessionTitles(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := rig.database.FillKeys(t.Context(), log); err != nil {
		t.Fatal(err)
	}
	for _, session := range []string{stored, absent} {
		wantSessionUse(t, rig.database, session, brokerTestProject, "broker", "", brokerTestProject, privateTestProject)
		var project, actorProject, storedTitle string
		if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(project_key, ''), coalesce(writer_actor->>'project', ''), title from session_titles where session_id = $1`, session).Scan(&project, &actorProject, &storedTitle); err != nil {
			t.Fatal(err)
		}
		if project != privateTestProject || actorProject != privateTestProject || storedTitle != title {
			t.Errorf("%s title project=%q actor project=%q title=%q; want the latest matching title event's private project and unchanged title", session, project, actorProject, storedTitle)
		}
	}
	seedExec(t, rig.database, "the key check over every filled title", `alter table session_titles add constraint session_titles_row_security_key_check `+keyCheck)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	for _, reader := range []struct {
		person string
		sees   []string
		want   string
	}{
		{"alice", []string{brokerTestProject, privateTestProject}, title},
		{"bob", []string{brokerTestProject}, ""},
	} {
		ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: reader.person, Sees: reader.sees})
		titles, err := delivery.ResolveSessionTitles(ctx, rig.served.deps.Store.Pool, []string{stored, absent})
		if err != nil {
			t.Fatal(err)
		}
		for _, session := range []string{stored, absent} {
			if titles[session] != reader.want {
				t.Errorf("%s reads %s title %q; want %q", reader.person, session, titles[session], reader.want)
			}
		}
		for _, path := range []string{knownSessionsPath(stored, absent), "/api/v2/known-sessions?id=" + stored + "&id=" + absent} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.person)
			requireTaken(t, "read backfilled session identities", response, http.StatusOK)
			if !strings.Contains(response.Body.String(), stored) || !strings.Contains(response.Body.String(), absent) || strings.Contains(response.Body.String(), title) != (reader.want != "") {
				t.Errorf("backfilled directory for %s: %s", reader.person, response.Body)
			}
		}
	}
	if err := rig.database.FillKeys(t.Context(), log); err != nil {
		t.Fatal(err)
	}
	if written, err := rig.database.FillSessionTitles(t.Context()); err != nil || written != 0 {
		t.Fatalf("second title fill wrote %d rows (%v); want none", written, err)
	}
}

func TestASessionOfAHiddenProjectNamedInTheBodyAnswersAsMissing(t *testing.T) {
	listener, _ := newBroadcastListener(t, `[
		{"session_id":"hidden-body-session","title":"Hidden session title","capabilities":["btw"],"state":"live"},
		{"session_id":"visible-body-session","title":"Visible session title","capabilities":["btw"],"state":"live"}
	]`)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL})
	const hidden = "hidden-body-session"
	const missing = "missing-body-session"
	const visible = "visible-body-session"
	seedExec(t, rig.database, "hidden and visible session identities", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice'), ($3, $4, true, 'bob')`, hidden, privateTestProject, visible, brokerTestProject)
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	var before string
	if err := rig.database.Pool.QueryRow(t.Context(), `select row_to_json(s)::text from agent_sessions s where id = $1`, hidden).Scan(&before); err != nil {
		t.Fatal(err)
	}
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/broadcasts"
		control := dispatchRequest(t, rig.handler, http.MethodPost, path, map[string]any{
			"body": "A visible-session delivery.", "delivery": "btw", "session_ids": []string{visible},
		}, "bob")
		requireTaken(t, "deliver to the visible body-selected session", control, http.StatusCreated)
		for index, body := range []string{"A selected session's message.", ""} {
			var storedBefore int
			if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from broadcasts`).Scan(&storedBefore); err != nil {
				t.Fatal(err)
			}
			for _, keyed := range []bool{false, true} {
				answers := make([]*httptest.ResponseRecorder, 0, 2)
				for _, session := range []string{hidden, missing} {
					encoded, err := json.Marshal(map[string]any{"body": body, "delivery": "btw", "session_ids": []string{session}})
					if err != nil {
						t.Fatal(err)
					}
					request := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(encoded))
					request.Header.Set("Content-Type", "application/json")
					request.Header.Set("X-Dispatch-User", "bob")
					if keyed {
						request.Header.Set("Idempotency-Key", fmt.Sprintf("body-session-%s-%d-%s", version, index, session))
					}
					answers = append(answers, rig.serve(request))
				}
				want := strings.ReplaceAll(answers[1].Body.String(), missing, hidden)
				if answers[0].Code != answers[1].Code || answers[0].Body.String() != want {
					t.Errorf("%s keyed=%t body=%q: hidden=%d %s missing=%d %s", path, keyed, body, answers[0].Code, answers[0].Body, answers[1].Code, answers[1].Body)
				}
				if strings.Contains(answers[0].Body.String(), privateTestProject) {
					t.Errorf("body-selected session disclosed its hidden project: %s", answers[0].Body)
				}
				var storedAfter int
				if err := rig.database.Pool.QueryRow(t.Context(), `select count(*) from broadcasts`).Scan(&storedAfter); err != nil {
					t.Fatal(err)
				}
				if storedAfter != storedBefore {
					t.Errorf("hidden/missing body reference stored %d broadcasts; want unchanged count %d", storedAfter, storedBefore)
				}
			}
		}
	}
	var after string
	if err := rig.database.Pool.QueryRow(t.Context(), `select row_to_json(s)::text from agent_sessions s where id = $1`, hidden).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Errorf("addressing a hidden body-selected session changed its use record: before=%s after=%s", before, after)
	}
}
