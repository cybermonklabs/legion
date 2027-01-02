package graphstore

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var (
	statedAt     = time.Date(2027, 1, 2, 0, 0, 0, 0, time.UTC)
	statedWriter = model.Actor{Kind: "user", ID: "stated-writer"}
)

func openStated(t *testing.T) *store.Store {
	t.Helper()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name) values ('ST', 'Stated') on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Pool.Exec(t.Context(), `
		insert into issues (key, project_key, number, title, rank, created_by)
		select 'ST-' || n, 'ST', n, 'issue ' || n, lpad(n::text, 20, '0'), '{"kind":"user","id":"stated-writer"}' from generate_series(1, 4) n`); err != nil {
		t.Fatal(err)
	}
	return database
}

func writeStated(t *testing.T, database *store.Store, write StatedWrite, event string) (StatedChange, error) {
	t.Helper()
	ctx := t.Context()
	write.Who, write.At = statedWriter, statedAt
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(ctx))
	lock, err := store.HoldOwner(ctx, tx, store.IssueOwner(write.Issue))
	if err != nil {
		t.Fatal(err)
	}
	change, err := WriteStated(ctx, tx, lock, write)
	if err != nil {
		return change, err
	}
	if event != "" {
		if err := store.RunWrite(ctx, tx, func(b *store.WriteBatch) error {
			b.Queue("append the event", `insert into events (seq, type, issue_key, actor, payload, notify)
				values (1, $1, $2, '{"kind":"user","id":"stated-writer"}', '{}', false)`, event, write.Issue)
			QueueStatedEvent(b, change)
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return change, nil
}

func heldStated(t *testing.T, database *store.Store, issue string) []string {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select kind || ' ' || to_kind || '/' || to_id from stated_links where from_kind = 'issue' and from_id = $1 order by kind, to_id`, issue)
	if err != nil {
		t.Fatal(err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return held
}

func requireHeld(t *testing.T, database *store.Store, issue string, want ...string) {
	t.Helper()
	if got := heldStated(t, database, issue); !slices.Equal(got, want) {
		t.Errorf("stated_links holds %q for %s, want %q", got, issue, want)
	}
}

func requireStated(t *testing.T, got StatedChange, added, ended []string) {
	t.Helper()
	if !slices.Equal(got.Added, added) || !slices.Equal(got.Ended, ended) {
		t.Errorf("the write added %q and ended %q, want %q and %q", got.Added, got.Ended, added, ended)
	}
	if got.Changed() != (len(added)+len(ended) > 0) {
		t.Errorf("Changed() is %v for %+v", got.Changed(), got)
	}
}

func countStatedRows(t *testing.T, database *store.Store, condition string) int {
	t.Helper()
	var count int
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from graph_tuples where from_kind = 'issue' and from_id like 'ST-%' and `+condition).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestWriteStatedAppendsOnlyWhatChanges(t *testing.T) {
	t.Parallel()
	database := openStated(t)
	for _, step := range []struct {
		name         string
		write        StatedWrite
		added, ended []string
		held         []string
	}{
		{"adds two", StatedWrite{Link: StatedNeeds, Add: []string{"ST-3", "ST-2", "ST-2"}},
			[]string{"ST-2", "ST-3"}, nil, []string{"needs issue/ST-2", "needs issue/ST-3"}},
		{"states them again", StatedWrite{Link: StatedNeeds, Add: []string{"ST-2", "ST-3"}, Only: true},
			nil, nil, []string{"needs issue/ST-2", "needs issue/ST-3"}},
		{"leaves the links of another kind", StatedWrite{Link: StatedAffects, Add: []string{"ST/core"}, Only: true},
			[]string{"ST/core"}, nil, []string{"affects component/ST/core", "needs issue/ST-2", "needs issue/ST-3"}},
		{"ends one and one that does not hold", StatedWrite{Link: StatedNeeds, End: []string{"ST-3", "ST-4"}},
			nil, []string{"ST-3"}, []string{"affects component/ST/core", "needs issue/ST-2"}},
		{"replaces the whole list", StatedWrite{Link: StatedNeeds, Add: []string{"ST-3", "ST-4"}, Only: true},
			[]string{"ST-3", "ST-4"}, []string{"ST-2"}, []string{"affects component/ST/core", "needs issue/ST-3", "needs issue/ST-4"}},
		{"ends every one", StatedWrite{Link: StatedNeeds, Only: true},
			nil, []string{"ST-3", "ST-4"}, []string{"affects component/ST/core"}},
		{"states one again after its end", StatedWrite{Link: StatedNeeds, Add: []string{"ST-2"}},
			[]string{"ST-2"}, nil, []string{"affects component/ST/core", "needs issue/ST-2"}},
	} {
		t.Run(step.name, func(t *testing.T) {
			step.write.Issue = "ST-1"
			rows := countStatedRows(t, database, "true")
			change, err := writeStated(t, database, step.write, "issue.updated")
			if err != nil {
				t.Fatal(err)
			}
			requireStated(t, change, step.added, step.ended)
			requireHeld(t, database, "ST-1", step.held...)
			if appended := countStatedRows(t, database, "true") - rows; appended != len(step.added)+len(step.ended) {
				t.Errorf("the write appended %d rows to graph_tuples for %d links", appended, len(step.added)+len(step.ended))
			}
			if left := countStatedRows(t, database, "(source_event = 0 or who->>'id' is distinct from 'stated-writer')"); left != 0 {
				t.Errorf("%d rows name no event or not their writer", left)
			}
		})
	}
}

func TestWriteStatedRefusesAnAddressOfAnotherIssue(t *testing.T) {
	t.Parallel()
	database := openStated(t)
	const first, second, free = "https://example.com/a", "https://example.com/b", "https://example.com/c"
	if _, err := writeStated(t, database, StatedWrite{Link: StatedAddress, Issue: "ST-1", Add: []string{first, second}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := writeStated(t, database, StatedWrite{Link: StatedAddress, Issue: "ST-2", Add: []string{"https://example.com/held"}}, ""); err != nil {
		t.Fatal(err)
	}
	change, err := writeStated(t, database, StatedWrite{Link: StatedAddress, Issue: "ST-2", Add: []string{free, second, first}, Only: true}, "")
	taken, ok := errors.AsType[*AddressTakenError](err)
	if !ok || !slices.Equal(taken.Addresses, []string{first, second}) || change.Changed() {
		t.Fatalf("the write answered %+v and %v, want a refusal that names %s and %s", change, err, first, second)
	}
	requireHeld(t, database, "ST-2", "has_address url/https://example.com/held")

	if _, err := writeStated(t, database, StatedWrite{Link: StatedAddress, Issue: "ST-1", End: []string{first}}, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := writeStated(t, database, StatedWrite{Link: StatedAddress, Issue: "ST-2", Add: []string{first}}, ""); err != nil {
		t.Errorf("an address that no issue holds is refused: %v", err)
	}
}

func TestWriteStatedRefusesAnAddressThatAnotherSaveTakesMeanwhile(t *testing.T) {
	t.Parallel()
	database := openStated(t)
	const address = "https://example.com/race"
	holder, _ := beginHolder(t, t.Context(), database)
	lock, err := store.HoldOwner(t.Context(), holder, store.IssueOwner("ST-1"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := WriteStated(t.Context(), holder, lock, StatedWrite{Link: StatedAddress, Issue: "ST-1", Add: []string{address}, Who: statedWriter, At: statedAt}); err != nil {
		t.Fatal(err)
	}
	conn, _, done := startPeopleWrite(t, t.Context(), database, func(ctx context.Context, tx pgx.Tx) error {
		lock, err := store.HoldOwner(ctx, tx, store.IssueOwner("ST-2"))
		if err != nil {
			return err
		}
		_, err = WriteStated(ctx, tx, lock, StatedWrite{Link: StatedAddress, Issue: "ST-2", Add: []string{address}, Who: statedWriter, At: statedAt})
		return err
	})
	requireQueued(t, holder, conn, done, "the second save of one address")
	if err := holder.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	err = testwait.Receive(t, "the second save of one address to end", done)
	if taken, ok := errors.AsType[*AddressTakenError](err); !ok || len(taken.Addresses) != 0 {
		t.Fatalf("the second save ended with %v, want a refusal that names no address", err)
	}
}

func TestWriteStatedRefusesTheLockOfAnotherIssue(t *testing.T) {
	t.Parallel()
	database := openStated(t)
	tx, err := database.Pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.WithoutCancel(t.Context()))
	lock, err := store.HoldOwner(t.Context(), tx, store.IssueOwner("ST-2"))
	if err != nil {
		t.Fatal(err)
	}
	_, err = WriteStated(t.Context(), tx, lock, StatedWrite{Link: StatedNeeds, Issue: "ST-1", Add: []string{"ST-3"}, Who: statedWriter, At: statedAt})
	if err == nil || !strings.Contains(err.Error(), "ST-1") {
		t.Errorf("a write under the lock of ST-2 answered %v, want a refusal that names ST-1", err)
	}
}

func TestStatedLinksFollowTheGraph(t *testing.T) {
	t.Parallel()
	database := openStated(t)
	state := func(kind, toKind, to string, asserted bool) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			values ('issue', 'ST-1', $1, $2, $3, $4, '{"kind":"user","id":"stated-writer"}', 0, $5)`, kind, toKind, to, statedAt, asserted); err != nil {
			t.Fatal(err)
		}
	}
	state("needs", "issue", "ST-2", true)
	state("affects", "component", "ST/core", true)
	state("has_address", "url", "https://example.com/follow", true)
	state("mentions", "issue", "ST-3", true)
	state("needs", "block", "ST-1/spec#b-1", true)
	requireHeld(t, database, "ST-1", "affects component/ST/core", "has_address url/https://example.com/follow", "needs issue/ST-2")

	var first, again int64
	read := `select seq from stated_links where from_id = 'ST-1' and kind = 'needs'`
	if err := database.Pool.QueryRow(t.Context(), read).Scan(&first); err != nil {
		t.Fatal(err)
	}
	state("needs", "issue", "ST-2", true)
	if err := database.Pool.QueryRow(t.Context(), read).Scan(&again); err != nil || again != first {
		t.Errorf("a link stated again while it holds has row %d (%v), want its first row %d", again, err, first)
	}
	state("needs", "issue", "ST-2", false)
	state("affects", "component", "ST/core", false)
	requireHeld(t, database, "ST-1", "has_address url/https://example.com/follow")
}
