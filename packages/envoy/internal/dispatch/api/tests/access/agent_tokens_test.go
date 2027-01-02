//go:build testhooks

package access_test

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/access"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestAgentTokensArePrivateRevocableAndAttributeSessionWrites(t *testing.T) {
	t.Parallel()
	handler := testserver.NewTestHandler(t)

	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "TEST", "name": "Test project",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	issueResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "TEST", "title": "Token attribution",
	}, "alice")
	if issueResponse.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", issueResponse.Code, issueResponse.Body.String())
	}
	for _, test := range []struct {
		name   string
		method string
		path   string
		body   any
	}{
		{name: "list", method: http.MethodGet, path: "/api/v2/me/agent-tokens"},
		{name: "mint", method: http.MethodPost, path: "/api/v2/me/agent-tokens", body: map[string]string{"name": "agent"}},
		{name: "revoke", method: http.MethodDelete, path: "/api/v2/me/agent-tokens/00000000-0000-0000-0000-000000000000"},
	} {
		t.Run("the shared token cannot "+test.name, func(t *testing.T) {
			response := apitest.AgentRequest(t, handler, test.method, test.path, test.body, "agent-token")
			if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"code":"`+apicode.OAuthScopeRequired.Name()+`"`) {
				t.Fatalf("%s agent token endpoint: status=%d body=%s, want 403 %s", test.name, response.Code, response.Body.String(), apicode.OAuthScopeRequired.Name())
			}
		})
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, issueResponse)

	mintedResponse := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]string{
		"name": "architect",
	}, "alice")
	if mintedResponse.Code != http.StatusCreated {
		t.Fatalf("mint agent token: status=%d body=%s", mintedResponse.Code, mintedResponse.Body.String())
	}
	minted := apitest.DecodeBody[apitest.AgentTokenResponse](t, mintedResponse)
	if !strings.HasPrefix(minted.Token, "dsp_") || len(minted.Token) != len("dsp_")+43 {
		t.Fatalf("minted token = %q, want dsp_ plus 43 base64url characters", minted.Token)
	}
	if minted.ID == "" || minted.Name != "architect" || minted.Prefix != minted.Token[len("dsp_"):len("dsp_")+8] || minted.CreatedAt.IsZero() || minted.LastUsedAt != nil || minted.RevokedAt != nil {
		t.Fatalf("minted token row = %#v", minted)
	}

	aliceTokens := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, "alice")
	if aliceTokens.Code != http.StatusOK {
		t.Fatalf("list alice agent tokens: status=%d body=%s", aliceTokens.Code, aliceTokens.Body.String())
	}
	listed := tokenRowsOf(t, "/api/v2", aliceTokens)
	if len(listed) != 1 || listed[0].ID != minted.ID || listed[0].Name != "architect" || listed[0].Prefix != minted.Prefix {
		t.Fatalf("alice agent tokens = %#v", listed)
	}

	bobTokens := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, "bob")
	if bobTokens.Code != http.StatusOK {
		t.Fatalf("list bob agent tokens: status=%d body=%s", bobTokens.Code, bobTokens.Body.String())
	}
	if got := tokenRowsOf(t, "/api/v2", bobTokens); len(got) != 0 {
		t.Fatalf("bob agent tokens = %#v, want none", got)
	}

	bobRevoke := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/agent-tokens/"+minted.ID, nil, "bob")
	if bobRevoke.Code != http.StatusNotFound {
		t.Fatalf("bob revokes alice token: status=%d body=%s", bobRevoke.Code, bobRevoke.Body.String())
	}

	askResponse := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Which option?",
		"actor": map[string]any{
			"kind": "session", "id": "architect-session", "owner": "mallory",
		},
	}, minted.Token)
	if askResponse.Code != http.StatusCreated {
		t.Fatalf("create ask with personal token: status=%d body=%s", askResponse.Code, askResponse.Body.String())
	}
	ask := apitest.DecodeBody[struct {
		Author struct {
			Kind  string  `json:"kind"`
			ID    string  `json:"id"`
			Owner *string `json:"owner"`
		} `json:"author"`
	}](t, askResponse)
	if ask.Author.Kind != "session" || ask.Author.ID != "architect-session" || ask.Author.Owner == nil || *ask.Author.Owner != "alice" {
		t.Fatalf("personal-token ask author = %#v, want session owned by alice", ask.Author)
	}

	usedTokens := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, "alice")
	used := tokenRowsOf(t, "/api/v2", usedTokens)
	if len(used) != 1 || used[0].LastUsedAt == nil {
		t.Fatalf("personal-token use did not record last_used_at: %#v", used)
	}
	firstUsedAt := *used[0].LastUsedAt
	if response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/issues/"+issue.Key, nil, minted.Token); response.Code != http.StatusOK {
		t.Fatalf("read with personal token: status=%d body=%s", response.Code, response.Body.String())
	}
	usedTokens = apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, "alice")
	used = tokenRowsOf(t, "/api/v2", usedTokens)
	if len(used) != 1 || used[0].LastUsedAt == nil || !used[0].LastUsedAt.Equal(firstUsedAt) {
		t.Fatalf("last_used_at updated more than once per minute: first=%s second=%v", firstUsedAt, used)
	}

	own := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, minted.Token)
	if own.Code != http.StatusOK {
		t.Fatalf("list alice's tokens with her own token: status=%d body=%s", own.Code, own.Body.String())
	}
	if got := tokenRowsOf(t, "/api/v2", own); len(got) != 1 || got[0].ID != minted.ID {
		t.Fatalf("alice's own token listed %#v, want the row her browser lists", got)
	}

	sharedAsk := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Does shared fallback work?",
		"actor": map[string]any{
			"kind": "session", "id": "shared-session", "owner": "mallory",
		},
	}, "agent-token")
	if sharedAsk.Code != http.StatusCreated {
		t.Fatalf("create ask with shared token: status=%d body=%s", sharedAsk.Code, sharedAsk.Body.String())
	}
	shared := apitest.DecodeBody[struct {
		Author struct {
			Owner *string `json:"owner"`
		} `json:"author"`
	}](t, sharedAsk)
	if shared.Author.Owner != nil {
		t.Fatalf("shared-token ask owner = %q, want absent", *shared.Author.Owner)
	}

	for attempt := 1; attempt <= 2; attempt++ {
		revoked := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/agent-tokens/"+minted.ID, nil, "alice")
		if revoked.Code != http.StatusNoContent {
			t.Fatalf("revoke token attempt %d: status=%d body=%s", attempt, revoked.Code, revoked.Body.String())
		}
	}
	revokedTokens := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, "alice")
	if got := tokenRowsOf(t, "/api/v2", revokedTokens); len(got) != 1 || got[0].RevokedAt == nil {
		t.Fatalf("revoked agent token list = %#v", got)
	}

	denied := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "This must not be created.",
		"actor":    map[string]string{"kind": "session", "id": "architect-session"},
	}, minted.Token)
	if denied.Code != http.StatusUnauthorized || !strings.Contains(denied.Body.String(), `"code":"TOKEN_REVOKED"`) {
		t.Fatalf("revoked token write: status=%d body=%s", denied.Code, denied.Body.String())
	}
}

func TestAKeyedTokenMintKeepsNoPlaintextAndMintsOnce(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	mint := func() *httptest.ResponseRecorder {
		t.Helper()
		return apitest.KeyedRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]string{"name": "laptop"}, "alice", "mint-1")
	}
	first := mint()
	if first.Code != http.StatusCreated {
		t.Fatalf("mint: status=%d body=%s", first.Code, first.Body.String())
	}
	token := apitest.DecodeBody[apitest.AgentTokenResponse](t, first).Token
	if !strings.HasPrefix(token, "dsp_") {
		t.Fatalf("the mint answered no token: %s", first.Body.String())
	}
	var held int
	if err := database.Pool.QueryRow(context.Background(), `
		select count(*) from request_keys
		where position(convert_to($1, 'UTF8') in coalesce(response, ''::bytea)) > 0
		   or position($1 in coalesce(recovery::text, '')) > 0
	`, token).Scan(&held); err != nil {
		t.Fatalf("search the keys for the token: %v", err)
	}
	if held != 0 {
		t.Fatal("request_keys holds the minted token's plaintext")
	}

	for _, repeat := range []string{"at once", "after the lease"} {
		if repeat == "after the lease" {
			if _, err := database.Pool.Exec(context.Background(),
				`update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key = 'mint-1'`); err != nil {
				t.Fatal(err)
			}
		}
		again := mint()
		if code := apitest.DecodeBody[struct {
			Code string `json:"code"`
		}](t, again).Code; again.Code != http.StatusConflict || code != contracts.IdempotencyKeyCommitted ||
			strings.Contains(again.Body.String(), token) {
			t.Fatalf("a repeat %s: status=%d body=%s, want 409 %s without the token", repeat, again.Code, again.Body.String(), contracts.IdempotencyKeyCommitted)
		}
	}
	var tokens int
	if err := database.Pool.QueryRow(context.Background(), `select count(*) from agent_tokens where name = 'laptop'`).Scan(&tokens); err != nil {
		t.Fatal(err)
	}
	if tokens != 1 {
		t.Fatalf("%d tokens minted, want one", tokens)
	}
}

func mintAsTheReleaseBefore(t *testing.T, database *store.Store, owner, name string, scopes []string) apitest.AgentTokenResponse {
	t.Helper()
	plaintext := auth.RandomToken(access.PersonalAgentTokenPrefix, 32)
	hash := sha256.Sum256([]byte(plaintext))
	minted := apitest.AgentTokenResponse{Name: name, Token: plaintext}
	if err := database.Pool.QueryRow(context.Background(), `insert into agent_read_tokens (owner, name, token_hash, prefix, scopes)
		values ($1, $2, $3, $4, $5)
		returning id::text, prefix, scopes, created_at, expires_at
	`, owner, name, hash[:], plaintext[len(access.PersonalAgentTokenPrefix):][:access.AgentTokenPrefixLengthForTest], scopes,
	).Scan(&minted.ID, &minted.Prefix, &minted.Scopes, &minted.CreatedAt, &minted.ExpiresAt); err != nil {
		t.Fatalf("make a read-only token as the release before does: %v", err)
	}
	return minted
}

func mintReader(t *testing.T, handler http.Handler, database *store.Store, older bool, name string, scopes []string) apitest.AgentTokenResponse {
	t.Helper()
	if older {
		return mintAsTheReleaseBefore(t, database, "alice", name, scopes)
	}
	return apitest.MintPersonalToken(t, handler, "alice", name, scopes)
}

const readTokensMoveVersion = 20270102031500

func TestTheReadOnlyTokensMoveToAgentTokens(t *testing.T) {
	t.Parallel()
	database := storetest.OpenThroughMigration(t, storetest.MigrationBefore(t, readTokensMoveVersion))
	apitest.SeedExec(t, database, "make the tokens that stand before the migration", `
		with writing as (
			insert into agent_tokens (owner, name, token_hash, prefix, scopes, projects)
			values ('alice', 'writer', '\x01', 'writerwr', '{person,approve}', '{ONE}')
		)
		insert into agent_read_tokens (owner, name, token_hash, prefix, scopes, created_at, last_used_at, revoked_at, revoked_by, expires_at) values
			('alice', 'unused', '\x02', 'unusedun', '{read}', '2026-11-01', null, null, null, '2027-01-20'),
			('bob', 'revoked', '\x03', 'revokedr', '{read,person}', '2026-11-02', '2026-12-01', '2026-12-02', 'carol', '2027-02-01')`)
	tokens := func(where string) (rows string) {
		t.Helper()
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(jsonb_agg(to_jsonb(t) - 'projects' order by name)::text, 'none') from `+where).Scan(&rows); err != nil {
			t.Fatalf("read %s: %v", where, err)
		}
		return rows
	}
	readOnly, writing := tokens("agent_read_tokens t"), tokens("agent_tokens t")
	if err := storetest.MigrateThrough(t.Context(), database, readTokensMoveVersion); err != nil {
		t.Fatalf("run the migration: %v", err)
	}
	if moved := tokens("agent_tokens t where 'read' = any(scopes)"); moved != readOnly {
		t.Errorf("the read-only tokens are\n%s\nafter the move, want them as they stood\n%s", moved, readOnly)
	}
	if kept := tokens("agent_tokens t where 'read' <> all(scopes)"); kept != writing {
		t.Errorf("the writing token is\n%s\nafter the move, want it as it stood\n%s", kept, writing)
	}
	if left := tokens("agent_read_tokens t"); left != "none" {
		t.Errorf("agent_read_tokens still holds %s", left)
	}
}

func TestTheDatabaseTakesTheScopesThatAMintTakes(t *testing.T) {
	t.Parallel()
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{IssueCreateScope: true})
	words := append(slices.Clone(model.Scopes), model.ScopeRead)
	rows := make([]storetest.CheckRow, 0, 1<<len(words)+1)
	for set := range 1 << len(words) {
		scopes := []string{}
		for i, word := range words {
			if set&(1<<i) != 0 {
				scopes = append(scopes, word)
			}
		}
		name := "holds " + strings.Join(scopes, " ")
		minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": name, "scopes": scopes}, "alice")
		if minted.Code != http.StatusCreated && minted.Code != http.StatusBadRequest {
			t.Fatalf("mint a token that %s: status=%d body=%s", name, minted.Code, minted.Body.String())
		}
		rows = append(rows, storetest.CheckRow{
			Name: name, Values: map[string]any{"scopes": scopes, "projects": []string{}}, Go: minted.Code == http.StatusCreated,
		})
	}
	storetest.HoldCheckRows(t, database, "agent_tokens_scopes_check", append(rows, storetest.CheckRow{
		Name: "a read-only token that lists a project", Values: map[string]any{"scopes": []string{model.ScopeRead}, "projects": []string{"ONE"}},
	}))
}

type tokenWhoami struct {
	Kind   string          `json:"kind"`
	Person *string         `json:"person"`
	Scopes []string        `json:"scopes"`
	Cut    json.RawMessage `json:"cut"`
}

func listedScopes(t *testing.T, handler http.Handler, login string) [][]string {
	t.Helper()
	response := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, login)
	if response.Code != http.StatusOK {
		t.Fatalf("list %s's tokens: status=%d body=%s", login, response.Code, response.Body.String())
	}
	var listed [][]string
	for _, row := range tokenRowsOf(t, "/api/v2", response) {
		listed = append(listed, append([]string{row.Name}, row.Scopes...))
	}
	return listed
}

func TestAPersonalTokenMayHoldReadBesidePersonOrAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "READ", "name": "Reading",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "READ", "title": "An issue a read-only token reads",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key
	writer := apitest.MintPersonalToken(t, handler, "alice", "writer", []string{model.ScopePerson})

	for _, scopes := range [][]string{
		{model.ScopeRead, model.ScopeApprove},
		{model.ScopeRead, model.ScopePerson, model.ScopeApprove},
	} {
		refused := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens",
			map[string]any{"name": "refused", "scopes": scopes}, "alice")
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, refused); refused.Code != http.StatusBadRequest || refusal.Code != apicode.TokenScopesInput.Name() {
			t.Fatalf("mint a token holding %v: status=%d body=%s, want 400 %s", scopes, refused.Code, refused.Body.String(), apicode.TokenScopesInput.Name())
		}
	}

	const comment = "Written under a token that may only read."
	for _, reader := range []struct {
		name   string
		scopes []string
		whoami []string
		inbox  int
		older  bool
	}{
		{name: "reader", scopes: []string{model.ScopeRead}, whoami: []string{model.ScopeRead}, inbox: http.StatusForbidden},
		{name: "person-reader", scopes: []string{model.ScopeRead, model.ScopePerson}, whoami: []string{model.ScopePerson, model.ScopeRead}, inbox: http.StatusOK},
		{name: "older-reader", scopes: []string{model.ScopeRead}, whoami: []string{model.ScopeRead}, inbox: http.StatusForbidden, older: true},
		{name: "older-person-reader", scopes: []string{model.ScopeRead, model.ScopePerson}, whoami: []string{model.ScopePerson, model.ScopeRead}, inbox: http.StatusOK, older: true},
	} {
		minted := mintReader(t, handler, database, reader.older, reader.name, reader.scopes)
		if !strings.HasPrefix(minted.Token, "dsp_") || len(minted.Token) != len("dsp_")+43 ||
			minted.Prefix != minted.Token[len("dsp_"):len("dsp_")+access.AgentTokenPrefixLengthForTest] {
			t.Fatalf("%s: minted %q with prefix %q, want dsp_ plus 43 base64url characters, as every personal token", reader.name, minted.Token, minted.Prefix)
		}
		if !slices.Equal(minted.Scopes, reader.scopes) {
			t.Fatalf("%s: the mint answered scopes %v, want %v", reader.name, minted.Scopes, reader.scopes)
		}

		whoami := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, minted.Token)
		if whoami.Code != http.StatusOK {
			t.Fatalf("%s: whoami: status=%d body=%s", reader.name, whoami.Code, whoami.Body.String())
		}
		who := apitest.DecodeBody[tokenWhoami](t, whoami)
		if who.Kind != "agent" || who.Person == nil || *who.Person != "alice" || !slices.Equal(who.Scopes, reader.whoami) || string(who.Cut) != "null" {
			t.Fatalf("%s: whoami = %s, want an agent of alice's holding %v and no cut", reader.name, whoami.Body.String(), reader.whoami)
		}

		written := apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue+"/comments", map[string]any{
			"body": comment, "actor": map[string]string{"kind": "session", "id": "session-of-" + reader.name},
		}, minted.Token)
		if refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, written); written.Code != http.StatusForbidden || refusal.Code != contracts.DispatchReadOnlyToken {
			t.Fatalf("%s: a comment: status=%d body=%s, want 403 %s", reader.name, written.Code, written.Body.String(), contracts.DispatchReadOnlyToken)
		}

		inbox := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/inbox", nil, minted.Token)
		if inbox.Code != reader.inbox {
			t.Fatalf("%s: the inbox: status=%d body=%s, want %d", reader.name, inbox.Code, inbox.Body.String(), reader.inbox)
		}
		if reader.inbox == http.StatusForbidden && apitest.GateRefusalOf(inbox).Code != apicode.OAuthScopeRequired.V1Name() {
			t.Fatalf("%s: the inbox refused %s, want %s: the token holds no person", reader.name, inbox.Body.String(), apicode.OAuthScopeRequired.V1Name())
		}
	}

	var comments, refused, left int
	if err := database.Pool.QueryRow(context.Background(), `
		select (select count(*) from comments where body = $1),
		       (select count(*) from agent_tokens where name = 'refused'), (select count(*) from agent_read_tokens)
	`, comment).Scan(&comments, &refused, &left); err != nil {
		t.Fatalf("count the comments and the refused tokens: %v", err)
	}
	if left != 0 {
		t.Errorf("agent_read_tokens keeps %d of the tokens that the release before makes, want none", left)
	}
	if comments != 0 || refused != 0 {
		t.Fatalf("the store holds %d comments a read-only token sent and %d tokens a refused mint made, want none", comments, refused)
	}
	want := [][]string{
		{"older-person-reader", model.ScopeRead, model.ScopePerson}, {"older-reader", model.ScopeRead},
		{"person-reader", model.ScopeRead, model.ScopePerson}, {"reader", model.ScopeRead}, {"writer", model.ScopePerson},
	}
	if listed := listedScopes(t, handler, "alice"); !slices.EqualFunc(listed, want, slices.Equal) {
		t.Fatalf("alice's tokens are listed %v, want %v: newest first, each once with its scopes", listed, want)
	}
}

func TestAnExistingTokenCannotBeChangedToRead(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	writer := apitest.MintPersonalToken(t, handler, "alice", "writer", []string{model.ScopePerson})
	reader := apitest.MintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeRead, model.ScopePerson})
	older := mintAsTheReleaseBefore(t, database, "alice", "older", []string{model.ScopeRead, model.ScopePerson})
	patch := func(login, id string, scopes []string) *httptest.ResponseRecorder {
		t.Helper()
		return apitest.DispatchRequest(t, handler, http.MethodPatch, "/api/v2/me/agent-tokens/"+id, map[string]any{"scopes": scopes}, login)
	}
	requireRefused := func(what string, response *httptest.ResponseRecorder) {
		t.Helper()
		refusal := apitest.DecodeBody[apitest.RefusalAnswer](t, response)
		if response.Code != http.StatusBadRequest || refusal.Code != apicode.TokenScopesInput.Name() || !strings.Contains(refusal.Error, "A person makes a new token") {
			t.Fatalf("%s: status=%d body=%s, want 400 %s naming that a person makes a new token", what, response.Code, response.Body.String(), apicode.TokenScopesInput.Name())
		}
	}
	for _, scopes := range [][]string{{model.ScopeRead}, {model.ScopeRead, model.ScopePerson}} {
		requireRefused(fmt.Sprintf("the token that writes changed to %v", scopes), patch("alice", writer.ID, scopes))
	}
	for _, scopes := range [][]string{
		{model.ScopeRead}, {model.ScopeRead, model.ScopePerson}, {model.ScopePerson}, {model.ScopePerson, model.ScopeApprove}, {},
	} {
		requireRefused(fmt.Sprintf("the read-only token changed to %v", scopes), patch("alice", reader.ID, scopes))
		requireRefused(fmt.Sprintf("the read-only token of the release before changed to %v", scopes), patch("alice", older.ID, scopes))
	}
	for _, token := range []apitest.AgentTokenResponse{reader, older} {
		if response := patch("bob", token.ID, []string{model.ScopePerson}); response.Code != http.StatusNotFound || apitest.DecodeBody[apitest.RefusalAnswer](t, response).Code != apicode.AgentTokenNotFound.Name() {
			t.Fatalf("bob changes alice's read-only token: status=%d body=%s, want 404 %s", response.Code, response.Body.String(), apicode.AgentTokenNotFound.Name())
		}
	}
	want := [][]string{{"older", model.ScopeRead, model.ScopePerson}, {"reader", model.ScopeRead, model.ScopePerson}, {"writer", model.ScopePerson}}
	if listed := listedScopes(t, handler, "alice"); !slices.EqualFunc(listed, want, slices.Equal) {
		t.Fatalf("after the refused changes alice's tokens are %v, want %v as they were minted", listed, want)
	}

	changed := patch("alice", writer.ID, []string{model.ScopePerson, model.ScopeApprove})
	if changed.Code != http.StatusOK {
		t.Fatalf("the token that writes changed to person and approve: status=%d body=%s, want 200", changed.Code, changed.Body.String())
	}
	want = [][]string{{"older", model.ScopeRead, model.ScopePerson}, {"reader", model.ScopeRead, model.ScopePerson}, {"writer", model.ScopePerson, model.ScopeApprove}}
	if listed := listedScopes(t, handler, "alice"); !slices.EqualFunc(listed, want, slices.Equal) {
		t.Fatalf("after the change alice's tokens are %v, want %v", listed, want)
	}
}

func TestRevokingAReadOnlyPersonalTokenEndsIt(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	if response := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v2/projects", map[string]string{
		"key": "REVOKE", "name": "Revoking",
	}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", response.Code, response.Body.String())
	}
	created := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/issues", map[string]string{
		"project": "REVOKE", "title": "An issue a revoked token reads",
	}, "alice")
	if created.Code != http.StatusCreated {
		t.Fatalf("create issue: status=%d body=%s", created.Code, created.Body.String())
	}
	issue := apitest.DecodeBody[struct {
		Key string `json:"key"`
	}](t, created).Key

	for _, kept := range []struct {
		scopes []string
		older  bool
	}{
		{scopes: []string{model.ScopeRead}},
		{scopes: []string{model.ScopeRead, model.ScopePerson}},
		{scopes: []string{model.ScopeRead}, older: true},
		{scopes: []string{model.ScopeRead, model.ScopePerson}, older: true},
	} {
		name := strings.Join(kept.scopes, "-")
		if kept.older {
			name += "-older"
		}
		minted := mintReader(t, handler, database, kept.older, name, kept.scopes)
		reads := func(what string, want int) {
			t.Helper()
			for _, path := range []string{"/api/v2/me", "/api/v1/issues/" + issue} {
				response := apitest.AgentRequest(t, handler, http.MethodGet, path, nil, minted.Token)
				if response.Code != want {
					t.Fatalf("%s: GET %s %s: status=%d body=%s, want %d", name, path, what, response.Code, response.Body.String(), want)
				}
				if want == http.StatusUnauthorized && apitest.GateRefusalOf(response).Code != "TOKEN_REVOKED" {
					t.Fatalf("%s: GET %s %s answered %s, want TOKEN_REVOKED", name, path, what, response.Body.String())
				}
			}
		}
		reads("before the revoke", http.StatusOK)
		if response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/agent-tokens/"+minted.ID, nil, "bob"); response.Code != http.StatusNotFound {
			t.Fatalf("%s: bob revokes alice's token: status=%d body=%s, want 404", name, response.Code, response.Body.String())
		}
		reads("after bob's refused revoke", http.StatusOK)
		for attempt := 1; attempt <= 2; attempt++ {
			if response := apitest.DispatchRequest(t, handler, http.MethodDelete, "/api/v2/me/agent-tokens/"+minted.ID, nil, "alice"); response.Code != http.StatusNoContent {
				t.Fatalf("%s: revoke attempt %d: status=%d body=%s, want 204", name, attempt, response.Code, response.Body.String())
			}
		}
		reads("after the revoke", http.StatusUnauthorized)
		listed := tokenRowsOf(t, "/api/v2", apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/me/agent-tokens", nil, "alice"))
		index := slices.IndexFunc(listed, func(row apitest.AgentTokenRow) bool { return row.ID == minted.ID })
		if index < 0 || listed[index].RevokedAt == nil {
			t.Fatalf("%s: alice's tokens are listed %+v, want this one revoked", name, listed)
		}
	}
}

func TestAReadOnlyPersonalTokenRecordsItsLastUse(t *testing.T) {
	t.Parallel()
	entries := clocktest.New(time.Now())
	handler, database, _ := testserver.NewTestServer(t, testserver.TestServerOptions{IdentityCache: identity.NewCache(entries)})
	writer := apitest.MintPersonalToken(t, handler, "alice", "writer", []string{model.ScopePerson})
	reader := apitest.MintPersonalToken(t, handler, "alice", "reader", []string{model.ScopeRead, model.ScopePerson})
	lastUsed := func() (reading, writing *time.Time) {
		t.Helper()
		if err := database.Pool.QueryRow(context.Background(), `
			select (select last_used_at from agent_tokens where id = $1),
			       (select last_used_at from agent_tokens where id = $2)
		`, reader.ID, writer.ID).Scan(&reading, &writing); err != nil {
			t.Fatalf("read the tokens' last use: %v", err)
		}
		return reading, writing
	}
	resolve := func() {
		t.Helper()
		if response := apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, reader.Token); response.Code != http.StatusOK {
			t.Fatalf("whoami under the read-only token: status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if reading, _ := lastUsed(); reading != nil {
		t.Fatalf("the read-only token was used at %s before any request", reading)
	}

	resolve()
	first, writing := lastUsed()
	if first == nil {
		t.Fatal("one resolution of the read-only token wrote no last_used_at")
	}
	entries.Advance(identity.IdentityCacheTTL)
	resolve()
	second, _ := lastUsed()
	if second == nil || !second.Equal(*first) {
		t.Fatalf("a second resolution within the minute wrote last_used_at %v over %s, want it left", second, first)
	}

	var aged time.Time
	if err := database.Pool.QueryRow(context.Background(), `
		update agent_tokens set last_used_at = now() - interval '2 minutes' where id = $1 returning last_used_at
	`, reader.ID).Scan(&aged); err != nil {
		t.Fatalf("age the token's last use: %v", err)
	}
	entries.Advance(identity.TokenUseInterval)
	resolve()
	third, writingAfter := lastUsed()
	if third == nil || !third.After(aged) {
		t.Fatalf("a resolution past the minute left last_used_at %v at %s, want it written again", third, aged)
	}
	if writing != nil || writingAfter != nil {
		t.Fatalf("resolving the read-only token wrote the last use of the token that writes: %v, then %v", writing, writingAfter)
	}
}
