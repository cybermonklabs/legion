package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/files/filestest"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	thirdTestProject = "OPENR"
	listeningSession = "session-that-gets-messages"
	keptFile         = "kept.txt"

	whoSeesPrivate = "alice,carol"
	whoIsFull      = "alice,carol,dave"
	whoSeesOpen    = "alice,carol,dave,bob"

	usedError  = "The run in " + privateTestProject + " failed."
	usedAnswer = "The run in " + privateTestProject + " is done."
)

var usedErrorCall = receiverCall{http.MethodPost, "/reply", map[string]any{"attempt": 1, "error": usedError}}

// usedSessionRig has alice, who owns the private project, carol, a full member on its list, dave, a full member outside it,
// and bob, a limited member of the public project. Nothing is private before makePrivate.
type usedSessionRig struct {
	*privateProjectRig
	listener *roleRouteListener
	records  int64
}

func newUsedSessionRig(t *testing.T, rowRules bool) *usedSessionRig {
	t.Helper()
	listener := newRoleRouteListener(t)
	serving := testServerOptions{envoyURL: listener.server.URL, files: filestest.NewMemory(), lifetime: t.Context()}
	rig := &usedSessionRig{listener: listener}
	if rowRules {
		rig.privateProjectRig = newPrivateProjectRig(t, serving)
	} else {
		rig.privateProjectRig = &privateProjectRig{brokerTokenRig: newBrokerTokenRigOn(t, serving), caller: newBrokerCaller(t)}
		for _, project := range []string{brokerTestProject, privateTestProject} {
			requireTaken(t, "create "+project, rig.asPerson(t, http.MethodPost, "/api/v1/projects", map[string]any{"key": project, "name": project}), http.StatusCreated)
		}
	}
	requireTaken(t, "create "+thirdTestProject, rig.asPerson(t, http.MethodPost, "/api/v1/projects",
		map[string]any{"key": thirdTestProject, "name": thirdTestProject}), http.StatusCreated)
	for _, person := range []string{"carol", "dave"} {
		seedMember(t, rig.database, rig.deps, person, "full", "")
	}
	rig.agent(t, listeningSession, "")
	return rig
}

func (rig *usedSessionRig) makePrivate(t *testing.T) {
	t.Helper()
	seedMember(t, rig.database, rig.deps, "carol", "full", privateTestProject)
	seedMember(t, rig.database, rig.deps, "bob", "restricted", brokerTestProject)
	rig.privateProjectRig.makePrivate(t)
}

// agent registers a session whose uses are all known, with none of a project. An empty project leaves it in none.
func (rig *usedSessionRig) agent(t *testing.T, session, project string) {
	t.Helper()
	rig.listener.claim("role-of-"+session, session, true)
	useSession(t, rig.database, session, brokerTestPerson)
	sealSessionUses(t, rig.database, session, false)
	if project != "" {
		seedExec(t, rig.database, "place "+session, `update agent_sessions set project_key = $2, placed_by_broker = true where id = $1`, session, project)
	}
}

func (rig *usedSessionRig) brokerTold(t *testing.T, session, project string) {
	t.Helper()
	use := rig.records + 1
	rig.records += 2
	seedExec(t, rig.database, "a use that the broker told", `insert into session_use_broker_records (number, kind, session_id, payload, preissue_activation)
		values ($1, 'use', $2, jsonb_build_object('projects', jsonb_build_array($3::text)), (select turned_on_at::text from row_security_switch))`, use, session, project)
	seedExec(t, rig.database, "the token of that use", `insert into session_use_broker_records (number, kind, session_id, payload, use_number)
		values ($1, 'issued_with_yes', $2, '{}', $3)`, rig.records, session, use)
}

func (rig *usedSessionRig) personTold(t *testing.T, session, project string) {
	t.Helper()
	useSession(t, rig.database, session, brokerTestPerson, project)
}

// usedCredential is a token of person for session: one of the broker, which proves the session, or a personal one, which
// only names it. Its messages go to the session to, or to listeningSession where that is empty.
type usedCredential struct {
	rig                *usedSessionRig
	session, token, to string
	personal           bool
}

// proven gives a token of the broker for the session, which names projects.
func (rig *usedSessionRig) proven(t *testing.T, session, person string, projects ...string) usedCredential {
	t.Helper()
	return rig.brokerToken(t, ciphertoken.ProjectScopeNamed, session, person, projects)
}

// provenAsPerson gives a token like proven's that also acts as its person.
func (rig *usedSessionRig) provenAsPerson(t *testing.T, session, person string, projects ...string) usedCredential {
	t.Helper()
	return rig.brokerToken(t, ciphertoken.ProjectScopePerson, session, person, projects)
}

func (rig *usedSessionRig) brokerToken(t *testing.T, scope, session, person string, projects []string) usedCredential {
	t.Helper()
	answer := liveNamedToken(rig.caller.jkt)
	answer.ProjectScope, answer.Session, answer.Person, answer.Projects = scope, session, person, projects
	held := usedCredential{rig: rig, session: session, token: strings.Join(append([]string{session, person, scope}, projects...), "-")}
	rig.broker.Says(held.token, answer)
	requireTaken(t, held.token+" is a token", rig.send(t, held.token, http.MethodGet, "/api/v1/whoami", nil), http.StatusOK)
	return held
}

func (rig *usedSessionRig) named(t *testing.T, session, person string, projects ...string) usedCredential {
	t.Helper()
	name := strings.Join(append([]string{session, person}, projects...), "-")
	return usedCredential{rig: rig, session: session, personal: true,
		token: mintPersonalToken(t, rig.handler, person, name, []string{model.ScopePerson}, projects...).Token}
}

func (c usedCredential) send(t *testing.T, method, path string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	if c.personal {
		return agentRequest(t, c.rig.handler, method, path+"?session="+c.session, body, c.token)
	}
	return c.rig.send(t, c.token, method, path, body)
}

func (c usedCredential) upload(t *testing.T, version, name string) *httptest.ResponseRecorder {
	t.Helper()
	path, content := "/api/"+version+"/agents/"+c.session+"/artifacts", []byte(uuid.NewString())
	if !c.personal {
		return c.rig.serve(c.rig.caller.presentingUpload(t, path, c.token, name, "text/plain", content))
	}
	body, kind, err := apitest.MultipartUpload(map[string]string{"name": name, "actor": string(mustSessionUseJSON(t, model.Actor{Kind: "session", ID: c.session}))},
		name, "text/plain", content)
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, path, body)
	request.Header.Set("Content-Type", kind)
	request.Header.Set("Authorization", "Bearer "+c.token)
	return c.rig.serve(request)
}

func (c usedCredential) receiver() string { return cmp.Or(c.to, listeningSession) }

// usedWrite is one entry that a session stores on no issue and no document of a project.
type usedWrite struct {
	name     string
	versions []string
	asPerson bool
	provenBy bool
	send     func(t *testing.T, c usedCredential, version, words string) *httptest.ResponseRecorder
}

func usedWrites() []usedWrite {
	both := []string{"v1", "v2"}
	ask := func(project string) func(*testing.T, usedCredential, string, string) *httptest.ResponseRecorder {
		return func(t *testing.T, c usedCredential, _, words string) *httptest.ResponseRecorder {
			return c.send(t, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": words, "project": project})
		}
	}
	return []usedWrite{
		{name: "a message", versions: both, asPerson: true, send: func(t *testing.T, c usedCredential, version, words string) *httptest.ResponseRecorder {
			return c.send(t, http.MethodPost, "/api/"+version+"/agents/"+c.receiver()+"/messages", map[string]any{"body": words, "delivery": "aside"})
		}},
		{name: "a broadcast", versions: both, asPerson: true, send: func(t *testing.T, c usedCredential, version, words string) *httptest.ResponseRecorder {
			return c.send(t, http.MethodPost, "/api/"+version+"/broadcasts", map[string]any{"body": words, "delivery": "steer", "session_ids": []string{c.receiver()}})
		}},
		{name: "a file", versions: both, send: func(t *testing.T, c usedCredential, version, words string) *httptest.ResponseRecorder {
			return c.upload(t, version, words+".txt")
		}},
		{name: "a new version of a file", versions: both, send: func(t *testing.T, c usedCredential, version, _ string) *httptest.ResponseRecorder {
			return c.upload(t, version, keptFile)
		}},
		{name: "a question", versions: []string{"v2"}, provenBy: true, send: ask("")},
		{name: "a question about the public project", versions: []string{"v2"}, provenBy: true, send: ask(brokerTestProject)},
	}
}

// each sends every write of the credential, a personal token's by the first version alone, which reads the session parameter.
func (c usedCredential) each(t *testing.T, check func(t *testing.T, write usedWrite, response *httptest.ResponseRecorder, before, after string)) {
	t.Helper()
	for _, write := range usedWrites() {
		if c.personal && write.provenBy {
			continue
		}
		for _, version := range write.versions {
			if c.personal && version != "v1" {
				continue
			}
			words := "words-" + uuid.NewString()
			before := c.rig.storedOf(t, words)
			response := write.send(t, c, version, words)
			t.Run(fmt.Sprintf("%s by %s at %s", write.name, c.token[:min(len(c.token), 60)], version), func(t *testing.T) {
				check(t, write, response, before, c.rig.storedOf(t, words))
			})
		}
	}
}

func (rig *usedSessionRig) storedOf(t *testing.T, words string) string {
	t.Helper()
	var held string
	if err := rig.database.Pool.QueryRow(t.Context(), `select concat_ws(' ', (select count(*) from messages where body = $1),
		(select count(*) from broadcasts where body = $1), (select count(*) from going_requests where words = $1),
		(select count(*) from artifacts), (select count(*) from artifact_versions),
		(select count(*) from events e where e.payload::text like '%' || $1 || '%'),
		(select count(*) from graph_nodes n where n::text like '%' || $1 || '%'))`, words).Scan(&held); err != nil {
		t.Fatal(err)
	}
	return held
}

func (c usedCredential) requireRefused(t *testing.T, status int, code string) {
	t.Helper()
	c.each(t, func(t *testing.T, _ usedWrite, response *httptest.ResponseRecorder, before, after string) {
		if response.Code != status || before != after {
			t.Fatalf("status=%d body=%s, stored %s -> %s; want %d and nothing stored", response.Code, response.Body, before, after, status)
		}
		got, text := refusalOf(t, response)
		if code != "" && (got != code || !strings.Contains(text, "Start a new session.")) {
			t.Errorf("refused with %s %q, want %s and the way out", got, text, code)
		}
		requireNoneOf(t, "the refusal", response.Body.String(), privateTestProject)
	})
}

func (c usedCredential) requireStored(t *testing.T) {
	t.Helper()
	c.each(t, func(t *testing.T, _ usedWrite, response *httptest.ResponseRecorder, before, after string) {
		if response.Code != http.StatusCreated && response.Code != http.StatusOK || before == after {
			t.Errorf("status=%d body=%s, stored %s -> %s; want it stored", response.Code, response.Body, before, after)
		}
	})
}

func (rig *usedSessionRig) message(t *testing.T, writer, session string) string {
	t.Helper()
	return createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+session+"/messages",
		map[string]any{"body": "Look at the run.", "delivery": "aside"}, writer))
}

func (rig *usedSessionRig) requireSent(t *testing.T, messages ...string) {
	t.Helper()
	for _, id := range messages {
		if state := awaitAttemptSettled(t, rig.database, id, "", 1); state != model.DeliveryStateSent {
			t.Fatalf("the message %s is %s, want it sent", id, state)
		}
	}
}

func (rig *usedSessionRig) requireReaders(t *testing.T, what, path, want string) {
	t.Helper()
	var readers []string
	for _, person := range strings.Split(whoSeesOpen, ",") {
		response := dispatchRequest(t, rig.handler, http.MethodGet, path, nil, person)
		switch response.Code {
		case http.StatusOK:
			readers = append(readers, person)
		case http.StatusNotFound:
		default:
			t.Fatalf("%s as %s: status=%d body=%s", path, person, response.Code, response.Body)
		}
	}
	if got := strings.Join(readers, ","); got != want {
		t.Errorf("%s is read by %q, want %q", what, got, want)
	}
}

func attemptsIn(t *testing.T, read *httptest.ResponseRecorder) []model.MessageDelivery {
	t.Helper()
	return decodeBody[struct {
		Message model.Message `json:"message"`
	}](t, read).Message.Deliveries
}

func (rig *usedSessionRig) attemptOf(t *testing.T, person, message string) model.MessageDelivery {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/messages/"+message, nil, person)
	requireTaken(t, person+" reads the message", response, http.StatusOK)
	attempts := attemptsIn(t, response)
	if len(attempts) != 1 {
		t.Fatalf("%s reads %d attempts of %s, want one: %s", person, len(attempts), message, response.Body)
	}
	return attempts[0]
}

func (rig *usedSessionRig) requireAttempt(t *testing.T, person, message, state, reason, reply string) {
	t.Helper()
	attempt := rig.attemptOf(t, person, message)
	if attempt.State != state || deref(attempt.Error) != reason || deref(attempt.ReplyID) != reply {
		t.Errorf("%s reads the attempt %s %q with the answer %q, want %s %q %q", person, attempt.State, deref(attempt.Error), deref(attempt.ReplyID), state, reason, reply)
	}
}

func (rig *usedSessionRig) listPerson(t *testing.T, person string, lists bool) {
	t.Helper()
	by := model.BrowserActor(brokerTestPerson)
	accessWrite(t, rig.database, "change the list of "+privateTestProject, func(tx pgx.Tx) (err error) {
		if lists {
			_, _, err = access.AddPrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, person, by)
		} else {
			_, _, err = access.RemovePrincipal(t.Context(), tx, rig.deps.Events, privateTestProject, access.PrincipalPerson, person, by)
		}
		return err
	})
}

func TestAMessageToAnAgentTakesOnlyWhatItsWriterMaySee(t *testing.T) {
	t.Parallel()
	rig := newUsedSessionRig(t, true)
	rig.makePrivate(t)
	path := func(message string) string { return "/api/v1/messages/" + message }

	for _, use := range []struct {
		name, session string
		record        func(*usedSessionRig, *testing.T, string, string)
	}{
		{"a use that the broker told", "agent-of-the-broker", (*usedSessionRig).brokerTold},
		{"a use without a time", "agent-of-a-personal-token", (*usedSessionRig).personTold},
	} {
		t.Run("written after "+use.name, func(t *testing.T) {
			rig.agent(t, use.session, "")
			rig.listener.holdTo(use.session, brokerTestProject, privateTestProject)
			use.record(rig, t, use.session, privateTestProject)
			byOutsider, byMember := rig.message(t, "dave", use.session), rig.message(t, "carol", use.session)
			byHeldToken := createdID(t, agentRequest(t, rig.handler, http.MethodPost, "/api/v1/agents/"+use.session+"/messages",
				map[string]any{"body": "Look at the public run.", "delivery": "aside"},
				mintPersonalToken(t, rig.handler, "carol", "held for "+use.session, []string{model.ScopePerson}, brokerTestProject).Token))
			rig.requireSent(t, byOutsider, byMember, byHeldToken)
			for _, when := range []string{"at once", "after the work over old entries ran again"} {
				rig.requireReaders(t, "the message of a person outside the project, "+when, path(byOutsider), whoIsFull)
				rig.requireReaders(t, "the message of a person who sees the project, "+when, path(byMember), whoSeesPrivate)
				rig.requireReaders(t, "the message under a token held to the public project, "+when, path(byHeldToken), whoIsFull)
				walkOldEntries(t, rig.database, privateTestProject, false)
			}
		})
	}

	const former, newcomer = "erin@example.com", "grace@example.com"
	seedMember(t, rig.database, rig.deps, former, "full", privateTestProject)
	seedMember(t, rig.database, rig.deps, newcomer, "full", "")
	for _, late := range []struct {
		name, session, writer string
		change                func(t *testing.T, message string)
		want                  string
		writerReads           bool
	}{
		{"who could see the project", "late-member", "carol", nil, whoSeesPrivate, true},
		{"who could see it and has lost it", "late-former-member", former, func(t *testing.T, _ string) { rig.listPerson(t, former, false) }, whoSeesPrivate, false},
		{"who could not see it", "late-outsider", "dave", nil, whoIsFull, true},
		{"who could not see it and can now", "late-newcomer", newcomer, func(t *testing.T, _ string) { rig.listPerson(t, newcomer, true) }, whoIsFull, true},
		{"of whose sight Dispatch knows nothing", "late-unknown", "dave", func(t *testing.T, message string) {
			seedExec(t, rig.database, "forget what the writer could not see", `delete from session_use_unseen where message_id = $1`, message)
		}, whoSeesPrivate, false},
	} {
		t.Run("a later use of the receiver, by a writer "+late.name, func(t *testing.T) {
			rig.agent(t, late.session, "")
			message := rig.message(t, late.writer, late.session)
			rig.requireSent(t, message)
			if late.change != nil {
				late.change(t, message)
			}
			rig.personTold(t, late.session, privateTestProject)
			walkOldEntries(t, rig.database, privateTestProject, false)
			rig.requireReaders(t, "the message", path(message), late.want)
			if reads := dispatchRequest(t, rig.handler, http.MethodGet, path(message), nil, late.writer).Code == http.StatusOK; reads != late.writerReads {
				t.Errorf("its writer reads it: %t, want %t", reads, late.writerReads)
			}
		})
	}

	t.Run("an error reported before the use was stored", func(t *testing.T) {
		const session = "late-error"
		rig.agent(t, session, "")
		message := rig.message(t, "dave", session)
		rig.requireSent(t, message)
		agent := rig.proven(t, session, brokerTestPerson)
		requireTaken(t, "report the error", sendAsReceiver(t, rig.privateProjectRig, agent.token, session, "", "v1", message, usedErrorCall), http.StatusOK)
		rig.requireAttempt(t, "dave", message, model.DeliveryStateFailed, usedError, "")
		rig.personTold(t, session, privateTestProject)
		walkOldEntries(t, rig.database, privateTestProject, false)
		rig.requireAttempt(t, "dave", message, model.DeliveryStateFailed, store.WithheldReason, "")
		rig.requireAttempt(t, "carol", message, model.DeliveryStateFailed, usedError, "")
	})
}

func (rig *usedSessionRig) keepFile(t *testing.T, session string) {
	t.Helper()
	requireTaken(t, "keep a file with "+session, multipartRequest(t, rig.handler, "/api/v1/agents/"+session+"/artifacts",
		map[string]string{"name": keptFile}, keptFile, "text/plain", []byte("first"), "dave"), http.StatusCreated)
}

func TestAnAgentIsToldWhyItMayNotWriteOutsideAProjectThatItUsed(t *testing.T) {
	t.Parallel()
	t.Run("what it stores", testWhatAUsedSessionStores)
	t.Run("while a project is prepared", testWhatAUsedSessionStoresWhilePrepared)
	t.Run("what it answers", testWhatAUsedSessionAnswers)
	for _, rowRules := range []bool{false, true} {
		t.Run(fmt.Sprintf("while everything is public, with row rules %t", rowRules), func(t *testing.T) {
			t.Parallel()
			rig := newUsedSessionRig(t, rowRules)
			var on bool
			if err := rig.database.Pool.QueryRow(t.Context(), `select turned_on_at is not null from row_security_switch`).Scan(&on); err != nil || on != rowRules {
				t.Fatalf("the row rules are on: %t (%v), want %t", on, err, rowRules)
			}
			const session = "agent-while-public"
			rig.agent(t, session, "")
			rig.keepFile(t, session)
			rig.personTold(t, session, privateTestProject)
			for _, held := range []usedCredential{
				rig.provenAsPerson(t, session, "dave"), rig.provenAsPerson(t, session, "dave", brokerTestProject), rig.named(t, session, "dave"),
			} {
				held.requireStored(t)
			}
			message := rig.message(t, "dave", session)
			rig.requireSent(t, message)
			reporting := rig.proven(t, session, brokerTestPerson, privateTestProject)
			requireTaken(t, "report an error", sendAsReceiver(t, rig.privateProjectRig, reporting.token, session, "", "v1", message, usedErrorCall), http.StatusOK)
			rig.requireAttempt(t, "dave", message, model.DeliveryStateFailed, usedError, "")
			const earlier = "The words that an earlier release stored."
			seedExec(t, rig.database, "an error of an earlier release", `update message_deliveries set error = $2 where message_id = $1`, message, earlier)
			rig.requireAttempt(t, "dave", message, model.DeliveryStateFailed, earlier, "")
		})
	}
}

func testWhatAUsedSessionStores(t *testing.T) {
	t.Parallel()
	rig := newUsedSessionRig(t, true)
	rig.makePrivate(t)
	const ofNone, ofPublic, fork, elsewhere = "agent-of-no-project", "agent-of-the-public-project", "fork-of-the-agent", "agent-that-used-another"
	for session, project := range map[string]string{ofNone: "", ofPublic: brokerTestProject, fork: "", elsewhere: ""} {
		rig.agent(t, session, project)
		rig.keepFile(t, session)
	}
	for _, session := range []string{ofNone, ofPublic} {
		rig.personTold(t, session, privateTestProject)
	}
	rig.personTold(t, elsewhere, thirdTestProject)
	if err := pgx.BeginFunc(t.Context(), rig.database.Pool, func(tx pgx.Tx) error {
		_, err := store.RecordSessionOrigin(t.Context(), tx, fork, "registration", 1000, json.RawMessage(`{"kind":"sessions","sessions":["`+ofNone+`"]}`), true)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	hidden := apicode.SessionProjectHidden.Name()
	for _, session := range []string{ofNone, ofPublic} {
		for _, projects := range [][]string{nil, {brokerTestProject}} {
			rig.provenAsPerson(t, session, "dave", projects...).requireRefused(t, http.StatusForbidden, hidden)
			unscoped := rig.proven(t, session, "dave", projects...)
			unscoped.each(t, func(t *testing.T, write usedWrite, response *httptest.ResponseRecorder, before, after string) {
				want := hidden
				if write.asPerson {
					want = apicode.OAuthScopeRequired.Name()
				}
				if code, _ := refusalOf(t, response); response.Code != http.StatusForbidden || code != want || before != after {
					t.Errorf("status=%d body=%s, stored %s -> %s; want 403 %s", response.Code, response.Body, before, after, want)
				}
			})
			ask := func(project string) *httptest.ResponseRecorder {
				return unscoped.send(t, http.MethodPost, "/api/v2/going-requests", map[string]any{"words": "What runs there?", "project": project})
			}
			toHidden, toMissing := ask(privateTestProject), ask(missingProject)
			if toHidden.Code != toMissing.Code || toHidden.Body.String() != strings.ReplaceAll(toMissing.Body.String(), missingProject, privateTestProject) {
				t.Errorf("a question about the hidden project: %d %s; about a missing one: %d %s", toHidden.Code, toHidden.Body, toMissing.Code, toMissing.Body)
			}
		}
	}
	rig.provenAsPerson(t, fork, "dave", brokerTestProject).requireRefused(t, http.StatusForbidden, hidden)
	rig.provenAsPerson(t, elsewhere, "dave", brokerTestProject).requireStored(t)

	t.Run("before its uses are all known", func(t *testing.T) {
		const session = "agent-that-still-waits"
		rig.agent(t, session, "")
		rig.keepFile(t, session)
		rig.personTold(t, session, privateTestProject)
		seedExec(t, rig.database, "a use can still come", `update session_use_sessions set origin_unknown = true where session_id = $1`, session)
		rig.provenAsPerson(t, session, "dave").requireRefused(t, http.StatusForbidden, hidden)
	})
	t.Run("with an unknown origin and no known use", func(t *testing.T) {
		const session = "agent-of-unknown-origin"
		rig.agent(t, session, "")
		rig.keepFile(t, session)
		sealSessionUses(t, rig.database, session, true)
		rig.provenAsPerson(t, session, "dave", brokerTestProject).requireStored(t)
		if waiting := countRows(t, rig.database, `select count(*) from session_use_waiting where session_id = $1`, session); waiting == 0 {
			t.Error("nothing that it stored waits for its origin")
		}
	})
	t.Run("again under one key", func(t *testing.T) {
		agent, key := rig.provenAsPerson(t, ofNone, "dave"), uuid.NewString()
		before := rig.storedOf(t, key)
		var answers []string
		for range 2 {
			request := rig.caller.presenting(t, http.MethodPost, "/api/v1/agents/"+listeningSession+"/messages", agent.token, map[string]any{"body": key, "delivery": "aside"})
			request.Header.Set(contracts.IdempotencyKeyHeader, key)
			refused := rig.serve(request)
			answers = append(answers, fmt.Sprint(refused.Code, " ", refused.Body))
		}
		if !strings.HasPrefix(answers[0], "403 ") || answers[0] != answers[1] || rig.storedOf(t, key) != before {
			t.Errorf("answered %q, want one refusal twice and nothing stored", answers)
		}
	})
	t.Run("on another project's issue", func(t *testing.T) {
		agent := rig.proven(t, ofNone, "dave", brokerTestProject)
		issue := rig.issue(t, brokerTestProject, "A public issue", nil)
		requireTaken(t, "comment on it", agent.send(t, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Seen."}), http.StatusCreated)
		requireTaken(t, "upload to it", rig.serve(rig.caller.presentingUpload(t, "/api/v1/issues/"+issue+"/artifacts", agent.token, "run.txt", "text/plain", []byte("run"))), http.StatusCreated)
	})
	t.Run("under a token that only names it", func(t *testing.T) {
		for _, held := range []usedCredential{rig.named(t, ofNone, "dave"), rig.named(t, ofNone, "carol", brokerTestProject)} {
			held.requireRefused(t, http.StatusNotFound, "")
		}
		rig.listener.holdTo(listeningSession, brokerTestProject, privateTestProject)
		lists := rig.named(t, ofNone, "carol", privateTestProject)
		message := createdID(t, lists.send(t, http.MethodPost, "/api/v1/agents/"+listeningSession+"/messages", map[string]any{"body": "For the project.", "delivery": "aside"}))
		broadcast := createdID(t, lists.send(t, http.MethodPost, "/api/v1/broadcasts", map[string]any{"body": "For the project.", "delivery": "steer", "session_ids": []string{listeningSession}}))
		file := lists.upload(t, "v1", "listed.txt")
		requireTaken(t, "store a file", file, http.StatusCreated)
		slug := decodeBody[struct {
			Artifact model.Artifact `json:"artifact"`
		}](t, file).Artifact.Slug
		for what, path := range map[string]string{
			"the message": "/api/v1/messages/" + message, "the broadcast": "/api/v1/broadcasts/" + broadcast, "the file": "/api/v1/agents/" + ofNone + "/artifacts/" + slug,
		} {
			rig.requireReaders(t, what, path, whoSeesPrivate)
		}
	})
}

func testWhatAUsedSessionStoresWhilePrepared(t *testing.T) {
	t.Parallel()
	rig := newUsedSessionRig(t, true)
	seedMember(t, rig.database, rig.deps, "bob", "restricted", brokerTestProject)
	seedExec(t, rig.database, "prepare the project", `insert into project_privacy_preparations (project_key, revision, state, asked_by, asked_at)
		values ($1, 1, 'preparing', $2, now())`, privateTestProject, brokerTestPerson)
	for session, project := range map[string]string{"agent-of-no-project": "", "agent-of-the-public-project": brokerTestProject, "agent-of-a-limited-member": brokerTestProject} {
		rig.agent(t, session, project)
		rig.keepFile(t, session)
		rig.personTold(t, session, privateTestProject)
	}
	rig.provenAsPerson(t, "agent-of-no-project", "dave").requireStored(t)
	rig.provenAsPerson(t, "agent-of-the-public-project", "dave").requireStored(t)
	const seenByAll = "session-of-the-public-project"
	rig.agent(t, seenByAll, brokerTestProject)
	limited := rig.provenAsPerson(t, "agent-of-a-limited-member", "bob")
	limited.to = seenByAll
	limited.requireRefused(t, http.StatusForbidden, apicode.SessionProjectHidden.Name())
}

type usedEvents struct {
	acceptedBy []model.Actor
	delivered  []model.MessageDeliveryEventPayload
	all        string
}

// eventsUntil gathers what the socket gives of message until the issue marker is filed.
func eventsUntil(t *testing.T, client *socketClient, message, marker string) usedEvents {
	t.Helper()
	var held usedEvents
	for _, raw := range eventsUntilIssue(t, client, marker) {
		held.all += string(raw) + "\n"
		var event struct {
			Type    string          `json:"type"`
			Actor   model.Actor     `json:"actor"`
			Payload json.RawMessage `json:"payload"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			t.Fatal(err)
		}
		switch event.Type {
		case messageAccepted:
			var accepted model.MessageAcceptedEventPayload
			if err := json.Unmarshal(event.Payload, &accepted); err != nil {
				t.Fatal(err)
			}
			if accepted.MessageID == message {
				held.acceptedBy = append(held.acceptedBy, event.Actor)
			}
		case "message.delivery":
			var delivered model.MessageDeliveryEventPayload
			if err := json.Unmarshal(event.Payload, &delivered); err != nil {
				t.Fatal(err)
			}
			if delivered.MessageID == message {
				held.delivered = append(held.delivered, delivered)
			}
		}
	}
	return held
}

func (held usedEvents) reasons() []string {
	var reasons []string
	for _, delivered := range held.delivered {
		reasons = append(reasons, delivered.State+" "+delivered.Error)
	}
	return reasons
}

func testWhatAUsedSessionAnswers(t *testing.T) {
	t.Parallel()
	rig := newUsedSessionRig(t, true)
	rig.makePrivate(t)
	const sender = "agent-of-the-public-project-that-sends"
	rig.agent(t, sender, brokerTestProject)
	rig.listener.holdTo(sender, brokerTestProject)
	sending := rig.provenAsPerson(t, sender, "carol", brokerTestProject)
	daemon := mintPersonalToken(t, rig.handler, "dave", "the daemon of the public project", nil, brokerTestProject).Token
	server := httptest.NewServer(rig.handler)
	defer server.Close()

	for _, agent := range []struct {
		name, session, project, person string
		projects                       []string
		byDaemon, unnamed              bool
	}{
		{name: "an agent of no project", session: "answers-of-none", person: "dave", projects: []string{brokerTestProject}},
		{name: "an agent whose credential names no project", session: "answers-of-a-person", person: "dave"},
		{name: "an agent of the public project held to the private one", session: "answers-of-the-public", project: brokerTestProject, person: brokerTestPerson, projects: []string{privateTestProject}, unnamed: true},
		{name: "an agent of no project held to the private one", session: "answers-of-the-private", person: brokerTestPerson, projects: []string{privateTestProject}, unnamed: true},
		{name: "the daemon that answers for an agent of the public project", session: "answers-of-the-daemon", project: brokerTestProject, byDaemon: true},
	} {
		t.Run(agent.name, func(t *testing.T) {
			rig.agent(t, agent.session, agent.project)
			rig.listener.holdTo(agent.session, brokerTestProject, privateTestProject)
			rig.personTold(t, agent.session, privateTestProject)
			ofOutsider, ofMember := rig.message(t, "dave", agent.session), rig.message(t, "carol", agent.session)
			ofAgent := createdID(t, sending.send(t, http.MethodPost, "/api/v1/agents/"+agent.session+"/messages", map[string]any{"body": "Look at the run.", "delivery": "aside"}))
			sent := postBroadcast(t, rig.handler, map[string]any{"body": "Report.", "delivery": "steer", "session_ids": []string{agent.session}}, "dave")
			requireTaken(t, "broadcast", sent, http.StatusCreated)
			broadcast := decodeBody[broadcastResponse](t, sent)
			copied := broadcast.Recipients[0].Message.ID
			rig.requireSent(t, ofOutsider, ofMember, ofAgent, copied)
			rig.listener.holdTo(agent.session, brokerTestProject)

			watching := map[string]*socketClient{}
			var since int64
			for _, person := range []string{"dave", "carol"} {
				watching[person] = dialEvents(t, server, rig.database, asUser(person))
				since = subscribeEvents(t, watching[person], "events", nil)
			}
			send := func(message string, call receiverCall) *httptest.ResponseRecorder {
				return agentRequest(t, rig.handler, call.method, call.path("v1", message), call.bodyOf(agent.session), daemon)
			}
			if !agent.byDaemon {
				own := rig.proven(t, agent.session, agent.person, agent.projects...)
				send = func(message string, call receiverCall) *httptest.ResponseRecorder {
					return sendAsReceiver(t, rig.privateProjectRig, own.token, agent.session, "", "v1", message, call)
				}
			}
			if !agent.byDaemon {
				for _, message := range []string{ofOutsider, ofMember} {
					requireTaken(t, "accept a message", send(message, receiverCalls("v1")["accept"]), http.StatusOK)
				}
				if attempt := rig.attemptOf(t, "dave", ofOutsider); attempt.AcceptedAt == nil {
					t.Error("the sender does not read that their message was accepted")
				}
			}
			messages := []string{ofOutsider, ofAgent, copied}
			if agent.byDaemon {
				requireTaken(t, "answer a message that the daemon's token does not reach", send(ofMember, usedErrorCall), http.StatusNotFound)
			} else {
				messages = append(messages, ofMember)
			}
			for _, message := range messages {
				requireTaken(t, "report an error", send(message, usedErrorCall), http.StatusOK)
			}
			rig.requireAttempt(t, "dave", ofOutsider, model.DeliveryStateFailed, store.WithheldReason, "")
			rig.requireAttempt(t, "carol", ofOutsider, model.DeliveryStateFailed, usedError, "")
			if !agent.byDaemon {
				rig.requireAttempt(t, "carol", ofMember, model.DeliveryStateFailed, usedError, "")
			}

			answers := map[string]string{}
			for _, message := range messages {
				answered := send(message, receiverCall{http.MethodPost, "/reply", map[string]any{"attempt": 1, "body": usedAnswer}})
				answers[message] = createdID(t, answered)
				notice := decodeBody[struct {
					Notice string `json:"notice"`
				}](t, answered).Notice
				if want := message != ofMember; (notice != "") != want || strings.Contains(notice, privateTestProject) {
					t.Errorf("the answer to %s says %q of its sender, want words: %t", message, notice, want)
				}
				rig.requireReaders(t, "the answer", "/api/v1/messages/"+answers[message], whoSeesPrivate)
			}
			for _, message := range []string{ofOutsider, copied} {
				rig.requireAttempt(t, "dave", message, model.DeliveryStateSent, "", "")
				rig.requireAttempt(t, "carol", message, model.DeliveryStateSent, "", answers[message])
			}
			if !agent.byDaemon {
				rig.requireAttempt(t, "carol", ofMember, model.DeliveryStateSent, "", answers[ofMember])
			}
			readers := whoIsFull
			if agent.project != "" {
				readers = whoSeesOpen
			}
			rig.requireReaders(t, "the message of the outsider", "/api/v1/messages/"+ofOutsider, readers)
			rig.requireReaders(t, "the message of the member", "/api/v1/messages/"+ofMember, whoSeesPrivate)
			for person, want := range map[string]int{"dave": 0, "carol": 1} {
				listed := dispatchRequest(t, rig.handler, http.MethodGet, "/api/v1/broadcasts", nil, person)
				requireTaken(t, person+" lists broadcasts", listed, http.StatusOK)
				summaries := decodeBody[[]broadcastSummary](t, listed)
				at := slices.IndexFunc(summaries, func(summary broadcastSummary) bool { return summary.ID == broadcast.ID })
				if at < 0 || summaries[at].Replies != want {
					t.Errorf("%s reads %s, want %d answers to the broadcast", person, listed.Body, want)
				}
			}
			if read := sending.send(t, http.MethodGet, "/api/v1/messages/"+answers[ofAgent], nil); read.Code != http.StatusNotFound {
				t.Errorf("the sending agent reads the answer: %d %s", read.Code, read.Body)
			}

			marker := rig.issue(t, brokerTestProject, "After "+agent.name, nil)
			for person, reasons := range map[string][]string{
				"dave":  {"failed " + store.WithheldReason, "sent "},
				"carol": {"failed " + store.WithheldReason, "failed " + usedError, "sent "},
			} {
				again := dialEvents(t, server, rig.database, asUser(person))
				subscribeEvents(t, again, "events", &since)
				for when, held := range map[string]usedEvents{
					"live": eventsUntil(t, watching[person], ofOutsider, marker), "in replay": eventsUntil(t, again, ofOutsider, marker),
				} {
					if got := held.reasons(); !slices.Equal(got, reasons) {
						t.Errorf("%s, %s reads the attempt as %q, want %q", when, person, got, reasons)
					}
					for _, by := range held.acceptedBy {
						if named := by.ID == agent.session; named == (agent.unnamed && person == "dave") {
							t.Errorf("%s, %s reads that %s %s accepted the message, want the agent named: %t", when, person, by.Kind, by.ID, !named)
						}
					}
					if len(held.acceptedBy) == 0 && !agent.byDaemon {
						t.Errorf("%s, %s does not read that the message was accepted", when, person)
					}
					if person == "dave" {
						requireNoneOf(t, "an event "+when, held.all, privateTestProject, answers[ofOutsider], answers[copied])
					}
				}
			}
		})
	}
}

// TestASendingAgentTakesAFailureThatItsReceiverReportedOnce: the failure is two events where the sender may not read its
// words. Neither wakes a session, the sender reads one of them, and one try again makes one attempt.
func TestASendingAgentTakesAFailureThatItsReceiverReportedOnce(t *testing.T) {
	t.Parallel()
	rig := newUsedSessionRig(t, true)
	rig.makePrivate(t)
	const sender, receiver = "agent-that-sends", "agent-that-fails"
	rig.agent(t, sender, brokerTestProject)
	rig.listener.holdTo(sender, brokerTestProject)
	rig.agent(t, receiver, "")
	rig.personTold(t, receiver, privateTestProject)
	sending := rig.provenAsPerson(t, sender, "dave", brokerTestProject)
	message := createdID(t, sending.send(t, http.MethodPost, "/api/v1/agents/"+receiver+"/messages", map[string]any{"body": "Look at the run.", "delivery": "aside"}))
	rig.requireSent(t, message)
	failing := rig.proven(t, receiver, brokerTestPerson, privateTestProject)
	for range 2 {
		requireTaken(t, "report the error", sendAsReceiver(t, rig.privateProjectRig, failing.token, receiver, "", "v1", message, usedErrorCall), http.StatusOK)
	}

	rows, err := rig.database.Pool.Query(t.Context(), `select type, payload from events where type = 'message.delivery'
		and payload ->> 'message_id' = $1 and payload ->> 'state' = 'failed' order by id`, message)
	if err != nil {
		t.Fatal(err)
	}
	told, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (event model.Event, err error) {
		return event, row.Scan(&event.Type, &event.Payload)
	})
	if err != nil || len(told) != 2 {
		t.Fatalf("the failure is told by %d events (%v), want one for each circle of readers", len(told), err)
	}
	for _, event := range told {
		if !events.Quiet(event) {
			t.Errorf("the event %v wakes a session", event.Payload)
		}
	}
	read := sending.send(t, http.MethodGet, "/api/v1/messages/"+message, nil)
	requireTaken(t, "the sender reads its message", read, http.StatusOK)
	if attempts := attemptsIn(t, read); len(attempts) != 1 || attempts[0].State != model.DeliveryStateFailed || deref(attempts[0].Error) != store.WithheldReason {
		t.Errorf("the sender reads %s, want one failed attempt with the general text", read.Body)
	}
	seen := store.WithViewer(t.Context(), store.Viewer{Open: true, Person: "dave", Session: sender, HeldTo: brokerTestProject, Sees: []string{brokerTestProject, thirdTestProject}})
	var failures int
	if err := rig.served.deps.Store.Pool.QueryRow(seen, `select count(*) from events where type = 'message.delivery'
		and payload ->> 'message_id' = $1 and payload ->> 'state' = 'failed'`, message).Scan(&failures); err != nil || failures != 1 {
		t.Errorf("the sender's credential reads %d failures (%v), want one", failures, err)
	}
	requireTaken(t, "try again", sending.send(t, http.MethodPost, "/api/v1/messages/"+message+"/deliveries",
		map[string]any{"delivery": "aside", "actor": model.Actor{Kind: "session", ID: sender}}), http.StatusCreated)
	if attempts := countRows(t, rig.database, `select count(*) from message_deliveries where message_id = $1`, message); attempts != 2 {
		t.Errorf("the message has %d attempts after one try again, want 2", attempts)
	}
}

func (rig *usedSessionRig) mention(t *testing.T, comments, session string) string {
	t.Helper()
	id := createdID(t, dispatchRequest(t, rig.handler, http.MethodPost, comments, map[string]any{"body": "Look at the run."}, "dave"))
	rig.mentionIn(t, id, session)
	return id
}

func (rig *usedSessionRig) mentionIn(t *testing.T, id, session string) {
	t.Helper()
	seedExec(t, rig.database, "the comment's mention", `insert into comment_mentions (comment_id, target, delivery) values ($1, 'session:' || $2::text, 'aside')`, id, session)
	seedExec(t, rig.database, "the mention's delivery", `insert into comment_deliveries (comment_id, target, attempt, delivery, session_id, state)
		values ($1, 'session:' || $2::text, 1, 'aside', $2, 'sent')`, id, session)
}

func (rig *usedSessionRig) requireMention(t *testing.T, comments, person, comment, state, reason, reply string) {
	t.Helper()
	response := dispatchRequest(t, rig.handler, http.MethodGet, comments, nil, person)
	requireTaken(t, person+" reads the comments", response, http.StatusOK)
	listed := decodeBody[[]model.Comment](t, response)
	at := slices.IndexFunc(listed, func(held model.Comment) bool { return held.ID == comment })
	if at < 0 || len(listed[at].Deliveries) != 1 {
		t.Fatalf("%s reads %s, want one attempt of %s", person, response.Body, comment)
	}
	attempt := listed[at].Deliveries[0]
	if attempt.State != state || deref(attempt.Error) != reason || deref(attempt.ReplyID) != reply {
		t.Errorf("%s reads the attempt %s %q with the answer %q, want %s %q %q", person, attempt.State, deref(attempt.Error), deref(attempt.ReplyID), state, reason, reply)
	}
}

// readsAs gives the context in which a statement reads what the row rules let the person read.
func readsAs(t *testing.T, person string) context.Context {
	viewer := store.Viewer{Open: true, Person: person, Sees: []string{brokerTestProject, thirdTestProject}}
	if strings.Contains(whoSeesPrivate, person) {
		viewer.Sees = append(viewer.Sees, privateTestProject)
	}
	return store.WithViewer(t.Context(), viewer)
}

// tablesThatTell names each table in which the person reads a row that holds one of the texts.
func (rig *usedSessionRig) tablesThatTell(t *testing.T, person string, texts ...string) []string {
	t.Helper()
	ctx, pool := readsAs(t, person), rig.served.deps.Store.Pool
	rows, err := pool.Query(ctx, `select relname::text from pg_class where relnamespace = 'public'::regnamespace
		and relkind in ('r', 'p') and not relispartition and has_table_privilege(oid, 'select') order by relname`)
	if err != nil {
		t.Fatalf("list the tables that %s reads: %v", person, err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the tables that %s reads: %v", person, err)
	}
	return slices.DeleteFunc(tables, func(table string) bool {
		var tells bool
		if err := pool.QueryRow(ctx, `select exists (select from `+pgx.Identifier{table}.Sanitize()+` held, unnest($1::text[]) told(words)
			where position(told.words in to_jsonb(held)::text) > 0)`, texts).Scan(&tells); err != nil {
			t.Fatalf("%s reads %s: %v", person, table, err)
		}
		return !tells
	})
}

// requireMentionOnFile reads the stored attempt under the row rules, because no route lists the comments of a file that
// belongs to a conversation.
func (rig *usedSessionRig) requireMentionOnFile(t *testing.T, comment, person, state, reason, reply string) {
	t.Helper()
	var role, heldState, heldReason, heldReply string
	if err := rig.served.deps.Store.Pool.QueryRow(readsAs(t, person), `select current_user::text, state, coalesce(error, ''), coalesce(reply_id, '')
		from (select `+inboxsql.CommentDeliveryColumns+` from comment_deliveries where comment_id = $1) attempt`, comment).Scan(&role, &heldState, &heldReason, &heldReply); err != nil {
		t.Fatalf("%s reads the attempt: %v", person, err)
	}
	if role != store.RequestRole || heldState != state || heldReason != reason || heldReply != reply {
		t.Errorf("%s reads the attempt %s %q with the answer %q as %s, want %s %q %q", person, heldState, heldReason, heldReply, role, state, reason, reply)
	}
}

func (c usedCredential) answerMention(t *testing.T, comment string, body map[string]any) *httptest.ResponseRecorder {
	t.Helper()
	body["attempt"], body["actor"] = 1, model.Actor{Kind: "session", ID: c.session}
	return c.send(t, http.MethodPost, "/api/v1/comments/"+comment+"/reply", body)
}

// TestAnErrorThatAnAgentReportsOnAMentionStaysWithWhoMayReadIt: on an issue the words take the project of the credential that
// reports them, and on a file of a conversation each project that the agent used.
func TestAnErrorThatAnAgentReportsOnAMentionStaysWithWhoMayReadIt(t *testing.T) {
	t.Parallel()
	rig := newUsedSessionRig(t, true)
	const holder, user = "agent-held-to-the-private-project", "agent-that-used-the-private-project"
	rig.agent(t, holder, "")
	rig.agent(t, user, "")
	held := rig.proven(t, holder, brokerTestPerson, privateTestProject)
	onIssue := "/api/v1/issues/" + rig.issue(t, brokerTestProject, "A public issue", nil) + "/comments"
	report := func(t *testing.T, c usedCredential, comment string) {
		t.Helper()
		requireTaken(t, "report an error on a mention", c.answerMention(t, comment, map[string]any{"error": usedError}), http.StatusOK)
	}
	readBy := func(t *testing.T, comments, comment string, words map[string]string, order ...string) {
		t.Helper()
		for _, person := range order {
			rig.requireMention(t, comments, person, comment, model.DeliveryStateFailed, words[person], "")
		}
	}
	apart := map[string]string{"dave": store.WithheldReason, "carol": usedError}
	alike := map[string]string{"dave": usedError, "carol": usedError}

	whilePublic := rig.mention(t, onIssue, holder)
	report(t, held, whilePublic)
	readBy(t, onIssue, whilePublic, alike, "dave", "carol")
	rig.makePrivate(t)
	readBy(t, onIssue, whilePublic, apart, "dave", "carol", "dave")
	afterwards := rig.mention(t, onIssue, holder)
	report(t, held, afterwards)
	readBy(t, onIssue, afterwards, apart, "carol", "dave", "carol")

	rig.personTold(t, user, privateTestProject)
	outside := rig.proven(t, user, "dave", brokerTestProject)
	byIssue := rig.mention(t, onIssue, user)
	report(t, outside, byIssue)
	readBy(t, onIssue, byIssue, alike, "dave", "carol")

	file, _ := uploadToConversation(t, rig.privateProjectRig, "v1", listeningSession, "dave", "run.txt", "The run.")
	byFile := insertedID(t, rig.database, `insert into comments (artifact_id, author, body) values ($1, '{"kind":"user","id":"dave"}', 'Look at the run.')`, file)
	rig.mentionIn(t, byFile, user)
	ofNone := rig.proven(t, user, "dave")
	const errorOnFile = usedError + " Its file is empty."
	requireTaken(t, "report an error on a mention in a file", ofNone.answerMention(t, byFile, map[string]any{"error": errorOnFile}), http.StatusOK)
	rig.requireMentionOnFile(t, byFile, "dave", model.DeliveryStateFailed, store.WithheldReason, "")
	rig.requireMentionOnFile(t, byFile, "carol", model.DeliveryStateFailed, errorOnFile, "")
	answered := ofNone.answerMention(t, byFile, map[string]any{"body": usedAnswer})
	answer := createdID(t, answered)
	if !strings.Contains(answered.Body.String(), answerUnheard) {
		t.Errorf("the agent does not hear that the author misses its answer: %s", answered.Body)
	}
	rig.requireMentionOnFile(t, byFile, "dave", model.DeliveryStateSent, "", "")
	rig.requireMentionOnFile(t, byFile, "carol", model.DeliveryStateSent, "", answer)
	var told []string
	rows, err := rig.database.Pool.Query(t.Context(), `select concat_ws(' ', payload ->> 'state', payload ->> 'error') from events
		where type = 'comment.delivery' and payload ->> 'comment_id' = $1 order by id`, byFile)
	if err == nil {
		told, err = pgx.CollectRows(rows, pgx.RowTo[string])
	}
	if want := []string{"failed " + store.WithheldReason, "failed " + errorOnFile, "sent"}; err != nil || !slices.Equal(told, want) {
		t.Errorf("the events tell %q (%v), want %q", told, err, want)
	}
	if tables := rig.tablesThatTell(t, "dave", errorOnFile, usedAnswer); len(tables) != 0 {
		t.Errorf("dave reads the words of the agent in %q", tables)
	}
	if tables := rig.tablesThatTell(t, "carol", errorOnFile, usedAnswer); !slices.Contains(tables, "comments") || !slices.Contains(tables, "events") {
		t.Errorf("carol reads the words of the agent in %q, want the comments and the events among them", tables)
	}
}
