package storetest

import (
	"context"
	"maps"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// LeaveWritersToEvents takes who out of each row of graph_tuples whose event has the same actor, so that the row
// holds its writer in its event alone (store.TupleWriterSQL). A row of one of the kinds uncaused that has no event
// first gets one of its writer. It fails the test where no row of these kinds, or of any kind where it names none,
// loses its who.
func LeaveWritersToEvents(t testing.TB, database *store.Store, uncaused ...string) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			with caused as (
				insert into events (seq, type, actor, payload, notify)
				select 0, 'test.tuple', who, jsonb_build_object('tuple', seq), false
				from graph_tuples where source_event = 0 and kind = any($1::text[])
				returning id, payload
			)
			update graph_tuples t set source_event = caused.id from caused where t.seq = (caused.payload ->> 'tuple')::bigint
		`, uncaused); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `
			update graph_tuples t set who = null from events caused where caused.id = t.source_event and caused.actor = t.who`)
		return err
	}); err != nil {
		t.Fatalf("leave the writers of the tuples to their events: %v", err)
	}
	var left int
	if err := database.Pool.QueryRow(ctx, `
		select count(*) from graph_tuples where who is null and (cardinality($1::text[]) = 0 or kind = any($1::text[]))
	`, append([]string{}, uncaused...)).Scan(&left); err != nil {
		t.Fatalf("count the tuples that hold no writer: %v", err)
	}
	if left == 0 {
		t.Fatalf("no tuple of the kinds %v left its writer to its event, so a read of them proves nothing", uncaused)
	}
}

// HiddenWriterAsked is the error of a read that asks for the writer of a row that HideRowsWithoutWriters hid.
const HiddenWriterAsked = "the writer of a hidden row was asked for"

// HideRowsWithoutWriters takes each row of graph_tuples that holds no who from the readers of requests, and makes every
// read of the actor of its event fail. A statement that asks for the writer of such a row then fails for the server,
// which sees the row, and for a request too where it asks before the policy has taken the row away.
func HideRowsWithoutWriters(t testing.TB, database *store.Store) {
	t.Helper()
	run := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(context.Background(), statement); err != nil {
			t.Fatalf("hide the tuples that hold no writer with %s: %v", statement, err)
		}
	}
	run(`alter table graph_tuples enable row level security`)
	run(`create policy rows_with_writers on graph_tuples for select to dispatch_app using (coalesce(who::text, '') <> '')`)
	run(`alter table events rename to stored_events`)
	run(`create function told_actor(event bigint, actor jsonb) returns jsonb language plpgsql as $$
		begin
			if exists (select 1 from public.graph_tuples hidden where hidden.source_event = event and hidden.who is null) then
				raise exception '` + HiddenWriterAsked + `';
			end if;
			return actor;
		end $$`)
	var view string
	if err := database.Pool.QueryRow(context.Background(), `
		select 'create view events as select ' || string_agg(
			case attname when 'actor' then 'told_actor(id, actor) as actor' else quote_ident(attname) end, ', ' order by attnum
		) || ' from stored_events'
		from pg_attribute where attrelid = 'stored_events'::regclass and attnum > 0 and not attisdropped`).Scan(&view); err != nil {
		t.Fatalf("read the columns of the events: %v", err)
	}
	run(view)
	run(`grant select on events to dispatch_app`)
}

// ReturnEverySecondWriter writes who back into every second row that LeaveWritersToEvents took it from, so that the rows
// of one node are partly of the form that holds its writer and partly of the form that does not.
func ReturnEverySecondWriter(t testing.TB, database *store.Store) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		update graph_tuples t set who = caused.actor from events caused
		where caused.id = t.source_event and t.who is null and t.seq % 2 = 0`)
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("write the writer back into every second tuple: %d rows, %v, want some", tag.RowsAffected(), err)
	}
}

// PlacementRowsSQL reads the rows that graph_tuples leaves to the first part_of of a block of a document, each with the
// seq of that part_of, its time, its event and its writer: the block's first state, live, and its join of the document.
// They and the stored rows are what the block states. The join is left to the part_of where the state is, no in_document
// of the block is stored before it, and the first one after it, if there is one, comes after a gone.
var PlacementRowsSQL = `
	select placed.seq, placed.from_kind, placed.from_id, given.kind, given.to_kind, given.to_id, placed.at,
	       ` + store.TupleWriterSQL("placed") + ` as who, placed.source_event
	from graph_tuples placed
	cross join lateral (values
		('state', 'value', 'live', true),
		('in_document', 'artifact', split_part(placed.from_id, '#', 1), coalesce((
			select joined.seq > placed.seq and exists (
				select 1 from graph_tuples gone
				where gone.from_kind = 'block' and gone.from_id = placed.from_id and gone.kind = 'state' and gone.to_id = 'gone'
				  and gone.seq > placed.seq and gone.seq < joined.seq)
			from graph_tuples joined
			where joined.from_kind = 'block' and joined.from_id = placed.from_id and joined.kind = 'in_document'
			order by joined.seq
			limit 1
		), true))
	) as given(kind, to_kind, to_id, stands)
	where placed.from_kind = 'block' and placed.kind = 'part_of'
	  and placed.seq = public.dispatch_block_live_placement(placed.from_id) and given.stands`

// SeenPlacementRowsSQL reads the rows of PlacementRowsSQL for a reader under row policies: those of each block whose node
// the reader sees, and the join where it sees the document's node too. The reader need not see the part_of that holds
// them, as where the block stands in one that is hidden from it, so LetReadersReadPlacements makes what it asks.
const SeenPlacementRowsSQL = `
	select given.* from graph_nodes block
	cross join lateral public.test_placement_rows(block.id) given
	where block.kind = 'block' and (given.kind <> 'in_document' or exists (
		select 1 from graph_nodes document where document.kind = given.to_kind and document.id = given.to_id))`

// LetReadersReadPlacements makes the function that SeenPlacementRowsSQL asks: PlacementRowsSQL for one block, with the
// rights of the tables' owner.
func LetReadersReadPlacements(ctx context.Context, tx pgx.Tx) error {
	_, err := tx.Exec(ctx, `
		create function public.test_placement_rows(block text) returns table (
			seq bigint, from_kind text, from_id text, kind text, to_kind text, to_id text, at timestamptz, who jsonb, source_event bigint
		) language sql stable security definer set search_path = pg_catalog, public, pg_temp
		as $$ select * from (`+PlacementRowsSQL+`) given where given.from_id = block $$;
		grant execute on function public.test_placement_rows(text) to dispatch_app`)
	return err
}

// StatedRowsSQL reads every row that graph_tuples states: each stored row with its writer, and each row that it leaves to
// a part_of, at the seq of that part_of (PlacementRowsSQL). What it stated at a past time are the rows whose at is not later.
// It is a read of the tables' owner. SeenStatedRowsSQL answers the same to a reader under row policies.
var (
	StatedRowsSQL     = statedRowsSQL(PlacementRowsSQL)
	SeenStatedRowsSQL = statedRowsSQL(SeenPlacementRowsSQL)
)

func statedRowsSQL(placements string) string {
	return `
	select seq, from_kind, from_id, kind, to_kind, to_id, at, ` + store.TupleWriterSQL("stored") + ` as who, source_event, asserted
	from graph_tuples stored
	union all
	select seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event, true from (` + placements + `) given`
}

// StatedValues reads the values that graph_tuples states for the attribute of a node, oldest first (StatedRowsSQL).
func StatedValues(t testing.TB, database *store.Store, kind, id, attribute string) []string {
	t.Helper()
	rows, err := database.Pool.Query(context.Background(), `
		select to_id from (`+StatedRowsSQL+`) stated
		where from_kind = $1 and from_id = $2 and kind = $3 and to_kind = 'value'
		order by seq`, kind, id, attribute)
	if err != nil {
		t.Fatalf("read the %s of %s %s: %v", attribute, kind, id, err)
	}
	values, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the %s of %s %s: %v", attribute, kind, id, err)
	}
	return values
}

// LendWhatTheTupleWriterAsks lets today's writers of graph_tuples work on a schema from before the migration
// graph_tuples_left_out_rows. Only a test runs them there: the migration comes before the servers that hold them. It lends
// the columns of events and the function that they ask for, which answer nothing there, and lets a row hold no who. So
// the writers store the state and the join of each block, and they store who where events has lent columns. What it
// answers takes the loan back, and runs before a migration that adds a part of it.
func LendWhatTheTupleWriterAsks(t testing.TB, database *store.Store) (takeBack func()) {
	t.Helper()
	ctx := context.Background()
	run := func(statement string) {
		t.Helper()
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("lend the schema what the writers of graph_tuples ask for, or take it back, with %s: %v", statement, err)
		}
	}
	columns := map[string]string{"subject_project": "text", "target_project_keys": "text[]", "target_owner_required": "boolean"}
	returns := []string{`drop function public.dispatch_block_live_placement(text)`}
	for _, column := range slices.Sorted(maps.Keys(columns)) {
		var held bool
		if err := database.Pool.QueryRow(ctx, `select exists (select from pg_attribute
			where attrelid = 'public.events'::regclass and attname = $1 and not attisdropped)`, column).Scan(&held); err != nil {
			t.Fatalf("look for the column %s of the events: %v", column, err)
		}
		if !held {
			run(`alter table public.events add column ` + column + ` ` + columns[column])
			returns = append(returns, `alter table public.events drop column `+column)
		}
	}
	run(`alter table public.graph_tuples alter column who drop not null`)
	run(`create function public.dispatch_block_live_placement(block text) returns bigint language sql stable as 'select null::bigint'`)
	return func() {
		t.Helper()
		for _, statement := range returns {
			run(statement)
		}
	}
}

// StoreRowsWhole writes each row of graph_tuples in full, as a build before the shorter rows stored it: who in each row
// that leaves it to its event, and the rows that PlacementRowsSQL reads, each after the part_of that holds it. It gives
// every row a new seq, in the order that the rows had. It fails the test where the store holds each row in full already.
func StoreRowsWhole(t testing.TB, database *store.Store) {
	t.Helper()
	ctx := context.Background()
	if err := pgx.BeginFunc(ctx, database.Pool, func(tx pgx.Tx) error {
		for _, statement := range []string{
			`update graph_tuples t set who = caused.actor from events caused where caused.id = t.source_event and t.who is null`,
			`update graph_tuples set seq = -4 * seq`,
			`update graph_tuples set seq = -seq`,
			`insert into graph_tuples (seq, from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			 select seq + case kind when 'in_document' then 1 else 2 end, from_kind, from_id, kind, to_kind, to_id, at, who, source_event
			 from (` + PlacementRowsSQL + `) given`,
		} {
			tag, err := tx.Exec(ctx, statement)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				t.Errorf("no tuple is in a shorter form, so a comparison with the full rows proves nothing: %s", statement)
			}
		}
		_, err := tx.Exec(ctx, `select setval(pg_get_serial_sequence('graph_tuples', 'seq'), max(seq)) from graph_tuples`)
		return err
	}); err != nil {
		t.Fatalf("store the rows of graph_tuples in full: %v", err)
	}
}

// LeaveFirstRowsToPlacements takes away the first state, live, of each block that joined its document under the event of
// its first part_of, where both have the same event, time and writer, and with it the first in_document, where that has
// them too: the state and the join that a block's part_of states for it. A row of another time, event or writer stays,
// and so do each later one and one that has no event. A block that keeps its first state keeps its first join. Where it
// names blocks, by address, it leaves every other block as it is. It fails the test where it takes no join away.
func LeaveFirstRowsToPlacements(t testing.TB, database *store.Store, blocks ...string) {
	t.Helper()
	tag, err := database.Pool.Exec(context.Background(), `
		with placed as (
			select distinct on (first.from_id) first.from_id, first.source_event, first.at, `+store.TupleWriterSQL("first")+` as writer
			from graph_tuples first
			where first.from_kind = 'block' and first.kind = 'part_of'
			  and (cardinality($1::text[]) = 0 or first.from_id = any($1::text[]))
			order by first.from_id, first.seq
		), stated as (
			delete from graph_tuples state using placed
			where state.from_kind = 'block' and state.from_id = placed.from_id and state.kind = 'state' and state.to_id = 'live'
			  and placed.source_event <> 0 and state.source_event = placed.source_event and state.at = placed.at
			  and `+store.TupleWriterSQL("state")+` = placed.writer
			  and not exists (
				select 1 from graph_tuples earlier
				where earlier.from_kind = 'block' and earlier.from_id = state.from_id and earlier.kind = 'state' and earlier.seq < state.seq)
			  and exists (
				select 1 from graph_tuples joined
				where joined.from_kind = 'block' and joined.from_id = state.from_id and joined.kind = 'in_document'
				  and joined.source_event = placed.source_event)
			returning state.from_id
		)
		delete from graph_tuples joined using placed, stated
		where joined.from_kind = 'block' and joined.from_id = placed.from_id and joined.kind = 'in_document'
		  and stated.from_id = placed.from_id
		  and joined.source_event = placed.source_event and joined.at = placed.at
		  and `+store.TupleWriterSQL("joined")+` = placed.writer
		  and not exists (
			select 1 from graph_tuples earlier
			where earlier.from_kind = 'block' and earlier.from_id = joined.from_id and earlier.kind = 'in_document' and earlier.seq < joined.seq)
	`, append([]string{}, blocks...))
	if err != nil || tag.RowsAffected() == 0 {
		t.Fatalf("leave the first state and join of the blocks %v to their placements: %d joins, %v, want some", blocks, tag.RowsAffected(), err)
	}
}
