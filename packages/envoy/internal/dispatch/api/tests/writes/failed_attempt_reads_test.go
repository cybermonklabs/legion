//go:build testhooks

package writes_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/listenerwire"
)

var variesByPost = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}|[0-9]{4}-[0-9]{2}-[0-9]{2}T[^"]*|MOVED-[0-9]+|"(seq|id|number)":[0-9]+|"(etag|rank)":"[^"]*"`)

var settledFor = regexp.MustCompile(`"state":.*"target":"[^"]*"|"target":"[^"]*".*"state":`)

type agentPosts struct {
	agent, message, comment string
	reads                   map[string]string
}

func (rig *movedAgentRig) posts(t *testing.T, login, delivery string, agents ...string) []agentPosts {
	t.Helper()
	posted := make([]agentPosts, len(agents))
	for at, agent := range agents {
		created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": "MOVED", "title": "An issue that a limited member writes on", "force": true})
		apitest.RequireTaken(t, "create an issue for "+agent, created, http.StatusCreated)
		issue, target := "/issues/"+decodeRigBody[struct{ Key string }](t, created).Key, "session:"+agent
		write := func(kind string, body map[string]any) string {
			body["body"], body["delivery"] = "To one that may not get it", delivery
			created := rig.Request(t, http.MethodPost, "/api/v1"+issue+"/"+kind, body, identity.UserHeader, login)
			apitest.RequireTaken(t, "write to "+agent, created, http.StatusCreated)
			return decodeRigBody[struct{ ID string }](t, created).ID
		}
		posted[at] = agentPosts{agent: agent, message: write("messages", map[string]any{"target": target}),
			comment: write("comments", map[string]any{"mentions": []map[string]any{{"target": target}, {"target": "session:" + attemptsBeside}}, "under": "dispatch:/" + strings.TrimPrefix(issue, "/issues")})}
		posted[at].reads = map[string]string{
			"/messages": issue + "/messages", "/messages/{id}": "/messages/" + posted[at].message, "/comments": issue + "/comments",
			"/comments/{message}": "/comments/" + posted[at].message, "/comments/{mention}": "/comments/" + posted[at].comment, "/events": issue + "/events",
		}
	}
	return posted
}

func (rig *movedAgentRig) settle(t *testing.T, posted []agentPosts) {
	t.Helper()
	for _, post := range posted {
		rig.awaitTry(t, "the message to "+post.agent, settled, post.message, "session:"+post.agent)
		rig.awaitTry(t, "the mention of "+post.agent, settled, post.comment, "session:"+post.agent)
		rig.awaitTry(t, "the mention beside "+post.agent, settled, post.comment, "session:"+attemptsBeside)
	}
}

func (rig *movedAgentRig) readPosts(t *testing.T, reader string, posted agentPosts) map[string]string {
	t.Helper()
	reads, id := map[string]string{}, posted.agent
	read := func(route, path string) {
		answer := rig.Request(t, http.MethodGet, path, nil, identity.UserHeader, reader)
		apitest.RequireTaken(t, "read what was written to "+id, answer, http.StatusOK)
		body := answer.Body.String()
		if strings.HasSuffix(route, "/events") {
			body = withoutWithheld(t, body)
		}
		reads[route] = strings.ReplaceAll(variesByPost.ReplaceAllString(body, "-"), id, "the-agent")
	}
	for route, path := range posted.reads {
		read("/api/v1"+route, "/api/v1"+path)
		read("/api/v2"+route, "/api/v2"+path)
	}
	read(treeOfFailures, "/api/v2"+strings.TrimSuffix(posted.reads["/comments"], "/comments")+"/tree?view=conversation")
	return reads
}

func withoutWithheld(t *testing.T, page string) string {
	t.Helper()
	list := struct {
		Items []json.RawMessage `json:"items"`
	}{}
	into := any(&list)
	if strings.HasPrefix(page, "[") {
		into = &list.Items
	}
	if err := json.Unmarshal([]byte(page), into); err != nil {
		t.Fatalf("decode the events %s: %v", page, err)
	}
	list.Items = slices.DeleteFunc(list.Items, func(event json.RawMessage) bool {
		return strings.Contains(string(event), `"type":"`+contracts.DispatchWithheldEvent+`"`) || strings.Contains(string(event), `"type":"issue.created"`)
	})
	slices.SortStableFunc(list.Items, func(one, other json.RawMessage) int {
		return strings.Compare(settledFor.FindString(string(one)), settledFor.FindString(string(other)))
	})
	shown, err := json.Marshal(list.Items)
	if err != nil {
		t.Fatalf("encode the events %s: %v", page, err)
	}
	return string(shown)
}

const (
	attemptsNobody, attemptsOwn, attemptsBeside = "ses_nobody", "ses_own", "ses_zz_beside"
	treeOfFailures                              = "/api/v2/tree"
)

var attemptFailures = map[string]string{"btw": listenerwire.NoLoginForPost, "steer": "does not advertise steer"}

func newAttemptReads(t *testing.T, agents map[string]string) (*movedAgentRig, string, func(id string)) {
	t.Helper()
	rig := newMovedAgentRig(t)
	rig.issueKey(t, "An issue of the project that the agents work in now")
	for _, key := range []string{"MOVED", "VEILED"} {
		apitest.RequireTaken(t, "create "+key, rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}), http.StatusCreated)
	}
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "MOVED", "title": "An issue that the agents wrote on"})
	apitest.RequireTaken(t, "create an issue of MOVED", created, http.StatusCreated)
	issue := decodeRigBody[struct{ Key string }](t, created).Key
	testserver.SeedMember(t, rig.database, rig.deps, apitest.SightRestricted, "restricted", "MOVED")
	for id, project := range agents {
		rig.server.RegisterAs(t, rig.present(t, rig.tokenFor(id, project)), id, "The title of "+id, "btw")
	}
	token := apitest.MintListingToken(t, rig.dispatch, apitest.SightRestricted, "a token of the limited member", []string{"MOVED"})
	return rig, issue, func(id string) {
		t.Helper()
		apitest.RequireTaken(t, "write as "+id, apitest.AgentRequest(t, rig.dispatch, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Written as " + id, "actor": apitest.NamedSession(id)}, token), http.StatusCreated)
	}
}

// TestWhatALimitedMemberReadsOfAnAttemptGoesByWhoseTheAgentIs: a limited member writes to agents that did not sign in for them, and each
// attempt fails for a cause of its own. What they read of it is what they read of an attempt to an id that nobody has: a message waits,
// and a mention failed for a reason that they don't get. That also holds for an agent that they named as the writer of a comment of
// theirs, and where the event of a message is an older one, which names no recipient. Controls: of their own agent they read why each attempt failed, and so does a full member of any of them.
func TestWhatALimitedMemberReadsOfAnAttemptGoesByWhoseTheAgentIs(t *testing.T) {
	t.Parallel()
	const limited, left, gone, named, namedNobody = apitest.SightRestricted, "ses_left", "ses_gone", "ses_named", "ses_named_nobody"
	rig, issue, writeAs := newAttemptReads(t, map[string]string{left: "TEST", named: "TEST", attemptsOwn: "TEST"})
	for _, id := range []string{left, gone, attemptsOwn} {
		rig.writes(t, id, rig.tokenFor(id, "MOVED"), issue)
	}
	apitest.SeedExec(t, rig.database, "the limited member's sign-in of their own agent", `insert into session_owners (session_id, login, first_at) values ($1, $2, now() + interval '1 second')`, attemptsOwn, limited)
	writeAs(named)
	writeAs(namedNobody)
	sent := map[string][]agentPosts{}
	for delivery := range attemptFailures {
		sent[delivery] = rig.posts(t, limited, delivery, attemptsNobody, left, gone, named, namedNobody, attemptsOwn)
	}
	for delivery, reason := range attemptFailures {
		posted := sent[delivery]
		rig.settle(t, posted)
		if delivery == "steer" {
			for _, post := range posted {
				apitest.SeedExec(t, rig.database, "the event of an older build, which does not tell whom the message was for", `
					update events set type = 'message.delivery', payload = payload - 'target' - 'comment_id' || jsonb_build_object('message_id', $1::text)
					where type = 'comment.delivery' and payload->>'comment_id' = $1`, post.message)
			}
		}
		asNobody := rig.readPosts(t, limited, posted[0])
		for _, post := range posted[1:5] {
			for route, shown := range rig.readPosts(t, limited, post) {
				state := `"state":"failed"`
				if strings.Contains(route, "message") {
					state = `"state":"queued"`
				}
				if want := asNobody[route]; shown != want || !strings.Contains(shown, state) {
					t.Errorf("%s, sent as %s: the limited member reads of %s\n%s\nand of an id that nobody has\n%s", route, delivery, post.agent, shown, want)
				}
			}
		}
		for who, reads := range map[string]map[string]string{
			"the limited member, of their own agent": rig.readPosts(t, limited, posted[5]),
			"a full member, of the agent that left":  rig.readPosts(t, rigHuman, posted[1]),
		} {
			for route, shown := range reads {
				if !strings.Contains(shown, reason) {
					t.Errorf("%s, sent as %s: %s does not read %q:\n%s", route, delivery, who, reason, shown)
				}
			}
		}
	}
}

// TestALimitedMemberReadsThatAPostReachedAnAgentOfTheirProject: of a message that reached somebody else's agent of their project, a
// limited member reads that it did. An attempt to that agent that failed reads as one to an id that nobody has. Both hold for what
// somebody else sent too. A message that arrived waits for them once the agent has a login for a project that is hidden from them.
func TestALimitedMemberReadsThatAPostReachedAnAgentOfTheirProject(t *testing.T) {
	t.Parallel()
	const limited, running = apitest.SightRestricted, "ses_running"
	rig, issue, _ := newAttemptReads(t, map[string]string{running: "MOVED"})
	rig.writes(t, running, rig.tokenFor(running, "MOVED"), issue)
	arrived, asNobody := rig.posts(t, limited, "btw", running)[0], rig.posts(t, limited, "btw", attemptsNobody)[0]
	others, refused := rig.posts(t, rigHuman, "btw", running)[0], rig.posts(t, rigHuman, "steer", running, attemptsNobody)
	rig.settle(t, append([]agentPosts{arrived, asNobody, others}, refused...))
	requireArrived := func(when string, post agentPosts) {
		t.Helper()
		for route, shown := range rig.readPosts(t, limited, post) {
			if route == treeOfFailures {
				continue
			}
			if arrivals := strings.Count(shown, `"state":"sent"`); arrivals == 0 || strings.HasSuffix(route, "/events") && arrivals != 2 {
				t.Errorf("%s, %s: the limited member reads of the agent that works in their project\n%s\nwant what was sent", route, when, shown)
			}
		}
	}
	want := rig.readPosts(t, limited, refused[1])
	for route, shown := range rig.readPosts(t, limited, refused[0]) {
		if shown != want[route] {
			t.Errorf("%s: the limited member reads of an attempt that failed\n%s\nand of one to an id that nobody has\n%s", route, shown, want[route])
		}
	}
	requireArrived("sent by them", arrived)
	requireArrived("sent by somebody else", others)

	apitest.SeedExec(t, rig.database, "a login of that agent for VEILED", `update agent_sessions set target_project_keys = target_project_keys || 'VEILED'::text where id = $1`, running)
	apitest.SeedExec(t, rig.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.AccessWrite(t, rig.database, "make VEILED private", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'VEILED'`)
		return err
	})
	want = rig.readPosts(t, limited, asNobody)
	for route, shown := range rig.readPosts(t, limited, arrived) {
		if strings.Contains(route, "message") && shown != want[route] || strings.HasSuffix(route, "/comments") && strings.Count(shown, `"state":"queued"`) != 1 ||
			strings.HasSuffix(route, "/events") && strings.Count(shown, `"state":"sent"`) != 1 {
			t.Errorf("%s: the limited member reads of the agent that now has a login for a hidden project\n%s\nand of an id that nobody has\n%s", route, shown, want[route])
		}
	}
}

// TestTheAnswerToADirectMessageTellsALimitedMemberNothingOfSomebodyElsesAgent: a limited member writes directly to an agent of their
// project that somebody else works with, and to an id that nobody has. The first answer is the same for both, and as long as the message
// did not arrive, so is the answer to a repeat, and each read of the conversation. Once it arrived, they read that it did. Controls:
// of their own agent, and as a full member, they read why a message failed.
func TestTheAnswerToADirectMessageTellsALimitedMemberNothingOfSomebodyElsesAgent(t *testing.T) {
	t.Parallel()
	const limited, running = apitest.SightRestricted, "ses_running"
	rig, issue, _ := newAttemptReads(t, map[string]string{running: "MOVED", attemptsOwn: "MOVED"})
	for _, id := range []string{running, attemptsOwn} {
		rig.writes(t, id, rig.tokenFor(id, "MOVED"), issue)
	}
	apitest.SeedExec(t, rig.database, "the limited member's sign-in of their own agent", `insert into session_owners (session_id, login, first_at) values ($1, $2, now() + interval '1 second')`, attemptsOwn, limited)
	shown := func(answer *httptest.ResponseRecorder, agent string) string {
		return strings.ReplaceAll(variesByPost.ReplaceAllString(answer.Body.String(), "-"), agent, "the-agent")
	}
	for _, route := range []string{"/api/v1/agents/%s/messages", "/api/v2/agents/%s/messages", "/api/v2/agents/%s/comments"} {
		for delivery, reason := range attemptFailures {
			send := func(login, agent, key string) *httptest.ResponseRecorder {
				t.Helper()
				request := apitest.RigRequest(t, http.MethodPost, fmt.Sprintf(route, agent), map[string]any{"body": "A direct message", "delivery": delivery}, identity.UserHeader, login)
				request.Header.Set(contracts.IdempotencyKeyHeader, key)
				answer := httptest.NewRecorder()
				rig.dispatch.ServeHTTP(answer, request)
				apitest.RequireTaken(t, "write to "+agent, answer, http.StatusCreated)
				return answer
			}
			settledRepeat := func(login, agent string) (first, repeated *httptest.ResponseRecorder) {
				t.Helper()
				key := uuid.NewString()
				first = send(login, agent, key)
				rig.awaitTry(t, "the message to "+agent, settled, decodeRigBody[struct{ ID string }](t, first).ID, "session:"+agent)
				return first, send(login, agent, key)
			}
			toNobody, againToNobody := settledRepeat(limited, attemptsNobody)
			toAgent, againToAgent := settledRepeat(limited, running)
			if got, want := shown(toAgent, running), shown(toNobody, attemptsNobody); got != want {
				t.Errorf("%s, sent as %s: a message to somebody else's agent answers\n%s\nand one to an id that nobody has\n%s", route, delivery, got, want)
			}
			if delivery == "btw" {
				if !strings.Contains(againToAgent.Body.String(), `"state":"sent"`) {
					t.Errorf("%s: the repeat of a message that arrived answers %s, want that it was sent", route, againToAgent.Body)
				}
				continue
			}
			if got, want := shown(againToAgent, running), shown(againToNobody, attemptsNobody); got != want {
				t.Errorf("%s: the repeat of a message that failed for somebody else's agent answers\n%s\nand of one to an id that nobody has\n%s", route, got, want)
			}
			for login, agent := range map[string]string{limited: attemptsOwn, rigHuman: running} {
				if _, again := settledRepeat(login, agent); !strings.Contains(again.Body.String(), reason) {
					t.Errorf("%s: the answer to the repeat of %s, who writes to %s, does not hold %q: %s", route, login, agent, reason, again.Body)
				}
			}
		}
	}
}
