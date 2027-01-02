//go:build testhooks

package writes_test

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/listenerwire"
)

var variesByPost = regexp.MustCompile(`[0-9a-f]{8}-[0-9a-f-]{27}|[0-9]{4}-[0-9]{2}-[0-9]{2}T[^"]*|MOVED-[0-9]+|"(seq|id|number)":[0-9]+|"(etag|rank)":"[^"]*"`)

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
			comment: write("comments", map[string]any{"mentions": []map[string]any{{"target": target}}})}
		posted[at].reads = map[string]string{"/messages": issue + "/messages", "/comments": issue + "/comments", "/events": issue + "/events", "/messages/{id}": "/messages/" + posted[at].message}
	}
	return posted
}

func (rig *movedAgentRig) settle(t *testing.T, posted []agentPosts) {
	t.Helper()
	for _, post := range posted {
		rig.awaitTry(t, "the message to "+post.agent, messageTryAt(1), settled, post.message)
		rig.awaitTry(t, "the mention of "+post.agent, mentionTry, settled, post.comment, "session:"+post.agent)
	}
}

func (rig *movedAgentRig) readPosts(t *testing.T, reader string, posted agentPosts) map[string]string {
	t.Helper()
	reads, id := map[string]string{}, posted.agent
	for list, path := range posted.reads {
		for _, version := range []string{"/api/v1", "/api/v2"} {
			read := rig.Request(t, http.MethodGet, version+path, nil, identity.UserHeader, reader)
			apitest.RequireTaken(t, "read what was written to "+id, read, http.StatusOK)
			body := read.Body.String()
			if list == "/events" {
				body = withoutWithheld(t, body)
			}
			reads[version+list] = strings.ReplaceAll(variesByPost.ReplaceAllString(body, "-"), id, "the-agent")
		}
	}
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
	shown, err := json.Marshal(slices.DeleteFunc(list.Items, func(event json.RawMessage) bool {
		return strings.Contains(string(event), `"type":"`+contracts.DispatchWithheldEvent+`"`) || strings.Contains(string(event), `"type":"issue.created"`)
	}))
	if err != nil {
		t.Fatalf("encode the events %s: %v", page, err)
	}
	return string(shown)
}

const attemptsNobody, attemptsOwn, attemptsTitle = "ses_nobody", "ses_own", "The title of the-agent"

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
// theirs. Controls: of their own agent they read why each attempt failed, and so does a full member of any of them.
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
		asNobody := rig.readPosts(t, limited, posted[0])
		for _, post := range posted[1:5] {
			for route, shown := range rig.readPosts(t, limited, post) {
				state := `"state":"failed"`
				if strings.Contains(route, "/messages") {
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

// TestALimitedMemberReadsThatAPostReachedAnAgentOfTheirProjectAndNotItsTitle: of a message that reached somebody else's agent of their
// project, a limited member reads that it did, and not the agent's title. An attempt to that agent that failed reads as one to an id that
// nobody has. Both hold for what somebody else sent, also once a token of the limited member has named the agent as the writer of a
// comment. A message that arrived waits for them too once the agent has a login for a project that is hidden from them. Control: a full
// member reads the title of each.
func TestALimitedMemberReadsThatAPostReachedAnAgentOfTheirProjectAndNotItsTitle(t *testing.T) {
	t.Parallel()
	const limited, running = apitest.SightRestricted, "ses_running"
	rig, issue, writeAs := newAttemptReads(t, map[string]string{running: "MOVED"})
	rig.writes(t, running, rig.tokenFor(running, "MOVED"), issue)
	arrived, asNobody := rig.posts(t, limited, "btw", running)[0], rig.posts(t, limited, "btw", attemptsNobody)[0]
	others, refused := rig.posts(t, rigHuman, "btw", running)[0], rig.posts(t, rigHuman, "steer", running, attemptsNobody)
	rig.settle(t, append([]agentPosts{arrived, asNobody, others}, refused...))
	requireArrived := func(when string, post agentPosts) {
		t.Helper()
		for route, shown := range rig.readPosts(t, limited, post) {
			if !strings.Contains(shown, `"state":"sent"`) || strings.Contains(shown, attemptsTitle) ||
				strings.HasSuffix(route, "/events") && !strings.Contains(shown, `"type":"message.delivery"`) {
				t.Errorf("%s, %s: the limited member reads of the agent that works in their project\n%s\nwant what was sent, without the agent's title", route, when, shown)
			}
		}
	}
	requireRefused := func(when string) {
		t.Helper()
		want := rig.readPosts(t, limited, refused[1])
		for route, shown := range rig.readPosts(t, limited, refused[0]) {
			if shown != want[route] {
				t.Errorf("%s, %s: the limited member reads of an attempt that failed\n%s\nand of one to an id that nobody has\n%s", route, when, shown, want[route])
			}
		}
	}
	requireArrived("sent by them", arrived)
	requireArrived("sent by somebody else", others)
	requireRefused("sent by somebody else")
	writeAs(running)
	requireArrived("sent by somebody else, after they named the agent", others)
	requireRefused("sent by somebody else, after they named the agent")
	for _, post := range []agentPosts{arrived, others, refused[0]} {
		if shown := rig.readPosts(t, rigHuman, post)["/api/v1/events"]; !strings.Contains(shown, attemptsTitle) {
			t.Errorf("a full member does not read %q in the events:\n%s", attemptsTitle, shown)
		}
	}

	apitest.SeedExec(t, rig.database, "a login of that agent for VEILED", `update agent_sessions set target_project_keys = target_project_keys || 'VEILED'::text where id = $1`, running)
	apitest.SeedExec(t, rig.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.AccessWrite(t, rig.database, "make VEILED private", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'VEILED'`)
		return err
	})
	want := rig.readPosts(t, limited, asNobody)
	for route, shown := range rig.readPosts(t, limited, arrived) {
		if strings.Contains(route, "/messages") && shown != want[route] || strings.Contains(shown, `"type":"message.delivery"`) {
			t.Errorf("%s: the limited member reads of the agent that now has a login for a hidden project\n%s\nand of an id that nobody has\n%s", route, shown, want[route])
		}
	}
}
