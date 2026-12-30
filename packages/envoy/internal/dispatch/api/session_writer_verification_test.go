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
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func TestALimitedMembersWordsStayInTheirProjectAfterAColleagueUsesTheSession(t *testing.T) {
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	const carol = "carol@example.com"
	useSession(t, rig.database, brokerTestSession, "")
	requireTaken(t, "place the session in its first broker project", rig.send(t, scopedToken, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	seedMember(t, rig.database, rig.deps, carol, "restricted", privateTestProject)
	seedMember(t, rig.database, rig.deps, "dave", "full", "")
	requireProject := func(id, want string) {
		t.Helper()
		var held *string
		if err := rig.database.Pool.QueryRow(t.Context(), `select project_key from messages where id = $1`, id).Scan(&held); err != nil || deref(held) != want {
			t.Fatalf("the reply %s is stored in project %q (%v), want %q", id, deref(held), err, want)
		}
	}
	reply := func(person, project, words string) string {
		t.Helper()
		token := "a-token-of-" + person + "-for-the-session"
		answer := liveNamedToken(rig.caller.jkt)
		answer.Person, answer.Projects = person, []string{project}
		rig.broker.Says(token, answer)
		asked := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+brokerTestSession+"/messages",
			map[string]any{"body": "What did you find?", "delivery": "btw"}))
		id := createdID(t, rig.send(t, token, http.MethodPost, "/api/v1/messages/"+asked+"/reply", map[string]any{
			"actor": model.Actor{Kind: "session", ID: brokerTestSession}, "attempt": 1, "body": words,
		}))
		requireProject(id, project)
		return id
	}
	const words = "Carol's words belong only to her writing project."
	id := reply(carol, privateTestProject, words)
	reply("dave", brokerTestProject, "Dave uses the same session under a different credential.")
	rig.makePrivate(t)
	seedMember(t, rig.database, rig.deps, "bob", "full", "")
	wantSessionUse(t, rig.database, brokerTestSession, brokerTestProject, "broker", "", brokerTestProject, privateTestProject)
	requireProject(id, privateTestProject)
	for _, version := range []string{"v1", "v2"} {
		path := "/api/" + version + "/messages/" + id
		inside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, carol)
		requireTaken(t, "the limited writer still reads their words", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the writer lost their original words: %s", inside.Body)
		}
		for _, outsider := range []string{"bob", "dave"} {
			outside := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, outsider)
			requireTaken(t, "the session's first project does not grant its private words to "+outsider, outside, http.StatusNotFound)
			if strings.Contains(outside.Body.String(), words) {
				t.Errorf("the session's use exposed the original words to %s: %s", outsider, outside.Body)
			}
		}
	}
}

func requireHiddenFromBob(t *testing.T, rig *privateProjectRig, reply, words string, wantParties ...string) {
	t.Helper()
	var project *string
	var parties []string
	if err := rig.database.Pool.QueryRow(t.Context(), `select project_key, parties from messages where id = $1`, reply).Scan(&project, &parties); err != nil {
		t.Fatal(err)
	}
	if project != nil || !slices.Equal(parties, wantParties) {
		t.Fatalf("the reply: project=%v parties=%v; want no project and the parties %v", project, parties, wantParties)
	}
	for _, version := range []string{"v1", "v2"} {
		path := func(message string) string {
			return "/api/" + version + "/messages/" + message + "?session=" + sharedReceiver
		}
		inside := rig.asPerson(t, http.MethodGet, path(reply), nil)
		requireTaken(t, "a full member reads the reply", inside, http.StatusOK)
		if !strings.Contains(inside.Body.String(), words) {
			t.Fatalf("the full member's read lacks the stored words: %s", inside.Body)
		}
		requireAnsweredAsMissing(t, "bob's read of the reply", reply, func(message string) *httptest.ResponseRecorder {
			return dispatchRequest(t, rig.handler, http.MethodGet, path(message), nil, "bob")
		})
		requireAnsweredAsMissing(t, "the read by bob's credential for the session", reply, func(message string) *httptest.ResponseRecorder {
			return rig.send(t, bobAsShared, http.MethodGet, path(message), nil)
		})
	}
}

func TestNoLimitedMemberReadsWhatAnotherPersonWroteAsTheirSession(t *testing.T) {
	rig := newReceiverRig(t)
	const words = "Only Dave's credential wrote these words of no project."
	asked := deliverToShared(t, rig, "What did you find?")
	reply := createdID(t, sendAsReceiver(t, rig, daveAsShared, sharedReceiver, "", "v1", asked,
		receiverCall{http.MethodPost, "/reply", map[string]any{"attempt": 1, "body": words}}))
	requireHiddenFromBob(t, rig, reply, words, "person:"+brokerTestPerson, "person:dave")
}

func TestNoLimitedMemberReadsWhatACredentialWithNoPersonWroteAsTheirSession(t *testing.T) {
	rig := newReceiverRig(t)
	const words = "A credential of no person wrote these words."
	asked := deliverToShared(t, rig, "What did you find?")
	reply := createdID(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+asked+"/reply", map[string]any{
		"actor": model.Actor{Kind: "session", ID: sharedReceiver}, "attempt": 1, "body": words,
	}, "agent-token"))
	requireHiddenFromBob(t, rig, reply, words, "person:"+brokerTestPerson)
}

func TestALimitedMemberReadsTheReplyToTheirMessage(t *testing.T) {
	listener := newRoleRouteListener(t)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	seedMember(t, rig.database, rig.deps, "carol", "restricted", "")
	seedMember(t, rig.database, rig.deps, "bob", "restricted", "")
	const session = "projectless-reply-session"
	const words = "The reply remains readable by the person who began this thread."
	useSession(t, rig.database, session, "")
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
		var project, storedError, told string
		var targets, toldTargets []string
		if err := rig.database.Pool.QueryRow(t.Context(), `select d.project_key, d.target_project_keys, d.error, e.payload ->> 'error', e.target_project_keys
			from message_deliveries d join events e on e.id = d.error_event_id where d.message_id = $1 and d.attempt = 1`, root).Scan(&project, &targets, &storedError, &told, &toldTargets); err != nil {
			t.Fatal(err)
		}
		if project != brokerTestProject || slices.Contains(targets, privateTestProject) || storedError != store.WithheldReason {
			t.Fatalf("delivery project=%q targets=%v error=%q; want the original project alone and the general text", project, targets, storedError)
		}
		if told != failure || !slices.Contains(toldTargets, privateTestProject) {
			t.Fatalf("event error=%q targets=%v; want the words with the error writer's project", told, toldTargets)
		}
	}
	rig.makePrivate(t)
	for _, row := range deliveries {
		for _, reader := range []struct {
			person string
			sees   []string
			reads  string
		}{
			{"alice", []string{brokerTestProject, privateTestProject}, failure},
			{"bob", []string{brokerTestProject}, store.WithheldReason},
		} {
			ctx := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: reader.person, Sees: reader.sees})
			var role, reads string
			if err := rig.served.deps.Store.Pool.QueryRow(ctx, `select current_user::text, `+store.ReportedErrorSQL("")+` from message_deliveries where message_id = $1`, row.id).Scan(&role, &reads); err != nil {
				t.Fatal(err)
			}
			if role != store.RequestRole || reads != reader.reads {
				t.Fatalf("%s raw delivery read: role=%s error=%q; want dispatch_app and %q", reader.person, role, reads, reader.reads)
			}
			read := dispatchRequest(t, rig.handler, http.MethodGet, "/api/"+row.version+"/messages/"+row.id, nil, reader.person)
			requireTaken(t, "read the delivery's still-visible parent message", read, http.StatusOK)
			if !strings.Contains(read.Body.String(), reader.reads) || strings.Contains(read.Body.String(), failure) != (reader.reads == failure) {
				t.Errorf("%s reads the recipient's diagnostic as %s, want %q", reader.person, read.Body, reader.reads)
			}
		}
	}
}

func TestTheBackfillGivesAStoredTitleAndSessionTheirProjects(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	const stored = "legacy-stored-title-session"
	const title = "The last title writer's private words"
	seedExec(t, rig.database, "an immutable broker session project", `insert into agent_sessions (id, project_key, placed_by_broker, person, target_project_keys)
		values ($2, $1, true, 'alice', array[$1])`, brokerTestProject, stored)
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
	for index, project := range []string{brokerTestProject, privateTestProject} {
		actor, err := json.Marshal(map[string]any{
			"kind": "session", "id": stored, "project": project,
			"origin": map[string]string{"session_title": title},
		})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(t.Context(), `insert into events (seq, type, actor, payload, notify, created_at) values (0, 'user_state.updated', $1::jsonb, '{}', false, '2020-01-01'::timestamptz + $2::int * interval '1 hour')`, actor, index); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := tx.Exec(t.Context(), `insert into session_titles (session_id, title, titled_at) values ($1, $2, '2020-01-01T01:00:00Z')`, stored, title); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`alter table events enable trigger events_session_title`,
		`alter table session_titles enable trigger user`,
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
	wantSessionUse(t, rig.database, stored, brokerTestProject, "broker", "", brokerTestProject, privateTestProject)
	var project, actorProject, storedTitle string
	if err := rig.database.Pool.QueryRow(t.Context(), `select coalesce(project_key, ''), coalesce(writer_actor->>'project', ''), title from session_titles where session_id = $1`, stored).Scan(&project, &actorProject, &storedTitle); err != nil {
		t.Fatal(err)
	}
	if project != privateTestProject || actorProject != privateTestProject || storedTitle != title {
		t.Errorf("title project=%q actor project=%q title=%q; want the latest matching title event's private project and unchanged title", project, actorProject, storedTitle)
	}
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
		titles, err := delivery.ResolveSessionTitles(ctx, rig.served.deps.Store.Pool, []string{stored})
		if err != nil {
			t.Fatal(err)
		}
		if titles[stored] != reader.want {
			t.Errorf("%s reads title %q; want %q", reader.person, titles[stored], reader.want)
		}
		for _, path := range []string{knownSessionsPath(stored), "/api/v2/known-sessions?id=" + stored} {
			response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, reader.person)
			requireTaken(t, "read backfilled session identities", response, http.StatusOK)
			if !strings.Contains(response.Body.String(), stored) || strings.Contains(response.Body.String(), title) != (reader.want != "") {
				t.Errorf("backfilled directory for %s: %s", reader.person, response.Body)
			}
		}
	}
	if err := rig.database.FillKeys(t.Context(), log); err != nil {
		t.Fatalf("run the finished key fill again: %v", err)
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
