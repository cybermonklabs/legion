//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type agentQuestions struct{ asked atomic.Int64 }

func (q *agentQuestions) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "dispatch_agent_standings") {
		q.asked.Add(1)
	}
	return ctx
}

func (q *agentQuestions) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

const (
	agentOfHidden     = "agent-of-the-hidden-project"
	agentOfNoProject  = "agent-of-no-project"
	agentWithoutARow  = "agent-without-a-row"
	agentOfNoSuchName = "agent-of-a-project-nobody-made"
	agentOfTwo        = "agent-that-wrote-in-two-projects"
	agentOfLimited    = "agent-of-a-limited-member"
)

type agentAuthorRig struct {
	*testserver.PrivateProjectRig
	questions *agentQuestions
	issue     string
}

const limitedMember, otherLimitedMember = "carol@example.com", "dan@example.com"

func newAgentAuthorRig(t *testing.T) *agentAuthorRig {
	t.Helper()
	return newAgentAuthorRigOn(t, testserver.TestServerOptions{})
}

func newAgentAuthorRigOn(t *testing.T, serving testserver.TestServerOptions) *agentAuthorRig {
	t.Helper()
	questions := &agentQuestions{}
	serving.Tracer = questions
	rig := &agentAuthorRig{PrivateProjectRig: testserver.NewPrivateProjectRig(t, serving), questions: questions}
	for login, kind := range map[string]string{"bob": "full", limitedMember: "restricted", otherLimitedMember: "restricted"} {
		project := apitest.BrokerTestProject
		if kind == "full" {
			project = ""
		}
		testserver.SeedMember(t, rig.Database, rig.Deps, login, kind, project)
	}
	rig.issue = rig.Issue(t, apitest.BrokerTestProject, "Written by many agents", nil)
	return rig
}

func (rig *agentAuthorRig) token(session, person string, projects ...string) string {
	token := strings.Join(append([]string{"token", session, person}, projects...), "-")
	answer := apitest.LiveNamedToken(rig.Caller.Jkt)
	answer.Session, answer.Person, answer.Projects = session, person, projects
	rig.Broker.Says(token, answer)
	return token
}

func (rig *agentAuthorRig) comment(t *testing.T, session, person string, projects ...string) string {
	t.Helper()
	return testserver.CreatedID(t, rig.Send(t, rig.token(session, person, projects...), http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments",
		map[string]any{"body": "Written by an agent.", "actor": map[string]any{"kind": "session", "id": session}}))
}

func (rig *agentAuthorRig) commentBy(t *testing.T, author string) string {
	t.Helper()
	id := testserver.CreatedID(t, rig.AsPerson(t, http.MethodPost, "/api/v1/issues/"+rig.issue+"/comments", map[string]any{"body": "Written by an agent."}))
	apitest.SeedExec(t, rig.Database, "give the comment its author", `update comments set author = $2::jsonb where id = $1::uuid`, id, author)
	return id
}

// TestAnAgentIsHiddenByItsStoredProjectOrTheOneOnTheActor: Dispatch stands in the place of an agent whose project is
// hidden from the reader, whichever of the two names it. An agent of which neither names a project stays named for a full
// member, and for a limited member only where the actor names that member as its owner.
func TestAnAgentIsHiddenByItsStoredProjectOrTheOneOnTheActor(t *testing.T) {
	t.Parallel()
	rig := newAgentAuthorRig(t)
	const owner = apitest.BrokerTestPerson
	private := rig.Issue(t, apitest.PrivateTestProject, "Where the agent works", nil)
	testserver.CreatedID(t, rig.Send(t, rig.token(agentOfHidden, owner, apitest.PrivateTestProject), http.MethodPost, "/api/v1/issues/"+private+"/comments",
		map[string]any{"body": "At work.", "actor": map[string]any{"kind": "session", "id": agentOfHidden}}))

	const inside, full, limited, otherLimited = "a member of the hidden project", "a full member outside", "carol, a limited member", "dan, another limited member"
	const agentOfTheLimited, itself, namesIt = "the agent of carol", "the hidden agent itself", "a person's token that names the hidden agent"
	everyone := []string{inside, full, limited, otherLimited, agentOfTheLimited, itself, namesIt}
	fullMembers := []string{inside, full, itself, namesIt}
	comments := []struct {
		what, id, agent string
		named           []string
	}{
		{"with a credential of no project", rig.comment(t, agentOfHidden, owner), agentOfHidden, []string{inside, itself}},
		{"with a credential of the public project", rig.comment(t, agentOfHidden, owner, apitest.BrokerTestProject), agentOfHidden, []string{inside, itself}},
		{"by an agent of the public project", rig.comment(t, agentOfTwo, owner, apitest.BrokerTestProject), agentOfTwo, everyone},
		{"by the same agent with the hidden project on the actor", rig.comment(t, agentOfTwo, owner, apitest.PrivateTestProject), agentOfTwo, []string{inside}},
		{"by an agent of no project", rig.comment(t, agentOfNoProject, owner), agentOfNoProject, fullMembers},
		{"by an agent without a stored row", rig.comment(t, agentWithoutARow, owner), agentWithoutARow, fullMembers},
		{"by an agent whose credential names a project that nobody made", rig.commentBy(t, `{"kind":"session","id":"`+agentOfNoSuchName+`","owner":"`+owner+`","project":"NOPE"}`), agentOfNoSuchName, fullMembers},
		{"by an agent of a limited member", rig.comment(t, agentOfLimited, limitedMember), agentOfLimited, []string{inside, full, limited, agentOfTheLimited, itself, namesIt}},
		{"by the daemon of the hidden project", rig.commentBy(t, `{"kind":"session","id":"`+core.LegionDaemonSessionPrefix+apitest.PrivateTestProject+`"}`),
			core.LegionDaemonSessionPrefix + apitest.PrivateTestProject, []string{inside}},
		{"by a person through the hidden agent", rig.commentBy(t, `{"kind":"user","id":"`+owner+`","origin":{"session_title":"The hidden agent","cwd":"/hidden"},
			"act":{"session":"`+agentOfHidden+`","session_proven":true,"token_name":"architect"}}`), agentOfHidden, []string{inside, itself}},
		{"by a limited member through an agent of no known project", rig.commentBy(t, `{"kind":"user","id":"`+limitedMember+`","act":{"session":"`+agentOfNoProject+`","token_name":"architect"}}`),
			agentOfNoProject, []string{inside, full, limited, agentOfTheLimited, itself, namesIt}},
	}
	apitest.SeedExec(t, rig.Database, "take the row of an agent", `delete from agent_sessions where id = $1`, agentWithoutARow)

	personal := apitest.MintPersonalToken(t, rig.Handler, "bob", "architect", nil).Token
	asLogin := func(login string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: login})
		}
	}
	asToken := func(token, query string) func(path string) *httptest.ResponseRecorder {
		return func(path string) *httptest.ResponseRecorder {
			return rig.Send(t, token, http.MethodGet, path+query, nil)
		}
	}
	readers := map[string]func(path string) *httptest.ResponseRecorder{
		inside: asLogin(owner), full: asLogin("bob"), limited: asLogin(limitedMember), otherLimited: asLogin(otherLimitedMember),
		agentOfTheLimited: asToken(rig.token(agentOfLimited, limitedMember), ""),
		itself:            asToken(rig.token(agentOfHidden, "bob"), ""),
		namesIt: func(path string) *httptest.ResponseRecorder {
			return apitest.AgentRequest(t, rig.Handler, http.MethodGet, path+"?session="+agentOfHidden, nil, personal)
		},
	}
	list := "/api/v1/issues/" + rig.issue + "/comments"
	named := func(reader string, comment string) model.Actor {
		t.Helper()
		response := readers[reader](list)
		apitest.RequireTaken(t, reader+" reads the comments", response, http.StatusOK)
		for _, read := range apitest.DecodeBody[[]model.Comment](t, response) {
			if read.ID == comment {
				return read.Author
			}
		}
		t.Fatalf("%s reads no comment %s", reader, comment)
		return model.Actor{}
	}
	rig.questions.asked.Store(0)
	for _, reader := range fullMembers {
		for _, comment := range comments {
			if author := named(reader, comment.id); author.ID != comment.agent && (author.Act == nil || author.Act.Session != comment.agent) {
				t.Errorf("while no project is private, %s reads the comment %s as %+v, want the agent %s", reader, comment.what, author, comment.agent)
			}
		}
	}
	if asked := rig.questions.asked.Load(); asked != 0 {
		t.Errorf("while no project is private, the answers to full members asked about agents %d times, want never", asked)
	}

	rig.MakePrivate(t)
	hidden := model.Actor{Kind: "system", ID: contracts.DispatchHiddenWorkflowActorID}
	for _, reader := range everyone {
		for _, comment := range comments {
			author := named(reader, comment.id)
			var shown bool
			switch {
			case author.Kind == "user":
				shown = author.Act != nil && author.Act.Session == comment.agent
				if author.Act == nil || author.Act.TokenName != "architect" ||
					!shown && (author.Act.Session != hidden.ID || author.Act.SessionProven || author.Origin != nil) {
					t.Errorf("%s reads the comment %s as %+v (act %+v), want an act of Dispatch with the token's name and nothing else", reader, comment.what, author, author.Act)
				}
			default:
				shown = author.ID == comment.agent
				if !shown && (author.Kind != hidden.Kind || author.ID != hidden.ID || author.Owner != nil || author.Project != nil) {
					t.Errorf("%s reads the comment %s as %+v, want Dispatch", reader, comment.what, author)
				}
			}
			if want := slices.Contains(comment.named, reader); shown != want {
				t.Errorf("%s sees the agent of the comment %s: %t, want %t (%+v)", reader, comment.what, shown, want, author)
			}
		}
	}
}

// TestOneQuestionJudgesTheAgentsOfAnAnswer: a list of comments asks once, whether one hidden agent wrote them all or each
// has its own.
func TestOneQuestionJudgesTheAgentsOfAnAnswer(t *testing.T) {
	t.Parallel()
	rig := newAgentAuthorRig(t)
	const agents = 20
	for range agents {
		rig.commentBy(t, `{"kind":"session","id":"`+agentOfHidden+`"}`)
	}
	other := rig.Issue(t, apitest.BrokerTestProject, "Written by one agent each", nil)
	apitest.SeedExec(t, rig.Database, "agents of the hidden project", `insert into agent_sessions (id, project_key, placed_by_broker)
		select case n when 0 then $2 else $2 || '-' || n end, $1, true from generate_series(0, $3::int) n`, apitest.PrivateTestProject, agentOfHidden, agents)
	apitest.SeedExec(t, rig.Database, "a comment of each agent", `insert into comments (issue_key, author, body)
		select $1, jsonb_build_object('kind', 'session', 'id', $2::text || '-' || n), 'Written by an agent.' from generate_series(1, $3::int) n`, other, agentOfHidden, agents)
	rig.MakePrivate(t)
	for _, issue := range []string{rig.issue, other} {
		for _, path := range []string{"/api/v1/issues/" + issue + "/comments", "/api/v2/issues/" + issue + "/comments"} {
			before := rig.questions.asked.Load()
			response := testserver.ListRead(t, rig.Handler, path, apitest.ListReadOptions{Login: "bob"})
			apitest.RequireTaken(t, "GET "+path, response, http.StatusOK)
			if strings.Contains(response.Body.String(), agentOfHidden) || strings.Count(response.Body.String(), `{"kind":"system","id":"dispatch"}`) < agents {
				t.Fatalf("GET %s: want Dispatch in the place of each of the %d agents: %s", path, agents, response.Body)
			}
			if asked := rig.questions.asked.Load() - before; asked != 1 {
				t.Errorf("GET %s asked about its agents %d times, want once", path, asked)
			}
		}
	}
}
