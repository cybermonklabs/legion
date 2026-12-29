package store

import (
	"testing"

	"github.com/jackc/pgx/v5"
)

// recordSettledMarks has each settlement only note what it was asked for. Whenever that is number 3, another transaction
// has just left a mark that is no later one.
const recordSettledMarks = `
create table settled_marks (place bigint generated always as identity, number integer);
create or replace function public.settle_pull_request_item_claim_marks(p_repo text, p_number integer, p_writes jsonb default '[]') returns void
language plpgsql as $$
begin
	insert into settled_marks (number) values (p_number);
	delete from pull_request_item_claim_marks where repo = p_repo and number = p_number;
	if p_number = 3 then
		insert into pull_request_item_claim_marks (repo, number) values (p_repo, 900);
	end if;
end $$`

func TestLaterItemClaimMarksAreSettledBehindEveryOther(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	changeRow(t, database, recordSettledMarks)
	changeRow(t, database, `insert into pull_request_item_claim_marks (repo, number, later)
		select 'acme/renamed', number, true from generate_series(1, 45) number`)
	changeRow(t, database, `insert into pull_request_item_claim_marks (repo, number) values ('acme/other', 800)`)
	settled := func() []int {
		t.Helper()
		rows, err := database.Pool.Query(t.Context(), `select number from settled_marks order by place`)
		if err != nil {
			t.Fatal(err)
		}
		numbers, err := pgx.CollectRows(rows, pgx.RowTo[int])
		if err != nil {
			t.Fatal(err)
		}
		return numbers
	}

	if err := database.SettleItemClaimMarks(t.Context(), ""); err != nil {
		t.Fatal(err)
	}
	if got := settled(); len(got) != 1 || got[0] != 800 {
		t.Fatalf("a pass that waits for the marks settled %v, want 800 alone", got)
	}
	if err := database.FillKeys(t.Context(), discardLog); err != nil {
		t.Fatal(err)
	}
	if done, err := database.KeyFillsDone(t.Context()); err != nil || done {
		t.Fatalf("with later marks left KeyFillsDone=%t error=%v, want false", done, err)
	}

	if err := database.SettleEveryItemClaimMark(t.Context()); err != nil {
		t.Fatal(err)
	}
	got := settled()
	if len(got) != 47 {
		t.Fatalf("the worker settled %d marks, want 800, the 45 later ones and the one that came in between: %v", len(got), got)
	}
	for place, number := range got[1:21] {
		if number != place+1 {
			t.Fatalf("the first later marks were settled as %v, want them in their order", got[1:21])
		}
	}
	if got[21] != 900 {
		t.Errorf("the mark that came while later ones were settled went at place %v, want it right behind the %d of that turn", got[21:], laterItemClaimMarksBatch)
	}
}
