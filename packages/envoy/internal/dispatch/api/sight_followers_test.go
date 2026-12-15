package api

// sight_followers_test.go holds the follower reads of an ask and of a comment thread to their
// caller: a session that follows either is a row of the answer only to a caller that sees it
// (followersSeenBy), since each row carries that session's own title, how the thread reaches it
// and when it joined, and the rows left would count the sessions of a private project besides.

import (
	"net/http"
	"strings"
	"testing"
)

// TestTheFollowerReadsListNoSessionTheCallerDoesNotSee: HIDDEN's session follows SEEN's ask and
// the thread of SEEN's comment, both rows every viewer reads, and holds a title of its own.
// sightControl, which sees HIDDEN, reads it in both lists with that title; sightOutsider, which
// does not, reads neither the session, nor its title, nor a row standing for it: its lists are
// the control's less that one row, so no count of them says a session of a project it does not
// see follows either. Once HIDDEN is no longer private the outsider reads what the control reads.
//
// Controls, each a scratch change that fails the test:
//   - in listCommentThreadFollowers, drop the followersSeenBy call: the outsider reads the
//     session, failing at "the outsider reads /api/v1/comments/<SEEN's comment>/followers naming
//     HIDDEN's session";
//   - in listAskFollowers, drop it: the same line for /api/v1/asks/<SEEN's ask>/followers;
//   - in followersSeenBy, return rows before the viewer is read: both of those lines fail;
//   - in followersSeenBy, drop every row instead (`return !seen[session(row)]` to `return true`):
//     the control reads neither list, failing at "the control reads … without HIDDEN's session".
func TestTheFollowerReadsListNoSessionTheCallerDoesNotSee(t *testing.T) {
	t.Parallel()
	const title = "The private follower"
	f := sightFixtureOn(t, newBrokerTokenRigOn(t, testServerOptions{}), func(f *sightFixture) {
		seedExec(t, f.rig.database, "title HIDDEN's session", `
			insert into session_titles (session_id, title, titled_at) values ($1, $2, now())`, f.hiddenSession, title)
		for _, path := range []string{
			"/api/v1/asks/" + f.seen.ask + "/followers/" + f.hiddenSession,
			"/api/v1/comments/" + f.seen.comment + "/followers/" + f.hiddenSession,
		} {
			if followed := dispatchRequest(t, f.rig.handler, http.MethodPut, path, map[string]any{}, "alice"); followed.Code != http.StatusNoContent {
				t.Fatalf("PUT %s: %d %s, want 204", path, followed.Code, followed.Body.String())
			}
		}
	})
	askFollowers := "/api/v1/asks/" + f.seen.ask + "/followers"
	threadFollowers := "/api/v1/comments/" + f.seen.comment + "/followers"
	read := func(t *testing.T, target, login string) string {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s, want 200", target, login, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	// listed is how many rows target answers login, read through each route's own shape.
	listed := func(t *testing.T, target, login string) int {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		if target == askFollowers {
			return len(decodeBody[askFollowersRead](t, response).Followers)
		}
		return len(decodeBody[commentThreadFollowers](t, response).Followers)
	}

	for _, target := range []string{askFollowers, threadFollowers, "/api/v2/comments/" + f.seen.comment + "/followers"} {
		if body := read(t, target, sightControl); !strings.Contains(body, f.hiddenSession) {
			t.Errorf("the control reads %s without HIDDEN's session %s: %s", target, f.hiddenSession, body)
		}
		for _, named := range []string{f.hiddenSession, title} {
			if body := read(t, target, sightOutsider); strings.Contains(body, named) {
				t.Errorf("the outsider reads %s naming HIDDEN's session %s: %s", target, named, body)
			}
		}
	}
	// The thread's title is the session's own, which only the control reads; the ask's row has
	// none, so its count alone says whether the outsider was told of the follower.
	if body := read(t, threadFollowers, sightControl); !strings.Contains(body, title) {
		t.Errorf("the control reads %s without the title %q of HIDDEN's session: %s", threadFollowers, title, body)
	}
	for _, target := range []string{askFollowers, threadFollowers} {
		control, outsider := listed(t, target, sightControl), listed(t, target, sightOutsider)
		if control-outsider != 1 {
			t.Errorf("%s lists %d rows to the control and %d to the outsider, want the control one more: HIDDEN's session",
				target, control, outsider)
		}
	}

	f.hiddenNoLonger(t)
	for _, target := range []string{askFollowers, threadFollowers} {
		if got, want := read(t, target, sightOutsider), read(t, target, sightControl); got != want {
			t.Errorf("with HIDDEN public the outsider reads %s as\n%s\nwant the control's\n%s", target, got, want)
		}
	}
}
