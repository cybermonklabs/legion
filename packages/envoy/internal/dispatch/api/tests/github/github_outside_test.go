//go:build testhooks

package github_test

import (
	"fmt"
	"maps"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func gitHubAuthorityTimes(t *testing.T, database *store.Store) map[string]time.Time {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select 'visibility of ' || repository, validated_at from github_repository_visibility
		union all select 'proof of ' || subject || ' on ' || repository, validated_at from github_reader_proofs
		union all select 'token of ' || subject, access_expires_at from github_connections
		union all select 'pending link of ' || person, created_at from github_pending_links
		union all select 'read claim on ' || repository, lease_until from github_read_claims`)
	if err != nil {
		t.Fatalf("read the times the age hook moves: %v", err)
	}
	defer rows.Close()
	times := map[string]time.Time{}
	for rows.Next() {
		var row string
		var at time.Time
		if err := rows.Scan(&row, &at); err != nil {
			t.Fatalf("read the times the age hook moves: %v", err)
		}
		times[row] = at
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the times the age hook moves: %v", err)
	}
	return times
}

func seedAgedGitHubState(t *testing.T, database *store.Store) {
	t.Helper()
	apitest.SeedExec(t, database, "visibilities", `insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
		values ('acme/widgets', 1, 'PRIVATE', 0, now()), ('acme/gadgets', 2, 'PRIVATE', 0, now()), ('acme/denied', 3, '', 0, now())`)
	apitest.SeedExec(t, database, "connections", `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, access_expires_at)
		values ('https://issuer.example', 'alice', 'connected', 10, 'octo-alice', 'gh1:access', now()),
			('https://issuer.example', 'ended', 'reconnect_required', 10, 'octo-alice', null, now()),
			('https://issuer.example', 'bob', 'connected', 20, 'octo-bob', 'gh1:access', now())`)
	apitest.SeedExec(t, database, "proofs", `insert into github_reader_proofs (issuer, subject, github_user_id, connection_generation, token_generation,
			repository, repository_generation, granted, validated_at)
		values ('https://issuer.example', 'alice', 10, 1, 1, 'acme/widgets', 0, true, now()),
			('https://issuer.example', 'alice', 10, 1, 1, 'acme/gadgets', 0, false, now()),
			('https://issuer.example', 'bob', 20, 1, 1, 'acme/widgets', 0, true, now())`)
	apitest.SeedExec(t, database, "pending links", `insert into github_pending_links (nonce, person, issuer, subject, connection_generation)
		values ('first', 'alice', 'https://issuer.example', 'alice-at-the-issuer', 1), ('second', 'bob', 'https://issuer.example', 'bob', 1)`)
	apitest.SeedExec(t, database, "read claims", `insert into github_read_claims (read_key, repository, claimant, lease_until)
		values ('first', 'acme/widgets', gen_random_uuid(), now() + interval '1 hour'), ('second', 'acme/gadgets', gen_random_uuid(), now() + interval '1 hour')`)
}

func TestEachKindOfTheGitHubAgeHookMovesTheTimeOfItsOwnRowAlone(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithTestHooks(t)
	seedAgedGitHubState(t, database)
	for _, kind := range []struct {
		name  string
		body  map[string]any
		moves string
		by    func(ms int64) (field string, shift time.Duration)
	}{
		{"visibility", map[string]any{"kind": "visibility", "repository": "acme/widgets"}, "visibility of acme/widgets", agedBy},
		{"proof", map[string]any{"kind": "proof", "repository": "acme/widgets", "github_user_id": "10"}, "proof of alice on acme/widgets", agedBy},
		{"denial of a reader", map[string]any{"kind": "denial", "repository": "acme/gadgets", "github_user_id": "10"}, "proof of alice on acme/gadgets", agedBy},
		{"denial of a repository", map[string]any{"kind": "denial", "repository": "acme/denied"}, "visibility of acme/denied", agedBy},
		{"token", map[string]any{"kind": "token", "github_user_id": "10"}, "token of alice", expiresIn},
		{"pending link", map[string]any{"kind": "pending_link", "person": "alice"}, "pending link of alice", agedBy},
		{"read claim", map[string]any{"kind": "read_claim", "repository": "acme/widgets"}, "read claim on acme/widgets", endsNow},
	} {
		for ms, path := range map[int64]string{3_600_000: "/api/v1/github/_test/age", 7_200_000: "/api/v2/_test/github/age"} {
			field, shift := kind.by(ms)
			if field != "" {
				kind.body[field] = ms
			}
			want, from := gitHubAuthorityTimes(t, database), testserver.DatabaseNow(t, database.Pool)
			response := apitest.DispatchRequest(t, handler, http.MethodPost, path, kind.body, "alice")
			got, to := gitHubAuthorityTimes(t, database), testserver.DatabaseNow(t, database.Pool)
			if response.Code != http.StatusNoContent || response.Body.Len() != 0 {
				t.Errorf("%s: POST %s: %d %s, want an empty 204", kind.name, path, response.Code, response.Body.String())
				continue
			}
			if at := got[kind.moves]; at.Before(from.Add(shift)) || at.After(to.Add(shift)) {
				t.Errorf("%s: POST %s moved the %s to %s, want %s from the write, between %s and %s", kind.name, path, kind.moves, at, shift, from, to)
			}
			delete(got, kind.moves)
			delete(want, kind.moves)
			if !maps.EqualFunc(got, want, time.Time.Equal) {
				t.Errorf("%s: POST %s left the other times %v, want %v", kind.name, path, got, want)
			}
		}
	}
}

func agedBy(ms int64) (string, time.Duration) {
	return "age_ms", -time.Duration(ms) * time.Millisecond
}

func expiresIn(ms int64) (string, time.Duration) {
	return "expires_in_ms", time.Duration(ms) * time.Millisecond
}

func endsNow(int64) (string, time.Duration) { return "", 0 }

func TestTheGitHubAgeHookRefusesABodyItCannotAgeARowBy(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithTestHooks(t)
	seedAgedGitHubState(t, database)
	want := gitHubAuthorityTimes(t, database)
	for _, refused := range []struct {
		name   string
		body   map[string]any
		status int
		code   string
	}{
		{"a repository with no visibility", map[string]any{"kind": "visibility", "repository": "acme/none", "age_ms": 1}, http.StatusNotFound, "NOTHING_TO_AGE"},
		{"a kind the hook does not have", map[string]any{"kind": "generation", "repository": "acme/widgets", "age_ms": 1}, http.StatusBadRequest, "INVALID_BODY"},
		{"no age", map[string]any{"kind": "visibility", "repository": "acme/widgets"}, http.StatusBadRequest, "INVALID_BODY"},
		{"a denial where the reader has a grant", map[string]any{"kind": "denial", "repository": "acme/widgets", "github_user_id": "10", "age_ms": 1}, http.StatusNotFound, "NOTHING_TO_AGE"},
		{"a proof where the reader has a denial", map[string]any{"kind": "proof", "repository": "acme/gadgets", "github_user_id": "10", "age_ms": 1}, http.StatusNotFound, "NOTHING_TO_AGE"},
		{"a denial of a repository that has a visibility", map[string]any{"kind": "denial", "repository": "acme/widgets", "age_ms": 1}, http.StatusNotFound, "NOTHING_TO_AGE"},
		{"a pending link by its subject", map[string]any{"kind": "pending_link", "person": "alice-at-the-issuer", "age_ms": 1}, http.StatusNotFound, "NOTHING_TO_AGE"},
		{"a proof of no user", map[string]any{"kind": "proof", "repository": "acme/widgets", "age_ms": 1}, http.StatusBadRequest, "INVALID_BODY"},
		{"a token without its end", map[string]any{"kind": "token", "github_user_id": "10"}, http.StatusBadRequest, "INVALID_BODY"},
	} {
		for _, path := range []string{"/api/v1/github/_test/age", "/api/v2/_test/github/age"} {
			response := apitest.DispatchRequest(t, handler, http.MethodPost, path, refused.body, "alice")
			if response.Code != refused.status || !strings.Contains(response.Body.String(), `"code":"`+refused.code+`"`) {
				t.Errorf("%s: POST %s: %d %q, want %d %s", refused.name, path, response.Code, response.Body.String(), refused.status, refused.code)
			}
		}
	}
	if got := gitHubAuthorityTimes(t, database); !maps.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("the refused bodies left the times %v, want %v", got, want)
	}
}

func TestEachKindOfTheGitHubAuthorityHookAnswersItsRow(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithTestHooks(t)
	const seen, proved = 1_796_000_000_123, 1_796_000_100_456
	apitest.SeedExec(t, database, "a generation", `insert into github_repository_generations (repository, generation) values ('acme/widgets', 7)`)
	apitest.SeedExec(t, database, "a visibility", `insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
		values ('acme/widgets', 1, 'PRIVATE', 7, to_timestamp($1::bigint / 1000.0))`, seen)
	apitest.SeedExec(t, database, "a connection", `insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, token_generation)
		values ('https://issuer.example', 'alice', 'connected', 10, 'octo-alice', 'gh1:access', 2)`)
	apitest.SeedExec(t, database, "its proof, the later one of an earlier token, and its denial", `insert into github_reader_proofs
		(issuer, subject, github_user_id, connection_generation, token_generation, repository, repository_generation, granted, validated_at)
		values ('https://issuer.example', 'alice', 10, 1, 2, 'acme/widgets', 7, true, to_timestamp($1::bigint / 1000.0)),
			('https://issuer.example', 'alice', 10, 1, 1, 'acme/widgets', 7, true, to_timestamp($1::bigint / 1000.0) + interval '1 hour'),
			('https://issuer.example', 'alice', 10, 1, 2, 'acme/gadgets', 7, false, to_timestamp($1::bigint / 1000.0))`, proved)
	for _, path := range []string{"/api/v1/github/_test/authority", "/api/v2/_test/github/authority"} {
		for query, want := range map[string]string{
			"?kind=visibility&repository=acme/widgets":              fmt.Sprintf(`{"validated_at_ms":%d}`, int64(seen)),
			"?kind=proof&repository=acme/widgets&github_user_id=10": fmt.Sprintf(`{"validated_at_ms":%d}`, int64(proved)),
			"?kind=generation&repository=acme/widgets":              `{"generation":"7"}`,
			"?kind=generation&repository=acme/none":                 `{"generation":"0"}`,
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice")
			if response.Code != http.StatusOK || response.Body.String() != want+"\n" {
				t.Errorf("GET %s: %d %s, want 200 %s", path+query, response.Code, response.Body.String(), want)
			}
		}
		for query, want := range map[string]struct {
			status int
			code   string
		}{
			"?kind=visibility&repository=acme/none":                 {http.StatusNotFound, "NOT_FOUND"},
			"?kind=proof&repository=acme/gadgets&github_user_id=10": {http.StatusNotFound, "NOT_FOUND"},
			"?kind=proof&repository=acme/widgets&github_user_id=20": {http.StatusNotFound, "NOT_FOUND"},
			"?kind=proof&repository=acme/widgets":                   {http.StatusBadRequest, "INVALID_QUERY"},
			"?kind=denial&repository=acme/widgets":                  {http.StatusBadRequest, "INVALID_QUERY"},
			"?kind=visibility":                                      {http.StatusBadRequest, "INVALID_QUERY"},
		} {
			response := apitest.DispatchRequest(t, handler, http.MethodGet, path+query, nil, "alice")
			if code, _ := testserver.RefusalOf(t, response); response.Code != want.status || code != want.code {
				t.Errorf("GET %s: %d %s, want %d %s", path+query, response.Code, response.Body.String(), want.status, want.code)
			}
		}
	}
}
