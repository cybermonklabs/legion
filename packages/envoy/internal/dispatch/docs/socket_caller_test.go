package docs

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// handedCallerServer serves service's document sockets as the api package mounts them: every
// request reaches ServeHTTP carrying caller (WithSocketCaller), the caller the api package decided
// for it, until the test ends.
func handedCallerServer(t *testing.T, service *Service, caller SocketCaller) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		service.ServeHTTP(w, r.WithContext(WithSocketCaller(r.Context(), caller)))
	}))
	testcleanup.Add(t, server.Close)
	return server
}

// tokenSession is the actor the api package hands for a broker-issued token that names a person:
// the session the token names, with the owner, Proven and Act an API write with the same token
// records (bearerSessionActor in internal/dispatch/api).
func tokenSession() model.Actor {
	return tokenSessionOf("session-0123456789abcdef")
}

// tokenSessionOf is tokenSession for the session named session: a row opens its sockets as
// sessions no other row names, so each row's negative control can be limited to its own fixture.
func tokenSessionOf(session string) model.Actor {
	return model.Actor{
		Kind:   "session",
		ID:     session,
		Owner:  new("alice@example.com"),
		Proven: true,
		Act:    &model.ActorAct{Session: session, SessionProven: true, Scopes: []string{model.ScopePerson}},
	}
}

type countedLogins struct {
	identity.Identity
	lookups atomic.Int64
}

func (c *countedLogins) Login(r *http.Request) (string, error) {
	c.lookups.Add(1)
	return c.Identity.Login(r)
}

// A document socket the api package hands a caller (WithSocketCaller) is that caller, on a request
// whose header names bob, a person the service's header identity would resolve, and the identity
// is asked nothing. A broker-issued token's session, with its owner, Proven and Act, is registered
// as that whole actor and opens read-only on an open issue's document, which a person may write:
// no caller but a person writes through a socket. A person handed as carol is registered as carol,
// not bob, and opens read-write on the same kind of document. With no caller handed, the header
// identity decides: carol's header registers carol, Proven, and a request naming nobody is
// refused with the docs package's own 401, as text/plain with nosniff, naming the process
// ProcessName reports.
//
// Controls: a resolveSocketCaller that asks the identity before it reads the handed caller registers bob
// rather than the handed caller and counts a lookup; one that asks and then takes the handed caller
// still counts a lookup. An authorize that admits every caller writable opens the session
// read-write and fails the first case; one that admits no handed caller writable fails the second.
// A fallback that stops asking the identity, or that writes its refusal as JSON, fails the last.
func TestADocumentSocketTakesTheCallerItIsHanded(t *testing.T) {
	t.Parallel()
	newCountingService := func(t *testing.T) (*Service, string, *countedLogins) {
		t.Helper()
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "before")
		logins := &countedLogins{Identity: service.identity}
		service.identity = logins
		return service, artifactID, logins
	}

	for _, c := range []struct {
		name   string
		caller SocketCaller
		scope  string
	}{
		{name: "a session handed on an open issue's document", caller: SocketCaller{Actor: tokenSession()}, scope: "readonly"},
		{name: "a read-only person handed on an open issue's document", caller: SocketCaller{Actor: PersonCaller("carol").Actor, ReadOnly: true}, scope: "readonly"},
		{name: "a person handed on an open issue's document", caller: PersonCaller("carol"), scope: "read-write"},
	} {
		t.Run(c.name, func(t *testing.T) {
			service, artifactID, logins := newCountingService(t)
			server := handedCallerServer(t, service, c.caller)
			connectWithScope(t, server.URL, artifactID, "bob", c.scope, "before\n")
			if registered := service.ConnectedActors(artifactID); !reflect.DeepEqual(registered, []model.Actor{c.caller.Actor}) {
				t.Fatalf("the room registered %+v, want the handed caller %+v alone, not bob, whom the header names", registered, c.caller.Actor)
			}
			if lookups := logins.lookups.Load(); lookups != 0 {
				t.Fatalf("the document service asked its identity %d times for a socket handed its caller, want none", lookups)
			}
		})
	}

	t.Run("no caller handed", func(t *testing.T) {
		service, artifactID, logins := newCountingService(t)
		server := newTestServer(t, service)
		connectWithScope(t, server.URL, artifactID, "carol", "read-write", "before\n")
		carol := model.Actor{Kind: "user", ID: "carol", Proven: true}
		if registered := service.ConnectedActors(artifactID); !reflect.DeepEqual(registered, []model.Actor{carol}) {
			t.Fatalf("the room registered %+v, want carol %+v, whom the header names", registered, carol)
		}
		if lookups := logins.lookups.Load(); lookups != 1 {
			t.Fatalf("the document service asked its identity %d times for one socket handed no caller, want once", lookups)
		}

		connection, response, err := gws.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http")+"/ws/doc/"+artifactID, nil)
		if err == nil {
			_ = connection.Close()
			t.Fatal("a socket whose request names nobody was opened, want it refused")
		}
		if response == nil {
			t.Fatalf("a socket whose request names nobody got no answer: %v", err)
		}
		defer response.Body.Close()
		if response.StatusCode != http.StatusUnauthorized {
			t.Fatalf("a socket whose request names nobody was answered %d, want 401", response.StatusCode)
		}
		if kind, sniff := response.Header.Get("Content-Type"), response.Header.Get("X-Content-Type-Options"); kind != "text/plain; charset=utf-8" || sniff != "nosniff" {
			t.Fatalf("the 401 is Content-Type %q with X-Content-Type-Options %q, want the docs package's text/plain refusal with nosniff", kind, sniff)
		}
		if named := response.Header.Get(ProcessHeader); named != service.ProcessName() {
			t.Fatalf("the 401 names process %q, want %q, the name ProcessName reports", named, service.ProcessName())
		}
	})
}

// A socket whose caller is no person - the session of a broker-issued token, as the api package
// hands it - is read-only for its whole life, on a page the document service would admit writable
// (an open issue, a page every live process admits): its token message is answered readonly, and
// the edit it sends after that message is neither taken by the room nor stored. A person's caller
// still meets the document service's own conditions: on a closed issue's document its token
// message is answered readonly, and its edit is dropped too. A person's caller on an open issue's
// document is answered read-write, and its edit is stored.
//
// Controls: the read-only rule kept in authorize's own answer and left out of admission.writable,
// which the token message's answer reads (schemaAdmissions.writable), answers the session's token
// read-write and lets its edit in, and so does an authorize that reads no caller at all: either
// fails the first case. An authorize that let a person's caller stand for the whole answer,
// skipping the issue-open condition, fails the second. A rule that made every handed socket
// read-only fails the third.
func TestADocumentSocketsReadOnlyMarkOutlivesItsTokenMessage(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		caller SocketCaller
		closed bool
		scope  string
	}{
		{name: "a session on an open issue's document", caller: SocketCaller{Actor: tokenSessionOf("session-00000000000000a1")}, scope: "readonly"},
		{name: "a read-only person on an open issue's document", caller: SocketCaller{Actor: PersonCaller("carol").Actor, ReadOnly: true}, scope: "readonly"},
		{name: "a person on a closed issue's document", caller: PersonCaller("carol"), closed: true, scope: "readonly"},
		{name: "a person on an open issue's document", caller: PersonCaller("carol"), scope: "read-write"},
	} {
		t.Run(c.name, func(t *testing.T) {
			service, artifactID := newTestService(t)
			service.settle = time.Hour
			seedServiceText(t, service, artifactID, "before")
			if c.closed {
				writeIssueClosed(t, service.store, "DOC-1", true)
			}
			server := handedCallerServer(t, service, c.caller)
			peer := connectWithScope(t, server.URL, artifactID, "bob", c.scope, "before\n")
			if c.scope == "readonly" {
				requireKeystrokeDropped(t, service, peer, artifactID, storedHead(t, service.store, artifactID))
				return
			}
			typeOver(t, peer, "before", "typed by the person")
			waitForPersistedProofText(t, service.store, artifactID, "typed by the person\n")
		})
	}
}

// actorsByKey is actors by their key (actorKey), so two lists compare whatever their order.
func actorsByKey(actors []model.Actor) map[string]model.Actor {
	keyed := make(map[string]model.Actor, len(actors))
	for _, actor := range actors {
		keyed[actorKey(actor)] = actor
	}
	return keyed
}

// sessionBesidePerson opens two sockets on artifactID's room, whose document reads text: first
// session's, as the api package hands a broker-issued token's session, which the room answers
// readonly, then carol's, as the api package hands a person's sign-in, which the room answers
// read-write. It returns carol's socket, the one that may write.
func sessionBesidePerson(t *testing.T, service *Service, artifactID string, session model.Actor, text string) *docstest.Peer {
	t.Helper()
	connectWithScope(t, handedCallerServer(t, service, SocketCaller{Actor: session}).URL, artifactID, session.ID, "readonly", text)
	return connectWithScope(t, handedCallerServer(t, service, PersonCaller("carol")).URL, artifactID, "carol", "read-write", text)
}

// editNoticeNames is the editors and the last editor artifactID's edit notice holds, each as its
// JSON, the last editor "" for a held notice, which names none. It fails t where the document has
// no notice.
func editNoticeNames(t *testing.T, database *store.Store, artifactID string) (editors, last string) {
	t.Helper()
	if err := database.Pool.QueryRow(context.Background(), `
		select editors::text, coalesce(last_editor::text, '') from document_edit_notices where artifact_id = $1
	`, artifactID).Scan(&editors, &last); err != nil {
		t.Fatalf("read the document's edit notice: %v", err)
	}
	return editors, last
}

// A connection the api package hands as a broker-issued token's session is read-only, and each
// reader of the room's connections (state.connected) reads it as that session, through what that
// reader does. In each case the session's socket is open read-only beside carol's, a person's
// writable socket, and nothing is written through the session's:
//
//   - connectedActors names it, so a lost write names it among the document's participants
//     (lostWriteParticipants);
//   - connectedMarkAuthors counts people alone, so an unrecorded mark naming the session, in
//     either spelling, ages and is swept a TTL after it was first seen though the session is
//     connected throughout.
//
// It is credited with no edit: TestAReadOnlyConnectionIsNoEditsAuthor holds that.
//
// Controls: a session registered as anyone else, or not registered, fails the participants. A
// reader that counted a session as a person fails on what it then does: the sweep keeps the marks
// as an open composer's.
func TestATokenConnectionIsReadAsTheSessionItIs(t *testing.T) {
	t.Parallel()
	session := tokenSession()
	carol := PersonCaller("carol").Actor
	both := actorsByKey([]model.Actor{carol, session})

	t.Run("named among a lost write's participants", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, lostEditDocument)
		sessionBesidePerson(t, service, artifactID, session, lostEditDocument)
		edit := startEditInFlight(t, service, artifactID, model.EditOp{
			Op: "replace", Find: "Alpha paragraph.", With: "Alpha paragraph edited.",
		})
		// The concurrent change goes into the room as the package's other lost-write rows put it
		// there (editInFlight.browserWrites): what this case reads is whom the refusal names, and
		// those are the connections the room registered, the session's socket and carol's.
		edit.browserWrites(t, withoutTopLevelBlock("Alpha paragraph."))
		_, err := service.SnapshotVersion(edit.ctx, artifactID, lostEditAgent)
		var lost *ErrEditLost
		if !errors.As(err, &lost) {
			t.Fatalf("snapshot after a concurrent change deleted the agent's paragraph = %v, want the agent's edit refused as lost", err)
		}
		if !reflect.DeepEqual(actorsByKey(lost.Participants), both) {
			t.Fatalf("the lost write names the participants %+v, want the connected carol %+v and session %+v", lost.Participants, carol, session)
		}
		if !strings.Contains(lost.Error(), ActorRef(session)) {
			t.Fatalf("the refusal %q does not name the session %s", lost.Error(), ActorRef(session))
		}
		edit.ledger.Discard()
		if err := edit.tx.Rollback(context.Background()); err != nil {
			t.Fatalf("roll back the refused edit: %v", err)
		}
	})

	t.Run("left out of the authors whose marks the sweep keeps", func(t *testing.T) {
		service, artifactID, age := newUnrecordedMarkService(t)
		seedServiceText(t, service, artifactID, "The quick brown fox")
		sessionBesidePerson(t, service, artifactID, session, "The quick brown fox\n")
		browserMarkWithAttrs(t, service, artifactID, "proofComment", "quick", testRecordMarkAttrs("bare", session.ID))
		browserMarkWithAttrs(t, service, artifactID, "proofComment", "brown", testRecordMarkAttrs("reference", ActorRef(session)))
		settleCurrentGeneration(t, service, artifactID)
		age(markSweepTTL)
		settleCurrentGeneration(t, service, artifactID)
		for _, id := range []string{"bare", "reference"} {
			if markIsInTheDocument(t, service, artifactID, id) {
				t.Errorf("the unrecorded mark %s naming the connected session outlived its TTL: the sweep kept it as an open composer's", id)
			}
		}
	})
}

// readOnlyBesideAsk is the document a read-only connection's row edits beside: carol replaces the
// first paragraph and types an ask block, both in one edit.
const readOnlyBesideAsk = "First, by carol.\n\n:::ask{#carol-ask urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n:::\n\nSecond.\n"

// A connection admitted read-only cannot send the room an update, so it is never an edit's author:
// the person who types beside it is the edit's sole sender. In both cases carol's writable
// connection replaces a paragraph and types an ask block while a read-only connection is open in
// the same room, and the edit owes carol alone, names carol as its latest edit source, and records
// carol as the ask block's author. In the first case the read-only connection is a broker-issued
// token's session, both sockets real: the version the settlement writes lists carol alone, its edit
// notice names carol as its last editor and the session nowhere, and the settled ask is carol's.
// In the second it is a person's browser admitted read-only (a closed issue, or a page the fleet
// does not admit), registered as authorize registers it, beside carol's.
//
// Control: a credit that counted every connected connection rather than the writable ones
// (connectedCreditLocked and soleWriter reading state.connected) fails both cases: the edit owes
// the read-only connection too, names no latest edit source, and records the ask block as
// SettlementActor's; in the first case the notice is then held, naming no last editor.
func TestAReadOnlyConnectionIsNoEditsAuthor(t *testing.T) {
	t.Parallel()
	carol := PersonCaller("carol").Actor
	alone := actorsByKey([]model.Actor{carol})
	requireCarolSoleSender := func(t *testing.T, service *Service, artifactID string) {
		t.Helper()
		if owed := pendingAuthors(t, service, artifactID); !reflect.DeepEqual(actorsByKey(owed), alone) {
			t.Fatalf("the document owes %+v, want carol %+v alone: a read-only connection sends no edit", owed, carol)
		}
		_, latest, err := readOwedSettlement(context.Background(), service.store.Pool, artifactID)
		if err != nil {
			t.Fatalf("read the document's latest edit source: %v", err)
		}
		if latest == nil || actorKey(*latest) != actorKey(carol) {
			t.Fatalf("the document's latest edit source is %+v, want carol %+v, the edit's sole sender", latest, carol)
		}
		if author := recordedAskAuthors(t, service.store, artifactID)["carol-ask"]; actorKey(author) != actorKey(carol) {
			t.Fatalf("the ask block carol typed is recorded as %+v's, want carol's", author)
		}
	}

	t.Run("beside a broker-issued token's session", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		settleCurrentGeneration(t, service, artifactID)
		if rows := editNoticeRows(t, service.store, artifactID, false); rows != 0 {
			t.Fatalf("the seed left %d edit notice rows, want none before carol edits", rows)
		}
		session := tokenSessionOf("session-00000000000000c1")
		before := latestVersionNumber(t, service, artifactID)
		person := sessionBesidePerson(t, service, artifactID, session, "First.\n\nSecond.\n")
		editAsBrowser(t, service, artifactID, person, readOnlyBesideAsk)
		waitForLandedAppends(t, service, artifactID)
		requireCarolSoleSender(t, service, artifactID)

		settleCurrentGeneration(t, service, artifactID)
		if latest := latestVersionNumber(t, service, artifactID); latest != before+1 {
			t.Fatalf("the settlement wrote version %d, want %d", latest, before+1)
		}
		if authors := latestVersionAuthors(t, service, artifactID); !reflect.DeepEqual(actorsByKey(authors), alone) {
			t.Fatalf("the settled version lists %+v, want carol %+v alone", authors, carol)
		}
		editors, last := editNoticeNames(t, service.store, artifactID)
		if !strings.Contains(editors, `"carol"`) || !strings.Contains(last, `"carol"`) {
			t.Fatalf("the settled version's edit notice lists the editors %s and the last editor %q, want carol as both", editors, last)
		}
		if strings.Contains(editors, session.ID) || strings.Contains(last, session.ID) {
			t.Fatalf("the edit notice names the session %s (editors %s, last editor %q): a notice tells of a person's edit", session.ID, editors, last)
		}
		if author := blockAskAuthor(t, service, artifactID, "carol-ask"); actorKey(author) != actorKey(carol) {
			t.Fatalf("the settlement made carol's ask with author %+v, want carol", author)
		}
	})

	t.Run("beside a person's browser admitted read-only", func(t *testing.T) {
		service, artifactID := newTestService(t)
		service.settle = time.Hour
		seedServiceText(t, service, artifactID, "First.\n\nSecond.\n")
		settleCurrentGeneration(t, service, artifactID)
		if err := service.warmLiveDocument(context.Background(), artifactID); err != nil {
			t.Fatalf("warm the room: %v", err)
		}
		service.addReadOnlyConnection(artifactID, 9, model.Actor{Kind: "user", ID: "dave-reads-only", Proven: true})
		editAsConnectedPeer(t, service, artifactID, 1, carol, appendBlocks(t, ":::ask{#carol-ask urgency=\"med\" multiple=\"false\"}\nWhich region goes first?\n:::\n"))
		waitForLandedAppends(t, service, artifactID)
		requireCarolSoleSender(t, service, artifactID)
	})
}
