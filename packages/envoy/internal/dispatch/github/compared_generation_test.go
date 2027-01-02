package github

import (
	"errors"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestARequestStartsAComparedRepositorysGenerationUnderItsRuleAlone: a request whose own role may not
// touch github_repository_generations makes the row of a compared repository under
// OwnerStartsComparedGeneration, once, and reads the generation that the row has; a route that does
// not declare the rule is refused, and the request's own statement is refused too.
func TestARequestStartsAComparedRepositorysGenerationUnderItsRuleAlone(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	requests := storetest.Request(t, database).Pool
	viewer := store.WithViewer(t.Context(), store.Viewer{Person: "alice"})
	const repository = "acme/widgets"
	count := func() int {
		t.Helper()
		var rows int
		if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_repository_generations where repository = $1`, repository).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		return rows
	}

	others := store.WithOwnerRules(viewer, "GET /others", []ownerrule.Rule{OwnerReadsSnippetGenerations, OwnerClaimsSnippetRead})
	if _, err := StartGenerationForNobody(others, requests, repository); !errors.Is(err, store.ErrOwnerRuleNotDeclared) {
		t.Fatalf("a route without the rule starts the generation: %v, want %v", err, store.ErrOwnerRuleNotDeclared)
	}
	if rows := count(); rows != 0 {
		t.Fatalf("the refused start left %d rows, want none", rows)
	}

	declared := store.WithOwnerRules(viewer, "GET /compare", []ownerrule.Rule{OwnerStartsComparedGeneration})
	if generation, err := StartGenerationForNobody(declared, requests, repository); err != nil || generation != 0 {
		t.Fatalf("the first start answers %d, %v, want generation 0", generation, err)
	}
	exec(t, database, `update github_repository_generations set generation = 4 where repository = $1`, repository)
	if generation, err := StartGenerationForNobody(declared, requests, repository); err != nil || generation != 4 {
		t.Fatalf("a start of a repository that has its row answers %d, %v, want its generation 4", generation, err)
	}
	if rows := count(); rows != 1 {
		t.Errorf("two starts left %d rows of the repository, want one", rows)
	}
	if _, err := requests.Exec(declared, `insert into github_repository_generations (repository) values ('acme/other')`); !store.ReadSQLState(err).Is(pgerrcode.InsufficientPrivilege) {
		t.Errorf("the request's own insert is answered %v, want SQLSTATE %s", err, pgerrcode.InsufficientPrivilege)
	}
}
