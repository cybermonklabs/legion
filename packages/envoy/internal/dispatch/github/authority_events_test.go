package github

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func endAuthorityForTest(t *testing.T, database *store.Store, change AuthorityChange) AuthorityEnded {
	t.Helper()
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	ended, err := EndAuthority(t.Context(), tx, change)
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
	database := storetest.Open(t)
	_, reader := linkedReader(t, database)
	exec(t, database, `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token, refresh_token, connection_generation, token_generation)
		select 'https://other.example', 'same-user', state, github_user_id, github_login, access_token, refresh_token, 4, 5
		from github_connections where subject = 'alice'`)
	exec(t, database, `insert into github_connections
		(issuer, subject, state, github_user_id, github_login, access_token, connection_generation, token_generation)
		values ('https://issuer.example','bob','connected',20,'bob','gh1:throwaway',6,7),
		('https://issuer.example','unlinked','unlinked',10,'alice',null,8,9)`)
	exec(t, database, `insert into github_reader_proofs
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
	ended := endAuthorityForTest(t, database, AuthorityChange{GitHubUserID: reader.Key.GitHubUserID})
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
	database := storetest.Open(t)
	claim, won, err := Claim(t.Context(), database.Pool, "acme/old-name", "cold")
	if err != nil || !won {
		t.Fatalf("claim: %v %v", won, err)
	}
	ended := endAuthorityForTest(t, database, AuthorityChange{RepositoryIDs: []int64{3130}})
	if ended.Repositories != 1 {
		t.Fatalf("moved %d generations, want the cold claim's row", ended.Repositories)
	}
	published, err := Publish(t.Context(), database.Pool, claim, Publication{RepositoryID: 3130,
		Decision: &Decision{Visibility: Public, DecidedAt: claim.StartedAt},
		Files:    []File{{Commit: "commit", Path: "main.go", Content: "immutable bytes"}}})
	if err != nil || !published {
		t.Fatalf("publish completed read: %t %v", published, err)
	}
	authority, err := Authority(t.Context(), database.Pool, claim.Repository, Reader{})
	if err != nil {
		t.Fatal(err)
	}
	if verdict, _ := Judge(authority.State); authority.Generation != 1 || verdict == Serve {
		t.Fatalf("old answer restored authority: %+v", authority)
	}
}

func TestGitHubAuthorityEventRepositoryIDsMoveARepositoryAfterAnAppDenial(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repo = "acme/widgets"
	for _, publication := range []Publication{
		{RepositoryID: 31, Decision: &Decision{Visibility: Public}},
		{Decision: &Decision{}},
	} {
		claim, won, err := Claim(t.Context(), database.Pool, repo, "visibility")
		if err != nil || !won {
			t.Fatalf("claim: %v %v", won, err)
		}
		publication.Decision.DecidedAt = claim.StartedAt
		if ok, err := Publish(t.Context(), database.Pool, claim, publication); err != nil || !ok {
			t.Fatalf("publish the decision of repository id %d: %v %v", publication.RepositoryID, ok, err)
		}
	}
	ended := endAuthorityForTest(t, database, AuthorityChange{RepositoryIDs: []int64{44}})
	generations, err := GenerationsForNobody(t.Context(), database.Pool, []string{repo})
	if err != nil {
		t.Fatal(err)
	}
	if ended.Repositories != 1 || generations[repo] != 1 {
		t.Fatalf("ended %+v generations %v: an event naming ids alone left the App-denied repository's generation", ended, generations)
	}
}

func TestGitHubAuthorityEventRepositoryIDsInvalidateAliasesOnly(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	exec(t, database, `insert into github_repository_generations (repository,repository_id,generation)
		values ('acme/old',3130,2),('acme/new',3130,4),('acme/untouched',44,8)`)
	ended := endAuthorityForTest(t, database, AuthorityChange{RepositoryIDs: []int64{3130}})
	generations, err := GenerationsForNobody(t.Context(), database.Pool, []string{"acme/old", "acme/new", "acme/untouched"})
	if err != nil {
		t.Fatal(err)
	}
	if ended.Repositories != 2 || generations["acme/old"] != 3 || generations["acme/new"] != 5 || generations["acme/untouched"] != 8 {
		t.Fatalf("ended %+v generations %v", ended, generations)
	}
}

func TestGitHubAuthorityEventTruncatedInstallationInvalidatesEveryRepository(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	exec(t, database, `insert into github_repository_generations (repository,repository_id,generation)
		values ('acme/one',31,2),('acme/two',32,4)`)
	exec(t, database, `insert into github_repository_visibility
		(repository,repository_id,visibility,generation,validated_at)
		select repository,repository_id,'PUBLIC',generation,clock_timestamp() from github_repository_generations`)
	ended := endAuthorityForTest(t, database, AuthorityChange{EveryRepository: true})
	if ended.Repositories != 2 {
		t.Fatalf("invalidated %d repositories, want both", ended.Repositories)
	}
	for _, repository := range []string{"acme/one", "acme/two"} {
		authority, err := Authority(t.Context(), database.Pool, repository, Reader{})
		if err != nil {
			t.Fatal(err)
		}
		if verdict, _ := Judge(authority.State); verdict == Serve {
			t.Fatalf("truncated installation list left PUBLIC authority on %s", repository)
		}
	}
}
