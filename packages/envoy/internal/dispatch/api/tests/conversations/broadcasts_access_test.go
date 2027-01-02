//go:build testhooks

package conversations_test

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/explaintest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	vaultWord = "cobaltlantern"

	broadcastAccessSessions = `[
	{"session_id":"planner","title":"Planner","capabilities":["btw"],"last_seen":300},
	{"session_id":"vaulted","title":"The cobaltlantern build","capabilities":["btw"],"last_seen":200},
	{"session_id":"listening","title":"The cobaltlantern watch","capabilities":["aside"],"last_seen":100}
]`
)

type broadcastAccessRig struct {
	handler  http.Handler
	database *store.Store
	deps     core.Deps
}

func newBroadcastAccessRig(t *testing.T, intercepts ...func(http.ResponseWriter, *http.Request) bool) broadcastAccessRig {
	t.Helper()
	return newBroadcastAccessRigOn(t, nil, intercepts...)
}

func newBroadcastAccessRigOn(t *testing.T, database *store.Store, intercepts ...func(http.ResponseWriter, *http.Request) bool) broadcastAccessRig {
	t.Helper()
	listener, _ := apitest.NewBroadcastListener(t, broadcastAccessSessions, intercepts...)
	handler, database, deps, _ := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{Store: database, EnvoyURL: listener.URL, Relay: true})
	rig := broadcastAccessRig{handler: handler, database: database, deps: deps}
	apitest.CreateInteractionIssue(t, handler, "VAULT", "Server review", "Review the server.")
	apitest.CreateInteractionIssue(t, handler, "YARD", "Yard review", "Review the yard.")
	testserver.SeedMember(t, database, deps, apitest.UnlistedPerson, "full", "")
	testserver.SeedMember(t, database, deps, apitest.ListedPerson, "full", "VAULT")
	for _, session := range []struct{ id, project, person string }{
		{"planner", "YARD", apitest.UnlistedPerson},
		{"vaulted", "VAULT", apitest.ListedPerson},
		{"listening", "VAULT", apitest.ListedPerson},
	} {
		rig.place(t, session.id, session.project)
		apitest.SeedExec(t, database, "tie "+session.id+" to "+session.person,
			`insert into session_owners (session_id, login) values ($1, $2)`, session.id, session.person)
	}
	apitest.SeedExec(t, database, "mark the session pairs filled", `insert into session_projects_filled default values`)
	return rig
}

func (rig broadcastAccessRig) place(t *testing.T, session, project string) {
	t.Helper()
	apitest.SeedExec(t, rig.database, "place "+session+" in "+project,
		`insert into session_projects (session_id, project_key) values ($1, $2)`, session, project)
}

func (rig broadcastAccessRig) send(t *testing.T, login, key, body string, sessions ...string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.KeyedRequest(t, rig.handler, http.MethodPost, "/api/v2/broadcasts", map[string]any{
		"body": body, "delivery": "btw", "session_ids": sessions,
	}, login, key)
}

func (rig broadcastAccessRig) answered(t *testing.T, body string, replies map[string]string) string {
	t.Helper()
	sent := rig.send(t, apitest.BrokerTestPerson, uuid.NewString(), body, slices.Sorted(maps.Keys(replies))...)
	if sent.Code != http.StatusCreated {
		t.Fatalf("send %q: status=%d body=%s", body, sent.Code, sent.Body.String())
	}
	id := apitest.DecodeBody[apitest.BroadcastResponse](t, sent).ID
	for _, recipient := range testserver.AwaitBroadcastDeliveries(t, rig.handler, id).Recipients {
		reply := apitest.BearerRequest(t, rig.handler, http.MethodPost, "/api/v1/messages/"+recipient.Message.ID+"/reply", map[string]any{
			"actor": map[string]any{"kind": "session", "id": recipient.SessionID}, "attempt": 1, "body": replies[recipient.SessionID],
		})
		if reply.Code != http.StatusCreated {
			t.Fatalf("%s's reply to %q: status=%d body=%s", recipient.SessionID, body, reply.Code, reply.Body.String())
		}
	}
	return id
}

type broadcastListed struct {
	ID         string `json:"id"`
	Recipients int    `json:"recipients"`
	Replies    int    `json:"replies"`
}

func (rig broadcastAccessRig) read(t *testing.T, login, path string) *httptest.ResponseRecorder {
	t.Helper()
	return apitest.DispatchRequest(t, rig.handler, http.MethodGet, "/api/v2/broadcasts"+path, nil, login)
}

func (rig broadcastAccessRig) requireListed(t *testing.T, stage, login string, want []broadcastListed, namesVault bool) {
	t.Helper()
	for query, items := range map[string][]broadcastListed{"": want, "?limit=1": want[:1]} {
		paged := rig.read(t, login, query)
		if paged.Code != http.StatusOK {
			t.Fatalf("%s, %s as %s: status=%d body=%s", stage, query, login, paged.Code, paged.Body.String())
		}
		page := apitest.DecodeBody[core.PageForTest[broadcastListed]](t, paged)
		if !slices.Equal(page.Items, items) || page.Total != len(want) {
			t.Errorf("%s, %s as %s lists %+v of %d, want %+v of %d", stage, query, login, page.Items, page.Total, items, len(want))
		}
		if got := strings.Contains(paged.Body.String(), vaultWord); got != namesVault && (got || query == "") {
			t.Errorf("%s, %s as %s holds VAULT's word: %t, want %t: %s", stage, query, login, got, namesVault, paged.Body.String())
		}
	}
	var listed []broadcastListed
	for address := new("/api/v2/broadcasts?limit=1"); address != nil; {
		response := apitest.DispatchRequest(t, rig.handler, http.MethodGet, *address, nil, login)
		if response.Code != http.StatusOK {
			t.Fatalf("%s: GET %s as %s: status=%d body=%s", stage, *address, login, response.Code, response.Body)
		}
		page := apitest.DecodeBody[struct {
			Items []broadcastListed
			Total int
			Next  *string
		}](t, response)
		if len(page.Items) != 1 || page.Total != len(want) {
			t.Fatalf("%s: GET %s as %s: read %+v of %d, want one of %d", stage, *address, login, page.Items, page.Total, len(want))
		}
		if strings.Contains(response.Body.String(), vaultWord) && !namesVault {
			t.Errorf("%s: GET %s as %s names VAULT: %s", stage, *address, login, response.Body)
		}
		listed = append(listed, page.Items...)
		if len(listed) > len(want) {
			t.Fatalf("%s: pages as %s repeat a broadcast: %+v", stage, login, listed)
		}
		address = page.Next
	}
	if !slices.Equal(listed, want) {
		t.Errorf("%s: pages as %s hold %+v, want %+v", stage, login, listed, want)
	}
}

func (rig broadcastAccessRig) requireRecipients(t *testing.T, stage, login, id string, want ...string) {
	t.Helper()
	read := rig.read(t, login, "/"+id)
	if read.Code != http.StatusOK {
		t.Errorf("%s, as %s: status=%d body=%s", stage, login, read.Code, read.Body.String())
		return
	}
	broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, read)
	if got := sendTargets(broadcast); !apitest.EqualStrings(got, want) {
		t.Errorf("%s, as %s names the recipients %v, want %v", stage, login, got, want)
	}
	for _, recipient := range broadcast.Recipients {
		if len(recipient.Replies) != 1 {
			t.Errorf("%s, as %s: %s has %d replies, want its one", stage, login, recipient.SessionID, len(recipient.Replies))
		}
	}
	if got, seen := strings.Contains(read.Body.String(), vaultWord), slices.Contains(want, "vaulted"); got != seen {
		t.Errorf("%s, as %s holds VAULT's word: %t, want %t: %s", stage, login, got, seen, read.Body.String())
	}
}

func TestABroadcastShowsOnlyTheCopiesItsReaderSees(t *testing.T) {
	t.Parallel()
	rig := newBroadcastAccessRig(t)
	const open, vaults = "The yard is open.", "The cobaltlantern build is ready."
	mixed := rig.answered(t, "Report your state.", map[string]string{"planner": open, "vaulted": vaults})
	hidden := rig.answered(t, "Is the cobaltlantern ready?", map[string]string{"vaulted": vaults})
	public := rig.answered(t, "Report the yard's state.", map[string]string{"planner": open})
	every := []broadcastListed{{public, 1, 1}, {hidden, 1, 1}, {mixed, 2, 2}}

	const before = "while no project is private"
	rig.requireListed(t, before, apitest.UnlistedPerson, every, true)
	rig.requireRecipients(t, before, apitest.UnlistedPerson, mixed, "planner", "vaulted")
	rig.requireRecipients(t, before, apitest.UnlistedPerson, hidden, "vaulted")

	testserver.MakeMessageProjectPrivate(t, rig.deps)
	const after = "while VAULT is private"
	for _, login := range []string{apitest.BrokerTestPerson, apitest.ListedPerson} {
		rig.requireListed(t, after, login, every, true)
		rig.requireRecipients(t, after, login, mixed, "planner", "vaulted")
		rig.requireRecipients(t, after, login, hidden, "vaulted")
	}
	rig.requireListed(t, after, apitest.UnlistedPerson, []broadcastListed{{public, 1, 1}, {mixed, 1, 1}}, false)
	rig.requireRecipients(t, after, apitest.UnlistedPerson, mixed, "planner")
	rig.requireRecipients(t, after, apitest.UnlistedPerson, public, "planner")
	unseen := rig.read(t, apitest.UnlistedPerson, "/"+hidden)
	missing := rig.read(t, apitest.UnlistedPerson, "/"+apitest.MissingDocument)
	if unseen.Code != http.StatusNotFound {
		t.Errorf("the broadcast to VAULT's session alone answers %d %s, want 404", unseen.Code, unseen.Body.String())
	}
	for _, difference := range apitest.AnswerDifferences(unseen, missing, strings.NewReplacer(apitest.MissingDocument, hidden)) {
		t.Errorf("the broadcast to VAULT's session alone %s", difference)
	}
}

func TestTheBroadcastPagesKeepTiedTimesAndSkipHiddenCopies(t *testing.T) {
	t.Parallel()
	rig := newBroadcastAccessRig(t)
	var ids []string
	var hidden string
	for index, session := range []string{"planner", "planner", "vaulted", "planner", "planner", "planner"} {
		sent := rig.send(t, apitest.BrokerTestPerson, uuid.NewString(), "Report your state.", session)
		if sent.Code != http.StatusCreated {
			t.Fatalf("send broadcast %d: status=%d body=%s", index, sent.Code, sent.Body)
		}
		id := apitest.DecodeBody[apitest.BroadcastResponse](t, sent).ID
		if session == "vaulted" {
			hidden = id
		}
		testserver.AwaitBroadcastDeliveries(t, rig.handler, id)
		apitest.SeedExec(t, rig.database, "set the broadcast's place",
			`update broadcasts set created_at = '2027-01-01T12:00:00Z'::timestamptz - ($2::int * interval '1 second') where id = $1`,
			id, index/2)
		ids = append(ids, id)
	}
	for pair := 0; pair < len(ids); pair += 2 {
		slices.Sort(ids[pair : pair+2])
		slices.Reverse(ids[pair : pair+2])
	}
	all := make([]broadcastListed, len(ids))
	for index, id := range ids {
		all[index] = broadcastListed{ID: id, Recipients: 1}
	}
	rig.requireListed(t, "tied times with open projects", apitest.UnlistedPerson, all, false)
	testserver.MakeMessageProjectPrivate(t, rig.deps)
	rig.requireListed(t, "tied times with VAULT private", apitest.ListedPerson, all, false)
	visible := slices.DeleteFunc(slices.Clone(all), func(item broadcastListed) bool { return item.ID == hidden })
	rig.requireListed(t, "tied times with a hidden copy", apitest.UnlistedPerson, visible, false)
}

// TestTheBroadcastListAsksWhoMayReadACopyOnce: a page asks it of the first copy of each broadcast that it lists, and then once for
// each set of parties, here one for each agent. The total asks it of the first copy of each broadcast.
func TestTheBroadcastListAsksWhoMayReadACopyOnce(t *testing.T) {
	t.Parallel()
	rig := newBroadcastAccessRig(t)
	const broadcasts, agents, limit = 4, 2, 1
	for range broadcasts {
		if sent := rig.send(t, apitest.BrokerTestPerson, uuid.NewString(), "Report your state.", "planner", "vaulted"); sent.Code != http.StatusCreated {
			t.Fatalf("send: status=%d body=%s", sent.Code, sent.Body.String())
		}
	}
	testserver.MakeMessageProjectPrivate(t, rig.deps)
	reader := access.VisibilityArgument(model.Viewer{Person: apitest.ListedPerson, Open: true, AnyPrivate: true, Sees: []string{"VAULT", "YARD"}})
	plans := explaintest.ExplainEach(t, t.Context(), rig.database.Pool, []explaintest.Statement{
		{SQL: conversations.SeenBroadcastSummariesQueryForTest, Args: []any{limit, reader}},
		{SQL: conversations.SeenBroadcastCountQueryForTest, Args: []any{reader}},
	}, "force_custom_plan")
	for at, want := range []float64{limit + agents, broadcasts} {
		asked := 0.0
		for _, node := range explaintest.Nodes(t, plans[at]) {
			if node.Type == "Function Scan" && strings.HasPrefix(node.Alias, "party") {
				asked += node.Loops
			}
		}
		if asked != want {
			t.Errorf("%s asks who may read a copy %v times for %d broadcasts to %d agents, want %v", []string{"a page of one", "the total"}[at], asked, broadcasts, agents, want)
		}
	}
}

func TestASendNamesNoSessionItsSenderDoesNotSee(t *testing.T) {
	t.Parallel()
	rig := newBroadcastAccessRig(t)
	require := func(stage, login string, recipients []string, excluded map[string]string) {
		t.Helper()
		sent := rig.send(t, login, uuid.NewString(), "Report your state.", "planner", "vaulted", "listening", "ghost")
		if sent.Code != http.StatusCreated {
			t.Fatalf("%s, as %s: status=%d body=%s", stage, login, sent.Code, sent.Body.String())
		}
		broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, sent)
		got := map[string]string{}
		for _, exclusion := range broadcast.Excluded {
			got[exclusion.SessionID] = strings.TrimSpace(exclusion.Title + " " + exclusion.Reason)
		}
		if targets := sendTargets(broadcast); !apitest.EqualStrings(targets, recipients) || !maps.Equal(got, excluded) {
			t.Errorf("%s, as %s reaches %v and leaves out %v, want %v and %v", stage, login, targets, got, recipients, excluded)
		}
	}
	named := map[string]string{"listening": "The cobaltlantern watch does not advertise btw", "ghost": contracts.NoLiveSession}
	require("while no project is private", apitest.UnlistedPerson, []string{"planner", "vaulted"}, named)

	testserver.MakeMessageProjectPrivate(t, rig.deps)
	const after = "while VAULT is private"
	require(after, apitest.ListedPerson, []string{"planner", "vaulted"}, named)
	require(after, apitest.UnlistedPerson, []string{"planner"}, map[string]string{
		"vaulted": contracts.NoLiveSession, "listening": contracts.NoLiveSession, "ghost": contracts.NoLiveSession,
	})
	for _, session := range []string{"vaulted", "listening"} {
		key := "-alone-" + uuid.NewString()
		hidden := rig.send(t, apitest.UnlistedPerson, session+key, "Anyone?", session)
		missing := rig.send(t, apitest.UnlistedPerson, "ghost"+key, "Anyone?", "ghost")
		if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), `"BROADCAST_EMPTY"`) {
			t.Fatalf("a send to no session alone: status=%d body=%s, want 400 BROADCAST_EMPTY", missing.Code, missing.Body.String())
		}
		for _, difference := range apitest.AnswerDifferences(hidden, missing, strings.NewReplacer("ghost", session)) {
			t.Errorf("a send to %s alone %s", session, difference)
		}
	}
}

// The listener probes a session that has no registration and whose record it holds, which can take a
// second or answer 503, and answers 404 at once for an id it knows nothing of. So a send that reads a
// session its sender does not see tells that person, by the wait or by the refusal, that the session
// exists. Here each read of VAULT's session answers the failed probe's 503: a person who does not see
// VAULT gets the same refusal for that session as for a missing one, and for both before any session is
// read. A send that also names a session she sees reads that one alone. The control is a person who
// sees VAULT: that send reads the session and is refused for the failed probe.
func TestASendReadsNoSessionItsSenderDoesNotSee(t *testing.T) {
	t.Parallel()
	var reads struct {
		sync.Mutex
		sessions []string
	}
	rig := newBroadcastAccessRig(t, func(w http.ResponseWriter, r *http.Request) bool {
		session, read := strings.CutPrefix(r.URL.Path, "/v1/registry/")
		if r.Method != http.MethodGet || !read {
			return false
		}
		reads.Lock()
		reads.sessions = append(reads.sessions, session)
		reads.Unlock()
		if session != "vaulted" {
			return false
		}
		w.WriteHeader(http.StatusServiceUnavailable)
		_, _ = w.Write([]byte(`{"error":"envoy: the probe of the session's relay subject failed"}`))
		return true
	})
	testserver.MakeMessageProjectPrivate(t, rig.deps)
	read := func() []string {
		reads.Lock()
		defer reads.Unlock()
		return slices.Compact(slices.Sorted(slices.Values(reads.sessions)))
	}

	key := "-unread-" + uuid.NewString()
	missing := rig.send(t, apitest.UnlistedPerson, "ghost"+key, "Anyone?", "ghost")
	hidden := rig.send(t, apitest.UnlistedPerson, "vaulted"+key, "Anyone?", "vaulted")
	if missing.Code != http.StatusBadRequest || !strings.Contains(missing.Body.String(), `"BROADCAST_EMPTY"`) {
		t.Errorf("a send to no session alone: status=%d body=%s, want 400 BROADCAST_EMPTY", missing.Code, missing.Body.String())
	}
	for _, difference := range apitest.AnswerDifferences(hidden, missing, strings.NewReplacer("ghost", "vaulted")) {
		t.Errorf("a send to VAULT's session alone %s", difference)
	}
	if sessions := read(); len(sessions) != 0 {
		t.Errorf("the refused sends read %v, want no session read", sessions)
	}

	beside := rig.send(t, apitest.UnlistedPerson, uuid.NewString(), "Report your state.", "planner", "vaulted", "ghost")
	if beside.Code != http.StatusCreated {
		t.Errorf("a send to one session she sees beside a hidden and a missing one: status=%d body=%s, want 201", beside.Code, beside.Body.String())
	} else {
		testserver.AwaitBroadcastDeliveries(t, rig.handler, apitest.DecodeBody[apitest.BroadcastResponse](t, beside).ID)
	}
	if sessions := read(); !slices.Equal(sessions, []string{"planner"}) {
		t.Errorf("that send read %v, want the session she sees alone", sessions)
	}

	control := rig.send(t, apitest.ListedPerson, uuid.NewString(), "Anyone?", "vaulted")
	if control.Code != http.StatusServiceUnavailable || !strings.Contains(control.Body.String(), `"ENVOY_UNAVAILABLE"`) ||
		!slices.Contains(read(), "vaulted") {
		t.Errorf("a send by a person who sees VAULT: status=%d body=%s after reads of %v, want 503 ENVOY_UNAVAILABLE from the session's read",
			control.Code, control.Body.String(), read())
	}
}

// TestASendLeavesOutASessionLostDuringItsRead holds the listener's answer while the sender stops seeing
// the session, since a read of a silent session takes long enough for that. The server's clock is held
// too, so the wait here ends no read.
func TestASendLeavesOutASessionLostDuringItsRead(t *testing.T) {
	t.Parallel()
	sends := []struct{ what, login, session, delivery string }{
		{"to a session that begins to work on a hidden project", apitest.UnlistedPerson, "planner", "btw"},
		{"in a mode that such a session does not take", apitest.UnlistedPerson, "planner", "aside"},
		{"by a sender who is taken off the session's project", apitest.ListedPerson, "vaulted", "btw"},
	}
	arrived := make(chan struct{}, len(sends))
	released, release := apitest.HeldUntilReleased(t)
	rig := newBroadcastAccessRig(t, func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
			select {
			case arrived <- struct{}{}:
			default:
			}
			<-released
		}
		return false
	})
	testserver.MakeMessageProjectPrivate(t, rig.deps)
	send := func(login, session, delivery string) *httptest.ResponseRecorder {
		return apitest.KeyedRequest(t, rig.handler, http.MethodPost, "/api/v2/broadcasts", map[string]any{
			"body": "Anyone?", "delivery": delivery, "session_ids": []string{session},
		}, login, session+"-lost-"+delivery)
	}

	answers := make([]*httptest.ResponseRecorder, len(sends))
	var served sync.WaitGroup
	for index, sent := range sends {
		served.Go(func() { answers[index] = send(sent.login, sent.session, sent.delivery) })
	}
	for range sends {
		testwait.Receive(t, "the next send to wait for the listener", arrived)
	}
	rig.place(t, "planner", "VAULT")
	apitest.AccessWrite(t, rig.database, "take the sender off VAULT", func(tx pgx.Tx) error {
		_, _, err := access.RemovePrincipal(t.Context(), tx, rig.deps.Events, "VAULT", access.PrincipalPerson, apitest.ListedPerson, model.Actor{Kind: "user", ID: "alice"})
		return err
	})
	release()
	served.Wait()

	for index, sent := range sends {
		missing := send(sent.login, "ghost", sent.delivery)
		for _, difference := range apitest.AnswerDifferences(answers[index], missing, strings.NewReplacer("ghost", sent.session)) {
			t.Errorf("a send %s %s", sent.what, difference)
		}
	}
	if broadcasts, messages := broadcastCount(t, rig.handler), apitest.CountMessages(t, rig.database); broadcasts != 0 || messages != 0 {
		t.Errorf("the sends wrote %d broadcasts and %d messages, want nothing written", broadcasts, messages)
	}
}

// Every project is public as each of these sends begins, so its sender saw each session when it asked the first time.
func TestASendAsksAgainAfterItsReadWhileEveryProjectIsPublic(t *testing.T) {
	t.Parallel()
	const private, restricted, unread = "the session's project becomes private", "the sender becomes a restricted member", "the sender cannot be read again"
	for _, name := range []string{private, restricted, unread} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tracer := &brokenDatabase{}
			var rig broadcastAccessRig
			during := sync.OnceFunc(func() {
				switch name {
				case private:
					testserver.MakeMessageProjectPrivate(t, rig.deps)
				case restricted:
					apitest.AccessWrite(t, rig.database, "restrict the sender", func(tx pgx.Tx) error {
						_, err := access.SetMemberKind(t.Context(), tx, bob, model.MemberRestricted)
						return err
					})
				case unread:
					tracer.broken.Store(true)
				}
			})
			rig = newBroadcastAccessRigOn(t, apitest.TracePublicSocketStore(t, storetest.Open(t), tracer), func(_ http.ResponseWriter, r *http.Request) bool {
				if r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/registry/") {
					during()
				}
				return false
			})
			testserver.SeedMember(t, rig.database, rig.deps, bob, "full", "")
			key, keyOfMissing := uuid.NewString(), uuid.NewString()
			answer := rig.send(t, bob, key, "Anyone?", "vaulted")
			tracer.broken.Store(false)
			switch {
			case name == unread && answer.Code < http.StatusInternalServerError:
				t.Errorf("the send answers %d %s, want an error", answer.Code, answer.Body)
			case name == restricted && (answer.Code != http.StatusForbidden || !strings.Contains(answer.Body.String(), `"RESTRICTED_MEMBER"`)):
				t.Errorf("the send answers %d %s, want 403 RESTRICTED_MEMBER", answer.Code, answer.Body)
			}
			if name == restricted {
				answer = withoutTheKeyNamedBack(answer)
			}
			if name != unread {
				missing := rig.send(t, bob, keyOfMissing, "Anyone?", "ghost")
				for _, difference := range apitest.AnswerDifferences(answer, missing, strings.NewReplacer("ghost", "vaulted", keyOfMissing, key)) {
					t.Errorf("the send %s", difference)
				}
			}
			if broadcasts, messages := broadcastCount(t, rig.handler), apitest.CountMessages(t, rig.database); broadcasts != 0 || messages != 0 {
				t.Errorf("the send wrote %d broadcasts and %d messages, want nothing written", broadcasts, messages)
			}
		})
	}
}

func TestARepeatedSendLeavesOutACopyItsSenderNoLongerSees(t *testing.T) {
	t.Parallel()
	rig := newBroadcastAccessRig(t)
	key := uuid.NewString()
	send := func() *httptest.ResponseRecorder {
		t.Helper()
		return rig.send(t, apitest.UnlistedPerson, key, "Report your state.", "planner")
	}
	first := send()
	if first.Code != http.StatusCreated {
		t.Fatalf("send: status=%d body=%s", first.Code, first.Body.String())
	}
	sent := apitest.DecodeBody[apitest.BroadcastResponse](t, first)
	apitest.SeedExec(t, rig.database, "the session's reply", `
		insert into comments (direct_session_id, reply_to, answers, author, body)
		select direct_session_id, id, id, '{"kind":"session","id":"planner"}'::jsonb, $2::text from comments where id = $1`,
		sent.Recipients[0].Message.ID, "The cobaltlantern build is ready.")
	require := func(stage string, recipients int, namesVault bool) {
		t.Helper()
		repeat := send()
		if repeat.Code != http.StatusCreated || !apitest.Replayed(repeat) {
			t.Fatalf("%s: repeat: status=%d body=%s, want the first send replayed", stage, repeat.Code, repeat.Body.String())
		}
		broadcast := apitest.DecodeBody[apitest.BroadcastResponse](t, repeat)
		if broadcast.ID != sent.ID || len(broadcast.Recipients) != recipients {
			t.Errorf("%s: the repeat answers broadcast %s with %d recipients, want %s with %d",
				stage, broadcast.ID, len(broadcast.Recipients), sent.ID, recipients)
		}
		if got := strings.Contains(repeat.Body.String(), vaultWord); got != namesVault {
			t.Errorf("%s: the repeat holds the reply: %t, want %t: %s", stage, got, namesVault, repeat.Body.String())
		}
	}
	require("while no project is private", 1, true)
	rig.place(t, "planner", "VAULT")
	testserver.MakeMessageProjectPrivate(t, rig.deps)
	require("once the session worked in a private project", 0, false)
}
