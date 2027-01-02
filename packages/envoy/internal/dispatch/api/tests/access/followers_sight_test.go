//go:build testhooks

package access_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/recipients"
)

const (
	hiddenFollower = "session-of-the-hidden-project"
	seenFollower   = "session-of-the-seen-project"

	followersOwner   = "alice"
	followersFull    = "full@example.com"
	followersLimited = "limited@example.com"
)

func newFollowersSight(t *testing.T) *testserver.AnswersFixture {
	t.Helper()
	f := testserver.NewAnswersFixture(t)
	apitest.CreateTestProject(t, f.Handler, "HID")
	apitest.SeedSession(t, f.Database, hiddenFollower, "HID")
	apitest.SeedSession(t, f.Database, seenFollower, "ANS")
	testserver.MakeProjectPrivate(t, f.Database, f.Deps, "HID")
	testserver.SeedMember(t, f.Database, f.Deps, followersFull, "full", "")
	testserver.SeedMember(t, f.Database, f.Deps, followersLimited, "restricted", "ANS")
	return f
}

func giveTheSeenSessionToTheLimitedMember(t *testing.T, f *testserver.AnswersFixture) {
	t.Helper()
	apitest.SeedExec(t, f.Database, "make the agent in sight the limited member's own", `
		update agent_sessions set person = $2, target_project_keys = '{ANS}' where id = $1`, seenFollower, followersLimited)
}

func sessionsInFollowers(t *testing.T, body []byte) [][]string {
	t.Helper()
	var answer any
	if err := json.Unmarshal(body, &answer); err != nil {
		t.Fatalf("decode %.400s: %v", body, err)
	}
	var lists [][]string
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case []any:
			for _, each := range value {
				walk(each)
			}
		case map[string]any:
			for name, member := range value {
				followers, listed := member.([]any)
				if name != "followers" || !listed {
					walk(member)
					continue
				}
				list := []string{}
				for _, follower := range followers {
					list = append(list, follower.(map[string]any)["session_id"].(string))
				}
				slices.Sort(list)
				lists = append(lists, list)
			}
		}
	}
	walk(answer)
	return lists
}

func TestTheFollowersOfAQuestionLeaveOutASessionThatTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	f := newFollowersSight(t)
	ask := f.Ask(t, seenFollower, "Which database backs the queue?")
	other := f.Ask(t, hiddenFollower, "Which port does it take?")
	for _, session := range []string{hiddenFollower, seenFollower} {
		followed := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v1/asks/"+ask+"/followers/"+session, nil, followersOwner)
		apitest.WantStatus(t, "alice makes "+session+" follow", followed, http.StatusNoContent)
	}
	giveTheSeenSessionToTheLimitedMember(t, f)
	both, seen := []string{hiddenFollower, seenFollower}, []string{seenFollower}
	slices.Sort(both)
	for _, read := range []struct {
		path     string
		both     bool
		openOnly bool
	}{
		{path: "/api/v1/asks/" + ask + "/followers"},
		{path: "/api/v1/asks/" + ask},
		{path: "/api/v2/asks/" + ask + "?include=thread"},
		{path: "/api/v1/issues/" + f.Issue + "/asks?thread=1", both: true},
		{path: "/api/v2/issues/" + f.Issue + "/asks?include=thread", both: true},
		{path: "/api/v2/asks?project=ANS&include=thread", both: true, openOnly: true},
		{path: "/api/v1/inbox?project=ANS", both: true, openOnly: true},
		{path: "/api/v2/me/inbox?waiting_on=anyone&issue=" + f.Issue, both: true, openOnly: true},
	} {
		for _, login := range []string{followersOwner, followersFull, followersLimited} {
			if read.openOnly && login == followersLimited {
				continue
			}
			t.Run(read.path+" to "+login, func(t *testing.T) {
				response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, read.path, nil, login)
				apitest.WantStatus(t, "the read", response, http.StatusOK)
				ofAsk, ofOther := both, []string{hiddenFollower}
				if login != followersOwner {
					ofAsk, ofOther = seen, []string{}
				}
				want := [][]string{ofAsk}
				if read.both {
					want = append(want, ofOther)
				}
				got := sessionsInFollowers(t, response.Body.Bytes())
				slices.SortFunc(got, slices.Compare)
				slices.SortFunc(want, slices.Compare)
				if !slices.EqualFunc(got, want, slices.Equal) {
					t.Errorf("the questions %s and %s have the followers %q, want %q", ask, other, got, want)
				}
			})
		}
	}

	person := apitest.DispatchRequest(t, f.Handler, http.MethodPut, "/api/v2/asks/"+ask+"/followers/"+hiddenFollower, nil, followersFull)
	apitest.WantStatus(t, followersFull+" makes the hidden session follow", person, http.StatusOK)
	if follower := apitest.DecodeBody[map[string]any](t, person); follower["session_id"] != hiddenFollower {
		t.Errorf("the follow answers %v, want the session that it named", follower)
	}
}

func TestTheFollowersOfAThreadLeaveOutASessionThatTheReaderMayNotSee(t *testing.T) {
	t.Parallel()
	f := newFollowersSight(t)
	root := f.Comment(t, map[string]any{"body": "Which day do we cut the release?"}, followersOwner)
	wrote := apitest.SessionRequest(t, f.Handler, http.MethodPost, "/api/v1/issues/"+f.Issue+"/comments", map[string]any{
		"body": "Friday.", "reply_to": root, "actor": apitest.ClaimActorBody(hiddenFollower, "The hidden writer"),
	})
	apitest.WantStatus(t, "the hidden session writes in the thread", wrote, http.StatusCreated)
	f.FollowThread(t, "/api/v1", http.MethodPut, root, seenFollower)
	giveTheSeenSessionToTheLimitedMember(t, f)

	hidden := conversations.CommentThreadFollowerForTest{SessionID: hiddenFollower, Title: "The hidden writer", How: recipients.HowWriter}
	seen := conversations.CommentThreadFollowerForTest{SessionID: seenFollower, How: recipients.HowExplicit}
	requireListed := func(when string, owners ...conversations.CommentThreadFollowerForTest) {
		t.Helper()
		for login, want := range map[string][]conversations.CommentThreadFollowerForTest{
			followersOwner: owners, followersFull: {seen}, followersLimited: {seen},
		} {
			for _, version := range []string{"/api/v1", "/api/v2"} {
				response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, version+"/comments/"+root+"/followers", nil, login)
				apitest.WantStatus(t, login+" reads the followers", response, http.StatusOK)
				if got := apitest.DecodeBody[conversations.CommentThreadFollowersForTest](t, response).Followers; !slices.Equal(got, want) {
					t.Errorf("%s, %s lists to %s %+v, want %+v", when, version, login, got, want)
				}
			}
		}
	}
	requireReplyReaches := func(when string, want bool) {
		t.Helper()
		reply := f.Comment(t, map[string]any{"body": "Then Friday it is.", "reply_to": root}, followersFull)
		f.PublishOutbox(t)
		if got := f.Reaches(t, reply, hiddenFollower); got != want {
			t.Errorf("%s, the reply of a person who may not see the hidden session reached it: %t, want %t", when, got, want)
		}
		if !f.Reaches(t, reply, seenFollower) {
			t.Errorf("%s, the reply did not reach %s", when, seenFollower)
		}
	}
	requireListed("once it wrote", hidden, seen)
	requireReplyReaches("once it wrote", true)

	f.FollowThread(t, "/api/v1", http.MethodDelete, root, hiddenFollower)
	requireListed("once it left", seen)
	requireReplyReaches("once it left", false)

	path := "/api/v2/comments/" + root + "/followers/" + hiddenFollower
	refusesTheLimitedMember := func(when string) {
		t.Helper()
		refused := apitest.DispatchRequest(t, f.Handler, http.MethodPut, path, nil, followersLimited)
		apitest.RequireRefusal(t, when+", the limited member makes the hidden session follow", refused, "FOLLOWER_INPUT", "reach session "+hiddenFollower)
	}
	refusesTheLimitedMember("once it left")
	requireListed("once the limited member was refused", seen)
	requireReplyReaches("once the limited member was refused", false)

	hidden.How = recipients.HowExplicit
	for _, login := range []string{followersFull, followersOwner} {
		followed := apitest.DispatchRequest(t, f.Handler, http.MethodPut, path, nil, login)
		apitest.WantStatus(t, login+" makes the hidden session follow", followed, http.StatusOK)
		want := hidden
		if login != followersOwner {
			want.Title = ""
		}
		if got := apitest.DecodeBody[conversations.CommentThreadFollowerForTest](t, followed); got != want {
			t.Errorf("the follow answers %s %+v, want %+v", login, got, want)
		}
	}
	refusesTheLimitedMember("once a person made it follow")
	requireListed("once a person made it follow", hidden, seen)
	requireReplyReaches("once a person made it follow", true)
}

func TestTheFollowersOfADirectConversationAreTheOnesOfAnyThread(t *testing.T) {
	t.Parallel()
	f := newFollowersSight(t)
	giveTheSeenSessionToTheLimitedMember(t, f)
	root := uuid.NewString()
	apitest.SeedExec(t, f.Database, "write a direct conversation in which two agents answer", `
		insert into comments (id, direct_session_id, author, body, reply_to, created_at) values
			($1, $2, jsonb_build_object('kind', 'user', 'id', $4::text), 'Which day do we cut the release?', null, now() - interval '3 minutes'),
			(gen_random_uuid(), $2, jsonb_build_object('kind', 'session', 'id', $2::text), 'Friday.', $1, now() - interval '2 minutes'),
			(gen_random_uuid(), $2, jsonb_build_object('kind', 'session', 'id', $3::text), 'Thursday.', $1, now() - interval '1 minute')`,
		root, seenFollower, hiddenFollower, followersLimited)

	hidden := conversations.CommentThreadFollowerForTest{SessionID: hiddenFollower, How: recipients.HowWriter}
	seen := conversations.CommentThreadFollowerForTest{SessionID: seenFollower, How: recipients.HowWriter}
	for login, want := range map[string][]conversations.CommentThreadFollowerForTest{
		followersOwner: {seen, hidden}, followersFull: {seen}, followersLimited: {seen},
	} {
		response := apitest.DispatchRequest(t, f.Handler, http.MethodGet, "/api/v2/comments/"+root+"/followers", nil, login)
		apitest.WantStatus(t, login+" reads the followers", response, http.StatusOK)
		if got := apitest.DecodeBody[conversations.CommentThreadFollowersForTest](t, response).Followers; !slices.Equal(got, want) {
			t.Errorf("the direct conversation lists to %s %+v, want %+v", login, got, want)
		}
	}
}
