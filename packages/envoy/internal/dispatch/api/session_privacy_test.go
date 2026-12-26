package api

import (
	"net/http"
	"strings"
	"testing"
)

func TestASessionOfAHiddenProjectIsHidden(t *testing.T) {
	rig := newPrivateProjectRig(t, testServerOptions{})
	const session = "session-of-hidden-project"
	const title = "A title only the private project may read"
	seedExec(t, rig.database, "the session's immutable project", `insert into agent_sessions (id, project_key, placed_by_broker, person) values ($1, $2, true, 'alice')`, session, privateTestProject)
	seedExec(t, rig.database, "the listener's titled session", `insert into route_roster (answered, sessions, sent_at, expires_at)
		values (true, jsonb_build_array(jsonb_build_object('session_id', $1::text, 'title', $2::text)), now(), now() + interval '1 hour')
		on conflict (id) do update set answered = excluded.answered, sessions = excluded.sessions, sent_at = excluded.sent_at, expires_at = excluded.expires_at`, session, title)
	rig.makePrivate(t)
	for _, path := range []string{knownSessionsPath(session), "/api/v2/known-sessions?id=" + session} {
		inside := rig.asPerson(t, http.MethodGet, path, nil)
		if inside.Code != http.StatusOK || !strings.Contains(inside.Body.String(), title) {
			t.Fatalf("member reading %s: %d %s; want the titled session", path, inside.Code, inside.Body.String())
		}
		outside := rig.serve(withPerson(brokerRequest(t, http.MethodGet, path, nil, "", ""), "bob"))
		if outside.Code != http.StatusOK || strings.Contains(outside.Body.String(), session) || strings.Contains(outside.Body.String(), title) {
			t.Errorf("outsider reading %s: %d %s; want no hidden session or title", path, outside.Code, outside.Body.String())
		}
	}
}
