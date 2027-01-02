//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/apptest"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const (
	directHiddenAgent  = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8b01"
	directHiddenPeer   = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8b02"
	directSeenAgent    = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8b03"
	directUnknownAgent = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8b04"
	directHiddenWriter = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8b05"

	directHiddenWord = "zebraquill"
	directSeenWord   = "meadowlark"
)

type directPostOfHidden struct {
	name, id, answer string
	indexed          bool
}

type directPostSight struct {
	*routedrives.SightFixture
	caller *testserver.BrokerCaller
	posts  []directPostOfHidden
	own    directPostOfHidden
	seen   directPostOfHidden
	toSeen directPostOfHidden
	naming string
	since  int64
}

func newDirectPostSight(t *testing.T) *directPostSight {
	t.Helper()
	listener := apitest.NewReadAsBeforeListener(t, map[string]apitest.ReadAsBeforeSession{
		directHiddenAgent: {Title: directHiddenWord + " title", Capabilities: []string{"aside", "steer"}},
		directHiddenPeer:  {Title: directHiddenWord + " peer title", Capabilities: []string{"aside", "steer"}},
		directSeenAgent:   {Title: directSeenWord + " title", Capabilities: []string{"aside", "btw", "steer"}},
	}, nil)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: listener.Url, EnvoyTimeout: apitest.PastAnyRun, Relay: true, Register: apptest.RegisterModules,
	})
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		destinations, err := outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database}, ids)
		for i := range destinations {
			destinations[i].Subjects = nil
		}
		return destinations, err
	}
	fixture := &directPostSight{caller: testserver.NewBrokerCaller(t)}
	fixture.SightFixture = routedrives.SightFixtureOn(t, rig, func(sight *routedrives.SightFixture) {
		fixture.SightFixture = sight
		fixture.plant(t)
	})
	return fixture
}

func (f *directPostSight) plant(t *testing.T) {
	t.Helper()
	f.since = apitest.EventHead(t, f.Rig.Database)
	apitest.SeedExec(t, f.Rig.Database, "place the agents", `
		insert into session_projects (session_id, project_key) values ($1, $2), ($3, $2), ($4, $5) on conflict do nothing`,
		directHiddenAgent, apitest.SightHidden, directHiddenPeer, directSeenAgent, apitest.SightSeen)
	for session, person := range map[string]string{
		directHiddenAgent: apitest.BrokerTestPerson, directHiddenPeer: apitest.BrokerTestPerson, directSeenAgent: apitest.SightOutsider,
	} {
		if _, err := access.TieSession(t.Context(), f.Rig.Database.Pool, session, person, access.ProofHeld); err != nil {
			t.Fatalf("tie %s to %s: %v", session, person, err)
		}
	}
	f.posts = []directPostOfHidden{
		f.answered(t, "a post of the comments route", "/api/v2/agents/"+directHiddenAgent+"/comments", apitest.BrokerTestPerson, directHiddenAgent, directHiddenWord),
		f.answered(t, "a post of the messages route", "/api/v2/agents/"+directHiddenAgent+"/messages", apitest.BrokerTestPerson, directHiddenAgent, directHiddenWord),
		f.copied(t),
		f.ofAgent(t, "a post of another agent", directHiddenPeer, directHiddenAgent),
	}
	f.toSeen = f.ofAgent(t, "a post of the hidden agent to an agent of the public project", directHiddenAgent, directSeenAgent)
	f.own = f.answered(t, "the outsider's own post", "/api/v2/agents/"+directHiddenAgent+"/comments", apitest.SightOutsider, directHiddenAgent, directHiddenWord)
	f.seen = f.answered(t, "a post to an agent of the public project", "/api/v2/agents/"+directSeenAgent+"/comments", apitest.BrokerTestPerson, directSeenAgent, directSeenWord)
	var named []string
	for _, post := range append(slices.Clone(f.posts), f.own) {
		apitest.SeedExec(t, f.Rig.Database, "the search words of "+post.name, `
			update comments set search = search_vector('', search_text(body)) where id = any($1::uuid[])`, []string{post.id, post.answer})
		named = append(named, f.reference(post.id), f.reference(post.answer))
	}
	f.naming = testserver.PostID(t, apitest.WantStatus(t, "name the posts in a comment of the public project", f.Rig.AsPerson(t, http.MethodPost,
		"/api/v2/issues/"+f.Seen.Issue+"/comments", map[string]any{"body": directSeenWord + " names " + strings.Join(named, " and ") + "."}), http.StatusCreated))
}

func (f *directPostSight) reference(post string) string {
	return "dispatch://" + f.Seen.Issue + "/comment/" + post
}

func (f *directPostSight) answered(t *testing.T, name, path, login, session, word string) directPostOfHidden {
	t.Helper()
	post := directPostOfHidden{name: name, indexed: true}
	post.id = testserver.PostID(t, apitest.WantStatus(t, name, apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, path,
		map[string]any{"body": word + " post: " + name, "delivery": "steer"}, login), http.StatusCreated))
	testserver.AwaitIntentsSettled(t, f.Rig.Database, post.id)
	project, person := apitest.SightHidden, apitest.BrokerTestPerson
	if session == directSeenAgent {
		project, person = apitest.SightSeen, apitest.SightOutsider
	}
	post.answer = testserver.PostID(t, apitest.WantStatus(t, "the answer to "+name, f.as(t, session, person, project, http.MethodPost,
		"/api/v2/comments/"+post.id+"/direct-replies", map[string]any{"attempt": 1, "body": word + " answer: " + name}), http.StatusCreated))
	return post
}

func (f *directPostSight) withEvents() []directPostOfHidden { return f.posts[:3] }

func (f *directPostSight) copied(t *testing.T) directPostOfHidden {
	t.Helper()
	post := directPostOfHidden{
		name: "an old message", id: "20000000-0000-4000-8000-000000000001", answer: "20000000-0000-4000-8000-000000000002",
	}
	f.oldMessages(t, true, post)
	storetest.CopyMovedPosts(t, f.Rig.Database)
	return post
}

func (f *directPostSight) oldMessages(t *testing.T, uncopied bool, posts ...directPostOfHidden) {
	t.Helper()
	execute := func(what, statement string, args ...any) {
		apitest.SeedExec(t, f.Rig.Database, what, statement, args...)
	}
	if uncopied {
		execute("no bridge for a message", `alter table messages disable trigger write_comment_of_message`)
		execute("no bridge for an attempt", `alter table message_deliveries disable trigger write_comment_attempt_of_message`)
	}
	for _, post := range posts {
		execute(post.name, `insert into messages (id, author, body, target, created_at)
			values ($1, jsonb_build_object('kind', 'user', 'id', $2::text), $3, $4, now() - interval '2 minutes')`,
			post.id, apitest.BrokerTestPerson, directHiddenWord+" post: "+post.name, "session:"+directHiddenAgent)
		execute("the attempt of "+post.name, `insert into message_deliveries (message_id, attempt, delivery, session_id, state)
			values ($1, 1, 'steer', $2, 'sent')`, post.id, directHiddenAgent)
		execute("the answer to "+post.name, `insert into messages (id, author, body, target, in_reply_to, created_at)
			values ($1, jsonb_build_object('kind', 'session', 'id', $2::text), $3, $4, $5, now() - interval '1 minute')`,
			post.answer, directHiddenAgent, directHiddenWord+" answer: "+post.name, "session:"+directHiddenAgent, post.id)
	}
	if uncopied {
		execute("the bridge for an attempt", `alter table message_deliveries enable trigger write_comment_attempt_of_message`)
		execute("the bridge for a message", `alter table messages enable trigger write_comment_of_message`)
		execute("the copy, not yet run", `update moved_posts_copy set step = '', cursor = null, done = false`)
	}
}

func (f *directPostSight) ofAgent(t *testing.T, name, writer, session string) directPostOfHidden {
	t.Helper()
	post := directPostOfHidden{name: name, id: uuid.NewString(), answer: uuid.NewString()}
	apitest.SeedExec(t, f.Rig.Database, post.name, `
		insert into comments (id, direct_session_id, author, body, reply_to, answers) values
			($1, $3, jsonb_build_object('kind', 'session', 'id', $4::text), $5, null, null),
			($2, $3, jsonb_build_object('kind', 'session', 'id', $3::text), $6, $1, $1)`,
		post.id, post.answer, session, writer, directHiddenWord+" post: "+post.name, directHiddenWord+" answer: "+post.name)
	return post
}

func (f *directPostSight) as(t *testing.T, session, person, project, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	answer := apitest.LiveNamedToken(f.caller.Jkt)
	answer.Session, answer.Person, answer.Projects = session, person, []string{project}
	token := "named-" + session + "-" + person
	f.Rig.Broker.Says(token, answer)
	return f.Rig.Serve(f.caller.Presenting(t, method, path, token, body))
}

func (f *directPostSight) get(t *testing.T, path, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
}

func (f *directPostSight) send(t *testing.T, path, login, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, f.Rig.Handler, http.MethodPost, path, body, login, key)
}

func (f *directPostSight) read(t *testing.T, what, query string, args ...any) string {
	t.Helper()
	var value string
	if err := f.Rig.Database.Pool.QueryRow(t.Context(), query, args...).Scan(&value); err != nil {
		t.Fatalf("read %s: %v", what, err)
	}
	return value
}

func (f *directPostSight) stored(t *testing.T) string {
	t.Helper()
	return f.read(t, "every post, and each attempt to a known agent", `
		select (select count(*) from comments) || ' ' || coalesce((
			select string_agg(concat_ws('/', d.comment_id, d.attempt, d.state, d.accepted_at, d.reply_id), ' ' order by d.comment_id, d.attempt)
			from comment_deliveries d join comments c on c.id = d.comment_id
			where c.direct_session_id is distinct from $1), '')`, directUnknownAgent)
}

type directCaller struct {
	name string
	take int
	// ownReply is what a reply to a post that the caller wrote answers: an agent reads its own posts to an agent hidden from its person.
	ownReply int
	do       func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder
}

func (f *directPostSight) callersOutside(t *testing.T) []directCaller {
	t.Helper()
	serve := func(request *http.Request, key string) *httptest.ResponseRecorder {
		if key != "" {
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
		}
		return f.Rig.Serve(request)
	}
	personal := func(name, login string, input map[string]any) directCaller {
		input["name"], input["scopes"] = name, []string{model.ScopePerson}
		token := apitest.DecodeBody[apitest.AgentTokenResponse](t, apitest.WantStatus(t, "mint "+name,
			apitest.DispatchRequest(t, f.Rig.Handler, http.MethodPost, "/api/v2/me/agent-tokens", input, login), http.StatusCreated)).Token
		return directCaller{name: name, take: http.StatusConflict, ownReply: http.StatusBadRequest, do: func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
			request := apitest.NewDispatchRequest(t, method, path, body, "")
			request.Header.Set("Authorization", "Bearer "+token)
			return serve(request, key)
		}}
	}
	const brokered = "the-outsiders-token-of-the-person-scope"
	answer := apitest.PersonScopedTokenAnswer(f.caller.Jkt)
	answer.Session, answer.Person = directSeenAgent, apitest.SightOutsider
	f.Rig.Broker.Says(brokered, answer)
	return []directCaller{
		{name: "the outsider's browser", take: http.StatusOK, ownReply: http.StatusBadRequest, do: func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
			return serve(apitest.NewDispatchRequest(t, method, path, body, apitest.SightOutsider), key)
		}},
		{name: "the outsider's agent", take: http.StatusConflict, ownReply: http.StatusCreated, do: func(t *testing.T, method, path, key string, body any) *httptest.ResponseRecorder {
			return serve(f.caller.Presenting(t, method, path, brokered, body), key)
		}},
		personal("the outsider's personal token", apitest.SightOutsider, map[string]any{}),
		personal("a member's token of the public project", apitest.SightControl, map[string]any{"projects": []string{apitest.SightSeen}}),
	}
}

var directPerRequest = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+Z|"cursor":"[^"]*"`)

func requireDirectAnswersAlike(t *testing.T, what string, hidden, unknown *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(hidden.Body.String(), directHiddenWord) {
		t.Errorf("%s: the answer holds the hidden conversation's words: %d %s", what, hidden.Code, hidden.Body)
	}
	got, want := directPerRequest.ReplaceAllString(hidden.Body.String(), "<value>"), directPerRequest.ReplaceAllString(unknown.Body.String(), "<value>")
	if hidden.Code != unknown.Code || got != want {
		t.Errorf("%s: %d %s for the hidden one and %d %s for one nobody holds, want one answer",
			what, hidden.Code, hidden.Body, unknown.Code, unknown.Body)
	}
}

func requireDirectHolds(t *testing.T, what string, answer *httptest.ResponseRecorder, words ...string) {
	t.Helper()
	for _, word := range words {
		if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
			t.Errorf("%s: %d %s, want 200 holding %q", what, answer.Code, answer.Body, word)
		}
	}
}

func requireDirectLacks(t *testing.T, what string, answer *httptest.ResponseRecorder, words ...string) {
	t.Helper()
	for _, word := range words {
		if strings.Contains(answer.Body.String(), word) {
			t.Errorf("%s holds %q: %d %s", what, word, answer.Code, answer.Body)
		}
	}
}

func (post directPostOfHidden) words() []string {
	return []string{" post: " + post.name, " answer: " + post.name}
}

type directListRoute struct {
	path    string
	counted bool
}

func directListRoutes() []directListRoute {
	return []directListRoute{
		{path: "/api/v2/agents/%s/comments", counted: true},
		{path: "/api/v1/agents/%s/messages"},
		{path: "/api/v2/agents/%s/messages", counted: true},
	}
}

type directItemRoute struct {
	path   string
	words  bool
	blocks bool
}

func (f *directPostSight) itemRoutes() []directItemRoute {
	to := url.QueryEscape("dispatch://" + f.Seen.Issue + "/comment/")
	return []directItemRoute{
		{path: "/api/v1/comments/{id}", words: true},
		{path: "/api/v2/comments/{id}", words: true},
		{path: "/api/v2/comments/{id}?include=blocks", words: true},
		{path: "/api/v2/comments/{id}/body", words: true},
		{path: "/api/v1/comments/{id}/blocks", words: true, blocks: true},
		{path: "/api/v1/comments/{id}/history"},
		{path: "/api/v2/comments/{id}/corrections"},
		{path: "/api/v2/comments/{id}/followers"},
		{path: "/api/v2/follows?node={id}"},
		{path: "/api/v1/messages/{id}", words: true},
		{path: "/api/v2/messages/{id}", words: true},
		{path: "/api/v1/messages/{id}/blocks", words: true, blocks: true},
		{path: "/api/v1/messages/{id}/history"},
		{path: "/api/v2/messages/{id}/corrections"},
		{path: "/api/v1/issues/" + f.Seen.Issue + "/messages/{id}"},
		{path: "/api/v1/references?to=" + to + "{id}"},
		{path: "/api/v2/references?to=" + to + "{id}"},
		{path: "/api/v1/reference-targets?ref=" + to + "{id}"},
		{path: "/api/v2/reference-targets?ref=" + to + "{id}"},
		{path: "/api/v2/reference-reads?read=" + url.QueryEscape("/api/v1/comments/") + "{id}"},
	}
}

func (route directItemRoute) of(id string) string { return strings.ReplaceAll(route.path, "{id}", id) }

func (f *directPostSight) requireHidden(t *testing.T, callers []directCaller, posts []directPostOfHidden) {
	t.Helper()
	for _, caller := range callers {
		t.Run(caller.name, func(t *testing.T) {
			get := func(path string) *httptest.ResponseRecorder { return caller.do(t, http.MethodGet, path, "", nil) }
			for _, route := range directListRoutes() {
				answer := apitest.WantStatus(t, "GET "+route.path, get(fmt.Sprintf(route.path, directHiddenAgent)), http.StatusOK)
				requireDirectAnswersAlike(t, "GET "+route.path, answer, get(fmt.Sprintf(route.path, directUnknownAgent)))
				for _, post := range posts {
					requireDirectLacks(t, "GET "+route.path, answer, post.id, post.answer)
				}
				if route.counted {
					requireDirectHolds(t, "GET "+route.path, answer, `"total":0`)
				}
			}
			for _, route := range f.itemRoutes() {
				unknown := get(route.of(uuid.NewString()))
				for _, post := range posts {
					for _, id := range []string{post.id, post.answer} {
						requireDirectAnswersAlike(t, "GET "+route.path+" of "+post.name, get(route.of(id)), unknown)
					}
				}
			}
		})
	}
}

// TestADirectPostOfAPrivateProjectsAgentReadsAsAPostNobodyHolds: the direct posts of an agent of a
// private project, one per way such a post is stored (the comments route, the messages route, the
// copy of a stored message, a post of another agent of the project, and a post of the outsider's
// own), read as an id no post has to a full member outside the project, by their browser, their
// agent's token and their personal token, and to a member of the project by a token that names the
// public project alone. The three lists of the agent's conversations answer them as for an agent
// nobody knows, with a count of 0; each read by id, the reference reads among them, answers for the
// post and for its answer as for a random id; search and a comment of a public project that names
// the posts show none of their words. The person who wrote the posts, a member of the project and
// the agent itself each read them, and once the project is public the outsider does too, so every
// row reads something. A read of a post at a past time, by both spellings of its address, answers by
// the same rule, and gives its readers the whole conversation. It tells of no post that the fixture
// writes straight into comments, since such a post has no event.
//
// Production changes that fail it: agentCommentRootsCTE listing a post of no issue and no document
// with no condition of its own, and access.CommentClause passing such a post without
// access.PartyClause. No one change fails the search reads: the search index and two conditions of
// each search arm leave out a comment of no issue and no document.
func TestADirectPostOfAPrivateProjectsAgentReadsAsAPostNobodyHolds(t *testing.T) {
	t.Parallel()
	f := newDirectPostSight(t)
	posts := append(slices.Clone(f.posts), f.own)

	readers := map[string]func(t *testing.T, path string) *httptest.ResponseRecorder{
		"the person who wrote the posts": func(t *testing.T, path string) *httptest.ResponseRecorder {
			return f.get(t, path, apitest.BrokerTestPerson)
		},
		"a member of the project": func(t *testing.T, path string) *httptest.ResponseRecorder {
			return f.get(t, path, apitest.SightControl)
		},
	}
	requireListed := func(t *testing.T, who string, read func(t *testing.T, path string) *httptest.ResponseRecorder) {
		t.Helper()
		for _, route := range directListRoutes() {
			answer := read(t, fmt.Sprintf(route.path, directHiddenAgent))
			for _, post := range posts {
				requireDirectHolds(t, who+": GET "+route.path, answer, append(post.words(), post.id, post.answer)...)
			}
			if route.counted {
				requireDirectHolds(t, who+": GET "+route.path, answer, fmt.Sprintf(`"total":%d`, len(posts)))
			}
		}
	}
	requireRead := func(t *testing.T, who string, read func(t *testing.T, path string) *httptest.ResponseRecorder) {
		t.Helper()
		for _, route := range f.itemRoutes() {
			for _, post := range posts {
				if !route.words || route.blocks && !post.indexed {
					continue
				}
				requireDirectHolds(t, who+": GET "+route.path, read(t, route.of(post.id)), " post: "+post.name)
				requireDirectHolds(t, who+": GET "+route.path, read(t, route.of(post.answer)), " answer: "+post.name)
			}
		}
	}

	outside := f.callersOutside(t)
	f.requireHidden(t, outside, posts)
	t.Run("at a past time", func(t *testing.T) {
		const onBlock = " on its first block"
		apitest.WantStatus(t, "answer a block of a post", f.send(t, "/api/v2/agents/"+directHiddenAgent+"/comments", apitest.BrokerTestPerson, uuid.NewString(),
			map[string]any{"body": directHiddenWord + onBlock, "reply_to": f.posts[0].id, "reply_to_block": "b1", "delivery": "steer"}), http.StatusCreated)
		cut := apitest.DatabaseCut(t, f.Rig.Database)
		for _, path := range []string{"/api/v1/comments/", "/api/v1/messages/"} {
			at := func(id string) string { return testserver.WithAsOf(t, path+id, cut) }
			for _, caller := range outside {
				unknown := caller.do(t, http.MethodGet, at(uuid.NewString()), "", nil)
				for _, post := range f.withEvents() {
					for _, id := range []string{post.id, post.answer} {
						requireDirectAnswersAlike(t, caller.name+": GET "+path+"{id}?as_of= of "+post.name, caller.do(t, http.MethodGet, at(id), "", nil), unknown)
					}
				}
			}
			for _, post := range f.withEvents() {
				requireDirectHolds(t, "the person who wrote the posts: GET "+path+"{id}?as_of=", f.get(t, at(post.id), apitest.BrokerTestPerson), " post: "+post.name)
				requireDirectHolds(t, "the person who wrote the posts: GET "+path+"{id}?as_of=", f.get(t, at(post.answer), apitest.BrokerTestPerson), " answer: "+post.name)
			}
			requireDirectHolds(t, "the person who wrote the posts: GET "+path+"{id}?as_of=", f.get(t, at(f.posts[0].id), apitest.BrokerTestPerson), onBlock, `"reply_block":{`)
		}
	})
	for who, read := range readers {
		t.Run(who, func(t *testing.T) {
			requireListed(t, who, read)
			requireRead(t, who, read)
		})
	}
	t.Run("the agent itself", func(t *testing.T) {
		requireRead(t, "the agent itself", func(t *testing.T, path string) *httptest.ResponseRecorder {
			return f.as(t, directHiddenAgent, apitest.BrokerTestPerson, apitest.SightHidden, http.MethodGet, path, nil)
		})
	})
	requireListedOfSeen := func(t *testing.T, login string, hidden bool) {
		t.Helper()
		for _, route := range directListRoutes() {
			answer := f.get(t, fmt.Sprintf(route.path, directSeenAgent), login)
			want, total := append(f.seen.words(), f.seen.id, f.seen.answer), 2
			if hidden {
				requireDirectLacks(t, login+": GET "+route.path, answer, append(f.toSeen.words(), f.toSeen.id, f.toSeen.answer)...)
				total = 1
			} else {
				want = append(want, append(f.toSeen.words(), f.toSeen.id, f.toSeen.answer)...)
			}
			if route.counted {
				want = append(want, fmt.Sprintf(`"total":%d`, total))
			}
			requireDirectHolds(t, login+": GET "+route.path, answer, want...)
		}
	}
	t.Run("an agent of the public project", func(t *testing.T) {
		requireListedOfSeen(t, apitest.SightOutsider, true)
		requireListedOfSeen(t, apitest.SightControl, false)
	})

	t.Run("search", func(t *testing.T) {
		search := func(word string) displaymodel.SearchResponse {
			t.Helper()
			query := url.Values{"q": {word}, "keywords_only": {"true"}, "limit": {"50"}}.Encode()
			return apitest.DecodeBody[displaymodel.SearchResponse](t, apitest.WantStatus(t, "search "+word,
				f.get(t, "/api/v1/search/results?"+query, apitest.SightOutsider), http.StatusOK))
		}
		if found := search(directHiddenWord); len(found.Results) != 0 || found.Total != 0 {
			t.Errorf("a search of the posts' word finds %d of %d, want none: %+v", len(found.Results), found.Total, found.Results)
		}
		if found := search(directSeenWord); !slices.ContainsFunc(found.Results, func(hit displaymodel.SearchResult) bool { return hit.ID == f.naming }) {
			t.Errorf("a search of the public comment's word finds %+v, want the comment %s", found.Results, f.naming)
		}
	})

	t.Run("a public comment that names the posts", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/comments/" + f.naming, "/api/v2/comments/" + f.naming + "?include=blocks",
			"/api/v1/issues/" + f.Seen.Issue + "/comments", "/api/v2/issues/" + f.Seen.Issue + "/comments",
		} {
			request := apitest.NewDispatchRequest(t, http.MethodGet, path, nil, apitest.SightOutsider)
			request.Header.Set(texttrees.Header, "1")
			answer := f.Rig.Serve(request)
			requireDirectHolds(t, "GET "+path, answer, directSeenWord+" names")
			requireDirectLacks(t, "GET "+path, answer, directHiddenWord)
		}
		for _, path := range []string{"/api/v1/issues/" + f.Seen.Issue + "/references", "/api/v2/issues/" + f.Seen.Issue + "/references"} {
			answer := apitest.WantStatus(t, "GET "+path, f.get(t, path, apitest.SightOutsider), http.StatusOK)
			requireDirectLacks(t, "GET "+path, answer, directHiddenWord)
		}
	})

	t.Run("the outsider's own lists hold no post of another's conversation", func(t *testing.T) {
		for _, path := range []string{
			"/api/v1/inbox", "/api/v2/me/inbox", "/api/v1/me/replies?kind=reply,agent&state=inbox", "/api/v2/me/threads?kind=reply,agent&state=inbox",
			"/api/v1/me/answers", "/api/v2/me/answers", "/api/v1/me/agents/state", "/api/v2/me/marks",
		} {
			answer := apitest.WantStatus(t, "GET "+path, f.get(t, path, apitest.SightOutsider), http.StatusOK)
			for _, post := range f.posts {
				requireDirectLacks(t, "GET "+path, answer, append(post.words(), post.id, post.answer)...)
			}
		}
	})

	ofHerOwn := []string{
		"/api/v1/me/replies?kind=reply,agent&state=inbox", "/api/v2/me/threads?kind=reply,agent&state=inbox",
		"/api/v1/me/agents/state", "/api/v2/me/marks?kind=agent",
	}
	t.Run("the outsider's replies, threads and marks hold no post to a hidden agent, not her own", func(t *testing.T) {
		for _, path := range ofHerOwn {
			answer := apitest.WantStatus(t, "GET "+path, f.get(t, path, apitest.SightOutsider), http.StatusOK)
			requireDirectLacks(t, "GET "+path, answer, append(f.own.words(), f.own.id, f.own.answer, directHiddenAgent)...)
		}
	})

	t.Run("while every project is public", func(t *testing.T) {
		f.HiddenNoLonger(t)
		outsider := func(t *testing.T, path string) *httptest.ResponseRecorder {
			return f.get(t, path, apitest.SightOutsider)
		}
		requireListed(t, "the outsider", outsider)
		requireListedOfSeen(t, apitest.SightOutsider, false)
		requireRead(t, "the outsider", outsider)
		for _, path := range ofHerOwn {
			requireDirectHolds(t, "the outsider: GET "+path, outsider(t, path), directHiddenAgent)
		}
	})
}

// TestAStoredMessageOfAPrivateProjectsAgentIsHiddenAtEachStepOfTheCopy: two stored messages to an
// agent of a private project, each with the agent's answer, and a third that is stored while the
// copy stands between two batches, read as an id no post has to a full member outside the project,
// by each of their credentials, and to a member by a token that names the public project alone:
// before the copy, after its first batch, which makes the comments of the first message alone, and
// after its end. The person who wrote them reads each one from the moment its comment is there, and
// not before, so the reads of the middle step are of a copied, an uncopied and a bridged message.
//
// Production changes that fail it: agentCommentRootsCTE listing a post of no issue and no document
// with no condition of its own, and access.CommentClause passing such a post without
// access.PartyClause. The build before this one reads the messages themselves, which no process of
// this test runs.
func TestAStoredMessageOfAPrivateProjectsAgentIsHiddenAtEachStepOfTheCopy(t *testing.T) {
	t.Parallel()
	f := newDirectPostSight(t)
	callers := f.callersOutside(t)
	message := func(name string, number int) directPostOfHidden {
		return directPostOfHidden{name: name, id: fmt.Sprintf("10000000-0000-4000-8000-%012d", number), answer: fmt.Sprintf("10000000-0000-4000-8000-%012d", number+1)}
	}
	first, second, bridged := message("the first message", 1), message("the second message", 3), message("a message stored in the middle", 5)
	every := []directPostOfHidden{first, second, bridged}
	requireStep := func(step string, there ...directPostOfHidden) {
		t.Helper()
		t.Run(step, func(t *testing.T) {
			f.requireHidden(t, callers, every)
			for _, post := range every {
				for _, path := range []string{"/api/v1/comments/", "/api/v2/comments/", "/api/v1/messages/", "/api/v2/messages/"} {
					answer, want := f.get(t, path+post.id, apitest.BrokerTestPerson), http.StatusNotFound
					if slices.Contains(there, post) {
						want = http.StatusOK
					}
					if answer.Code != want {
						t.Errorf("GET %s of %s as its writer: %d %s, want %d", path, post.name, answer.Code, answer.Body, want)
					}
				}
			}
		})
	}

	f.oldMessages(t, true, first, second)
	requireStep("before the copy")
	storetest.CopyMovedPostsBatches(t, f.Rig.Database, store.MovedPostsCopyComments, 1, 2)
	f.oldMessages(t, false, bridged)
	requireStep("after the first batch", first, bridged)
	storetest.CopyMovedPosts(t, f.Rig.Database)
	requireStep("after the copy", every...)
}

// TestADirectPostToAPrivateProjectsAgentAnswersAsToAnAgentNobodyKnows: a caller who does not see an
// agent of a private project posts to it on the route of an agent's comments, and gets
// the whole answer that an agent Dispatch does not know gives, with ids and times replaced: 201, one
// attempt, pending, and no recipient. The repeat under the same key gives one answer for both too,
// once the attempt was sent, once the agent took it, where a person's browser wrote it (a take of a
// post that a token wrote is refused), once the agent answered it, and where the attempt failed with
// an error that holds the agent's title. After it the caller's three lists, and each read by id of the
// post, answer alike for both agents, a search of the posts' word finds neither post, and a reply to
// the post, or to another post of the agent's conversation, is refused as one that names no post. The
// callers are a person outside the project, that person's agent, that person's token, and a member's
// token that names the public project alone. A token that names the private project and holds no
// person scope is refused alike for both agents. No refusal stores anything.
//
// The control is a member of the project: the answer to their post names its recipient, and its
// repeat holds the settled error.
//
// Production changes that fail it: writeDirectPost answering the settled attempt or the recipients
// of an agent that agentRosterVisibility leaves out, the repeat answering the settled attempt, which
// takes two changes, since directPostAsItsWriterSees and core's WithholdAttempts each hide it, and a
// reply whose parent is not held to SeesNamedDirectPost.
func TestADirectPostToAPrivateProjectsAgentAnswersAsToAnAgentNobodyKnows(t *testing.T) {
	t.Parallel()
	requirePostsAnsweredAsToNobody(t, "/api/v2/agents/%s/comments", "reply_to")
}

// TestAMessageToAPrivateProjectsAgentAnswersAsToAnAgentNobodyKnowsByV1: the rule of
// TestADirectPostToAPrivateProjectsAgentAnswersAsToAnAgentNobodyKnows, with its callers, its control
// and its faults, on the message route of /api/v1.
func TestAMessageToAPrivateProjectsAgentAnswersAsToAnAgentNobodyKnowsByV1(t *testing.T) {
	t.Parallel()
	requirePostsAnsweredAsToNobody(t, "/api/v1/agents/%s/messages", "in_reply_to")
}

// TestAMessageToAPrivateProjectsAgentAnswersAsToAnAgentNobodyKnowsByV2: the same on the message
// route of /api/v2.
func TestAMessageToAPrivateProjectsAgentAnswersAsToAnAgentNobodyKnowsByV2(t *testing.T) {
	t.Parallel()
	requirePostsAnsweredAsToNobody(t, "/api/v2/agents/%s/messages", "in_reply_to")
}

func requirePostsAnsweredAsToNobody(t *testing.T, route, parentKey string) {
	t.Helper()
	f := newDirectPostSight(t)
	callers := f.callersOutside(t)
	const asked = "quandonberry"
	type written struct {
		ID         string                  `json:"id"`
		Deliveries []model.CommentDelivery `json:"deliveries"`
		Recipients *model.WriteRecipients  `json:"write_recipients"`
	}
	for _, caller := range callers {
		for mode, settles := range map[string]string{"btw": directHiddenWord + " title", "steer": string(model.DeliveryStateSent)} {
			t.Run(caller.name+" sends a "+mode, func(t *testing.T) {
				keys := map[string]string{directHiddenAgent: uuid.NewString(), directUnknownAgent: uuid.NewString()}
				send := func(agent string) *httptest.ResponseRecorder {
					t.Helper()
					return apitest.WantStatus(t, "post to "+agent, caller.do(t, http.MethodPost, fmt.Sprintf(route, agent), keys[agent],
						map[string]any{"body": "A " + asked + " question.", "delivery": mode}), http.StatusCreated)
				}
				hidden, unknown := send(directHiddenAgent), send(directUnknownAgent)
				requireDirectAnswersAlike(t, "the first post", hidden, unknown)
				first := apitest.DecodeBody[written](t, hidden)
				if len(first.Deliveries) != 1 || first.Deliveries[0].State != model.DeliveryStatePending {
					t.Errorf("the first post answers the attempts %+v, want one pending", first.Deliveries)
				}
				if first.Recipients == nil || first.Recipients.Known || len(first.Recipients.Items) > 0 || len(first.Recipients.EventIDs) > 0 {
					t.Errorf("the first post names the recipients %+v, want none known and no event", first.Recipients)
				}
				testserver.AwaitIntentsSettled(t, f.Rig.Database, first.ID)
				if settled := f.read(t, "the settled attempt", `select state || ' ' || coalesce(error, '') from comment_deliveries where comment_id = $1 and attempt = 1`, first.ID); !strings.Contains(settled, settles) {
					t.Fatalf("the attempt settled as %q, want %q in it", settled, settles)
				}
				requireRepeatsAlike := func(when string) *httptest.ResponseRecorder {
					t.Helper()
					hidden, unknown := send(directHiddenAgent), send(directUnknownAgent)
					if !apitest.Replayed(hidden) || !apitest.Replayed(unknown) {
						t.Fatalf("the repeats %s were not replayed: %v and %v", when, hidden.Header(), unknown.Header())
					}
					requireDirectAnswersAlike(t, "the repeated post "+when, hidden, unknown)
					return unknown
				}
				toUnknown := testserver.PostID(t, requireRepeatsAlike("after the attempt settled"))
				if mode == "steer" {
					for _, write := range []struct {
						method, path string
						body         map[string]any
						want         int
					}{
						{http.MethodPut, "/deliveries/1/state", map[string]any{"state": "accepted"}, caller.take},
						{http.MethodPost, "/direct-replies", map[string]any{"attempt": 1, "body": directHiddenWord + " answer to the caller"}, http.StatusCreated},
					} {
						apitest.WantStatus(t, "the agent's "+write.path, f.as(t, directHiddenAgent, apitest.BrokerTestPerson, apitest.SightHidden,
							write.method, "/api/v2/comments/"+first.ID+write.path, write.body), write.want)
						requireRepeatsAlike("after the agent's " + write.path)
					}
				}

				get := func(path string) *httptest.ResponseRecorder { return caller.do(t, http.MethodGet, path, "", nil) }
				for _, item := range f.itemRoutes() {
					requireDirectAnswersAlike(t, "GET "+item.path+" of the post", get(item.of(first.ID)), get(item.of(toUnknown)))
				}
				for _, list := range directListRoutes() {
					listed := get(fmt.Sprintf(list.path, directHiddenAgent))
					requireDirectAnswersAlike(t, "GET "+list.path+" after the post", listed, get(fmt.Sprintf(list.path, directUnknownAgent)))
					requireDirectLacks(t, "GET "+list.path+" after the post", listed, first.ID)
				}
				apitest.SeedExec(t, f.Rig.Database, "the search words of both posts", `
					update comments set search = search_vector('', search_text(body)) where id = any($1::uuid[])`, []string{first.ID, toUnknown})
				for _, search := range []string{"/api/v1/search/results", "/api/v2/search-results"} {
					answer := apitest.WantStatus(t, "GET "+search, get(search+"?q="+asked+"&keywords_only=true"), http.StatusOK)
					requireDirectLacks(t, "GET "+search+" of the posts' word", answer, first.ID, toUnknown)
					found := apitest.DecodeBody[struct {
						Total     *int `json:"total"`
						Reachable *int `json:"reachable"`
					}](t, answer)
					if found.Total == nil || found.Reachable == nil || *found.Total != 0 || *found.Reachable != 0 {
						t.Errorf("GET %s of the posts' word counts %s, want a total and a reachable of 0", search, answer.Body)
					}
				}

				reply := func(agent, parent string) *httptest.ResponseRecorder {
					return caller.do(t, http.MethodPost, fmt.Sprintf(route, agent), uuid.NewString(),
						map[string]any{"body": "A reply", "delivery": "steer", parentKey: parent})
				}
				before := f.stored(t)
				nobodys := reply(directUnknownAgent, uuid.NewString())
				if nobodys.Code != http.StatusBadRequest {
					t.Errorf("a reply to a post nobody holds: %d %s, want 400", nobodys.Code, nobodys.Body)
				}
				for _, post := range append(slices.Clone(f.posts), f.own) {
					requireDirectAnswersAlike(t, "a reply to "+post.name, reply(directHiddenAgent, post.id), nobodys)
				}
				toOwn, toOwnUnknown := reply(directHiddenAgent, first.ID), reply(directUnknownAgent, toUnknown)
				requireDirectAnswersAlike(t, "a reply to the caller's post", toOwn, toOwnUnknown)
				if toOwn.Code != caller.ownReply {
					t.Errorf("a reply to the caller's post: %d %s, want %d", toOwn.Code, toOwn.Body, caller.ownReply)
				}
				if toOwn.Code == http.StatusCreated {
					testserver.AwaitIntentsSettled(t, f.Rig.Database, testserver.PostID(t, toOwn))
					return
				}
				requireDirectAnswersAlike(t, "a refused reply to the caller's post", toOwn, nobodys)
				if after := f.stored(t); after != before {
					t.Errorf("the refused replies changed what is stored:\n%s\nwas\n%s", after, before)
				}
			})
		}
	}

	t.Run("a token that names the project and holds no person scope", func(t *testing.T) {
		before := f.stored(t)
		post := func(agent string) *httptest.ResponseRecorder {
			return f.as(t, directHiddenPeer, apitest.SightOutsider, apitest.SightHidden, http.MethodPost, fmt.Sprintf(route, agent),
				map[string]any{"body": "A question from an agent", "delivery": "steer"})
		}
		refused := post(directHiddenAgent)
		requireDirectAnswersAlike(t, "the post", refused, post(directUnknownAgent))
		if refused.Code != http.StatusForbidden {
			t.Errorf("the post: %d %s, want 403", refused.Code, refused.Body)
		}
		if after := f.stored(t); after != before {
			t.Errorf("the refused posts changed what is stored:\n%s\nwas\n%s", after, before)
		}
	})

	t.Run("a member of the project", func(t *testing.T) {
		key := uuid.NewString()
		send := func() *httptest.ResponseRecorder {
			t.Helper()
			return apitest.WantStatus(t, "a member's post", f.send(t, fmt.Sprintf(route, directHiddenAgent), apitest.SightControl, key,
				map[string]any{"body": "A question from a member", "delivery": "btw"}), http.StatusCreated)
		}
		first := apitest.DecodeBody[written](t, send())
		if first.Recipients == nil || !first.Recipients.Known || len(first.Recipients.Items) == 0 {
			t.Errorf("a member's post names the recipients %+v, want the agent", first.Recipients)
		}
		testserver.AwaitIntentsSettled(t, f.Rig.Database, first.ID)
		if repeat := send().Body.String(); !strings.Contains(repeat, directHiddenWord+" title") {
			t.Errorf("a member's repeat answers %s, want the settled attempt with the agent's title", repeat)
		}
	})
}

// TestAnAnswerAndATakeOfAPrivateProjectsDirectPostAreRefusedAsOfAPostNobodyHolds: an agent whose
// token names a private project and whose person is outside it answers a direct post of another
// agent of the project, and takes its delivery, as for an id no post has: 404, with nothing stored,
// at each route and for a post of each way of storing one, its person's own post to that agent among them.
// The agent the post is addressed to takes it and answers it.
//
// Production change that fails it: access.CommentClause passing a post of no issue and no document
// without access.PartyClause.
func TestAnAnswerAndATakeOfAPrivateProjectsDirectPostAreRefusedAsOfAPostNobodyHolds(t *testing.T) {
	t.Parallel()
	f := newDirectPostSight(t)
	for _, write := range []struct {
		method, path string
		body         map[string]any
		want         int
	}{
		{http.MethodPut, "/api/v2/comments/%s/deliveries/1/state", map[string]any{"state": "accepted"}, http.StatusOK},
		{http.MethodPost, "/api/v1/comments/%s/direct-replies", map[string]any{"attempt": 1, "body": "An answer."}, http.StatusCreated},
		{http.MethodPost, "/api/v2/comments/%s/direct-replies", map[string]any{"attempt": 1, "body": "An answer."}, http.StatusCreated},
	} {
		t.Run(write.method+" "+write.path, func(t *testing.T) {
			as := func(session, person, post string) *httptest.ResponseRecorder {
				return f.as(t, session, person, apitest.SightHidden, write.method, fmt.Sprintf(write.path, post), write.body)
			}
			fresh := testserver.PostID(t, apitest.WantStatus(t, "a post with no answer", f.send(t, "/api/v2/agents/"+directHiddenAgent+"/comments", apitest.BrokerTestPerson,
				uuid.NewString(), map[string]any{"body": directHiddenWord + " fresh post", "delivery": "steer"}), http.StatusCreated))
			testserver.AwaitIntentsSettled(t, f.Rig.Database, fresh)
			before := f.stored(t)
			unknown := as(directSeenAgent, apitest.SightOutsider, uuid.NewString())
			for _, post := range append(slices.Clone(f.posts), f.own, directPostOfHidden{name: "a post with no answer", id: fresh}) {
				refused := as(directSeenAgent, apitest.SightOutsider, post.id)
				requireDirectAnswersAlike(t, post.name, refused, unknown)
				if refused.Code != http.StatusNotFound {
					t.Errorf("%s: %d %s, want 404", post.name, refused.Code, refused.Body)
				}
			}
			if after := f.stored(t); after != before {
				t.Errorf("the refused writes changed what is stored:\n%s\nwas\n%s", after, before)
			}
			apitest.WantStatus(t, "the agent the post is addressed to", as(directHiddenAgent, apitest.BrokerTestPerson, fresh), write.want)
		})
	}
}

func (f *directPostSight) placeHiddenWriter(t *testing.T) {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "place the named agent", `insert into session_projects (session_id, project_key) values ($1, $2)`,
		directHiddenWriter, apitest.SightHidden)
	if _, err := access.TieSession(t.Context(), f.Rig.Database.Pool, directHiddenWriter, apitest.SightControl, access.ProofHeld); err != nil {
		t.Fatalf("tie %s to %s: %v", directHiddenWriter, apitest.SightControl, err)
	}
}

func (f *directPostSight) hiddenWriterWrites(t *testing.T, post string) {
	t.Helper()
	apitest.SeedExec(t, f.Rig.Database, "the named agent's post", `
		insert into comments (id, direct_session_id, reply_to, author, body)
		values ($1, $2, $3, jsonb_build_object('kind', 'session', 'id', $4::text), $5)`,
		uuid.NewString(), directSeenAgent, post, directHiddenWriter, directHiddenWord+" wrote here.")
}

func (f *directPostSight) answerRoutes(t *testing.T) []testserver.GatedRoute {
	t.Helper()
	var routes []testserver.GatedRoute
	for _, route := range api.ServerRoutesForTest(f.Rig.Served) {
		if !conversations.AnswersDeliveryForTest(route) {
			continue
		}
		gated := testserver.GatedRoute{ApiRouteForTest: route, Answers: core.AnswersSideQuestionForTest(route), Forbidden: "REPLY_FORBIDDEN"}
		if !gated.Answers {
			gated.Forbidden = "ACCEPT_FORBIDDEN"
		}
		routes = append(routes, gated)
	}
	if len(routes) == 0 {
		t.Fatal("no route answers a direct post")
	}
	return routes
}

func bearerClass(name, token string) apitest.CredentialClass {
	return apitest.CredentialClass{Name: name, Acting: true, Request: apitest.UnreadableStateBearer(token)}
}

func (f *directPostSight) listingClass(t *testing.T, name string, projects ...string) apitest.CredentialClass {
	t.Helper()
	return bearerClass(name, apitest.MintListingToken(t, f.Rig.Handler, apitest.SightControl, name, projects))
}

func hiddenWriterAnswer(route testserver.GatedRoute, attempt any) map[string]any {
	answer := route.BodyMethod("body", "An answer.", 0)
	answer["actor"] = apitest.SessionActorOf(directHiddenWriter)
	if route.Answers {
		answer["attempt"] = attempt
	}
	return answer
}

func (f *directPostSight) answerAsHiddenWriter(
	t *testing.T, caller apitest.CredentialClass, route testserver.GatedRoute, post string, attempt any,
) *httptest.ResponseRecorder {
	t.Helper()
	path := strings.NewReplacer("{id}", post, "{attempt}", fmt.Sprint(attempt)).Replace(route.Pattern)
	return f.Rig.Serve(caller.Request(t, route.Method, path, hiddenWriterAnswer(route, attempt)))
}

func (f *directPostSight) leftToTheCall(
	t *testing.T, caller apitest.CredentialClass, route testserver.GatedRoute, post string, attempt any,
) bool {
	t.Helper()
	sent, err := json.Marshal(hiddenWriterAnswer(route, attempt))
	if err != nil {
		t.Fatal(err)
	}
	left := false
	testserver.WriteRig{BrokerTokenRig: f.Rig}.WithCallerTx(t, caller, func(ctx context.Context, tx pgx.Tx, asking core.RuleCallerForTest) {
		judged, err := api.ServerJudgeDeliveryAnswerForTest(f.Rig.Served, ctx, tx, asking, core.NewRuleStepForTest(core.RuleStepFieldsForTest{
			Route: &route.ApiRouteForTest, Path: core.StepPathForTest{"id": post, "attempt": fmt.Sprint(attempt)}}), sent)
		if err != nil || judged.Refusal != nil {
			t.Fatalf("the judge of attempt %v of %s answers the refusal %v and the error %v, want neither", attempt, post, judged.Refusal, err)
		}
		left = requestkit.LayerJudgementUndecidedForTest(&judged)
	})
	return left
}

// TestAnAnswerInTheNameOfAHiddenSessionIsRefusedAlikeWhereverItWrote: a caller names in actor an agent
// of a private project that is hidden from them, in two conversations with an agent of the public
// project, whose first posts they read. The named agent wrote in one of them alone. Each route that
// answers or takes a direct post, of /comments and of /messages, refuses both with the same 403 in the
// same words, for an attempt that the post has, for one that it has not and for a value that is no
// number, and the judge leaves each to the call. In the body of a v2 answer or of
// POST /direct-replies, a value that is no number is the same 400 for both. A comment on an issue or a document whose reply_to names
// the first post is refused with the same 400 for both. Nothing is stored.
//
// Only a credential that proves no session of its own can name another one: here the shared agent
// token, and a personal token, which names a session that no other person's credential proved. The
// personal token is of a member who sees the private project, and lists the public one alone.
//
// The control is a token of the same member that lists both projects. Where the named agent wrote, its
// answer passes the gate and is 404 for the attempt that the post has not, its take of an attempt that
// is no number is 404 too, the judge leaves nothing to the call, and the comment is told how to answer
// the post.
//
// Production changes that fail it: GateDeliveryAnswer or sessionReadsDirectPost asking
// InDirectConversation, and JudgeDeliveryAnswer asking SpokeInDirectConversation.
func TestAnAnswerInTheNameOfAHiddenSessionIsRefusedAlikeWhereverItWrote(t *testing.T) {
	t.Parallel()
	f := newDirectPostSight(t)
	f.placeHiddenWriter(t)
	fresh := func(name string) string {
		t.Helper()
		post := testserver.PostID(t, apitest.WantStatus(t, name, f.send(t, "/api/v2/agents/"+directSeenAgent+"/comments", apitest.BrokerTestPerson,
			uuid.NewString(), map[string]any{"body": directSeenWord + " " + name, "delivery": "steer"}), http.StatusCreated))
		testserver.AwaitIntentsSettled(t, f.Rig.Database, post)
		return post
	}
	written, unwritten := fresh("a post where the named agent writes"), fresh("a post where it does not")
	f.hiddenWriterWrites(t, written)
	requireAlike := func(t *testing.T, what string, send func(post string) *httptest.ResponseRecorder, status int, code string) {
		t.Helper()
		wrote, other := send(written), send(unwritten)
		apitest.RequireDirectRefusal(t, what+" where the named agent wrote", wrote, status, code, directHiddenWord)
		apitest.RequireDirectRefusal(t, what+" where it did not write", other, status, code, "")
		if got, want := strings.ReplaceAll(wrote.Body.String(), written, unwritten), other.Body.String(); got != want {
			t.Errorf("%s: %s where the named agent wrote and %s where it did not, want the same words", what, got, want)
		}
	}

	before := f.stored(t)
	const held, missing, noNumber = 1, 7, "none"
	routes := f.answerRoutes(t)
	for _, caller := range []struct {
		apitest.CredentialClass
		sees bool
	}{
		{bearerClass("the shared agent token", "agent-token"), false},
		{f.listingClass(t, "a member's token of the public project", apitest.SightSeen), false},
		{f.listingClass(t, "a member's token of both projects", apitest.SightSeen, apitest.SightHidden), true},
	} {
		for _, route := range routes {
			t.Run(caller.Name+"/"+route.Name(), func(t *testing.T) {
				if caller.sees {
					passed := f.answerAsHiddenWriter(t, caller.CredentialClass, route, written, missing)
					if passed.Code != http.StatusNotFound {
						t.Errorf("an attempt that the post has not, where the named agent wrote: %d %s, want 404", passed.Code, passed.Body)
					}
					apitest.RequireDirectRefusal(t, "an attempt that the post has not, where the named agent did not write",
						f.answerAsHiddenWriter(t, caller.CredentialClass, route, unwritten, missing), http.StatusForbidden, route.Forbidden, "")
					if route.Answers {
						return
					}
					passed = f.answerAsHiddenWriter(t, caller.CredentialClass, route, written, noNumber)
					if passed.Code != http.StatusNotFound || !strings.Contains(passed.Body.String(), "has no delivery attempt "+noNumber) {
						t.Errorf("an attempt that is no number, where the named agent wrote: %d %s, want 404 that names it", passed.Code, passed.Body)
					}
					return
				}
				for _, attempt := range []any{held, missing, noNumber} {
					status, code := http.StatusForbidden, route.Forbidden
					if attempt == noNumber && route.Answers &&
						(strings.HasPrefix(route.Pattern, "/api/v2/") || strings.HasSuffix(route.Pattern, "/direct-replies")) {
						status, code = http.StatusBadRequest, "INVALID_JSON"
					}
					requireAlike(t, fmt.Sprintf("attempt %v", attempt), func(post string) *httptest.ResponseRecorder {
						return f.answerAsHiddenWriter(t, caller.CredentialClass, route, post, attempt)
					}, status, code)
				}
			})
			t.Run(caller.Name+"/the judge of "+route.Name(), func(t *testing.T) {
				for _, attempt := range []any{held, missing, noNumber} {
					if !f.leftToTheCall(t, caller.CredentialClass, route, unwritten, attempt) {
						t.Errorf("attempt %v where the named agent did not write: the judge decides it, want it left to the call", attempt)
					}
					if left := f.leftToTheCall(t, caller.CredentialClass, route, written, attempt); left == caller.sees {
						t.Errorf("attempt %v where the named agent wrote: the judge leaves it to the call: %t, want %t", attempt, left, !caller.sees)
					}
				}
			})
		}
		for _, path := range []string{
			"/api/v1/issues/" + f.Seen.Issue + "/comments", "/api/v2/issues/" + f.Seen.Issue + "/comments", "/api/v2/artifacts/" + f.Seen.Document + "/comments",
		} {
			t.Run(caller.Name+"/a comment at "+path, func(t *testing.T) {
				send := func(post string) *httptest.ResponseRecorder {
					return f.Rig.Serve(caller.Request(t, http.MethodPost, path,
						map[string]any{"body": "An answer.", "reply_to": post, "actor": apitest.SessionActorOf(directHiddenWriter)}))
				}
				if !caller.sees {
					requireAlike(t, "a comment that names the post", send, http.StatusBadRequest, "INVALID_COMMENT")
					return
				}
				const told = " is a direct post to your session"
				wrote, other := send(written), send(unwritten)
				apitest.RequireDirectRefusal(t, "a comment that names the post where the named agent wrote", wrote, http.StatusBadRequest, "INVALID_COMMENT", "")
				apitest.RequireDirectRefusal(t, "a comment that names the post where it did not write", other, http.StatusBadRequest, "INVALID_COMMENT", told)
				if !strings.Contains(wrote.Body.String(), written+told) {
					t.Errorf("a comment that names the post where the named agent wrote: %s, want it told how to answer the post", wrote.Body)
				}
			})
		}
	}
	if after := f.stored(t); after != before {
		t.Errorf("the refused requests changed what is stored:\n%s\nwas\n%s", after, before)
	}
}

// TestAHiddenSessionAnswersTheAttemptThatIsItsOwn: in a conversation with an agent of the public
// project, an attempt is addressed to an agent of a private project that is hidden from the caller, or
// was taken by it. Whether that agent wrote in the conversation or not, each route that answers a
// direct post stores the answer that the caller sends in its name, for that attempt. Each route that
// takes one takes the attempt that is addressed to it, and gives the other the 409 of a post that is
// written to another session. The judge leaves nothing of these to the call. An attempt that the post
// has not is the 403 of a session outside the conversation, and the judge leaves it to the call.
func TestAHiddenSessionAnswersTheAttemptThatIsItsOwn(t *testing.T) {
	t.Parallel()
	f := newDirectPostSight(t)
	f.placeHiddenWriter(t)
	plant := func(t *testing.T, addressed, wrote bool) string {
		t.Helper()
		seed := func(what, statement string, args ...any) {
			t.Helper()
			apitest.SeedExec(t, f.Rig.Database, what, statement, args...)
		}
		post, target, state, taker := uuid.NewString(), "session:"+directSeenAgent, model.DeliveryStateSent, any(directHiddenWriter)
		if addressed {
			target, state, taker = "session:"+directHiddenWriter, model.DeliveryStatePending, nil
		}
		seed("the post", `
			insert into comments (id, direct_session_id, author, body) values ($1, $2, jsonb_build_object('kind', 'user', 'id', $3::text), $4)`,
			post, directSeenAgent, apitest.BrokerTestPerson, directSeenWord+" in the conversation of another.")
		if wrote {
			f.hiddenWriterWrites(t, post)
		}
		seed("the post's mention", `insert into comment_mentions (comment_id, target, delivery) values ($1, $2, 'steer')`, post, target)
		if addressed {
			seed("the intent of the attempt, which no relay sends yet", `
				insert into delivery_intents (post_kind, post_id, target, attempt, addressee, reason, delivery, dedupe_id, next_attempt_at)
				values ($1, $2, $3, 1, $4, 'direct', 'steer', gen_random_uuid()::text, now() + interval '1 hour')`,
				model.IntentPostComment, post, target, directHiddenWriter)
		}
		seed("the attempt", `
			insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, claimed_at, requested_by)
			values ($1, $2, 1, 'steer', $3, $4, now(), jsonb_build_object('kind', 'user', 'id', $5::text))`,
			post, target, taker, state, apitest.BrokerTestPerson)
		return post
	}

	const own, missing = 1, 7
	routes := f.answerRoutes(t)
	for _, caller := range []apitest.CredentialClass{
		bearerClass("the shared agent token", "agent-token"),
		f.listingClass(t, "a member's token of the public project", apitest.SightSeen),
	} {
		for _, route := range routes {
			for name, attempt := range map[string]struct{ addressed, wrote bool }{
				"addressed to it": {true, true}, "addressed to it, which wrote nothing": {true, false},
				"taken by it": {false, true}, "taken by it, which wrote nothing": {false, false},
			} {
				t.Run(caller.Name+"/"+route.Name()+"/an attempt "+name, func(t *testing.T) {
					post := plant(t, attempt.addressed, attempt.wrote)
					if f.leftToTheCall(t, caller, route, post, own) {
						t.Error("the judge leaves the attempt to the call, want it decided")
					}
					if !f.leftToTheCall(t, caller, route, post, missing) {
						t.Error("the judge decides an attempt that the post has not, want it left to the call")
					}
					apitest.RequireDirectRefusal(t, "an attempt that the post has not", f.answerAsHiddenWriter(t, caller, route, post, missing),
						http.StatusForbidden, route.Forbidden, "")

					answer, by := f.answerAsHiddenWriter(t, caller, route, post, own), ""
					switch {
					case route.Answers:
						apitest.WantStatus(t, "the answer", answer, http.StatusCreated)
						by = f.read(t, "who wrote the stored answer", `
							select coalesce((select author->>'id' from comments where id = d.reply_id), '') from comment_deliveries d where d.comment_id = $1`, post)
					case attempt.addressed:
						apitest.WantStatus(t, "the take", answer, http.StatusOK)
						by = f.read(t, "who took the attempt", `
							select coalesce(session_id, '') from comment_deliveries where comment_id = $1 and accepted_at is not null`, post)
					default:
						apitest.RequireDirectRefusal(t, "the take", answer, http.StatusConflict, "ACCEPT_NOT_DIRECT", "")
						return
					}
					if by != directHiddenWriter {
						t.Errorf("what is stored is by %q, want %s", by, directHiddenWriter)
					}
				})
			}
		}
	}
}
