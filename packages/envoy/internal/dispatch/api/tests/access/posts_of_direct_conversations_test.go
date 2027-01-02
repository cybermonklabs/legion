//go:build testhooks

package access_test

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// readsPosts is rig's handler, with GET /api/v2/projects answering ReadPosts for ids.
func readsPosts(t *testing.T, rig *testserver.BrokerTokenRig, ids []string) http.Handler {
	t.Helper()
	served := rig.Handler
	probe := postsProbe(t, rig.Served, func() *storetest.RequestRoles { return &storetest.RequestRoles{} })
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/projects" {
			probe.ServeHTTP(w, askForPosts(r, ids...))
			return
		}
		served.ServeHTTP(w, r)
	})
}

// triesInTheOldForm is the deliveries of a post as GET /api/v2/comments/{id} gives them.
func triesInTheOldForm(post map[string]any) []any {
	tries := []any{}
	deliveries, _ := post["deliveries"].([]any)
	for _, held := range deliveries {
		delivery := held.(map[string]any)
		for _, attempt := range delivery["attempts"].([]any) {
			try := attempt.(map[string]any)
			try["comment_id"], try["target"], try["session_id"] = post["id"], delivery["target"], try["agent"]
			delete(try, "agent")
			tries = append(tries, try)
		}
	}
	return tries
}

func requireDirectPostAsTheOldAddress(t *testing.T, who string, post, old map[string]any) {
	t.Helper()
	requireAsTheOldAddress(t, who, post, old)
	tries, _ := old["deliveries"].([]any)
	for _, try := range tries {
		for _, name := range []string{"urgency", "connected_only", "command_outcome"} {
			delete(try.(map[string]any), name)
		}
	}
	if got := triesInTheOldForm(post); len(got)+len(tries) > 0 && !reflect.DeepEqual(got, tries) {
		t.Errorf("%s: the tries to deliver %v are %v, want %v as its own address answers", who, post["id"], got, tries)
	}
}

// requirePostsAsAlone gives the ids of ids that the caller of get reads together, which have to be those that it reads alone, each
// with the same words, replies and tries.
func requirePostsAsAlone(t *testing.T, who string, ids []string, get func(path string) *httptest.ResponseRecorder) []string {
	t.Helper()
	var want, got []string
	alone := map[string]map[string]any{}
	for _, id := range ids {
		if answer := get("/api/v2/comments/" + id); answer.Code == http.StatusOK {
			want = append(want, id)
			alone[id] = apitest.DecodeBody[map[string]any](t, answer)
		}
	}
	together := get("/api/v2/projects")
	apitest.RequireTaken(t, who+" reads the posts together", together, http.StatusOK)
	for _, post := range apitest.DecodeBody[[]map[string]any](t, together) {
		id, _ := post["id"].(string)
		got = append(got, id)
		old, read := alone[id]
		if !read {
			continue
		}
		requireDirectPostAsTheOldAddress(t, who, post, old)
		below, _ := old["replies"].([]any)
		replies, _ := post["replies"].([]any)
		if len(below) != len(replies) {
			t.Errorf("%s: %s has the replies %v, want %v", who, id, replies, below)
			continue
		}
		for index := range below {
			requireDirectPostAsTheOldAddress(t, who+", a reply", replies[index].(map[string]any), below[index].(map[string]any))
		}
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s gets %v together, want %v, which it reads alone", who, got, want)
	}
	return got
}

// TestAnAgentOutsideADirectConversationGetsNoPostOfItAmongOthers has no private project, so the clauses of the projects pass every
// row to every reader, and who is in the conversation alone decides.
func TestAnAgentOutsideADirectConversationGetsNoPostOfItAmongOthers(t *testing.T) {
	t.Parallel()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		directSeenAgent: {Title: directSeenWord + " title", Capabilities: []string{"aside", "btw", "steer"}},
	}, nil)
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{EnvoyURL: listener.Url, EnvoyTimeout: apitest.PastAnyRun})
	comment := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost,
		"/api/v2/issues/"+rig.Issue(t, apitest.BrokerTestProject, "Paint the quay", nil)+"/comments", map[string]any{"body": "Which colour?"}))
	post, answer := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, rig.Database, "a direct conversation of two agents", `
		insert into comments (id, direct_session_id, author, body, reply_to, answers) values
			($1, $3, jsonb_build_object('kind', 'session', 'id', $4::text), 'Where is the paint?', null, null),
			($2, $3, jsonb_build_object('kind', 'session', 'id', $3::text), 'In the shed.', $1, $1)`,
		post, answer, directSeenAgent, directHiddenPeer)
	apitest.SeedExec(t, rig.Database, "the try to deliver the post", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, reply_id)
		values ($1, 'session:' || $3::text, 1, 'steer', $3, 'sent', $2)`, post, answer, directSeenAgent)
	ids := []string{answer, comment, post}
	rig.Handler = readsPosts(t, rig.BrokerTokenRig, ids)
	agent := func(session string, answer func(jkt string) ciphertoken.Introspection) func(path string) *httptest.ResponseRecorder {
		says := answer(rig.Caller.Jkt)
		says.Session = session
		token := "the-token-of-" + session + "-with-the-projects-" + says.ProjectScope
		rig.Broker.Says(token, says)
		return func(path string) *httptest.ResponseRecorder {
			return rig.Serve(rig.Caller.Presenting(t, http.MethodGet, path, token, nil))
		}
	}
	for _, reader := range []struct {
		name string
		get  func(path string) *httptest.ResponseRecorder
		want []string
	}{
		{"a person", func(path string) *httptest.ResponseRecorder { return rig.AsPerson(t, http.MethodGet, path, nil) }, ids},
		{"the agent that the post went to", agent(directSeenAgent, apitest.LiveNamedToken), ids},
		{"the agent that wrote the post", agent(directHiddenPeer, apitest.LiveNamedToken), ids},
		{"an agent outside the conversation", agent(directUnknownAgent, apitest.LiveNamedToken), []string{comment}},
		{"an agent outside the conversation that holds its person's scope", agent(directUnknownAgent, apitest.PersonScopedTokenAnswer), ids},
	} {
		if got := requirePostsAsAlone(t, reader.name, ids, reader.get); !slices.Equal(got, reader.want) {
			t.Errorf("%s gets %v, want %v", reader.name, got, reader.want)
		}
	}
}

// TestDirectPostsOfAPrivateProjectsAgentsAreReadTogetherAsEachAlone has a conversation that the outsider may read, in which an agent
// wrote that they may not see. The conversation's own agent reads that agent's words there.
func TestDirectPostsOfAPrivateProjectsAgentsAreReadTogetherAsEachAlone(t *testing.T) {
	t.Parallel()
	f := newDirectPostSight(t)
	f.placeHiddenWriter(t)
	f.hiddenWriterWrites(t, f.seen.id)
	var ids []string
	for _, post := range append(slices.Clone(f.posts), f.own, f.seen, f.toSeen) {
		ids = append(ids, post.id, post.answer)
	}
	outside := f.callersOutside(t)
	f.Rig.Handler = readsPosts(t, f.Rig, ids)
	if got := requirePostsAsAlone(t, "the person who wrote the posts", ids, func(path string) *httptest.ResponseRecorder {
		return f.get(t, path, apitest.BrokerTestPerson)
	}); len(got) != len(ids) {
		t.Errorf("the person who wrote the posts gets %d of them, want all %d", len(got), len(ids))
	}
	for _, caller := range outside {
		get := func(path string) *httptest.ResponseRecorder { return caller.do(t, http.MethodGet, path, "", nil) }
		got := requirePostsAsAlone(t, caller.name, ids, get)
		for _, post := range f.posts {
			if slices.Contains(got, post.id) || slices.Contains(got, post.answer) {
				t.Errorf("%s gets %s", caller.name, post.name)
			}
		}
		if !slices.Contains(got, f.seen.id) {
			t.Errorf("%s gets %v, want %s among them", caller.name, got, f.seen.name)
		}
		requireWords := requireDirectLacks
		if caller.ownReply == http.StatusCreated {
			requireWords = requireDirectHolds
		}
		requireWords(t, caller.name+" reads the posts together", get("/api/v2/projects"), " wrote here.")
	}
	for _, session := range []struct{ name, id, person, project string }{
		{"the agent of the hidden conversations", directHiddenAgent, apitest.BrokerTestPerson, apitest.SightHidden},
		{"another agent of the private project", directHiddenPeer, apitest.BrokerTestPerson, apitest.SightHidden},
		{"the agent of the public project", directSeenAgent, apitest.SightOutsider, apitest.SightSeen},
	} {
		got := requirePostsAsAlone(t, session.name, ids, func(path string) *httptest.ResponseRecorder {
			return f.as(t, session.id, session.person, session.project, http.MethodGet, path, nil)
		})
		if len(got) == 0 || len(got) == len(ids) {
			t.Errorf("%s gets %d of %d posts, want some of them", session.name, len(got), len(ids))
		}
	}
}
