package store

import (
	"testing"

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
	githubAuthorityExec(t, database, `insert into github_reader_proofs
		(issuer,subject,github_user_id,connection_generation,token_generation,repository,repository_generation,granted,validated_at)
		select issuer,subject,github_user_id,connection_generation,token_generation,'acme/widgets',0,true,clock_timestamp()
		from github_connections where state = 'connected'`)
	readBob := func() string {
		var snapshot string
		if err := database.Pool.QueryRow(t.Context(), `select row_to_json(c)::text from github_connections c where subject = 'bob'`).Scan(&snapshot); err != nil {
			t.Fatal(err)
		}
		return snapshot
	}
	bob := readBob()
	ended := endAuthorityForTest(t, database, GitHubAuthorityChange{GitHubUserID: reader.Key.GitHubUserID})
	if ended.Connections != 2 || ended.Repositories != 0 {
		t.Fatalf("ended %+v, want two connections and no repository", ended)
	}
	var endedRows, bobProofs, aliceProofs, unlinked int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_connections where github_user_id = 10
		and state = 'reconnect_required' and access_token is null and refresh_token is null
		and connection_generation = case subject when 'alice' then 3 else 5 end`).Scan(&endedRows); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) filter (where github_user_id = 10),
		count(*) filter (where github_user_id = 20) from github_reader_proofs`).Scan(&aliceProofs, &bobProofs); err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_connections
		where subject = 'unlinked' and state = 'unlinked' and connection_generation = 8`).Scan(&unlinked); err != nil {
		t.Fatal(err)
	}
	if endedRows != 2 || aliceProofs != 0 || bobProofs != 1 || unlinked != 1 || readBob() != bob {
		t.Fatalf("ended rows=%d revoked proofs=%d unrelated proofs=%d unchanged unlinked=%d; unrelated connection changed=%t",
			endedRows, aliceProofs, bobProofs, unlinked, readBob() != bob)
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
	// No repository id is known before the first HTTP answer. A rename or installation removal
	// must still end that answer, even though its delivery lists only a numeric id.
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

// An App's definitive absence names no repository id, so the denial it publishes leaves the
// repository's id unknown, even where an earlier answer named one. An event that names
// repositories by id alone (installation, installation_repositories) then moves that repository's
// generation, as it moves every other repository whose id is unknown.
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
