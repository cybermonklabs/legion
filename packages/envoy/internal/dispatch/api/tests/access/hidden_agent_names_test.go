//go:build testhooks

package access_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
)

const otherSecretAgent = "session-of-HIDDEN-0002"

type claimWrite struct {
	name string
	send func(issue, login string) *httptest.ResponseRecorder
}

func (w *agentWorld) claimedBy(t *testing.T, issue, session string) {
	t.Helper()
	response := apitest.BearerRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{
		"actor": map[string]any{"kind": "session", "id": session, "origin": agentOrigin(agentTitles[session])},
	})
	if response.Code != http.StatusOK {
		t.Fatalf("%s claims %s: %d %s", session, issue, response.Code, response.Body)
	}
}

func (w *agentWorld) claimWrites(t *testing.T) []claimWrite {
	return []claimWrite{
		{"a claim", func(issue, login string) *httptest.ResponseRecorder {
			return w.as(t, login, http.MethodPost, "/api/v1/issues/"+issue+"/claim", map[string]any{})
		}},
		{"a claim of version 2", func(issue, login string) *httptest.ResponseRecorder {
			return w.as(t, login, http.MethodPut, "/api/v2/issues/"+issue+"/claim", map[string]any{})
		}},
	}
}

func claimRefusalOf(t *testing.T, what string, response *httptest.ResponseRecorder, code string) core.IssueClaimedError {
	t.Helper()
	refusal := apitest.DecodeBody[core.IssueClaimedError](t, response)
	if response.Code != http.StatusConflict || refusal.Code != code || refusal.Claim == nil {
		t.Fatalf("%s: %d %s, want 409 %s with the claim", what, response.Code, response.Body, code)
	}
	return refusal
}

func TestAClaimsRefusalNamesItsHolderOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	openly := map[string]string{}
	w := newAgentWorld(t, func(w *agentWorld) {
		w.claimedBy(t, w.Seen.Issue, secretAgent)
		w.claimedBy(t, w.SeenWaiting, seenAgent)
		for _, write := range w.claimWrites(t) {
			for _, issue := range []string{w.Seen.Issue, w.SeenWaiting} {
				openly[write.name+issue] = write.send(issue, apitest.SightOutsider).Body.String()
			}
		}
	})
	hidden := model.Actor{Kind: "system", ID: "dispatch"}
	for _, write := range w.claimWrites(t) {
		for issue, title := range map[string]string{w.Seen.Issue: secretTitle, w.SeenWaiting: seenTitle} {
			told := write.send(issue, apitest.SightControl)
			full := claimRefusalOf(t, write.name+" of who sees the holder", told, "ISSUE_CLAIMED")
			if told.Body.String() != openly[write.name+issue] || !strings.Contains(full.Error, title) || full.Claim.Actor.Origin == nil {
				t.Errorf("%s of who sees the holder: %s, want the refusal that a public deployment gives: %s", write.name, told.Body, openly[write.name+issue])
			}
			for range 2 {
				response := write.send(issue, apitest.SightOutsider)
				refusal := claimRefusalOf(t, write.name+" of an outsider", response, "ISSUE_CLAIMED")
				if refusal.Claim.At != full.Claim.At || strings.Contains(response.Body.String(), strings.Fields(title)[0]) {
					t.Errorf("%s of an outsider: %s, want the time of %s and none of its title or place", write.name, response.Body, full.Error)
				}
				if issue == w.Seen.Issue {
					requireNamesNoSecret(t, write.name+" of an outsider", response.Body.String())
					if refusal.Claim.Actor != hidden {
						t.Errorf("%s names the holder %+v, want %+v", write.name, refusal.Claim.Actor, hidden)
					}
				} else if want := (model.Actor{Kind: "session", ID: seenAgent}); refusal.Claim.Actor != want || !strings.Contains(refusal.Error, seenAgent) {
					t.Errorf("%s of an outsider: %s, want the holder %+v in the claim and in the sentence", write.name, response.Body, want)
				}
			}
		}
	}

	caller := testserver.NewBrokerCaller(t)
	token := apitest.LiveNamedToken(caller.Jkt)
	token.Projects = []string{apitest.SightSeen}
	w.Rig.Broker.Says("agent-of-SEEN", token)
	path := "/api/v1/issues/" + w.Seen.Issue + "/claim"
	release := w.Rig.Serve(caller.Presenting(t, http.MethodDelete, path, "agent-of-SEEN", map[string]any{}))
	if refusal := claimRefusalOf(t, "a release by an agent of SEEN", release, "ISSUE_CLAIMED"); refusal.Claim.Actor != hidden {
		t.Errorf("a release names the holder %+v, want %+v", refusal.Claim.Actor, hidden)
	}
	requireNamesNoSecret(t, "a release by an agent of SEEN", release.Body.String())

	w.tie(t, seenAgent, apitest.SightOutsider)
	for _, write := range w.claimWrites(t) {
		if read := write.send(w.SeenWaiting, apitest.SightOutsider).Body.String(); read != openly[write.name+w.SeenWaiting] {
			t.Errorf("%s of who may read the holder's conversation: %s, want %s", write.name, read, openly[write.name+w.SeenWaiting])
		}
	}
}

func TestAContendedClaimNamesItsHolderOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(w *agentWorld) { w.claimedBy(t, w.Seen.Issue, secretAgent) })
	w.place(t, otherSecretAgent, apitest.SightHidden)
	w.tie(t, otherSecretAgent, apitest.SightControl)
	var lookups atomic.Int32
	w.listener.set(func(l *agentListener) {
		l.onLookup = func() {
			holder := []string{secretAgent, otherSecretAgent}[lookups.Add(1)%2]
			if _, err := w.Rig.Database.Pool.Exec(context.Background(), `
				update issues set claimed_at = now(), claimed_by = jsonb_build_object(
					'kind', 'session', 'id', $2::text, 'origin', jsonb_build_object('session_title', $3::text))
				where key = $1`, w.Seen.Issue, holder, secretTitle); err != nil {
				t.Errorf("hand the claim to %s: %v", holder, err)
			}
		}
	})
	for _, write := range w.claimWrites(t) {
		if told := claimRefusalOf(t, write.name+" of who sees the holder", write.send(w.Seen.Issue, apitest.SightControl), "CLAIM_CONTENDED"); told.Claim.Actor.Kind != "session" ||
			!strings.Contains(told.Error, told.Claim.Actor.ID+" ("+secretTitle+")") {
			t.Errorf("%s of who sees the holder: %+v, want the holder and its title", write.name, told)
		}
		response := write.send(w.Seen.Issue, apitest.SightOutsider)
		requireNamesNoSecret(t, write.name+" of an outsider", strings.ReplaceAll(response.Body.String(), otherSecretAgent, secretAgent))
		if refusal := claimRefusalOf(t, write.name+" of an outsider", response, "CLAIM_CONTENDED"); refusal.Claim.Actor != (model.Actor{Kind: "system", ID: "dispatch"}) ||
			!strings.Contains(refusal.Error, w.Seen.Issue) {
			t.Errorf("%s of an outsider: %s, want a claim on the issue by an agent it may not see", write.name, response.Body)
		}
	}
}

func TestAnUnreadHolderIsNamedOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	openly := map[string]string{}
	w := newAgentWorld(t, func(w *agentWorld) {
		w.claimedBy(t, w.Seen.Issue, secretAgent)
		w.claimedBy(t, w.SeenWaiting, seenAgent)
		w.listener.set(func(l *agentListener) { l.down = true })
		for _, write := range w.claimWrites(t) {
			for _, issue := range []string{w.Seen.Issue, w.SeenWaiting} {
				openly[write.name+issue] = write.send(issue, apitest.SightOutsider).Body.String()
			}
		}
	})
	for _, write := range w.claimWrites(t) {
		if openly := openly[write.name+w.Seen.Issue]; !strings.Contains(openly, secretAgent) {
			t.Fatalf("%s while the listener is down answers %s, want the holder named while its project is public", write.name, openly)
		}
		for issue, login := range map[string]string{w.Seen.Issue: apitest.SightControl, w.SeenWaiting: apitest.SightOutsider} {
			if told := write.send(issue, login); told.Code != http.StatusServiceUnavailable || told.Body.String() != openly[write.name+issue] {
				t.Errorf("%s of %s for %s: %d %s, want %s", write.name, issue, login, told.Code, told.Body, openly[write.name+issue])
			}
		}
		response := write.send(w.Seen.Issue, apitest.SightOutsider)
		requireNamesNoSecret(t, write.name+" of an outsider", response.Body.String())
		if refusal := apitest.DecodeBody[apitest.RefusedAnswer](t, response); response.Code != http.StatusServiceUnavailable || refusal.Code != "ENVOY_UNAVAILABLE" {
			t.Errorf("%s of an outsider: %d %s, want 503 ENVOY_UNAVAILABLE", write.name, response.Code, response.Body)
		}
	}
}

func TestAHoldersOwnProjectAndOwnerCountBesideItsStoredRow(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	apitest.SeedExec(t, w.Rig.Database, "an agent with its own row alone", `insert into agent_sessions (id, project_key) values ($1, $2)`, ownRowOnly, apitest.SightHidden)
	for _, row := range []struct {
		name, session, project, owner, reader string
		named                                 bool
	}{
		{"no stored row and a hidden project", unplaced, apitest.SightHidden, "", apitest.SightOutsider, false},
		{"a stored row in a seen project and a hidden project", seenAgent, apitest.SightHidden, "", apitest.SightOutsider, false},
		{"a stored row in a seen project and that project", seenAgent, apitest.SightSeen, "", apitest.SightOutsider, true},
		{"no stored row, for the limited reader", unplaced, "", apitest.SightRestricted, apitest.SightRestricted, true},
		{"no stored row, for another person", unplaced, "", apitest.SightControl, apitest.SightRestricted, false},
		{"no stored row and a hidden project, for the limited reader", unplaced, apitest.SightHidden, apitest.SightRestricted, apitest.SightRestricted, false},
		{"a stored row in a hidden project, for the limited reader", secretAgent, "", apitest.SightRestricted, apitest.SightRestricted, false},
		{"its own row alone in a hidden project, for the limited reader", ownRowOnly, "", apitest.SightRestricted, apitest.SightRestricted, false},
	} {
		title := agentTitles[row.session]
		holder := map[string]any{"kind": "session", "id": row.session, "origin": agentOrigin(title)}
		for member, value := range map[string]string{"project": row.project, "owner": row.owner} {
			if value != "" {
				holder[member] = value
			}
		}
		claimedBy, _ := json.Marshal(holder)
		apitest.SeedExec(t, w.Rig.Database, "the claim of "+row.name, `update issues set claimed_at = now(), claimed_by = $2::text::jsonb where key = $1`, w.Seen.Issue, string(claimedBy))
		for _, down := range []bool{false, true} {
			w.listener.set(func(l *agentListener) { l.down = down })
			for _, write := range w.claimWrites(t) {
				response := write.send(w.Seen.Issue, row.reader)
				body, what := response.Body.String(), fmt.Sprintf("%s of %s, listener down %t", write.name, row.name, down)
				if down {
					if response.Code != http.StatusServiceUnavailable {
						t.Errorf("%s: %d %s, want 503", what, response.Code, body)
					}
				} else if refusal := claimRefusalOf(t, what, response, "ISSUE_CLAIMED"); !row.named && refusal.Claim.Actor != (model.Actor{Kind: "system", ID: "dispatch"}) {
					t.Errorf("%s: %s, want a holder that is not named", what, body)
				}
				if strings.Contains(body, row.session) != row.named {
					t.Errorf("%s: %s, want the holder named: %t", what, body, row.named)
				}
				if strings.Contains(body, strings.Fields(title)[0]) || strings.Contains(body, apitest.SightHidden) {
					t.Errorf("%s: %s, want no title, no place and no hidden project", what, body)
				}
			}
		}
	}
}

func TestAKeyedAnswerInPiecesIsJudgedWhole(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(*agentWorld) {})
	head := fmt.Sprintf(`{"code":"ISSUE_CLAIMED","error":"session %s (%s) claimed this issue at noon; ask it","note":%q`,
		secretAgent, secretTitle, strings.Repeat("x", core.KeyedAnswerKeptForTest))
	tail := fmt.Sprintf(`,"claim":{"actor":{"kind":"session","id":%q,"origin":{"session_title":%q}},"at":"2026-12-30T12:00:00Z"}}`, secretAgent, secretTitle)
	response := httptest.NewRecorder()
	testserver.DirectServer(w.Rig.Deps).ShowAgentsByCaller(func(writer http.ResponseWriter, r *http.Request) {
		answer := core.NewKeyedAnswerForTest(core.KeyedAnswerFieldsForTest{W: writer, Request: r})
		answer.Header().Set("Content-Type", "application/json")
		answer.WriteHeader(http.StatusConflict)
		for _, piece := range []string{head, tail} {
			if _, err := answer.Write([]byte(piece)); err != nil {
				t.Errorf("write a piece of the answer: %v", err)
			}
		}
		core.KeyedAnswerDeliverForTest(answer)
	})(response, httptest.NewRequest(http.MethodPost, "/", nil))
	refusal := claimRefusalOf(t, "a refusal in two pieces", response, "ISSUE_CLAIMED")
	if refusal.Claim.Actor != (model.Actor{Kind: "system", ID: "dispatch"}) || response.Body.Len() <= core.KeyedAnswerKeptForTest {
		t.Errorf("a refusal in two pieces: %d bytes with the holder %+v, want all of it and no holder named", response.Body.Len(), refusal.Claim.Actor)
	}
	requireNamesNoSecret(t, "a refusal in two pieces", response.Body.String())
}

type attemptRead struct {
	Target     string  `json:"target"`
	SessionID  *string `json:"session_id"`
	EnvelopeID *string `json:"envelope_id"`
	Error      *string `json:"error"`
	Resolve    *string `json:"resolve_error"`
}

func attemptsRead(t *testing.T, body string) []string {
	t.Helper()
	var found []string
	var walk func(json.RawMessage)
	walk = func(encoded json.RawMessage) {
		var members map[string]json.RawMessage
		var items []json.RawMessage
		if json.Unmarshal(encoded, &members) == nil {
			_, attempt := members["envelope_id"]
			_, mention := members["delivery"]
			if attempt || mention {
				var read attemptRead
				if err := json.Unmarshal(encoded, &read); err != nil {
					t.Fatalf("decode the attempt %s: %v", encoded, err)
				}
				text, _ := json.Marshal(read)
				found = append(found, string(text))
			}
			for _, member := range members {
				walk(member)
			}
		} else if json.Unmarshal(encoded, &items) == nil {
			for _, item := range items {
				walk(item)
			}
		}
	}
	walk(json.RawMessage(body))
	slices.Sort(found)
	return slices.Compact(found)
}

func (w *agentWorld) posted(t *testing.T, kind, target, delivery string) string {
	t.Helper()
	input := map[string]any{"body": "A question to an agent.", "delivery": delivery}
	if kind == "message" {
		input["target"] = target
		message := apitest.CreateIssueMessage(t, w.Rig.Handler, w.Seen.Issue, input, apitest.SightControl)
		testserver.SettledMessageDelivery(t, w.Rig.Database, message.ID, 1)
		return message.ID
	}
	return w.mentioned(t, target, input)
}

func (w *agentWorld) mentioned(t *testing.T, target string, input map[string]any) string {
	t.Helper()
	input["mentions"] = []map[string]any{{"target": target}}
	response := w.as(t, apitest.SightControl, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", input)
	if response.Code != http.StatusCreated {
		t.Fatalf("mention %s: %d %s", target, response.Code, response.Body)
	}
	id := apitest.DecodeBody[model.Comment](t, response).ID
	testserver.SettledCommentDeliveries(t, w.Rig.Database, id)
	return id
}

func (w *agentWorld) read(t *testing.T, login, path string) string {
	t.Helper()
	response := w.as(t, login, http.MethodGet, path, nil)
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s as %s: %d %s", path, login, response.Code, response.Body)
	}
	return response.Body.String()
}

func TestADeliveryTellsOfItsAgentOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	type post struct{ kind, target, delivery, twin string }
	posts := map[string]post{}
	paths := map[string][]string{}
	openly := map[string]string{}
	w := newAgentWorld(t, func(w *agentWorld) {
		for _, kind := range []string{"comment", "message"} {
			for _, row := range []post{
				{target: "session:" + secretAgent, delivery: "steer", twin: "session:" + noAgent},
				{target: "session:" + secretAgent, delivery: "btw"},
				{target: "role:" + openRole, delivery: "steer", twin: "role:" + emptyRole},
				{target: "role:" + openRole, delivery: "btw"},
				{target: "session:" + seenAgent, delivery: "steer"},
			} {
				row.kind = kind
				if row.twin != "" {
					row.twin = w.posted(t, kind, row.twin, row.delivery)
				}
				id := w.posted(t, kind, row.target, row.delivery)
				posts[id] = row
				paths[id] = []string{"/api/v1/" + kind + "s/" + id, "/api/v2/" + kind + "s/" + id}
				for _, path := range paths[id] {
					openly[path] = w.read(t, apitest.SightControl, path)
				}
			}
		}
	})
	for id, post := range posts {
		for _, path := range paths[id] {
			name := post.target + " in " + post.delivery + " at " + strings.Replace(path, id, "{id}", 1)
			if told := w.read(t, apitest.SightControl, path); told != openly[path] {
				t.Errorf("%s as who sees the agent: %s, want what a public deployment reads: %s", name, told, openly[path])
			}
			shown := w.read(t, apitest.SightOutsider, path)
			if post.target == "session:"+seenAgent {
				want := strings.ReplaceAll(openly[path], " ("+seenTitle+")", "")
				if want == openly[path] || shown != want {
					t.Errorf("%s as an outsider: %s, want it without the agent's title: %s", name, shown, want)
				}
				continue
			}
			requireNamesNoSecret(t, name, strings.ReplaceAll(shown, secretAgent, ""))
			if strings.HasPrefix(post.target, "role:") {
				requireNamesNoSecret(t, name, shown)
			}
			if post.twin == "" {
				if attempts := attemptsRead(t, shown); len(attempts) == 0 || strings.Contains(strings.Join(attempts, ""), "envelope-for-") {
					t.Errorf("%s as an outsider: %q, want its attempts without the envelope", name, attempts)
				}
				continue
			}
			twin := strings.Replace(path, id, post.twin, 1)
			want := strings.NewReplacer(noAgent, secretAgent, emptyRole, openRole).Replace(strings.Join(attemptsRead(t, w.read(t, apitest.SightOutsider, twin)), "\n"))
			if got := strings.Join(attemptsRead(t, shown), "\n"); got != want || got == "" {
				t.Errorf("%s as an outsider:\n%s\nwant what one that names nobody reads:\n%s", name, got, want)
			}
		}
	}
	w.tie(t, seenAgent, apitest.SightOutsider)
	for id, post := range posts {
		for _, path := range paths[id] {
			if post.target == "session:"+seenAgent {
				if shown := w.read(t, apitest.SightOutsider, path); shown != openly[path] {
					t.Errorf("GET %s as who may read the agent's conversation: %s, want %s", path, shown, openly[path])
				}
			}
		}
	}
	w.HiddenNoLonger(t)
	for path, want := range openly {
		if shown := w.read(t, apitest.SightOutsider, path); shown != want {
			t.Errorf("GET %s once no project is private: %s, want %s", path, shown, want)
		}
	}
}

func TestADeliverysReasonGoesOutWhereNothingInItIsHidden(t *testing.T) {
	t.Parallel()
	const withheld = "the reason is not shown to you"
	const report = "the tool stopped at step 3"
	const lapsed = "role " + openRole + " holder %s lapsed; claim retained (last seen unavailable)"
	var toRole, toSeen, toSecret, reported string
	w := newAgentWorld(t, func(w *agentWorld) {
		toRole = w.posted(t, "comment", "role:"+openRole, "btw")
		toSeen = w.posted(t, "comment", "session:"+seenAgent, "btw")
		toSecret = w.posted(t, "comment", "session:"+secretAgent, "btw")
		reported = w.posted(t, "comment", "session:"+seenAgent, "btw")
		if response := apitest.BearerRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/comments/"+reported+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": seenAgent}, "attempt": 1, "error": report,
		}); response.Code != http.StatusOK {
			t.Fatalf("the agent reports a failure: %d %s", response.Code, response.Body)
		}
	})
	reads := func(what, login, comment, want string) {
		t.Helper()
		read := apitest.DecodeBody[core.CommentRead](t, w.as(t, login, http.MethodGet, "/api/v1/comments/"+comment, nil)).Comment.Deliveries
		if len(read) != 1 || read[0].Error == nil || *read[0].Error != want {
			t.Errorf("%s as %s reads %+v, want the reason %q", what, login, read, want)
		}
	}
	type reason struct {
		what, comment string
		session       any
		text, want    string
	}
	stored := func(comment string, session any, text string) {
		t.Helper()
		apitest.SeedExec(t, w.Rig.Database, "a stored reason", `
			update comment_deliveries set state = 'failed', session_id = $2, error = $3 where comment_id = $1`, comment, session, text)
	}
	judged := func(rows []reason) {
		t.Helper()
		for _, row := range rows {
			stored(row.comment, row.session, row.text)
			reads(row.what, apitest.SightControl, row.comment, row.text)
			reads(row.what, apitest.SightOutsider, row.comment, row.want)
		}
	}
	unknown, listener := "the lane of "+secretAgent+" is full", "envoy listener answered: "
	past := fmt.Sprintf(core.IntentPastBoundFormat, 24)
	judged([]reason{
		{"a role that nobody holds", toRole, nil, "no holder for role " + openRole, "no holder for role " + openRole},
		{"a role by the words of the role service", toRole, nil, rolesend.Words("holder_lapsed"), rolesend.Words("holder_lapsed")},
		{"a role whose hidden holder lapsed", toRole, nil, fmt.Sprintf(lapsed, secretAgent), "no holder for role " + openRole},
		{"a role whose seen holder lapsed", toRole, nil, fmt.Sprintf(lapsed, seenAgent), fmt.Sprintf(lapsed, seenAgent)},
		{"a role past the bound", toRole, nil, past, past},
		{"a hidden agent in a wording that is not listed", toSecret, secretAgent, unknown, "no live session " + secretAgent},
		{"a hidden agent in the listener's own words", toSecret, secretAgent, listener + "too many sends", "no live session " + secretAgent},
		{"a hidden agent past the bound", toSecret, secretAgent, past, past},
		{"a seen agent's own report", toSeen, seenAgent, report, withheld},
		{"a seen agent in the listener's own words", toSeen, seenAgent, listener + unknown, listener + withheld},
		{"a seen agent that is gone", toSeen, seenAgent, "no live session " + seenAgent, "no live session " + seenAgent},
	})
	for text, want := range map[string]string{unknown: withheld, listener + unknown: listener + withheld} {
		stored(toRole, nil, text)
		for _, login := range []string{apitest.SightControl, apitest.SightOutsider} {
			reads("a role in a wording that is not listed", login, toRole, want)
		}
	}
	reads("a report", apitest.SightControl, reported, report)
	reads("a report", apitest.SightOutsider, reported, withheld)
	w.tie(t, seenAgent, apitest.SightOutsider)
	reads("a report of an agent that the reader may read", apitest.SightOutsider, reported, report)
	judged([]reason{
		{"a readable agent in the listener's own words", toSeen, seenAgent, listener + "too many sends", listener + "too many sends"},
		{"a readable agent whose reason names a hidden one", toSeen, seenAgent, "handed over: no live session " + secretAgent, withheld},
	})
}

func TestAListOfPostsTellsOfTheirAgentsOnlyToWhoMaySeeThem(t *testing.T) {
	t.Parallel()
	const neighbour = "neighbour@example.com"
	const neighboursAgent = "session-of-NEIGHBOUR-0001"
	openly := map[string]string{}
	var paths []string
	w := newAgentWorld(t, func(w *agentWorld) {
		for _, kind := range []string{"comment", "message"} {
			w.posted(t, kind, "session:"+secretAgent, "steer")
			w.posted(t, kind, "role:"+openRole, "btw")
			w.posted(t, kind, "session:"+seenAgent, "steer")
		}
		for _, person := range []string{apitest.SightControl, apitest.SightOutsider} {
			ask := testserver.SeededID(t, w.Rig, "ask", "/api/v1/issues/"+w.Seen.Issue+"/asks", map[string]any{"question": "Which agent takes it?", "asked_of": person})
			for _, agent := range []string{secretAgent, seenAgent} {
				w.mentioned(t, "session:"+agent, map[string]any{"body": "Can this one?", "delivery": "steer", "ask_id": ask})
			}
		}
		paths = []string{
			"/api/v1/issues/" + w.Seen.Issue + "/comments", "/api/v2/issues/" + w.Seen.Issue + "/comments", "/api/v2/issues/" + w.Seen.Issue + "/comments?limit=5",
			"/api/v1/issues/" + w.Seen.Issue + "/messages", "/api/v2/issues/" + w.Seen.Issue + "/messages",
			"/api/v2/me/inbox",
		}
		for _, path := range paths {
			openly[path] = w.read(t, apitest.SightControl, path)
			if !strings.Contains(openly[path], secretTitle) || !strings.Contains(openly[path], seenTitle) {
				t.Fatalf("GET %s while every project is public: %s, want both agents by their titles", path, openly[path])
			}
		}
	})
	for _, path := range slices.Concat(paths, paths) {
		if told := w.read(t, apitest.SightControl, path); path != "/api/v2/me/inbox" && told != openly[path] {
			t.Errorf("GET %s as who sees the agents: %s, want what a public deployment reads: %s", path, told, openly[path])
		} else if !strings.Contains(told, secretTitle) || !strings.Contains(told, seenTitle) {
			t.Errorf("GET %s as who sees the agents: %s, want both by their titles", path, told)
		}
		shown := w.read(t, apitest.SightOutsider, path)
		unnamed := strings.ReplaceAll(strings.ReplaceAll(shown, "session:"+secretAgent, ""), "no live session "+secretAgent, "")
		if strings.HasSuffix(path, "/messages") {
			unnamed = strings.Replace(unnamed, `"session_id":"`+secretAgent+`"`, "", 1)
		}
		requireNamesNoSecret(t, "GET "+path, unnamed)
		if strings.Contains(shown, seenTitle) || !strings.Contains(shown, "session "+seenAgent+" does not advertise steer") {
			t.Errorf("GET %s as an outsider: %s, want the seen agent without its title", path, shown)
		}
	}

	testserver.SeedMember(t, w.Rig.Database, w.Rig.Deps, neighbour, "restricted", apitest.SightSeen)
	w.tie(t, seenAgent, neighbour)
	for _, path := range paths[:3] {
		for range 2 {
			if told, shown := w.read(t, neighbour, path), w.read(t, apitest.SightRestricted, path); !strings.Contains(told, seenTitle) || strings.Contains(shown, seenTitle) {
				t.Errorf("GET %s by two members on the same project: the agent's own person reads %s\nand the other %s\nwant the title for its person alone", path, told, shown)
			}
		}
	}

	w.tie(t, seenAgent, apitest.SightOutsider)
	for _, path := range paths[:3] {
		before := w.read(t, apitest.SightOutsider, path)
		if !strings.Contains(before, seenTitle) {
			t.Errorf("GET %s as who may read the agent's conversation: %s, want its title", path, before)
		}
	}
	w.place(t, seenAgent, apitest.SightHidden)
	for _, path := range paths[:3] {
		if after := w.read(t, apitest.SightOutsider, path); strings.Contains(after, seenTitle) || !strings.Contains(after, "no live session "+seenAgent) {
			t.Errorf("GET %s once the agent's own project (agent_sessions) and one that it worked in (session_projects) are hidden, either of which hides it: %s, want it to read as no session", path, after)
		}
	}
}

func recipientsOf(t *testing.T, response *httptest.ResponseRecorder) model.WriteRecipients {
	t.Helper()
	answer := apitest.DecodeBody[struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, response)
	if response.Code != http.StatusCreated || answer.Recipients == nil {
		t.Fatalf("the write: %d %s, want 201 with its recipients", response.Code, response.Body)
	}
	recipients := *answer.Recipients
	recipients.EventIDs = nil
	recipients.Items = slices.DeleteFunc(recipients.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" })
	slices.SortFunc(recipients.Items, func(x, y model.WriteRecipient) int { return strings.Compare(x.Kind+x.ID, y.Kind+y.ID) })
	for index := range recipients.Items {
		for attempt := range recipients.Items[index].Attempts {
			recipients.Items[index].Attempts[attempt].ItemID = ""
		}
	}
	return recipients
}

func TestAWriteNamesARecipientOnlyToWhoMaySeeIt(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(w *agentWorld) { w.claimedBy(t, w.Seen.Issue, secretAgent) })
	comment := func(login, route, key string, targets ...string) *httptest.ResponseRecorder {
		t.Helper()
		apitest.SeedExec(t, w.Rig.Database, "route the issue", `update issues set route = nullif($2, '') where key = $1`, w.Seen.Issue, route)
		body := map[string]any{"body": "A word to who follows."}
		if len(targets) != 0 {
			mentions := make([]map[string]any, len(targets))
			for index, target := range targets {
				mentions[index] = map[string]any{"target": target}
			}
			body["mentions"], body["delivery"] = mentions, "steer"
		}
		return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", body, login, key)
	}
	seen := model.WriteRecipient{Kind: "session", ID: seenAgent, State: "subscribed"}
	for _, row := range []struct {
		name, login, route string
		known              bool
		want               []model.WriteRecipient
	}{
		{"who sees the agent, by its hidden role", apitest.SightControl, "role:" + secretRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: secretRole, State: "routed", SessionID: new(secretAgent)}, seen}},
		{"an outsider, by its hidden role", apitest.SightOutsider, "role:" + secretRole, true, []model.WriteRecipient{seen}},
		{"who sees the agent, by an open role", apitest.SightControl, "role:" + openRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: openRole, State: "routed", SessionID: new(secretAgent)}, seen}},
		{"an outsider, by an open role", apitest.SightOutsider, "role:" + openRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: openRole, State: "will_keep"}, seen}},
		{"an outsider, by a role that nobody holds", apitest.SightOutsider, "role:" + emptyRole, true,
			[]model.WriteRecipient{{Kind: "role", ID: emptyRole, State: "will_keep"}, seen}},
		{"an outsider, by no role", apitest.SightOutsider, "", true, []model.WriteRecipient{seen}},
		{"a limited member, by an open role", apitest.SightRestricted, "role:" + openRole, false,
			[]model.WriteRecipient{{Kind: "role", ID: openRole, State: "will_keep"}, seen}},
	} {
		response := comment(row.login, row.route, "")
		got := recipientsOf(t, response)
		if got.Known != row.known || !reflect.DeepEqual(got.Items, row.want) {
			t.Errorf("a comment of %s: %s, want known %t and %+v", row.name, response.Body, row.known, row.want)
		}
	}

	for _, row := range []struct{ name, target, twin string }{
		{"an agent", "session:" + secretAgent, "session:" + noAgent},
		{"a role of a hidden project", "role:" + secretRole, "role:" + noSuchRole},
		{"an open role", "role:" + openRole, "role:" + emptyRole},
	} {
		asTwin := strings.NewReplacer(secretAgent, noAgent, secretRole, noSuchRole, openRole, emptyRole)
		key, twinKey := uuid.NewString(), uuid.NewString()
		first, twin := comment(apitest.SightOutsider, "", key, row.target), comment(apitest.SightOutsider, "", twinKey, row.twin)
		for _, id := range []string{apitest.DecodeBody[model.Comment](t, first).ID, apitest.DecodeBody[model.Comment](t, twin).ID} {
			testserver.SettledCommentDeliveries(t, w.Rig.Database, id)
		}
		again, twinAgain := comment(apitest.SightOutsider, "", key, row.target), comment(apitest.SightOutsider, "", twinKey, row.twin)
		if !apitest.Replayed(again) || !apitest.Replayed(twinAgain) {
			t.Fatalf("%s named twice under one key: %s, want the first answer again", row.name, again.Body)
		}
		for what, pair := range map[string][2]*httptest.ResponseRecorder{"first": {first, twin}, "again": {again, twinAgain}} {
			named, unknown := recipientsOf(t, pair[0]), recipientsOf(t, pair[1])
			encoded, _ := json.Marshal(named)
			want, _ := json.Marshal(unknown)
			if len(named.Items) != 2 || asTwin.Replace(string(encoded)) != string(want) {
				t.Errorf("%s that an outsider names itself, %s: %s, want what one that names nobody reads: %s", row.name, what, encoded, want)
			}
			requireNamesNoSecret(t, row.name+" that an outsider names itself, "+what, strings.NewReplacer(row.target, "", secretRole, "", secretAgent, "").Replace(pair[0].Body.String()))
			if !strings.HasPrefix(row.target, "session:") && strings.Contains(pair[0].Body.String(), secretAgent) {
				t.Errorf("%s that an outsider names itself, %s: %s, want its holder unnamed", row.name, what, pair[0].Body)
			}
		}
	}
}

func TestARepeatIsJudgedForTheCallerOfThatMoment(t *testing.T) {
	t.Parallel()
	w := newAgentWorld(t, func(w *agentWorld) { w.claimedBy(t, w.SeenWaiting, secretAgent) })
	key, claimKey := uuid.NewString(), uuid.NewString()
	apitest.SeedExec(t, w.Rig.Database, "route the issue", `update issues set route = $2 where key = $1`, w.Seen.Issue, "role:"+openRole)
	send := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", map[string]any{
			"body": "Who holds the role?", "delivery": "btw", "mentions": []map[string]any{{"target": "role:" + openRole}},
		}, apitest.SightOutsider, key)
	}
	first := send()
	id := apitest.DecodeBody[model.Comment](t, first).ID
	testserver.SettledCommentDeliveries(t, w.Rig.Database, id)
	hidden := send()
	for what, response := range map[string]*httptest.ResponseRecorder{"first": first, "again": hidden} {
		if response.Code != http.StatusCreated {
			t.Fatalf("the comment, %s: %d %s", what, response.Code, response.Body)
		}
		requireNamesNoSecret(t, "the comment's answer, "+what, response.Body.String())
	}
	claim := func() *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.SeenWaiting+"/claim", map[string]any{}, apitest.SightOutsider, claimKey)
	}
	for _, what := range []string{"first", "again"} {
		response := claim()
		claimRefusalOf(t, "the claim's answer, "+what, response, "ISSUE_CLAIMED")
		requireNamesNoSecret(t, "the claim's answer, "+what, response.Body.String())
	}
	w.HiddenNoLonger(t)
	if shown := claim(); !strings.Contains(claimRefusalOf(t, "the claim once no project is private", shown, "ISSUE_CLAIMED").Error, secretAgent) {
		t.Errorf("the same claim once no project is private: %s, want its holder", shown.Body)
	}
	if shown := send(); !apitest.Replayed(shown) || !strings.Contains(shown.Body.String(), secretAgent) {
		t.Errorf("the same request once no project is private: %s, want the holder of the role", shown.Body)
	}
}
