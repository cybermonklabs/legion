package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubauthority"
)

var gitHubSnippetTables = []string{
	"github_read_claims", "github_reader_proofs", "github_repository_generations",
	"github_repository_visibility", "github_snippet_files", "github_snippet_refs",
}

var gitHubSnippetRules = []OwnerRule{
	OwnerReadsGitHubSnippetAuthority, OwnerClaimsGitHubSnippetRead, OwnerReadsGitHubSnippetCache,
	OwnerPublishesGitHubSnippetRead, OwnerReadsGitHubSnippetGenerations,
}

func gitHubSnippetsClosedToRequests(t *testing.T) (*Store, GitHubSnippets, context.Context, githubauthority.Reader) {
	t.Helper()
	database := openTestStore(t)
	_, reader := githubAuthorityConnection(t, database)
	githubAuthorityExec(t, database, `alter table github_connections enable row level security`)
	turnRowSecurityOnForTest(t, database)
	requests, err := OpenRequestPoolForTest(t.Context(), database.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithOwnerRules(WithViewer(t.Context(), Viewer{Person: "alice"}), "GET /snippet", gitHubSnippetRules)
	return database, GitHubSnippets{Pool: requests}, ctx, reader
}

type gitHubSnippetRows struct{ claims, decisions, proofs, files, refs int }

func countGitHubSnippetRows(t *testing.T, ctx context.Context, q Queryer) gitHubSnippetRows {
	t.Helper()
	var rows gitHubSnippetRows
	if err := q.QueryRow(ctx, `select (select count(*) from github_read_claims), (select count(*) from github_repository_visibility),
		(select count(*) from github_reader_proofs), (select count(*) from github_snippet_files), (select count(*) from github_snippet_refs)`).
		Scan(&rows.claims, &rows.decisions, &rows.proofs, &rows.files, &rows.refs); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestARequestKeepsGitHubFilesInTablesItCannotRead(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := gitHubSnippetsClosedToRequests(t)
	const repository, blob = "acme/widgets", "main/main.go"
	claim, won, err := cache.Claim(ctx, repository, "file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	if _, won, err := cache.Claim(ctx, repository, "file"); err != nil || won {
		t.Fatalf("a second claim of a held read: %t %v", won, err)
	}
	stored := GitHubFile{Commit: strings.Repeat("a", 40), Path: "main.go", Content: "private source\n"}
	published, err := cache.Publish(ctx, claim, GitHubPublication{
		RepositoryID: 3130,
		Decision:     &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt},
		Reader:       &reader.Key, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []GitHubFile{stored}, Blob: blob, ResolvedAt: claim.StartedAt,
	})
	if err != nil || !published {
		t.Fatalf("publish: %t %v", published, err)
	}
	authority, err := cache.Authority(ctx, repository, reader)
	if err != nil {
		t.Fatal(err)
	}
	if verdict, _ := githubauthority.Judge(authority.State); verdict != githubauthority.Serve {
		t.Errorf("the reader whose proof was stored is judged %v, want served", verdict)
	}
	other := reader
	other.Key.Subject = "bob"
	if authority, err := cache.Authority(ctx, repository, other); err != nil || authority.Proof != nil {
		t.Errorf("another reader's evidence holds the proof %+v, %v, want none", authority.Proof, err)
	}
	if file, held, err := cache.File(ctx, repository, stored.Commit, stored.Path); err != nil || !held || file != stored {
		t.Errorf("the stored file reads %+v, %t, %v, want %+v", file, held, err, stored)
	}
	if file, _, held, err := cache.Ref(ctx, repository, blob, claim.StartedAt.Add(time.Second)); err != nil || !held || file != stored {
		t.Errorf("the stored branch reads %+v, %t, %v, want %+v", file, held, err, stored)
	}
	githubAuthorityExec(t, database, `update github_repository_generations set generation = 7 where repository = $1`, repository)
	for name, ctx := range map[string]context.Context{"the declared rule": ctx, "the server's own work": WithSystemWork(t.Context())} {
		if generations, err := cache.Generations(ctx, []string{repository, "acme/unread"}); err != nil || len(generations) != 1 || generations[repository] != 7 {
			t.Errorf("under %s the generations read %v, %v, want %s at 7 alone", name, generations, err, repository)
		}
	}
	if rows, want := countGitHubSnippetRows(t, t.Context(), database.Pool), (gitHubSnippetRows{decisions: 1, proofs: 1, files: 1, refs: 1}); rows != want {
		t.Errorf("the tables hold %+v, want %+v", rows, want)
	}
	for _, table := range gitHubSnippetTables {
		if _, err := cache.Pool.Exec(ctx, `select from `+table); !ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("the request's own statement on %s is answered %v, want SQLSTATE %s", table, err, pgerrcode.InsufficientPrivilege)
		}
	}
}

func TestEachStepOfAGitHubSnippetNeedsItsOwnRuleAlone(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := gitHubSnippetsClosedToRequests(t)
	const repository = "acme/widgets"
	claims := map[string]GitHubReadClaim{}
	for _, key := range []string{"released", "published"} {
		claim, won, err := cache.Claim(ctx, repository, key)
		if err != nil || !won {
			t.Fatalf("claim %s: %t %v", key, won, err)
		}
		claims[key] = claim
	}
	file := GitHubFile{Commit: strings.Repeat("a", 40), Path: "main.go", Content: "source\n"}
	steps := []struct {
		name string
		rule OwnerRule
		run  func(context.Context) error
	}{
		{"Authority", OwnerReadsGitHubSnippetAuthority, func(ctx context.Context) error {
			_, err := cache.Authority(ctx, repository, reader)
			return err
		}},
		{"Claim", OwnerClaimsGitHubSnippetRead, func(ctx context.Context) error {
			_, _, err := cache.Claim(ctx, repository, "new")
			return err
		}},
		{"Release", OwnerClaimsGitHubSnippetRead, func(ctx context.Context) error {
			return cache.Release(ctx, claims["released"])
		}},
		{"File", OwnerReadsGitHubSnippetCache, func(ctx context.Context) error {
			_, _, err := cache.File(ctx, repository, file.Commit, file.Path)
			return err
		}},
		{"Ref", OwnerReadsGitHubSnippetCache, func(ctx context.Context) error {
			_, _, _, err := cache.Ref(ctx, repository, "main/main.go", claims["published"].StartedAt)
			return err
		}},
		{"Publish", OwnerPublishesGitHubSnippetRead, func(ctx context.Context) error {
			_, err := cache.Publish(ctx, claims["published"], GitHubPublication{Files: []GitHubFile{file}})
			return err
		}},
		{"Generations", OwnerReadsGitHubSnippetGenerations, func(ctx context.Context) error {
			_, err := cache.Generations(ctx, []string{repository})
			return err
		}},
	}
	for _, step := range steps {
		others := slices.DeleteFunc(slices.Clone(gitHubSnippetRules), func(rule OwnerRule) bool { return rule == step.rule })
		if err := step.run(WithOwnerRules(ctx, "GET /others", others)); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("%s under every rule but its own answers %v, want it refused", step.name, err)
		}
	}
	if rows, want := countGitHubSnippetRows(t, t.Context(), database.Pool), (gitHubSnippetRows{claims: 2}); rows != want {
		t.Errorf("after the refused steps the tables hold %+v, want %+v", rows, want)
	}
	for _, step := range steps {
		if err := step.run(WithOwnerRules(ctx, "GET /alone", []OwnerRule{step.rule})); err != nil {
			t.Errorf("%s under its own rule alone: %v", step.name, err)
		}
	}
	if rows, want := countGitHubSnippetRows(t, t.Context(), database.Pool), (gitHubSnippetRows{claims: 1, files: 1}); rows != want {
		t.Errorf("after the allowed steps the tables hold %+v, want %+v", rows, want)
	}
}

func TestARequestThatDisconnectsGitHubDeletesItsPersonsProofs(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := gitHubSnippetsClosedToRequests(t)
	githubAuthorityExec(t, database, `alter table github_connections disable row level security`)
	claim, won, err := cache.Claim(ctx, "acme/widgets", "file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	if published, err := cache.Publish(ctx, claim, GitHubPublication{
		Reader: &reader.Key, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
	}); err != nil || !published {
		t.Fatalf("publish the proof: %t %v", published, err)
	}
	connections := NewGitHubConnections(cache.Pool, testSigningKey)
	person := auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject}
	want := func(when string, state string, proofs int) {
		t.Helper()
		var stored string
		if err := database.Pool.QueryRow(t.Context(), `select state from github_connections`).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if rows := countGitHubSnippetRows(t, t.Context(), database.Pool); stored != state || rows.proofs != proofs {
			t.Errorf("%s the account is %s with %d proofs, want %s with %d", when, stored, rows.proofs, state, proofs)
		}
	}
	if _, err := connections.Unlink(ctx, person, nil); !errors.Is(err, ErrOwnerRuleNotDeclared) {
		t.Errorf("a route without the rule disconnects the account: %v", err)
	}
	want("after the refused disconnect", "connected", 1)
	if _, err := connections.Unlink(WithOwnerRules(ctx, "DELETE /me/github-account", []OwnerRule{OwnerEndsGitHubReaderProofs}), person, nil); err != nil {
		t.Error(err)
	}
	want("after the disconnect", "unlinked", 0)
}

func TestAGitHubPublicationThatFailsStoresNoPartOfItself(t *testing.T) {
	t.Parallel()
	database, cache, ctx, reader := gitHubSnippetsClosedToRequests(t)
	githubAuthorityExec(t, database, `alter table github_snippet_files add constraint refuses_a_path check (path <> 'refused.go')`)
	claim, won, err := cache.Claim(ctx, "acme/widgets", "file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	commit := strings.Repeat("a", 40)
	publication := GitHubPublication{
		RepositoryID: 3130,
		Decision:     &githubauthority.Decision{Visibility: githubauthority.Private, DecidedAt: claim.StartedAt},
		Reader:       &reader.Key, Proof: &githubauthority.Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []GitHubFile{{Commit: commit, Path: "main.go", Content: "kept"}, {Commit: commit, Path: "refused.go", Content: "refused"}},
	}
	if published, err := cache.Publish(ctx, claim, publication); err == nil || published {
		t.Fatalf("publish a file that the table refuses: %t %v, want its error", published, err)
	}
	if rows, want := countGitHubSnippetRows(t, t.Context(), database.Pool), (gitHubSnippetRows{claims: 1}); rows != want {
		t.Errorf("after the failed publication the tables hold %+v, want %+v", rows, want)
	}
	publication.Files = publication.Files[:1]
	if published, err := cache.Publish(ctx, claim, publication); err != nil || !published {
		t.Fatalf("publish again with the claim still held: %t %v", published, err)
	}
	if rows, want := countGitHubSnippetRows(t, t.Context(), database.Pool), (gitHubSnippetRows{decisions: 1, proofs: 1, files: 1}); rows != want {
		t.Errorf("after the second publication the tables hold %+v, want %+v", rows, want)
	}
}
