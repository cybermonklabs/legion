package github

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githuboauth"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

var snippetTables = []string{
	"github_reader_proofs", "github_repository_generations", "github_repository_visibility",
	"github_snippet_files", "github_snippet_refs",
}

var snippetRules = []ownerrule.Rule{
	OwnerReadsSnippetAuthority, OwnerClaimsSnippetRead, OwnerReadsSnippetCache,
	OwnerPublishesSnippetRead, OwnerReadsSnippetGenerations, OwnerReadsOwnTokens,
}

func snippetsClosedToRequests(t *testing.T) (*store.Store, *store.Pool, context.Context, Reader) {
	t.Helper()
	database := storetest.Open(t)
	_, reader := linkedReader(t, database)
	exec(t, database, `alter table github_connections enable row level security`)
	exec(t, database, `alter table duty_holds enable row level security`)
	requests := storetest.Request(t, database).Pool
	ctx := store.WithOwnerRules(store.WithViewer(t.Context(), store.Viewer{Person: "alice"}), "GET /snippet", snippetRules)
	return database, requests, ctx, reader
}

type snippetRows struct{ claims, decisions, proofs, files, refs int }

func countSnippetRows(t *testing.T, ctx context.Context, q store.Queryer) snippetRows {
	t.Helper()
	var rows snippetRows
	if err := q.QueryRow(ctx, `select (select count(*) from duty_holds where name like $1), (select count(*) from github_repository_visibility),
		(select count(*) from github_reader_proofs), (select count(*) from github_snippet_files), (select count(*) from github_snippet_refs)`, SnippetClaimPrefix+"%").
		Scan(&rows.claims, &rows.decisions, &rows.proofs, &rows.files, &rows.refs); err != nil {
		t.Fatal(err)
	}
	return rows
}

func TestARequestKeepsGitHubFilesInTablesItCannotRead(t *testing.T) {
	t.Parallel()
	database, requests, ctx, reader := snippetsClosedToRequests(t)
	const repository, blob = "acme/widgets", "main/main.go"
	claim, won, err := Claim(ctx, requests, repository, "file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	if _, won, err := Claim(ctx, requests, repository, "file"); err != nil || won {
		t.Fatalf("a second claim of a held read: %t %v", won, err)
	}
	stored := File{RepositoryID: 3130, Commit: strings.Repeat("a", 40), Path: "main.go", Content: "private source\n"}
	published, err := Publish(ctx, requests, claim, Publication{
		RepositoryID: stored.RepositoryID,
		Decision:     &Decision{Visibility: Private, DecidedAt: claim.StartedAt},
		Reader:       &reader.Key, Proof: &Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []File{stored}, Blob: blob, ResolvedAt: claim.StartedAt,
	})
	if err != nil || !published {
		t.Fatalf("publish: %t %v", published, err)
	}
	authority, err := Authority(ctx, requests, repository, reader)
	if err != nil {
		t.Fatal(err)
	}
	if verdict, _ := Judge(authority.State); verdict != Serve {
		t.Errorf("the reader whose proof was stored is judged %v, want served", verdict)
	}
	other := reader
	other.Key.Subject = "bob"
	if authority, err := Authority(ctx, requests, repository, other); err != nil || authority.Proof != nil {
		t.Errorf("another reader's evidence holds the proof %+v, %v, want none", authority.Proof, err)
	}
	if file, held, err := FileForNobody(ctx, requests, repository, stored.Commit, stored.Path); err != nil || !held || file != stored {
		t.Errorf("the stored file reads %+v, %t, %v, want %+v", file, held, err, stored)
	}
	if file, _, held, err := BranchForNobody(ctx, requests, repository, blob, claim.StartedAt.Add(time.Second)); err != nil || !held || file != stored {
		t.Errorf("the stored branch reads %+v, %t, %v, want %+v", file, held, err, stored)
	}
	exec(t, database, `update github_repository_generations set generation = 7 where repository = $1`, repository)
	for name, ctx := range map[string]context.Context{"the declared rule": ctx, "the server's own work": store.WithSystemWork(t.Context())} {
		if generations, err := GenerationsForNobody(ctx, requests, []string{repository, "acme/unread"}); err != nil || len(generations) != 1 || generations[repository] != 7 {
			t.Errorf("under %s the generations read %v, %v, want %s at 7 alone", name, generations, err, repository)
		}
	}
	if rows, want := countSnippetRows(t, t.Context(), database.Pool), (snippetRows{decisions: 1, proofs: 1, files: 1, refs: 1}); rows != want {
		t.Errorf("the tables hold %+v, want %+v", rows, want)
	}
	for _, table := range snippetTables {
		if _, err := requests.Exec(ctx, `select from `+table); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
			t.Errorf("the request's own statement on %s is answered %v, want SQLSTATE %s", table, err, pgerrcode.InsufficientPrivilege)
		}
	}
}

func TestEachStepOfAGitHubSnippetNeedsItsOwnRuleAlone(t *testing.T) {
	t.Parallel()
	database, requests, ctx, reader := snippetsClosedToRequests(t)
	const repository = "acme/widgets"
	claims := map[string]ReadClaim{}
	for _, key := range []string{"released", "published"} {
		claim, won, err := Claim(ctx, requests, repository, key)
		if err != nil || !won {
			t.Fatalf("claim %s: %t %v", key, won, err)
		}
		claims[key] = claim
	}
	file := File{Commit: strings.Repeat("a", 40), Path: "main.go", Content: "source\n"}
	connections := NewConnections(database.Pool, testSigningKey)
	connection, err := connections.Account(t.Context(), auth.Principal{Issuer: reader.Key.Issuer, Subject: reader.Key.Subject})
	if err != nil {
		t.Fatal(err)
	}
	provider := &heldProvider{answer: func(int) (githuboauth.Tokens, error) {
		return githuboauth.Tokens{AccessToken: "rotated_access_not_a_secret", RefreshToken: "rotated_refresh_not_a_secret", AccessExpiresIn: time.Hour}, nil
	}}
	steps := []struct {
		name string
		rule ownerrule.Rule
		run  func(context.Context) error
	}{
		{"Authority", OwnerReadsSnippetAuthority, func(ctx context.Context) error {
			_, err := Authority(ctx, requests, repository, reader)
			return err
		}},
		{"Claim", OwnerClaimsSnippetRead, func(ctx context.Context) error {
			_, _, err := Claim(ctx, requests, repository, "new")
			return err
		}},
		{"Release", OwnerClaimsSnippetRead, func(ctx context.Context) error {
			return Release(ctx, requests, claims["released"])
		}},
		{"File", OwnerReadsSnippetCache, func(ctx context.Context) error {
			_, _, err := FileForNobody(ctx, requests, repository, file.Commit, file.Path)
			return err
		}},
		{"Ref", OwnerReadsSnippetCache, func(ctx context.Context) error {
			_, _, _, err := BranchForNobody(ctx, requests, repository, "main/main.go", claims["published"].StartedAt)
			return err
		}},
		{"Publish", OwnerPublishesSnippetRead, func(ctx context.Context) error {
			_, err := Publish(ctx, requests, claims["published"], Publication{Files: []File{file}})
			return err
		}},
		{"Generations", OwnerReadsSnippetGenerations, func(ctx context.Context) error {
			_, err := GenerationsForNobody(ctx, requests, []string{repository})
			return err
		}},
		{"AccessToken", OwnerReadsOwnTokens, func(ctx context.Context) error {
			_, err := connections.AccessToken(ctx, requests, connection)
			return err
		}},
		{"Refresh", OwnerReadsOwnTokens, func(ctx context.Context) error {
			_, err := connections.Refresh(ctx, connection, provider)
			return err
		}},
	}
	for _, step := range steps {
		others := slices.DeleteFunc(slices.Clone(snippetRules), func(rule ownerrule.Rule) bool { return rule == step.rule })
		if err := step.run(store.WithOwnerRules(ctx, "GET /others", others)); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
			t.Errorf("%s under every rule but its own answers %v, want it refused", step.name, err)
		}
	}
	if rows, want := countSnippetRows(t, t.Context(), database.Pool), (snippetRows{claims: 2}); rows != want {
		t.Errorf("after the refused steps the tables hold %+v, want %+v", rows, want)
	}
	for _, step := range steps {
		if err := step.run(store.WithOwnerRules(ctx, "GET /alone", []ownerrule.Rule{step.rule})); err != nil {
			t.Errorf("%s under its own rule alone: %v", step.name, err)
		}
	}
	if rows, want := countSnippetRows(t, t.Context(), database.Pool), (snippetRows{claims: 1, files: 1}); rows != want {
		t.Errorf("after the allowed steps the tables hold %+v, want %+v", rows, want)
	}
}

func TestAGitHubPublicationThatFailsStoresNoPartOfItself(t *testing.T) {
	t.Parallel()
	database, requests, ctx, reader := snippetsClosedToRequests(t)
	exec(t, database, `alter table github_snippet_files add constraint refuses_a_path check (path <> 'refused.go')`)
	claim, won, err := Claim(ctx, requests, "acme/widgets", "file")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	commit := strings.Repeat("a", 40)
	publication := Publication{
		RepositoryID: 3130,
		Decision:     &Decision{Visibility: Private, DecidedAt: claim.StartedAt},
		Reader:       &reader.Key, Proof: &Proof{Granted: true, MadeAt: claim.StartedAt},
		Files: []File{{Commit: commit, Path: "main.go", Content: "kept"}, {Commit: commit, Path: "refused.go", Content: "refused"}},
	}
	if published, err := Publish(ctx, requests, claim, publication); err == nil || published {
		t.Fatalf("publish a file that the table refuses: %t %v, want its error", published, err)
	}
	if rows, want := countSnippetRows(t, t.Context(), database.Pool), (snippetRows{claims: 1}); rows != want {
		t.Errorf("after the failed publication the tables hold %+v, want %+v", rows, want)
	}
	publication.Files = publication.Files[:1]
	if published, err := Publish(ctx, requests, claim, publication); err != nil || !published {
		t.Fatalf("publish again with the claim still held: %t %v", published, err)
	}
	if rows, want := countSnippetRows(t, t.Context(), database.Pool), (snippetRows{decisions: 1, proofs: 1, files: 1}); rows != want {
		t.Errorf("after the second publication the tables hold %+v, want %+v", rows, want)
	}
}
