//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const askedPost = "Asked-Post"

type readPost struct {
	displaymodel.CommentItem
	Replies []displaymodel.CommentItem `json:"replies"`
}

// postsProbe serves ReadPosts on the request pool, behind every layer of the server, for the ids in the request's headers. It reads
// them on the pool and in a snapshot, and both have to give the same. Each transaction reports its database role to what roles answers
// when the request comes.
func postsProbe(t *testing.T, served *api.ServerForTest, roles func() *storetest.RequestRoles) http.Handler {
	t.Helper()
	routes := api.ServerRoutesForTest(served)
	route := routes[slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method+" "+route.Pattern == "GET /api/v2/projects"
	})]
	route.Sight, route.OnRequestPool = core.SightFilteredForTest, true
	route.Shape = core.RouteShape{Status: http.StatusOK, Response: []readPost{}}
	route.Handler = func(w http.ResponseWriter, r *http.Request) {
		ctx := roles().Watch(r.Context(), "the posts")
		pool := served.StoreOf(ctx).Pool
		read := func(ctx context.Context, q core.Queryer) []conversations.PostRead {
			posts, err := conversations.Of(served.Server).ReadPosts(ctx, q, r.Header.Values(askedPost),
				conversations.PostParts{Trees: true, Deliveries: true, Replies: true})
			if err != nil {
				t.Errorf("read the posts: %v", err)
			}
			return posts
		}
		posts := read(ctx, pool)
		var held []conversations.PostRead
		if err := pool.InSnapshot(ctx, func(tx pgx.Tx) error {
			held = read(ctx, tx)
			return nil
		}); err != nil {
			t.Errorf("read the posts in a snapshot: %v", err)
		}
		if !reflect.DeepEqual(posts, held) {
			t.Errorf("a snapshot gives %+v, want what the pool gives, %+v", held, posts)
		}
		answer := make([]readPost, len(posts))
		for index, post := range posts {
			answer[index] = readPost(post)
		}
		routing.WriteJSON(w, http.StatusOK, answer)
	}
	return api.ServerRouteHandlerForTest(served, route)
}

func askForPosts(request *http.Request, ids ...string) *http.Request {
	for _, id := range ids {
		request.Header.Add(askedPost, id)
	}
	return request
}

func answerOf(handler http.Handler, request *http.Request) *httptest.ResponseRecorder {
	answer := httptest.NewRecorder()
	handler.ServeHTTP(answer, request)
	return answer
}

type placedPosts struct{ edited, answer, deleted string }

func (posts placedPosts) ids() []string { return []string{posts.deleted, posts.edited, posts.answer} }

// placePosts writes a comment that is edited, the answer of an agent to it and a comment that is deleted, and a try to deliver the
// first to an agent and to a role.
func placePosts(t *testing.T, rig *testserver.PrivateProjectRig, project, token string) placedPosts {
	t.Helper()
	comments := "/api/v2/issues/" + rig.Issue(t, project, "Paint the quay", nil) + "/comments"
	root := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, comments, map[string]any{"body": "Which color?"}))
	apitest.RequireTaken(t, "edit the comment", rig.AsPerson(t, http.MethodPatch, "/api/v2/comments/"+root, map[string]any{"body": "Which colour?"}), http.StatusOK)
	posts := placedPosts{edited: root,
		answer:  testserver.CreatedID(t, rig.Send(t, token, http.MethodPost, comments, map[string]any{"body": "Green.", "reply_to": root})),
		deleted: testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, comments, map[string]any{"body": "Never mind."})),
	}
	apitest.RequireTaken(t, "delete the comment", rig.AsPerson(t, http.MethodDelete, "/api/v2/comments/"+posts.deleted, nil), http.StatusOK)
	apitest.SeedExec(t, rig.Database, "the mentions of the comment", `
		insert into comment_mentions (comment_id, target, delivery) values ($1::uuid, 'role:painter', 'btw'), ($1::uuid, 'session:quay-painter', 'btw')`, root)
	apitest.SeedExec(t, rig.Database, "the tries to deliver the comment", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values
			($1::uuid, 'role:painter', 1, 'btw', 'quay-painter', 'sent'), ($1::uuid, 'session:quay-painter', 1, 'btw', 'quay-painter', 'sent'),
			($1::uuid, 'role:painter', 2, 'steer', 'quay-painter', 'queued')`, root)
	return posts
}

// requireAsTheOldAddress compares what a post has in common with GET /api/v2/comments/{id}.
func requireAsTheOldAddress(t *testing.T, who string, post, old map[string]any) {
	t.Helper()
	shared := 0
	for name, value := range old {
		got, held := post[name]
		if !held || slices.Contains([]string{"mentions", "deliveries", "replies"}, name) {
			continue
		}
		shared++
		if !reflect.DeepEqual(got, value) {
			t.Errorf("%s: %s of %v is %v, want %v as its own address answers", who, name, post["id"], got, value)
		}
	}
	if shared < 15 {
		t.Errorf("%s: the post and its own address share %d members, want 15 or more", who, shared)
	}
}

// TestPostsAreReadAsTheirCallerReadsEachAlone asks for posts of a public project and of a private one, in an order of its own, with
// an id twice, one that no post has and one that is no uuid. In each state of row security, every caller gets those that GET
// /api/v2/comments/{id} answers them, in the order asked, and the others are left out.
func TestPostsAreReadAsTheirCallerReadsEachAlone(t *testing.T) {
	t.Parallel()
	const outsider, listed, unlisted = "erin@example.com", "carol@example.com", "dave@example.com"
	var roles atomic.Pointer[storetest.RequestRoles]
	roles.Store(&storetest.RequestRoles{})
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{
		Register: testserver.BesideRequests(t, roles.Load, storetest.RequestAsReleased, api.RegisterForTest),
	})
	public := placePosts(t, rig, apitest.BrokerTestProject, apitest.ScopedToken)
	private := placePosts(t, rig, apitest.PrivateTestProject, apitest.NamingToken)
	rig.MakePrivate(t)
	testserver.SeedMember(t, rig.Database, rig.Deps, outsider, "full", "")
	testserver.AwaitBackgroundWrites(t, rig.Served)
	asked := slices.Concat(private.ids(), []string{uuid.NewString(), "no-uuid"}, public.ids(), []string{strings.ToUpper(private.edited)})

	type caller struct {
		name            string
		request         func(path string) *http.Request
		public, private bool
	}
	person := func(name, login string, public, private bool) caller {
		return caller{name, func(path string) *http.Request {
			return apitest.NewDispatchRequest(t, http.MethodGet, path, nil, login)
		}, public, private}
	}
	agent := func(name, token string, private bool) caller {
		return caller{name, func(path string) *http.Request {
			return rig.Caller.Presenting(t, http.MethodGet, path, token, nil)
		}, true, private}
	}
	full := []caller{
		person("a member", apitest.BrokerTestPerson, true, true),
		person("a full member who isn't on the list", outsider, true, false),
		agent("an agent for the public project", apitest.ScopedToken, false),
		agent("an agent for the private project", apitest.NamingToken, true),
	}
	limited := []caller{
		person("a limited member on the list", listed, false, true),
		person("a limited member who isn't on the list", unlisted, true, false),
	}
	probe := postsProbe(t, rig.Served, roles.Load)
	read := func(who string, caller caller, ids ...string) []map[string]any {
		t.Helper()
		answer := answerOf(probe, askForPosts(caller.request("/api/v2/projects"), ids...))
		apitest.RequireTaken(t, who, answer, http.StatusOK)
		return apitest.DecodeBody[[]map[string]any](t, answer)
	}
	limit := func() {
		testserver.SeedMember(t, rig.Database, rig.Deps, listed, "restricted", apitest.PrivateTestProject)
		testserver.SeedMember(t, rig.Database, rig.Deps, unlisted, "restricted", apitest.BrokerTestProject)
	}
	testserver.InEachRowSecurityState(t, rig.Database, &roles, limit, func(state testserver.RowSecurityState) {
		callers := full
		if state.Policies {
			callers = slices.Concat(full, limited)
		}
		for _, caller := range callers {
			who := "while " + state.Name + ", " + caller.name
			var want, got []string
			if caller.private {
				want = append(want, private.ids()...)
			}
			if caller.public {
				want = append(want, public.ids()...)
			}
			alone := map[string]map[string]any{}
			for _, id := range slices.Concat(private.ids(), public.ids()) {
				answer := rig.Serve(caller.request("/api/v2/comments/" + id))
				if (answer.Code == http.StatusOK) != slices.Contains(want, id) {
					t.Errorf("%s: GET /api/v2/comments/%s: %d %s", who, id, answer.Code, answer.Body)
				}
				alone[id] = apitest.DecodeBody[map[string]any](t, answer)
			}
			var posts []map[string]any
			state.RequireRole(t, "the posts for "+caller.name, func() { posts = read(who, caller, asked...) })
			for _, post := range posts {
				id, _ := post["id"].(string)
				got = append(got, id)
				requireAsTheOldAddress(t, who, post, alone[id])
				below, _ := alone[id]["replies"].([]any)
				replies, _ := post["replies"].([]any)
				if len(below) != len(replies) {
					t.Errorf("%s: %s has the replies %v, want %v", who, id, replies, below)
					continue
				}
				for index := range below {
					requireAsTheOldAddress(t, who+", a reply", replies[index].(map[string]any), below[index].(map[string]any))
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s gets %v, want %v", who, got, want)
			}
		}
	})

	member := full[0]
	parts := func(when string, mentions, deliveries int) {
		t.Helper()
		posts := read(when, member, public.edited)
		if len(posts) != 1 {
			t.Fatalf("%s, the post is %v, want one", when, posts)
		}
		if held, sent := posts[0]["mentions"].([]any), posts[0]["deliveries"].([]any); len(held) != mentions || len(sent) != deliveries {
			t.Errorf("%s, the post has the mentions %v and the deliveries %v, want %d and %d", when, held, sent, mentions, deliveries)
		}
	}
	parts("with every row", 2, 2)
	storetest.HideFromRequests(t, rig.Database, "comment_mentions", `comment_id = '`+public.edited+`'`)
	parts("with the mentions hidden from the role of requests", 0, 2)
	storetest.HideFromRequests(t, rig.Database, "comment_deliveries", `comment_id = '`+public.edited+`'`)
	parts("with the deliveries hidden from the role of requests", 0, 0)
	storetest.HideFromRequests(t, rig.Database, "comments", `id = '`+public.edited+`'`)
	if posts := read("with the comment hidden", member, public.edited, public.deleted); len(posts) != 1 || posts[0]["id"] != public.deleted {
		t.Errorf("with a comment hidden from the role of requests, the posts are %v, want the other one alone", posts)
	}
}

// TestAPostGivesAFailedDeliverysReasonOnlyToWhoMaySeeItsAgent reads a comment with failed tries to an open agent, to a hidden one
// and to a role of a hidden project.
func TestAPostGivesAFailedDeliverysReasonOnlyToWhoMaySeeItsAgent(t *testing.T) {
	t.Parallel()
	w := newReasonWorld(t, nil, func(w *reasonWorld) { w.plantOnComment(t, w.Seen.Comment) })
	probe := postsProbe(t, w.Rig.Served, func() *storetest.RequestRoles { return &storetest.RequestRoles{} })
	for _, reader := range []reasonReader{w.member, w.outsider, w.restricted, w.agent, w.inside} {
		answer := answerOf(probe, askForPosts(w.request(t, reader, http.MethodGet, "/api/v2/projects", nil, ""), w.Seen.Comment))
		requireReasons(t, "a post read by "+reader.name, answer, reasonsOnComment(reader.told))
	}
}
