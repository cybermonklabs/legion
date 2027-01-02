package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const addressedIssue = "ADR-1"

func seedAddressedIssue(t *testing.T, db *Store) {
	t.Helper()
	ctx := t.Context()
	execFixture(t, ctx, db, "the project", `insert into projects (key, name, default_assignee) values ('ADR', 'Addresses', 'alice@example.com')`)
	execFixture(t, ctx, db, "the issue", `
		insert into issues (key, project_key, number, title, created_by, rank, status)
		values ($1, 'ADR', 1, 'Addressed', '{"kind":"user","id":"alice"}', 'U', 'todo')`, addressedIssue)
}

// saveAddressesAsBefore is a save of the release before: it deletes every address of the issue, adds those that the save names,
// and appends the event behind them.
func saveAddressesAsBefore(t *testing.T, db *Store, by string, addresses ...string) (event int64) {
	t.Helper()
	ctx := t.Context()
	if err := pgx.BeginFunc(ctx, db.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from issue_external_links where issue_key = $1`, addressedIssue); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `insert into issue_external_links (issue_key, url, kind) select $1, url, 'url' from unnest($2::text[]) url`,
			addressedIssue, addresses); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `
			insert into events (issue_key, seq, type, actor, payload, notify)
			select $1, 1 + coalesce(max(seq), 0), 'issue.updated', jsonb_build_object('kind', 'user', 'id', $2::text), '{"changed": ["external_links"]}', false
			from events where issue_key = $1 returning id`, addressedIssue, by).Scan(&event)
	}); err != nil {
		t.Fatalf("save the addresses %v as %s: %v", addresses, by, err)
	}
	return event
}

func requireAddressRows(t *testing.T, db *Store, when, query string, want ...string) {
	t.Helper()
	rows, err := db.Pool.Query(t.Context(), query)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n%s\nwant\n%s", when, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

const addressTuples = `
	select to_id || case when asserted then ' added' else ' ended' end || ' by ' || (who ->> 'id') || ' in ' || source_event
	from graph_tuples where from_id = 'ADR-1' and kind = 'has_address' order by seq`

func TestASaveOfTheReleaseBeforeAddsToTheGraphOnlyTheAddressesThatItChanged(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedAddressedIssue(t, db)
	const first, second, third = "https://tracker.example/1", "https://tracker.example/2", "https://tracker.example/3"
	began := saveAddressesAsBefore(t, db, "alice", first, second)
	tuples := []string{
		fmt.Sprintf("%s added by alice in %d", first, began),
		fmt.Sprintf("%s added by alice in %d", second, began),
	}
	requireAddressRows(t, db, "after the first save the graph has", addressTuples, tuples...)
	saveAddressesAsBefore(t, db, "bob", second, first)
	requireAddressRows(t, db, "after a save of the same addresses the graph has", addressTuples, tuples...)
	moved := saveAddressesAsBefore(t, db, "carol", second, third)
	requireAddressRows(t, db, "after a save that changed an address the graph has", addressTuples, append(tuples,
		fmt.Sprintf("%s ended by carol in %d", first, moved), fmt.Sprintf("%s added by carol in %d", third, moved))...)
	requireAddressRows(t, db, "the links that stand are",
		`select to_id from stated_links where from_kind = 'issue' and from_id = 'ADR-1' and kind = 'has_address' order by to_id`, second, third)
}

func TestAnAddressOfTheGraphStandsInTheTableThatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	db := openTestStore(t)
	seedAddressedIssue(t, db)
	addresses := []string{
		"HTTP://GitHub.com/Acme/Widgets/Pull/7/?w=1#r2",
		"https://github.com/acme/../pull/9",
		"https://github.com/acme/widgets/issues/8#c1",
		"https://github.com/acme/widgets/pull/7/files",
		"https://tracker.example/acme/widgets/pull/7",
	}
	var held []string
	for _, address := range addresses {
		held = append(held, address+" "+model.ExternalLinkAt(address).Kind)
	}
	state := func(asserted bool, addresses ...string) {
		t.Helper()
		execFixture(t, t.Context(), db, "the links of the graph", `
			insert into graph_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event, asserted)
			select 'issue', 'ADR-1', 'has_address', 'url', url, now(), '{"kind":"user","id":"alice"}', 0, $1 from unnest($2::text[]) url`, asserted, addresses)
	}
	const rows = `select url || ' ' || kind from issue_external_links where issue_key = 'ADR-1' order by url collate "C"`
	state(true, addresses...)
	requireAddressRows(t, db, "the table has", rows, held...)
	state(false, addresses[1:]...)
	requireAddressRows(t, db, "once all links but one have ended the table has", rows, held[0])
}
