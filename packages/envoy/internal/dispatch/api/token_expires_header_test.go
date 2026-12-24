package api

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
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
	handler, _, cookie, asPerson, _, background := newCookieServerWithBackground(t, database, 0)
	if created := asPerson(http.MethodPost, "/api/v1/projects", map[string]string{"key": "EXP", "name": "Expiry"}); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	expiry := databaseNow(t, database.Pool).Add(6*24*time.Hour + 123456*time.Microsecond)
	mint := func(name string, scopes []string, expiresAt time.Time) agentTokenResponse {
		t.Helper()
		minted := asPerson(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": name, "scopes": scopes, "expires_at": timestampValue(expiresAt),
		})
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %q: status=%d body=%s", name, minted.Code, minted.Body.String())
		}
		return decodeBody[agentTokenResponse](t, minted)
	}
	listedExpiry := func(id string) string {
		t.Helper()
		listed := asPerson(http.MethodGet, "/api/v1/me/agent-tokens", nil)
		if listed.Code != http.StatusOK {
			t.Fatalf("list the person's tokens: status=%d body=%s", listed.Code, listed.Body.String())
		}
		for _, token := range decodeBody[[]struct {
			ID        string `json:"id"`
			ExpiresAt string `json:"expires_at"`
		}](t, listed) {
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
	if response := asPerson(http.MethodDelete, "/api/v1/me/agent-tokens/"+revoked.ID, nil); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token: status=%d body=%s", response.Code, response.Body.String())
	}
	expired := mint("expired", []string{model.ScopePerson}, expiry)
	setTokenExpiry(t, database, tokenKinds[0], expired.ID, databaseNow(t, database.Pool).Add(-time.Minute))
	writingExpiry, otherExpiry, readOnlyExpiry := listedExpiry(writing.ID), listedExpiry(other.ID), listedExpiry(readOnly.ID)
	if writingExpiry != timestampValue(expiry) {
		t.Fatalf("the list answers expires_at %s for the token minted to expire at %s", writingExpiry, timestampValue(expiry))
	}

	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	upgrade := func(t *testing.T, path, token string) tokenAnswered {
		t.Helper()
		conn, response, err := dialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+path, withBearer(token))
		if err != nil {
			status := "no response"
			if response != nil {
				status = response.Status
			}
			t.Fatalf("open GET %s with a token: %v (%s)", path, err, status)
		}
		testcleanup.Add(t, func() { _ = conn.Close() })
		return tokenAnswered{status: response.StatusCode, header: response.Header}
	}
	whoami := func(token string) tokenAnswered {
		request := httptest.NewRequest(http.MethodGet, "/auth/whoami", nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		background.TimeAuth(func(w http.ResponseWriter, r *http.Request) {
			if _, _, ok := background.PageLogin(w, r, nil); ok {
				w.WriteHeader(http.StatusOK)
			}
		})(response, request)
		return answeredBy(response)
	}
	issueBody := map[string]any{"project": "EXP", "title": "Filed with a token that expires", "actor": sessionActor()}

	// served is the handler's answer to request, as a row reads it.
	served := func(request *http.Request) tokenAnswered {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return answeredBy(response)
	}
	// keyed is agentRequest's request under the Idempotency-Key key, carrying the credential present
	// puts on it: a token's bearer (bearer) or the person's session cookie (withCookie).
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
	// storedBy sends key's first request, the token that writes', whose answer the key keeps; a
	// later row that sends it again is answered the replay. Either answer names the expiry of the
	// token that writes, the first too though the key keeps none.
	storedBy := func(t *testing.T, method, target string, body any, key string, status int) {
		t.Helper()
		first := keyed(t, method, target, body, key, bearer(writing.Token))
		if first.status != status {
			t.Fatalf("%s %s under %s with the token that writes: answered %d %s, want %d", method, target, key, first.status, first.body, status)
		}
		if got := first.header.Values(tokenExpiresHeader); len(got) != 1 || got[0] != writingExpiry {
			t.Errorf("%s %s under %s with the token that writes: %s: %q, want the one value %q the token list answers",
				method, target, key, tokenExpiresHeader, got, writingExpiry)
		}
	}
	// Each keyed create files an issue whose title shares no word with another's, so the near-copy
	// gate lets each in.
	replayBody := map[string]any{"project": "EXP", "title": "Replay across credentials", "actor": sessionActor()}
	olderBody := map[string]any{"project": "EXP", "title": "Older release kept stored answer", "actor": sessionActor()}
	filed := asPerson(http.MethodPost, "/api/v1/issues", map[string]string{"project": "EXP", "title": "Margin remark awaits resolution"})
	if filed.Code != http.StatusCreated {
		t.Fatalf("file the issue the comment goes on: status=%d body=%s", filed.Code, filed.Body.String())
	}
	filedIssue := decodeBody[model.Issue](t, filed)
	commented := asPerson(http.MethodPost, "/api/v1/issues/"+filedIssue.Key+"/comments", map[string]string{"body": "Resolved under a key."})
	if commented.Code != http.StatusCreated {
		t.Fatalf("comment on the issue: status=%d body=%s", commented.Code, commented.Body.String())
	}
	resolve := "/api/v1/comments/" + decodeBody[model.Comment](t, commented).ID + "/resolve"
	// A token proves no session, so its resolve names the session it writes for.
	resolveBody := map[string]any{"actor": sessionActor()}
	fencedFiled := asPerson(http.MethodPost, "/api/v1/issues", map[string]string{"project": "EXP", "title": "Fenced notes restored once"})
	if fencedFiled.Code != http.StatusCreated {
		t.Fatalf("file the issue whose document is fenced: status=%d body=%s", fencedFiled.Code, fencedFiled.Body.String())
	}
	fenced := decodeBody[model.Issue](t, fencedFiled).PrimaryArtifactID
	if _, err := database.Pool.Exec(t.Context(), `insert into artifact_deletions (artifact_id, delete_count) values ($1::uuid, 1)`, fenced); err != nil {
		t.Fatalf("count one delete of the fenced document: %v", err)
	}
	fencedPath := "/ws/doc/" + fenced + "?schema_version=" + strconv.Itoa(pmdoc.SchemaVersion()) +
		"&delete_count=0&" + contracts.WebCapabilitiesParam + "=" + contracts.WebCapabilityDocumentDelete

	for _, row := range []struct {
		name    string
		answer  func(t *testing.T) tokenAnswered
		status  int
		code    string
		expires string
		// replayed is an answer that must be a replay (Idempotency-Replayed: ?1), since a repeat run
		// afresh would name its own credential's expiry too.
		replayed bool
	}{
		{"a token that writes, on a read", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, writing.Token))
		}, http.StatusOK, "", writingExpiry, false},
		{"a token that writes, on a read of /api/v2", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, writing.Token))
		}, http.StatusOK, "", writingExpiry, false},
		{"a token that writes, on a write", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodPost, "/api/v1/issues", issueBody, writing.Token))
		}, http.StatusCreated, "", writingExpiry, false},
		{"a token that writes, on a write the route's scope gate refuses", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "another"}, writing.Token))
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
			`, "k3", tokenExpiresHeader).Scan(&holds); err != nil {
				t.Fatalf("read the headers k3 keeps: %v", err)
			}
			if holds {
				t.Errorf("the answer k3 keeps holds %s, want none kept", tokenExpiresHeader)
			}
			// The row as the build before this one kept it, with the expiry of the token whose
			// write ran: a rolling release replays such rows for a day (IdempotencyKeyTTL).
			moved, err := database.Pool.Exec(t.Context(), `
				update request_keys set headers = headers || jsonb_build_object($2::text, jsonb_build_array($3::text))
				where idempotency_key = $1
			`, "k3", tokenExpiresHeader, writingExpiry)
			if err != nil || moved.RowsAffected() != 1 {
				t.Fatalf("keep %s %s with the answer k3 keeps: %d rows, %v", tokenExpiresHeader, writingExpiry, moved.RowsAffected(), err)
			}
			return keyed(t, http.MethodPost, "/api/v1/issues", olderBody, "k3", bearer(other.Token))
		}, http.StatusCreated, "", otherExpiry, true},
		{"a read-only token, on a read", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, readOnly.Token))
		}, http.StatusOK, "", readOnlyExpiry, false},
		{"a read-only token, on a write the read-only gate refuses", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodPost, "/api/v1/issues", issueBody, readOnly.Token))
		}, http.StatusForbidden, "", readOnlyExpiry, false},
		{"a read-only token, on a write past the JSON limit the drain answers 413", func(*testing.T) tokenAnswered {
			request := httptest.NewRequest(http.MethodPost, "/api/v1/issues", endlessBody(maxJSONRequestBytes+1<<20))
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
			return upgrade(t, fencedPath, writing.Token)
		}, http.StatusSwitchingProtocols, "", writingExpiry, false},
		{"a token that writes, on GET /auth/whoami", func(*testing.T) tokenAnswered {
			return whoami(writing.Token)
		}, http.StatusOK, "", writingExpiry, false},
		{"a read-only token, which GET /auth/whoami refuses since it acts for no person", func(*testing.T) tokenAnswered {
			return whoami(readOnly.Token)
		}, http.StatusUnauthorized, "UNAUTHORIZED", readOnlyExpiry, false},
		{"the person's session cookie", func(*testing.T) tokenAnswered {
			return answeredBy(asPerson(http.MethodGet, "/api/v1/whoami", nil))
		}, http.StatusOK, "", "", false},
		{"the person's session cookie, replaying a token's keyed write", func(t *testing.T) tokenAnswered {
			storedBy(t, http.MethodPost, "/api/v1/issues", replayBody, "k1", http.StatusCreated)
			return keyed(t, http.MethodPost, "/api/v1/issues", replayBody, "k1", withCookie)
		}, http.StatusCreated, "", "", true},
		{"the shared token", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, "agent-token"))
		}, http.StatusOK, "", "", false},
		{"a revoked token", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, revoked.Token))
		}, http.StatusUnauthorized, "TOKEN_REVOKED", "", false},
		{"an expired token", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, expired.Token))
		}, http.StatusUnauthorized, "TOKEN_EXPIRED", "", false},
	} {
		t.Run(row.name, func(t *testing.T) {
			answered := row.answer(t)
			if answered.status != row.status {
				t.Fatalf("answered %d %s, want %d", answered.status, answered.body, row.status)
			}
			if row.code != "" {
				if got := responseCode(t, &httptest.ResponseRecorder{Body: bytes.NewBufferString(answered.body)}); got != row.code {
					t.Fatalf("answered %d %q (%s), want code %s", answered.status, got, answered.body, row.code)
				}
			}
			if got := answered.header.Get(contracts.IdempotencyReplayedHeader); row.replayed && got != "?1" {
				t.Errorf("%s: %q, want ?1: the repeat ran afresh", contracts.IdempotencyReplayedHeader, got)
			}
			if got := answered.header.Values(tokenExpiresHeader); row.expires == "" && len(got) != 0 {
				t.Errorf("%s: %q, want no such header", tokenExpiresHeader, got)
			} else if row.expires != "" && (len(got) != 1 || got[0] != row.expires) {
				t.Errorf("%s: %q, want the one value %q the token list answers", tokenExpiresHeader, got, row.expires)
			}
		})
	}
}
