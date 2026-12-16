package api

// sight_followers_test.go holds the follower reads of an ask and of a comment thread to their
// caller: a session that follows either is a row of the answer only to a caller that sees it
// (followersSeenBy), since each row carries that session's own title, how the thread reaches it
// and when it joined, and the rows left would count the sessions of a private project besides.

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestTheFollowerReadsListNoSessionTheCallerDoesNotSee: HIDDEN's session follows SEEN's ask and
// the thread of SEEN's comment, both rows every viewer reads, and holds a title of its own.
// sightControl, which sees HIDDEN, reads it with that title in every read that carries a
// follower: the two follower routes, the ask read of both versions, and an issue's ask list with
// its threads, which reads them as the Inbox does (loadInboxAskFollowers). sightOutsider, which
// does not see HIDDEN, reads neither the session, nor its title, nor a row standing for it: each
// of its lists is the control's less that one row, so no count of them says a session of a
// project it does not see follows either. Once HIDDEN is no longer private the outsider reads
// what the control reads.
//
// The Inbox itself (GET /api/v1/inbox) is no read of this test: it is E2a's row, which E2a's own
// tests read. The issue's ask list drives the same followers read (loadAskThreads), so the rule the
// Inbox binds is held here.
//
// Controls, each a scratch change that fails the test. The answer hold (answer_hold.go) blanks
// HIDDEN's session id in every answer to the outsider, so a row the read keeps for that session
// still stands, its id empty: a control fails at the line that reads what the hold does not blank.
//   - in listCommentThreadFollowers, drop the followersSeenBy call: the thread's row keeps the
//     session's title, failing at "the outsider reads /api/v1/comments/<SEEN's comment>/followers
//     naming HIDDEN's session The private follower";
//   - in listAskFollowers, drop it: an ask's row holds no title, so it fails at the count,
//     "/api/v1/asks/<SEEN's ask>/followers lists 1 rows to the control and 1 to the outsider";
//   - in getAsk (api/asks.go), drop it: the same count line for /api/v1/asks/<SEEN's ask>; the v2
//     ask read does not pass getAsk (getAskV2 reads its thread through loadAskThreads);
//   - in loadInboxAskFollowers, drop the followerListsSeenBy call: the same count line for
//     /api/v1/issues/<SEEN's issue>/asks?thread=1 and for /api/v2/asks/<SEEN's ask>?include=thread,
//     whose thread loadAskThreads reads through it too;
//   - in followersSeenBy, return rows before the viewer is read, and in followerListsSeenBy
//     return nil first: every count line fails, and the thread's title line with them;
//   - in followersSeenBy, drop every row instead (`return !seen[session(row)]` to `return true`):
//     the control reads no follower anywhere, failing at "the control reads … without HIDDEN's
//     session".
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
	// The reads that carry a follower beside the rest of a thread: one ask in both versions, and
	// an issue's ask list with its threads, whose followers are the Inbox's own read.
	askThreadRead := "/api/v1/asks/" + f.seen.ask
	askReadV2 := "/api/v2/asks/" + f.seen.ask + "?include=thread"
	issueAsks := "/api/v1/issues/" + f.seen.issue + "/asks?thread=1"
	read := func(t *testing.T, target, login string) string {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("GET %s as %s: %d %s, want 200", target, login, response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	// listed is how many follower rows target answers login, read through each route's own shape:
	// a followers route's list, the thread an ask read carries (flattened in /api/v1, under
	// "thread" in /api/v2), and the threads of an issue's ask list, each under its row.
	listed := func(t *testing.T, target, login string) int {
		t.Helper()
		response := dispatchRequest(t, f.rig.handler, http.MethodGet, target, nil, login)
		type thread struct {
			Followers []model.AskFollower `json:"followers"`
		}
		switch target {
		case askFollowers:
			return len(decodeBody[askFollowersRead](t, response).Followers)
		case threadFollowers:
			return len(decodeBody[commentThreadFollowers](t, response).Followers)
		case askReadV2:
			return len(decodeBody[struct {
				Thread thread `json:"thread"`
			}](t, response).Thread.Followers)
		case issueAsks:
			total := 0
			for _, row := range decodeBody[[]struct {
				Thread thread `json:"thread"`
			}](t, response) {
				total += len(row.Thread.Followers)
			}
			return total
		}
		return len(decodeBody[thread](t, response).Followers)
	}
	carriers := []string{askFollowers, threadFollowers, askThreadRead, askReadV2, issueAsks}

	for _, target := range append(slices.Clone(carriers), "/api/v2/comments/"+f.seen.comment+"/followers") {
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
	for _, target := range carriers {
		control, outsider := listed(t, target, sightControl), listed(t, target, sightOutsider)
		if control-outsider != 1 {
			t.Errorf("%s lists %d rows to the control and %d to the outsider, want the control one more: HIDDEN's session",
				target, control, outsider)
		}
	}

	f.hiddenNoLonger(t)
	for _, target := range carriers {
		if got, want := read(t, target, sightOutsider), read(t, target, sightControl); got != want {
			t.Errorf("with HIDDEN public the outsider reads %s as\n%s\nwant the control's\n%s", target, got, want)
		}
	}
}
