package goingrun

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/ownerrule"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func storedRuns(t *testing.T, pool *store.Pool) []string {
	t.Helper()
	rows, err := pool.Query(t.Context(), `
		select concat_ws(' | ', r.author_login, r.context ->> 'project', r.state, 'follows ' || (p.context ->> 'project'),
		  g.kind, g.login, (select count(*) from graph_nodes n where n.id = r.id::text) || ' node') as stored
		from going_runs r left join going_runs p on p.id = r.continues left join going_run_grants g on g.run_id = r.id
		order by stored`)
	if err != nil {
		t.Fatal(err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return stored
}

func TestARunThatItsPersonNoLongerSeesCountsAgainstTheirLimits(t *testing.T) {
	t.Parallel()
	var left [][]string
	for _, reader := range []struct {
		name         string
		sees         []string
		seen         int
		followHidden error
	}{
		{"a reader of every project", []string{"HID", "PUB"}, 1, ErrNotEnded},
		{"a person who lost a project", []string{"PUB"}, 0, pgx.ErrNoRows},
	} {
		database := storetest.Open(t)
		system := database.Pool
		execTest(t, system, `insert into projects (key, name, default_assignee, visibility)
			values ('HID', 'Hidden', 'alice', 'private'), ('PUB', 'Public', 'alice', 'public')`)
		execTest(t, system, `insert into people (email, member_kind) values ('alice', 'full'), ('bob', 'full')`)
		requests := storetest.Request(t, database).Pool
		as := func(login string) context.Context {
			ctx := store.WithViewer(t.Context(), store.Viewer{Person: login, Sees: reader.sees, Open: true})
			return store.WithOwnerRules(ctx, "a route of this test",
				[]ownerrule.Rule{store.OwnerChecksGoingRunLimits, store.OwnerRecordsGoingRunGrant, store.OwnerStatesDerivedGraph})
		}
		queue := func(ctx context.Context, pool *store.Pool, login, project string, continues *string) Run {
			t.Helper()
			run, err := createRunIn(ctx, pool, login, project, continues)
			if err != nil {
				t.Fatalf("%s: queue a run of %s in %s: %v", reader.name, login, project, err)
			}
			return run
		}
		refuse := func(what, project string, continues *string, want error) {
			t.Helper()
			before := storedRuns(t, system)
			if _, err := createRunIn(as("alice"), requests, "alice", project, continues); !errors.Is(err, want) {
				t.Errorf("%s: %s answers %v, want %v", reader.name, what, err, want)
			}
			if after := storedRuns(t, system); !slices.Equal(after, before) {
				t.Errorf("%s: %s leaves %d runs of %d", reader.name, what, len(after), len(before))
			}
		}

		first := queue(t.Context(), system, "alice", "PUB", nil)
		if err := Stop(t.Context(), system, first.ID, atSignIn("alice"), "stopped by its person"); err != nil {
			t.Fatal(err)
		}
		followUp := queue(t.Context(), system, "alice", "HID", &first.ID)
		var seen int
		if err := requests.QueryRow(as("alice"), `select count(*) from going_runs where continues = $1::uuid`, first.ID).Scan(&seen); err != nil || seen != reader.seen {
			t.Fatalf("%s sees %d follow-ups, %v; want %d", reader.name, seen, err, reader.seen)
		}
		refuse("a second follow-up of one run", "PUB", &first.ID, ErrNotLatest)
		refuse("a follow-up of the run in the other project", "PUB", &followUp.ID, reader.followHidden)

		for range queuedPerPerson - 2 {
			queue(t.Context(), system, "alice", "HID", nil)
		}
		queue(as("alice"), requests, "alice", "PUB", nil)
		refuse("a run past the limit", "PUB", nil, ErrQueueFull)
		queue(as("bob"), requests, "bob", "PUB", nil)
		left = append(left, storedRuns(t, system))
	}
	if !slices.Equal(left[0], left[1]) {
		t.Errorf("a reader of every project leaves the runs\n%q\nand a person who lost a project\n%q", left[0], left[1])
	}
}
