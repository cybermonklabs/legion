package github

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const decisionInTheRepositoryRow = 20270102033000

const (
	olderPublishesDecision = `insert into github_repository_visibility as v
		(repository, repository_id, visibility, generation, validated_at) values ($1, $2, $3, $4, $5)
		on conflict (repository) do update set repository_id = excluded.repository_id, visibility = excluded.visibility,
		generation = excluded.generation, validated_at = excluded.validated_at
		where v.generation < excluded.generation or (v.generation = excluded.generation and v.validated_at <= excluded.validated_at)`
	olderPublishesID = `update github_repository_generations set repository_id = nullif($2::bigint, 0) where repository = $1`
	olderReads       = `select repository_id, visibility, generation, validated_at from github_repository_visibility where repository = $1`
)

type storedDecision struct {
	repositoryID int64
	visibility   Visibility
	generation   int64
	after        time.Duration
}

func olderBuildPublishes(t *testing.T, database *store.Store, repository string, decisions ...storedDecision) {
	t.Helper()
	for _, d := range decisions {
		if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
			if _, err := tx.Exec(t.Context(), olderPublishesDecision, repository, d.repositoryID, string(d.visibility), d.generation, decisionsStart.Add(d.after)); err != nil {
				return err
			}
			_, err := tx.Exec(t.Context(), olderPublishesID, repository, d.repositoryID)
			return err
		}); err != nil {
			t.Fatalf("the older build publishes %+v: %v", d, err)
		}
	}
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

// TestBothBuildsShareOneDecisionOnAccess writes decisions as the release before does, by its own
// two statements, and as this one does, and reads each from both places.
func TestBothBuildsShareOneDecisionOnAccess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repository = "acme/widgets"
	exec(t, database, `insert into github_repository_generations (repository) values ($1)`, repository)
	public := storedDecision{3130, Public, 0, 0}
	private := storedDecision{3130, Private, 0, time.Second}
	refused := storedDecision{0, "", 1, 2 * time.Second}
	for _, step := range []struct {
		name    string
		act     func()
		want    storedDecision
		now     int64
		verdict Verdict
	}{
		{"the older build stores a decision", func() {
			olderBuildPublishes(t, database, repository, public)
		}, public, 0, Serve},
		{"this build stores a later one", func() {
			thisBuildPublishes(t, database, repository, private)
		}, private, 0, Deny},
		{"both bring answers that are too old, with other ids", func() {
			olderBuildPublishes(t, database, repository, storedDecision{4141, Public, 0, 0}, storedDecision{0, "", 0, 0})
			thisBuildPublishes(t, database, repository, storedDecision{5151, Public, 0, 0})
		}, private, 0, Deny},
		{"the repository's authority ends by its id", func() {
			if ended := endAuthorityForTest(t, database, AuthorityChange{RepositoryIDs: []int64{3130}}); ended.Repositories != 1 {
				t.Fatalf("ended %+v, want the one repository", ended)
			}
		}, private, 1, AskVisibility},
		{"this build brings an answer that it read before that end", func() {
			thisBuildPublishes(t, database, repository, storedDecision{3130, Public, 0, 3 * time.Second})
		}, private, 1, AskVisibility},
		{"the older build stores that GitHub refused the App", func() {
			olderBuildPublishes(t, database, repository, refused)
		}, refused, 1, AskVisibility},
	} {
		step.act()
		authority, err := Authority(t.Context(), database.Pool, repository, Reader{})
		if err != nil {
			t.Fatalf("after %q: %v", step.name, err)
		}
		if authority.Decision == nil {
			t.Fatalf("after %q this build reads no decision, want %+v", step.name, step.want)
		}
		read := storedDecision{authority.RepositoryID, authority.Decision.Visibility, authority.Decision.Generation, authority.Decision.DecidedAt.Sub(decisionsStart)}
		if verdict, _ := Judge(authority.State); read != step.want || authority.Generation != step.now || verdict != step.verdict {
			t.Errorf("after %q this build reads %+v at generation %d and judges %v, want %+v, %d and %v",
				step.name, read, authority.Generation, verdict, step.want, step.now, step.verdict)
		}
		var older storedDecision
		var decided time.Time
		if err := database.Pool.QueryRow(t.Context(), olderReads, repository).
			Scan(&older.repositoryID, &older.visibility, &older.generation, &decided); err != nil {
			t.Fatalf("after %q the older build reads: %v", step.name, err)
		}
		if older.after = decided.Sub(decisionsStart); older != step.want {
			t.Errorf("after %q the older build reads %+v, want %+v", step.name, older, step.want)
		}
	}
	var unnamed bool
	if err := database.Pool.QueryRow(t.Context(), `select repository_id is null from github_repository_generations where repository = $1`, repository).Scan(&unnamed); err != nil || !unnamed {
		t.Errorf("the id that GitHub did not say is stored as null: %t %v", unnamed, err)
	}

	const undecided = "acme/undecided"
	exec(t, database, `insert into github_repository_generations (repository) values ($1)`, undecided)
	authority, err := Authority(t.Context(), database.Pool, undecided, Reader{})
	if err != nil || authority.Decision != nil {
		t.Errorf("a repository with a generation alone reads the decision %+v, %v, want none", authority.Decision, err)
	}
	var older int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_repository_visibility where repository = $1`, undecided).Scan(&older); err != nil || older != 0 {
		t.Errorf("the older build's table holds %d rows of it, %v, want none", older, err)
	}
}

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
	rows, err := database.Pool.Query(t.Context(), `select repository, generation, repository_id, visibility, visibility_generation,
		to_char(visibility_checked_at at time zone 'utc', 'DD HH24:MI:SS.US') from github_repository_generations`)
	if err != nil {
		t.Fatal(err)
	}
	type moved struct {
		Repository string
		Generation int64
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
		"acme/alone":     {"acme/alone", 0, new(int64(41)), new("PUBLIC"), new(int64(0)), new("01 10:00:00.000001")},
		"acme/ended":     {"acme/ended", 2, new(int64(31)), new("PRIVATE"), new(int64(1)), new("01 11:00:00.000000")},
		"acme/refused":   {"acme/refused", 0, nil, new(""), new(int64(0)), new("01 12:00:00.000000")},
		"acme/renamed":   {"acme/renamed", 0, new(int64(51)), new("INTERNAL"), new(int64(0)), new("01 13:00:00.000000")},
		"acme/undecided": {"acme/undecided", 3, new(int64(60)), nil, nil, nil},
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
