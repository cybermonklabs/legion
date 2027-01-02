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

func (rig *movedAgentRig) posts(t *testing.T, login, id, delivery string) map[string]string {
	t.Helper()
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]any{"project": "MOVED", "title": "An issue that a limited member writes on", "force": true})
	apitest.RequireTaken(t, "create an issue for "+id, created, http.StatusCreated)
	issue, target := "/issues/"+decodeRigBody[struct{ Key string }](t, created).Key, "session:"+id
	write := func(kind string, body map[string]any) string {
		body["body"], body["delivery"] = "To one that may not get it", delivery
		created := rig.Request(t, http.MethodPost, "/api/v1"+issue+"/"+kind, body, identity.UserHeader, login)
		apitest.RequireTaken(t, "write to "+id, created, http.StatusCreated)
		return decodeRigBody[struct{ ID string }](t, created).ID
	}
	message := write("messages", map[string]any{"target": target})
	rig.awaitTry(t, "the message to "+id, messageTryAt(1), settled, message)
	rig.awaitTry(t, "the mention of "+id, mentionTry, settled, write("comments", map[string]any{"mentions": []map[string]any{{"target": target}}}), target)
	return map[string]string{"/messages": issue + "/messages", "/comments": issue + "/comments", "/events": issue + "/events", "/messages/{id}": "/messages/" + message}
}

func (rig *movedAgentRig) readPosts(t *testing.T, reader, id string, paths map[string]string) map[string]string {
	t.Helper()
	reads := map[string]string{}
	for list, path := range paths {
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

// TestWhatALimitedMemberReadsOfAnAttemptGoesByWhoseTheAgentIs: a limited member writes to agents that did not sign in for them, and each
// attempt fails for a cause of its own. What they read of it is what they read of an attempt to an id that nobody has: a message waits,
// and a mention failed for a reason that they don't get. That also holds for an agent that they named as the writer of a comment of
// theirs, and for what somebody else had sent to that agent before. Of a message that reached an agent of their project they read that it
// did, and not the agent's title, and it waits for them too once that agent has a login for a project that is hidden from them. Controls:
// of their own agent they read why each attempt failed, and so does a full member of any of them, who also reads the title.
func TestWhatALimitedMemberReadsOfAnAttemptGoesByWhoseTheAgentIs(t *testing.T) {
	t.Parallel()
	const limited, nobody, named, namedNobody, own, running = apitest.SightRestricted, "ses_nobody", "ses_named", "ses_named_nobody", "ses_own", "ses_running"
	rig := newMovedAgentRig(t)
	rig.issueKey(t, "An issue of the project that the agents work in now")
	for _, key := range []string{"MOVED", "VEILED"} {
		apitest.RequireTaken(t, "create "+key, rig.asHuman(t, http.MethodPost, "/api/v1/projects", map[string]string{"key": key, "name": key}), http.StatusCreated)
	}
	created := rig.asHuman(t, http.MethodPost, "/api/v1/issues", map[string]string{"project": "MOVED", "title": "An issue that the agents wrote on"})
	apitest.RequireTaken(t, "create an issue of MOVED", created, http.StatusCreated)
	issue := decodeRigBody[struct{ Key string }](t, created).Key
	testserver.SeedMember(t, rig.database, rig.deps, limited, "restricted", "MOVED")
	for _, id := range []string{"ses_left", "ses_gone", own, running} {
		rig.writes(t, id, rig.tokenFor(id, "MOVED"), issue)
	}
	apitest.SeedExec(t, rig.database, "the limited member's sign-in of their own agent", `insert into session_owners (session_id, login, first_at) values ($1, $2, now() + interval '1 second')`, own, limited)
	for id, project := range map[string]string{"ses_left": "TEST", named: "TEST", own: "TEST", running: "MOVED"} {
		rig.server.RegisterAs(t, rig.present(t, rig.tokenFor(id, project)), id, "The title of "+id, "btw")
	}
	token := apitest.MintListingToken(t, rig.dispatch, limited, "a token of the limited member", []string{"MOVED"})
	writeAs := func(id string) {
		apitest.RequireTaken(t, "write as "+id, apitest.AgentRequest(t, rig.dispatch, http.MethodPost, "/api/v1/issues/"+issue+"/comments",
			map[string]any{"body": "Written as " + id, "actor": apitest.NamedSession(id)}, token), http.StatusCreated)
	}
	writeAs(named)
	writeAs(namedNobody)
	reasons := map[string]string{"btw": listenerwire.NoLoginForPost, "steer": "does not advertise steer"}
	for delivery, reason := range reasons {
		asNobody := rig.readPosts(t, limited, nobody, rig.posts(t, limited, nobody, delivery))
		for _, agent := range []string{"ses_left", "ses_gone", named, namedNobody} {
			for route, left := range rig.readPosts(t, limited, agent, rig.posts(t, limited, agent, delivery)) {
				state := `"state":"failed"`
				if strings.Contains(route, "/messages") {
					state = `"state":"queued"`
				}
				if want := asNobody[route]; left != want || !strings.Contains(left, state) {
					t.Errorf("%s, sent as %s: the limited member reads of %s\n%s\nand of an id that nobody has\n%s", route, delivery, agent, left, want)
				}
			}
		}
		for who, reads := range map[string]map[string]string{
			"the limited member, of their own agent": rig.readPosts(t, limited, own, rig.posts(t, limited, own, delivery)),
			"a full member, of the agent that left":  rig.readPosts(t, rigHuman, "ses_left", rig.posts(t, limited, "ses_left", delivery)),
		} {
			for route, shown := range reads {
				if !strings.Contains(shown, reason) {
					t.Errorf("%s, sent as %s: %s does not read %q:\n%s", route, delivery, who, reason, shown)
				}
			}
		}
	}

	const title = "The title of the-agent"
	arrived, others := rig.posts(t, limited, running, "btw"), map[string]map[string]string{}
	for delivery := range reasons {
		others[delivery] = rig.posts(t, rigHuman, running, delivery)
	}
	writeAs(running)
	failedForNobody := rig.readPosts(t, limited, nobody, rig.posts(t, rigHuman, nobody, "steer"))
	for delivery, paths := range others {
		for route, shown := range rig.readPosts(t, limited, running, paths) {
			if strings.Contains(shown, title) || delivery == "steer" && shown != failedForNobody[route] {
				t.Errorf("%s, sent as %s by somebody else: the limited member, who named the agent as a writer since, reads\n%s\nand of an id that nobody has\n%s", route, delivery, shown, failedForNobody[route])
			}
		}
		if shown := rig.readPosts(t, rigHuman, running, map[string]string{"/events": paths["/events"]})["/api/v1/events"]; !strings.Contains(shown, title) {
			t.Errorf("/api/v1/events, sent as %s: a full member does not read %q:\n%s", delivery, title, shown)
		}
	}
	for route, shown := range rig.readPosts(t, limited, running, arrived) {
		if !strings.Contains(shown, `"state":"sent"`) || strings.Contains(shown, title) || strings.HasSuffix(route, "/events") && !strings.Contains(shown, `"type":"message.delivery"`) {
			t.Errorf("%s: the limited member reads of the agent that works in their project\n%s\nwant what was sent, without the agent's title", route, shown)
		}
	}
	apitest.SeedExec(t, rig.database, "a login of that agent for VEILED", `update agent_sessions set target_project_keys = target_project_keys || 'VEILED'::text where id = $1`, running)
	apitest.SeedExec(t, rig.database, "mark the session pairs filled", `insert into session_projects_filled default values on conflict do nothing`)
	apitest.AccessWrite(t, rig.database, "make VEILED private", func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `update projects set visibility = 'private' where key = 'VEILED'`)
		return err
	})
	asNobody := rig.readPosts(t, limited, nobody, rig.posts(t, limited, nobody, "btw"))
	for route, shown := range rig.readPosts(t, limited, running, arrived) {
		if strings.Contains(route, "/messages") && shown != asNobody[route] || strings.Contains(shown, `"type":"message.delivery"`) {
			t.Errorf("%s: the limited member reads of the agent that now has a login for a hidden project\n%s\nand of an id that nobody has\n%s", route, shown, asNobody[route])
		}
	}
}
