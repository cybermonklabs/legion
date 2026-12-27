package api

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// tokenAnswered is what one row of TestEachAnswerToAPersonalTokenCarriesItsExpiry reads of an
// answer: its status, its headers and, for an answer it recorded, its body.
type tokenAnswered struct {
	status int
	header http.Header
	body   string
}

// answeredBy is a recorded answer as a row reads it.
func answeredBy(response *httptest.ResponseRecorder) tokenAnswered {
	return tokenAnswered{status: response.Code, header: response.Header(), body: response.Body.String()}
}

// Each answer to a request a personal token makes carries Dispatch-Token-Expires, the token's
// expires_at exactly as the token list answers it, and no
// other answer does. The rows run on a server whose person signs in with a session cookie, the
// credential a person mints and lists tokens with, beside the shared bearer (newCookieServerOn):
// a token that writes, on a read of each version, on a write and on a write a later gate refuses
// 403 (the route's scopes, which a token holding person alone lacks for a mint); a read-only
// token, on a read and on the write its own gate refuses 403 READ_ONLY_TOKEN; and the GET /ws/live
// upgrade with a token. No header goes on the answer to the cookie, to the shared token, to a
// revoked token (401 TOKEN_REVOKED) or to an expired one (401 TOKEN_EXPIRED).
//
// Each token is minted naming an expiry 6 days ahead to the microsecond, so the header's text is
// held to every fractional digit the list answers.
func TestEachAnswerToAPersonalTokenCarriesItsExpiry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	handler, _, _, asPerson, _ := newCookieServerOn(t, database, 0)
	if created := asPerson(http.MethodPost, "/api/v1/projects", map[string]string{"key": "EXP", "name": "Expiry"}); created.Code != http.StatusCreated {
		t.Fatalf("create project: status=%d body=%s", created.Code, created.Body.String())
	}
	expiry := databaseNow(t, database.Pool).Add(6*24*time.Hour + 123456*time.Microsecond)
	mint := func(name string, scopes []string) agentTokenResponse {
		t.Helper()
		minted := asPerson(http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{
			"name": name, "scopes": scopes, "expires_at": timestampValue(expiry),
		})
		if minted.Code != http.StatusCreated {
			t.Fatalf("mint %q: status=%d body=%s", name, minted.Code, minted.Body.String())
		}
		return decodeBody[agentTokenResponse](t, minted)
	}
	// listedExpiry is expires_at of the token id names, as GET /api/v1/me/agent-tokens answers it:
	// the text itself, not the instant it names.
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

	writing := mint("writing", []string{model.ScopePerson})
	readOnly := mint("read-only", []string{model.ScopeRead})
	revoked := mint("revoked", []string{model.ScopePerson})
	if response := asPerson(http.MethodDelete, "/api/v1/me/agent-tokens/"+revoked.ID, nil); response.Code != http.StatusNoContent {
		t.Fatalf("revoke the token: status=%d body=%s", response.Code, response.Body.String())
	}
	expired := mint("expired", []string{model.ScopePerson})
	setTokenExpiry(t, database, tokenKinds[0], expired.ID, databaseNow(t, database.Pool).Add(-time.Minute))
	writingExpiry, readOnlyExpiry := listedExpiry(writing.ID), listedExpiry(readOnly.ID)
	if writingExpiry != timestampValue(expiry) {
		t.Fatalf("the list answers expires_at %s for the token minted to expire at %s", writingExpiry, timestampValue(expiry))
	}

	server := httptest.NewServer(handler)
	testcleanup.Add(t, server.Close)
	// upgrade is the GET /ws/live upgrade with the token, read as the 101 the dial was answered.
	upgrade := func(t *testing.T, token string) tokenAnswered {
		t.Helper()
		conn, response, err := dialLive(t, gws.DefaultDialer, "ws"+strings.TrimPrefix(server.URL, "http")+"/ws/live", withBearer(token))
		if err != nil {
			status := "no response"
			if response != nil {
				status = response.Status
			}
			t.Fatalf("open GET /ws/live with a token: %v (%s)", err, status)
		}
		testcleanup.Add(t, func() { _ = conn.Close() })
		return tokenAnswered{status: response.StatusCode, header: response.Header}
	}
	issueBody := map[string]any{"project": "EXP", "title": "Filed with a token that expires", "actor": sessionActor()}

	for _, row := range []struct {
		name   string
		answer func(t *testing.T) tokenAnswered
		status int
		// code is the refusal code the answer must carry, and "" when none is checked.
		code string
		// expires is the header the answer must carry, and "" for an answer that carries none.
		expires string
	}{
		{"a token that writes, on a read", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, writing.Token))
		}, http.StatusOK, "", writingExpiry},
		{"a token that writes, on a read of /api/v2", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v2/me", nil, writing.Token))
		}, http.StatusOK, "", writingExpiry},
		{"a token that writes, on a write", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodPost, "/api/v1/issues", issueBody, writing.Token))
		}, http.StatusCreated, "", writingExpiry},
		{"a token that writes, on a write the route's scope gate refuses", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": "another"}, writing.Token))
		}, http.StatusForbidden, "", writingExpiry},
		{"a read-only token, on a read", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, readOnly.Token))
		}, http.StatusOK, "", readOnlyExpiry},
		{"a read-only token, on a write the read-only gate refuses", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodPost, "/api/v1/issues", issueBody, readOnly.Token))
		}, http.StatusForbidden, "", readOnlyExpiry},
		{"the GET /ws/live upgrade with a token that writes", func(t *testing.T) tokenAnswered {
			return upgrade(t, writing.Token)
		}, http.StatusSwitchingProtocols, "", writingExpiry},
		{"the person's session cookie", func(*testing.T) tokenAnswered {
			return answeredBy(asPerson(http.MethodGet, "/api/v1/whoami", nil))
		}, http.StatusOK, "", ""},
		{"the shared token", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, "agent-token"))
		}, http.StatusOK, "", ""},
		{"a revoked token", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, revoked.Token))
		}, http.StatusUnauthorized, "TOKEN_REVOKED", ""},
		{"an expired token", func(t *testing.T) tokenAnswered {
			return answeredBy(agentRequest(t, handler, http.MethodGet, "/api/v1/whoami", nil, expired.Token))
		}, http.StatusUnauthorized, "TOKEN_EXPIRED", ""},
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
			if got := answered.header.Values(tokenExpiresHeader); row.expires == "" && len(got) != 0 {
				t.Errorf("%s: %q, want no such header", tokenExpiresHeader, got)
			} else if row.expires != "" && (len(got) != 1 || got[0] != row.expires) {
				t.Errorf("%s: %q, want the one value %q the token list answers", tokenExpiresHeader, got, row.expires)
			}
		})
	}
}
