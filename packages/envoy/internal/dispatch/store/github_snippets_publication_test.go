package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
)

func TestGitHubSnippetOwnerPublicationRollsBackAuthorityFilesAndClaimDeletion(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := githubSnippetOwnerFixture(t)
	githubAuthorityExec(t, database, `alter table github_snippet_files add constraint snippet_publication_probe check (path <> 'reject.go')`)
	claim, won, err := cache.Claim(ctx, "acme/widgets", "rollback")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	key := reader.Key
	publication := GitHubPublication{RepositoryID: 3130,
		Decision: &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt},
		Reader:   &key, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []GitHubFile{
			{Commit: strings.Repeat("a", 40), Path: "main.go", Content: "first file"},
			{Commit: strings.Repeat("a", 40), Path: "reject.go", Content: "refused file"},
		},
	}
	if ok, err := cache.Publish(ctx, claim, publication); err == nil || ok {
		t.Fatalf("refused publication: %t %v", ok, err)
	}
	var claims, decisions, proofs, files int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from github_read_claims),
		(select count(*) from github_repository_visibility), (select count(*) from github_reader_proofs),
		(select count(*) from github_snippet_files)`).Scan(&claims, &decisions, &proofs, &files); err != nil || claims != 1 || decisions != 0 || proofs != 0 || files != 0 {
		t.Fatalf("rolled back publication: claims=%d decisions=%d proofs=%d files=%d error=%v", claims, decisions, proofs, files, err)
	}
	requireGitHubSnippetBackingHidden(t, ctx, cache.Pool)
	publication.Files = publication.Files[:1]
	if ok, err := cache.Publish(ctx, claim, publication); err != nil || !ok {
		t.Fatalf("publish with the retained claim: %t %v", ok, err)
	}
	authority, err := cache.Authority(ctx, claim.Repository, reader)
	if err != nil {
		t.Fatal(err)
	}
	if verdict, _ := githubauthority.Judge(authority.State); verdict != githubauthority.Serve {
		t.Fatalf("authority after the corrected publication: %v", verdict)
	}
	requireGitHubSnippetBackingHidden(t, ctx, cache.Pool)
}

func TestGitHubSnippetOwnerPublicationRejectsExpiredClaimAndCredential(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := githubSnippetOwnerFixture(t)
	claim, won, err := cache.Claim(ctx, "acme/widgets", "expired")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	key := reader.Key
	publication := GitHubPublication{RepositoryID: 3130,
		Decision: &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt},
		Reader:   &key, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []GitHubFile{{Commit: strings.Repeat("b", 40), Path: "main.go", Content: "immutable bytes"}},
	}
	githubAuthorityExec(t, database, `update github_read_claims set lease_until = clock_timestamp() where read_key = $1`, claim.Key)
	if ok, err := cache.Publish(ctx, claim, publication); err != nil || ok {
		t.Fatalf("expired claimant: %t %v", ok, err)
	}
	var decisions, proofs, files int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from github_repository_visibility),
		(select count(*) from github_reader_proofs), (select count(*) from github_snippet_files)`).Scan(&decisions, &proofs, &files); err != nil || decisions != 0 || proofs != 0 || files != 0 {
		t.Fatalf("expired claim effects: decisions=%d proofs=%d files=%d error=%v", decisions, proofs, files, err)
	}
	claim, won, err = cache.Claim(ctx, claim.Repository, claim.Key)
	if err != nil || !won {
		t.Fatalf("replacement claim: %t %v", won, err)
	}
	publication.Decision.DecidedAt = claim.StartedAt
	publication.Proof.MadeAt = claim.StartedAt
	githubAuthorityExec(t, database, `update github_connections set access_expires_at = clock_timestamp() where issuer = $1 and subject = $2`, key.Issuer, key.Subject)
	if ok, err := cache.Publish(ctx, claim, publication); err != nil || !ok {
		t.Fatalf("publication after credential expiry: %t %v", ok, err)
	}
	authority, err := cache.Authority(ctx, claim.Repository, reader)
	if err != nil || authority.Proof != nil || authority.Decision == nil {
		t.Fatalf("expired credential authority: %+v %v", authority, err)
	}
	if verdict, _ := githubauthority.Judge(authority.State); verdict == githubauthority.Serve {
		t.Fatal("an expired credential's publication supplied private authority")
	}
	requireGitHubSnippetBackingHidden(t, ctx, cache.Pool)
}
