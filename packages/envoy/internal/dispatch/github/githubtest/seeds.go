// Package githubtest writes and reads GitHub's stored state for the tests of other packages, which
// hold no statement on its tables. Only tests import it.
package githubtest

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/github"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/githubreads"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// SeedGeneration records repository, with its GitHub id, at its first invalidation generation.
func SeedGeneration(t testing.TB, pool *store.Pool, repository string, id int64) {
	t.Helper()
	exec(t, pool, `insert into github_repository_generations (repository,repository_id) values ($1,$2)`, repository, id)
}

// HideGenerations takes the table of repository generations away, so that no invalidation can be
// stored, until the test calls restore.
func HideGenerations(t testing.TB, pool *store.Pool) (restore func()) {
	t.Helper()
	exec(t, pool, `alter table github_repository_generations rename to github_generations_away`)
	return func() {
		t.Helper()
		exec(t, pool, `alter table github_generations_away rename to github_repository_generations`)
	}
}

// SeedPublic records GitHub's answer, just now and at generation, that repository is public.
func SeedPublic(t testing.TB, pool *store.Pool, repository string, id, generation int64) {
	t.Helper()
	exec(t, pool, `
		insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
		values ($1, $2, $3, $4, now())`, repository, id, string(github.Public), generation)
}

// EnsurePublic tolerates an earlier tour step that seeded the same repository.
func EnsurePublic(t testing.TB, pool *store.Pool, repository string, id, generation int64) {
	t.Helper()
	exec(t, pool, `
		insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at)
		values ($1, $2, $3, $4, now()) on conflict (repository) do nothing`, repository, id, string(github.Public), generation)
}

// SeedFile keeps a file of repository in the shared snippet cache.
func SeedFile(t testing.TB, pool *store.Pool, repository, commit, path, content string) {
	t.Helper()
	exec(t, pool, `
		insert into github_snippet_files (cache_key, repository, commit_sha, path, content, undrawable, charge)
		values ($1, $2, $3, $4, $5, false, $6)`,
		github.CacheKey(repository, commit, path), repository, commit, path, content,
		len(repository)+len(commit)+len(path)+len(content)+github.SnippetEntryBytes)
}

// ExpireAccessToken ends a second ago the access token of the account that issuer's subject linked.
func ExpireAccessToken(t testing.TB, pool *store.Pool, issuer, subject string) {
	t.Helper()
	setConnection(t, pool, issuer, subject, `access_expires_at = clock_timestamp() - interval '1 second'`)
}

// HoldRefresh claims, for a process that does not exist and for the next minute, the refresh of the
// account that issuer's subject linked.
func HoldRefresh(t testing.TB, pool *store.Pool, issuer, subject string) {
	t.Helper()
	setConnection(t, pool, issuer, subject, `refresh_claimant = gen_random_uuid(), refresh_claim_until = now() + interval '1 minute'`)
}

// LapseRefresh ends a minute ago the access token of the account that issuer's subject linked, and
// a second ago the claim of a process that never refreshed it.
func LapseRefresh(t testing.TB, pool *store.Pool, issuer, subject string) {
	t.Helper()
	setConnection(t, pool, issuer, subject, `access_expires_at = now() - interval '1 minute',
		refresh_claimant = gen_random_uuid(), refresh_claim_until = now() - interval '1 second'`)
}

// SeedConnection stores reader's account, connected as login, with an access token that has no
// recorded end and no refresh token.
func SeedConnection(t testing.TB, pool *store.Pool, reader github.ReaderKey, login string) {
	t.Helper()
	exec(t, pool, `
		insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, connection_generation, token_generation)
		values ($1, $2, 'connected', $3, $4, 'gh1:throwaway', $5, $6)`,
		reader.Issuer, reader.Subject, reader.GitHubUserID, login, reader.ConnectionGeneration, reader.TokenGeneration)
}

// SeedRefreshingConnection stores reader's account, connected as login, with both tokens in force
// and a refresh that a process holds for the next minute.
func SeedRefreshingConnection(t testing.TB, pool *store.Pool, reader github.ReaderKey, login string) {
	t.Helper()
	exec(t, pool, `
		insert into github_connections (issuer, subject, state, github_user_id, github_login, access_token, refresh_token,
			access_expires_at, refresh_expires_at, connection_generation, token_generation, refresh_claimant, refresh_claim_until)
		values ($1, $2, 'connected', $3, $4, 'gh1:access', 'gh1:refresh',
			now() + interval '1 hour', now() + interval '1 day', $5, $6, gen_random_uuid(), now() + interval '1 minute')`,
		reader.Issuer, reader.Subject, reader.GitHubUserID, login, reader.ConnectionGeneration, reader.TokenGeneration)
}

// CopyConnection links other, a second subject of issuer, to the account that subject linked, with
// the same stored tokens and at its own first generations.
func CopyConnection(t testing.TB, pool *store.Pool, issuer, subject, other string) {
	t.Helper()
	if copied := exec(t, pool, `
		insert into github_connections
			(issuer, subject, state, github_user_id, github_login, access_token, refresh_token, access_expires_at, refresh_expires_at)
		select issuer, $3, state, github_user_id, github_login, access_token, refresh_token, access_expires_at, refresh_expires_at
		from github_connections where issuer = $1 and subject = $2`, issuer, subject, other); copied != 1 {
		t.Fatalf("copied %d connections of %s, want one", copied, subject)
	}
}

// SeedProof records that GitHub, just now and at repository's generation zero, let reader read it.
func SeedProof(t testing.TB, pool *store.Pool, reader github.ReaderKey, repository string) {
	t.Helper()
	exec(t, pool, `
		insert into github_reader_proofs (issuer, subject, github_user_id, connection_generation, token_generation,
			repository, repository_generation, granted, validated_at)
		values ($1, $2, $3, $4, $5, $6, 0, true, now())`,
		reader.Issuer, reader.Subject, reader.GitHubUserID, reader.ConnectionGeneration, reader.TokenGeneration, repository)
}

// SeedPendingLink starts a link flow of reader's principal at reader's connection generation.
func SeedPendingLink(t testing.TB, pool *store.Pool, reader github.ReaderKey) {
	t.Helper()
	exec(t, pool, `
		insert into github_pending_links (nonce, person, issuer, subject, connection_generation) values ($1, $2, $3, $4, $5)`,
		"nonce of "+reader.Subject, reader.Subject, reader.Issuer, reader.Subject, reader.ConnectionGeneration)
}

// Link links the principal's account to user, as a completed sign-in at GitHub does.
func Link(t testing.TB, connections *github.Connections, principal auth.Principal, user githuboauth.User, tokens githuboauth.Tokens) github.Connection {
	t.Helper()
	ctx, nonce := context.Background(), uuid.NewString()
	if err := connections.StartLink(ctx, nonce, principal.Subject, principal, time.Hour); err != nil {
		t.Fatalf("start the GitHub link of %s: %v", principal.Subject, err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, principal.Subject, principal, time.Hour)
	if err != nil {
		t.Fatalf("claim the GitHub link of %s: %v", principal.Subject, err)
	}
	if err := connections.CompleteLink(ctx, claim, user, tokens, nil); err != nil {
		t.Fatalf("complete the GitHub link of %s: %v", principal.Subject, err)
	}
	connection, err := connections.Account(ctx, principal)
	if err != nil || connection.State != github.Connected {
		t.Fatalf("read the GitHub link of %s: state %q, %v", principal.Subject, connection.State, err)
	}
	return connection
}

// SeedFailedRead records that read's newest attempt failed with cause, ago before now.
func SeedFailedRead(t testing.TB, pool *store.Pool, read githubreads.Read, ago time.Duration, cause string) {
	t.Helper()
	exec(t, pool, `insert into github_read_attempts (read, at, succeeded, cause)
		values ($1, now() - make_interval(secs => $2), false, $3)`, string(read), ago.Seconds(), cause)
}

func setConnection(t testing.TB, pool *store.Pool, issuer, subject, set string) {
	t.Helper()
	if changed := exec(t, pool, `update github_connections set `+set+` where issuer = $1 and subject = $2`, issuer, subject); changed != 1 {
		t.Fatalf("changed %d connections of %s, want one", changed, subject)
	}
}

func exec(t testing.TB, pool *store.Pool, statement string, args ...any) int64 {
	t.Helper()
	tag, err := pool.Exec(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("seed GitHub's stored state: %v\n%s", err, statement)
	}
	return tag.RowsAffected()
}
