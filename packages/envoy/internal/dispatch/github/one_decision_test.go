package github

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	decisionInTheRepositoryRow   = 20270102033000
	olderTableOfDecisionsDropped = 20270102033500
)

type storedDecision struct {
	repositoryID int64
	visibility   Visibility
	generation   int64
	after        time.Duration
}

func thisBuildPublishes(t *testing.T, database *store.Store, repository string, d storedDecision) {
	t.Helper()
	claim, won, err := Claim(t.Context(), database.Pool, repository, "visibility")
	if err != nil || !won {
		t.Fatalf("claim: %t %v", won, err)
	}
	published, err := Publish(t.Context(), database.Pool, claim, Publication{
		Generation: d.generation, RepositoryID: d.repositoryID,
		Decision: &Decision{Visibility: d.visibility, DecidedAt: decisionsStart.Add(d.after)},
	})
	if err != nil || !published {
		t.Fatalf("publish %+v: %t %v", d, published, err)
	}
}

var decisionsStart = time.Now().Add(-time.Hour).Truncate(time.Microsecond)

// TestTheDecisionsOnAccessMoveToTheRepositoryRow migrates a database that holds each form of a
// stored decision.
func TestTheDecisionsOnAccessMoveToTheRepositoryRow(t *testing.T) {
	t.Parallel()
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, decisionInTheRepositoryRow))
	exec(t, database, `insert into github_repository_generations (repository, repository_id, generation) values
		('acme/ended', 31, 2), ('acme/refused', null, 0), ('acme/renamed', 50, 0), ('acme/undecided', 60, 3)`)
	exec(t, database, `insert into github_repository_visibility (repository, repository_id, visibility, generation, validated_at) values
		('acme/alone', 41, 'PUBLIC', 0, '2027-01-01 10:00:00.000001+00'), ('acme/ended', 31, 'PRIVATE', 1, '2027-01-01 11:00:00+00'),
		('acme/refused', 0, '', 0, '2027-01-01 12:00:00+00'), ('acme/renamed', 51, 'INTERNAL', 0, '2027-01-01 13:00:00+00')`)
	if err := storetest.MigrateThrough(t.Context(), database, decisionInTheRepositoryRow); err != nil {
		t.Fatal(err)
	}
	rows, err := database.Pool.Query(t.Context(), `select repository, generation, repository_id, visibility_repository_id, visibility, visibility_generation,
		to_char(visibility_checked_at at time zone 'utc', 'DD HH24:MI:SS.US') from github_repository_generations`)
	if err != nil {
		t.Fatal(err)
	}
	type moved struct {
		Repository string
		Generation int64
		Confirmed  *int64
		ID         *int64
		Visibility *string
		Decided    *int64
		CheckedAt  *string
	}
	got, err := pgx.CollectRows(rows, pgx.RowToStructByPos[moved])
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]moved{
		"acme/alone":     {"acme/alone", 0, nil, new(int64(41)), new("PUBLIC"), new(int64(0)), new("01 10:00:00.000001")},
		"acme/ended":     {"acme/ended", 2, new(int64(31)), new(int64(31)), new("PRIVATE"), new(int64(1)), new("01 11:00:00.000000")},
		"acme/refused":   {"acme/refused", 0, nil, new(int64(0)), new(""), new(int64(0)), new("01 12:00:00.000000")},
		"acme/renamed":   {"acme/renamed", 0, new(int64(50)), new(int64(51)), new("INTERNAL"), new(int64(0)), new("01 13:00:00.000000")},
		"acme/undecided": {"acme/undecided", 3, new(int64(60)), nil, nil, nil, nil},
	}
	if len(got) != len(want) {
		t.Errorf("the migration leaves %d repositories, want %d", len(got), len(want))
	}
	for _, row := range got {
		if !reflect.DeepEqual(row, want[row.Repository]) {
			t.Errorf("%s moved to %s, want %s", row.Repository, asJSON(t, row), asJSON(t, want[row.Repository]))
		}
	}
}

func asJSON(t *testing.T, value any) string {
	t.Helper()
	text, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(text)
}

// TestTheOlderTableOfDecisionsGoesWhereBothPlacesAgree drops the table only once no decision differs.
// A name that was confirmed for another repository than its decision's goes back into doubt.
func TestTheOlderTableOfDecisionsGoesWhereBothPlacesAgree(t *testing.T) {
	t.Parallel()
	database := storetest.OpenThrough(t, storetest.MigrationBefore(t, olderTableOfDecisionsDropped))
	exec(t, database, `insert into github_repository_generations
		(repository, repository_id, visibility_repository_id, visibility, visibility_generation, visibility_checked_at) values
		('acme/agrees', 31, 31, 'PUBLIC', 0, now()), ('acme/doubt', null, 41, 'PRIVATE', 0, now()),
		('acme/late', 52, 51, 'PUBLIC', 0, now()), ('acme/refused', null, 61, '', 0, now()), ('acme/undecided', 71, null, null, null, null)`)
	exec(t, database, `alter table github_repository_visibility disable trigger user;
		update github_repository_visibility set repository_id = 0 where repository = 'acme/refused';
		update github_repository_visibility set visibility = 'PRIVATE' where repository = 'acme/agrees'`)
	if err := storetest.MigrateThrough(t.Context(), database, olderTableOfDecisionsDropped); err == nil || !strings.Contains(err.Error(), "a decision on access differs between the two tables") {
		t.Fatalf("with a decision that differs the migration answers %v, want it refused", err)
	}
	exec(t, database, `update github_repository_visibility set visibility = 'PUBLIC' where repository = 'acme/agrees'`)
	if err := storetest.MigrateThrough(t.Context(), database, olderTableOfDecisionsDropped); err != nil {
		t.Fatal(err)
	}
	var confirmed string
	if err := database.Pool.QueryRow(t.Context(), `select string_agg(repository || ' ' || coalesce(repository_id, 0), ', ' order by repository)
		from github_repository_generations`).Scan(&confirmed); err != nil {
		t.Fatal(err)
	}
	if want := "acme/agrees 31, acme/doubt 0, acme/late 0, acme/refused 0, acme/undecided 71"; confirmed != want {
		t.Errorf("the names are confirmed for %s, want %s", confirmed, want)
	}
	_, err := database.Pool.Exec(t.Context(), `update github_repository_generations set repository_id = 32 where repository = 'acme/agrees'`)
	if !store.ReadSQLState(err).Is(pgerrcode.CheckViolation) {
		t.Errorf("a name confirmed for another repository than its decision's answers %v, want it refused", err)
	}
}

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
