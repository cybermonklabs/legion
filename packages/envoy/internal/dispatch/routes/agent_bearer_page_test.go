package routes

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/reearth/ygo/crdt"
	ygsync "github.com/reearth/ygo/sync"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docspeer"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/dpopreplay"
	"github.com/sjawhar/envoy/internal/dispatch/store/peoplestore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// An agent's browser presents a person's own agent token as `Authorization: Bearer` on every
// request to the page, its identity read and its document socket, and gets exactly the authority
// the API gives that token: the identity read names the token's owner, the document socket opens
// read-write for a token that writes and read-only for a read-only one, a page write passes the
// login check when the owner pressed it, a token without the person scope opens neither, a cookie
// beside the bearer decides nothing, a revoked token's sockets close at their next heartbeat, a
// broker token's spent proof is refused as everywhere else, a document of a project the owner
// cannot see is refused to the bearer as to the owner's cookie, and a socket of either closes at
// its next heartbeat once the owner loses the document's project. The people sign in as production
// signs them in, through the sign-in issuer's code flow, and the tokens are minted through the
// route a person mints one on.
func TestAnAgentBearerInThePage(t *testing.T) {
	t.Parallel()

	t.Run("Person bearer", func(t *testing.T) {
		t.Parallel()
		rig := newAgentBearerRig(t, nil)
		token := rig.mint(t, "the agent's page", "person")

		whoami := rig.serve(rig.bearerRequest(http.MethodGet, "/auth/whoami", token.Token, nil))
		if answer := whoamiOfBearer(t, whoami); answer.Kind != "user" || answer.Login != agentBearerOwner {
			t.Fatalf("whoami under the owner's bearer answered %+v, want the owner %s", answer, agentBearerOwner)
		}

		peer, scope := rig.openDocument(t, bearerHeader(token.Token))
		if scope != "read-write" {
			t.Fatalf("the document socket under a bearer that writes answered %q, want read-write", scope)
		}
		rig.roomState(t, peer)
		typeParagraph(t, peer, "Typed through the bearer's socket.")
		if room := rig.roomState(t, peer); !strings.Contains(room, "Typed through the bearer's socket.") {
			t.Fatalf("the room holds %q after the bearer's socket typed, want its paragraph: the socket answered read-write and wrote nothing", room)
		}

		// The Spec tab's read mark: a page write a person's token makes as its person, with no
		// session in its body.
		mark := rig.bearerRequest(http.MethodPut, "/api/v1/me/documents/"+rig.artifactID+"/read", token.Token, map[string]int{"version": 1})
		mark.Header.Set(contracts.DispatchLoginHeader, agentBearerOwner)
		written := rig.serve(mark)
		if written.Code != http.StatusOK {
			t.Fatalf("a page write naming the owner under the owner's bearer answered %d %s, want 200", written.Code, written.Body.String())
		}
		if version := rig.readMark(t); version == nil || *version != 1 {
			t.Fatalf("the owner's read mark is %v after the page write, want version 1 stored", version)
		}
		var lines []string
		for _, line := range routeLines(rig.logged, "/api/v1/me/documents/{id}/read") {
			if strings.Contains(line, "method=PUT ") {
				lines = append(lines, line)
			}
		}
		if len(lines) != 1 || !strings.Contains(lines[0], "caller_kind=token ") || !strings.Contains(lines[0], "caller="+agentBearerOwner+" ") {
			t.Fatalf("the page write's access-log lines are %q, want one naming the bearer: caller_kind=token caller=%s", lines, agentBearerOwner)
		}

		for what, header := range map[string]http.Header{
			"whoami":                        whoami.Header(),
			"the page write":                written.Header(),
			"the document socket's upgrade": peer.UpgradeHeader,
		} {
			if cookies := header.Values("Set-Cookie"); len(cookies) != 0 {
				t.Errorf("%s under the bearer set the cookies %q, want none", what, cookies)
			}
		}
	})

	t.Run("Read-only bearer", func(t *testing.T) {
		t.Parallel()
		rig := newAgentBearerRig(t, nil)
		token := rig.mint(t, "the agent's reading page", "read", "person")

		peer, scope := rig.openDocument(t, bearerHeader(token.Token))
		rig.roomState(t, peer)
		typeParagraph(t, peer, "Typed through a read-only socket.")
		if room := rig.roomState(t, peer); strings.Contains(room, "Typed through a read-only socket.") {
			t.Fatalf("the room holds %q: the read-only bearer's update is not stored, want it dropped (the socket answered %q)", room, scope)
		}
		if text := rig.documentText(t); strings.Contains(text, "Typed through a read-only socket.") {
			t.Fatalf("the document reads %q: the read-only bearer's update is not stored, want it dropped", text)
		}
		if scope != "readonly" {
			t.Fatalf("the document socket under a read-only bearer answered %q, want readonly", scope)
		}

		edit := rig.bearerRequest(http.MethodPost, "/api/v1/artifacts/"+rig.artifactID+"/edits", token.Token,
			map[string]any{"ops": []map[string]string{{"op": "replace", "find": "The spec.", "with": "Written under a read-only token."}}})
		edit.Header.Set(contracts.DispatchLoginHeader, agentBearerOwner)
		if refused := rig.serve(edit); refused.Code != http.StatusForbidden || refusalCode(refused) != contracts.DispatchReadOnlyToken {
			t.Fatalf("a text write under a read-only bearer answered %d %s, want 403 %s", refused.Code, refused.Body.String(), contracts.DispatchReadOnlyToken)
		}
		if text := rig.documentText(t); strings.Contains(text, "Written under a read-only token.") {
			t.Fatalf("the document reads %q after a refused text write", text)
		}
	})

	t.Run("Bearer without person", func(t *testing.T) {
		t.Parallel()
		rig := newAgentBearerRig(t, nil)
		token := rig.mint(t, "a token that sets P0 alone", "p0")

		if whoami := rig.serve(rig.bearerRequest(http.MethodGet, "/auth/whoami", token.Token, nil)); whoami.Code != http.StatusUnauthorized {
			t.Fatalf("whoami under a bearer without the person scope answered %d %s, want 401", whoami.Code, whoami.Body.String())
		}
		if status, body := rig.refusedUpgrade(t, bearerHeader(token.Token)); status != http.StatusUnauthorized {
			t.Fatalf("the document socket under a bearer without the person scope answered %d %s, want its upgrade refused 401", status, body)
		}
	})

	t.Run("Another login", func(t *testing.T) {
		t.Parallel()
		rig := newAgentBearerRig(t, nil)
		token := rig.mint(t, "the agent's page", "person")

		mark := rig.bearerRequest(http.MethodPut, "/api/v1/me/documents/"+rig.artifactID+"/read", token.Token, map[string]int{"version": 1})
		mark.Header.Set(contracts.DispatchLoginHeader, agentBearerOther)
		if refused := rig.serve(mark); refused.Code != http.StatusConflict || refusalCode(refused) != contracts.DispatchLoginChanged {
			t.Fatalf("a page write naming another login under the owner's bearer answered %d %s, want 409 %s", refused.Code, refused.Body.String(), contracts.DispatchLoginChanged)
		}
		if version := rig.readMark(t); version != nil {
			t.Fatalf("the owner's read mark is version %d after a write another login pressed, want none", *version)
		}
	})

	t.Run("Cookie and bearer", func(t *testing.T) {
		t.Parallel()
		rig := newAgentBearerRig(t, nil)
		token := rig.mint(t, "the agent's reading page", "read", "person")

		request := rig.bearerRequest(http.MethodGet, "/auth/whoami", token.Token, nil)
		request.AddCookie(rig.other)
		if response := rig.serve(request); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"login":"`+agentBearerOwner+`"`) {
			t.Errorf("whoami under %s's cookie and %s's bearer answered %d %s, want the bearer's owner: the bearer decides", agentBearerOther, agentBearerOwner, response.Code, response.Body.String())
		}
		header := bearerHeader(token.Token)
		header.Set("Cookie", rig.other.Name+"="+rig.other.Value)
		if _, scope := rig.openDocument(t, header); scope != "readonly" {
			t.Fatalf("the document socket under %s's cookie and %s's read-only bearer answered %q, want readonly: the bearer decides", agentBearerOther, agentBearerOwner, scope)
		}
	})

	t.Run("Revoke", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		rig := newAgentBearerRig(t, fake)
		token := rig.mint(t, "the agent's page", "person")

		peer, scope := rig.openDocument(t, bearerHeader(token.Token))
		if scope != "read-write" {
			t.Fatalf("the document socket under the bearer answered %q, want read-write", scope)
		}
		live := openBearerLiveSocket(t, rig.server.URL, token.Token)

		// The server arms a socket's next heartbeat before it resolves the bearer again, and takes
		// that heartbeat only once the check before it has returned, so the third heartbeat armed
		// for both sockets proves each found the bearer at the first.
		first := opened.Add(agentBearerHeartbeat)
		awaitBothArmed(t, fake, first)
		fake.Set(first)
		awaitBothArmed(t, fake, first.Add(agentBearerHeartbeat))
		fake.Set(first.Add(agentBearerHeartbeat))
		next := first.Add(2 * agentBearerHeartbeat)
		awaitBothArmed(t, fake, next)
		select {
		case <-peer.Ended:
			t.Fatal("the document socket closed while its bearer resolved")
		case <-live.ended:
			t.Fatalf("the live socket closed (%v) while its bearer resolved", live.err)
		default:
		}

		if revoked := rig.cookieRequest(t, http.MethodDelete, "/api/v1/me/agent-tokens/"+token.ID, nil); revoked.Code >= http.StatusMultipleChoices {
			t.Fatalf("revoke the bearer: %d %s", revoked.Code, revoked.Body.String())
		}
		closeByTheNextHeartbeat(t, fake, next, peer.Ended, live.ended)
		if !gws.IsCloseError(live.err, gws.ClosePolicyViolation) {
			t.Fatalf("the live socket of a revoked bearer ended with %v, want 1008", live.err)
		}
		if whoami := rig.serve(rig.bearerRequest(http.MethodGet, "/auth/whoami", token.Token, nil)); whoami.Code != http.StatusUnauthorized {
			t.Fatalf("whoami under a revoked bearer answered %d %s, want 401", whoami.Code, whoami.Body.String())
		}
		withCookie := rig.bearerRequest(http.MethodGet, "/auth/whoami", token.Token, nil)
		withCookie.AddCookie(rig.owner)
		if whoami := rig.serve(withCookie); whoami.Code != http.StatusUnauthorized {
			t.Fatalf("whoami under a revoked bearer beside the owner's valid cookie answered %d %s, want 401: the bearer decides, and the cookie's person is never answered", whoami.Code, whoami.Body.String())
		}
		if read := rig.serve(rig.bearerRequest(http.MethodGet, "/api/v1/artifacts/"+rig.artifactID+"/text", token.Token, nil)); read.Code != http.StatusUnauthorized {
			t.Fatalf("a read under a revoked bearer answered %d %s, want 401", read.Code, read.Body.String())
		}
	})

	// A token its person narrows in place closes its socket at the next heartbeat, whether the
	// narrowing drops the person scope or keeps it: the socket holds the token to the scopes that
	// admitted it, and the page's reconnect is admitted as the token now stands.
	for _, narrowing := range []struct {
		name   string
		scopes []string
	}{
		{"to no person", []string{"p0"}},
		{"keeping person", []string{"person"}},
	} {
		t.Run("Narrowed token/"+narrowing.name, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			opened := fake.Now()
			rig := newAgentBearerRig(t, fake)
			token := rig.mint(t, "the agent's page", "person", "approve")
			peer, scope := rig.openDocument(t, bearerHeader(token.Token))
			if scope != "read-write" {
				t.Fatalf("the document socket under the bearer answered %q, want read-write", scope)
			}
			// The third heartbeat armed proves the socket found its token as admitted at the first
			// (the Revoke row says why).
			first := opened.Add(agentBearerHeartbeat)
			awaitArmed(t, fake, first, 1)
			fake.Set(first)
			awaitArmed(t, fake, first.Add(agentBearerHeartbeat), 1)
			fake.Set(first.Add(agentBearerHeartbeat))
			next := first.Add(2 * agentBearerHeartbeat)
			awaitArmed(t, fake, next, 1)
			select {
			case <-peer.Ended:
				t.Fatal("the document socket closed while its token held what admitted it")
			default:
			}

			// The person narrows the token in place, as Settings does.
			if narrowed := rig.cookieRequest(t, http.MethodPatch, "/api/v1/me/agent-tokens/"+token.ID, map[string]any{"scopes": narrowing.scopes}); narrowed.Code != http.StatusOK {
				t.Fatalf("narrow the token to %v: %d %s", narrowing.scopes, narrowed.Code, narrowed.Body.String())
			}
			closeByTheNextHeartbeat(t, fake, next, peer.Ended)
		})
	}

	t.Run("Broker token", func(t *testing.T) {
		t.Parallel()
		rig := newAgentBearerRig(t, nil)
		caller := ciphertokentest.NewCaller(t)
		const token = "a-broker-token-acting-for-the-owner"
		answer := rig.ownerBrokerToken(caller, token)
		// The page's identity read names the present (event_head), so it refuses what every read
		// of the present refuses: an approve-only token, and a token narrowed to reading as of a
		// cut, each of which acts for its person.
		approveOnly, cut := answer, answer
		approveOnly.Scope = ciphertoken.ScopeApprove
		cut.ProjectScope, cut.Scope, cut.AsOf = "read-person", "read person", "2026-11-18T09:30:00.123456Z"
		for _, limited := range []struct {
			name, code string
			answer     ciphertoken.Introspection
		}{
			{"an approve-only token", contracts.DispatchApproveOnlyToken, approveOnly},
			{"a token that reads as of a cut", contracts.DispatchAsOfTokenNotServed, cut},
		} {
			rig.broker.Says(limited.name, limited.answer)
			signed := caller.Signed(t, http.MethodGet, agentBearerOrigin+"/auth/whoami", limited.name)
			request := httptest.NewRequest(http.MethodGet, agentBearerOrigin+"/auth/whoami", nil)
			request.Header.Set("Authorization", signed.Header.Get("Authorization"))
			request.Header.Set("DPoP", signed.Header.Get("DPoP"))
			if refused := rig.serve(request); refused.Code != http.StatusForbidden || refusalCode(refused) != limited.code {
				t.Errorf("whoami under %s answered %d %s, want 403 %s", limited.name, refused.Code, refused.Body.String(), limited.code)
			}
		}
		// A document no room holds, so a socket the credential admits is answered 404 rather than
		// upgraded on a recorder.
		absent := "/ws/doc/00000000-0000-0000-0000-000000000001"
		for _, presentation := range []struct{ path string }{{"/auth/whoami"}, {absent}} {
			path := presentation.path
			signed := caller.Signed(t, http.MethodGet, agentBearerOrigin+path, token)
			presented := func() *httptest.ResponseRecorder {
				request := httptest.NewRequest(http.MethodGet, agentBearerOrigin+path, nil)
				request.Header.Set("Authorization", signed.Header.Get("Authorization"))
				request.Header.Set("DPoP", signed.Header.Get("DPoP"))
				return rig.serve(request)
			}
			// The fresh proof is admitted: whoami answers the owner, and the socket passes to the
			// document service, which answers 404 for a document no room holds.
			want := http.StatusOK
			if path == absent {
				want = http.StatusNotFound
			}
			if first := presented(); first.Code != want || (path != absent && !strings.Contains(first.Body.String(), `"login":"`+agentBearerOwner+`"`)) {
				t.Fatalf("GET %s under a broker token with a fresh proof answered %d %s, want %d as its person", path, first.Code, first.Body.String(), want)
			}
			if spent := presented(); spent.Code != http.StatusUnauthorized {
				t.Fatalf("GET %s under a broker token whose proof was already used answered %d %s, want 401", path, spent.Code, spent.Body.String())
			}
		}
		// A broker token is no page's credential, so a write it sends naming its own person as the
		// one who pressed it is refused as a press by nobody, and nothing runs.
		markPath := agentBearerOrigin + "/api/v1/me/documents/" + rig.artifactID + "/read"
		signed := caller.Signed(t, http.MethodPut, markPath, token)
		mark := rig.request(http.MethodPut, "/api/v1/me/documents/"+rig.artifactID+"/read", map[string]int{"version": 1})
		mark.Header.Set("Authorization", signed.Header.Get("Authorization"))
		mark.Header.Set("DPoP", signed.Header.Get("DPoP"))
		mark.Header.Set(contracts.DispatchLoginHeader, agentBearerOwner)
		if refused := rig.serve(mark); refused.Code != http.StatusConflict || refusalCode(refused) != contracts.DispatchLoginChanged {
			t.Errorf("a page write naming the owner under the owner's broker token answered %d %s, want 409 %s: only a page's own credential presses a write",
				refused.Code, refused.Body.String(), contracts.DispatchLoginChanged)
		}
		if version := rig.readMark(t); version != nil {
			t.Errorf("the owner's read mark is version %d after a write the broker token sent, want none", *version)
		}
	})

	t.Run("Private project", func(t *testing.T) {
		t.Parallel()
		rig := newAgentBearerRig(t, nil)
		token := rig.mint(t, "the agent's page", "person")
		private := rig.privateDocument(t)

		if answer := whoamiOfBearer(t, rig.serve(rig.bearerRequest(http.MethodGet, "/auth/whoami", token.Token, nil))); answer.Login != agentBearerOwner {
			t.Fatalf("whoami under the owner's bearer answered %+v, want the owner %s: the identity read names no document", answer, agentBearerOwner)
		}
		for _, credential := range []struct {
			name    string
			header  http.Header
			present func(*http.Request)
		}{
			{"the owner's bearer", bearerHeader(token.Token), func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+token.Token) }},
			{"the owner's cookie", cookieHeader(rig.owner), func(r *http.Request) {
				r.AddCookie(rig.owner)
				r.Header.Set("Sec-Fetch-Site", "same-origin")
			}},
		} {
			read := rig.request(http.MethodGet, "/api/v1/artifacts/"+private+"/text", nil)
			credential.present(read)
			if refused := rig.serve(read); refused.Code != http.StatusNotFound {
				t.Fatalf("a read of the private project's document under %s answered %d %s, want the API's 404", credential.name, refused.Code, refused.Body.String())
			}
			if status, body, accepted := rig.dialDocument(t, private, credential.header); accepted || status != http.StatusNotFound {
				t.Errorf("the document socket of the private project's document under %s answered %d %q (accepted %t), want 404: the socket upgrade is refused as the API refuses the read",
					credential.name, status, body, accepted)
			}
			mark := rig.request(http.MethodPut, "/api/v1/me/documents/"+private+"/read", map[string]int{"version": 1})
			credential.present(mark)
			mark.Header.Set(contracts.DispatchLoginHeader, agentBearerOwner)
			if refused := rig.serve(mark); refused.Code != http.StatusNotFound || refusalCode(refused) != "ARTIFACT_NOT_FOUND" {
				t.Errorf("a page write to the private project's document under %s answered %d %s, want 404 ARTIFACT_NOT_FOUND as the API refuses the read",
					credential.name, refused.Code, refused.Body.String())
			}
		}
		// A broker-issued token acting for the owner is held to the project as the owner's own
		// token is: its upgrade on the private project's document gets exactly a room no document
		// has. Each upgrade presents a proof of its own, since a proof is single use.
		caller := ciphertokentest.NewCaller(t)
		const broker = "a-broker-token-acting-for-the-owner"
		rig.ownerBrokerToken(caller, broker)
		const absent = "00000000-0000-0000-0000-000000000001"
		hidden, hiddenBody, accepted := rig.dialDocument(t, private, brokerSocketHeader(t, caller, broker, private))
		missing, missingBody, _ := rig.dialDocument(t, absent, brokerSocketHeader(t, caller, broker, absent))
		if accepted || hidden != http.StatusNotFound || hidden != missing || hiddenBody != missingBody {
			t.Errorf("the document socket of the private project's document under the owner's broker token answered %d %q (accepted %t), and a room no document has %d %q: want one 404",
				hidden, hiddenBody, accepted, missing, missingBody)
		}
	})

	t.Run("Project lost", func(t *testing.T) {
		t.Parallel()
		fake := clocktest.New(time.Now())
		opened := fake.Now()
		const projectInterval = 15 * time.Second
		rig := newAgentBearerRigWithCheck(t, fake, projectInterval)
		token := rig.mint(t, "the agent's page", "person")
		caller := ciphertokentest.NewCaller(t)
		const broker = "a-broker-token-acting-for-the-owner"
		rig.ownerBrokerToken(caller, broker)

		sockets := []struct {
			name   string
			header http.Header
			scope  string
			peer   *documentPeer
		}{
			{"the cookie's socket", cookieHeader(rig.owner), "read-write", nil},
			{"the bearer's socket", bearerHeader(token.Token), "read-write", nil},
			{"the broker token's socket", brokerSocketHeader(t, caller, broker, rig.artifactID), "readonly", nil},
		}
		for index, socket := range sockets {
			peer, scope := rig.openDocument(t, socket.header)
			if scope != socket.scope {
				t.Fatalf("%s answered %q, want %s", socket.name, scope, socket.scope)
			}
			rig.roomState(t, peer)
			sockets[index].peer = peer
		}
		// Isolate the project read's timing from the regular credential checks. The broker
		// still checks earlier at the end of each kept answer; wait for each new deadline
		// after its answer before moving the clock again. Its in-flight deadline is later
		// than the next kept answer, so it cannot be mistaken for an armed check.
		due := opened.Add(projectInterval)
		rig.giveProjectAway(t)
		beforeText, beforeVersion := rig.storedDocument(t)
		brokerPeer := sockets[2].peer
		const marker = "Typed by the read-only broker after project loss."
		typeParagraph(t, brokerPeer, marker)
		if room := rig.roomState(t, brokerPeer); strings.Contains(room, marker) {
			t.Fatalf("the read-only broker's update appeared in the room's answer: %q", room)
		}
		if text, version := rig.storedDocument(t); text != beforeText || version != beforeVersion {
			t.Fatalf("broker's write changed stored version %d to %d: %q", beforeVersion, version, text)
		}
		awaitCheck := func(at time.Time, count int) {
			end := time.Now().Add(5 * time.Second)
			testwait.Until(t, "the sockets to arm their next check", func() ([]time.Time, bool) {
				for _, socket := range sockets {
					select {
					case <-socket.peer.Ended:
						t.Fatalf("%s closed before the project read was due", socket.name)
					default:
					}
				}
				armed := fake.Armed()
				if time.Now().After(end) {
					t.Fatalf("only %d of %d checks armed at %s, all timers: %v", armedAt(armed, at), count, at, armed)
				}
				return armed, armedAt(armed, at) >= count
			})
		}
		for at := opened.Add(ciphertoken.AffirmativeCacheTTL); at.Before(due); at = at.Add(ciphertoken.AffirmativeCacheTTL) {
			awaitCheck(at, 1)
			fake.Set(at)
		}
		awaitCheck(due, len(sockets))
		for _, socket := range sockets {
			rig.roomState(t, socket.peer)
		}
		fake.Set(due)
		deadline, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		for _, socket := range sockets {
			select {
			case <-socket.peer.Ended:
			case <-deadline.Done():
				t.Errorf("%s stayed open after its first project read was due", socket.name)
			}
		}
		if t.Failed() {
			return
		}
		for _, socket := range sockets {
			// The socket is closed, so the write may fail; what counts is that nothing of it is
			// applied.
			_ = socket.peer.Write(ygsync.EncodeUpdate(typedUpdate(t, socket.peer, "Typed after the loss through "+socket.name+".")))
		}
		if text := rig.documentTextAs(t, rig.other, rig.artifactID); strings.Contains(text, "Typed after the loss") {
			t.Fatalf("the document reads %q: an edit sent after the owner lost the project was applied", text)
		}
	})

	t.Run("Write after project loss", func(t *testing.T) {
		t.Parallel()
		t.Run("cookie", func(t *testing.T) { writeAfterProjectLoss(t, false) })
		t.Run("personal bearer", func(t *testing.T) { writeAfterProjectLoss(t, true) })
	})
}

// An authorized HTTP edit queues for the document lock before a refused socket edit
// does, so its own transaction meets the refused update while flushing the room.
func TestLiveEditRetriesAfterFlushingARefusedSocketUpdate(t *testing.T) {
	t.Parallel()
	fake := clocktest.New(time.Now())
	rig := newAgentBearerRigWithCheck(t, fake, 15*time.Second)
	losing, scope := rig.openDocument(t, cookieHeader(rig.owner))
	if scope != "read-write" {
		t.Fatalf("the socket opened as %q, want read-write", scope)
	}
	rig.roomState(t, losing)
	rig.giveProjectAway(t)
	healthy, _ := rig.openDocument(t, cookieHeader(rig.other))
	rig.roomState(t, healthy)
	beforeText, beforeVersion := rig.storedDocument(t)

	gate, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1))`, rig.artifactID); err != nil {
		t.Fatal(err)
	}
	const written = "Written by the new owner over HTTP."
	edit := func() *httptest.ResponseRecorder {
		return rig.cookieRequestAs(t, rig.other, http.MethodPost, "/api/v1/artifacts/"+rig.artifactID+"/edits",
			map[string]any{"ops": []map[string]string{{"op": "replace", "find": "The spec.", "with": written}}})
	}
	done := make(chan *httptest.ResponseRecorder, 1)
	go func() { done <- edit() }()
	testwait.Until(t, "the authorized HTTP edit to wait for the document lock", func() (bool, bool) {
		var waiting bool
		err := rig.database.Pool.QueryRow(t.Context(), `
			select exists (
				select 1 from pg_locks
				where locktype = 'advisory' and not granted and objsubid = 1
				  and database = (select oid from pg_database where datname = current_database())
				  and classid::bigint = ((hashtext($1)::bigint >> 32) & 4294967295)
				  and objid::bigint = (hashtext($1)::bigint & 4294967295))`, rig.artifactID).Scan(&waiting)
		if err != nil {
			t.Fatal(err)
		}
		return waiting, waiting
	})
	const denied = "Typing after losing access, under a waiting HTTP edit."
	typeParagraph(t, losing, denied)
	const losingPeer = 2001
	if err := losing.SetAwareness(losingPeer, map[string]bool{"typed": true}); err != nil {
		t.Fatal(err)
	}
	if err := healthy.AwaitAwareness(t, func(state map[uint64]json.RawMessage) bool { return state[losingPeer] != nil }); err != nil {
		t.Fatal(err)
	}
	if err := gate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	first := testwait.Receive(t, "the authorized HTTP edit's answer", done)
	var refusal struct{ Code string }
	if err := json.Unmarshal(first.Body.Bytes(), &refusal); err != nil || first.Code != http.StatusServiceUnavailable || refusal.Code != "DOC_SERVICE_UNAVAILABLE" {
		t.Errorf("the first HTTP edit answered %d %s, want 503 DOC_SERVICE_UNAVAILABLE", first.Code, first.Body.String())
	}
	testwait.Receive(t, "the losing socket to close", losing.Ended)
	if text, version := rig.storedDocument(t); text != beforeText || version != beforeVersion {
		t.Errorf("the refused transaction changed version %d to %d: %q", beforeVersion, version, text)
	}
	if retry := edit(); retry.Code != http.StatusOK {
		t.Fatalf("the same HTTP edit answered %d %s, want 200", retry.Code, retry.Body.String())
	}
	if text, version := rig.storedDocument(t); version <= beforeVersion || strings.Count(text, written) != 1 || strings.Contains(text, denied) {
		t.Errorf("the retry's stored version %d holds %q, want only the authorized edit", version, text)
	}
}

// The lost-access socket is writable at admission. Keep the check clock fixed and
// block the append while both peers send, so a store refusal must retire their room.
func writeAfterProjectLoss(t *testing.T, bearer bool) {
	t.Helper()
	fake := clocktest.New(time.Now())
	rig := newAgentBearerRigWithCheck(t, fake, 15*time.Second)
	header := cookieHeader(rig.owner)
	if bearer {
		header = bearerHeader(rig.mint(t, "the agent's page", "person").Token)
	}
	losing, scope := rig.openDocument(t, header)
	if scope != "read-write" {
		t.Fatalf("the socket opened with scope %q, want read-write", scope)
	}
	rig.roomState(t, losing)
	rig.giveProjectAway(t)
	healthyHeader := cookieHeader(rig.other)
	healthy, scope := rig.openDocument(t, healthyHeader)
	if scope != "read-write" {
		t.Fatalf("the new owner opened with scope %q, want read-write", scope)
	}
	rig.roomState(t, healthy)
	beforeText, beforeVersion := rig.storedDocument(t)
	gate, err := rig.database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(context.Background())
	if _, err := gate.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext($1))`, rig.artifactID); err != nil {
		t.Fatalf("hold the append's document lock: %v", err)
	}
	select {
	case <-losing.Ended:
		t.Fatalf("socket closed before its post-loss write: %s", losing.Ending())
	default:
	}
	const denied = "Typing after losing access."
	typeParagraph(t, losing, denied)
	// The server relays awareness after the earlier updates on the same socket,
	// even while it holds their document frames and receipts.
	witness := func(from, to *documentPeer, client uint64) {
		t.Helper()
		if err := from.SetAwareness(client, map[string]bool{"typed": true}); err != nil {
			t.Fatal(err)
		}
		if err := to.AwaitAwareness(t, func(state map[uint64]json.RawMessage) bool { return state[client] != nil }); err != nil {
			t.Fatal(err)
		}
	}
	witness(losing, healthy, 1001)
	keystrokes := []string{"Typing the new owner keeps.", "More typing the new owner keeps."}
	var pending [][]byte
	for _, text := range keystrokes {
		frame := ygsync.EncodeUpdate(typedUpdate(t, healthy, text))
		pending = append(pending, frame)
		if err := healthy.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	witness(healthy, losing, 1002)
	if err := gate.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	deadline, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	for _, socket := range []*documentPeer{losing, healthy} {
		select {
		case <-socket.Ended:
			t.Logf("append refused on socket close %d: %s", socket.CloseFrame(), socket.Ending())
			if code := socket.CloseFrame(); code != contracts.DocumentAdmissionRevokedCloseCode {
				t.Errorf("room retirement closed the socket with %d, want the reconnect code 4412", code)
			}
		case <-deadline.Done():
			t.Errorf("socket remained open after the refused append")
		}
	}
	afterText, afterVersion := rig.storedDocument(t)
	if afterText != beforeText || afterVersion != beforeVersion {
		t.Errorf("post-loss write changed stored version %d to %d: %q", beforeVersion, afterVersion, afterText)
	}
	if text := renderDocument(t, healthy.Doc); strings.Contains(text, denied) {
		t.Errorf("the healthy peer received the refused text: %q", text)
	}
	if status, body, opened := rig.dialDocument(t, rig.artifactID, header); opened || status != http.StatusNotFound {
		t.Errorf("the losing caller's next upgrade answered %d %q (opened %t), want 404", status, body, opened)
	}
	if t.Failed() {
		return
	}
	reopened, scope := rig.openDocument(t, healthyHeader)
	if scope != "read-write" {
		t.Fatalf("the healthy peer reconnected as %q, want read-write", scope)
	}
	if state := rig.roomState(t, reopened); state != beforeText {
		t.Fatalf("reconnected peer read %q, want only stored text %q", state, beforeText)
	}
	for _, frame := range pending {
		if err := reopened.Write(frame); err != nil {
			t.Fatal(err)
		}
	}
	rig.roomState(t, reopened)
	text, version := rig.storedDocument(t)
	for _, want := range keystrokes {
		if strings.Count(text, want) != 1 {
			t.Errorf("healthy peer's resent text %q not stored once: %q", want, text)
		}
	}
	if version <= beforeVersion || strings.Contains(text, denied) {
		t.Fatalf("stored version %d after rejoining, previously %d: %q", version, beforeVersion, text)
	}
}

func (rig *agentBearerRig) storedDocument(t *testing.T) (string, int64) {
	t.Helper()
	loaded, err := docs.NewPgVersioned(rig.database).LoadDocument(t.Context(), rig.artifactID)
	if err != nil || loaded.Doc == nil {
		t.Fatalf("load the stored document: %v (stamp %+v)", err, loaded.Stamp)
	}
	return renderDocument(t, loaded.Doc), loaded.Stamp.Version
}

const (
	// agentBearerOwner is the person who mints the agent's tokens, and agentBearerOther another
	// person signed in beside them.
	agentBearerOwner = rigGoogleEmail
	agentBearerOther = "b.person@example.com"
	// agentBearerOrigin is the origin the rig's requests name and its broker tokens' proofs are
	// signed for.
	agentBearerOrigin = "http://dispatch.test"
	// agentBearerHeartbeat is how often a socket resolves its caller again on a rig whose server
	// clock the row moves; no other timer of the server is armed at its multiples.
	agentBearerHeartbeat = time.Second
	// agentBearerProject is the project the owner creates, public until a row gives it away
	// (giveProjectAway), and agentBearerPrivate the private project the other person owns
	// (privateDocument).
	agentBearerProject = "TEST"
	agentBearerPrivate = "PRIV"
)

// agentBearerRig is a Dispatch router over a database of its own, whose people sign in through
// the sign-in issuer's code flow with the cookie identity production runs (cmd/dispatch's
// signin.go), whose broker tokens a stub secrets broker answers for, and which serves its sockets
// on a listener of its own. The owner and the other person are signed in, and the owner has
// created the project agentBearerProject and an issue in it whose spec is artifactID.
type agentBearerRig struct {
	handler    http.Handler
	server     *httptest.Server
	broker     *ciphertokentest.StubBroker
	logged     *logtest.Buffer
	database   *store.Store
	events     *events.Broker
	owner      *http.Cookie
	other      *http.Cookie
	artifactID string
}

// newAgentBearerRig builds the rig. With fake, the server's clock is fake and its sockets resolve
// their caller every agentBearerHeartbeat on it, and a live socket's pings and read deadline run on
// fakes no one moves.
func newAgentBearerRig(t *testing.T, fake *clocktest.Fake) *agentBearerRig {
	t.Helper()
	return newAgentBearerRigWithCheck(t, fake, agentBearerHeartbeat)
}

func newAgentBearerRigWithCheck(t *testing.T, fake *clocktest.Fake, check time.Duration) *agentBearerRig {
	t.Helper()
	database := storetest.Open(t)
	issuer := oidctest.New(t)
	issuer.EnableCodeFlow(issuer.PublishKey(t, "signing-key"), rigClientID, "dispatch-secret", agentBearerOrigin+"/auth/callback")
	flow := oidc.NewCodeFlow(issuer.URL(), rigClientID, "dispatch-secret", rigDomain, oidc.WithWaitArm(testwait.BoundArm(t)))
	people := peoplestore.NewPgPeopleStore(database.Pool, testSigningKey, nil)
	sessions := peoplestore.NewPgSessionStore(database.Pool)
	rule := identity.DomainRule{Domain: rigDomain}

	broker := ciphertokentest.NewStubBroker(t)
	accountToken := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(accountToken, []byte("dispatch-account-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	var now func() time.Time
	if fake != nil {
		now = fake.Now
	}
	verifier, err := ciphertoken.New(ciphertoken.Options{
		BrokerURL: broker.Server.URL,
		Account:   ciphertoken.NewAccountToken("DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", accountToken),
		Origins:   []string{agentBearerOrigin},
		Replay:    dpopreplay.NewDPoPProofs(database.Pool),
		Address:   auth.ForwardedAddress,
		// What cmd/dispatch's brokerTokenVerifier passes.
		ServesReadOnly: true, ServesResults: true, ServesApproveOnly: true,
		Now: now,
	})
	if err != nil {
		t.Fatalf("build the broker token verifier: %v", err)
	}

	ctx, err := BuildAppContext(withDocuments(t, AppContextOptions{
		SigningKey: testSigningKey,
		People:     people,
		Sessions:   sessions,
		Identity: identity.CookieIdentity{SigningKey: testSigningKey, Sessions: sessions,
			Membership: &identity.Membership{People: people, Sessions: sessions, SignIn: flow, Rule: rule}},
		SignIn:       flow,
		SignInRule:   rule,
		Store:        database,
		BrokerTokens: verifier,
		Lifetime:     t.Context(),
	}))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	logged := &logtest.Buffer{}
	ctx.apiDeps.Logger = slog.New(slog.NewTextHandler(logged, nil))
	if fake != nil {
		ctx.apiDeps.Clock = fake
		ctx.apiDeps.CredentialCheck = check
		ctx.apiDeps.LiveSocketClock = clocktest.Held()
		ctx.apiDeps.LiveSocketPingClock = clocktest.Held()
	}
	handler, background := New(ctx)
	cleanupRouterBackground(t, background)
	server := httptest.NewServer(handler)
	t.Cleanup(func() { testwait.Returns(t, "the rig's HTTP server to close", server.Close) })

	rig := &agentBearerRig{handler: handler, server: server, broker: broker, logged: logged, database: database, events: ctx.apiDeps.Events}
	signIn := &signInRig{handler: handler, ctx: ctx, issuer: issuer}
	for _, person := range []struct {
		subject, email string
		cookie         **http.Cookie
	}{
		{"owner-subject", agentBearerOwner, &rig.owner},
		{"other-subject", agentBearerOther, &rig.other},
	} {
		claims := googleClaims(person.subject)
		claims["email"] = person.email
		response := signIn.signIn(t, claims)
		if *person.cookie = sessionCookie(response); response.Code != http.StatusFound || *person.cookie == nil {
			t.Fatalf("sign %s in: %d %s", person.email, response.Code, response.Body.String())
		}
	}

	rig.artifactID = rig.createSpec(t, rig.owner, agentBearerProject, "The agent's page")
	return rig
}

func (rig *agentBearerRig) serve(request *http.Request) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	rig.handler.ServeHTTP(response, request)
	return response
}

// request is method on path at the rig's origin, carrying body as JSON when it is not nil.
func (rig *agentBearerRig) request(method, path string, body any) *http.Request {
	var reader *bytes.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			panic(err)
		}
		reader = bytes.NewReader(encoded)
	} else {
		reader = bytes.NewReader(nil)
	}
	request := httptest.NewRequest(method, agentBearerOrigin+path, reader)
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	return request
}

// bearerRequest is the request an agent's page sends with token as its bearer and no cookie.
func (rig *agentBearerRig) bearerRequest(method, path, token string, body any) *http.Request {
	request := rig.request(method, path, body)
	request.Header.Set("Authorization", "Bearer "+token)
	return request
}

// cookieRequest serves what the owner's own page sends: their session cookie, on a write the
// same-origin request the cookie fence admits.
func (rig *agentBearerRig) cookieRequest(t *testing.T, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	return rig.cookieRequestAs(t, rig.owner, method, path, body)
}

// cookieRequestAs is cookieRequest from the page of the person cookie signs in.
func (rig *agentBearerRig) cookieRequestAs(t *testing.T, cookie *http.Cookie, method, path string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := rig.request(method, path, body)
	request.AddCookie(cookie)
	request.Header.Set("Sec-Fetch-Site", "same-origin")
	return rig.serve(request)
}

// createSpec creates project from the page of the person cookie signs in, and an issue in it
// titled title with a spec, and answers the spec's id.
func (rig *agentBearerRig) createSpec(t *testing.T, cookie *http.Cookie, project, title string) string {
	t.Helper()
	if created := rig.cookieRequestAs(t, cookie, http.MethodPost, "/api/v1/projects", map[string]string{"key": project, "name": project}); created.Code != http.StatusCreated {
		t.Fatalf("create the project %s: %d %s", project, created.Code, created.Body.String())
	}
	created := rig.cookieRequestAs(t, cookie, http.MethodPost, "/api/v1/issues", map[string]string{"project": project, "title": title, "spec": "The spec."})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the issue %q: %d %s", title, created.Code, created.Body.String())
	}
	var issue struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(created.Body.Bytes(), &issue); err != nil || issue.PrimaryArtifactID == "" {
		t.Fatalf("decode the issue %s: %v", created.Body.String(), err)
	}
	return issue.PrimaryArtifactID
}

// privateDocument is the spec of an issue in agentBearerPrivate, which the other person creates
// and makes private, so the owner cannot see it.
func (rig *agentBearerRig) privateDocument(t *testing.T) string {
	t.Helper()
	document := rig.createSpec(t, rig.other, agentBearerPrivate, "A private issue")
	rig.makePrivate(t, agentBearerPrivate, agentBearerOther)
	return document
}

// giveProjectAway gives agentBearerProject to the other person and makes it private, so the owner
// no longer sees it.
func (rig *agentBearerRig) giveProjectAway(t *testing.T) {
	t.Helper()
	rig.makePrivate(t, agentBearerProject, agentBearerOther)
}

// makePrivate gives project to owner and makes it private, in one transaction, as the project's
// access writes do.
func (rig *agentBearerRig) makePrivate(t *testing.T, project, owner string) {
	t.Helper()
	ctx := context.Background()
	tx, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the access write of %s: %v", project, err)
	}
	defer tx.Rollback(ctx)
	by := model.Actor{Kind: "user", ID: owner}
	if _, _, err := access.SetOwner(ctx, tx, rig.events, project, owner, by); err != nil {
		t.Fatalf("give %s to %s: %v", project, owner, err)
	}
	if _, _, err := access.SetVisibility(ctx, tx, rig.events, project, model.ProjectPrivate, by); err != nil {
		t.Fatalf("make %s private: %v", project, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the access write of %s: %v", project, err)
	}
}

// mintedToken is the answer of POST /api/v1/me/agent-tokens: the token's id and its plaintext.
type mintedToken struct {
	ID    string `json:"id"`
	Token string `json:"token"`
}

// mint makes the owner a personal agent token holding scopes, at Settings' route.
func (rig *agentBearerRig) mint(t *testing.T, name string, scopes ...string) mintedToken {
	t.Helper()
	response := rig.cookieRequest(t, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "scopes": scopes})
	var minted mintedToken
	if err := json.Unmarshal(response.Body.Bytes(), &minted); response.Code != http.StatusCreated || err != nil || minted.Token == "" || minted.ID == "" {
		t.Fatalf("mint %q holding %v: %d %s (%v)", name, scopes, response.Code, response.Body.String(), err)
	}
	return minted
}

// documentText is the document's text as the owner's page reads it.
func (rig *agentBearerRig) documentText(t *testing.T) string {
	t.Helper()
	return rig.documentTextAs(t, rig.owner, rig.artifactID)
}

// documentTextAs is the text of document as the page of the person cookie signs in reads it.
func (rig *agentBearerRig) documentTextAs(t *testing.T, cookie *http.Cookie, document string) string {
	t.Helper()
	response := rig.cookieRequestAs(t, cookie, http.MethodGet, "/api/v1/artifacts/"+document+"/text", nil)
	var text struct {
		Markdown string `json:"markdown"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &text); response.Code != http.StatusOK || err != nil {
		t.Fatalf("read the text of %s: %d %s (%v)", document, response.Code, response.Body.String(), err)
	}
	return text.Markdown
}

// readMark is the version the owner's own read mark of the document names, nil for none.
func (rig *agentBearerRig) readMark(t *testing.T) *int {
	t.Helper()
	response := rig.cookieRequest(t, http.MethodGet, "/api/v1/me/documents/"+rig.artifactID+"/read", nil)
	var read struct {
		Version *int `json:"version"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &read); response.Code != http.StatusOK || err != nil {
		t.Fatalf("read the owner's read mark: %d %s (%v)", response.Code, response.Body.String(), err)
	}
	return read.Version
}

// documentURL is the address of document's socket as the page's editor opens it.
func (rig *agentBearerRig) documentURL(document string) string {
	return "ws" + strings.TrimPrefix(rig.server.URL, "http") + "/ws/doc/" + document + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion())
}

// openDocument opens the document's socket with header on the upgrade and sends its token, and
// answers the peer and the scope the room granted, "read-write" or "readonly".
func (rig *agentBearerRig) openDocument(t *testing.T, header http.Header) (*documentPeer, string) {
	t.Helper()
	peer := &documentPeer{Peer: docstest.Dial(t, rig.documentURL(rig.artifactID), header, rig.artifactID, crdt.New()), asked: 1}
	scope, err := peer.AwaitAuthentication(t, strconv.Itoa(pmdoc.SchemaVersion()))
	if err != nil {
		t.Fatalf("authenticate the document socket: %v", err)
	}
	return peer, scope
}

// refusedUpgrade dials the document's socket with header and answers the status and body of the
// refused upgrade, failing the test when the upgrade is accepted.
func (rig *agentBearerRig) refusedUpgrade(t *testing.T, header http.Header) (int, string) {
	t.Helper()
	status, body, accepted := rig.dialDocument(t, rig.artifactID, header)
	if accepted {
		t.Fatal("the document socket's upgrade was accepted")
	}
	return status, body
}

// dialDocument dials document's socket with header and answers the upgrade's status, the body of a
// refused upgrade, and whether the upgrade was accepted, closing an accepted socket at once.
func (rig *agentBearerRig) dialDocument(t *testing.T, document string, header http.Header) (int, string, bool) {
	t.Helper()
	connection, response, err := gws.DefaultDialer.Dial(rig.documentURL(document), header)
	if err == nil {
		_ = connection.Close()
		return response.StatusCode, "", true
	}
	if response == nil {
		t.Fatalf("the socket of %s failed with no answer: %v", document, err)
	}
	defer response.Body.Close()
	var body bytes.Buffer
	_, _ = body.ReadFrom(response.Body)
	return response.StatusCode, body.String(), false
}

// ownerBrokerToken has the rig's broker answer token as a broker-issued token acting for the owner
// with the person scope, bound to caller's key, and answers what the broker says of it.
func (rig *agentBearerRig) ownerBrokerToken(caller *ciphertokentest.Caller, token string) ciphertoken.Introspection {
	answer := ciphertoken.Introspection{
		Active: true, Session: "ses_b1c2d3e4f5a6", Person: agentBearerOwner,
		ProjectScope: ciphertoken.ProjectScopePerson, Scope: "dispatch.write",
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: caller.JKT(),
	}
	rig.broker.Says(token, answer)
	return answer
}

// brokerSocketHeader is the upgrade header of document's socket under the broker-issued token,
// with a proof of caller's signed for that upgrade alone, since a proof is single use.
func brokerSocketHeader(t *testing.T, caller *ciphertokentest.Caller, token, document string) http.Header {
	t.Helper()
	signed := caller.Signed(t, http.MethodGet, agentBearerOrigin+"/ws/doc/"+document, token)
	return http.Header{"Authorization": signed.Header.Values("Authorization"), "DPoP": signed.Header.Values("DPoP")}
}

// documentPeer is a document socket a row opened, counting the answers to the room's document it
// has asked for: one at its dial, and one at each roomState.
type documentPeer struct {
	*docstest.Peer
	asked, received int
}

// roomState asks the room for its document and answers what the room's answer renders, once every
// answer asked for before it has arrived. The room answers one socket's frames in order, so the
// answer reflects every update the socket sent before the ask, applied or dropped, and the peer's
// copy of the document holds the room's.
func (rig *agentBearerRig) roomState(t *testing.T, peer *documentPeer) string {
	t.Helper()
	if err := peer.AskForDocument(); err != nil {
		t.Fatalf("ask the room for its document: %v", err)
	}
	peer.asked++
	var answer [][]byte
	for peer.received < peer.asked {
		select {
		case answer = <-peer.Answers:
			peer.received++
		case <-peer.Ended:
			t.Fatalf("the document socket ended (%s) before the room answered its ask", peer.Ending())
		case <-testwait.Context(t).Done():
			t.Fatalf("the room answered %d of the %d asks for its document", peer.received, peer.asked)
		}
	}
	document, err := docspeer.AnswerDoc(answer)
	if err != nil {
		t.Fatalf("decode the room's answer: %v", err)
	}
	return renderDocument(t, document)
}

// typeParagraph appends a paragraph of text to peer's copy of the document in one transaction and
// sends the update it made, as a keystroke does.
func typeParagraph(t *testing.T, peer *documentPeer, text string) {
	t.Helper()
	if err := peer.Write(ygsync.EncodeUpdate(typedUpdate(t, peer, text))); err != nil {
		t.Fatalf("send the typed paragraph: %v", err)
	}
}

// typedUpdate appends a paragraph of text to peer's copy of the document in one transaction and
// answers the update it made, unsent.
func typedUpdate(t *testing.T, peer *documentPeer, text string) []byte {
	t.Helper()
	typed, err := pmdoc.Parse(text)
	if err != nil {
		t.Fatalf("parse %q: %v", text, err)
	}
	fragment := peer.Doc.GetXmlFragment("prosemirror")
	var changeErr error
	update := docspeer.Transact(peer.Doc, func(txn *crdt.Transaction) {
		tree, err := pmdoc.ReadInTransaction(txn, fragment)
		if err != nil {
			changeErr = err
			return
		}
		tree.Children = append(tree.Children, typed.Children...)
		changeErr = pmdoc.Update(txn, fragment, tree)
	})
	if changeErr != nil || update == nil {
		t.Fatalf("type %q: update of %d bytes (%v)", text, len(update), changeErr)
	}
	return update
}

// renderDocument is the markdown document renders.
func renderDocument(t *testing.T, document *crdt.Doc) string {
	t.Helper()
	tree, err := pmdoc.Read(document.GetXmlFragment("prosemirror"))
	if err != nil {
		t.Fatalf("read the document's tree: %v", err)
	}
	markdown, err := pmdoc.Render(tree)
	if err != nil {
		t.Fatalf("render the document's tree: %v", err)
	}
	return markdown
}

// bearerHeader is the upgrade header of an agent's page: its bearer, and no cookie.
func bearerHeader(token string) http.Header {
	return http.Header{"Authorization": {"Bearer " + token}}
}

// cookieHeader is the upgrade header of a person's own page: their session cookie, and no bearer.
func cookieHeader(cookie *http.Cookie) http.Header {
	return http.Header{"Cookie": {(&http.Cookie{Name: cookie.Name, Value: cookie.Value}).String()}}
}

// whoamiOfBearer decodes a whoami answer, failing the test unless it is a 200.
func whoamiOfBearer(t *testing.T, response *httptest.ResponseRecorder) whoamiAnswer {
	t.Helper()
	var answer whoamiAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); response.Code != http.StatusOK || err != nil {
		t.Fatalf("whoami: %d %s (%v), want 200", response.Code, response.Body.String(), err)
	}
	return answer
}

// refusalCode is the code a refusal's JSON body carries.
func refusalCode(response *httptest.ResponseRecorder) string {
	var refusal struct {
		Code string `json:"code"`
	}
	_ = json.Unmarshal(response.Body.Bytes(), &refusal)
	return refusal.Code
}

// bearerLiveSocket is a GET /ws/live socket an agent's page opened with its bearer: ended closes
// once its reader stops, with err the read that stopped it.
type bearerLiveSocket struct {
	ended chan struct{}
	err   error
}

func openBearerLiveSocket(t *testing.T, serverURL, token string) *bearerLiveSocket {
	t.Helper()
	url := "ws" + strings.TrimPrefix(serverURL, "http") + "/ws/live?" + contracts.LiveSocketWebBuildParam + "=dev"
	connection, response, err := gws.DefaultDialer.Dial(url, bearerHeader(token))
	if err != nil {
		status := "no answer"
		if response != nil {
			status = response.Status
		}
		t.Fatalf("open the live socket under the bearer: %v (%s)", err, status)
	}
	testcleanup.Add(t, func() { _ = connection.Close() })
	socket := &bearerLiveSocket{ended: make(chan struct{})}
	go func() {
		defer close(socket.ended)
		for {
			if _, _, err := connection.ReadMessage(); err != nil {
				socket.err = err
				return
			}
		}
	}()
	return socket
}

// awaitBothArmed waits until both sockets of the revoke row have armed their heartbeat at at.
func awaitBothArmed(t *testing.T, fake *clocktest.Fake, at time.Time) {
	t.Helper()
	awaitArmed(t, fake, at, 2)
}

// awaitArmed waits until n timers of the server's clock are armed for at.
func awaitArmed(t *testing.T, fake *clocktest.Fake, at time.Time, n int) {
	t.Helper()
	testwait.Until(t, strconv.Itoa(n)+" sockets to arm their heartbeat at "+at.Format(time.RFC3339Nano)+" (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, armedAt(armed, at) >= n
	})
}

// armedAt counts the deadlines of armed at at.
func armedAt(armed []time.Time, at time.Time) int {
	count := 0
	for _, deadline := range armed {
		if deadline.Equal(at) {
			count++
		}
	}
	return count
}

// closeByTheNextHeartbeat moves the server's clock to next, the heartbeat armed when the row changed
// the token or the project, then to the heartbeat after it once each socket still open has armed
// that one, and fails the test unless every socket closes before any arms the heartbeat after
// those. The server arms a socket's next heartbeat as it takes one, takes it only once the check
// before it has returned, and stops a closed socket's heartbeat, so that last heartbeat armed means
// a check at next found its socket still admitted. A socket that stays open fails the row within
// those heartbeats of the row's own clock, rather than at the test binary's deadline.
func closeByTheNextHeartbeat(t *testing.T, fake *clocktest.Fake, next time.Time, ended ...<-chan struct{}) {
	t.Helper()
	open := func() int {
		count := 0
		for _, socket := range ended {
			select {
			case <-socket:
			default:
				count++
			}
		}
		return count
	}
	fake.Set(next)
	after := next.Add(agentBearerHeartbeat)
	testwait.Until(t, "each open socket to arm its heartbeat at "+after.Format(time.RFC3339Nano)+" or close (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		still := open()
		return armed, still == 0 || armedAt(armed, after) >= still
	})
	if open() == 0 {
		return
	}
	fake.Set(after)
	last := after.Add(agentBearerHeartbeat)
	armed := testwait.Until(t, "every socket to close, or a socket to arm its heartbeat at "+last.Format(time.RFC3339Nano)+" (the deadlines armed)", func() ([]time.Time, bool) {
		armed := fake.Armed()
		return armed, armedAt(armed, last) > 0 || open() == 0
	})
	if armedAt(armed, last) > 0 {
		t.Fatalf("%d of %d sockets stayed open through the heartbeat after the row's change (deadlines armed: %v), want each closed at the first heartbeat after it", open(), len(ended), armed)
	}
}
