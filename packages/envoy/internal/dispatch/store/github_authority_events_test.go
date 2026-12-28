package store

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
)

func endAuthorityForTest(t *testing.T, database *Store, change GitHubAuthorityChange) GitHubAuthorityEnded {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ended, err := EndGitHubAuthority(t.Context(), tx, change)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	return ended
}

func TestGitHubAuthorityEventRevocationEndsMatchingConnections(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	_, reader := githubAuthorityConnection(t, database)
	githubAuthorityExec(t, database, `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token, refresh_token, connection_generation, token_generation)
		select 'https://other.example', 'same-user', state, github_user_id, github_login, access_token, refresh_token, 4, 5
		from github_connections where subject = 'alice'`)
	githubAuthorityExec(t, database, `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token, connection_generation, token_generation)
		values ('https://issuer.example','bob','connected',20,'bob','gh1:throwaway',6,7),
		('https://issuer.example','unlinked','unlinked',10,'alice',null,8,9)`)
	githubAuthorityExec(t, database, `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token, connection_generation, token_generation, updated_at)
		values ('https://issuer.example','linked-again','connected',10,'alice','gh1:throwaway',11,12, clock_timestamp() + interval '1 hour')`)
	githubAuthorityExec(t, database, `insert into github_reader_proofs
		(issuer,subject,github_user_id,connection_generation,token_generation,repository,repository_generation,granted,validated_at)
		select issuer,subject,github_user_id,connection_generation,token_generation,'acme/widgets',0,true,clock_timestamp()
		from github_connections where state = 'connected'`)
	readKept := func() string {
		var snapshot string
		if err := database.Pool.QueryRow(t.Context(), `select jsonb_agg(c order by subject)::text from github_connections c
			where subject in ('bob', 'linked-again')`).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	kept := readKept()
	ended := endAuthorityForTest(t, database, GitHubAuthorityChange{GitHubUserID: reader.Key.GitHubUserID, RevokedAt: time.Now().Add(time.Minute)})
	if ended.Connections != 2 || ended.Repositories != 0 {
		t.Fatalf("ended %+v, want two connections and no repository", ended)
	}
	var endedRows, endedProofs, keptProofs, unlinked int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_connections where github_user_id = 10
		and state = 'reconnect_required' and access_token is null and refresh_token is null
		and connection_generation = case subject when 'alice' then 3 else 5 end`).Scan(&endedRows); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where subject in ('alice', 'same-user')),
		count(*) filter (where subject in ('bob', 'linked-again')) from github_reader_proofs`).Scan(&endedProofs, &keptProofs); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_connections
		where subject = 'unlinked' and state = 'unlinked' and connection_generation = 8`).Scan(&unlinked); err != nil {
		t.Fatal(err)
	}
	if endedRows != 2 || endedProofs != 0 || keptProofs != 2 || unlinked != 1 || readKept() != kept {
		t.Fatalf("ended rows=%d, their proofs=%d, the proofs of bob and of the connection linked after the revocation=%d, unchanged unlinked=%d; those two connections before %s and after %s",
			endedRows, endedProofs, keptProofs, unlinked, kept, readKept())
	}
}

func TestARevocationEndsAConnectionWhoseTokenWasRefreshedAfterIt(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	connections, c := expiredConnection(t, database)
	var revokedAt time.Time
	if err := database.Pool.QueryRow(t.Context(), `select clock_timestamp()`).Scan(&revokedAt); err != nil {
		t.Fatal(err)
	}
	next, err := connections.Refresh(t.Context(), c, &heldProvider{answer: rotatedPair})
	if err != nil || next.TokenGeneration != c.TokenGeneration+1 {
		t.Fatalf("setup: refresh the token: %+v, %v", next, err)
	}
	if ended := endAuthorityForTest(t, database, GitHubAuthorityChange{GitHubUserID: c.GitHubUserID, RevokedAt: revokedAt}); ended.Connections != 1 {
		t.Fatalf("the revocation ended %d connections, want the one linked before it whose token was refreshed after it", ended.Connections)
	}
}

func TestGitHubAuthorityEventGenerationRejectsConcurrentColdRead(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	cache := GitHubSnippets{Pool: database.Pool}
	claim, won, err := cache.Claim(t.Context(), "acme/old-name", "cold")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	ended := endAuthorityForTest(t, database, GitHubAuthorityChange{RepositoryIDs: []int64{3130}})
	if ended.Repositories != 1 {
		t.Fatalf("moved %d generations, want the cold claim's row", ended.Repositories)
	}
	published, err := cache.Publish(t.Context(), claim, GitHubPublication{RepositoryID: 3130,
		Decision: &githubauthority.Decision{Visibility: githubauthority.Public, DecidedAt: claim.StartedAt},
		Files:    []GitHubFile{{Commit: "commit", Path: "main.go", Content: "immutable bytes"}}})
	if err != nil || !published {
		t.Fatalf("publish completed read: %t %v", published, err)
	}
	authority, err := cache.Authority(t.Context(), claim.Repository, githubauthority.Reader{})
	if err != nil {
		t.Fatal(err)
	}
	if verdict, _ := githubauthority.Judge(authority.State); authority.Generation != 1 || verdict == githubauthority.Serve {
		t.Fatalf("old answer restored authority: %+v", authority)
	}
}

func TestGitHubAuthorityEventRepositoryIDsMoveARepositoryAfterAnAppDenial(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	cache := GitHubSnippets{Pool: database.Pool}
	const repo = "acme/widgets"
	for _, publication := range []GitHubPublication{
		{RepositoryID: 31, Decision: &githubauthority.Decision{Visibility: githubauthority.Public}},
		{Decision: &githubauthority.Decision{}},
	} {
		claim, won, err := cache.Claim(t.Context(), repo, "visibility")
		if err != nil || !won {
			t.Fatalf("claim: %v %v", won, err)
		}
		publication.Decision.DecidedAt = claim.StartedAt
		if ok, err := cache.Publish(t.Context(), claim, publication); err != nil || !ok {
			t.Fatalf("publish the decision of repository id %d: %v %v", publication.RepositoryID, ok, err)
		}
	}
	ended := endAuthorityForTest(t, database, GitHubAuthorityChange{RepositoryIDs: []int64{44}})
	generations, err := cache.Generations(t.Context(), []string{repo})
	if err != nil {
		t.Fatal(err)
	}
	if ended.Repositories != 1 || generations[repo] != 1 {
		t.Fatalf("ended %+v generations %v: an event naming ids alone left the App-denied repository's generation", ended, generations)
	}
}

func TestGitHubAuthorityEventRepositoryIDsInvalidateAliasesOnly(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	githubAuthorityExec(t, database, `insert into github_repository_generations (repository,repository_id,generation)
		values ('acme/old',3130,2),('acme/new',3130,4),('acme/untouched',44,8)`)
	ended := endAuthorityForTest(t, database, GitHubAuthorityChange{RepositoryIDs: []int64{3130}})
	generations, err := (GitHubSnippets{Pool: database.Pool}).Generations(t.Context(), []string{"acme/old", "acme/new", "acme/untouched"})
	if err != nil {
		t.Fatal(err)
	}
	if ended.Repositories != 2 || generations["acme/old"] != 3 || generations["acme/new"] != 5 || generations["acme/untouched"] != 8 {
		t.Fatalf("ended %+v generations %v", ended, generations)
	}
}

func TestGitHubAuthorityEventTruncatedInstallationInvalidatesEveryRepository(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	githubAuthorityExec(t, database, `insert into github_repository_generations (repository,repository_id,generation)
		values ('acme/one',31,2),('acme/two',32,4)`)
	githubAuthorityExec(t, database, `insert into github_repository_visibility
		(repository,repository_id,visibility,generation,validated_at)
		select repository,repository_id,'PUBLIC',generation,clock_timestamp() from github_repository_generations`)
	ended := endAuthorityForTest(t, database, GitHubAuthorityChange{EveryRepository: true})
	if ended.Repositories != 2 {
		t.Fatalf("invalidated %d repositories, want both", ended.Repositories)
	}
	for _, repository := range []string{"acme/one", "acme/two"} {
		authority, err := (GitHubSnippets{Pool: database.Pool}).Authority(t.Context(), repository, githubauthority.Reader{})
		if err != nil {
			t.Fatal(err)
		}
		if verdict, _ := githubauthority.Judge(authority.State); verdict == githubauthority.Serve {
			t.Fatalf("truncated installation list left PUBLIC authority on %s", repository)
		}
	}
}
