package api

import (
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	subscriberOutsider = "carol@example.com"
	subscriberLimited  = "bob@example.com"
	// subscriberElsewhere is a full member who sees one private project, CELLAR, and not VAULT.
	subscriberElsewhere = "erin@example.com"

	vaultFollower     = "follower-placed-in-VAULT"
	vaultWideFollower = "wide-follower-placed-in-VAULT"
	openFollower      = "follower-placed-in-OPEN"
	openWideFollower  = "wide-follower-placed-in-OPEN"
	retitledFollower  = "follower-titled-elsewhere"
	untitledFollower  = "follower-with-no-stored-title"
	missingFollower   = "follower-nobody-knows"
	cellarFollower    = "follower-placed-in-CELLAR"

	subscriberWideTopic = "notifications.dispatch.>"
)

type followerSeed struct {
	row     subscriber
	project string
	// titledIn is the project of the credential that stored the title, and empty where none is stored.
	titledIn string
	wide     bool
}

// Only what belongs to VAULT holds the word, so an answer that a hidden session reached holds it too.
var followerSeeds = []followerSeed{
	{
		row:     subscriber{SessionID: vaultFollower, Title: "Works in VAULT", Live: true, State: envoy.StateLive, LastSeen: 1800000000600},
		project: "VAULT", titledIn: "VAULT",
	},
	{
		row:     subscriber{SessionID: vaultWideFollower, Title: "Watches from VAULT", State: envoy.StateUnresponsive, LastSeen: 1800000000500},
		project: "VAULT", titledIn: "VAULT", wide: true,
	},
	{
		row:     subscriber{SessionID: openFollower, Title: "Works in OPEN", Live: true, State: envoy.StateLive, LastSeen: 1800000000400},
		project: "OPEN", titledIn: "OPEN",
	},
	{
		row:     subscriber{SessionID: openWideFollower, Title: "Watches from OPEN", State: envoy.StateUnresponsive, LastSeen: 1800000000300},
		project: "OPEN", titledIn: "OPEN", wide: true,
	},
	{
		row:     subscriber{SessionID: retitledFollower, Title: "Renamed for VAULT", Live: true, State: envoy.StateLive, LastSeen: 1800000000200},
		project: "OPEN", titledIn: "VAULT",
	},
	{
		row:     subscriber{SessionID: untitledFollower, Title: "Named by the listener alone", Live: true, State: envoy.StateLive, LastSeen: 1800000000100},
		project: "OPEN",
	},
}

type followedOwner struct {
	path  string
	topic string
}

func (owner followedOwner) rows(project string, untitled ...string) []subscriber {
	var rows []subscriber
	for _, seed := range followerSeeds {
		if project != "" && seed.project != project {
			continue
		}
		row := seed.row
		row.Topics, row.Removable = []string{owner.topic}, true
		if seed.wide {
			row.Topics, row.Removable, row.Via = []string{subscriberWideTopic}, false, subscriberWideTopic
		}
		if slices.Contains(untitled, row.SessionID) {
			row.Title = ""
		}
		rows = append(rows, row)
	}
	return rows
}

type subscriberRig struct {
	*brokerTokenRig
	listener   *fakeListener
	statements *statementCounter
	issue      followedOwner
	document   followedOwner
	owners     []followedOwner
}

func newSubscriberRig(t *testing.T) *subscriberRig {
	t.Helper()
	var registered []map[string]any
	for _, seed := range followerSeeds {
		registered = append(registered, map[string]any{
			"session_id": seed.row.SessionID, "title": seed.row.Title, "state": seed.row.State, "last_seen": seed.row.LastSeen,
		})
	}
	listenerURL, listener := newFakeListener(t, nil, registered)
	rig := &subscriberRig{listener: listener, statements: &statementCounter{}}
	rig.brokerTokenRig = newBrokerTokenRigOn(t, testServerOptions{envoyURL: listenerURL, tracer: rig.statements})
	createPlainIssue(t, rig.handler, "VAULT")
	key := createPlainIssue(t, rig.handler, "OPEN")
	document := createProjectDocument(t, rig.handler, "OPEN", "Design notes", "# Design notes\n")
	issueTopic := issueSubscriberBases("OPEN", key)[1] + ".>"
	documentTopic := documentSubscriberBase(document.Project, document.Slug) + ".>"
	rig.issue = followedOwner{path: "/api/v1/issues/" + key + "/subscribers", topic: issueTopic}
	rig.document = followedOwner{path: "/api/v2/artifacts/" + document.ID + "/subscribers", topic: documentTopic}
	rig.owners = []followedOwner{
		rig.issue,
		{path: "/api/v2/issues/" + key + "/subscribers", topic: issueTopic},
		{path: "/api/v1/artifacts/" + document.ID + "/subscribers", topic: documentTopic},
		rig.document,
	}
	for _, seed := range followerSeeds {
		rig.place(t, seed.row.SessionID, seed.project)
		if seed.titledIn != "" {
			seedExec(t, rig.database, "the title that a credential of "+seed.titledIn+" stored for "+seed.row.SessionID, `
				insert into session_titles (session_id, title, titled_at, writer_actor)
				values ($1, $2, now(), jsonb_build_object('kind', 'session', 'id', $1::text, 'project', $3::text))
			`, seed.row.SessionID, seed.row.Title, seed.titledIn)
		}
	}
	seedMember(t, rig.database, rig.deps, subscriberOutsider, "full", "")
	rig.follow()
	return rig
}

func (rig *subscriberRig) place(t *testing.T, sessionID, project string) {
	t.Helper()
	settled, err := store.RecordSessionUse(t.Context(), rig.database.Pool, store.SessionUse{
		Session: sessionID, Person: "alice", Project: project, Projects: []string{project}, Broker: true,
	})
	if err != nil || !settled {
		t.Fatalf("place %s in %s: settled=%t error=%v", sessionID, project, settled, err)
	}
}

func (rig *subscriberRig) follow() {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	for _, seed := range followerSeeds {
		topics := []string{rig.issue.topic, rig.document.topic}
		if seed.wide {
			topics = []string{subscriberWideTopic}
		}
		rig.listener.interests[seed.row.SessionID] = topics
	}
}

func (rig *subscriberRig) unfollow(sessionIDs ...string) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	for _, sessionID := range sessionIDs {
		delete(rig.listener.interests, sessionID)
	}
}

func (rig *subscriberRig) restrict(t *testing.T) {
	t.Helper()
	makeMessageProjectPrivate(t, rig.deps)
	seedMember(t, rig.database, rig.deps, subscriberLimited, "restricted", "OPEN")
	seedExec(t, rig.database, "a second private project", `
		insert into projects (key, name, default_assignee, owner, visibility) values ('CELLAR', 'Cellar', 'alice', 'alice', 'private')
	`)
	seedMember(t, rig.database, rig.deps, subscriberElsewhere, "full", "CELLAR")
}

func (rig *subscriberRig) sightReads(since int) (sessions, titles int) {
	rig.statements.mu.Lock()
	defer rig.statements.mu.Unlock()
	for _, statement := range rig.statements.sent[since:] {
		if strings.Contains(statement.sql, access.RosterSessionsSQL) {
			sessions++
		}
		if strings.Contains(statement.sql, "session_title_readable") {
			titles++
		}
	}
	return sessions, titles
}

type subscriberCaller struct {
	name string
	send func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder
}

func (rig *subscriberRig) cookie(login string) subscriberCaller {
	return subscriberCaller{name: login, send: func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return dispatchRequest(t, rig.handler, method, target, body, login)
	}}
}

func (rig *subscriberRig) bearer(name, token string) subscriberCaller {
	return subscriberCaller{name: name, send: func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return agentRequest(t, rig.handler, method, target, body, token)
	}}
}

func (rig *subscriberRig) sessionToken(t *testing.T) subscriberCaller {
	t.Helper()
	const token = "a token of brokerTestSession that lists OPEN alone"
	caller := newBrokerCaller(t)
	answer := liveNamedToken(caller.jkt)
	answer.Person, answer.Projects = subscriberOutsider, []string{"OPEN"}
	rig.broker.Says(token, answer)
	return subscriberCaller{name: "a session's token of OPEN", send: func(t *testing.T, method, target string, body any) *httptest.ResponseRecorder {
		t.Helper()
		return rig.serve(caller.presenting(t, method, target, token, body))
	}}
}

func subscribersIn(t *testing.T, target string, response *httptest.ResponseRecorder) []subscriber {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("GET %s: %d %s, want 200", target, response.Code, response.Body)
	}
	if !strings.HasPrefix(target, "/api/v2/") {
		return decodeBody[[]subscriber](t, response)
	}
	read := decodeBody[page[subscriber]](t, response)
	if read.Total != len(read.Items) {
		t.Errorf("GET %s counts %d subscribers and lists %d", target, read.Total, len(read.Items))
	}
	return read.Items
}

func TestASubscriberListHoldsOnlyTheSessionsAndTitlesItsReaderMaySee(t *testing.T) {
	t.Parallel()
	rig := newSubscriberRig(t)
	member, outsider := rig.cookie("alice"), rig.cookie(subscriberOutsider)
	sharedToken := rig.bearer("the shared token", "agent-token")
	check := func(t *testing.T, reader subscriberCaller, project string, reads int, untitled ...string) {
		t.Helper()
		for _, owner := range rig.owners {
			since := rig.statements.mark()
			response := reader.send(t, http.MethodGet, owner.path, nil)
			if got, want := subscribersIn(t, owner.path, response), owner.rows(project, untitled...); !reflect.DeepEqual(got, want) {
				t.Errorf("%s reads %s as %+v, want %+v", reader.name, owner.path, got, want)
			}
			if project != "" && strings.Contains(response.Body.String(), "VAULT") {
				t.Errorf("%s's read of %s tells of VAULT: %s", reader.name, owner.path, response.Body)
			}
			if sessions, titles := rig.sightReads(since); sessions != reads || titles != reads {
				t.Errorf("%s's read of %s sent %d statements for the sessions and %d for the titles they see, want %d of each",
					reader.name, owner.path, sessions, titles, reads)
			}
		}
	}

	for _, reader := range []subscriberCaller{member, outsider, sharedToken} {
		check(t, reader, "", 0)
	}

	rig.restrict(t)
	check(t, member, "", 1)
	for _, reader := range []subscriberCaller{
		outsider, sharedToken, rig.sessionToken(t), rig.cookie(subscriberElsewhere),
		rig.bearer("the outsider's personal token", personalTokenOwnedBy(t, rig.database, subscriberOutsider)),
	} {
		check(t, reader, "OPEN", 1, retitledFollower)
	}
	check(t, rig.cookie(subscriberLimited), "OPEN", 1, retitledFollower, untitledFollower)

	rig.place(t, cellarFollower, "CELLAR")
	rig.setListener(func(listener *fakeListener) {
		listener.interests[cellarFollower] = []string{rig.issue.topic, rig.document.topic}
	})
	for login, shown := range map[string]bool{"alice": true, subscriberElsewhere: true, subscriberOutsider: false, subscriberLimited: false} {
		for _, owner := range rig.owners {
			listed := subscribersIn(t, owner.path, rig.cookie(login).send(t, http.MethodGet, owner.path, nil))
			if got := slices.ContainsFunc(listed, func(row subscriber) bool { return row.SessionID == cellarFollower }); got != shown {
				t.Errorf("%s's read of %s shows the session of CELLAR: %t, want %t", login, owner.path, got, shown)
			}
		}
	}
}

func TestASubscriberListReadsAsIfTheHiddenSessionsFollowedNothing(t *testing.T) {
	t.Parallel()
	rig := newSubscriberRig(t)
	outsider, limited := rig.cookie(subscriberOutsider), rig.cookie(subscriberLimited)
	// The hidden sessions are the last that were seen, so a page that is cut before they leave loses visible ones.
	windows := map[string]int{"": 3, "?limit=2": 2, "?limit=2&offset=2": 1}
	read := func(reader subscriberCaller) map[string]*httptest.ResponseRecorder {
		t.Helper()
		answers := map[string]*httptest.ResponseRecorder{}
		for _, owner := range rig.owners {
			if !strings.HasPrefix(owner.path, "/api/v2/") {
				answers[owner.path] = reader.send(t, http.MethodGet, owner.path, nil)
				if rows := subscribersIn(t, owner.path, answers[owner.path]); len(rows) != 3 {
					t.Fatalf("%s reads %s as %+v, want three sessions of OPEN", reader.name, owner.path, rows)
				}
				continue
			}
			for window, items := range windows {
				path := owner.path + window
				answers[path] = reader.send(t, http.MethodGet, path, nil)
				if rows := decodeBody[page[subscriber]](t, answers[path]); len(rows.Items) != items || rows.Total != 3 {
					t.Fatalf("%s reads %s as %+v, want %d of the three sessions of OPEN", reader.name, path, rows, items)
				}
			}
		}
		return answers
	}
	rig.unfollow(vaultFollower, vaultWideFollower, retitledFollower)
	public := read(outsider)
	rig.restrict(t)
	withoutHidden := read(limited)

	rig.follow()
	rig.unfollow(retitledFollower)
	for _, row := range []struct {
		reader  subscriberCaller
		without map[string]*httptest.ResponseRecorder
	}{{outsider, public}, {rig.cookie(subscriberElsewhere), public}, {limited, withoutHidden}} {
		for path, response := range read(row.reader) {
			if differences := answerDifferences(response, row.without[path], strings.NewReplacer()); len(differences) != 0 {
				t.Errorf("%s's GET %s beside hidden sessions is not what it answers without them: %s", row.reader.name, path, strings.Join(differences, "; "))
			}
		}
	}
}

type subscriberRemover struct {
	subscriberCaller
	body func(sessionID string) any
}

func namingNoSession(string) any { return map[string]any{} }

func namingTheSession(sessionID string) any {
	return map[string]any{"actor": map[string]any{"kind": "session", "id": sessionID}}
}

func (remover subscriberRemover) remove(t *testing.T, owner followedOwner, sessionID string) *httptest.ResponseRecorder {
	t.Helper()
	return remover.send(t, http.MethodDelete, owner.path+"/"+sessionID, remover.body(sessionID))
}

type removalEffects struct {
	unsubscribed, requested, removed int
}

func (rig *subscriberRig) effects(t *testing.T) removalEffects {
	t.Helper()
	effects := removalEffects{unsubscribed: len(rig.listener.unsubscribeCalls())}
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where type = 'subscription.remove_requested'),
		       count(*) filter (where type = 'subscription.removed')
		from events`).Scan(&effects.requested, &effects.removed); err != nil {
		t.Fatalf("count the removals: %v", err)
	}
	return effects
}

func (rig *subscriberRig) requireAsMissing(t *testing.T, status int, code apicode.Code, removers ...subscriberRemover) {
	t.Helper()
	before := rig.effects(t)
	for _, owner := range rig.owners {
		for _, remover := range removers {
			missing := remover.remove(t, owner, missingFollower)
			if name, _ := refusalOf(t, missing); missing.Code != status || name != code.Name() {
				t.Fatalf("%s removes a session that follows nothing at %s: %d %s, want %d %s",
					remover.name, owner.path, missing.Code, missing.Body, status, code.Name())
			}
			for _, sessionID := range []string{vaultFollower, vaultWideFollower} {
				hidden := remover.remove(t, owner, sessionID)
				if differences := answerDifferences(hidden, missing, strings.NewReplacer(missingFollower, sessionID)); len(differences) != 0 {
					t.Errorf("%s tells the hidden %s from a session that follows nothing at %s: %s",
						remover.name, sessionID, owner.path, strings.Join(differences, "; "))
				}
			}
		}
	}
	if after := rig.effects(t); after != before {
		t.Errorf("the removals of hidden sessions left %+v, want %+v", after, before)
	}
}

func (rig *subscriberRig) setListener(change func(*fakeListener)) {
	rig.listener.mu.Lock()
	defer rig.listener.mu.Unlock()
	change(rig.listener)
}

func TestRemovingAHiddenSubscriberAnswersAsForASessionThatFollowsNothing(t *testing.T) {
	t.Parallel()
	rig := newSubscriberRig(t)
	rig.restrict(t)
	outsider := subscriberRemover{rig.cookie(subscriberOutsider), namingNoSession}
	limited := subscriberRemover{rig.cookie(subscriberLimited), namingNoSession}
	elsewhere := subscriberRemover{rig.cookie(subscriberElsewhere), namingNoSession}
	person := rig.bearer("the outsider's token with the person scope", personalTokenOwnedBy(t, rig.database, subscriberOutsider, model.ScopePerson))
	scopeless := rig.bearer("the outsider's token with no scope", personalTokenOwnedBy(t, rig.database, subscriberOutsider))

	t.Run("while it follows", func(t *testing.T) {
		rig.follow()
		rig.requireAsMissing(t, http.StatusNotFound, apicode.SubscriberNotFound,
			outsider, limited, elsewhere, subscriberRemover{person, namingNoSession})
	})
	t.Run("by a caller that names it as itself", func(t *testing.T) {
		rig.follow()
		rig.requireAsMissing(t, http.StatusNotFound, apicode.SubscriberNotFound,
			subscriberRemover{person, namingTheSession}, subscriberRemover{scopeless, namingTheSession},
			subscriberRemover{rig.bearer("the shared token", "agent-token"), namingTheSession})
	})
	t.Run("while the listener refuses the read", func(t *testing.T) {
		rig.follow()
		rig.setListener(func(listener *fakeListener) {
			listener.refuseInterest = func(w http.ResponseWriter) {
				WriteJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "the message bus did not answer"})
			}
		})
		defer rig.setListener(func(listener *fakeListener) { listener.refuseInterest = nil })
		for _, owner := range rig.owners {
			for _, remover := range []subscriberRemover{outsider, limited, elsewhere} {
				missing := remover.remove(t, owner, missingFollower)
				if name, _ := refusalOf(t, missing); missing.Code != http.StatusServiceUnavailable || name != apicode.EnvoyUnavailable.Name() {
					t.Fatalf("%s removes absent session at %s: %d %s, want 503 ENVOY_UNAVAILABLE", remover.name, owner.path, missing.Code, missing.Body)
				}
				for _, sessionID := range []string{vaultFollower, vaultWideFollower} {
					hidden := remover.remove(t, owner, sessionID)
					if hidden.Code != missing.Code || hidden.Body.String() != missing.Body.String() {
						t.Errorf("%s 503 differs for hidden %s vs missing at %s:\nhidden:  %d %s\nmissing: %d %s",
							remover.name, sessionID, owner.path, hidden.Code, hidden.Body, missing.Code, missing.Body)
					}
					for _, leaked := range []string{sessionID, missingFollower, "127.0.0.1", "/v1/interests/"} {
						if strings.Contains(hidden.Body.String(), leaked) {
							t.Errorf("%s 503 at %s leaked %q: %s", remover.name, owner.path, leaked, hidden.Body)
						}
					}
				}
			}
		}
	})
	t.Run("while a member's removal of it is pending", func(t *testing.T) {
		rig.follow()
		before := rig.effects(t)
		member := subscriberRemover{rig.cookie("alice"), namingNoSession}
		rig.setListener(func(listener *fakeListener) { listener.failUnsubscribe = true })
		for _, owner := range []followedOwner{rig.issue, rig.document} {
			requireTaken(t, "leave a removal pending at "+owner.path, member.remove(t, owner, vaultFollower), http.StatusBadGateway)
		}
		rig.setListener(func(listener *fakeListener) { listener.failUnsubscribe = false })
		rig.unfollow(vaultFollower)
		pending := removalEffects{unsubscribed: before.unsubscribed, requested: before.requested + 2, removed: before.removed}
		if got := rig.effects(t); got != pending {
			t.Fatalf("the pending removals left %+v, want %+v", got, pending)
		}
		rig.requireAsMissing(t, http.StatusNotFound, apicode.SubscriberNotFound, outsider, limited, elsewhere)
		for _, owner := range []followedOwner{rig.issue, rig.document} {
			requireTaken(t, "complete the removal at "+owner.path, member.remove(t, owner, vaultFollower), http.StatusNoContent)
		}
		completed := removalEffects{unsubscribed: before.unsubscribed, requested: before.requested + 2, removed: before.removed + 2}
		if got := rig.effects(t); got != completed {
			t.Errorf("a member's repeat left %+v, want %+v", got, completed)
		}
	})
}

func TestACallerStillRemovesASubscriberThatTheySee(t *testing.T) {
	t.Parallel()
	rig := newSubscriberRig(t)
	requireUnsubscribed := func(t *testing.T, remover subscriberRemover, owner followedOwner, sessionID string) {
		t.Helper()
		before := rig.effects(t)
		requireTaken(t, remover.name+" removes "+sessionID+" at "+owner.path, remover.remove(t, owner, sessionID), http.StatusNoContent)
		want := removalEffects{unsubscribed: before.unsubscribed + 1, requested: before.requested + 1, removed: before.removed + 1}
		if got := rig.effects(t); got != want {
			t.Fatalf("%s's removal of %s at %s left %+v, want %+v", remover.name, sessionID, owner.path, got, want)
		}
		calls := rig.listener.unsubscribeCalls()
		if last := calls[len(calls)-1]; last.sessionID != sessionID || !slices.Equal(last.topics, []string{owner.topic}) {
			t.Errorf("%s's removal of %s at %s sent the listener %+v, want its topic %s", remover.name, sessionID, owner.path, last, owner.topic)
		}
		rig.follow()
	}
	check := func(t *testing.T, remover subscriberRemover, exact, wide string) {
		t.Helper()
		for _, owner := range rig.owners {
			requireUnsubscribed(t, remover, owner, exact)
			before := rig.effects(t)
			refused := remover.remove(t, owner, wide)
			if code, _ := refusalOf(t, refused); refused.Code != http.StatusConflict || code != apicode.NotRemovable.Name() {
				t.Errorf("%s removes %s at %s: %d %s, want 409 %s", remover.name, wide, owner.path, refused.Code, refused.Body, apicode.NotRemovable.Name())
			}
			if after := rig.effects(t); after != before {
				t.Errorf("%s's refused removal of %s at %s left %+v, want %+v", remover.name, wide, owner.path, after, before)
			}
		}
	}
	member := subscriberRemover{rig.cookie("alice"), namingNoSession}
	outsider := subscriberRemover{rig.cookie(subscriberOutsider), namingNoSession}

	since := rig.statements.mark()
	check(t, outsider, vaultFollower, vaultWideFollower)
	if sessions, titles := rig.sightReads(since); sessions != 0 || titles != 0 {
		t.Errorf("removals with nothing private sent %d statements for the sessions and %d for the titles their caller sees, want none", sessions, titles)
	}

	rig.restrict(t)
	check(t, member, vaultFollower, vaultWideFollower)
	check(t, outsider, openFollower, openWideFollower)
	check(t, subscriberRemover{rig.cookie(subscriberLimited), namingNoSession}, openFollower, openWideFollower)
	check(t, subscriberRemover{rig.cookie(subscriberElsewhere), namingNoSession}, openFollower, openWideFollower)
	check(t, subscriberRemover{
		rig.bearer("the outsider's token with the person scope", personalTokenOwnedBy(t, rig.database, subscriberOutsider, model.ScopePerson)), namingNoSession,
	}, openFollower, openWideFollower)
	check(t, subscriberRemover{rig.bearer("the shared token naming a visible session", "agent-token"), namingTheSession}, openFollower, openWideFollower)
	check(t, subscriberRemover{
		rig.bearer("the outsider's scopeless token naming a visible session", personalTokenOwnedBy(t, rig.database, subscriberOutsider)), namingTheSession,
	}, openFollower, openWideFollower)

	rig.place(t, brokerTestSession, "VAULT")
	own := subscriberRemover{rig.sessionToken(t), namingNoSession}
	for _, owner := range rig.owners {
		rig.setListener(func(listener *fakeListener) {
			listener.interests[brokerTestSession] = []string{rig.issue.topic, rig.document.topic}
		})
		listed := subscribersIn(t, owner.path, own.send(t, http.MethodGet, owner.path, nil))
		if slices.ContainsFunc(listed, func(row subscriber) bool { return row.SessionID == brokerTestSession }) {
			t.Fatalf("%s lists the token's own session, so its removal shows no exemption: %+v", owner.path, listed)
		}
		requireUnsubscribed(t, own, owner, brokerTestSession)
	}
}

func TestSubscribersAreRefusedWhileWhatTheirCallerSeesIsUnreadable(t *testing.T) {
	t.Parallel()
	rig := newSubscriberRig(t)
	rig.restrict(t)
	outsider := subscriberRemover{rig.cookie(subscriberOutsider), namingNoSession}
	requireRefused := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		if response.Code != http.StatusInternalServerError || strings.Contains(response.Body.String(), "VAULT") {
			t.Errorf("%s: %d %s, want 500 that tells nothing of VAULT", what, response.Code, response.Body)
		}
	}
	requireListsRefused := func(what string) {
		t.Helper()
		for _, owner := range rig.owners {
			requireRefused("GET "+owner.path+" with "+what+" unreadable", outsider.send(t, http.MethodGet, owner.path, nil))
		}
	}

	seedExec(t, rig.database, "make the titles a reader sees unreadable",
		`alter function public.session_title_readable(text, jsonb) rename to session_title_unreadable`)
	requireListsRefused("the titles")

	seedExec(t, rig.database, "make the sessions a reader sees unreadable",
		`alter function public.session_clause_visible(text, jsonb, boolean) rename to session_clause_unreadable`)
	requireListsRefused("the sessions")
	before := rig.effects(t)
	for _, owner := range rig.owners {
		for _, sessionID := range []string{vaultFollower, openFollower, missingFollower} {
			requireRefused("DELETE "+owner.path+"/"+sessionID+" with the sessions unreadable", outsider.remove(t, owner, sessionID))
		}
	}
	if after := rig.effects(t); after != before {
		t.Errorf("the refused removals left %+v, want %+v", after, before)
	}
}
