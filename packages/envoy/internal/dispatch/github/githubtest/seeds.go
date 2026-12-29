// Package githubtest writes GitHub's stored state for the tests of other packages, which hold no
// statement on its tables. Only tests import it.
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

// SeedPublic records GitHub's answer, just now and at generation, that repository is public. It
// leaves an answer that is there already.
func SeedPublic(t testing.TB, pool *store.Pool, repository string, id, generation int64) {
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
	if expired := exec(t, pool, `update github_connections set access_expires_at = clock_timestamp() - interval '1 second'
		where issuer = $1 and subject = $2`, issuer, subject); expired != 1 {
		t.Fatalf("expired the access tokens of %d linked accounts, want one", expired)
	}
}

// Link links the principal's account to user, as a completed sign-in at GitHub does.
func Link(t testing.TB, connections *github.Connections, principal auth.Principal, user githuboauth.User, tokens githuboauth.Tokens) github.Connection {
	t.Helper()
	ctx, nonce := context.Background(), uuid.NewString()
	if err := connections.StartLink(ctx, nonce, principal.Subject, principal, time.Minute); err != nil {
		t.Fatalf("start the GitHub link of %s: %v", principal.Subject, err)
	}
	claim, err := connections.ClaimLink(ctx, nonce, principal.Subject, principal, time.Minute)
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

func exec(t testing.TB, pool *store.Pool, statement string, args ...any) int64 {
	t.Helper()
	tag, err := pool.Exec(context.Background(), statement, args...)
	if err != nil {
		t.Fatalf("seed GitHub's stored state: %v\n%s", err, statement)
	}
	return tag.RowsAffected()
}
