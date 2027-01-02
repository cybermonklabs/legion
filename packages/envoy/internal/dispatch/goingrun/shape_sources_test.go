package goingrun

import (
	"errors"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const sourcesAsker = "alice@example.com"

func seedSources(t *testing.T) *store.Pool {
	t.Helper()
	pool := storetest.Open(t).Pool
	for _, statement := range []string{
		`insert into people (email, member_kind) values ('alice@example.com', 'full'), ('olga@example.com', 'full')`,
		`insert into projects (key, name, default_assignee, visibility) values ('PUB', 'Public', 'olga@example.com', 'public'),
			('PRIV', 'Private', 'olga@example.com', 'private'), ('OTHER', 'Other', 'olga@example.com', 'private')`,
		`insert into project_access (project_key, principal_kind, principal, added_by)
			values ('PRIV', 'person', 'alice@example.com', '{"kind":"user","id":"olga@example.com"}')`,
	} {
		execTest(t, pool, statement)
	}
	return pool
}

func notedProjects(t *testing.T, pool *store.Pool, run string) []string {
	t.Helper()
	var keys []string
	if err := pool.QueryRow(t.Context(), `select array(select key from unnest(copied_project_keys) as noted(key) order by key collate "C")
		from going_runs where id = $1`, run).Scan(&keys); err != nil {
		t.Fatal(err)
	}
	return keys
}

func TestANewRunNotesTheProjectsThatItsCallerSees(t *testing.T) {
	t.Parallel()
	pool := seedSources(t)
	for _, tc := range []struct {
		name    string
		seen    []string
		sources Sources
		want    []string
	}{
		{"a project that they see, one that they don't and a name of none", nil, Sources{Named: []string{"PRIV", "OTHER", "SHA1"}}, []string{"PRIV"}},
		{"a project that they saw before the answer was made", []string{"OTHER"}, Sources{Named: []string{"OTHER"}}, []string{"OTHER"}},
		{"an answer that doesn't say which", nil, Sources{Every: true}, []string{"PRIV", "PUB"}},
		{"an answer of no project", nil, Sources{}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run := createTestRun(t, pool, sourcesAsker)
			claimed := claimTestRun(t, pool, tc.name, run.ID)
			if claimed.Shape < store.GoingRunShapeWithSources {
				t.Errorf("a new run has shape %d, which says that it notes no sources, want %d or more", claimed.Shape, store.GoingRunShapeWithSources)
			}
			note := func(token string) error {
				return NoteSources(t.Context(), pool, run.ID, token, atSignIn(sourcesAsker), model.Viewer{Sees: tc.seen}, tc.sources)
			}
			if err := note(uuid.NewString()); !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("a note under another's lease: %v, want %v", err, pgx.ErrNoRows)
			}
			if noted := notedProjects(t, pool, run.ID); len(noted) != 0 {
				t.Errorf("another's lease noted %v", noted)
			}
			for range 2 {
				if err := note(claimed.LeaseToken); err != nil {
					t.Fatal(err)
				}
				if noted := notedProjects(t, pool, run.ID); !slices.Equal(noted, tc.want) {
					t.Errorf("the run notes %v, want %v", noted, tc.want)
				}
			}
			var unseen error
			if tc.seen != nil {
				unseen = pgx.ErrNoRows
			}
			if err := Stop(t.Context(), pool, run.ID, atSignIn(sourcesAsker), "ended"); !errors.Is(err, unseen) {
				t.Errorf("the caller stops the run that notes %v: %v, want %v", tc.want, err, unseen)
			}
		})
	}
}

func TestARunWhoseLeaseRanOutNotesNoProject(t *testing.T) {
	t.Parallel()
	pool := seedSources(t)
	run := createTestRun(t, pool, sourcesAsker)
	claimed := claimTestRun(t, pool, "sources", run.ID)
	execTest(t, pool, `update going_runs set lease_ends_at = now() - interval '1 second' where id = $1`, run.ID)
	err := NoteSources(t.Context(), pool, run.ID, claimed.LeaseToken, atSignIn(sourcesAsker), model.Viewer{}, Sources{Named: []string{"PRIV"}})
	if noted := notedProjects(t, pool, run.ID); !errors.Is(err, pgx.ErrNoRows) || len(noted) != 0 {
		t.Errorf("a note after the lease ran out: %v with %v noted, want %v and none", err, noted, pgx.ErrNoRows)
	}
}

func TestARunThatReadARepositoryGoesOnlyToWhoReadsAProjectThatHasIt(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), seedSources(t)
	repo := refs.ExternalRepo("acme", "widgets")
	execTest(t, pool, `update projects set default_repo = $1 where key = 'PRIV'`, repo)
	run := createTestRun(t, pool, sourcesAsker)
	claimed := claimTestRun(t, pool, "repositories", run.ID)
	for range 2 {
		if err := NoteSources(ctx, pool, run.ID, claimed.LeaseToken, atSignIn(sourcesAsker), model.Viewer{}, Sources{Repositories: []string{repo}}); err != nil {
			t.Fatal(err)
		}
	}
	var noted []string
	if err := pool.QueryRow(ctx, `select coalesce(copied_repositories, '{}') from going_runs where id = $1`, run.ID).Scan(&noted); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(noted, []string{repo}) {
		t.Errorf("the run's row notes the repositories %v, want [%s] once", noted, repo)
	}
	if _, err := Read(ctx, pool, run.ID, atSignIn(sourcesAsker)); err != nil {
		t.Fatalf("the run that read %s, while its asker reads PRIV, which has it: %v", repo, err)
	}
	execTest(t, pool, `delete from project_access where project_key = 'PRIV'`)
	if _, err := Read(ctx, pool, run.ID, atSignIn(sourcesAsker)); !errors.Is(err, pgx.ErrNoRows) {
		t.Errorf("the run that read %s, once its asker reads no project that has it: %v, want %v", repo, err, pgx.ErrNoRows)
	}
}

func TestEarlierTurnsGoNoFurtherThanTheirAskerSees(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), seedSources(t)
	run := createTestRun(t, pool, sourcesAsker)
	claimed := claimTestRun(t, pool, "sources", run.ID)
	if err := NoteSources(ctx, pool, run.ID, claimed.LeaseToken, atSignIn(sourcesAsker), model.Viewer{}, Sources{Named: []string{"PRIV"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := Append(ctx, pool, run.ID, claimed.LeaseToken, []Frame{{Name: "reply", Data: []byte(`{"text":"The chart is due on Friday."}`)}}); err != nil {
		t.Fatal(err)
	}
	if err := Stop(ctx, pool, run.ID, atSignIn(sourcesAsker), "ended"); err != nil {
		t.Fatal(err)
	}
	next, err := createRun(ctx, pool, sourcesAsker, &run.ID)
	if err != nil {
		t.Fatal(err)
	}
	turns, err := EarlierTurns(ctx, pool, next.ID, atSignIn(sourcesAsker), 8)
	if err != nil || len(turns) != 1 || turns[0].Reply != "The chart is due on Friday." {
		t.Fatalf("earlier turns of an asker who sees the project: %+v, %v; want its answer", turns, err)
	}
	execTest(t, pool, `delete from project_access where project_key = 'PRIV'`)
	if turns, err := EarlierTurns(ctx, pool, next.ID, atSignIn(sourcesAsker), 8); err != nil || len(turns) != 0 {
		t.Errorf("earlier turns of an asker who lost the project: %+v, %v; want none", turns, err)
	}
}

func TestNobodyGetsARunOfAnEarlierShapeWhileSomethingIsHidden(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), seedSources(t)
	const limited = "lee@example.com"
	execTest(t, pool, `insert into people (email, member_kind) values ($1, 'restricted')`, limited)
	ended := func(login string, continues *string) string {
		t.Helper()
		run, err := createRun(ctx, pool, login, continues)
		if err != nil {
			t.Fatal(err)
		}
		if err := Stop(ctx, pool, run.ID, atSignIn(login), "ended"); err != nil {
			t.Fatal(err)
		}
		return run.ID
	}
	noting, earlier, full := ended(limited, nil), ended(limited, nil), ended(sourcesAsker, nil)
	following := ended(limited, &earlier)
	for _, run := range []string{earlier, full} {
		execTest(t, pool, `update going_runs set shape = $2 where id = $1`, run, store.GoingRunShapeWithSources-1)
	}
	for _, state := range []struct {
		when string
		full error
	}{{"while a project is private", pgx.ErrNoRows}, {"while every project is public", nil}} {
		for _, read := range []struct {
			what, login, run string
			want             error
		}{
			{"a limited member reads a run that notes its sources", limited, noting, nil},
			{"a limited member reads a run of an earlier shape", limited, earlier, pgx.ErrNoRows},
			{"a limited member reads a run that continues one of an earlier shape", limited, following, pgx.ErrNoRows},
			{"a full member reads a run of an earlier shape", sourcesAsker, full, state.full},
		} {
			if _, err := Read(ctx, pool, read.run, atSignIn(read.login)); !errors.Is(err, read.want) {
				t.Errorf("%s, %s: %v, want %v", state.when, read.what, err, read.want)
			}
		}
		execTest(t, pool, `update projects set visibility = 'public'`)
	}
}

// mainClaims is the highest run shape that a server built from main, which may serve beside this
// one, claims (its goingrun.Shape), and the condition of its claim on it (its lease.go).
const (
	mainClaims     = 2
	mainClaimShape = `r.state in ('queued', 'working') and r.shape <= $1`
)

func TestAServerOfMainBesideThisOneLeavesARunInEachModeAloneAndThisOneWorksIt(t *testing.T) {
	t.Parallel()
	ctx, pool := t.Context(), seedSources(t)
	var runs []string
	for _, mode := range Modes {
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		run, err := Create(ctx, tx, NewRun{ID: uuid.NewString(), Asker: atSignIn(sourcesAsker), Words: "Pelicans in " + mode, Level: "standard", Mode: mode},
			Grant{Kind: "header", Login: sourcesAsker})
		if err == nil {
			err = tx.Commit(ctx)
		}
		if err != nil {
			t.Fatalf("start a run in %s: %v", mode, err)
		}
		runs = append(runs, run.ID)
	}
	rows, err := pool.Query(ctx, `select r.id::text from going_runs r where `+mainClaimShape+` order by r.id`, mainClaims)
	if err != nil {
		t.Fatal(err)
	}
	claimable, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil || len(claimable) != 0 {
		t.Errorf("a server of main beside this one, which claims shapes up to %d, can claim %v (%v) of the runs %v in %v; want none",
			mainClaims, claimable, err, runs, Modes)
	}
	var worked []string
	for range runs {
		if claimed, err := Claim(ctx, pool, "this-build", 0); err != nil || claimed == nil {
			t.Fatalf("this build claims %+v, %v; want each of the runs %v", claimed, err, runs)
		} else {
			worked = append(worked, claimed.ID)
		}
	}
	slices.Sort(worked)
	if slices.Sort(runs); !slices.Equal(worked, runs) {
		t.Errorf("this build claims %v, want the runs %v", worked, runs)
	}
}
