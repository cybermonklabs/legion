//go:build testhooks

package going_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/going"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testwait"
)

const goingQuestions = "/api/v2/going-requests"

func questionPath(id string) string { return goingQuestions + "/" + id }

func answerOfTheVault() []going.Event {
	return []going.Event{going.Text(privateWords), going.End(1, 1)}
}

func (w goingWorld) ask(t *testing.T, asker goingCaller, project string) string {
	t.Helper()
	asked := asker.send(t, w.rig.Handler, http.MethodPost, goingQuestions, map[string]any{"words": "What is due?", "project": project})
	apitest.RequireTaken(t, asker.name+" asks", asked, http.StatusCreated)
	return w.answered(t, asked)
}

// answered is the id of a question that was taken, once its answer has ended.
func (w goingWorld) answered(t *testing.T, asked *httptest.ResponseRecorder) string {
	t.Helper()
	id := apitest.DecodeBody[struct{ ID string }](t, asked).ID
	testwait.Until(t, "the answer's end", func() (int, bool) {
		ended := w.count(t, `select count(*) from going_request_parts where request_id = $1 and name = 'end'`, id)
		return ended, ended == 1
	})
	return id
}

func TestAnAnswerGoesToTheCredentialThatAskedForIt(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: &fakeAnswerer{frames: answerOfTheVault()}})
	stranger := w.mintToken(t, w.outsider, "the outsider's token that lists the private project, which they never were in", apitest.PrivateTestProject)
	daemon := w.daemonOf(t, "the private project's daemon, whose person never was in it", apitest.UnlistedPerson, apitest.PrivateTestProject)
	const hidden, public = apitest.PrivateTestProject, apitest.BrokerTestProject
	losesOne, loseOne := w.agentThatCanLoseProjects(t, "the agent whose token loses one of its two projects", slices.Sorted(slices.Values([]string{hidden, public})))
	losesAll, loseAll := w.agentThatCanLoseProjects(t, "the agent whose token loses its only project", []string{hidden})
	handler, callers := w.rig.Handler, append(w.ofTheMember(), w.outsider, stranger, losesOne, losesAll, daemon)
	agent, tokens := w.agents[0], w.tokens()
	only := func(callers ...goingCaller) []goingCaller { return callers }

	questions := []struct {
		name                string
		asker               goingCaller
		project             string
		unnamed             bool
		before, after, left []goingCaller
		id                  string
	}{
		{name: "at the sign-in, of every project", asker: w.member, before: only(w.member), after: only(w.member), left: only(w.member)},
		{name: "at the sign-in, of the private project", asker: w.member, project: hidden, before: only(w.member), after: only(w.member)},
		{name: "at the sign-in, of the public project", asker: w.member, project: public, before: only(w.member), after: only(w.member), left: only(w.member)},
		{name: "with a token, of every project", asker: w.hidden, before: tokens, after: only(w.hidden)},
		{name: "with a token that lists only the public project, of every project", asker: w.open, before: tokens, after: only(w.open), left: only(w.open)},
		{name: "with a token whose person never was in the project that it lists, of every project", asker: stranger, before: only(stranger)},
		{name: "with an agent that lists only the public project, of every project", asker: w.agents[1], before: only(w.agents[1]), after: only(w.agents[1]), left: only(w.agents[1])},
		{name: "with a token, of the private project", asker: w.hidden, project: hidden, before: tokens, after: only(w.hidden)},
		{name: "with a token, of the public project", asker: w.open, project: public, before: tokens, after: only(w.open), left: only(w.open)},
		{name: "with the private project's token, of the public project", asker: w.hidden, project: public, before: tokens, after: only(w.hidden), left: only(w.hidden)},
		{name: "with a token that doesn't see its project", asker: w.open, project: hidden, before: tokens},
		{name: "with an agent, of every project", asker: agent, before: only(agent), after: only(agent)},
		{name: "with an agent that loses one of its two projects, of every project", asker: losesOne, before: only(losesOne), after: only(losesOne)},
		{name: "with an agent that loses its only project, of every project", asker: losesAll, before: only(losesAll), after: only(losesAll)},
		{name: "with an agent, of the private project", asker: agent, project: hidden, before: only(agent), after: only(agent)},
		{name: "with the private project's daemon, of every project", asker: daemon, before: only(daemon), after: only(daemon), left: only(daemon)},
		{name: "with the private project's daemon, of the private project", asker: daemon, project: hidden, before: only(daemon), after: only(daemon), left: only(daemon)},
		{name: "at the sign-in, stored without its asker", asker: w.member, unnamed: true, before: only(w.member), after: only(w.member), left: only(w.member)},
		{name: "with a token, stored without its asker", asker: w.hidden, unnamed: true, before: tokens},
		{name: "with an agent, stored without its asker", asker: agent, unnamed: true, before: only(agent), after: only(agent)},
	}
	for at := range questions {
		asked := &questions[at]
		asked.id = w.ask(t, asked.asker, asked.project)
		byToken := slices.ContainsFunc(append(tokens, stranger), func(token goingCaller) bool { return token.name == asked.asker.name })
		if named := w.count(t, `select count(asked_by) from going_requests where id = $1::uuid`, asked.id) == 1; named != byToken {
			t.Errorf("the row of a question asked %s names its asker: %t, want %t", asked.name, named, byToken)
		}
		if asked.unnamed {
			apitest.SeedExec(t, w.rig.Database, "the question's row names no asker", `update going_requests set asked_by = null where id = $1::uuid`, asked.id)
		}
	}
	walk := func(when string, anyPrivate bool, readersOf func(at int) []goingCaller) {
		t.Helper()
		for at, asked := range questions {
			for _, caller := range callers {
				may := slices.ContainsFunc(readersOf(at), func(reader goingCaller) bool { return reader.name == caller.name })
				for _, route := range []struct {
					method, path string
					body         any
					says         string
				}{
					{http.MethodGet, "/stream", nil, privateWords},
					{http.MethodPut, "/cancellation", map[string]string{}, "cancelled_at"},
				} {
					what := when + ", " + caller.name + " asks " + route.path + " of a question asked " + asked.name
					ask := func(id string) *httptest.ResponseRecorder {
						return caller.send(t, handler, route.method, questionPath(id)+route.path, route.body)
					}
					if may {
						requireSaying(t, what, route.says, ask(asked.id))
					} else {
						w.requireAsMissing(t, caller, route.method+" "+route.path, "a question asked "+asked.name+" "+when, asked.id, "GOING_REQUEST_NOT_FOUND", ask)
					}
				}
				// A question of every project can hold any project's words, so its node shows to no personal token then.
				mayByNode := may && !(anyPrivate && asked.project == "" && slices.ContainsFunc(tokens, func(token goingCaller) bool { return token.name == caller.name }))
				for _, version := range []string{"/api/v1", "/api/v2"} {
					answer := caller.send(t, handler, http.MethodGet, version+"/references?from=dispatch://interaction/"+asked.id, nil)
					if says := strings.Contains(answer.Body.String(), privateWords); says != mayByNode {
						t.Errorf("%s, %s reads the node of a question asked %s on %s: %d, with its answer %t, want %t: %s",
							when, caller.name, asked.name, version, answer.Code, says, mayByNode, answer.Body)
					}
				}
			}
		}
	}
	walk("while every project is public", false, func(at int) []goingCaller { return questions[at].before })
	w.rig.MakePrivate(t)
	walk("once a project is private", true, func(at int) []goingCaller { return questions[at].after })
	w.takeTheMemberOff(t)
	loseOne(public)
	loseAll()
	walk("once the member left the project", true, func(at int) []goingCaller { return questions[at].left })
}

func TestARepeatedQuestionGivesItsAskerTheirWordsAndNoAnswer(t *testing.T) {
	t.Parallel()
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: &fakeAnswerer{frames: answerOfTheVault()}})
	w.rig.MakePrivate(t)
	question := map[string]any{"words": "What is due outside any project?"}
	questions := []struct {
		asker   goingCaller
		key, id string
		first   *httptest.ResponseRecorder
	}{{asker: w.hidden}, {asker: w.agents[0]}}
	for at := range questions {
		asked := &questions[at]
		asked.key = uuid.NewString()
		asked.first = w.keyed(t, asked.asker, http.MethodPost, goingQuestions, asked.key, question)
		apitest.RequireTaken(t, asked.asker.name+" asks", asked.first, http.StatusCreated)
		asked.id = w.answered(t, asked.first)
	}
	w.takeTheMemberOff(t)
	for _, asked := range questions {
		again := w.keyed(t, asked.asker, http.MethodPost, goingQuestions, asked.key, question)
		if body := again.Body.String(); again.Code != http.StatusCreated || !apitest.Replayed(again) || body != asked.first.Body.String() ||
			!strings.Contains(body, question["words"].(string)) || strings.Contains(body, privateWords) {
			t.Errorf("%s, whose person left the project, repeats their question: %d (replayed %t) %s, want the kept answer %s", asked.asker.name, again.Code, apitest.Replayed(again), body, asked.first.Body)
		}
		w.requireAsMissing(t, asked.asker, "GET /stream", "their question", asked.id, "GOING_REQUEST_NOT_FOUND", func(id string) *httptest.ResponseRecorder {
			return asked.asker.send(t, w.rig.Handler, http.MethodGet, questionPath(id)+"/stream", nil)
		})
	}
}

// givenAnswerer reads the text of an issue before it answers, as a model is given one, and cites nothing.
type givenAnswerer struct{ issue string }

func (g *givenAnswerer) Run(ctx context.Context, request going.Request, emit func(going.Event) error) error {
	if _, err := request.Bodies(ctx, []going.Hit{{Kind: "issue", ID: g.issue}}); err != nil {
		return err
	}
	for _, event := range answerOfTheVault() {
		if err := emit(event); err != nil {
			return err
		}
	}
	return nil
}

func TestAnAnswerThatWasGivenAHiddenItemIsWithdrawnOnceItsAskerLeft(t *testing.T) {
	t.Parallel()
	answerer := &givenAnswerer{}
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: answerer})
	answerer.issue = w.hiddenIssue
	w.rig.MakePrivate(t)
	question := w.ask(t, w.member, "")
	targets := []string{questionPath(question) + "/stream", "/api/v1/references?from=dispatch://interaction/" + question, "/api/v2/references?from=dispatch://interaction/" + question}
	for _, target := range targets {
		requireSaying(t, "the member at the sign-in reads "+target, privateWords, w.member.send(t, w.rig.Handler, http.MethodGet, target, nil))
	}
	w.takeTheMemberOff(t)
	for _, target := range targets {
		answer := w.member.send(t, w.rig.Handler, http.MethodGet, target, nil)
		requireSaying(t, "who left the project reads "+target+" at the sign-in", contracts.GoingErrorAnswerWithdrawn, answer)
		if strings.Contains(answer.Body.String(), privateWords) {
			t.Errorf("who left the project reads the answer at %s: %s", target, answer.Body)
		}
	}
}

type pausingAnswerer struct{ goOn chan struct{} }

func (p pausingAnswerer) Run(ctx context.Context, _ going.Request, emit func(going.Event) error) error {
	if err := emit(going.Text("While every project is public.")); err != nil {
		return err
	}
	select {
	case <-p.goOn:
	case <-ctx.Done():
		return ctx.Err()
	}
	for _, event := range answerOfTheVault() {
		if err := emit(event); err != nil {
			return err
		}
	}
	return nil
}

func TestAnOpenStreamOfAnAnswerEndsOnceItsReaderMayNotReadIt(t *testing.T) {
	t.Parallel()
	goOn := make(chan struct{})
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: pausingAnswerer{goOn}})
	asked := w.hidden.send(t, w.rig.Handler, http.MethodPost, goingQuestions, map[string]any{"words": "What is due?"})
	apitest.RequireTaken(t, "ask", asked, http.StatusCreated)
	path := questionPath(apitest.DecodeBody[struct{ ID string }](t, asked).ID) + "/stream"
	asker, askerEnded := w.stream(t, w.hidden, path)
	another, anotherEnded := w.stream(t, w.unlisted, path)
	for _, stream := range []*apitest.GoingStreamSink{asker, another} {
		apitest.WaitUntil(t, "the first frame", func() bool { return strings.Contains(stream.Text(), "While every project is public") })
	}
	w.rig.MakePrivate(t)
	close(goOn)
	testwait.Receive(t, "the end of the asker's stream", askerEnded)
	testwait.Receive(t, "the end of the other token's stream", anotherEnded)
	if sent := asker.Text(); !strings.Contains(sent, privateWords) || !strings.Contains(sent, "event: end") {
		t.Errorf("the token that asked is sent %q, want the whole answer", sent)
	}
	if sent := another.Text(); strings.Contains(sent, privateWords) || strings.Contains(sent, "event: end") {
		t.Errorf("a token that did not ask is sent %q after a project turned private, want nothing more", sent)
	}
}

func TestAnOpenStreamOfAnAnswerEndsOnceALimitedMemberLeftItsProject(t *testing.T) {
	t.Parallel()
	goOn := make(chan struct{})
	w := newGoingWorld(t, testserver.TestServerOptions{Answerer: pausingAnswerer{goOn}})
	testserver.SeedMember(t, w.rig.Database, w.rig.Deps, apitest.ListedPerson, "restricted", apitest.BrokerTestProject)
	asked := w.member.send(t, w.rig.Handler, http.MethodPost, goingQuestions, map[string]any{"words": "What is due?", "project": apitest.PrivateTestProject})
	apitest.RequireTaken(t, "ask", asked, http.StatusCreated)
	stream, ended := w.stream(t, w.member, questionPath(apitest.DecodeBody[struct{ ID string }](t, asked).ID)+"/stream")
	apitest.WaitUntil(t, "the first frame", func() bool { return strings.Contains(stream.Text(), "While every project is public") })
	w.takeTheMemberOff(t)
	close(goOn)
	testwait.Receive(t, "the end of the stream", ended)
	if sent := stream.Text(); strings.Contains(sent, privateWords) || strings.Contains(sent, "event: end") {
		t.Errorf("a limited member who left the question's project is sent %q, want nothing more", sent)
	}
}
