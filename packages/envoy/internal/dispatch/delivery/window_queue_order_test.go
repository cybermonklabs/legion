package delivery

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The queue read writes the facts rows of the queued pull requests in one transaction. A staging's
// start locks the facts rows of its members in number order (StartStaging), and a ruleset wake locks
// the facts rows of its repository in that order too (writeRulesetWake): a queue read that took them
// in another order could hold one row while it waits for another that the start or the wake holds
// while it waits for the first, and Postgres would end one of them. So the read writes them in
// number order, whatever order GitHub's queue lists them in.
//
// Fails where the read writes the facts rows in Go's map order.
func TestAQueueReadWritesItsFactsRowsInNumberOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	r, fake := newWindowTestReconcile(t, &windowTestCI{present: true})
	for _, statement := range []string{
		`create table queue_write_order (seq bigint generated always as identity, number integer not null)`,
		`create function queue_write_order() returns trigger language plpgsql as $$
		begin
			if new.queued then
				insert into queue_write_order (number) values (new.number);
			end if;
			return new;
		end $$`,
		`create trigger queue_write_order before insert on pull_request_window_facts
			for each row execute function queue_write_order()`,
	} {
		if _, err := r.pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	const queued = 20
	var entries []any
	var want []int
	for number := queued; number >= 1; number-- {
		entries = append(entries, map[string]any{"position": queued + 1 - number, "state": "QUEUED",
			"headCommit":  map[string]any{"oid": fmt.Sprintf("group-%d", number)},
			"pullRequest": map[string]any{"number": number, "headRefOid": fmt.Sprintf("head-%d", number)}})
		want = append(want, queued+1-number)
	}
	fake.mu.Lock()
	fake.queue = entries
	fake.mu.Unlock()
	repo, err := settingRepo("acme/widgets")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.readQueue(ctx, repo, &windowPassCost{}); err != nil {
		t.Fatal(err)
	}
	rows, err := r.pool.Query(ctx, `select number from queue_write_order order by seq`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := pgx.CollectRows(rows, pgx.RowTo[int])
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != queued {
		t.Fatalf("control: the queue read wrote %d facts rows of queued pull requests, want %d: %v", len(got), queued, got)
	}
	if !slices.Equal(got, want) {
		t.Fatalf("the queue read wrote the facts rows of #%v in that order, want number order", got)
	}
}
