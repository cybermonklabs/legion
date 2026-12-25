package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func TestV2FollowReturnsFreshSinceForHiddenOrUnknownSessions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		sessionUnavailable  bool
		registryUnavailable bool
		target              string
		allowedReader       string
	}{
		{name: "private session", target: privateFollower, allowedReader: followerOwner},
		{name: "unreadable registration", sessionUnavailable: true, target: publicFollower},
		{name: "unreadable registry", registryUnavailable: true, target: publicFollower},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFollowerReachFixture(t, false)
			f.registryUnavailable.Store(tc.registryUnavailable)
			f.sessionReadUnavailable.Store(tc.sessionUnavailable)
			path := "/api/v2/asks/" + f.askV2ID
			follow := func(actor, session string) time.Time {
				t.Helper()
				res := f.change(t, http.MethodPut, path, session, actor)
				if res.Code != http.StatusOK {
					t.Fatalf("%s follows %s: %d %s, want 200", actor, session, res.Code, res.Body.String())
				}
				body := decodeBody[map[string]json.RawMessage](t, res)
				var id string
				var since time.Time
				delete(body, "write_recipients")
				if len(body) != 2 || json.Unmarshal(body["session_id"], &id) != nil || id != session ||
					json.Unmarshal(body["since"], &since) != nil || since.IsZero() {
					t.Fatalf("follow response = %s, want just session_id %q and a since timestamp", res.Body.String(), session)
				}
				return since
			}
			followFresh := func(session string) {
				t.Helper()
				start := time.Now()
				since := follow(followerReader, session)
				end := time.Now()
				if since.Before(start.Truncate(time.Microsecond)) || since.After(end) {
					t.Errorf("follow of %s returned since %v outside request [%v, %v]", session, since, start, end)
				}
			}
			ids := []string{unregisteredFollower, tc.target}
			for _, id := range ids {
				followFresh(id)
			}
			old := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
			for _, id := range ids {
				if ask, thread, adds, removes := f.state(t, id); [4]int{ask, thread, adds, removes} != [4]int{} {
					t.Fatalf("unreachable follow of %s changed rows or events: %v", id, [4]int{ask, thread, adds, removes})
				}
				seedExec(t, f.database, "stored follow predating reach checks",
					`insert into ask_followers (ask_id, session_id, since) values ($1, $2, $3)`, f.askV2ID, id, old)
			}
			if tc.allowedReader != "" {
				if since := follow(tc.allowedReader, tc.target); !since.Equal(old) {
					t.Errorf("authorized follow of %s returned since %v, want stored %v", tc.target, since, old)
				}
			}
			for range 2 {
				for _, id := range ids {
					followFresh(id)
				}
			}
			for _, id := range ids {
				var since time.Time
				if err := f.database.Pool.QueryRow(t.Context(), `select since from ask_followers where ask_id = $1 and session_id = $2`, f.askV2ID, id).Scan(&since); err != nil || !since.Equal(old) {
					t.Errorf("stored follow of %s = %v (%v), want unchanged %v", id, since, err, old)
				}
			}
		})
	}
}

func TestV2FollowReplayDoesNotRevealAnEarlierVisibleSince(t *testing.T) {
	t.Parallel()
	f := newFollowerReachFixture(t, false)
	seedExec(t, f.database, "the replay reader is a full member", `update people set member_kind = 'full' where email = $1`, followerReader)
	seedExec(t, f.database, "allow the first reader", `update projects set visibility = 'public' where key = $1`, privateTestProject)
	path := "/api/v2/asks/" + f.askV2ID
	f.mustFollow(t, path, privateFollower, followerOwner)
	old := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	seedExec(t, f.database, "store an identifiable since", `update ask_followers set since = $1 where ask_id = $2 and session_id = $3`, old, f.askV2ID, privateFollower)
	repeat := func() *httptest.ResponseRecorder {
		return keyedRequest(t, f.handler, http.MethodPut, path+"/followers/"+privateFollower, nil, followerReader, "follow-replay-after-loss")
	}
	first := repeat()
	if first.Code != http.StatusOK || !decodeBody[model.AskFollower](t, first).Since.Equal(old) {
		t.Fatalf("authorized follow = %d %s; want the old timestamp", first.Code, first.Body.String())
	}
	seedExec(t, f.database, "remove the caller's access", `update projects set visibility = 'private' where key = $1`, privateTestProject)
	start := time.Now().UTC().Truncate(time.Microsecond)
	replayedAnswer := repeat()
	if replayedAnswer.Code != http.StatusOK || !replayed(replayedAnswer) {
		t.Fatalf("expected a stored answer replay, got %d %s", replayedAnswer.Code, replayedAnswer.Body.String())
	}
	if got := decodeBody[model.AskFollower](t, replayedAnswer); got.SessionID != privateFollower || got.Since.Before(start) || got.Since.After(time.Now()) {
		t.Errorf("replay disclosed a previous timestamp: %v, want a fresh acknowledgement", got)
	}
}
