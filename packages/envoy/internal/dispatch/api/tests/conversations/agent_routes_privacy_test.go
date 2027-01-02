//go:build testhooks

package conversations_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	privateAgent = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8a01"
	publicAgent  = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8a02"
	unknownAgent = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8a03"
	memberAgent  = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8a04"

	plantedWord = "zebraquill"
	openWord    = "meadowlark"
)

type agentRoutesFixture struct {
	*routedrives.SightFixture
	stream  *agentstream.Memory
	message string
	files   map[string]string
	cursor  string
}

func newAgentRoutesFixture(t *testing.T) *agentRoutesFixture {
	t.Helper()
	roster := fmt.Sprintf(`[
		{"session_id":%q,"title":"%s title","dir":"/w/%[2]s","machine_id":"example-listener","host":"private-pod","machine_label":"example-devpods","roles":[],"capabilities":[],"last_seen":300},
		{"session_id":%q,"title":"%s title","dir":"/w/public","machine_id":"example-listener","host":"public-pod","machine_label":"example-devpods","roles":["legion-hidden-tester","legion-seen-tester"],"capabilities":["aside","btw","steer"],"last_seen":200}
	]`, privateAgent, plantedWord, publicAgent, openWord)
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(roster))
		case strings.HasPrefix(r.URL.Path, "/v1/registry/"):
			apitest.WriteSessionRecord(t, w, roster, strings.TrimPrefix(r.URL.Path, "/v1/registry/"))
		case r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"envelope-1","recipient":"` + publicAgent + `"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	testcleanup.Add(t, listener.Close)
	fixture := &agentRoutesFixture{stream: agentstream.NewMemory(), files: map[string]string{}}
	fixture.stream.SetAnswer(privateAgent, &agentstream.Refused{Reason: plantedWord + " reason"})
	fixture.stream.SetInterrupt(privateAgent, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"`+plantedWord+` reason"}`))
	fixture.stream.SetTakeBack(privateAgent, nil, &agentstream.Refused{Reason: plantedWord + " reason"})
	for agent, word := range map[string]string{privateAgent: plantedWord, publicAgent: openWord} {
		fixture.stream.SetHistory(agent, "cursor", agentstream.Frame(fmt.Sprintf(`{"v":1,"kind":"history","session_id":%q,"frames":[`+
			`{"v":1,"kind":"message","seq":1,"message":{"id":"u1","role":"user","at":1,"streaming":false,"parts":[{"type":"text","text":"%s turn"}]}}]}`,
			agent, word)))
	}
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{
		EnvoyURL: listener.URL, AgentStream: fixture.stream, Relay: true, Files: filestest.NewMemory(),
		PodView: &apitest.FakePodReader{BindingsField: map[string]podview.Binding{
			privateAgent: {Pod: "private-pod", Owner: apitest.SightControl}, publicAgent: {Pod: "public-pod"},
		}},
	})
	fixture.SightFixture = routedrives.SightFixtureOn(t, rig, func(sight *routedrives.SightFixture) { fixture.plant(t, sight) })
	apitest.SeedExec(t, rig.Database, "tie the agents to their people", `insert into session_owners (session_id, login) values ($1, $2), ($3, $4)`,
		privateAgent, apitest.SightControl, publicAgent, apitest.SightOutsider)
	return fixture
}

func (f *agentRoutesFixture) plant(t *testing.T, sight *routedrives.SightFixture) {
	t.Helper()
	rig := sight.Rig
	apitest.SeedExec(t, rig.Database, "place the agents", `insert into session_projects (session_id, project_key) values ($1, $2), ($3, $4)`,
		privateAgent, apitest.SightHidden, publicAgent, apitest.SightSeen)
	apitest.SeedExec(t, rig.Database, "name the private issue", `update issues set title = $2 where key = $1`, sight.Hidden.Issue, plantedWord+" issue title")
	apitest.SeedExec(t, rig.Database, "name the private document", `update artifacts set name = $2 where id = $1`, sight.Hidden.Document, plantedWord+"-notes.md")
	first := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v1/agents/"+publicAgent+"/answers", nil, "alice")
	f.cursor = apitest.DecodeBody[displaymodel.SessionAnswersResponse](t, apitest.WantStatus(t, "read the first cursor", first, http.StatusOK)).Cursor

	for agent, word := range map[string]string{privateAgent: plantedWord, publicAgent: openWord} {
		uploaded := apitest.MultipartRequest(t, rig.Handler, "/api/v1/agents/"+agent+"/artifacts",
			map[string]string{"name": word + ".txt"}, word+".txt", "text/plain", []byte(word+" text"), "alice")
		f.files[agent] = apitest.DecodeBody[documents.ArtifactUploadResponseForTest](t, apitest.WantStatus(t, "upload a file to "+agent, uploaded, http.StatusCreated)).Artifact.ID
		sent := apitest.PostAgentMessage(t, rig.Handler, agent, map[string]any{"body": word + " message", "delivery": "btw"}, "alice")
		direct := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "send "+agent+" a message", sent, http.StatusCreated)).ID
		if agent == privateAgent {
			f.message = direct
			for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
				apitest.WantStatus(t, login+"'s reply to a block", f.replyToBlock(t, rig.Handler, login), http.StatusCreated)
			}
		}
		f.deliver(t, sight, agent, direct, word+" reply")
	}
	sent := apitest.PostAgentMessage(t, rig.Handler, privateAgent, map[string]any{"body": plantedWord + " own message", "delivery": "btw"}, apitest.SightControl)
	own := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "send the private agent its member's message", sent, http.StatusCreated)).ID
	f.deliver(t, sight, privateAgent, own, plantedWord+" own reply")
	privateWriter := fmt.Sprintf(`{"kind":"session","id":%q,"project":%q}`, privateAgent, apitest.SightHidden)
	apitest.SeedExec(t, rig.Database, "a file of the public agent that the private one made", `
		with version as (update artifact_versions set authors = jsonb_build_array($2::jsonb) where artifact_id = $1)
		update artifacts set created_by = $2::jsonb where id = $1`, f.files[publicAgent], privateWriter)
	for _, agent := range []string{privateAgent, publicAgent} {
		f.plantOnIssue(t, sight, agent, sight.Hidden.Issue, plantedWord+" issue")
		f.plantPosts(t, sight, agent, nil, &sight.Hidden.Document, plantedWord+" document")
		file := f.files[privateAgent]
		f.plantPosts(t, sight, agent, nil, &file, plantedWord+" file")
	}
	f.plantOnIssue(t, sight, publicAgent, sight.Seen.Issue, openWord+" issue")
	f.plantOnIssue(t, sight, privateAgent, sight.Seen.Issue, plantedWord+" public issue")
	file := f.files[publicAgent]
	f.plantPosts(t, sight, publicAgent, nil, &file, openWord+" file")
	(&testserver.AnswersFixture{Database: rig.Database}).CatchUpAnswers(t)
}

func (f *agentRoutesFixture) replyToBlock(t *testing.T, handler http.Handler, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v1/agents/"+privateAgent+"/messages", map[string]any{
		"body": "On your block", "delivery": "btw", "in_reply_to": f.message, "in_reply_to_block": "b1",
	}, login, keyFor("block-reply", login))
}

func (f *agentRoutesFixture) deliver(t *testing.T, sight *routedrives.SightFixture, agent, message, reply string) {
	t.Helper()
	apitest.SeedExec(t, sight.Rig.Database, "a taken attempt of a message", `
		insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state) values ($1, 'session:' || $2, 2, 'btw', $2, 'sent')`, message, agent)
	apitest.SeedExec(t, sight.Rig.Database, "the agent's reply", `
		insert into comments (issue_key, direct_session_id, reply_to, answers, author, body)
		select issue_key, direct_session_id, id, id, jsonb_build_object('kind', 'session', 'id', $2::text), $3::text from comments where id = $1`, message, agent, reply)
}

func (f *agentRoutesFixture) plantOnIssue(t *testing.T, sight *routedrives.SightFixture, agent, issue, words string) {
	t.Helper()
	f.plantPosts(t, sight, agent, &issue, nil, words)
	message := apitest.CreateIssueMessage(t, sight.Rig.Handler, issue, map[string]any{
		"body": words + " message", "target": "session:" + agent, "delivery": "btw",
	}, "alice")
	f.deliver(t, sight, agent, message.ID, words+" reply")
}

func (f *agentRoutesFixture) plantPosts(t *testing.T, sight *routedrives.SightFixture, agent string, issue, artifact *string, words string) {
	t.Helper()
	apitest.SeedExec(t, sight.Rig.Database, words+" posts delivered to "+agent, `
		with answered as (
			insert into asks (issue_key, artifact_id, author, question, state, answer)
			values ($1, $2::uuid, jsonb_build_object('kind', 'session', 'id', $3::text), $4::text || ' question', 'answered',
				jsonb_build_object('user', 'alice', 'text', $4::text || ' answer', 'at', now())) returning *
		), declined as (
			insert into asks (issue_key, artifact_id, author, question, state, resolution)
			values ($1, $2::uuid, jsonb_build_object('kind', 'session', 'id', $3::text), $4::text || ' declined question', 'resolved',
				jsonb_build_object('kind', 'declined', 'reason', $4::text || ' decline', 'actor', '{"kind":"user","id":"alice"}'::jsonb, 'at', now())) returning *
		), said as (
			insert into comments (issue_key, artifact_id, author, body)
			values ($1, $2::uuid, '{"kind":"user","id":"alice"}', $4::text || ' comment') returning *
		), written as (
			insert into events (issue_key, artifact_id, seq, type, actor, payload, notify)
			select $1, $2::uuid, coalesce((select max(seq) from events where issue_key = $1 or artifact_id = $2::uuid), 0) + number, kind,
				'{"kind":"user","id":"alice"}', payload, true
			from (
				select 1000 as number, 'ask.answered' as kind, to_jsonb(answered) as payload from answered
				union all
				select 1001, 'ask.resolved', to_jsonb(declined) from declined
				union all
				select 1002, 'comment.created', to_jsonb(said) from said
			) written
			returning id
		)
		insert into event_delivery_state (id, published_at, published_destinations) select id, now(), array[$5::text] from written`, issue, artifact, agent, words, contracts.LegacyAgentSubject(agent))
}

func (f *agentRoutesFixture) get(t *testing.T, path, login string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, f.Rig.Handler, http.MethodGet, path, nil, login)
}

func (f *agentRoutesFixture) post(t *testing.T, path, login, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, f.Rig.Handler, http.MethodPost, path, body, login, key)
}

func (f *agentRoutesFixture) patch(t *testing.T, path, login, key string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, f.Rig.Handler, http.MethodPatch, path, body, login, key)
}

func keyFor(parts ...string) string {
	return strings.NewReplacer("/", ".", "@", ".").Replace(strings.Join(parts, "-"))
}

var perRequestValues = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}|\d{4}-\d\d-\d\dT[0-9:.]+Z`)

func requireAnswersAsUnknown(t *testing.T, what string, private, unknown *httptest.ResponseRecorder) {
	t.Helper()
	if strings.Contains(private.Body.String(), plantedWord) {
		t.Errorf("%s: the answer names the private agent's words: %d %s", what, private.Code, private.Body)
	}
	got, want := perRequestValues.ReplaceAllString(private.Body.String(), "<value>"), perRequestValues.ReplaceAllString(unknown.Body.String(), "<value>")
	if private.Code != unknown.Code || got != want {
		t.Errorf("%s: got %d %s for the private agent and %d %s for one nobody knows, want one answer",
			what, private.Code, private.Body, unknown.Code, unknown.Body)
	}
}

func TestAPrivateProjectsAgentReadsToAnOutsiderAsOneNobodyKnows(t *testing.T) {
	t.Parallel()
	f := newAgentRoutesFixture(t)
	posts := func(places ...string) []string {
		var words []string
		for _, place := range places {
			for _, kind := range []string{" question", " answer", " declined question", " decline", " comment"} {
				words = append(words, place+kind)
			}
		}
		return words
	}
	messages := func(word string) []string {
		return []string{word + " message", word + " reply", word + " issue message", word + " issue reply"}
	}
	private := append(posts(plantedWord+" issue", plantedWord+" document", plantedWord+" file"),
		plantedWord+" issue message", plantedWord+" issue title", plantedWord+"-notes.md")
	privateMessages := append(messages(plantedWord), plantedWord+" own message", plantedWord+" own reply",
		plantedWord+" public issue message", plantedWord+" public issue reply")
	privateAnswers := append(slices.Concat(private, posts(plantedWord+" public issue")),
		plantedWord+" message", plantedWord+" own message", plantedWord+" public issue message", `"total":16`)
	publicAnswers := append(posts(openWord+" issue", openWord+" file"), openWord+" message", openWord+" issue message")
	const (
		privateSlug = "/artifacts/" + plantedWord + "-txt"
		publicSlug  = "/artifacts/" + openWord + "-txt"
	)
	reads := []struct {
		path, of, unknown string
		hidden, open      []string
		outsiderHolds     string
	}{
		{"/api/v1/agents/%s/messages", privateAgent, unknownAgent, privateMessages, nil, ""},
		{"/api/v2/agents/%s/messages", privateAgent, unknownAgent, append(slices.Clone(privateMessages), `"total":4`), nil, `"total":0`},
		{"/api/v1/agents/%s/messages", publicAgent, "", []string{plantedWord + " issue message", plantedWord + " issue reply"}, messages(openWord), ""},
		{"/api/v2/agents/%s/messages", publicAgent, "", []string{plantedWord + " issue message", plantedWord + " issue reply", `"total":3`}, messages(openWord), `"total":2`},
		{"/api/v1/agents/%s/answers", privateAgent, unknownAgent, privateAnswers, nil, `"total":0`},
		{"/api/v2/agents/%s/answers", privateAgent, unknownAgent, privateAnswers, nil, `"total":0`},
		{"/api/v1/agents/%s/answers?after=" + f.cursor, privateAgent, unknownAgent, append(slices.Clone(private), plantedWord+" message", plantedWord+" own message"), nil, `"removed":[]`},
		{"/api/v1/agents/%s/answers", publicAgent, "", append(slices.Clone(private), `"total":18`), publicAnswers, `"total":8`},
		{"/api/v2/agents/%s/answers", publicAgent, "", append(slices.Clone(private), `"total":18`), publicAnswers, `"total":8`},
		{"/api/v1/agents/%s/answers?after=" + f.cursor, publicAgent, "", private, publicAnswers, `"removed":[]`},
		{"/api/v1/agents/%s/artifacts", privateAgent, unknownAgent, []string{plantedWord + ".txt"}, nil, ""},
		{"/api/v2/agents/%s/artifacts", privateAgent, unknownAgent, []string{plantedWord + ".txt", `"total":1`}, nil, `"total":0`},
		{"/api/v1/agents/%s" + privateSlug, privateAgent, unknownAgent, []string{plantedWord + ".txt"}, nil, ""},
		{"/api/v2/agents/%s/artifacts?slug=" + plantedWord + "-txt", privateAgent, unknownAgent, []string{plantedWord + ".txt"}, nil, ""},
		{"/api/v2/artifacts/%s", f.files[privateAgent], uuid.NewString(), []string{plantedWord + ".txt"}, nil, ""},
		{"/api/v2/artifacts/%s/versions", f.files[privateAgent], uuid.NewString(), []string{`"number":1`}, nil, ""},
		{"/api/v1/agents/%s" + privateSlug + "/versions/1", privateAgent, unknownAgent, []string{plantedWord + " text"}, nil, ""},
		{"/api/v2/artifacts/%s/versions/1", f.files[privateAgent], uuid.NewString(), []string{plantedWord + " text"}, nil, ""},
		{"/api/v1/agents/%s/artifacts", publicAgent, "", []string{privateAgent}, []string{openWord + ".txt"}, ""},
		{"/api/v2/agents/%s/artifacts", publicAgent, "", []string{privateAgent}, []string{openWord + ".txt"}, `"total":1`},
		{"/api/v1/agents/%s" + publicSlug, publicAgent, "", []string{privateAgent}, []string{openWord + ".txt"}, ""},
		{"/api/v2/agents/%s/artifacts?slug=" + openWord + "-txt", publicAgent, "", []string{privateAgent}, []string{openWord + ".txt"}, ""},
		{"/api/v2/artifacts/%s", f.files[publicAgent], "", []string{privateAgent}, []string{openWord + ".txt"}, ""},
		{"/api/v2/artifacts/%s/versions", f.files[publicAgent], "", []string{privateAgent}, []string{`"number":1`}, ""},
		{"/api/v1/agents/%s" + publicSlug + "/versions/1", publicAgent, "", nil, []string{openWord + " text"}, ""},
		{"/api/v2/artifacts/%s/versions/1", f.files[publicAgent], "", nil, []string{openWord + " text"}, ""},
		{"/api/v1/agents/%s/stream/history?before=cursor", privateAgent, unknownAgent, []string{plantedWord + " turn"}, nil, ""},
		{"/api/v2/agents/%s/stream/history?before=cursor", privateAgent, unknownAgent, []string{plantedWord + " turn"}, nil, ""},
		{"/api/v1/agents/%s/stream/history?before=cursor", publicAgent, "", nil, []string{openWord + " turn"}, ""},
		{"/api/v2/agents/%s/stream/history?before=cursor", publicAgent, "", nil, []string{openWord + " turn"}, ""},
		{"/api/v1/agents/states?id=%s", privateAgent, unknownAgent, []string{plantedWord + " title", "/w/" + plantedWord, "private-pod"}, nil, ""},
		{"/api/v2/agents/states?id=%s", privateAgent, unknownAgent, []string{plantedWord + " title", "/w/" + plantedWord, "private-pod"}, nil, ""},
		{"/api/v1/agents/states?id=%s", publicAgent, "", []string{"legion-hidden-tester"}, []string{openWord + " title", "legion-seen-tester"}, ""},
		{"/api/v2/agents/states?id=%s", publicAgent, "", []string{"legion-hidden-tester"}, []string{openWord + " title", "legion-seen-tester"}, ""},
		{"/api/v1/agents/pods?id=%s", privateAgent, unknownAgent, []string{privateAgent, "private-pod"}, nil, ""},
		{"/api/v2/agents/pods?id=%s", privateAgent, unknownAgent, []string{privateAgent, "private-pod"}, nil, ""},
		{"/api/v1/agents/pods?id=%s", publicAgent, "", nil, []string{publicAgent, "public-pod"}, ""},
		{"/api/v2/agents/pods?id=%s", publicAgent, "", nil, []string{publicAgent, "public-pod"}, ""},
	}
	requireHolds := func(t *testing.T, who string, answer *httptest.ResponseRecorder, words []string) {
		t.Helper()
		for _, word := range words {
			if answer.Code != http.StatusOK || !strings.Contains(answer.Body.String(), word) {
				t.Errorf("%s got %d %s, want 200 holding %q", who, answer.Code, answer.Body, word)
			}
		}
	}
	caller := testserver.NewBrokerCaller(t)
	const membersAgentsToken, privateAgentsToken = "the-token-of-a-members-agent", "the-private-agents-token"
	narrowed, own := apitest.PersonScopedTokenAnswer(caller.Jkt), apitest.LiveNamedToken(caller.Jkt)
	narrowed.Person, narrowed.Session, narrowed.Projects = apitest.SightControl, memberAgent, []string{apitest.SightSeen}
	own.Person, own.Session, own.Projects = apitest.SightControl, privateAgent, []string{apitest.SightHidden}
	f.Rig.Broker.Says(membersAgentsToken, narrowed)
	f.Rig.Broker.Says(privateAgentsToken, own)
	const privateAgentsPublicToken = "the-private-agents-token-for-the-public-project"
	own.Projects = []string{apitest.SightSeen}
	f.Rig.Broker.Says(privateAgentsPublicToken, own)
	presenting := func(t *testing.T, token, path string) *httptest.ResponseRecorder {
		t.Helper()
		return f.Rig.Serve(caller.Presenting(t, http.MethodGet, path, token, nil))
	}
	outsiders := map[string]func(*testing.T, string) *httptest.ResponseRecorder{
		"the outsider": func(t *testing.T, path string) *httptest.ResponseRecorder {
			t.Helper()
			return f.get(t, path, apitest.SightOutsider)
		},
		"a member's agent whose token lists the public project alone": func(t *testing.T, path string) *httptest.ResponseRecorder {
			t.Helper()
			return presenting(t, membersAgentsToken, path)
		},
	}
	for _, read := range reads {
		path := fmt.Sprintf(read.path, read.of)
		t.Run(path, func(t *testing.T) {
			requireHolds(t, "a member of the project", f.get(t, path, apitest.SightControl), slices.Concat(read.hidden, read.open))
			for who, get := range outsiders {
				answer := get(t, path)
				for _, word := range slices.Concat(read.hidden, []string{plantedWord}) {
					if strings.Contains(answer.Body.String(), word) {
						t.Errorf("the answer to %s holds %q: %s", who, word, answer.Body)
					}
				}
				requireHolds(t, who, answer, read.open)
				if read.outsiderHolds != "" {
					requireHolds(t, who, answer, []string{read.outsiderHolds})
				}
				if read.unknown != "" {
					requireAnswersAsUnknown(t, who+" on "+path, answer, get(t, fmt.Sprintf(read.path, read.unknown)))
				}
			}
		})
	}

	t.Run("the agent reads its own", func(t *testing.T) {
		for path, words := range map[string][]string{
			"/api/v2/agents/" + privateAgent + "/answers":                                privateAnswers,
			"/api/v2/agents/" + privateAgent + "/artifacts?slug=" + plantedWord + "-txt": {plantedWord + ".txt"},
			"/api/v1/agents/" + privateAgent + privateSlug:                               {plantedWord + ".txt"},
		} {
			requireHolds(t, "the agent on "+path, presenting(t, privateAgentsToken, path), words)
		}
		for _, version := range []string{"/api/v1", "/api/v2"} {
			path := version + "/agents/" + privateAgent + "/answers"
			answer := presenting(t, privateAgentsPublicToken, path)
			requireHolds(t, "the agent with a token for the public project on "+path, answer, []string{plantedWord + " message", plantedWord + " file comment"})
			if strings.Contains(answer.Body.String(), plantedWord+" issue comment") {
				t.Errorf("%s answers a token for the public project with a comment on the private issue: %s", path, answer.Body)
			}
		}
	})

	t.Run("a personal token of another person reads the answers", func(t *testing.T) {
		const othersAgent = "0b7f3c52-5f0e-4d1b-9c39-6a4f2f3f8a05"
		apitest.SeedExec(t, f.Rig.Database, "tie a visible agent to another person", `insert into session_owners (session_id, login) values ($1, $2)`,
			othersAgent, apitest.SightControl)
		token := apitest.MintPersonalToken(t, f.Rig.Handler, apitest.SightOutsider, "answers-of-another", []string{model.ScopeIssueCreate}).Token
		for _, path := range []string{"/api/v1/agents/%s/answers", "/api/v1/agents/%s/answers?after=" + f.cursor, "/api/v2/agents/%s/answers"} {
			get := func(agent string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.BearerTokenRequest(t, f.Rig.Handler, http.MethodGet, fmt.Sprintf(path, agent), token, nil)
			}
			unknown := apitest.WantStatus(t, "an agent nobody knows on "+path, get(unknownAgent), http.StatusOK)
			requireAnswersAsUnknown(t, "another person's token on "+path, get(privateAgent), unknown)
			refused := apitest.WantStatus(t, "a visible agent of another person on "+path, get(othersAgent), http.StatusForbidden)
			if !strings.Contains(refused.Body.String(), "ACTOR_SESSION_MISMATCH") {
				t.Errorf("%s refuses a visible agent of another person with %s, want ACTOR_SESSION_MISMATCH", path, refused.Body)
			}
		}
	})

	t.Run("a token with the person scope reads the answers while no session's owner can be read", func(t *testing.T) {
		token := apitest.MintPersonalToken(t, f.Rig.Handler, apitest.SightOutsider, "answers-without-owners", []string{model.ScopePerson}).Token
		apitest.SeedExec(t, f.Rig.Database, "take the read of the owners away",
			`alter function public.dispatch_session_of_another(text, text) rename to dispatch_session_of_another_away`)
		defer apitest.SeedExec(t, f.Rig.Database, "give the read of the owners back",
			`alter function public.dispatch_session_of_another_away(text, text) rename to dispatch_session_of_another`)
		for _, path := range []string{"/api/v1/agents/%s/answers", "/api/v1/agents/%s/answers?after=" + f.cursor, "/api/v2/agents/%s/answers"} {
			get := func(agent string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.BearerTokenRequest(t, f.Rig.Handler, http.MethodGet, fmt.Sprintf(path, agent), token, nil)
			}
			unknown := apitest.WantStatus(t, "an agent nobody knows on "+path, get(unknownAgent), http.StatusInternalServerError)
			requireAnswersAsUnknown(t, "the token on "+path, get(privateAgent), unknown)
		}
	})

	t.Run("an agent's report that names another agent in its body", func(t *testing.T) {
		token := apitest.MintPersonalToken(t, f.Rig.Handler, apitest.SightOutsider, "report-for-another", []string{}).Token
		report := func(named string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.BearerTokenRequest(t, f.Rig.Handler, http.MethodPut, "/api/v2/agents/"+publicAgent+"/unsubscribe-requests/dispatch-1/report", token,
				map[string]any{"actor": apitest.NamedSession(named)})
		}
		unknown := report(unknownAgent)
		if unknown.Code != http.StatusForbidden || !strings.Contains(unknown.Body.String(), "SESSION_SCOPE") {
			t.Errorf("a report for an agent nobody knows answers %d %s, want 403 SESSION_SCOPE", unknown.Code, unknown.Body)
		}
		requireAnswersAsUnknown(t, "a report for the private agent", report(privateAgent), unknown)
	})

	t.Run("while every project is public", func(t *testing.T) {
		f.HiddenNoLonger(t)
		for _, read := range reads {
			path := fmt.Sprintf(read.path, read.of)
			requireHolds(t, "everyone on "+path, f.get(t, path, apitest.SightOutsider), slices.Concat(read.hidden, read.open))
		}
	})
}

func TestAWriteToAPrivateProjectsAgentAnswersAnOutsiderAsForOneNobodyKnows(t *testing.T) {
	t.Parallel()
	f := newAgentRoutesFixture(t)
	api.ServerDepsForTest(f.Rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: f.Rig.Database}, ids)
	}
	const attempt = `does not advertise btw`
	t.Run("a repeated reply that names a block", func(t *testing.T) {
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
			repeated := apitest.WantStatus(t, login+"'s repeat", f.replyToBlock(t, f.Rig.Handler, login), http.StatusCreated)
			if shows := strings.Contains(repeated.Body.String(), plantedWord+" message"); !apitest.Replayed(repeated) || shows != (login == apitest.SightControl) {
				t.Errorf("%s's repeat shows the private block: %t: %v %s", login, shows, repeated.Header(), repeated.Body)
			}
			if login == apitest.SightOutsider && strings.Contains(repeated.Body.String(), plantedWord) {
				t.Errorf("the outsider's repeat names the private agent's words: %s", repeated.Body)
			}
		}
	})
	for _, version := range []string{"/api/v1", "/api/v2"} {
		messages := version + "/agents/%s/messages"
		t.Run("POST "+messages, func(t *testing.T) {
			send := func(agent, login string) *httptest.ResponseRecorder {
				t.Helper()
				return apitest.WantStatus(t, "send "+agent+" a message", f.post(t, fmt.Sprintf(messages, agent), login,
					keyFor(version, login, agent), map[string]any{"body": "A question from " + login, "delivery": "btw"}), http.StatusCreated)
			}
			if member := send(privateAgent, apitest.SightControl).Body.String(); !strings.Contains(member, attempt) {
				t.Errorf("a member's send answers %s, want the settled attempt with its reason", member)
			}
			private, unknown := send(privateAgent, apitest.SightOutsider), send(unknownAgent, apitest.SightOutsider)
			requireAnswersAsUnknown(t, "the first send", private, unknown)
			toPrivate, toUnknown := apitest.DecodeBody[model.Message](t, private), apitest.DecodeBody[model.Message](t, unknown)
			if len(toPrivate.Deliveries) != 1 || toPrivate.Deliveries[0].State != model.DeliveryStatePending {
				t.Errorf("the outsider's send answers the attempts %+v, want one pending", toPrivate.Deliveries)
			}
			testserver.AwaitIntentsSettled(t, f.Rig.Database, toPrivate.ID, toUnknown.ID)
			var settled string
			if err := f.Rig.Database.Pool.QueryRow(t.Context(), `select coalesce(error, '') from comment_deliveries where comment_id = $1 and attempt = 1`, toPrivate.ID).Scan(&settled); err != nil {
				t.Fatalf("read the settled attempt: %v", err)
			}
			if !strings.Contains(settled, attempt) {
				t.Fatalf("the settled attempt's error is %q, want the reason that the outsider may not read", settled)
			}
			private, unknown = send(privateAgent, apitest.SightOutsider), send(unknownAgent, apitest.SightOutsider)
			if !apitest.Replayed(private) || !apitest.Replayed(unknown) {
				t.Fatalf("the repeats were not replayed: %v and %v", private.Header(), unknown.Header())
			}
			requireAnswersAsUnknown(t, "the repeated send", private, unknown)
			requireAnswersAsUnknown(t, "the sent message",
				f.get(t, version+"/messages/"+toPrivate.ID, apitest.SightOutsider), f.get(t, version+"/messages/"+toUnknown.ID, apitest.SightOutsider))
			testserver.SafeHorizon(t, f.Rig.Served)
			for _, list := range []string{"/messages", "/artifacts", "/answers", "/answers?after=" + f.cursor} {
				if version == "/api/v2" && strings.Contains(list, "after=") {
					continue
				}
				read := func(agent string) *httptest.ResponseRecorder {
					t.Helper()
					return apitest.WantStatus(t, "the outsider's list"+list, f.get(t, version+"/agents/"+agent+list, apitest.SightOutsider), http.StatusOK)
				}
				requireAnswersAsUnknown(t, "the outsider's list"+list+" after their own message", read(privateAgent), read(unknownAgent))
			}

			reply := func(agent, login, parent string) *httptest.ResponseRecorder {
				return f.post(t, fmt.Sprintf(messages, agent), login, uuid.NewString(), map[string]any{"body": "A reply", "delivery": "btw", "in_reply_to": parent})
			}
			apitest.WantStatus(t, "a member's reply in the private agent's conversation", reply(privateAgent, apitest.SightControl, f.message), http.StatusCreated)
			refused := reply(privateAgent, apitest.SightOutsider, f.message)
			requireAnswersAsUnknown(t, "a reply in the private agent's conversation", refused, reply(unknownAgent, apitest.SightOutsider, uuid.NewString()))
			if refused.Code != http.StatusBadRequest {
				t.Errorf("the outsider's reply answers %d %s, want 400", refused.Code, refused.Body)
			}

			own := send(publicAgent, apitest.SightOutsider)
			if listed := f.get(t, fmt.Sprintf(messages, publicAgent), apitest.SightOutsider).Body.String(); !strings.Contains(listed, apitest.DecodeBody[model.Message](t, own).ID) {
				t.Errorf("a person's list with an agent they see lacks their own message: %s", listed)
			}
			if attempts := apitest.DecodeBody[model.Message](t, own).Deliveries; len(attempts) != 1 || attempts[0].State != model.DeliveryStateSent {
				t.Errorf("a send to an agent the sender sees answers the attempts %+v, want one sent", attempts)
			}
		})

		interrupts := version + "/agents/%s/interrupts"
		t.Run("POST "+interrupts, func(t *testing.T) {
			stop := func(agent, login string) *httptest.ResponseRecorder {
				t.Helper()
				return f.post(t, fmt.Sprintf(interrupts, agent), login, uuid.NewString(), map[string]any{"turn_id": "turn-of-" + login})
			}
			private := stop(privateAgent, apitest.SightOutsider)
			requireAnswersAsUnknown(t, "a stop", private, stop(unknownAgent, apitest.SightOutsider))
			if private.Code != http.StatusConflict || slices.Contains(f.stream.Interrupts(privateAgent), "turn-of-"+apitest.SightOutsider) {
				t.Errorf("the outsider's stop answers %d %s and reached the turns %v, want 409 and none", private.Code, private.Body, f.stream.Interrupts(privateAgent))
			}
			member := apitest.WantStatus(t, "a member's stop", stop(privateAgent, apitest.SightControl), http.StatusOK)
			if !strings.Contains(member.Body.String(), plantedWord+" reason") {
				t.Errorf("a member's stop answers %s, want the agent's reason", member.Body)
			}
		})

		if version == "/api/v2" {
			t.Run("POST /api/v2/agents/{session_id}/rewinds", func(t *testing.T) {
				takeBack := func(agent, login string) *httptest.ResponseRecorder {
					t.Helper()
					return f.post(t, "/api/v2/agents/"+agent+"/rewinds", login, uuid.NewString(), map[string]any{"cursor": "before:1", "seq": 1})
				}
				asked := len(f.stream.TakeBacks(privateAgent))
				private := takeBack(privateAgent, apitest.SightOutsider)
				requireAnswersAsUnknown(t, "a take back", private, takeBack(unknownAgent, apitest.SightOutsider))
				if private.Code != http.StatusConflict || len(f.stream.TakeBacks(privateAgent)) != asked {
					t.Errorf("the outsider's take back answers %d %s and the agent was asked %v, want 409 and nothing", private.Code, private.Body, f.stream.TakeBacks(privateAgent))
				}
				member := apitest.WantStatus(t, "a member's take back", takeBack(privateAgent, apitest.SightControl), http.StatusOK)
				if !strings.Contains(member.Body.String(), plantedWord+" reason") {
					t.Errorf("a member's take back answers %s, want the agent's reason", member.Body)
				}
			})
		}
	}

	t.Run("PATCH /api/v2/agents/{session_id}/settings", func(t *testing.T) {
		set := func(agent, login string) *httptest.ResponseRecorder {
			t.Helper()
			return f.patch(t, "/api/v2/agents/"+agent+"/settings", login, uuid.NewString(), map[string]any{"model": "opus"})
		}
		private := set(privateAgent, apitest.SightOutsider)
		requireAnswersAsUnknown(t, "a setting", private, set(unknownAgent, apitest.SightOutsider))
		if private.Code != http.StatusConflict || len(f.stream.Sets(privateAgent)) != 0 {
			t.Errorf("the outsider's setting answers %d %s and the agent was asked %v, want 409 and nothing", private.Code, private.Body, f.stream.Sets(privateAgent))
		}
		member := apitest.WantStatus(t, "a member's setting", set(privateAgent, apitest.SightControl), http.StatusOK)
		if !strings.Contains(member.Body.String(), plantedWord+" reason") {
			t.Errorf("a member's setting answers %s, want the agent's reason", member.Body)
		}
	})

	t.Run("a repeated send and a repeated stop of an agent that turned private since", func(t *testing.T) {
		type sent struct {
			Deliveries []model.MessageDelivery `json:"deliveries"`
			Recipients model.WriteRecipients   `json:"write_recipients"`
		}
		send := func(version string) *httptest.ResponseRecorder {
			t.Helper()
			return apitest.WantStatus(t, "send the public agent a message on "+version, f.post(t, version+"/agents/"+publicAgent+"/messages", apitest.SightOutsider,
				keyFor(version, "before-and-after"), map[string]any{"body": "Sent while the agent was public", "delivery": "btw"}), http.StatusCreated)
		}
		f.stream.SetInterrupt(publicAgent, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"`+openWord+` reason"}`))
		stop := func(version, login string) *httptest.ResponseRecorder {
			t.Helper()
			return f.post(t, version+"/agents/"+publicAgent+"/interrupts", login, keyFor(version, login, "stop-before-and-after"), map[string]any{"turn_id": "turn-of-the-public-agent"})
		}
		padded := func(login string) *httptest.ResponseRecorder {
			t.Helper()
			return f.post(t, "/api/v2/agents/%20"+publicAgent+"/interrupts", login, keyFor(login, "stop-under-a-padded-id"), map[string]any{"turn_id": "turn-of-the-public-agent"})
		}
		requireKept := func(what string, again *httptest.ResponseRecorder) {
			t.Helper()
			if again.Code != http.StatusOK || !apitest.Replayed(again) || !strings.Contains(again.Body.String(), openWord+" reason") {
				t.Errorf("%s answers %d %v %s, want the kept answer", what, again.Code, again.Header(), again.Body)
			}
		}
		apitest.WantStatus(t, "the outsider stops the public agent under a padded id", padded(apitest.SightOutsider), http.StatusOK)
		requireKept("the same stop repeated while the outsider sees the agent", padded(apitest.SightOutsider))
		versions := []string{"/api/v1", "/api/v2"}
		for _, version := range versions {
			for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
				if first := apitest.WantStatus(t, login+" stops the public agent on "+version, stop(version, login), http.StatusOK); !strings.Contains(first.Body.String(), openWord+" reason") {
					t.Fatalf("%s: the first stop by %s answers %s, want the agent's reason", version, login, first.Body)
				}
			}
			if first := apitest.DecodeBody[sent](t, send(version)); len(first.Recipients.Items) == 0 {
				t.Fatalf("%s: the first answer names the recipients %+v, want the agent", version, first.Recipients)
			}
		}
		apitest.SeedExec(t, f.Rig.Database, "place the public agent in the private project",
			`insert into session_projects (session_id, project_key) values ($1, $2)`, publicAgent, apitest.SightHidden)
		if again := padded(apitest.SightOutsider); !strings.Contains(again.Body.String(), "ANSWER_NOT_KEPT") || strings.Contains(again.Body.String(), openWord) {
			t.Errorf("the outsider's stop repeated under a padded id answers %d %s, want ANSWER_NOT_KEPT without the agent's reason", again.Code, again.Body)
		}
		for _, version := range versions {
			requireKept(version+": a member's repeated stop", stop(version, apitest.SightControl))
			if again := stop(version, apitest.SightOutsider); again.Code != http.StatusOK || !strings.Contains(again.Body.String(), "ANSWER_NOT_KEPT") || strings.Contains(again.Body.String(), openWord) {
				t.Errorf("%s: the outsider's repeated stop answers %d %s, want ANSWER_NOT_KEPT without the agent's reason", version, again.Code, again.Body)
			}
			answer := send(version)
			repeated := apitest.DecodeBody[sent](t, answer)
			if !apitest.Replayed(answer) || repeated.Recipients.Known || len(repeated.Recipients.Items) != 0 {
				t.Errorf("%s: the repeat names the recipients %+v, want none and not known: %v", version, repeated.Recipients, answer.Header())
			}
			if len(repeated.Deliveries) != 1 || repeated.Deliveries[0].State != model.DeliveryStatePending {
				t.Errorf("%s: the repeat answers the attempts %+v, want one pending", version, repeated.Deliveries)
			}
		}
	})
}

func TestARepeatToAnAgentThatTurnedPrivateHoldsBackWhatTheAgentSaid(t *testing.T) {
	t.Parallel()
	f := newAgentRoutesFixture(t)
	f.stream.SetAnswer(publicAgent, &agentstream.Refused{Reason: plantedWord + " reason"})
	f.stream.SetInterrupt(publicAgent, agentstream.Frame(`{"v":1,"outcome":"cannot_stop","reason":"`+plantedWord+` reason"}`))
	stop, setting := map[string]any{"turn_id": "t1"}, map[string]any{"model": "opus"}
	asked := func() int { return len(f.stream.Interrupts(publicAgent)) + len(f.stream.Sets(publicAgent)) }
	type request struct {
		name, method, agent, path string
		body                      map[string]any
		status                    int
	}
	send := func(q request) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, f.Rig.Handler, q.method, fmt.Sprintf(q.path, q.agent), q.body, apitest.SightOutsider, keyFor(strings.ReplaceAll(q.name, " ", "."), q.agent))
	}
	requests := []request{
		{"a stop on v1", http.MethodPost, publicAgent, "/api/v1/agents/%s/interrupts", stop, http.StatusOK},
		{"a stop on v2", http.MethodPost, publicAgent, "/api/v2/agents/%s/interrupts", stop, http.StatusOK},
		{"a setting", http.MethodPatch, publicAgent, "/api/v2/agents/%s/settings", setting, http.StatusOK},
		{"a stop without a turn", http.MethodPost, publicAgent, "/api/v2/agents/%s/interrupts", map[string]any{"turn_id": ""}, http.StatusBadRequest},
	}
	first := map[string]string{}
	for _, q := range requests {
		first[q.name] = apitest.WantStatus(t, q.name, send(q), q.status).Body.String()
	}
	before := asked()
	if before != 3 {
		t.Fatalf("the agent was asked %d times, want 3", before)
	}
	for _, q := range requests {
		if again := send(q); !apitest.Replayed(again) || again.Code != q.status || again.Body.String() != first[q.name] {
			t.Errorf("%s, repeated by somebody who sees the agent, answers %d %s, want the kept %s", q.name, again.Code, again.Body, first[q.name])
		}
	}
	apitest.SeedExec(t, f.Rig.Database, "place the public agent in the private project",
		`insert into session_projects (session_id, project_key) values ($1, $2)`, publicAgent, apitest.SightHidden)
	for _, q := range requests {
		again := send(q)
		if q.status == http.StatusBadRequest {
			if again.Code != q.status || again.Body.String() != first[q.name] {
				t.Errorf("%s answers %d %s after the agent turned private, want the kept %s", q.name, again.Code, again.Body, first[q.name])
			}
			continue
		}
		if again.Code != q.status || !apitest.Replayed(again) || !strings.Contains(again.Body.String(), "ANSWER_NOT_KEPT") || strings.Contains(again.Body.String(), plantedWord) {
			t.Errorf("%s, repeated after the agent turned private, answers %d %v %s, want ANSWER_NOT_KEPT at %d without the agent's words",
				q.name, again.Code, again.Header(), again.Body, q.status)
		}
	}
	if after := asked(); after != before {
		t.Errorf("the repeats asked the agent %d times more", after-before)
	}
}

func TestARefusedMentionOfAPrivateProjectsAgentDoesNotTellItsTitle(t *testing.T) {
	t.Parallel()
	f := newAgentRoutesFixture(t)
	on := "/issues/" + f.Seen.Issue
	comment := apitest.DecodeMentionedComment(t, apitest.WantStatus(t, "a member's comment that mentions the private agent",
		f.post(t, "/api/v1"+on+"/comments", apitest.SightControl, uuid.NewString(), map[string]any{
			"body": "Is it done?", "mentions": []map[string]any{{"target": "session:" + privateAgent}}, "delivery": "btw",
		}), http.StatusCreated))
	if settled := testserver.SettledCommentDeliveries(t, f.Rig.Database, comment.ID); len(settled) != 1 || settled[0].State != model.DeliveryStateFailed {
		t.Fatalf("the mention settled as %+v, want one failed attempt", settled)
	}
	message := apitest.DecodeBody[model.Message](t, apitest.WantStatus(t, "a member's message at the public issue to the private agent",
		f.post(t, "/api/v1"+on+"/messages", apitest.SightControl, uuid.NewString(), map[string]any{
			"body": "Is it done?", "target": "session:" + privateAgent, "delivery": "btw",
		}), http.StatusCreated)).ID
	if settled := testserver.SettledMessageDelivery(t, f.Rig.Database, message, 1); settled.State != model.DeliveryStateFailed {
		t.Fatalf("the message settled as %+v, want a failed attempt", settled)
	}
	titled := "session " + privateAgent + " (" + plantedWord + " title)"
	unreadable := titled + " sent a delivery mode that cannot be read unambiguously"
	for _, reason := range []struct{ name, stored, shown string }{
		{"as Dispatch writes it", "", titled + " does not advertise btw"},
		{"as an earlier listener wrote it of a mode that it could not read", unreadable, unreadable},
	} {
		t.Run(reason.name, func(t *testing.T) {
			if reason.stored != "" {
				apitest.SeedChange(t, f.Rig.Database, "store the mention's reason", `update comment_deliveries set error = $2, resolve_error = $2 where comment_id = $1`, comment.ID, reason.stored)
				apitest.SeedChange(t, f.Rig.Database, "store the message's reason", `update comment_deliveries set error = $2 where comment_id = $1`, message, reason.stored)
			}
			for _, path := range []string{
				"/api/v1" + on + "/comments", "/api/v2" + on + "/comments", "/api/v2/comments/" + comment.ID,
				"/api/v1" + on + "/messages", "/api/v2" + on + "/message-threads", "/api/v1/messages/" + message, "/api/v2/messages/" + message,
			} {
				for login, shown := range map[string]string{apitest.SightOutsider: contracts.HiddenDeliveryCause, apitest.SightControl: reason.shown} {
					answer := apitest.WantStatus(t, login+"'s read of "+path, f.get(t, path, login), http.StatusOK).Body.String()
					if !strings.Contains(answer, `"error":"`+shown+`"`) || strings.Contains(answer, plantedWord+" title") != (login == apitest.SightControl) {
						t.Errorf("%s tells %s %s, want the error %q, and the title of the private agent for the member alone", path, login, answer, shown)
					}
				}
			}
		})
	}
}

func TestAVersionAnswerLeavesOutAnAuthorOfAProjectTheWriterDoesNotSee(t *testing.T) {
	t.Parallel()
	f := newAgentRoutesFixture(t)
	const route = "/api/v2/artifacts/%s/%s"
	for _, write := range []struct {
		path string
		body map[string]any
	}{
		{fmt.Sprintf(route, f.Seen.Document, "versions"), map[string]any{"summary": "A named version"}},
		{fmt.Sprintf(route, f.Seen.Document, "edits"), map[string]any{
			"summary": "An edit", "ops": []map[string]string{{"op": "insert", "after": "end", "markdown": "One more line."}},
		}},
	} {
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
			t.Run(write.path+" as "+login, func(t *testing.T) {
				apitest.SeedExec(t, f.Rig.Database, "the private agent's edit that no version credits yet", `
					insert into doc_pending_authors (artifact_id, actor_kind, actor_id, actor, written_through)
					values ($1, 'session', $2, jsonb_build_object('kind', 'session', 'id', $2::text, 'project', $3::text, 'proven', true), 0)`,
					f.Seen.Document, privateAgent, apitest.SightHidden)
				answer := f.post(t, write.path, login, uuid.NewString(), write.body)
				if answer.Code/100 != 2 || !strings.Contains(answer.Body.String(), `"authors":[`) {
					t.Fatalf("status=%d body=%s, want a version with its authors", answer.Code, answer.Body)
				}
				if named := strings.Contains(answer.Body.String(), privateAgent); named != (login == apitest.SightControl) {
					t.Errorf("the answer names the private project's author: %t: %s", named, answer.Body)
				}
			})
		}
	}
}
