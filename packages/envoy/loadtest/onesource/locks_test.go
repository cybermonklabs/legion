package onesource_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/loadtest/onesource"
)

func looks(t *testing.T, db *pgx.Conn) func(more int) {
	return func(more int) {
		t.Helper()
		for last := ""; more >= 0; time.Sleep(5 * time.Millisecond) {
			var at string
			if err := db.QueryRow(t.Context(), `select coalesce(max(query_start)::text, '') from pg_stat_activity
				where datname = current_database() and pid <> pg_backend_pid() and query like '%pg_blocking_pids%'`).Scan(&at); err != nil {
				t.Fatal(err)
			}
			if at != "" && at != last {
				last, more = at, more-1
			}
		}
	}
}

func TestTheWatchSeesTheStrongestLockOfTheMigrationAndWhoWaitsBehindIt(t *testing.T) {
	t.Parallel()
	config := storetest.Open(t).Pool.Config().ConnConfig.Copy()
	ctx, stop := context.WithTimeout(context.Background(), 60*time.Second)
	defer stop()
	open := func(name string) *pgx.Conn {
		config := config.Copy()
		config.RuntimeParams["application_name"] = name
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close(context.Background()) })
		return conn
	}
	migration, writer, other := open("values-kept-migrate and more"), open("a server"), open("another")
	looked := looks(t, open("a reader"))
	watched, err := onesource.Watch(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	mustExec(t, other, "begin; lock table projects in access exclusive mode")
	mustExec(t, migration, "begin; lock table asks in access share mode; lock table comments in share row exclusive mode; lock table comments in access share mode")
	waiting := make(chan error, 1)
	go func() {
		_, err := writer.Exec(ctx, "begin; lock table comments in row exclusive mode; commit")
		waiting <- err
	}()
	looked(7)
	mustExec(t, migration, "commit; insert into schema_migrations (version) values (99990101000000)")
	if err := <-waiting; err != nil {
		t.Fatal(err)
	}
	looked(3)
	mustExec(t, migration, "begin; lock table comments in access exclusive mode; insert into schema_migrations (version) values (99990101000001)")
	looked(3)
	mustExec(t, migration, "commit")
	looked(3)
	mustExec(t, migration, "insert into schema_migrations (version) values (99980101000000)")
	looked(3)
	mustExec(t, migration, "begin; lock table asks in share mode")
	looked(3)
	seen, err := watched()
	if err != nil {
		t.Fatal(err)
	}
	var held []string
	for _, one := range seen.Held {
		if one.Table == "comments" || one.Table == "asks" || one.Table == "projects" {
			held = append(held, fmt.Sprint(one.Version, " ", one.Table, " ", one.Mode, " ", one.For >= 100*time.Millisecond))
		}
	}
	want := []string{"0 asks ShareLock true", "99990101000000 comments ShareRowExclusiveLock true", "99990101000000 asks AccessShareLock true", "99990101000001 comments AccessExclusiveLock true"}
	if !slices.Equal(held, want) {
		t.Errorf("the locks are %q; want %q", held, want)
	}
	if seen.Behind.Table != "comments" || seen.Behind.For < 300*time.Millisecond || seen.Itself.For != 0 {
		t.Errorf("behind the migration waited %+v, and itself %+v", seen.Behind, seen.Itself)
	}
	var versions []int64
	for _, one := range seen.Versions {
		versions = append(versions, one.Version)
	}
	if want := []int64{99990101000000, 99990101000001, 99980101000000}; !slices.Equal(versions, want) {
		t.Errorf("the migrations are %v; want %v", versions, want)
	}
}

func TestAnActCountsAsBesideTheMigrationWhereItMetIt(t *testing.T) {
	t.Parallel()
	at := func(seconds float64) time.Time {
		return time.Unix(1000, 0).Add(time.Duration(seconds * float64(time.Second)))
	}
	acts := []onesource.Act{
		{"ask", at(0), 9 * time.Second, nil}, {"ask", at(9), 2 * time.Second, nil}, {"ask", at(19), 5 * time.Second, nil}, {"ask", at(21), 8 * time.Second, errors.New("late")},
		{"follow", at(12), time.Second, errors.New("first")}, {"follow", at(13), time.Second, errors.New("second")},
	}
	want := []onesource.Waited{
		{"ask", 2, 2, 1, 9 * time.Second, 5 * time.Second, acts[3].Err},
		{"follow", 0, 2, 2, 0, time.Second, acts[4].Err},
	}
	if got := onesource.WaitedFor(acts, at(10), at(20)); !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestTheLongestActBesideEachMigrationIsNamedByItself(t *testing.T) {
	t.Parallel()
	at := func(seconds float64) time.Time {
		return time.Unix(1000, 0).Add(time.Duration(seconds * float64(time.Second)))
	}
	acts := []onesource.Act{
		{"ask", at(0), 9 * time.Second, nil}, {"ask", at(11), time.Second, nil}, {"follow", at(19), 2 * time.Second, nil}, {"ask", at(23), 3 * time.Second, nil}, {"ask", at(40), 8 * time.Second, nil},
	}
	want := []onesource.Alongside{{1, 2, 2000, "follow"}, {2, 2, 3000, "ask"}, {3, 2, 3000, "ask"}, {4, 0, 0, ""}}
	got := onesource.AlongsideEach(acts, at(10), []onesource.Version{{1, at(20)}, {2, at(30)}, {3, at(30)}, {4, at(35)}})
	if !slices.Equal(got, want) {
		t.Errorf("got  %+v\nwant %+v", got, want)
	}
}

func TestAKeyThatIsNoNameOfTheServerIsNotPrinted(t *testing.T) {
	t.Parallel()
	type inner struct {
		User string `json:"user"`
	}
	marks := onesource.NewMarks()
	marks.Names = onesource.NamesOf(struct {
		Seen map[string][]*inner `json:"seen"`
		Text string              `json:"-"`
	}{})
	for path, want := range map[string]string{
		"seen[].user": "seen[].user", "seen.somebody.user": "seen.(a key that this program does not know)", "Text": "(a key that this program does not know)",
		"(refused)": "(refused)", "answer.act": "answer.act",
	} {
		if got := onesource.Printed(marks, path); got != want {
			t.Errorf("%q is printed as %q; want %q", path, got, want)
		}
	}
}
