//go:build testhooks

package sight_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// TestWhoReadsTheProjectsOfARoleHearsWhatBecameOfAPostToIt plants on a visible issue one event of each kind that tells what became of a
// delivery, for a role of the hidden project, of a project that nobody made, of the visible project and of none, and for an agent. An
// outsider and an agent on another project get those of the first two neither from the log nor from an open socket, and a row that tells
// nothing stands in their place in the issue's own lists. A limited member, in the lists and on a socket, gets what became of a
// message to an agent only once its newest sign-in is theirs. Of one to an agent that works in a project of theirs, and in none that is
// hidden, they get at any time that it arrived. The agent's title stands in neither as long as the agent isn't theirs. Controls: a member on the hidden project's
// list and an agent of theirs on it get all but those of the project that nobody made, the agent that the deliveries reached gets each,
// and so does everyone once the project is public. Nor does a comment that mentions the hidden project's role tell the outsider which
// session its delivery reached; it tells that session.
func TestWhoReadsTheProjectsOfARoleHearsWhatBecameOfAPostToIt(t *testing.T) {
	t.Parallel()
	f := routedrives.NewSightFixture(t)
	const reached, working, workingInHidden, title = "session-in-seen-0001", "session-working-0001", "session-working-0002", "The title of who got it"
	apitest.SeedExec(t, f.Rig.Database, "place the visible agent", `insert into session_projects (session_id, project_key) values ($1, $2)`, reached, f.Seen.Key)
	apitest.SeedExec(t, f.Rig.Database, "an agent with a login for SEEN, and one with a login for HIDDEN too", `
		insert into agent_sessions (id, person, target_project_keys) values ($1, 'alice', array[$3::text]), ($2, 'alice', array[$3::text, $4::text])`,
		working, workingInHidden, f.Seen.Key, f.Hidden.Key)
	const everyone, own, full, members, nobody = 0, 1, 2, 3, 4
	type receipt struct {
		plantedEvent
		target string
		heard  int
	}
	var receipts []receipt
	for _, kind := range []string{"comment.delivery", "comment.accepted", "comment.withdrawn", "message.delivery", "message.accepted", "message.withdrawn"} {
		ofComment := strings.HasPrefix(kind, "comment.")
		add := func(target, session, state string, message bool, heard int) {
			post := uuid.NewString()
			if ofComment {
				apitest.SeedExec(t, f.Rig.Database, "a comment on the visible issue", `insert into comments (id, issue_key, author, body) values ($1, $2, '{"kind":"user","id":"alice"}', 'A note')`, post, f.Seen.Issue)
				apitest.SeedExec(t, f.Rig.Database, "its attempt", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state, queues_unknown_session) values ($1, $2, 1, 'btw', $3, $4, $5)`,
					post, target, session, state, message)
			}
			payload := map[string]any{"message_id": post, "comment_id": post, "target": target, "session_id": session}
			if strings.HasSuffix(kind, ".delivery") {
				payload["state"], payload["title"] = state, title
			}
			receipts = append(receipts, receipt{plantedEvent{name: fmt.Sprintf("%s (%s, a message: %t) of a post to %s", kind, state, message, target), issue: f.Seen.Issue, kind: kind, payload: payload}, target, heard})
		}
		for _, row := range []struct {
			target string
			heard  int
		}{
			{"role:" + roleOfHidden, members}, {"role:" + roleOfNoProject, nobody}, {"role:legion-seen-tester", everyone}, {"role:" + roleHeld, everyone},
		} {
			add(row.target, reached, "sent", !ofComment, row.heard)
		}
		if ofComment {
			add("session:"+reached, reached, "sent", false, everyone)
		}
		add("session:"+reached, reached, "sent", true, own)
		add("session:"+working, working, "sent", true, everyone)
		add("session:"+workingInHidden, workingInHidden, "sent", true, full)
		if strings.HasSuffix(kind, ".delivery") {
			add("session:"+working, working, "failed", true, own)
		}
	}
	planted := make([]plantedEvent, len(receipts))
	for index, row := range receipts {
		planted[index] = row.plantedEvent
	}
	mention := map[string]any{"target": "role:" + roleOfHidden, "delivery": "steer", "session_id": reached}
	planted = append(planted, plantedEvent{name: "a comment that mentions the role", document: f.Seen.Document, kind: "comment.created", payload: map[string]any{
		"body": "A word to who holds it.", "mentions": []any{mention},
		"deliveries": []any{map[string]any{"target": "role:" + roleOfHidden, "attempt": 1, "session_id": reached, "envelope_id": nil, "state": "sent", "error": nil}},
	}})
	after := apitest.EventHead(t, f.Rig.Database)
	plantEvents(t, f, planted)
	for index := range receipts {
		receipts[index].plantedEvent = planted[index]
	}
	apitest.SeedExec(t, f.Rig.Database, "count the planted events", `update issues set last_seq = 2000 where key = $1`, f.Seen.Issue)
	server := httptest.NewServer(f.Rig.Handler)
	testcleanup.Add(t, server.Close)

	signedIn := map[any]bool{}
	requireTitle := func(where string, reader eventReader, event receipt, row string) {
		t.Helper()
		if want := event.payload["title"] != nil && signedIn[event.payload["session_id"]]; reader.name == apitest.SightRestricted && strings.Contains(row, title) != want {
			t.Errorf("%s as %s gives the %s as %s, with the agent's title: %t, want %t", where, reader.name, event.name, row, !want, want)
		}
	}
	inLog := func(reader eventReader, hears int) {
		t.Helper()
		for _, path := range []string{fmt.Sprintf("/api/v1/events/log?after=%d", after), fmt.Sprintf("/api/v2/events?after=%d", after)} {
			_, rows := eventRows(t, f, path, reader)
			for _, event := range receipts {
				if _, held := rows[event.id]; held != (event.heard <= hears) {
					t.Errorf("%s as %s holds the %s: %t, want %t", path, reader.name, event.name, held, event.heard <= hears)
				}
			}
		}
	}
	inList := func(reader eventReader, hears int) {
		t.Helper()
		for _, base := range []string{"/api/v1", "/api/v2"} {
			path := base + "/issues/" + f.Seen.Issue + "/events?after=999"
			_, rows := eventRows(t, f, path, reader)
			_, heard := eventRows(t, f, path+"&exclude_types="+contracts.DispatchWithheldEvent, reader)
			count := 0
			for _, event := range receipts {
				var row struct {
					Type    string         `json:"type"`
					Payload map[string]any `json:"payload"`
				}
				if err := json.Unmarshal([]byte(rows[event.id]), &row); err != nil {
					t.Errorf("%s as %s does not hold the %s: %v", path, reader.name, event.name, err)
					continue
				}
				_, told := heard[event.id]
				if want := event.heard <= hears; want {
					count++
					requireTitle(path, reader, event, rows[event.id])
					if row.Type != event.kind || row.Payload["target"] != event.target || !told {
						t.Errorf("%s as %s gives the %s as %s, and without the withheld ones: %t, want it as it is", path, reader.name, event.name, rows[event.id], told)
					}
				} else if row.Type != contracts.DispatchWithheldEvent || len(row.Payload) != 0 || told {
					t.Errorf("%s as %s gives the %s as %s, and without the withheld ones: %t, want a row that tells nothing", path, reader.name, event.name, rows[event.id], told)
				}
			}
			if base == "/api/v1" {
				continue
			}
			path += "&limit=1&exclude_types=" + contracts.DispatchWithheldEvent
			if total := apitest.DecodeBody[struct {
				Total int `json:"total"`
			}](t, readEventList(t, f, path, reader)).Total; total != count {
				t.Errorf("%s as %s counts %d events, want %d", path, reader.name, total, count)
			}
		}
	}
	onSocket := func(reader eventReader, hears int) {
		t.Helper()
		socket := openEventSocket(t, f, server, reader)
		testserver.SubscribeEvents(t, socket.SocketClient, "events", &after)
		for _, event := range receipts {
			if event.heard > hears {
				continue
			}
			row := socket.next(t, namingEvent{plantedEvent: event.plantedEvent})
			requireTitle("the socket", reader, event, row)
			if !strings.Contains(row, event.target) {
				t.Errorf("%s gives the %s without its target: %s", socket.reader, event.name, row)
			}
		}
	}
	require := func(reader eventReader, hears int) {
		t.Helper()
		inLog(reader, hears)
		inList(reader, hears)
		onSocket(reader, hears)
	}
	outsider := personReader(t, apitest.SightOutsider)
	require(outsider, full)
	require(agentReader(t, f, f.Seen.Key), full)
	require(tokenReader(t, f, apitest.LiveNamedToken, f.Seen.Key), full)
	limited := personReader(t, apitest.SightRestricted)
	inList(limited, everyone)
	onSocket(limited, everyone)
	apitest.SeedExec(t, f.Rig.Database, "the limited member signs two agents in", `insert into session_owners (session_id, login) values ($1, $2), ($3, $2)`, reached, apitest.SightRestricted, working)
	signedIn[reached], signedIn[working] = true, true
	inList(limited, own)
	onSocket(limited, own)
	require(personReader(t, apitest.SightControl), members)
	require(agentReader(t, f, f.Hidden.Key), members)
	require(sessionReader(t, f, reached, f.Seen.Key), nobody)
	comment := planted[len(receipts)]
	for _, row := range []struct {
		reader eventReader
		told   bool
	}{{outsider, false}, {agentReader(t, f, f.Seen.Key), false}, {personReader(t, apitest.SightControl), true}, {sessionReader(t, f, reached, f.Seen.Key), true}} {
		_, rows := eventRows(t, f, fmt.Sprintf("/api/v2/events?after=%d", after), row.reader)
		want := map[bool]int{true: 2, false: 0}[row.told]
		if got := rows[comment.id]; strings.Count(got, reached) != want || strings.Contains(got, `"state":"queued"`) == row.told {
			t.Errorf("%s reads %s as %s, want the session that the role's delivery reached named %d times", row.reader.name, comment.name, got, want)
		}
	}
	f.HiddenNoLonger(t)
	testserver.SettleServed(t, f.Rig.Served)
	require(outsider, nobody)
}

var ownNumber = regexp.MustCompile(`"(?:id|seq|last_seq|event_id|event_seq)":"?\d+"?|"event_ids":\[[^\]]*\]`)

// TestAPostToARoleOfAHiddenProjectReadsAlikeWhoeverHoldsTheRole mentions a role in a comment and writes a message to it, sends both
// again under their keys, tries each delivery a second time, and reads the two posts from each list that holds them. A session that a
// delivery reached has answered, and the mention names it, as a stored one can. For a writer who may not see the role's project the
// answers are the same, byte for byte but for ids and times, whether a hidden agent holds the role, a visible one, or nobody, and where
// nobody made the project. Control: a member on the project's list reads who took the post.
func TestAPostToARoleOfAHiddenProjectReadsAlikeWhoeverHoldsTheRole(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	const vacant, ofVisibleAgent = "legion-hidden-reviewer", "legion-hidden-planner"
	w.roles.Hold(ofVisibleAgent, agentOfSeen)
	answers := func(login, role string) map[string]string {
		t.Helper()
		key := apitest.CreatedIssue(t, "file an issue of its own", w.Rig.AsPerson(t, http.MethodPost, "/api/v1/issues",
			map[string]any{"project": w.Seen.Key, "title": "Who takes this?", "force": true})).Key
		names := strings.NewReplacer(role, "the-role", key, "the-issue")
		alike := func(text string) string {
			return ownNumber.ReplaceAllString(ownOfEachAnswer.ReplaceAllString(rowID.ReplaceAllString(names.Replace(text), "an-id"), "..."), "a-number")
		}
		told := map[string]string{}
		post := func(name, path, requestKey string, body map[string]any) string {
			t.Helper()
			response := apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, path, body, login, requestKey)
			apitest.RequireTaken(t, name+" to "+role+" as "+login, response, http.StatusCreated)
			told[name] = alike(response.Body.String())
			return apitest.DecodeBody[struct {
				ID string `json:"id"`
			}](t, response).ID
		}
		mention := map[string]any{"body": "A word to who holds it.", "mentions": []map[string]any{{"target": "role:" + role}}, "delivery": "btw"}
		note := map[string]any{"body": "A word to who holds it.", "target": "role:" + role, "delivery": "btw"}
		onIssue, ofMention, ofNote := "/api/v1/issues/"+key, uuid.NewString(), uuid.NewString()
		comment, message := post("a comment", onIssue+"/comments", ofMention, mention), post("a message", onIssue+"/messages", ofNote, note)
		relay := func() { testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, comment, message) }
		relay()
		post("the comment again", onIssue+"/comments", ofMention, mention)
		post("the message again", onIssue+"/messages", ofNote, note)
		post("a second try of the mention", "/api/v2/comments/"+comment+"/deliveries", uuid.NewString(), map[string]any{"delivery": "btw"})
		post("a second try of the message", "/api/v2/messages/"+message+"/deliveries", uuid.NewString(), map[string]any{"delivery": "btw"})
		relay()
		for what, statement := range map[string]string{
			"the mention's session has answered": `update comment_deliveries set reply_id = comment_id where comment_id = $1::uuid and session_id is not null`,
			"the mention names its session": `update comment_mentions m set resolved_session_id = d.session_id from comment_deliveries d
				where m.comment_id = $1::uuid and d.comment_id = m.comment_id and d.attempt = 1`,
			"the comment's event names it too": `update events e set payload = jsonb_set(e.payload, '{mentions,0,session_id}', to_jsonb(d.session_id)) from comment_deliveries d
				where e.type = 'comment.created' and e.payload ->> 'id' = $1::text and d.comment_id::text = e.payload ->> 'id' and d.attempt = 1 and d.session_id is not null`,
		} {
			apitest.SeedExec(t, w.Rig.Database, what, statement, comment)
		}
		apitest.SeedExec(t, w.Rig.Database, "the message's session has answered",
			`update comment_deliveries set reply_id = comment_id where comment_id = $1::uuid and session_id is not null`, message)
		testserver.SettleServed(t, w.Rig.Served)
		reader := personReader(t, login)
		for _, base := range []string{"/api/v1", "/api/v2"} {
			for _, path := range []string{"/comments/" + comment, "/messages/" + message, "/issues/" + key + "/comments", "/issues/" + key + "/messages"} {
				response := readEventList(t, w.SightFixture, base+path, reader)
				apitest.RequireTaken(t, "GET "+base+path+" as "+login, response, http.StatusOK)
				told["GET "+alike(base+path)] = alike(response.Body.String())
			}
			path := base + "/issues/" + key + "/events"
			ids, rows := eventRows(t, w.SightFixture, path, reader)
			for _, id := range ids {
				if !strings.Contains(rows[id], `"`+contracts.DispatchWithheldEvent+`"`) && !strings.Contains(rows[id], `"type":"issue.created"`) {
					told["GET "+alike(path)] += alike(rows[id]) + "\n"
				}
			}
		}
		tree := "/api/v2/issues/" + key + "/tree?view=conversation"
		response := readEventList(t, w.SightFixture, tree, reader)
		apitest.RequireTaken(t, "GET "+tree+" as "+login, response, http.StatusOK)
		told["GET "+alike(tree)] = alike(response.Body.String())
		return told
	}

	want := answers(apitest.SightOutsider, vacant)
	for name, role := range map[string]string{"held by a hidden agent": roleOfHidden, "held by a visible agent": ofVisibleAgent, "of a project that nobody made": roleOfNoProject} {
		for what, got := range answers(apitest.SightOutsider, role) {
			if got != want[what] {
				t.Errorf("an outsider reads %s to a role %s as\n%s\nwant what one to a role that nobody holds reads:\n%s", what, name, got, want[what])
			}
		}
	}
	held, unheld := answers(apitest.SightControl, roleOfHidden), answers(apitest.SightControl, vacant)
	for what, got := range held {
		if read := strings.HasPrefix(what, "GET ") && !strings.Contains(what, "/tree"); read && (!strings.Contains(got, agentOfHidden) || got == unheld[what]) {
			t.Errorf("a member reads %s to the role that %s holds as\n%s\nand one to a role that nobody holds as\n%s\nso the comparison proves nothing", what, agentOfHidden, got, unheld[what])
		}
	}
}

// TestAReadForAHandoverTellsNoOtherAgentWhetherTheRoleIsHeld mentions a role of the hidden project, and an outsider's agent reads the
// comment as one that takes the role over would. It gets the comment whether a hidden agent took the mention or nobody did. Control: once
// the project is public, it hears that the role is another's.
func TestAReadForAHandoverTellsNoOtherAgentWhetherTheRoleIsHeld(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-of-an-agent-that-asks-for-a-handover"
	says := apitest.LiveNamedToken(caller.Jkt)
	says.Session, says.Person, says.Projects = agentOfSeen, apitest.SightOutsider, []string{apitest.SightSeen}
	w.Rig.Broker.Says(token, says)
	reads := func(role string, want int) {
		t.Helper()
		comment := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", map[string]any{
			"body": "A word to who takes it over.", "mentions": []map[string]any{{"target": "role:" + role}}, "delivery": "btw",
		}, apitest.SightOutsider, uuid.NewString())).ID
		testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, comment)
		asked := url.Values{"delivery_session": {agentOfSeen}, "delivery_target": {"role:" + role}, "delivery_attempt": {"1"}}
		got := w.Rig.Serve(caller.Presenting(t, http.MethodGet, "/api/v1/comments/"+comment+"?"+asked.Encode(), token, nil))
		if got.Code != want {
			t.Errorf("the read of a comment that mentions %s: %d %s, want %d", role, got.Code, got.Body, want)
		}
	}
	reads(roleOfHidden, http.StatusOK)
	reads("legion-hidden-reviewer", http.StatusOK)
	w.HiddenNoLonger(t)
	reads(roleOfHidden, http.StatusServiceUnavailable)
}

// TestAPostReachesTheAgentThatItsWriterMayNotSee writes, as an outsider, to an agent of the hidden project: a message, an answer in its
// conversation, a mention, a direct message, and a message to and a mention of a role that the agent holds. Each reaches the agent: the
// listener answers each send with an envelope that names the session it was for.
func TestAPostReachesTheAgentThatItsWriterMayNotSee(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	onIssue := "/api/v1/issues/" + w.Seen.Issue
	first := ""
	for _, row := range []struct {
		name, path string
		body       map[string]any
	}{
		{"a message", onIssue + "/messages", map[string]any{"target": "session:" + agentOfHidden}},
		{"an answer in the conversation", onIssue + "/messages", map[string]any{"target": "session:" + agentOfHidden, "in_reply_to": &first}},
		{"a mention", onIssue + "/comments", map[string]any{"mentions": []map[string]any{{"target": "session:" + agentOfHidden}}}},
		{"a direct message", "/api/v1/agents/" + agentOfHidden + "/messages", map[string]any{}},
		{"a message to its role", onIssue + "/messages", map[string]any{"target": "role:" + roleOfHidden}},
		{"a mention of its role", onIssue + "/comments", map[string]any{"mentions": []map[string]any{{"target": "role:" + roleOfHidden}}}},
	} {
		row.body["body"], row.body["delivery"] = "A word to who takes it.", "btw"
		written := apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, row.path, row.body, apitest.SightOutsider, uuid.NewString())
		apitest.RequireTaken(t, row.name, written, http.StatusCreated)
		post := apitest.DecodeBody[struct {
			ID string `json:"id"`
		}](t, written).ID
		if first == "" {
			first = post
		}
		testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, post)
		var session, envelope string
		if err := w.Rig.Database.Pool.QueryRow(t.Context(), `select coalesce(session_id, ''), coalesce(envelope_id, '') from comment_deliveries
			where comment_id = $1::uuid and attempt = 1`, post).Scan(&session, &envelope); err != nil {
			t.Fatalf("read the delivery of %s: %v", row.name, err)
		}
		if session != agentOfHidden || envelope != "envelope-for-"+agentOfHidden {
			t.Errorf("%s reached %q with the envelope %q, want %s", row.name, session, envelope, agentOfHidden)
		}
	}
}
