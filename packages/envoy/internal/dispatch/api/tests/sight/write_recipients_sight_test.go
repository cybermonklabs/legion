//go:build testhooks

package sight_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/routedrives"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/outbox"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	agentOfHidden   = apitest.SightHiddenSession
	agentOfSeen     = "session-of-SEEN-0001"
	agentOfNobody   = "session-of-NOBODY-0001"
	roleOfHidden    = "legion-hidden-tester"
	roleOfNoProject = "legion-nosuch-tester"
	roleHeld        = "reviewer"
	roleUnheld      = "nobodys-role"
	nativeOfHidden  = "session-of-HIDDEN-0002"
	nativeOfSeen    = "session-of-SEEN-0002"
	everyIssue      = "notifications.dispatch.issue.>"
)

type recipientWorld struct {
	*routedrives.SightFixture
	roles         *apitest.HeldRoles
	statements    *apitest.PoolStatements
	interestsDown atomic.Bool
}

func newRecipientWorld(t *testing.T) *recipientWorld {
	t.Helper()
	w := &recipientWorld{roles: &apitest.HeldRoles{}, statements: &apitest.PoolStatements{}}
	w.roles.Hold(roleOfHidden, agentOfHidden)
	w.roles.Hold(roleHeld, agentOfHidden)
	listener := httptest.NewServer(http.HandlerFunc(w.listen))
	testcleanup.Add(t, listener.Close)
	rig := testserver.NewBrokerTokenRigOn(t, testserver.TestServerOptions{TestHooks: true, EnvoyURL: listener.URL, NoAgentPublisher: true, Tracer: w.statements})
	api.ServerDepsForTest(rig.Served).ResolveWriteDestinations = func(ctx context.Context, envoy func() context.Context, ids []int64) ([]model.WriteEventDestinations, error) {
		return outbox.SelectWriteDestinations(ctx, envoy, outbox.Deps{Store: rig.Database, RoleClaims: w.roles, Sessions: w.roles}, ids)
	}
	routedrives.SightFixtureOn(t, rig, func(f *routedrives.SightFixture) {
		w.SightFixture = f
		apitest.SeedExec(t, rig.Database, "place an agent in SEEN", `insert into session_projects (session_id, project_key) values ($1, $2)`, agentOfSeen, apitest.SightSeen)
		claimed := apitest.BearerRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+f.Seen.Issue+"/claim",
			map[string]any{"actor": map[string]any{"kind": "session", "id": agentOfHidden}})
		apitest.WantStatus(t, "HIDDEN's agent claims SEEN's issue", claimed, http.StatusOK)
	})
	return w
}

func (w *recipientWorld) listen(response http.ResponseWriter, r *http.Request) {
	answer := func(status int, body any) {
		response.WriteHeader(status)
		_ = json.NewEncoder(response).Encode(body)
	}
	known := []string{agentOfHidden, agentOfSeen}
	record := func(session string) map[string]any {
		capabilities := []string{"btw"}
		if session == agentOfSeen {
			capabilities = append(capabilities, "steer")
		}
		return map[string]any{"session_id": session, "title": "The title of " + session, "roles": []string{}, "capabilities": capabilities,
			"state": "live", "last_seen": time.Now().UnixMilli()}
	}
	if session, found := strings.CutPrefix(r.URL.Path, "/v1/registry/"); found {
		if !slices.Contains(known, session) {
			answer(http.StatusNotFound, map[string]any{"error": "no live session " + session})
			return
		}
		answer(http.StatusOK, record(session))
		return
	}
	if role, found := strings.CutPrefix(r.URL.Path, "/v1/roles/"); found {
		holder := w.roles.Of(role)
		if holder == "" {
			answer(http.StatusNotFound, map[string]any{"error": "no holder for role " + role, "reason": "unclaimed"})
			return
		}
		held := record(holder)
		held["role"], held["holder"], held["holder_state"] = role, holder, "live"
		answer(http.StatusOK, held)
		return
	}
	switch r.Method + " " + r.URL.Path {
	case "GET /v1/sessions":
		answer(http.StatusOK, []map[string]any{record(agentOfHidden), record(agentOfSeen)})
	case "GET /v1/interests/":
		if w.interestsDown.Load() {
			answer(http.StatusInternalServerError, map[string]any{"error": "the interests cannot be read"})
			return
		}
		rows := []map[string]any{}
		if topics := apitest.ListenerTopicsMatching([]string{everyIssue}, r.URL.Query().Get("subject")); len(topics) != 0 {
			for _, session := range known {
				rows = append(rows, map[string]any{"session_id": session, "topics": topics, "updated_at": time.Now().UnixMilli()})
			}
		}
		answer(http.StatusOK, rows)
	case "POST /v1/messages/send":
		var send struct {
			TargetSession string `json:"target_session"`
		}
		_ = json.NewDecoder(r.Body).Decode(&send)
		answer(http.StatusOK, map[string]any{"event_id": "envelope-for-" + send.TargetSession, "recipient": send.TargetSession})
	default:
		answer(http.StatusNotFound, map[string]any{"error": "not found"})
	}
}

func (w *recipientWorld) commented(t *testing.T, login, route, key string, targets ...string) *httptest.ResponseRecorder {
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

func (w *recipientWorld) commentedTwice(t *testing.T, route, target string, between func()) map[string]model.WriteRecipients {
	t.Helper()
	return w.sentTwice(t, "a comment to "+target, func(key string) *httptest.ResponseRecorder {
		return w.commented(t, apitest.SightOutsider, route, key, target)
	}, between)
}

func (w *recipientWorld) messagedTwice(t *testing.T, target string) map[string]model.WriteRecipients {
	t.Helper()
	return w.sentTwice(t, "a message to "+target, func(key string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/messages",
			map[string]any{"body": "A word to one alone.", "target": target, "delivery": "steer"}, apitest.SightOutsider, key)
	}, func() {})
}

func (w *recipientWorld) sentTwice(t *testing.T, what string, send func(key string) *httptest.ResponseRecorder, between func()) map[string]model.WriteRecipients {
	t.Helper()
	key := uuid.NewString()
	first := send(key)
	post := apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, first).ID
	testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, post)
	between()
	again := send(key)
	if apitest.Replayed(first) || !apitest.Replayed(again) {
		t.Fatalf("%s sent twice under one key: %s, want the first answer again", what, again.Body)
	}
	return map[string]model.WriteRecipients{"first": recipientsOf(t, first), "again": recipientsOf(t, again)}
}

func recipientsOf(t *testing.T, response *httptest.ResponseRecorder) model.WriteRecipients {
	t.Helper()
	return recipientsAnswered(t, response, http.StatusCreated)
}

func recipientsAnswered(t *testing.T, response *httptest.ResponseRecorder, status int) model.WriteRecipients {
	t.Helper()
	answer := apitest.DecodeBody[struct {
		Recipients *model.WriteRecipients `json:"write_recipients"`
	}](t, response)
	if response.Code != status || answer.Recipients == nil {
		t.Fatalf("the write: %d %s, want %d with its recipients", response.Code, response.Body, status)
	}
	recipients := *answer.Recipients
	recipients.EventIDs = nil
	recipients.Items = slices.DeleteFunc(recipients.Items, func(item model.WriteRecipient) bool { return item.Kind == "person" })
	for index := range recipients.Items {
		for attempt := range recipients.Items[index].Attempts {
			recipients.Items[index].Attempts[attempt].ItemID = ""
		}
	}
	return recipients
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	encoded, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(encoded)
}

func TestAWriteNamesEachRecipientOnlyToWhoSeesIt(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	seen := model.WriteRecipient{Kind: "session", ID: agentOfSeen, State: "subscribed"}
	role := func(id, state string, holder *string) model.WriteRecipient {
		return model.WriteRecipient{Kind: "role", ID: id, State: state, SessionID: holder}
	}
	for _, row := range []struct {
		name, login, route string
		known              bool
		want               []model.WriteRecipient
	}{
		{"a member of the private project, by its role", apitest.SightControl, "role:" + roleOfHidden, true,
			[]model.WriteRecipient{role(roleOfHidden, "routed", new(agentOfHidden)), seen}},
		{"an outsider, by the private project's role", apitest.SightOutsider, "role:" + roleOfHidden, true, []model.WriteRecipient{seen}},
		{"an outsider, by a role of no project", apitest.SightOutsider, "role:" + roleOfNoProject, true, []model.WriteRecipient{seen}},
		{"a member of the private project, by a role that its agent holds", apitest.SightControl, "role:" + roleHeld, true,
			[]model.WriteRecipient{role(roleHeld, "routed", new(agentOfHidden)), seen}},
		{"an outsider, by a role that the private project's agent holds", apitest.SightOutsider, "role:" + roleHeld, true,
			[]model.WriteRecipient{role(roleHeld, "will_keep", nil), seen}},
		{"an outsider, by a role that nobody holds", apitest.SightOutsider, "role:" + roleUnheld, true,
			[]model.WriteRecipient{role(roleUnheld, "will_keep", nil), seen}},
		{"a member of the private project, by no role", apitest.SightControl, "", true,
			[]model.WriteRecipient{{Kind: "session", ID: agentOfHidden, State: "routed"}, seen}},
		{"an outsider, by no role", apitest.SightOutsider, "", true, []model.WriteRecipient{seen}},
		{"a limited member, by a role that the private project's agent holds", apitest.SightRestricted, "role:" + roleHeld, false,
			[]model.WriteRecipient{role(roleHeld, "will_keep", nil)}},
	} {
		got := recipientsOf(t, w.commented(t, row.login, row.route, uuid.NewString()))
		if got.Known != row.known || !reflect.DeepEqual(got.Items, row.want) {
			t.Errorf("a comment of %s names %s, want known %t and %s", row.name, asJSON(t, got), row.known, asJSON(t, row.want))
		}
	}
	apitest.SeedExec(t, w.Rig.Database, "the agent in sight is the limited member's own and used a login that names the project", `
		insert into agent_sessions (id, target_project_keys, person) values ($1, array[$2::text], $3)
		on conflict (id) do update set target_project_keys = excluded.target_project_keys, person = excluded.person`, agentOfSeen, apitest.SightSeen, apitest.SightRestricted)
	for _, step := range []struct {
		name   string
		signIn bool
		want   []model.WriteRecipient
	}{
		{"where only their token named the agent", false, []model.WriteRecipient{role(roleHeld, "will_keep", nil)}},
		{"where they signed in to the agent", true, []model.WriteRecipient{role(roleHeld, "will_keep", nil), seen}},
	} {
		if step.signIn {
			if _, err := access.TieSession(t.Context(), w.Rig.Database.Pool, agentOfSeen, apitest.SightRestricted, access.ProofHeld); err != nil {
				t.Fatal(err)
			}
		}
		if got := recipientsOf(t, w.commented(t, apitest.SightRestricted, "role:"+roleHeld, uuid.NewString())); got.Known || !reflect.DeepEqual(got.Items, step.want) {
			t.Errorf("a comment of a limited member, %s, names %s, want known false and %s", step.name, asJSON(t, got), asJSON(t, step.want))
		}
	}
}

// fanoutNames is a fan-out whose sessions follow every issue.
type fanoutNames struct {
	sessions   []string
	incomplete bool
	silent     error
}

func (f fanoutNames) Followers(_ context.Context, topic string) (envoybus.TopicFollowers, error) {
	known := envoybus.TopicFollowers{Incomplete: f.incomplete}
	if topics := apitest.ListenerTopicsMatching([]string{everyIssue}, topic); len(topics) != 0 {
		for _, session := range f.sessions {
			known.Followers = append(known.Followers, native.FanoutFollower{Session: session, Topics: topics})
		}
	}
	return known, f.silent
}

func TestAWriteNamesNativeFollowersToWhoSeesThem(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	apitest.SeedExec(t, w.Rig.Database, "place the native agents", `insert into session_projects (session_id, project_key) values ($1, $2), ($3, $4)`,
		nativeOfSeen, apitest.SightSeen, nativeOfHidden, apitest.SightHidden)
	subscribed := func(session string) model.WriteRecipient {
		return model.WriteRecipient{Kind: "session", ID: session, State: "subscribed"}
	}
	whole := fanoutNames{sessions: []string{nativeOfSeen, nativeOfHidden, agentOfSeen}}
	incomplete, silent := whole, whole
	incomplete.incomplete, silent.silent = true, errors.New("fan-out gave no answer for its slices [3]")
	inSight := []model.WriteRecipient{subscribed(agentOfSeen), subscribed(nativeOfSeen)}
	for _, row := range []struct {
		name, login   string
		fanout        fanoutNames
		interestsDown bool
		known         bool
		want          []model.WriteRecipient
	}{
		{"a member of the private project", apitest.SightControl, whole, false, true, []model.WriteRecipient{
			{Kind: "session", ID: agentOfHidden, State: "routed"}, subscribed(agentOfSeen), subscribed(nativeOfHidden), subscribed(nativeOfSeen)}},
		{"an outsider", apitest.SightOutsider, whole, false, true, inSight},
		{"an outsider, while fan-out cannot read what one session follows", apitest.SightOutsider, incomplete, false, false, inSight},
		{"an outsider, while a slice is silent", apitest.SightOutsider, silent, false, false, inSight},
		{"an outsider, while the listener does not answer", apitest.SightOutsider, whole, true, false, inSight},
	} {
		api.ServerDepsForTest(w.Rig.Served).NativeFollowers = row.fanout
		w.interestsDown.Store(row.interestsDown)
		got := recipientsOf(t, w.commented(t, row.login, "", uuid.NewString()))
		if got.Known != row.known || !reflect.DeepEqual(got.Items, row.want) {
			t.Errorf("a comment of %s names %s, want known %t and %s", row.name, asJSON(t, got), row.known, asJSON(t, row.want))
		}
	}

	w.interestsDown.Store(false)
	apitest.SeedExec(t, w.Rig.Database, "one native agent is the limited member's own and used a login that names the project",
		`insert into agent_sessions (id, target_project_keys, person) values ($1, array[$2::text], $3)`, nativeOfSeen, apitest.SightSeen, apitest.SightRestricted)
	kept := model.WriteRecipient{Kind: "role", ID: roleHeld, State: "will_keep"}
	for _, step := range []struct {
		name   string
		signIn bool
		want   []model.WriteRecipient
	}{
		{"where only their token named the native agent", false, []model.WriteRecipient{kept}},
		{"where they signed in to the native agent", true, []model.WriteRecipient{kept, subscribed(nativeOfSeen)}},
	} {
		if step.signIn {
			if _, err := access.TieSession(t.Context(), w.Rig.Database.Pool, nativeOfSeen, apitest.SightRestricted, access.ProofHeld); err != nil {
				t.Fatal(err)
			}
		}
		if got := recipientsOf(t, w.commented(t, apitest.SightRestricted, "role:"+roleHeld, uuid.NewString())); got.Known || !reflect.DeepEqual(got.Items, step.want) {
			t.Errorf("a comment of a limited member, %s, names %s, want known false and %s", step.name, asJSON(t, got), asJSON(t, step.want))
		}
	}
}

func TestAWritesAnswerCountsNoAgentWhosePersonMayNotSeeTheItem(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	const (
		outsidersRole, membersRole = "a-role-of-the-outsiders-agent", "a-role-of-the-members-agent"
		silentAgent, silentRole    = "session-of-SEEN-that-is-silent", "a-role-of-a-silent-agent"
		unrecorded, unrecordedRole = "session-of-SEEN-without-a-record", "a-role-of-an-agent-without-a-record"
	)
	w.roles.Hold(outsidersRole, agentOfSeen)
	w.roles.Hold(membersRole, agentOfHidden)
	w.roles.Hold(silentRole, silentAgent)
	w.roles.Silence(silentAgent, time.Now().Add(-30*time.Minute).UnixMilli())
	w.roles.Hold(unrecordedRole, unrecorded)
	w.roles.Silence(unrecorded, 0)
	api.ServerDepsForTest(w.Rig.Served).NativeFollowers = fanoutNames{sessions: []string{nativeOfSeen, nativeOfHidden}}
	outsiders := []string{agentOfSeen, nativeOfSeen, silentAgent, unrecorded}
	apitest.SeedExec(t, w.Rig.Database, "place the outsider's agents in SEEN",
		`insert into session_projects (session_id, project_key) select unnest($1::text[]), $2 on conflict do nothing`, outsiders, apitest.SightSeen)
	for session, used := range map[string][2]string{
		agentOfSeen: {apitest.SightOutsider, apitest.SightSeen}, silentAgent: {apitest.SightOutsider, apitest.SightSeen},
		unrecorded: {apitest.SightOutsider, apitest.SightSeen}, agentOfHidden: {apitest.SightControl, apitest.SightHidden},
		nativeOfSeen: {apitest.SightOutsider, apitest.SightSeen}, nativeOfHidden: {apitest.SightControl, apitest.SightHidden},
	} {
		if _, err := access.TieSession(t.Context(), w.Rig.Database.Pool, session, used[0], access.ProofHeld); err != nil {
			t.Fatal(err)
		}
		apitest.SeedExec(t, w.Rig.Database, "the login that used "+session, `insert into agent_sessions (id, person, target_project_keys) values ($1, $2, array[$3::text])
			on conflict (id) do update set person = excluded.person, target_project_keys = excluded.target_project_keys`, session, used[0], used[1])
	}
	for _, row := range []struct {
		name, route string
		targets     []string
		want        model.WriteRecipient
	}{
		{name: "a comment to who follows", want: model.WriteRecipient{Kind: "session", ID: agentOfHidden, State: "subscribed"}},
		{name: "a comment to who follows on Envoy's native path", want: model.WriteRecipient{Kind: "session", ID: nativeOfHidden, State: "subscribed"}},
		{name: "a comment on an issue with the outsider's agent as its route", route: "session:" + agentOfSeen,
			want: model.WriteRecipient{Kind: "session", ID: agentOfHidden, State: "subscribed"}},
		{name: "a comment on an issue with a route to a role of the outsider's agent", route: "role:" + outsidersRole,
			want: model.WriteRecipient{Kind: "role", ID: outsidersRole, State: "will_keep"}},
		{name: "a comment on an issue with a route to a role of an outsider's agent that does not answer", route: "role:" + silentRole,
			want: model.WriteRecipient{Kind: "role", ID: silentRole, State: "will_keep"}},
		{name: "a comment on an issue with a route to a role of an outsider's agent without a record", route: "role:" + unrecordedRole,
			want: model.WriteRecipient{Kind: "role", ID: unrecordedRole, State: "will_keep"}},
		{name: "a comment on an issue with a route to a role of the member's own agent", route: "role:" + membersRole,
			want: model.WriteRecipient{Kind: "role", ID: membersRole, State: "routed", SessionID: new(agentOfHidden)}},
		{name: "a mention of both agents", targets: []string{"session:" + agentOfSeen, "session:" + agentOfHidden}},
		{name: "a mention of a role of the outsider's agent", targets: []string{"role:" + outsidersRole}},
	} {
		written := func(issue string) (answer model.WriteRecipients, reached []string) {
			t.Helper()
			apitest.SeedExec(t, w.Rig.Database, "route the issue", `update issues set route = nullif($2, '') where key = $1`, issue, row.route)
			body := map[string]any{"body": "A word to who follows."}
			if len(row.targets) != 0 {
				var mentions []map[string]any
				for _, target := range row.targets {
					mentions = append(mentions, map[string]any{"target": target})
				}
				body["mentions"], body["delivery"] = mentions, "btw"
			}
			answer = recipientsOf(t, apitest.KeyedRequest(t, w.Rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", body, apitest.SightControl, uuid.NewString()))
			for _, item := range answer.Items {
				if item.Kind == "session" && slices.Contains([]string{agentOfSeen, nativeOfSeen}, item.ID) && (item.State == "subscribed" || item.State == "routed") ||
					item.Kind == model.RecipientKindRole && item.SessionID != nil && slices.Contains(outsiders, *item.SessionID) {
					reached = append(reached, item.ID+" "+item.State)
				}
			}
			return answer, reached
		}
		public, reached := written(w.Seen.Issue)
		if len(reached) < 2 || !slices.Contains(reached, nativeOfSeen+" subscribed") {
			t.Errorf("%s: the answer of a write in the public project is %s, want the outsider's agent and their native one in it", row.name, asJSON(t, public))
		}
		answer, reached := written(w.Hidden.Issue)
		if len(reached) != 0 {
			t.Errorf("%s: the answer of a write in the private project counts an agent that may not see it: %q", row.name, reached)
		}
		if len(row.targets) == 0 && !answer.Known {
			t.Errorf("%s: the answer of a write in the private project is %s, want known true, since false tells that it leaves somebody out", row.name, asJSON(t, answer))
		}
		if want := row.want; want.ID != "" && !slices.ContainsFunc(answer.Items, func(item model.WriteRecipient) bool { return reflect.DeepEqual(item, want) }) {
			t.Errorf("%s: the answer of a write in the private project is %s, want %s in it", row.name, asJSON(t, answer), asJSON(t, want))
		}
	}
}

func TestAWriteThatAnAgentRefusesDoesNotTellThatTheAgentIsThere(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	asTwin := strings.NewReplacer(agentOfHidden, agentOfNobody, roleOfHidden, roleOfNoProject, roleHeld, roleUnheld)
	comment := func(target string) map[string]model.WriteRecipients {
		return w.commentedTwice(t, "", target, func() {})
	}
	message := func(target string) map[string]model.WriteRecipients { return w.messagedTwice(t, target) }
	for _, row := range []struct {
		name, target, twin string
		send               func(target string) map[string]model.WriteRecipients
	}{
		{"a comment to the private project's agent", "session:" + agentOfHidden, "session:" + agentOfNobody, comment},
		{"a comment to the private project's role", "role:" + roleOfHidden, "role:" + roleOfNoProject, comment},
		{"a comment to a role that the private project's agent holds", "role:" + roleHeld, "role:" + roleUnheld, comment},
		{"a message to the private project's agent", "session:" + agentOfHidden, "session:" + agentOfNobody, message},
		{"a message to the private project's role", "role:" + roleOfHidden, "role:" + roleOfNoProject, message},
		{"a message to a role that the private project's agent holds", "role:" + roleHeld, "role:" + roleUnheld, message},
	} {
		twins := row.send(row.twin)
		for what, named := range row.send(row.target) {
			got, want := asJSON(t, named), asJSON(t, twins[what])
			if !strings.Contains(got, `"target":"`+row.target+`"`) || asTwin.Replace(got) != want {
				t.Errorf("%s, %s: an outsider reads %s, want what one to nobody reads: %s", row.name, what, got, want)
			}
			if strings.Contains(got, `"session_id":"`+agentOfHidden) {
				t.Errorf("%s, %s: an outsider reads %s, want no session_id of the private project's agent", row.name, what, got)
			}
		}
	}
}

func TestARepeatedWriteNamesItsRecipientsByWhatItsCallerSeesNow(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	shown := func(holder string) string {
		if holder == agentOfHidden {
			return ""
		}
		return holder
	}
	for _, row := range []struct{ name, before, after string }{
		{"the private project's agent to one in sight", agentOfHidden, agentOfSeen},
		{"an agent in sight to the private project's", agentOfSeen, agentOfHidden},
	} {
		sent := func(role, before, after string) map[string]model.WriteRecipients {
			w.roles.Hold(role, before)
			return w.commentedTwice(t, "role:"+role, "role:"+role, func() { w.roles.Hold(role, after) })
		}
		answers, twins := sent(roleHeld, row.before, row.after), sent(roleUnheld, shown(row.before), shown(row.after))
		for what, got := range answers {
			if want := asJSON(t, twins[what]); strings.ReplaceAll(asJSON(t, got), roleHeld, roleUnheld) != want {
				t.Errorf("a role that went from %s, %s: %s, want what a role reads that nobody held in place of that agent: %s", row.name, what, asJSON(t, got), want)
			}
		}
	}

	sender := func() func() string {
		key := uuid.NewString()
		return func() string {
			return asJSON(t, recipientsOf(t, w.commented(t, apitest.SightOutsider, "role:"+roleHeld, key)))
		}
	}
	w.roles.Hold(roleHeld, agentOfSeen)
	send := sender()
	if first := send(); !strings.Contains(first, agentOfSeen) {
		t.Errorf("an outsider's comment lacks %s, which the outsider sees: %s", agentOfSeen, first)
	}
	apitest.SeedExec(t, w.Rig.Database, "the agent works in the private project too", `insert into session_projects (session_id, project_key) values ($1, $2)`, agentOfSeen, apitest.SightHidden)
	if again := send(); strings.Contains(again, agentOfSeen) {
		t.Errorf("the same comment sent again once %s works in the private project too: %s, want the agent unnamed", agentOfSeen, again)
	}

	w.roles.Hold(roleHeld, agentOfHidden)
	send = sender()
	if first := send(); strings.Contains(first, agentOfHidden) {
		t.Errorf("an outsider's comment names %s while its project is private: %s", agentOfHidden, first)
	}
	w.HiddenNoLonger(t)
	if again := send(); !strings.Contains(again, agentOfHidden) {
		t.Errorf("the same comment sent again once every project is public: %s, want it to name %s", again, agentOfHidden)
	}
}

// TestAWriteNamesNoRecipientByTheProjectThatItsTokenNamesAlone writes with an agent token that
// names the private project. A limited member's agent reports an unsubscribe request, a write whose
// route reads only its caller's own rows, so nothing before the answer reads what its caller sees.
func TestAWriteNamesNoRecipientByTheProjectThatItsTokenNamesAlone(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	message := func(string) (string, string, any, int) {
		return http.MethodPost, "/api/v1/issues/" + w.Seen.Issue + "/messages", map[string]any{"body": "A word by an agent."}, http.StatusCreated
	}
	report := func(session string) (string, string, any, int) {
		asker := model.Actor{Kind: "user", ID: apitest.SightRestricted}
		asked := testserver.SeedUnsubscribeEvent(t, w.Rig.Database, core.IssueOwnerForTest(w.Seen.Issue), "subscription.removed", asker,
			model.SubscriptionRemovedEventPayload{SessionID: session, By: asker, Topics: []string{contracts.LegacyDispatchIssueSubject(w.Seen.Issue, ">")}},
			time.Time{})
		return http.MethodPut, fmt.Sprintf("/api/v2/agents/%s/unsubscribe-requests/dispatch-%d/report", session, asked.ID), nil, http.StatusOK
	}
	for _, row := range []struct {
		person string
		write  func(session string) (method, path string, body any, status int)
		known  bool
		named  []string
	}{
		{apitest.SightControl, message, true, []string{agentOfHidden, agentOfSeen}},
		{apitest.SightOutsider, message, true, []string{agentOfSeen}},
		{apitest.SightRestricted, report, false, nil},
	} {
		caller := testserver.NewBrokerCaller(t)
		token := "a-token-of-" + row.person + "-for-the-private-project"
		says := apitest.LiveNamedToken(caller.Jkt)
		says.Session, says.Person, says.Projects = "session-writing-for-"+row.person, row.person, []string{apitest.SightHidden}
		w.Rig.Broker.Says(token, says)
		method, path, body, status := row.write(says.Session)
		request := caller.Presenting(t, method, path, token, body)
		request.Header.Set("Prefer", core.RecipientPreference)
		recipients := recipientsAnswered(t, w.Rig.Serve(request), status)
		named := make([]string, 0, len(recipients.Items))
		for _, item := range recipients.Items {
			named = append(named, item.ID)
		}
		slices.Sort(named)
		if recipients.Known != row.known || !slices.Equal(named, row.named) {
			t.Errorf("%s %s by an agent of %s, whose token names the private project: %s, want known %t and %q named",
				method, path, row.person, asJSON(t, recipients), row.known, row.named)
		}
	}
}

func TestTheRecipientsOfAWriteAreAskedForTogetherAndOnlyWhileAProjectIsPrivate(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	questions := func(login string) int {
		from := w.statements.Count()
		recipientsOf(t, w.commented(t, login, "role:"+roleHeld, uuid.NewString()))
		asked := 0
		for _, statement := range w.statements.Since(from) {
			if strings.Contains(statement.Sql, access.RosterSessionsSQL) {
				asked++
			}
		}
		return asked
	}
	if asked := questions(apitest.SightOutsider); asked != 1 {
		t.Errorf("while a project is private, a comment with several recipients asks %d times which agents its writer sees, want once", asked)
	}
	w.HiddenNoLonger(t)
	if asked := questions(apitest.SightOutsider); asked != 0 {
		t.Errorf("while every project is public, a comment asks %d times which agents its writer sees, want never", asked)
	}
}

// TestAWriteTellsAnAgentWhatOfItReachedItself lets an agent that doesn't see the private project, and holds one of its roles, mention
// that role twice under one key. The second answer names the agent, which the delivery reached.
func TestAWriteTellsAnAgentWhatOfItReachedItself(t *testing.T) {
	t.Parallel()
	w := newRecipientWorld(t)
	const role = "legion-hidden-planner"
	w.roles.Hold(role, agentOfSeen)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-of-the-agent-that-holds-the-role"
	says := apitest.LiveNamedToken(caller.Jkt)
	says.Session, says.Person, says.Projects = agentOfSeen, apitest.SightOutsider, []string{apitest.SightSeen}
	w.Rig.Broker.Says(token, says)
	key := uuid.NewString()
	write := func() *httptest.ResponseRecorder {
		request := caller.Presenting(t, http.MethodPost, "/api/v1/issues/"+w.Seen.Issue+"/comments", token,
			map[string]any{"body": "A note to myself.", "mentions": []map[string]any{{"target": "role:" + role}}, "delivery": "steer"})
		request.Header.Set("Prefer", core.RecipientPreference)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return w.Rig.Serve(request)
	}
	first := write()
	recipientsOf(t, first)
	testserver.RelaySeededIntents(t, w.Rig.Served, w.Rig.Database, apitest.DecodeBody[struct {
		ID string `json:"id"`
	}](t, first).ID)
	again := write()
	told := slices.ContainsFunc(recipientsOf(t, again).Items, func(item model.WriteRecipient) bool {
		return item.Kind == "role" && slices.ContainsFunc(item.Attempts, func(attempt model.WriteRecipientAttempt) bool {
			return attempt.SessionID != nil && *attempt.SessionID == agentOfSeen && attempt.State == model.DeliveryStateSent && !attempt.Kept
		})
	})
	if !apitest.Replayed(again) || !told {
		t.Errorf("the agent's comment sent again: %s, want its delivery to the role named as the one that reached the agent", again.Body)
	}
}
