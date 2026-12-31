//go:build testhooks

package access_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

const (
	identityTwin = "alicf"
)

type identityRow struct {
	identity  string
	presented string
	person    string
}

// TestAPersonAndTheirProvedSessionAreOneNodeAndSeeOnlyTheirOwn is the identity half of
// the check c-person-graph, the rows its shell driver cannot present: a session
// the server proved a person's, which needs the secrets broker's DPoP-bound token, and a role
// that person's session held, which needs a claim store this pod's fake Envoy does not have.
// Here the session is proved through the server's own broker-token path, with an ES256 key the
// test makes (ciphertokentest.NewCaller), and the role's holder comes from a claim store the
// outbox is handed (outbox.Deps.RoleClaims), so both rows are written through the real paths.
//
// The test carries its own table of identities, each row naming the person it must resolve to
// before anything is read, and reads every row back through the server:
//
//   - a login in mixed case, the same login with spaces around it, the raw actor id a record of
//     that person stored, the session the server proved theirs and the role that session held
//     all answer one person node, with the alias hanging off it;
//   - two logins one character apart, and two personal tokens of one deployment held by two
//     people, answer two person nodes;
//   - an actor that merely claims another person's session earns no alias;
//   - the role's held_by tuple names the proved session, the session hangs under the role and
//     the role's page under the role, and a delivery to the role ends at the role and on no
//     person's page;
//   - a delivery to the person's proved session reaches that person's page and count, and
//     neither the page nor the count of the person one character away.
//
// If this test fails because it is brittle, delete it.
func TestAPersonAndTheirProvedSessionAreOneNodeAndSeeOnlyTheirOwn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	table := []identityRow{
		{"a login in mixed case", "AlIcE", apitest.BrokerTestPerson},
		{"the same login with spaces around it", "  alice  ", apitest.BrokerTestPerson},
		{"a raw actor id of that person", "the author a record of hers stored", apitest.BrokerTestPerson},
		{"a session the server proved theirs", apitest.BrokerTestSession, apitest.BrokerTestPerson},
		{"a role that person held", apitest.IdentityRole, apitest.BrokerTestPerson},
		{"a login one character from hers", identityTwin, identityTwin},
		{"her personal token", "the token alice holds", apitest.BrokerTestPerson},
		{"another person's personal token", "the token alicf holds", identityTwin},
	}

	rig := newIdentityRig(t)
	caller := testserver.NewBrokerCaller(t)
	const token = "a-token-proving-alices-session"
	rig.Broker.Says(token, apitest.LiveNamedToken(caller.Jkt))
	issue := rig.SeedRoutedIssue(t)

	proved := rig.Created(t, "the proved session's comment", rig.Serve(caller.Presenting(t, http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", token, map[string]any{"body": "Written by the session the broker proved."})))
	if _, found, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, rig.Database.Pool, graphstore.KindPerson, apitest.BrokerTestPerson); err != nil || !found {
		t.Fatalf("the store holds no person node of %s once her proved session has written (%v), so her page would answer what a login nobody holds by the earlier rule too", apitest.BrokerTestPerson, err)
	}
	early := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?person="+apitest.BrokerTestPerson, nil, identityTwin)
	nobody := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?person=a-login-nobody-holds", nil, identityTwin)
	if listed := apitest.DecodeBody[personNodesPage](t, nobody); nobody.Code != http.StatusOK || listed.Total != 0 || len(listed.Items) != 0 {
		t.Fatalf("a login nobody holds answers %d %s, want 200 with no row, so the comparison proves nothing", nobody.Code, nobody.Body.String())
	}
	if early.Code != nobody.Code || early.Body.String() != nobody.Body.String() ||
		early.Header().Get("Content-Type") != nobody.Header().Get("Content-Type") {
		t.Fatalf("%s reading %s's page once only %s's proved session has written: status=%d body=%s, want what a login nobody holds answers, status=%d body=%s",
			identityTwin, apitest.BrokerTestPerson, apitest.BrokerTestPerson, early.Code, early.Body.String(), nobody.Code, nobody.Body.String())
	}
	kept := testserver.SeedAuthorOnlyComment(t, rig.Database, issue, model.Actor{Kind: "user", ID: apitest.BrokerTestPerson}, "Kept by the person herself.")
	if own := personNodesOf(t, rig, apitest.BrokerTestPerson, apitest.BrokerTestPerson); own.Total != 1 || !own.lists(kept) {
		t.Fatalf("%s reading her own page once she keeps a comment: %+v, want that comment alone", apitest.BrokerTestPerson, own)
	}
	if hidden := personNodesOf(t, rig, apitest.BrokerTestPerson, identityTwin); hidden.Total != 0 || len(hidden.Items) != 0 {
		t.Fatalf("%s reading %s's page once she keeps a comment: %+v, want no row", identityTwin, apitest.BrokerTestPerson, hidden)
	}
	byPerson := rig.Created(t, "the person's comment", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Written by the person herself."}, apitest.BrokerTestPerson))
	byTwin := rig.Created(t, "the twin's comment", apitest.DispatchRequest(t, rig.Handler, http.MethodPost,
		"/api/v1/issues/"+issue+"/comments", map[string]any{"body": "Written by the login one character away."}, identityTwin))
	tokens := map[string]string{
		"the token alice holds": testserver.PersonalTokenOwnedBy(t, rig.Database, apitest.BrokerTestPerson, model.Scopes...),
		"the token alicf holds": testserver.PersonalTokenOwnedBy(t, rig.Database, identityTwin, model.Scopes...),
	}
	tokenSessions := map[string]string{"the token alice holds": "ses-of-alices-token", "the token alicf holds": "ses-of-alicfs-token"}
	tokenComments := map[string]string{}
	for presented, credential := range tokens {
		tokenComments[presented] = rig.Created(t, "a comment under "+presented, apitest.BearerTokenRequest(t, rig.Handler, http.MethodPost,
			"/api/v1/issues/"+issue+"/comments", credential, map[string]any{
				"body": "Written under " + presented + ".", "actor": map[string]any{"kind": "session", "id": tokenSessions[presented]},
			}))
	}
	claimed := apitest.BearerTokenRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", tokens["the token alicf holds"], map[string]any{
		"body": "Written as a session alicf does not own.", "actor": map[string]any{"kind": "session", "id": apitest.BrokerTestSession},
	})
	if claimed.Code != http.StatusForbidden || !strings.Contains(claimed.Body.String(), "ACTOR_SESSION_MISMATCH") {
		t.Fatalf("%s's token naming %s's proved session: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH",
			identityTwin, apitest.BrokerTestPerson, claimed.Code, claimed.Body.String())
	}
	rig.Publish(t, issue)

	pagePerson := func(presented string) string {
		t.Helper()
		page := personNodesOf(t, rig, presented, apitest.BrokerTestPerson)
		switch hers, twins := page.lists(byPerson), page.lists(byTwin); {
		case hers && !twins:
			return apitest.BrokerTestPerson
		case twins && !hers:
			return identityTwin
		}
		t.Fatalf("the page of %q lists %+v, want the comment of one of %s and %s", presented, page.Items, apitest.BrokerTestPerson, identityTwin)
		return ""
	}
	resolve := func(row identityRow) string {
		t.Helper()
		switch row.identity {
		case "a login in mixed case", "the same login with spaces around it", "a login one character from hers":
			return pagePerson(row.presented)
		case "a raw actor id of that person":
			stored := rig.StoredAuthor(t, byPerson)
			if stored.ID == "" {
				t.Fatalf("the person's comment stored no actor id: %+v", stored)
			}
			return pagePerson(stored.ID)
		case "a session the server proved theirs":
			return rig.AliasOf(t, row.presented)
		case "a role that person held":
			held := rig.CurrentOut(t, graphstore.KindRole, row.presented, graphstore.TupleHeldBy)
			if len(held) != 1 || held[0].ToKind != graphstore.KindSession {
				t.Fatalf("the role %s is held by %+v, want one session", row.presented, held)
			}
			return rig.AliasOf(t, held[0].ToID)
		default:
			stored := rig.StoredAuthor(t, tokenComments[row.presented])
			if stored.Kind != "session" || stored.ID != tokenSessions[row.presented] || stored.Owner == nil {
				t.Fatalf("the comment written under %s stored %+v, want its session and the person the token proved", row.presented, stored)
			}
			return pagePerson(*stored.Owner)
		}
	}
	resolved := map[string]string{}
	for _, row := range table {
		got := resolve(row)
		resolved[row.identity] = got
		if got != row.person {
			t.Errorf("%s (%q) resolves to person %q, and the table says %q", row.identity, row.presented, got, row.person)
		}
	}

	var people int
	if err := rig.Database.Pool.QueryRow(ctx, `
		select count(*) from graph_nodes where kind = $1 and lower(btrim(id)) = $2
	`, graphstore.KindPerson, apitest.BrokerTestPerson).Scan(&people); err != nil {
		t.Fatalf("count the person nodes of %s: %v", apitest.BrokerTestPerson, err)
	}
	if people != 1 {
		t.Errorf("the store holds %d person nodes spelling %s, want the one every spelling of her resolves to", people, apitest.BrokerTestPerson)
	}
	aliases := rig.CurrentIn(t, graphstore.KindPerson, apitest.BrokerTestPerson, graphstore.TupleAliasOf)
	if !slices.ContainsFunc(aliases, func(alias graphstore.Tuple) bool {
		return alias.FromKind == graphstore.KindSession && alias.FromID == apitest.BrokerTestSession
	}) {
		t.Errorf("the person node %s carries the aliases %+v, want the session the server proved hers", apitest.BrokerTestPerson, aliases)
	}
	for _, apart := range [][2]string{
		{"a login in mixed case", "a login one character from hers"},
		{"her personal token", "another person's personal token"},
	} {
		if resolved[apart[0]] == resolved[apart[1]] {
			t.Errorf("%s and %s answer one person node %q, want two", apart[0], apart[1], resolved[apart[0]])
		}
	}
	for _, person := range []string{apitest.BrokerTestPerson, identityTwin} {
		if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, rig.Database.Pool, graphstore.KindPerson, person); err != nil || !held {
			t.Errorf("the store holds no person node %s (err %v)", person, err)
		}
	}

	if sessionAliases := rig.CurrentOut(t, graphstore.KindSession, apitest.BrokerTestSession, graphstore.TupleAliasOf); len(sessionAliases) != 1 ||
		sessionAliases[0].ToID != apitest.BrokerTestPerson {
		t.Errorf("the proved session is an alias of %+v, want of %s alone after %s's token named it and was refused",
			sessionAliases, apitest.BrokerTestPerson, identityTwin)
	}
	if twinAliases := rig.CurrentIn(t, graphstore.KindPerson, identityTwin, graphstore.TupleAliasOf); len(twinAliases) != 0 {
		t.Errorf("%s, who only claimed a session, carries the aliases %+v", identityTwin, twinAliases)
	}

	if held := rig.CurrentOut(t, graphstore.KindRole, apitest.IdentityRole, graphstore.TupleHeldBy); len(held) != 1 || held[0].ToID != apitest.BrokerTestSession {
		t.Errorf("the role is held by %+v, want the proved session %s", held, apitest.BrokerTestSession)
	}
	if parts := rig.CurrentOut(t, graphstore.KindSession, apitest.BrokerTestSession, graphstore.TuplePartOf); !slices.ContainsFunc(parts,
		func(part graphstore.Tuple) bool {
			return part.ToKind == graphstore.KindRole && part.ToID == apitest.IdentityRole
		}) {
		t.Errorf("the proved session is part of %+v, want the role it claimed", parts)
	}
	if parts := rig.CurrentOut(t, graphstore.KindPage, graphstore.RolePageID(apitest.IdentityRole), graphstore.TuplePartOf); len(parts) != 1 ||
		parts[0].ToKind != graphstore.KindRole || parts[0].ToID != apitest.IdentityRole {
		t.Errorf("the role's page hangs under %+v, want the role", parts)
	}
	for _, kind := range []string{graphstore.KindRole, graphstore.KindPage} {
		id := apitest.IdentityRole
		if kind == graphstore.KindPage {
			id = graphstore.RolePageID(apitest.IdentityRole)
		}
		if _, held, err := graphstore.ReadNode[graphstore.NoAttributes](ctx, rig.Database.Pool, kind, id); err != nil || !held {
			t.Errorf("the store holds no %s node %s (err %v)", kind, id, err)
		}
	}
	delivered := rig.CurrentOut(t, graphstore.KindComment, byTwin, graphstore.TupleDeliveredTo)
	if len(delivered) == 0 {
		t.Fatalf("the twin's comment on an issue routed to the role was delivered nowhere, so the role's delivery proves nothing")
	}
	for _, to := range delivered {
		if to.ToKind != graphstore.KindRole || to.ToID != apitest.IdentityRole {
			t.Errorf("the twin's comment was delivered to %s %s, want the role and no person or session", to.ToKind, to.ToID)
		}
	}

	before := map[string]personNodesPage{
		apitest.BrokerTestPerson: personNodesOf(t, rig, apitest.BrokerTestPerson, apitest.BrokerTestPerson),
		identityTwin:             personNodesOf(t, rig, identityTwin, identityTwin),
	}
	if before[apitest.BrokerTestPerson].lists(byTwin) || before[apitest.BrokerTestPerson].lists(proved) {
		t.Errorf("her page holds a comment delivered to the role or written by her session, which ends at the role and at the session: %+v",
			before[apitest.BrokerTestPerson].Items)
	}
	mention := apitest.DecodeMentionedComment(t, apitest.DispatchRequest(t, rig.Handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
		"body": "For her agent.", "mentions": []map[string]any{{"target": "session:" + apitest.BrokerTestSession}},
	}, "bob"))
	testserver.RelaySeededIntents(t, testserver.DirectServer(rig.Deps), rig.Database, mention.ID)
	attempts := testserver.SettledCommentDeliveries(t, rig.Database, mention.ID)
	if !slices.ContainsFunc(attempts, func(attempt model.CommentDelivery) bool {
		return attempt.SessionID != nil && *attempt.SessionID == apitest.BrokerTestSession && attempt.State == model.DeliveryStateSent
	}) {
		t.Fatalf("the mention of the proved session settled %+v, want one attempt sent to it", attempts)
	}
	rig.Publish(t, issue)
	after := map[string]personNodesPage{
		apitest.BrokerTestPerson: personNodesOf(t, rig, apitest.BrokerTestPerson, apitest.BrokerTestPerson),
		identityTwin:             personNodesOf(t, rig, identityTwin, identityTwin),
	}
	if !slices.ContainsFunc(after[apitest.BrokerTestPerson].Items, func(row core.PersonNodeForTest) bool {
		return row.ID == mention.ID && slices.Contains(row.Relations, graphstore.TupleDeliveredTo)
	}) {
		t.Errorf("her page after the delivery to her proved session is %+v, want the comment as delivered", after[apitest.BrokerTestPerson].Items)
	}
	if got, want := after[apitest.BrokerTestPerson].Total, before[apitest.BrokerTestPerson].Total+1; got != want {
		t.Errorf("her count reads %d after the delivery to her proved session, want %d", got, want)
	}
	if after[identityTwin].lists(mention.ID) {
		t.Errorf("the page of %s holds the delivery to %s's session: %+v", identityTwin, apitest.BrokerTestPerson, after[identityTwin].Items)
	}
	if got, want := after[identityTwin].Total, before[identityTwin].Total; got != want {
		t.Errorf("the count of %s reads %d after a delivery to %s's session, and %d before it", identityTwin, got, apitest.BrokerTestPerson, want)
	}
}

type personNodesPage struct {
	core.PageForTest[core.PersonNodeForTest]
}

func (page personNodesPage) lists(id string) bool {
	return slices.ContainsFunc(page.Items, func(row core.PersonNodeForTest) bool { return row.ID == id })
}

func personNodesOf(t *testing.T, rig *testserver.IdentityRig, person, reader string) personNodesPage {
	t.Helper()
	response := apitest.DispatchRequest(t, rig.Handler, http.MethodGet, "/api/v2/nodes?person="+url.QueryEscape(person), nil, reader)
	if response.Code != http.StatusOK {
		t.Fatalf("read the page of %q as %s: status=%d body=%s", person, reader, response.Code, response.Body.String())
	}
	return apitest.DecodeBody[personNodesPage](t, response)
}

func newIdentityRig(t *testing.T) *testserver.IdentityRig {
	t.Helper()
	const sessions = `[{"session_id":"` + apitest.BrokerTestSession + `","title":"alice's agent","capabilities":["btw","steer"]}]`
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/registry/"+apitest.BrokerTestSession:
			apitest.WriteSessionRecord(t, w, sessions, apitest.BrokerTestSession)
		case r.Method == http.MethodGet && r.URL.Path == "/v1/sessions":
			_, _ = w.Write([]byte(sessions))
		case r.Method == http.MethodPost && r.URL.Path == "/v1/messages/send":
			_, _ = w.Write([]byte(`{"event_id":"identity-envelope","recipient":"` + apitest.BrokerTestSession + `"}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	testcleanup.Add(t, listener.Close)
	return testserver.NewIdentityRigOn(t, listener.URL)
}
