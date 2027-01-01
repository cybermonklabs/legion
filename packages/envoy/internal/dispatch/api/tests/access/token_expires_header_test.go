//go:build testhooks

package access_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	gws "github.com/gorilla/websocket"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/apiform"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

type tokenAnswered struct {
	status int
	header http.Header
	body   string
}

func answeredBy(response *httptest.ResponseRecorder) tokenAnswered {
	return tokenAnswered{status: response.Code, header: response.Header(), body: response.Body.String()}
}

func TestEachAnswerToAPersonalTokenCarriesItsExpiry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, cookie, asPerson, _ := testserver.NewCookieServerOn(t, database, 0)
	if created := asPerson(http.MethodPost, "/api/v2/projects", map[string]string{"key": "EXP", "name": "Expiry"}); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	expiry := testserver.DatabaseNow(t, database.Pool).Add(6*24*time.Hour + 123456*time.Microsecond)
	mint := func(name string, scopes []string, expiresAt time.Time) apitest.AgentTokenResponse {
		t.Helper()
		minted := asPerson(http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
			"name": name, "scopes": scopes, "expires_at": apiform.Timestamp(expiresAt),
		})
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %q: status=%d body=%s", name, minted.Code, minted.Body.String())
		}
		return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted)
	}
	listedExpiry := func(id string) string {
		t.Helper()
		listed := asPerson(http.MethodGet, "/api/v2/me/agent-tokens", nil)
		if listed.Code != http.StatusOK {
			t.Fatalf("list the person's tokens: status=%d body=%s", listed.Code, listed.Body.String())
		}
		for _, token := range apitest.DecodeBody[core.PageForTest[struct {
			ID        string `json:"id"`
			ExpiresAt string `json:"expires_at"`
		}]](t, listed).Items {
			if token.ID == id {
				return token.ExpiresAt
			}
		}
		t.Fatalf("the person's token list holds no token %s: %s", id, listed.Body.String())
		return ""
	}

	writing := mint("writing", []string{model.ScopePerson}, expiry)
	other := mint("other", []string{model.ScopePerson}, expiry.Add(24*time.Hour))
	readOnly := mint("read-only", []string{model.ScopeRead}, expiry)
	revoked := mint("revoked", []string{model.ScopePerson}, expiry)
	if response := asPerson(http.MethodDelete, "/api/v2/me/agent-tokens/"+revoked.ID, nil); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token: status=%d body=%s", response.Code, response.Body.String())
	}
	expired := mint("expired", []string{model.ScopePerson}, expiry)
	setTokenExpiry(t, database, tokenKinds[0], expired.ID, testserver.DatabaseNow(t, database.Pool).Add(-time.Minute))
	writingExpiry, otherExpiry, readOnlyExpiry := listedExpiry(writing.ID), listedExpiry(other.ID), listedExpiry(readOnly.ID)
	if writingExpiry != apiform.Timestamp(expiry) {
		t.Fatalf("the list answers expires_at %s for the token minted to expire at %s", writingExpiry, apiform.Timestamp(expiry))
	}

	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	upgradeConn := func(t *testing.T, path, token string) (tokenAnswered, *gws.Conn) {
		t.Helper()
		conn, response, err := apitest.DialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+path, apitest.WithBearer(token))
		if err != nil {
			status := "no response"
			if response != nil {
				status = response.Status
			}
			t.Fatalf("open GET %s with a token: %v (%s)", path, err, status)
		}
		testcleanup.Add(t, func() { _ = conn.Close() })
		return tokenAnswered{status: response.StatusCode, header: response.Header}, conn
	}
	upgrade := func(t *testing.T, path, token string) tokenAnswered {
		t.Helper()
		answered, _ := upgradeConn(t, path, token)
		return answered
	}
	issueBody := map[string]any{"project": "EXP", "title": "Filed with a token that expires", "actor": apitest.SessionActor()}

	served := func(request *http.Request) tokenAnswered {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return answeredBy(response)
	}
	keyed := func(t *testing.T, method, target string, body any, key string, present func(*http.Request)) tokenAnswered {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatalf("encode the request body: %v", err)
		}
		request := httptest.NewRequest(method, target, bytes.NewReader(encoded))
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set(contracts.IdempotencyKeyHeader, key)
		present(request)
		return served(request)
	}
	bearer := func(token string) func(*http.Request) {
		return func(request *http.Request) { request.Header.Set("Authorization", "Bearer "+token) }
	}
	withCookie := func(request *http.Request) { request.AddCookie(cookie) }
	storedBy := func(t *testing.T, method, target string, body any, key string, status int) {
		t.Helper()
		first := keyed(t, method, target, body, key, bearer(writing.Token))
		if first.status != status {
			t.Fatalf("%s %s under %s with the token that writes: answered %d %s, want %d", method, target, key, first.status, first.body, status)
		}
		if got := first.header.Values(core.TokenExpiresHeaderForTest); len(got) != 1 || got[0] != writingExpiry {
			t.Errorf("%s %s under %s with the token that writes: %s: %q, want the one value %q the token list answers",
				method, target, key, core.TokenExpiresHeaderForTest, got, writingExpiry)
		}
	}
	replayBody := map[string]any{"project": "EXP", "title": "Replay across credentials", "actor": apitest.SessionActor()}
	olderBody := map[string]any{"project": "EXP", "title": "Older release kept stored answer", "actor": apitest.SessionActor()}
	filed := asPerson(http.MethodPost, "/api/v1/issues", map[string]string{"project": "EXP", "title": "Margin remark awaits resolution"})
	if filed.Code != http.StatusCreated {
		t.Fatalf("file the issue the comment goes on: status=%d body=%s", filed.Code, filed.Body.String())
	}
	filedIssue := apitest.DecodeBody[model.Issue](t, filed)
	commented := asPerson(http.MethodPost, "/api/v1/issues/"+filedIssue.Key+"/comments", map[string]string{"body": "Resolved under a key."})
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment on the issue: status=%d body=%s", commented.Code, commented.Body.String())
	}
	resolve := "/api/v1/comments/" + apitest.DecodeBody[model.Comment](t, commented).ID + "/resolve"
	resolveBody := map[string]any{"actor": apitest.SessionActor()}
	fencedFiled := asPerson(http.MethodPost, "/api/v1/issues", map[string]string{"project": "EXP", "title": "Fenced notes restored once"})
	if fencedFiled.Code != http.StatusCreated {
		t.Fatalf("file the issue whose document is fenced: status=%d body=%s", fencedFiled.Code, fencedFiled.Body.String())
	}
	fenced := apitest.DecodeBody[model.Issue](t, fencedFiled).PrimaryArtifactID
	if _, err := database.Pool.Exec(t.Context(), `insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, 1)`, fenced); err != nil {
		t.Fatalf("count one delete of the fenced document: %v", err)
	}
	fencedPath := "/ws/doc/" + fenced + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) +
		"&delete_count=0&" + contracts.WebCapabilitiesParam + "=" + contracts.WebCapabilityDocumentDelete

	for _, row := range []struct {
		name     string
		answer   func(t *testing.T) tokenAnswered
		status   int
		code     string
		expires  string
		replayed bool
	}{
		{"a token that writes, on a read", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, writing.Token))
		}, http.StatusOK, "", writingExpiry, false},
		{"a token that writes, on a read of /api/v2", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, writing.Token))
		}, http.StatusOK, "", writingExpiry, false},
		{"a token that writes, on a write", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", issueBody, writing.Token))
		}, http.StatusCreated, "", writingExpiry, false},
		{"a token that writes, on a write the route's scope gate refuses", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{"name": "another"}, writing.Token))
		}, http.StatusForbidden, "", writingExpiry, false},
		{"a token that writes, replaying another token's keyed write", func(t *testing.T) tokenAnswered {
			storedBy(t, http.MethodPost, "/api/v1/issues", replayBody, "k1", http.StatusCreated)
			return keyed(t, http.MethodPost, "/api/v1/issues", replayBody, "k1", bearer(other.Token))
		}, http.StatusCreated, "", otherExpiry, true},
		{"a token that writes, replaying another token's keyed resolve", func(t *testing.T) tokenAnswered {
			storedBy(t, http.MethodPost, resolve, resolveBody, "k2", http.StatusOK)
			return keyed(t, http.MethodPost, resolve, resolveBody, "k2", bearer(other.Token))
		}, http.StatusOK, "", otherExpiry, true},
		{"a token's replay of a row stored with another token's expiry", func(t *testing.T) tokenAnswered {
			storedBy(t, http.MethodPost, "/api/v1/issues", olderBody, "k3", http.StatusCreated)
			var holds bool
			if err := database.Pool.QueryRow(t.Context(), `
				select headers ? $2 from request_keys where idempotency_key = $1
			`, "k3", core.TokenExpiresHeaderForTest).Scan(&holds); err != nil {
				t.Fatalf("read the headers k3 keeps: %v", err)
			}
			if holds {
				t.Errorf("the answer k3 keeps holds %s, want none kept", core.TokenExpiresHeaderForTest)
			}
			moved, err := database.Pool.Exec(t.Context(), `
				update request_keys set headers = headers || jsonb_build_object($2::text, jsonb_build_array($3::text))
				where idempotency_key = $1
			`, "k3", core.TokenExpiresHeaderForTest, writingExpiry)
			if err != nil || moved.RowsAffected() != 1 {
				t.Fatalf("keep %s %s with the answer k3 keeps: %d rows, %v", core.TokenExpiresHeaderForTest, writingExpiry, moved.RowsAffected(), err)
			}
			return keyed(t, http.MethodPost, "/api/v1/issues", olderBody, "k3", bearer(other.Token))
		}, http.StatusCreated, "", otherExpiry, true},
		{"a read-only token, on a read", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, readOnly.Token))
		}, http.StatusOK, "", readOnlyExpiry, false},
		{"a read-only token, on a write the read-only gate refuses", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodPost, "/api/v1/issues", issueBody, readOnly.Token))
		}, http.StatusForbidden, "", readOnlyExpiry, false},
		{"a read-only token, on a write past the JSON limit the drain answers 413", func(*testing.T) tokenAnswered {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", apitest.EndlessBody(core.MaxJSONRequestBytesForTest+1<<20))
			request.Header.Set("Content-Type", "application/json")
			bearer(readOnly.Token)(request)
			return served(request)
		}, http.StatusRequestEntityTooLarge, "REQUEST_TOO_LARGE", readOnlyExpiry, false},
		{"the GET /ws/live upgrade with a token that writes", func(t *testing.T) tokenAnswered {
			return upgrade(t, "/ws/live", writing.Token)
		}, http.StatusSwitchingProtocols, "", writingExpiry, false},
		{"the GET /ws/doc/{room} upgrade with a token that writes", func(t *testing.T) tokenAnswered {
			return upgrade(t, "/ws/doc/"+filedIssue.PrimaryArtifactID, writing.Token)
		}, http.StatusSwitchingProtocols, "", writingExpiry, false},
		{"the GET /ws/doc/{room} upgrade the delete fence closes, with a token that writes", func(t *testing.T) tokenAnswered {
			answered, conn := upgradeConn(t, fencedPath, writing.Token)
			var closed *gws.CloseError
			if _, _, err := conn.ReadMessage(); !errors.As(err, &closed) || closed.Code != contracts.DocumentDeletedCloseCode {
				t.Fatalf("the fenced document socket's first read ended with %v, want the delete fence's close %d", err, contracts.DocumentDeletedCloseCode)
			}
			return answered
		}, http.StatusSwitchingProtocols, "", writingExpiry, false},
		{"the person's session cookie", func(*testing.T) tokenAnswered {
			return answeredBy(asPerson(http.MethodGet, "/api/v2/me", nil))
		}, http.StatusOK, "", "", false},
		{"the person's session cookie, replaying a token's keyed write", func(t *testing.T) tokenAnswered {
			storedBy(t, http.MethodPost, "/api/v1/issues", replayBody, "k1", http.StatusCreated)
			return keyed(t, http.MethodPost, "/api/v1/issues", replayBody, "k1", withCookie)
		}, http.StatusCreated, "", "", true},
		{"the shared token", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, "agent-token"))
		}, http.StatusOK, "", "", false},
		{"a revoked token", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, revoked.Token))
		}, http.StatusUnauthorized, "TOKEN_REVOKED", "", false},
		{"an expired token", func(t *testing.T) tokenAnswered {
			return answeredBy(apitest.AgentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, expired.Token))
		}, http.StatusUnauthorized, "TOKEN_EXPIRED", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			answered := row.answer(t)
			if answered.status != row.status {
				t.Fatalf("answered %d %s, want %d", answered.status, answered.body, row.status)
			}
			if row.code != "" {
				if got := apitest.ResponseCode(t, &httptest.ResponseRecorder{Body: bytes.NewBufferString(answered.body)}); got != row.code {
					t.Fatalf("answered %d %q (%s), want code %s", answered.status, got, answered.body, row.code)
				}
			}
			if got := answered.header.Get(contracts.IdempotencyReplayedHeader); row.replayed && got != "?1" {
				t.Errorf("%s: %q, want ?1: the repeat ran afresh", contracts.IdempotencyReplayedHeader, got)
			}
			if got := answered.header.Values(core.TokenExpiresHeaderForTest); row.expires == "" && len(got) != 0 {
				t.Errorf("%s: %q, want no such header", core.TokenExpiresHeaderForTest, got)
			} else if row.expires != "" && (len(got) != 1 || got[0] != row.expires) {
				t.Errorf("%s: %q, want the one value %q the token list answers", core.TokenExpiresHeaderForTest, got, row.expires)
			}
		})
	}
}

func TestARepeatedKeyAnswersAnAskItsTokenMayNotReadAsAMissingOne(t *testing.T) {
	t.Parallel()
	rig := testserver.NewPrivateProjectRig(t, testserver.TestServerOptions{})
	issue := rig.Issue(t, apitest.PrivateTestProject, "Keyed writes to an ask that one token stops reading", nil)
	ask := testserver.SeededID(t, rig.BrokerTokenRig, "ask", "/api/v1/issues/"+issue+"/asks", map[string]any{"question": "Which way for the release?"})
	missing := uuid.NewString()

	type askToken struct{ name, secret, expires string }
	now := testserver.DatabaseNow(t, rig.Database.Pool)
	mint := func(name string, projects []string, lifetime time.Duration) askToken {
		t.Helper()
		expires := apiform.Timestamp(now.Add(lifetime))
		minted := rig.AsPerson(t, http.MethodPost, "/api/v2/me/agent-tokens", map[string]any{
			"name": name, "scopes": []string{model.ScopePerson}, "projects": projects, "expires_at": expires,
		})
		apitest.RequireTaken(t, "mint "+name, minted, http.StatusCreated)
		return askToken{name: name, secret: apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token, expires: expires}
	}
	reader := mint("the token that lists the private project", []string{apitest.PrivateTestProject}, 24*time.Hour)
	blind := mint("the token that lists no project", nil, 48*time.Hour)

	type keyedReword struct {
		path, key string
		first     *httptest.ResponseRecorder
	}
	send := func(t *testing.T, token askToken, write keyedReword) *httptest.ResponseRecorder {
		t.Helper()
		request := apitest.BrokerRequest(t, http.MethodPatch, write.path, map[string]any{
			"question": "Which way, reworded under a key?", "actor": apitest.SessionActor(),
		}, "Bearer "+token.secret, "")
		request.Header.Set(contracts.IdempotencyKeyHeader, write.key)
		return rig.Serve(request)
	}
	keep := func(token askToken, path string, status int) keyedReword {
		t.Helper()
		write := keyedReword{path: path, key: uuid.NewString()}
		write.first = send(t, token, write)
		apitest.RequireTaken(t, token.name+", the first PATCH "+path, write.first, status)
		return write
	}
	replayOf := func(write keyedReword) http.Header {
		header := write.first.Result().Header.Clone()
		header.Set(contracts.IdempotencyReplayedHeader, "?1")
		return header
	}

	type keptRewords struct {
		name                         string
		missing, answered, committed keyedReword
	}
	var rows []keptRewords
	for _, version := range tokenRouteVersions {
		for _, token := range []askToken{reader, blind} {
			row := keptRewords{
				name:      strings.TrimPrefix(version, "/api/") + ", keys kept by " + token.name,
				missing:   keep(token, version+"/asks/"+missing, http.StatusNotFound),
				answered:  keep(token, version+"/asks/"+ask, http.StatusOK),
				committed: keep(token, version+"/asks/"+ask, http.StatusOK),
			}
			apitest.LoseAnswer(t, rig.Database, row.committed.key)
			rows = append(rows, row)
		}
	}
	rig.MakePrivate(t)

	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			absent := send(t, blind, row.missing)
			kept := replayOf(row.missing)
			kept.Set(core.TokenExpiresHeaderForTest, blind.expires)
			if got := absent.Result().Header; absent.Code != http.StatusNotFound || !maps.EqualFunc(got, kept, slices.Equal[[]string]) {
				t.Errorf("%s repeats the kept 404 of an id no ask holds: %d with headers\n%q\nwant 404 with\n%q", blind.name, absent.Code, got, kept)
			}
			for _, hidden := range []struct {
				state string
				write keyedReword
			}{{"answered", row.answered}, {"committed", row.committed}} {
				answer := send(t, blind, hidden.write)
				named := strings.NewReplacer(missing, ask, row.missing.key, hidden.write.key)
				if body := named.Replace(absent.Body.String()); answer.Code != absent.Code || answer.Body.String() != body {
					t.Errorf("%s repeats the %s key of the ask it may not read: %d %s, want the missing id's %d %s",
						blind.name, hidden.state, answer.Code, answer.Body.String(), absent.Code, body)
				}
				want := absent.Result().Header.Clone()
				for _, lines := range want {
					for index, line := range lines {
						lines[index] = named.Replace(line)
					}
				}
				if got := answer.Result().Header; !maps.EqualFunc(got, want, slices.Equal[[]string]) {
					t.Errorf("%s repeats the %s key of the ask it may not read, with headers\n%q\nwant the missing id's\n%q", blind.name, hidden.state, got, want)
				}
			}

			admitted := send(t, reader, row.answered)
			want := replayOf(row.answered)
			want.Set(core.TokenExpiresHeaderForTest, reader.expires)
			if got := admitted.Result().Header; admitted.Code != http.StatusOK || !maps.EqualFunc(got, want, slices.Equal[[]string]) {
				t.Errorf("%s repeats the answered key of the ask it reads: %d with headers\n%q\nwant the kept 200 with\n%q", reader.name, admitted.Code, got, want)
			}
		})
	}
}
