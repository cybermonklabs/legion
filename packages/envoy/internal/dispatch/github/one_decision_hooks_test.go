//go:build testhooks

package github

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestTheHooksAgeADecisionInItsRow ages a decision by each hook that names one, and a repository
// that has none.
func TestTheHooksAgeADecisionInItsRow(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	exec(t, database, `insert into github_repository_generations (repository) values ('acme/public'), ('acme/refused'), ('acme/undecided')`)
	thisBuildPublishes(t, database, "acme/public", storedDecision{31, Public, 0, 0})
	thisBuildPublishes(t, database, "acme/refused", storedDecision{0, "", 0, 0})
	for _, tc := range []struct {
		kind, repository string
		ages             bool
	}{
		{"denial", "acme/public", false},
		{"visibility", "acme/public", true},
		{"denial", "acme/refused", true},
		{"visibility", "acme/refused", true},
		{"visibility", "acme/undecided", false},
		{"denial", "acme/undecided", false},
	} {
		before, held, err := AuthorityForTest(t.Context(), database.Pool, "visibility", tc.repository, 0)
		if err != nil || held != (tc.repository != "acme/undecided") {
			t.Fatalf("the decision of %s is held: %t %v", tc.repository, held, err)
		}
		var aged bool
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) (err error) {
			aged, err = AgeForTest(t.Context(), tx, Aging{Kind: tc.kind, Repository: tc.repository, AgeMS: new((2 * time.Hour).Milliseconds())})
			return err
		}); err != nil {
			t.Fatalf("age the %s of %s: %v", tc.kind, tc.repository, err)
		}
		after, _, err := AuthorityForTest(t.Context(), database.Pool, "visibility", tc.repository, 0)
		if err != nil {
			t.Fatal(err)
		}
		if moved := !after.ValidatedAt.Equal(before.ValidatedAt); aged != tc.ages || moved != tc.ages {
			t.Errorf("age the %s of %s: a row %t, its time moved %t, want %t", tc.kind, tc.repository, aged, moved, tc.ages)
		}
	}
}
