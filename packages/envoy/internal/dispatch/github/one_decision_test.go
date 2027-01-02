package github

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const decisionInTheRepositoryRow = 20270102033000

const (
	olderFormDecides = `insert into github_repository_visibility as v
		(repository, repository_id, visibility, generation, validated_at) values ($1, $2, $3, $4, $5)
		on conflict (repository) do update set repository_id = excluded.repository_id, visibility = excluded.visibility,
		generation = excluded.generation, validated_at = excluded.validated_at
		where v.generation < excluded.generation or (v.generation = excluded.generation and v.validated_at <= excluded.validated_at)`
	laterFormDecides = `insert into github_repository_visibility as v
		(repository, repository_id, visibility, generation, validated_at) values ($1, $2, $3, $4, $5)
		on conflict (repository) do update set repository_id = coalesce(nullif(excluded.repository_id, 0), v.repository_id),
		visibility = excluded.visibility, generation = greatest(v.generation, excluded.generation),
		validated_at = greatest(excluded.validated_at, v.validated_at + interval '1 microsecond')`
	earlierBuildConfirms = `update github_repository_generations set repository_id = nullif($2::bigint, 0) where repository = $1`
	earlierBuildReads    = `select repository_id, visibility, generation, validated_at from github_repository_visibility where repository = $1`
)

type storedDecision struct {
	repositoryID int64
	visibility   Visibility
	generation   int64
	after        time.Duration
}

func earlierBuildPublishes(t *testing.T, database *store.Store, decides, repository string, d storedDecision) {
	t.Helper()
	if err := pgx.BeginFunc(t.Context(), database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(t.Context(), decides, repository, d.repositoryID, string(d.visibility), d.generation, decisionsStart.Add(d.after)); err != nil {
			return err
		}
		_, err := tx.Exec(t.Context(), earlierBuildConfirms, repository, d.repositoryID)
		return err
	}); err != nil {
		t.Fatalf("an earlier build publishes %+v: %v", d, err)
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

// TestBothBuildsShareOneDecisionOnAccess writes decisions as each release before does and as this one
// does, and reads each from both places. Where it is in doubt whose the name is, an event of any
// repository ends the evidence, whichever build stored the answer.
func TestBothBuildsShareOneDecisionOnAccess(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	const repository = "acme/widgets"
	exec(t, database, `insert into github_repository_generations (repository) values ($1)`, repository)
	public := storedDecision{3130, Public, 0, 0}
	private := storedDecision{3130, Private, 0, time.Second}
	overtaken := storedDecision{3130, Public, 0, 2 * time.Second}
	confirmed := storedDecision{3130, Public, 1, 4 * time.Second}
	passed := storedDecision{4141, Public, 1, 5 * time.Second}
	eventOfAnother := func() {
		if ended := endAuthorityForTest(t, database, AuthorityChange{RepositoryIDs: []int64{9999}}); ended.Repositories != 1 {
			t.Errorf("an event of another repository ended %+v, want the one name in doubt", ended)
		}
	}
	for _, step := range []struct {
		name      string
		act       func()
		want      storedDecision
		confirmed int64
		now       int64
		verdict   Verdict
	}{
		{"the older form stores a decision", func() {
			earlierBuildPublishes(t, database, olderFormDecides, repository, public)
		}, public, 3130, 0, Serve},
		{"this build stores a later one", func() {
			thisBuildPublishes(t, database, repository, private)
		}, private, 3130, 0, Deny},
		{"the older form brings an answer that is too old and names no repository", func() {
			earlierBuildPublishes(t, database, olderFormDecides, repository, storedDecision{0, "", 0, 0})
		}, private, 0, 0, Deny},
		{"an event of another repository comes while the older form left it in doubt", eventOfAnother, private, 0, 1, AskVisibility},
		{"this build brings an answer that it read before that event", func() {
			thisBuildPublishes(t, database, repository, overtaken)
		}, overtaken, 0, 1, AskVisibility},
		{"the older form stores that GitHub refused the App", func() {
			earlierBuildPublishes(t, database, olderFormDecides, repository, storedDecision{0, "", 1, 3 * time.Second})
		}, storedDecision{3130, "", 1, 3 * time.Second}, 0, 1, AskVisibility},
		{"the later form stores a decision", func() {
			earlierBuildPublishes(t, database, laterFormDecides, repository, confirmed)
		}, confirmed, 3130, 1, Serve},
		{"this build learns that the name has passed to another repository", func() {
			thisBuildPublishes(t, database, repository, passed)
		}, passed, 0, 2, AskVisibility},
		{"an event of another repository comes while this build left it in doubt", eventOfAnother, passed, 0, 3, AskVisibility},
		{"the later form stores that GitHub refused the App", func() {
			earlierBuildPublishes(t, database, laterFormDecides, repository, storedDecision{0, "", 3, 6 * time.Second})
		}, storedDecision{4141, "", 3, 6 * time.Second}, 0, 3, AskVisibility},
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
		var earlier storedDecision
		var decided time.Time
		if err := database.Pool.QueryRow(t.Context(), earlierBuildReads, repository).
			Scan(&earlier.repositoryID, &earlier.visibility, &earlier.generation, &decided); err != nil {
			t.Fatalf("after %q an earlier build reads: %v", step.name, err)
		}
		if earlier.after = decided.Sub(decisionsStart); earlier != step.want {
			t.Errorf("after %q an earlier build reads %+v, want %+v", step.name, earlier, step.want)
		}
		var confirmed int64
		if err := database.Pool.QueryRow(t.Context(), `select coalesce(repository_id, 0) from github_repository_generations where repository = $1`, repository).
			Scan(&confirmed); err != nil || confirmed != step.confirmed {
			t.Errorf("after %q the evidence is confirmed for repository %d, %v, want %d", step.name, confirmed, err, step.confirmed)
		}
	}

	const undecided = "acme/undecided"
	exec(t, database, `insert into github_repository_generations (repository) values ($1)`, undecided)
	authority, err := Authority(t.Context(), database.Pool, undecided, Reader{})
	if err != nil || authority.Decision != nil {
		t.Errorf("a repository with a generation alone reads the decision %+v, %v, want none", authority.Decision, err)
	}
	var earlier int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from github_repository_visibility where repository = $1`, undecided).Scan(&earlier); err != nil || earlier != 0 {
		t.Errorf("the table of the earlier builds holds %d rows of it, %v, want none", earlier, err)
	}
}

// TestTheOlderFormsChangeOfARepositoryClearsItsFiles stores a file, lets an earlier build store an
// answer with a repository id and perhaps one without, and then lets this build answer. A change also
// clears the branch names and tells every process.
func TestTheOlderFormsChangeOfARepositoryClearsItsFiles(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name      string
		undecided bool
		learned   int64
		refused   string
		held      bool
		now       int64
	}{
		{name: "another repository", learned: 8, now: 1},
		{name: "another repository, then none by the older form", learned: 8, refused: olderFormDecides, now: 1},
		{name: "another repository, then none by the later form", learned: 8, refused: laterFormDecides, now: 1},
		{name: "a first repository beside a stored file", undecided: true, learned: 8, now: 1},
		{name: "the same repository", learned: 7, held: true},
		{name: "the same repository, then none by the older form", learned: 7, refused: olderFormDecides, held: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reads := newOverlappingReads(t)
			first := reads.claim(t, "old.go")
			first.StartedAt = decisionsStart
			reads.publish(t, first, "old.go", 0, Private)
			if row.undecided {
				exec(t, reads.database, `update github_repository_generations set repository_id = null, visibility_repository_id = null,
					visibility = null, visibility_generation = null, visibility_checked_at = null`)
				exec(t, reads.database, `delete from github_repository_visibility`)
			}
			exec(t, reads.database, `insert into github_snippet_refs (cache_key, repository, blob, commit_sha, path, resolved_at)
				values ('main', $1, 'main/old.go', $2, 'old.go', now())`, reads.repository, reads.commit)
			listener, err := reads.database.Pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Release()
			if _, err := listener.Exec(t.Context(), `listen `+AuthorityChannel); err != nil {
				t.Fatal(err)
			}
			earlierBuildPublishes(t, reads.database, olderFormDecides, reads.repository, storedDecision{row.learned, Private, 0, time.Second})
			if row.refused != "" {
				earlierBuildPublishes(t, reads.database, row.refused, reads.repository, storedDecision{0, "", row.now, 2 * time.Second})
			}
			exec(t, reads.database, `select pg_notify($1, 'no change')`, AuthorityChannel)
			if heard, err := listener.Conn().WaitForNotification(testwait.Context(t)); err != nil || (heard.Payload == "") == row.held {
				t.Errorf("the processes hear %+v, %v, want a notice of the change: %t", heard, err, !row.held)
			}
			var branches int
			if err := reads.database.Pool.QueryRow(t.Context(), `select count(*) from github_snippet_refs where repository = $1`, reads.repository).Scan(&branches); err != nil || (branches == 1) != row.held {
				t.Errorf("the name holds %d branch names, %v, want its one kept: %t", branches, err, row.held)
			}
			authority, err := Authority(t.Context(), reads.database.Pool, reads.repository, Reader{})
			if err != nil || authority.Generation != row.now || authority.RepositoryID != row.learned {
				t.Errorf("the earlier build leaves the name at generation %d of repository %d, %v, want %d of %d",
					authority.Generation, authority.RepositoryID, err, row.now, row.learned)
			}
			next := reads.of(row.learned)
			next.publish(t, next.claim(t, "new.go"), "new.go", authority.Generation, Public)
			for path, want := range map[string]bool{"old.go": row.held, "new.go": true} {
				file, held, err := FileForNobody(t.Context(), reads.database.Pool, reads.repository, reads.commit, path)
				if err != nil || held != want || held && file.RepositoryID != row.learned {
					t.Errorf("%s is held %t for repository %d, %v, want %t for %d", path, held, file.RepositoryID, err, want, row.learned)
				}
			}
		})
	}
}

// TestTheOlderFormsChangeOfARepositoryTakesItsLocksInOrder runs it beside a publisher that deleted an
// expired proof of the same reader and then takes the lock of the files.
func TestTheOlderFormsChangeOfARepositoryTakesItsLocksInOrder(t *testing.T) {
	t.Parallel()
	reads := newOverlappingReads(t)
	first := reads.claim(t, "old.go")
	first.StartedAt = decisionsStart
	reads.publish(t, first, "old.go", 0, Private)
	exec(t, reads.database, `insert into github_reader_proofs (issuer, subject, github_user_id, connection_generation, token_generation,
		repository, repository_generation, granted, validated_at) values ('issuer', 'reader', 5, 1, 1, $1, 0, true, now() - interval '1 day')`, reads.repository)
	ctx := testwait.Context(t)
	begin := func() pgx.Tx {
		tx, err := reads.database.Pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return tx
	}
	run := func(tx pgx.Tx, sql string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	older, other := begin(), begin()
	run(other, `delete from github_reader_proofs where validated_at < now() - interval '1 hour'`)
	run(older, `select generation from github_repository_generations where repository = $1 for update`, reads.repository)
	run(older, olderFormDecides, reads.repository, int64(8), string(Private), int64(0), decisionsStart.Add(time.Second))
	changed := make(chan error, 1)
	go func() {
		_, err := older.Exec(ctx, `delete from github_reader_proofs where repository = $1`, reads.repository)
		if err == nil {
			err = older.Commit(ctx)
		}
		changed <- err
	}()
	if _, err := advisorystore.LockGitHubSnippetCache().Exec(ctx, other); err != nil {
		t.Errorf("a publisher that cleaned up a proof takes the lock of the files: %v", err)
	}
	if err := other.Commit(ctx); err != nil {
		t.Errorf("the publisher that cleaned up a proof commits: %v", err)
	}
	if err := testwait.Receive(t, "the commit of the older form's change", changed); err != nil {
		t.Errorf("the older form's change of a repository: %v", err)
	}
	if _, held, err := FileForNobody(t.Context(), reads.database.Pool, reads.repository, reads.commit, "old.go"); err != nil || held {
		t.Errorf("the file from before the change is held %t, %v, want it gone", held, err)
	}
}

func TestThisBuildsChangeOfARepositoryKeepsTheFileItStores(t *testing.T) {
	t.Parallel()
	before := newOverlappingReads(t)
	before.publish(t, before.claim(t, "old.go"), "old.go", 0, Private)
	after := before.of(8)
	after.publish(t, after.claim(t, "new.go"), "new.go", 0, Public)
	if file, held, err := FileForNobody(t.Context(), before.database.Pool, before.repository, before.commit, "new.go"); err != nil || !held || file.RepositoryID != 8 {
		t.Errorf("the file stored with the change is held %t for repository %d, %v, want it held for 8", held, file.RepositoryID, err)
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
