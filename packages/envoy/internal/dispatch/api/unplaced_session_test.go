package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
)

// TestAnAcceptFollowsTheReceivingSessionsProject: a message to a session without a project has none, so every full
// member's credential reads it and the shared token accepts it in the session's name. Once the session's own token has
// placed it in a private project, the next message to it is that project's, and the shared token gets what it gets for a
// message that nobody has.
func TestAnAcceptFollowsTheReceivingSessionsProject(t *testing.T) {
	t.Parallel()
	const receiver, receiverToken = "session-that-gets-its-project-later", "a-token-of-the-session-that-gets-its-project-later"
	listener := newRoleRouteListener(t)
	listener.claim("later", receiver, true)
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.server.URL})
	rig.makePrivate(t)
	answer := liveNamedToken(rig.caller.jkt)
	answer.Session, answer.Projects = receiver, []string{privateTestProject}
	rig.broker.Says(receiverToken, answer)
	useSession(t, rig.database, receiver, "")

	for _, placed := range []bool{false, true} {
		project := ""
		if placed {
			project = privateTestProject
			listener.holdTo(receiver, project)
			requireTaken(t, "the session uses its own token", rig.send(t, receiverToken, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
			if held := countRows(t, rig.database, `select count(*) from agent_sessions where id = $1 and project_key = $2`, receiver, project); held != 1 {
				t.Fatalf("its own token did not place the session in %s", project)
			}
		}
		for _, version := range []string{"v1", "v2"} {
			t.Run(fmt.Sprintf("placed=%t %s", placed, version), func(t *testing.T) {
				message := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+receiver+"/messages",
					map[string]any{"body": "Where does the work stand?", "delivery": "aside"}))
				awaitAttemptSettled(t, rig.database, message, "", 1)
				if held := countRows(t, rig.database, `select count(*) from messages where id = $1::uuid and coalesce(project_key, '') = $2`, message, project); held != 1 {
					t.Fatalf("the message is not stored under the project %q", project)
				}
				call := receiverCalls(version)["accept"]
				shared := func(message string) *httptest.ResponseRecorder {
					return sessionRequest(t, rig.handler, call.method, call.path(version, message), call.bodyOf(receiver))
				}
				if !placed {
					requireTaken(t, "the shared token accepts a message of no project", shared(message), http.StatusOK)
					return
				}
				requireAnsweredAsMissing(t, "the shared token accepts a message of a hidden project", message, shared)
				requireTaken(t, "the session accepts its own message",
					rig.send(t, receiverToken, call.method, call.path(version, message), call.bodyOf(receiver)), http.StatusOK)
			})
		}
	}
}

// TestAFileToAHiddenSessionWakesNobody: the session is live at the listener, and a message of someone who sees it shows
// that a wake would be counted.
func TestAFileToAHiddenSessionWakesNobody(t *testing.T) {
	t.Parallel()
	listener, sends := newBroadcastListener(t, fmt.Sprintf(`[{"session_id":%q,"title":"A live session","capabilities":["aside"],
		"registration":"current","credential":{"person":%q,"projects":[%q],"broker":true}}]`, placedSession, brokerTestPerson, privateTestProject))
	rig := newPrivateProjectRig(t, testServerOptions{envoyURL: listener.URL, files: filestest.NewMemory()})
	seedMember(t, rig.database, rig.deps, "carol", "full", "")
	seedExec(t, rig.database, "a private project's session", `insert into agent_sessions (id, project_key, placed_by_broker, person)
		values ($1, $2, true, 'alice')`, placedSession, privateTestProject)
	rig.makePrivate(t)
	traces := func() (stored int64, sent int) {
		t.Helper()
		sends.Lock()
		defer sends.Unlock()
		return countRows(t, rig.database, `select (select count(*) from events) + (select count(*) from delivery_intents) +
			(select count(*) from message_deliveries)`), len(sends.sends)
	}

	storedBefore, sentBefore := traces()
	for _, version := range []string{"v1", "v2"} {
		uploadToConversation(t, rig, version, placedSession, "carol", version+"-silent.txt", "Words of an outsider.")
	}
	awaitBackgroundWrites(t, rig.served)
	if stored, sent := traces(); stored != storedBefore || sent != sentBefore {
		t.Errorf("two uploads stored %d events, intents and deliveries and sent the listener %d wakes, want none", stored-storedBefore, sent-sentBefore)
	}

	message := createdID(t, rig.asPerson(t, http.MethodPost, "/api/v1/agents/"+placedSession+"/messages",
		map[string]any{"body": "Where does the work stand?", "delivery": "aside"}))
	awaitAttemptSettled(t, rig.database, message, "", 1)
	if stored, sent := traces(); stored == storedBefore || sent == sentBefore {
		t.Errorf("control: a message to the session stored %d rows and sent %d wakes, so the count sees none", stored-storedBefore, sent-sentBefore)
	}
}
