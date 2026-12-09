package api

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The titles of the refusal rows. sightHiddenLiveTitle is the title the listener answers for T,
// which an ISSUE_CLAIMED refusal names in place of the one T stamped on its claim.
// sightDelimitedTitle is a title T stamps that holds both phrases that follow a holder's name in a
// claim refusal, and parentheses, so a reading of the words that looked for where the title ends
// would stop inside it.
const (
	sightHiddenLiveTitle = "The hidden tester as the listener names it"
	sightDelimitedTitle  = "The hidden tester (who) claimed this issue at (noon) holds the claim on (it"
)

func sightKeyedAs(t *testing.T, w *actorSightWorld, login, method, target, key string, body any) *httptest.ResponseRecorder {
	t.Helper()
	request := withPerson(brokerRequest(t, method, target, body, "", ""), login)
	request.Header.Set("Idempotency-Key", key)
	return w.serve(t, request)
}

// sightClaimRoute is a claim route of the actor sight world's issue.
type sightClaimRoute struct{ method, target string }

// sightClaimRoutes is the world's issue's claim in both versions: POST /api/v1/issues/{key}/claim
// and PUT /api/v2/issues/{key}/claim.
func sightClaimRoutes(w *actorSightWorld) []sightClaimRoute {
	return []sightClaimRoute{
		{http.MethodPost, "/api/v1/issues/" + w.issue + "/claim"},
		{http.MethodPut, "/api/v2/issues/" + w.issue + "/claim"},
	}
}

// claimAsSession has session take the world's issue under title, through the deployment's shared
// token.
func claimAsSession(t *testing.T, w *actorSightWorld, session, title string) {
	t.Helper()
	wantStatus(t, session+"'s claim", w.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+w.issue+"/claim",
		map[string]any{"actor": claimActorBody(session, title)}), http.StatusOK)
}

// storedIssueClaim is the claim the world's issue holds, read from its row as every claim answer
// reads it (claimScan).
func storedIssueClaim(t *testing.T, w *actorSightWorld) model.IssueClaim {
	t.Helper()
	var scan claimScan
	if err := w.database.Pool.QueryRow(context.Background(), `select `+issueClaimColumns+` from issues i where i.key = $1`, w.issue).Scan(scan.targets()...); err != nil {
		t.Fatalf("read %s's claim: %v", w.issue, err)
	}
	claim, err := scan.resolve(w.issue)
	if err != nil || claim == nil {
		t.Fatalf("%s's claim = %+v, %v; want the claim its row holds", w.issue, claim, err)
	}
	return *claim
}

// encodedAnswer is body as WriteJSON encodes an answer: the bytes main answers a reader who reads
// every field of body.
func encodedAnswer(t *testing.T, body any) string {
	t.Helper()
	var encoded bytes.Buffer
	if err := json.NewEncoder(&encoded).Encode(body); err != nil {
		t.Fatalf("encode %+v: %v", body, err)
	}
	return encoded.String()
}

// keptAnswer is the answer key's row keeps (request_keys.response), which no replay rewrites.
func keptAnswer(t *testing.T, w *actorSightWorld, key string) string {
	t.Helper()
	var kept []byte
	if err := w.database.Pool.QueryRow(context.Background(), `select response from request_keys where idempotency_key = $1`, key).Scan(&kept); err != nil {
		t.Fatalf("read the answer key %s keeps: %v", key, err)
	}
	return string(kept)
}

// requireUnseenRefusal fails unless response is the claim refusal code as a reader reads it who
// does not see T: words exactly, the claim's actor T's kind and id alone, no member but the claim,
// the code and the words, no title of T's anywhere in it, and no parenthesis, so no part of a
// title either, which claimHolder names in parentheses.
func requireUnseenRefusal(t *testing.T, what string, response *httptest.ResponseRecorder, code, words string) {
	t.Helper()
	var members map[string]json.RawMessage
	var refusal struct {
		Claim struct {
			Actor json.RawMessage `json:"actor"`
		} `json:"claim"`
		Code  string `json:"code"`
		Error string `json:"error"`
	}
	if json.Unmarshal(response.Body.Bytes(), &members) != nil || json.Unmarshal(response.Body.Bytes(), &refusal) != nil {
		t.Fatalf("%s: decode %s", what, response.Body.String())
	}
	if len(members) != 3 || refusal.Code != code || refusal.Error != words {
		t.Errorf("%s = %s, want %s worded %q", what, response.Body.String(), code, words)
	}
	requireBareActor(t, what+"'s claim actor", refusal.Claim.Actor, sightHidden)
	body := response.Body.String()
	for _, title := range []string{sightHiddenTitle, sightHiddenLiveTitle, sightDelimitedTitle} {
		if strings.Contains(body, title) {
			t.Errorf("%s holds T's title %q: %s", what, title, body)
		}
	}
	if strings.ContainsAny(body, "()") {
		t.Errorf("%s holds a parenthesis, so part of a title: %s", what, body)
	}
}

// TestAKeyedClaimRefusalNamesAHiddenHolderAsItsSessionIDAlone (rd-session-sight's refusal row,
// ISSUE_CLAIMED): T holds OPEN's issue, and the listener answers T live under a title of its own.
// While every project is public, bob's and alice's keyed claims on /api/v1 and /api/v2 are refused
// with main's bytes: the listener's title and T's liveness in the words, T's stored actor whole.
// Once bob does not see T, his fresh refusal, its replay and the replay of his key kept while he
// saw T each name T by its kind and id alone, in the claim and in the words, which say when T
// claimed the issue and what bob can do, and nothing the listener said of T. alice's fresh refusal
// and both her replays are main's bytes still, the stored claim keeps T's title, and each key the
// refusal it kept.
func TestAKeyedClaimRefusalNamesAHiddenHolderAsItsSessionIDAlone(t *testing.T) {
	t.Parallel()
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+sightHidden+`","title":"`+sightHiddenLiveTitle+`","state":"live","capabilities":["btw","steer"]}]`)
	w := newActorSightWorldWith(t, rlsServerConfig{envoyURL: listener.URL})
	claimAsSession(t, w, sightHidden, sightHiddenTitle)
	claim := storedIssueClaim(t, w)
	at := claim.At.UTC().Format(time.RFC3339)
	whole := encodedAnswer(t, issueClaimedError{Claim: &claim, Code: "ISSUE_CLAIMED", Error: "session " + sightHidden + " (" + sightHiddenLiveTitle +
		") claimed this issue at " + at + " and is still running; ask that session to release it, or a human can force the claim"})
	unseen := "session " + sightHidden + " claimed this issue at " + at + "; ask that session to release it, or a human can force the claim"
	keptWhileSeen := map[string]string{}
	for _, route := range sightClaimRoutes(w) {
		for _, login := range []string{rlsMember, rlsOwner} {
			key := uuid.NewString()
			keptWhileSeen[login+"'s "+route.target] = key
			what := login + "'s " + route.target + " while every project is public"
			if got := wantStatus(t, what, sightKeyedAs(t, w, login, route.method, route.target, key, map[string]any{}), http.StatusConflict).Body.String(); got != whole {
				t.Errorf("%s = %s, want main's %s", what, got, whole)
			}
		}
	}
	w.hush(t)
	for _, route := range sightClaimRoutes(w) {
		for _, login := range []string{rlsMember, rlsOwner} {
			fresh := uuid.NewString()
			for _, answer := range []struct {
				what, key string
				replay    bool
			}{
				{"fresh refusal", fresh, false},
				{"replay", fresh, true},
				{"replay of the key kept while every project was public", keptWhileSeen[login+"'s "+route.target], true},
			} {
				what := login + "'s " + route.target + " " + answer.what
				response := wantStatus(t, what, sightKeyedAs(t, w, login, route.method, route.target, answer.key, map[string]any{}), http.StatusConflict)
				if replayed(response) != answer.replay {
					t.Errorf("%s: replayed = %t, want %t", what, replayed(response), answer.replay)
				}
				if login == rlsMember {
					requireUnseenRefusal(t, what, response, "ISSUE_CLAIMED", unseen)
				} else if got := response.Body.String(); got != whole {
					t.Errorf("%s = %s, want main's %s", what, got, whole)
				}
			}
		}
	}
	for sent, key := range keptWhileSeen {
		if kept := keptAnswer(t, w, key); kept != whole {
			t.Errorf("the key of %s while every project was public keeps %s, want the refusal it answered: %s", sent, kept, whole)
		}
	}
	if stored := w.text(t, `select claimed_by->'origin'->>'session_title' from issues where key=$1`, w.issue); stored != sightHiddenTitle {
		t.Errorf("stored claim title=%q, want %q", stored, sightHiddenTitle)
	}
}

// sightNoScopeToken is login's personal token holding no scope, minted through the route a person
// mints one on with the project list actorAnswerWorld.readerToken gives a reader: HUSH for alice,
// so her token still sees T once HUSH is private, and none for bob, whose token then does not. The
// token keeps its person's viewer, but with no person scope it has no person's override on a
// release (releaseIssueClaimAs), so its release of a claim a live session holds is refused
// ISSUE_CLAIMED (actorWriteClaimConflict). A row mints it while every project is public, so the
// key it sends then is sent again with the same credential once bob does not see T. readerToken
// is not called for it: it requires that only alice's token sees HUSH and T, which holds only once
// HUSH is private, and the refusals the row reads show what each token sees.
func sightNoScopeToken(t *testing.T, w *actorSightWorld, login string) string {
	t.Helper()
	projects := []string{}
	if login == rlsOwner {
		projects = append(projects, rlsHush)
	}
	token := decodeBody[createAgentTokenResponse](t, w.asOK(t, login, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
		"name": "release-" + uuid.NewString(), "scopes": []string{}, "projects": projects,
	}, http.StatusCreated))
	if token.Token == "" || len(token.Scopes) != 0 || !slices.Equal(token.Projects, projects) {
		t.Fatalf("%s's token scopes=%v projects=%v, want a real token holding no scope and listing %v", login, token.Scopes, token.Projects, projects)
	}
	return token.Token
}

// TestAReleaseRefusalNamesAHiddenHolderAsItsSessionIDAlone (rd-session-sight's refusal row,
// ISSUE_CLAIMED, on the release): T holds OPEN's issue, and the listener answers T live under a
// title of its own. bob and alice release it on DELETE /api/v1 and /api/v2 through a token of
// their own that holds no scope (sightNoScopeToken), naming U, which holds nothing, as the session
// they act for, so each is refused ISSUE_CLAIMED, and the refusal offers the release's own
// alternative, any human's, never a force the release does not have. While every project is
// public each refusal is main's bytes: the listener's title and T's liveness in the words, T's
// stored actor whole. Once bob does not see T, his fresh refusal, its repeat under its key and the
// repeat of his key kept while he saw T each name T by its kind and id alone, in the claim and in
// the words, which still offer any human's release; /api/v2 replays both repeats from their keys,
// and /api/v1, which keys no DELETE, runs each again. alice's answers are main's bytes still, each
// /api/v2 key keeps main's refusal, and the stored claim is the one T made.
func TestAReleaseRefusalNamesAHiddenHolderAsItsSessionIDAlone(t *testing.T) {
	t.Parallel()
	listener, _ := newBroadcastListener(t, `[{"session_id":"`+sightHidden+`","title":"`+sightHiddenLiveTitle+`","state":"live","capabilities":["btw","steer"]}]`)
	w := newActorSightWorldWith(t, rlsServerConfig{envoyURL: listener.URL})
	claimAsSession(t, w, sightHidden, sightHiddenTitle)
	claim := storedIssueClaim(t, w)
	at := claim.At.UTC().Format(time.RFC3339)
	whole := encodedAnswer(t, issueClaimedError{Claim: &claim, Code: "ISSUE_CLAIMED", Error: "session " + sightHidden + " (" + sightHiddenLiveTitle +
		") claimed this issue at " + at + " and is still running; ask that session to release it, or any human can"})
	unseen := "session " + sightHidden + " claimed this issue at " + at + "; ask that session to release it, or any human can"
	tokens := map[string]string{}
	for _, login := range []string{rlsMember, rlsOwner} {
		tokens[login] = sightNoScopeToken(t, w, login)
	}
	releases := []sightClaimRoute{
		{http.MethodDelete, "/api/v1/issues/" + w.issue + "/claim"},
		{http.MethodDelete, "/api/v2/issues/" + w.issue + "/claim"},
	}
	// keyed is whether route keeps an answer under its key: /api/v2's release does, and /api/v1's,
	// which keyedMethod leaves unkeyed, runs each request again.
	keyed := func(route sightClaimRoute) bool { return strings.HasPrefix(route.target, "/api/v2/") }
	release := func(login string, route sightClaimRoute, key string) *httptest.ResponseRecorder {
		t.Helper()
		request := brokerRequest(t, route.method, route.target, map[string]any{"actor": claimActorBody(sightSeen, sightSeenTitle)}, "Bearer "+tokens[login], "")
		request.Header.Set("Idempotency-Key", key)
		return w.serve(t, request)
	}
	keptWhileSeen := map[string]string{}
	var keptKeys []string
	for _, route := range releases {
		for _, login := range []string{rlsMember, rlsOwner} {
			key := uuid.NewString()
			keptWhileSeen[login+"'s "+route.target] = key
			if keyed(route) {
				keptKeys = append(keptKeys, key)
			}
			what := login + "'s release on " + route.target + " while every project is public"
			response := wantStatus(t, what, release(login, route, key), http.StatusConflict)
			if got := response.Body.String(); got != whole || replayed(response) {
				t.Errorf("%s = %s, replayed %t; want main's %s, not replayed", what, got, replayed(response), whole)
			}
		}
	}
	w.hush(t)
	for _, route := range releases {
		for _, login := range []string{rlsMember, rlsOwner} {
			fresh := uuid.NewString()
			if keyed(route) {
				keptKeys = append(keptKeys, fresh)
			}
			for _, answer := range []struct {
				what, key string
				repeat    bool
			}{
				{"fresh refusal", fresh, false},
				{"repeat under its key", fresh, true},
				{"repeat under the key kept while every project was public", keptWhileSeen[login+"'s "+route.target], true},
			} {
				what := login + "'s release on " + route.target + " " + answer.what
				response := wantStatus(t, what, release(login, route, answer.key), http.StatusConflict)
				if want := answer.repeat && keyed(route); replayed(response) != want {
					t.Errorf("%s: replayed = %t, want %t", what, replayed(response), want)
				}
				if login == rlsMember {
					requireUnseenRefusal(t, what, response, "ISSUE_CLAIMED", unseen)
				} else if got := response.Body.String(); got != whole {
					t.Errorf("%s = %s, want main's %s", what, got, whole)
				}
			}
		}
	}
	for _, key := range keptKeys {
		if kept := keptAnswer(t, w, key); kept != whole {
			t.Errorf("key %s keeps %s, want the refusal main answered: %s", key, kept, whole)
		}
	}
	if stored := storedIssueClaim(t, w); encodedAnswer(t, stored) != encodedAnswer(t, claim) {
		t.Errorf("stored claim = %+v, want the claim T made, untouched: %+v", stored, claim)
	}
}

// TestAnUnconfiguredListenerRefusalNamesAHiddenHolderByItsIDAlone (rd-session-sight's refusal row,
// ENVOY_UNAVAILABLE): with no listener configured, a claim of the issue T holds cannot learn
// whether T still works, and is refused 503 naming T. While every project is public, bob's and
// alice's refusals on /api/v1 and /api/v2 are main's bytes, T's stored title in them. Once bob does
// not see T, his refusal names T by its kind and id alone, unkeyed and under a key, which keeps no
// 503 and so runs the claim again; alice's keeps the title, and so does the stored claim.
func TestAnUnconfiguredListenerRefusalNamesAHiddenHolderByItsIDAlone(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	claimAsSession(t, w, sightHidden, sightDelimitedTitle)
	refusal := func(holder string) string {
		return encodedAnswer(t, errorBody{Code: "ENVOY_UNAVAILABLE", Error: "ENVOY_URL is not configured, so Dispatch cannot tell whether " + holder + " is still working"})
	}
	whole := refusal("session " + sightHidden + " (" + sightDelimitedTitle + ")")
	unseen := refusal("session " + sightHidden)
	requireRefusal := func(what string, response *httptest.ResponseRecorder, want string) {
		t.Helper()
		if got := wantStatus(t, what, response, http.StatusServiceUnavailable).Body.String(); got != want {
			t.Errorf("%s = %s, want %s", what, got, want)
		}
	}
	for _, route := range sightClaimRoutes(w) {
		for _, login := range []string{rlsMember, rlsOwner} {
			requireRefusal(login+"'s "+route.target+" while every project is public", w.as(t, login, route.method, route.target, map[string]any{}), whole)
		}
	}
	w.hush(t)
	for _, route := range sightClaimRoutes(w) {
		requireRefusal("alice's "+route.target, w.as(t, rlsOwner, route.method, route.target, map[string]any{}), whole)
		requireRefusal("bob's "+route.target, w.as(t, rlsMember, route.method, route.target, map[string]any{}), unseen)
		key := uuid.NewString()
		for _, attempt := range []string{"first", "second"} {
			what := "bob's " + attempt + " keyed " + route.target
			response := sightKeyedAs(t, w, rlsMember, route.method, route.target, key, map[string]any{})
			requireRefusal(what, response, unseen)
			if replayed(response) {
				t.Errorf("%s was replayed: a key keeps no 503, so the claim runs again", what)
			}
		}
	}
	if stored := w.text(t, `select claimed_by->'origin'->>'session_title' from issues where key=$1`, w.issue); stored != sightDelimitedTitle {
		t.Errorf("stored claim title=%q, want %q", stored, sightDelimitedTitle)
	}
}

// claimContention is TestContendedClaimEndsTheCycleAtTheBound's choreography on an actor sight
// world: a claim of the world's issue, which U holds, is held at each of its two listener lookups
// while alice releases the issue and another session takes it, V and then T, so the claim's
// bounded cycle ends CLAIM_CONTENDED naming T, the holder its last read found. Every other write
// of the choreography is decided without a lookup, a person's release and a claim of a free issue,
// so the lookups the listener counts are the contested claims' alone, two each.
type claimContention struct {
	*actorSightWorld
	lookups  chan int
	releases []func()
	asked    int
}

// newClaimContention is a world whose listener holds both lookups of each of contests claims
// until the choreography lets it go (heldUntilReleased, so a row that fails while a lookup is
// held never leaves it waiting in the listener's cleanup).
func newClaimContention(t *testing.T, contests int) *claimContention {
	t.Helper()
	held := make([]<-chan struct{}, 2*contests)
	c := &claimContention{lookups: make(chan int, len(held)+8), releases: make([]func(), len(held))}
	for index := range held {
		held[index], c.releases[index] = heldUntilReleased(t)
	}
	live := &liveRegistry{}
	live.set(sightSeen, sightMoving, sightHidden)
	listener := claimListener(t, live, func(lookup int) {
		c.lookups <- lookup
		if lookup <= len(held) {
			<-held[lookup-1]
		}
	})
	c.actorSightWorld = newActorSightWorldWith(t, rlsServerConfig{envoyURL: listener.URL})
	return c
}

// contend has U take the issue, sends login's claim of it on route under key, and moves the claim
// at each of that claim's lookups, to V and then to T under title, so the claim ends
// CLAIM_CONTENDED with T holding the issue; it answers what the claim answered.
func (c *claimContention) contend(t *testing.T, login string, route sightClaimRoute, key, title string) *httptest.ResponseRecorder {
	t.Helper()
	release := "/api/v1/issues/" + c.issue + "/claim"
	c.asOK(t, rlsOwner, http.MethodDelete, release, nil, http.StatusOK)
	claimAsSession(t, c.actorSightWorld, sightSeen, sightSeenTitle)
	request := withPerson(brokerRequest(t, route.method, route.target, map[string]any{}, "", ""), login)
	request.Header.Set("Idempotency-Key", key)
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		c.handler.ServeHTTP(response, request)
		answered <- response
	}()
	for _, next := range []struct{ session, title string }{{sightMoving, sightMovingTitle}, {sightHidden, title}} {
		c.asked++
		awaitLookup(t, c.lookups, c.asked)
		c.asOK(t, rlsOwner, http.MethodDelete, release, nil, http.StatusOK)
		claimAsSession(t, c.actorSightWorld, next.session, next.title)
		c.releases[c.asked-1]()
	}
	return testwait.Receive(t, login+"'s contested claim's answer once each of its lookups was let go", answered)
}

// TestAContendedClaimRefusalNamesAHiddenHolderByItsIDAlone (rd-session-sight's refusal row,
// CLAIM_CONTENDED): a claim whose holder changes under both its attempts (claimContention) ends
// CLAIM_CONTENDED naming T, the holder its last read found, under a title that holds both phrases
// that follow a holder's name in a claim refusal. While every project is public, bob's keyed
// refusals on /api/v1 and /api/v2 are main's bytes. Once bob does not see T, his fresh refusal, its
// replay and the replay of his key kept while he saw T name T by its kind and id alone, in the
// claim and in the words, and hold no part of T's title; alice's fresh refusal and its replay are
// main's bytes, and the stored claim and each key keep T's title.
func TestAContendedClaimRefusalNamesAHiddenHolderByItsIDAlone(t *testing.T) {
	t.Parallel()
	c := newClaimContention(t, 6)
	words := func(holder string) string {
		return holder + " holds the claim on " + c.issue +
			" as of this read; it changed twice while this request ran, so nothing was applied — read the issue and try again"
	}
	// mainsRefusal is the refusal main answers of the claim the issue holds now, T's latest.
	mainsRefusal := func() string {
		claim := storedIssueClaim(t, c.actorSightWorld)
		return encodedAnswer(t, issueClaimedError{Claim: &claim, Code: "CLAIM_CONTENDED", Error: words("session " + sightHidden + " (" + sightDelimitedTitle + ")")})
	}
	unseen := words("session " + sightHidden)
	keptWhileSeen := map[string]string{}
	kept := map[string]string{}
	for _, route := range sightClaimRoutes(c.actorSightWorld) {
		key := uuid.NewString()
		keptWhileSeen[route.target] = key
		what := "bob's contested " + route.target + " while every project is public"
		response := wantStatus(t, what, c.contend(t, rlsMember, route, key, sightDelimitedTitle), http.StatusConflict)
		kept[key] = mainsRefusal()
		if got := response.Body.String(); got != kept[key] {
			t.Errorf("%s = %s, want main's %s", what, got, kept[key])
		}
	}
	c.hush(t)
	for _, route := range sightClaimRoutes(c.actorSightWorld) {
		fresh := uuid.NewString()
		what := "bob's contested " + route.target
		requireUnseenRefusal(t, what, wantStatus(t, what, c.contend(t, rlsMember, route, fresh, sightDelimitedTitle), http.StatusConflict), "CLAIM_CONTENDED", unseen)
		for _, replay := range []struct{ what, key string }{
			{"replay", fresh},
			{"replay of the key kept while every project was public", keptWhileSeen[route.target]},
		} {
			what := "bob's " + route.target + " " + replay.what
			response := wantStatus(t, what, sightKeyedAs(t, c.actorSightWorld, rlsMember, route.method, route.target, replay.key, map[string]any{}), http.StatusConflict)
			if !replayed(response) {
				t.Errorf("%s was not replayed", what)
			}
			requireUnseenRefusal(t, what, response, "CLAIM_CONTENDED", unseen)
		}
		alices := uuid.NewString()
		what = "alice's contested " + route.target
		response := wantStatus(t, what, c.contend(t, rlsOwner, route, alices, sightDelimitedTitle), http.StatusConflict)
		kept[alices] = mainsRefusal()
		if got := response.Body.String(); got != kept[alices] {
			t.Errorf("%s = %s, want main's %s", what, got, kept[alices])
		}
		what = "alice's " + route.target + " replay"
		response = wantStatus(t, what, sightKeyedAs(t, c.actorSightWorld, rlsOwner, route.method, route.target, alices, map[string]any{}), http.StatusConflict)
		if got := response.Body.String(); !replayed(response) || got != kept[alices] {
			t.Errorf("%s = %s, replayed %t; want main's %s, replayed", what, got, replayed(response), kept[alices])
		}
	}
	for key, want := range kept {
		if got := keptAnswer(t, c.actorSightWorld, key); got != want {
			t.Errorf("key %s keeps %s, want the refusal it answered: %s", key, got, want)
		}
	}
	if stored := c.text(t, `select claimed_by->'origin'->>'session_title' from issues where key=$1`, c.issue); stored != sightDelimitedTitle {
		t.Errorf("stored claim title=%q, want %q", stored, sightDelimitedTitle)
	}
}

// A refreshed replay reads a RawMessage map assembled from a new message read and
// kept advice. The parent is deleted after the first answer so only the replay
// carries its deletion actor inside the quoted block.
func TestARefreshedKeyedMessageMasksTheActorOfItsDeletedQuote(t *testing.T) {
	t.Parallel()
	w := newActorSightWorld(t)
	parent := decodeBody[model.Message](t, wantStatus(t, "T's message", w.bearer(t, "agent-token", http.MethodPost, "/api/v1/issues/"+w.issue+"/messages", map[string]any{"body": "The quoted post.", "actor": claimActorBody(sightHidden, sightHiddenTitle)}), http.StatusCreated)).ID
	type held struct {
		login, target, key string
		body               map[string]any
	}
	var heldKeys []held
	for _, version := range []string{"v1", "v2"} {
		for _, login := range []string{rlsMember, rlsOwner} {
			h := held{login, "/api/" + version + "/issues/" + w.issue + "/messages", uuid.NewString(), map[string]any{"body": "The reply quotes the parent's block.", "in_reply_to": parent, "in_reply_to_block": "b1"}}
			wantStatus(t, login+"'s first keyed message", sightKeyedAs(t, w, login, http.MethodPost, h.target, h.key, h.body), http.StatusCreated)
			heldKeys = append(heldKeys, h)
		}
	}
	wantStatus(t, "T's message deletion", w.bearer(t, "agent-token", http.MethodDelete, "/api/v1/messages/"+parent, map[string]any{"actor": claimActorBody(sightHidden, sightHiddenTitle)}), http.StatusOK)
	w.hush(t)
	for _, h := range heldKeys {
		response := wantStatus(t, h.login+"'s refreshed replay", sightKeyedAs(t, w, h.login, http.MethodPost, h.target, h.key, h.body), http.StatusCreated)
		var reply struct {
			ReplyBlock struct {
				DeletedBy json.RawMessage `json:"deleted_by"`
			} `json:"reply_block"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &reply); err != nil {
			t.Fatal(err)
		}
		if h.login == rlsMember {
			requireBareActor(t, h.target+" refreshed quote", reply.ReplyBlock.DeletedBy, sightHidden)
		} else if !strings.Contains(string(reply.ReplyBlock.DeletedBy), sightHiddenTitle) {
			t.Errorf("alice's %s refreshed quote lost T's origin: %s", h.target, reply.ReplyBlock.DeletedBy)
		}
	}
}
