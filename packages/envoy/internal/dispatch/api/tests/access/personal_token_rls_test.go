//go:build testhooks

package access_test

import (
	"context"
	"maps"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	apiaccess "github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func missingTokenCode(version string) apicode.Code {
	if version == "/api/v2" {
		return apicode.AgentTokenNotFound
	}
	return apicode.NotFound
}

var tokenRevokeAddresses = []struct{ version, revokes string }{
	{"/api/v1", "/api/v1/me/agent-tokens"}, {"/api/v2", "/api/v2/me/agent-tokens"}, {"/api/v2", "/api/v2/tokens"},
}

func mintTokenListing(t *testing.T, handler http.Handler, path, name string, projects ...string) apitest.AgentTokenResponse {
	t.Helper()
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, path, map[string]any{
		"name": name, "projects": projects, "scopes": []string{model.ScopePerson, model.ScopeApprove},
	}, apitest.AccessFull)
	apitest.RequireTaken(t, "mint "+name, minted, http.StatusCreated)
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
}

func TestAPersonManagesTheirOwnTokensAlone(t *testing.T) {
	t.Parallel()
	for _, version := range tokenRouteVersions {
		t.Run(version, func(t *testing.T) {
			t.Parallel()
			rig := testserver.NewPersonalTokenRig(t)
			handler, path := rig.OnRequests(t), version+"/me/agent-tokens"
			missing := missingTokenCode(version)
			mint := func() (int, string, apitest.AgentTokenResponse) {
				response := apitest.KeyedRequest(t, handler, http.MethodPost, path, map[string]any{"name": "writer"}, apitest.AccessFull, "mint-the-writer")
				return response.Code, response.Body.String(), apitest.DecodeBody[apitest.AgentTokenResponse](t, response)
			}
			status, body, writer := mint()
			if status != http.StatusCreated || !slices.Equal(writer.Scopes, []string{model.ScopePerson, model.ScopeApprove}) {
				t.Fatalf("mint the writer: %d %s", status, body)
			}
			if status, body, _ := mint(); status != http.StatusConflict || strings.Contains(body, writer.Token) {
				t.Fatalf("repeat the keyed mint: %d %s, want 409 without the token", status, body)
			}
			expires := testserver.DatabaseNow(t, rig.Database.Pool).Add(24 * time.Hour)
			reader := mintTokenAt(t, handler, path, apitest.AccessFull, "reader", []string{model.ScopeRead}, &expires)
			other := mintTokenAt(t, handler, path, apitest.AccessOwner, "other", []string{model.ScopePerson}, nil)

			listed := listedTokens(t, handler, version, apitest.AccessFull)
			if len(listed) != 2 || listed[0].ID != reader.ID || !listed[0].ExpiresAt.Equal(expires) || listed[1].ID != writer.ID {
				t.Fatalf("listed tokens = %+v, want the person's reader and writer alone", listed)
			}

			patch := func(id string, scopes ...string) (int, string) {
				response := apitest.DispatchRequest(t, handler, http.MethodPatch, path+"/"+id, map[string]any{"scopes": scopes}, apitest.AccessFull)
				return response.Code, response.Body.String()
			}
			if status, body := patch(writer.ID, model.ScopePerson); status != http.StatusOK {
				t.Fatalf("narrow the writer: %d %s", status, body)
			}
			if got := listedToken(t, handler, version, apitest.AccessFull, writer.ID); !slices.Equal(got.Scopes, []string{model.ScopePerson}) {
				t.Fatalf("the narrowed writer holds %v, want person", got.Scopes)
			}
			apitest.WantAccess(t, "change a read-only token", apitest.DispatchRequest(t, handler, http.MethodPatch, path+"/"+reader.ID,
				map[string]any{"scopes": []string{model.ScopePerson}}, apitest.AccessFull), http.StatusBadRequest, apicode.TokenScopesInput)
			for what, id := range map[string]string{"another person's token": other.ID, "no token": apitest.MissingResult} {
				apitest.WantAccess(t, "change "+what, apitest.DispatchRequest(t, handler, http.MethodPatch, path+"/"+id,
					map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}, apitest.AccessFull), http.StatusNotFound, missing)
				apitest.WantAccess(t, "revoke "+what, apitest.DispatchRequest(t, handler, http.MethodDelete, path+"/"+id, nil, apitest.AccessFull),
					http.StatusNotFound, missing)
			}

			for _, token := range []apitest.AgentTokenResponse{writer, reader} {
				apitest.RequireTaken(t, "revoke "+token.Name, apitest.DispatchRequest(t, handler, http.MethodDelete, path+"/"+token.ID, nil, apitest.AccessFull), http.StatusNoContent)
				apitest.WantAccess(t, "act through the revoked "+token.Name,
					apitest.AgentRequest(t, handler, http.MethodGet, path, nil, token.Token), http.StatusUnauthorized, apicode.TokenRevoked)
			}
			kept := listedToken(t, handler, version, apitest.AccessOwner, other.ID)
			if kept.RevokedAt != nil || !slices.Equal(kept.Scopes, other.Scopes) {
				t.Fatalf("the other person's token = %+v, want it as it was minted", kept)
			}
		})
	}
}

func TestATokenListsOnlyProjectsItsMakerSees(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPersonalTokenRig(t)
	rig.Project(t, "OPEN")
	rig.Project(t, "PRIV")
	rig.MakePrivate(t, "PRIV")
	testserver.SeedMember(t, rig.Database, rig.Deps, apitest.AccessRestricted, "restricted", "OPEN")
	handler := rig.OnRequests(t)
	for _, row := range []struct {
		maker    string
		projects []string
		refusal  apicode.Code
	}{
		{apitest.AccessOwner, []string{"PRIV"}, apicode.Code{}},
		{apitest.AccessFull, []string{"OPEN"}, apicode.Code{}},
		{apitest.AccessFull, []string{"PRIV"}, apicode.TokenProjectsInput},
		{apitest.AccessRestricted, []string{"OPEN"}, apicode.Code{}},
		{apitest.AccessRestricted, []string{"PRIV"}, apicode.TokenProjectsInput},
		{apitest.AccessRestricted, nil, apicode.ProjectsRequired},
	} {
		for _, version := range tokenRouteVersions {
			what := row.maker + " mints a token that lists " + strings.Join(row.projects, ",") + " on " + version
			response := apitest.DispatchRequest(t, handler, http.MethodPost, version+"/me/agent-tokens",
				map[string]any{"name": what, "projects": row.projects, "scopes": []string{model.ScopePerson}}, row.maker)
			if !row.refusal.IsZero() {
				apitest.WantAccess(t, what, response, http.StatusBadRequest, row.refusal)
				continue
			}
			apitest.RequireTaken(t, what, response, http.StatusCreated)
			if got := apitest.DecodeBody[apiaccess.CreateAgentTokenResponse](t, response).Projects; !slices.Equal(got, row.projects) {
				t.Errorf("%s: it lists %v", what, got)
			}
		}
	}
}

func TestATokenReachesNoTokenThatListsAProjectItDoesNotSee(t *testing.T) {
	t.Parallel()
	for _, at := range tokenRevokeAddresses {
		t.Run(at.version+", revoked at "+at.revokes, func(t *testing.T) {
			t.Parallel()
			version := at.version
			rig := testserver.NewPersonalTokenRig(t)
			for _, project := range []string{"OPEN", "PRIV", "GONE"} {
				rig.Project(t, project)
			}
			handler, path := rig.OnRequests(t), version+"/me/agent-tokens"
			missing := missingTokenCode(version)
			mint := func(name string, projects ...string) apitest.AgentTokenResponse {
				t.Helper()
				return mintTokenListing(t, handler, path, name, projects...)
			}
			narrow, public, wide := mint("narrow"), mint("public", "OPEN"), mint("wide", "OPEN", "PRIV")
			spare, stale := mint("spare", "PRIV"), mint("stale", "GONE")
			apitest.SeedExec(t, rig.Database, "name a project that is no more on a token", `update agent_tokens set projects = '{NOWHERE}' where id = $1`, stale.ID)
			call := func(token, method, id string) *httptest.ResponseRecorder {
				var body any
				target := path
				if method == http.MethodDelete {
					target = at.revokes
				}
				if id != "" {
					target += "/" + id
				}
				if method == http.MethodPatch {
					body = map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}
				}
				if token == "" {
					return apitest.DispatchRequest(t, handler, method, target, body, apitest.AccessFull)
				}
				return apitest.AgentRequest(t, handler, method, target, body, token)
			}
			lists := func(when, token string, want ...apitest.AgentTokenResponse) {
				t.Helper()
				answer := call(token, http.MethodGet, "")
				apitest.RequireTaken(t, when, answer, http.StatusOK)
				var got, names []string
				for _, row := range tokenRowsOf(t, version, answer) {
					got = append(got, row.Name)
				}
				for _, token := range want {
					names = append(names, token.Name)
				}
				slices.Sort(got)
				slices.Sort(names)
				if !slices.Equal(got, names) {
					t.Errorf("%s: it lists %v, want %v", when, got, names)
				}
			}
			refused := func(when, token string, target apitest.AgentTokenResponse) {
				t.Helper()
				for _, method := range []string{http.MethodPatch, http.MethodDelete} {
					apitest.WantAccess(t, when+": "+method+" "+target.Name, call(token, method, target.ID), http.StatusNotFound, missing)
				}
			}
			changes := func(when, token string, target apitest.AgentTokenResponse) {
				t.Helper()
				apitest.RequireTaken(t, when+": PATCH "+target.Name, call(token, http.MethodPatch, target.ID), http.StatusOK)
			}

			lists("the narrow token with every project public", narrow.Token, narrow, public, wide, spare, stale)
			changes("with every project public", narrow.Token, stale)

			rig.MakePrivate(t, "PRIV")
			rig.Admit(t, "PRIV", apitest.AccessFull)
			lists("the narrow token beside a private project", narrow.Token, narrow, public)
			refused("the narrow token beside a private project", narrow.Token, wide)
			refused("the narrow token beside a private project", narrow.Token, stale)
			changes("the narrow token beside a private project", narrow.Token, public)
			lists("the wide token beside a private project", wide.Token, narrow, public, wide, spare)
			changes("the wide token beside a private project", wide.Token, spare)
			apitest.RequireTaken(t, "the wide token revokes the spare one", call(wide.Token, http.MethodDelete, spare.ID), http.StatusNoContent)

			apitest.AccessWrite(t, rig.Database, "take PRIV from its reader", func(tx pgx.Tx) error {
				_, _, err := access.RemovePrincipal(t.Context(), tx, rig.Deps.Events, "PRIV", access.PrincipalPerson, apitest.AccessFull, model.Actor{Kind: "user", ID: apitest.AccessOwner})
				return err
			})
			lists("the wide token after its person lost the project", wide.Token, narrow, public, wide)
			lists("the person after they lost the project", "", narrow, public, wide, spare, stale)
			apitest.RequireTaken(t, "the wide token revokes itself", call(wide.Token, http.MethodDelete, wide.ID), http.StatusNoContent)
			apitest.RequireTaken(t, "the person revokes a token whose project is no more", call("", http.MethodDelete, stale.ID), http.StatusNoContent)
			if row := listedToken(t, handler, version, apitest.AccessFull, wide.ID); row.RevokedAt == nil {
				t.Errorf("the wide token revoked itself and stays live: %+v", row)
			}
		})
	}
}

func TestARepeatedTokenWriteGivesItsStoredAnswerOnlyWithinReach(t *testing.T) {
	t.Parallel()
	for _, at := range tokenRevokeAddresses {
		t.Run(at.version+", revoked at "+at.revokes, func(t *testing.T) {
			t.Parallel()
			version := at.version
			rig := testserver.NewPersonalTokenRig(t)
			rig.Project(t, "PRIV")
			handler, path := rig.OnRequests(t), version+"/me/agent-tokens"
			missing := missingTokenCode(version)
			narrow, wide, spare := mintTokenListing(t, handler, path, "narrow"), mintTokenListing(t, handler, path, "wide", "PRIV"), mintTokenListing(t, handler, path, "spare", "PRIV")
			rig.MakePrivate(t, "PRIV")
			rig.Admit(t, "PRIV", apitest.AccessFull)
			whole, narrowed := []string{model.ScopePerson, model.ScopeApprove}, []string{model.ScopePerson}
			send := func(token, method, key string, scopes []string) *httptest.ResponseRecorder {
				t.Helper()
				login := ""
				if token == "" {
					login = apitest.AccessFull
				}
				var body any
				if scopes != nil {
					body = map[string]any{"scopes": scopes}
				}
				target := path
				if method == http.MethodDelete {
					target = at.revokes
				}
				request := apitest.NewDispatchRequest(t, method, target+"/"+spare.ID, body, login)
				if token != "" {
					request.Header.Set("Authorization", "Bearer "+token)
				}
				if key != "" {
					request.Header.Set(contracts.IdempotencyKeyHeader, key)
				}
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				return response
			}
			for _, writer := range []struct{ name, token string }{{"the wide token", wide.Token}, {"the person", ""}} {
				key := "narrow-the-spare-token-as-" + strings.ReplaceAll(writer.name, " ", "-")
				written := send(writer.token, http.MethodPatch, key, narrowed)
				apitest.RequireTaken(t, writer.name+" changes the spare token", written, http.StatusOK)
				apitest.RequireTaken(t, "change it once more without a key", send("", http.MethodPatch, "", whole), http.StatusOK)
				apitest.WantAccess(t, "the narrow token repeats the write of "+writer.name, send(narrow.Token, http.MethodPatch, key, narrowed), http.StatusNotFound, missing)
				repeated := send(writer.token, http.MethodPatch, key, narrowed)
				if repeated.Code != http.StatusOK || repeated.Header().Get(contracts.IdempotencyReplayedHeader) == "" || repeated.Body.String() != written.Body.String() {
					t.Errorf("%s repeats its write: %d %s, want the stored %s", writer.name, repeated.Code, repeated.Body, written.Body)
				}
				if got := listedToken(t, handler, version, apitest.AccessFull, spare.ID).Scopes; !slices.Equal(got, whole) {
					t.Errorf("after %s repeated its write the spare token holds %v, want %v", writer.name, got, whole)
				}
			}
			if version != "/api/v2" {
				return
			}
			const key = "revoke-the-spare-token"
			apitest.RequireTaken(t, "the wide token revokes the spare one", send(wide.Token, http.MethodDelete, key, nil), http.StatusNoContent)
			apitest.WantAccess(t, "the narrow token repeats the revoke", send(narrow.Token, http.MethodDelete, key, nil), http.StatusNotFound, missing)
			apitest.RequireTaken(t, "the wide token repeats its revoke", send(wide.Token, http.MethodDelete, key, nil), http.StatusNoContent)
		})
	}
}

func tokenRows(t *testing.T, rig testserver.PersonalTokenRig) (rows string) {
	t.Helper()
	if err := rig.Database.Pool.QueryRow(t.Context(), `select coalesce(string_agg(held, E'\n' order by held), '') from (
		select to_jsonb(agent_tokens)::text as held from agent_tokens
		union all select to_jsonb(agent_read_tokens)::text from agent_read_tokens) tokens`).Scan(&rows); err != nil {
		t.Fatalf("read the tokens: %v", err)
	}
	return rows
}

func mintFinalToken(t *testing.T, rig testserver.PersonalTokenRig, body map[string]any) apitest.AgentTokenResponse {
	t.Helper()
	made := rig.Send(t, http.MethodPost, "/api/v2/tokens", body, apitest.AccessFull)
	apitest.RequireTaken(t, "make the token", made, http.StatusCreated)
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, made)
}

func TestATokensBodyTakesNoMemberThatItDoesNotDeclare(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPersonalTokenRig(t)
	rig.Project(t, "OPEN")
	held := mintFinalToken(t, rig, map[string]any{"name": "held", "scopes": []string{model.ScopePerson}})
	before := tokenRows(t, rig)
	if strings.Count(before, "\n") != 0 || !strings.Contains(before, held.ID) {
		t.Fatalf("the tokens before = %s, want the one that was made", before)
	}
	for _, write := range []struct {
		method, target string
		body           map[string]any
		narrow         string
	}{
		{http.MethodPost, "/api/v2/tokens", map[string]any{"name": "reader"}, model.ScopeRead},
		{http.MethodPatch, "/api/v2/tokens/" + held.ID, map[string]any{"scopes": []string{model.ScopePerson, model.ScopeApprove}}, model.ScopePerson},
	} {
		for member, value := range map[string]any{
			"Scopes": []string{write.narrow}, "Projects": []string{"OPEN"}, "Expires_at": time.Now().Add(time.Hour).UTC(),
			"scope": []string{write.narrow}, "project": "OPEN",
		} {
			what := write.method + " with the member " + member
			body := maps.Clone(write.body)
			body[member] = value
			answer := rig.Send(t, write.method, write.target, body, apitest.AccessFull)
			apitest.WantAccess(t, what, answer, http.StatusBadRequest, apicode.InvalidInput)
			if words := apitest.DecodeBody[struct{ Error string }](t, answer).Error; !regexp.MustCompile(`\b` + member + `\b`).MatchString(words) {
				t.Errorf("%s: the refusal %q does not name the member", what, words)
			}
			if after := tokenRows(t, rig); after != before {
				t.Errorf("%s left the tokens\n%s\nwant them as they were\n%s", what, after, before)
				before = after
			}
		}
	}
}

func TestARepeatedChangeOfATokenIsJudgedByWhatItsCallerSeesNow(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPersonalTokenRig(t)
	rig.Project(t, "OPEN")
	both := []string{model.ScopePerson, model.ScopeApprove}
	caller := mintFinalToken(t, rig, map[string]any{"name": "the caller", "scopes": both, "projects": []string{"OPEN"}})
	changed := mintFinalToken(t, rig, map[string]any{"name": "the changed one", "scopes": both, "projects": []string{"OPEN"}})
	key := uuid.NewString()
	change := func() *http.Request {
		request := apitest.NewAgentRequest(t, http.MethodPatch, "/api/v2/tokens/"+changed.ID, map[string]any{"scopes": []string{model.ScopePerson}}, caller.Token)
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		return request
	}
	apitest.RequireTaken(t, "change the token under the key", <-apitest.StartResultRequest(rig.Handler, change()), http.StatusOK)

	keys, err := rig.Database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = keys.Rollback(context.Background()) }()
	if _, err := keys.Exec(t.Context(), `lock table request_keys in access exclusive mode`); err != nil {
		t.Fatalf("hold the request keys: %v", err)
	}
	repeat := apitest.StartResultRequest(rig.Handler, change())
	storetest.WaitForLockWaiters(t, keys, 1)
	rig.MakePrivate(t, "OPEN")
	if err := keys.Rollback(t.Context()); err != nil {
		t.Fatalf("let the request keys go: %v", err)
	}
	answer := <-repeat
	apitest.WantAccess(t, "repeat the change after the project turned private", answer, http.StatusNotFound, apicode.AgentTokenNotFound)
	for _, hidden := range []string{changed.Name, "OPEN"} {
		if strings.Contains(answer.Body.String(), hidden) {
			t.Errorf("the repeat answered %s, which tells %q", answer.Body, hidden)
		}
	}
}
