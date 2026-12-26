package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
)

func githubSnippetOwnerFixture(t *testing.T) (*Store, GitHubSnippets, context.Context, githubauthority.Reader) {
	t.Helper()
	database := openTestStore(t)
	_, reader := githubAuthorityConnection(t, database)
	for _, table := range githubSnippetBackingTables {
		relation := pgx.Identifier{"public", table}.Sanitize()
		githubAuthorityExec(t, database, `alter table `+relation+` enable row level security;
			create policy snippet_backing_probe on `+relation+` as restrictive to dispatch_app using (false) with check (false)`)
	}
	pool, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithOwnerRules(WithViewer(t.Context(), Viewer{Person: "alice", Sees: []string{"PUB"}}),
		"GET /repositories/acme/widgets/snippet", githubSnippetBackingRules)
	return database, GitHubSnippets{Pool: pool}, ctx, reader
}

var githubSnippetBackingTables = []string{
	"github_repository_generations", "github_repository_visibility", "github_reader_proofs",
	"github_read_claims", "github_snippet_files", "github_snippet_refs",
}

var githubSnippetBackingRules = []OwnerRule{
	OwnerReadsGitHubSnippetAuthority, OwnerClaimsGitHubSnippetRead, OwnerReadsGitHubSnippetCache,
	OwnerPublishesGitHubSnippetRead, OwnerReadsGitHubSnippetGenerations,
}

func requireGitHubSnippetBackingHidden(t *testing.T, ctx context.Context, pool *Pool) {
	t.Helper()
	for _, table := range githubSnippetBackingTables {
		var role string
		var rows int
		if err := pool.QueryRow(ctx, `select current_user::text, (select count(*) from `+
			pgx.Identifier{"public", table}.Sanitize()+`)`).Scan(&role, &rows); err != nil || role != RequestRole || rows != 0 {
			t.Fatalf("raw %s: role=%q rows=%d error=%v, want dispatch_app and no rows", table, role, rows, err)
		}
	}
}

func TestGitHubSnippetOwnerBackingPreservesAuthorityAndCacheBoundaries(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := githubSnippetOwnerFixture(t)
	const repo = "acme/widgets"
	githubAuthorityExec(t, database, `insert into github_repository_generations (repository, generation) values ($1, 7)`, repo)
	claim, won, err := cache.Claim(ctx, repo, "private-file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	if _, won, err := cache.Claim(ctx, repo, claim.Key); err != nil || won {
		t.Fatalf("competing claim: %t %v", won, err)
	}
	other := claim
	other.ID = "00000000-0000-0000-0000-000000000001"
	if err := cache.Release(ctx, other); err != nil {
		t.Fatal(err)
	}
	key := reader.Key
	publication := GitHubPublication{
		Generation: 7, RepositoryID: 3130,
		Decision: &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt, Generation: 7},
		Reader:   &key, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []GitHubFile{{Commit: strings.Repeat("a", 40), Path: "main.go", Content: "private source\n"}},
		Blob:  "main/main.go", ResolvedAt: claim.StartedAt,
	}
	if ok, err := cache.Publish(ctx, claim, publication); err != nil || !ok {
		t.Fatalf("publish: %t %v", ok, err)
	}
	authority, err := cache.Authority(ctx, repo, reader)
	if err != nil || authority.Generation != 7 || authority.RepositoryID != 3130 || authority.Proof == nil || !authority.Proof.Granted {
		t.Fatalf("authority: %+v %v", authority, err)
	}
	if verdict, _ := githubauthority.Judge(authority.State); verdict != githubauthority.Serve {
		t.Fatalf("published private authority: %v", verdict)
	}
	otherReader := reader
	otherReader.Key.Subject = "bob"
	if authority, err := cache.Authority(ctx, repo, otherReader); err != nil || authority.Proof != nil {
		t.Fatalf("another reader's authority: %+v %v", authority, err)
	}
	file, held, err := cache.File(ctx, repo, publication.Files[0].Commit, "main.go")
	if err != nil || !held || file.Content != "private source\n" {
		t.Fatalf("file: %+v %t %v", file, held, err)
	}
	if _, held, err := cache.File(ctx, "acme/other", file.Commit, file.Path); err != nil || held {
		t.Fatalf("another repository's file: %t %v", held, err)
	}
	if file, at, held, err := cache.Ref(ctx, repo, publication.Blob, claim.StartedAt.Add(GitHubSnippetBranchFresh-time.Nanosecond)); err != nil || !held || file.Content != "private source\n" || !at.Equal(claim.StartedAt) {
		t.Fatalf("fresh ref: %+v %s %t %v", file, at, held, err)
	}
	if _, _, held, err := cache.Ref(ctx, repo, publication.Blob, claim.StartedAt.Add(GitHubSnippetBranchFresh)); err != nil || held {
		t.Fatalf("ref at expiry: %t %v", held, err)
	}
	generations, err := cache.Generations(ctx, []string{repo, "acme/missing"})
	if err != nil || len(generations) != 1 || generations[repo] != 7 {
		t.Fatalf("generations: %v %v", generations, err)
	}
	released, won, err := cache.Claim(ctx, repo, "release")
	if err != nil || !won {
		t.Fatalf("release claim: %t %v", won, err)
	}
	if err := cache.Release(ctx, released); err != nil {
		t.Fatal(err)
	}
	var claims int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_read_claims`).Scan(&claims); err != nil || claims != 0 {
		t.Fatalf("remaining claims: %d %v", claims, err)
	}
	requireGitHubSnippetBackingHidden(t, ctx, cache.Pool)
	undeclared := WithViewer(t.Context(), Viewer{})
	generations, err = cache.Generations(undeclared, []string{repo})
	if err != nil || len(generations) != 1 || generations[repo] != 7 {
		t.Fatalf("system caller without a route declaration: %v %v", generations, err)
	}
}

func TestGitHubSnippetMissingOwnerRulesPreventBackingOutputs(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := githubSnippetOwnerFixture(t)
	const repo = "acme/widgets"
	claim, won, err := cache.Claim(ctx, repo, "publication")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	publication := GitHubPublication{RepositoryID: 3130,
		Decision: &githubauthority.Decision{Visibility: githubauthority.Public, DecidedAt: claim.StartedAt},
		Files:    []GitHubFile{{Commit: strings.Repeat("b", 40), Path: "main.go", Content: "not published"}},
	}
	without := func(rule OwnerRule) context.Context {
		return WithOwnerRules(ctx, "GET /without-rule", slices.DeleteFunc(slices.Clone(githubSnippetBackingRules), func(candidate OwnerRule) bool { return candidate == rule }))
	}
	if authority, err := cache.Authority(without(OwnerReadsGitHubSnippetAuthority), repo, reader); !errors.Is(err, ErrOwnerRuleNotDeclared) || authority.Decision != nil || authority.Proof != nil {
		t.Fatalf("undeclared authority: %+v %v", authority, err)
	}
	if _, won, err := cache.Claim(without(OwnerClaimsGitHubSnippetRead), repo, "undeclared"); !errors.Is(err, ErrOwnerRuleNotDeclared) || won {
		t.Fatalf("undeclared claim: %t %v", won, err)
	}
	if err := cache.Release(without(OwnerClaimsGitHubSnippetRead), claim); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Fatalf("undeclared release: %v", err)
	}
	if ok, err := cache.Publish(without(OwnerPublishesGitHubSnippetRead), claim, publication); !errors.Is(err, ErrOwnerRuleNotDeclared) || ok {
		t.Fatalf("undeclared publication: %t %v", ok, err)
	}
	var claims, files, decisions int
	if err := database.Pool.QueryRow(t.Context(), `select (select count(*) from github_read_claims),
		(select count(*) from github_snippet_files), (select count(*) from github_repository_visibility)`).Scan(&claims, &files, &decisions); err != nil || claims != 1 || files != 0 || decisions != 0 {
		t.Fatalf("refused backing effects: claims=%d files=%d decisions=%d error=%v", claims, files, decisions, err)
	}
	if ok, err := cache.Publish(ctx, claim, publication); err != nil || !ok {
		t.Fatalf("declared publication: %t %v", ok, err)
	}
	if file, held, err := cache.File(without(OwnerReadsGitHubSnippetCache), repo, publication.Files[0].Commit, "main.go"); !errors.Is(err, ErrOwnerRuleNotDeclared) || held || file.Content != "" {
		t.Fatalf("undeclared file: %+v %t %v", file, held, err)
	}
	if _, _, held, err := cache.Ref(without(OwnerReadsGitHubSnippetCache), repo, "main/main.go", claim.StartedAt); !errors.Is(err, ErrOwnerRuleNotDeclared) || held {
		t.Fatalf("undeclared ref: %t %v", held, err)
	}
	if generations, err := cache.Generations(without(OwnerReadsGitHubSnippetGenerations), []string{repo}); !errors.Is(err, ErrOwnerRuleNotDeclared) || len(generations) != 0 {
		t.Fatalf("undeclared generations: %v %v", generations, err)
	}
	requireGitHubSnippetBackingHidden(t, ctx, cache.Pool)
}
