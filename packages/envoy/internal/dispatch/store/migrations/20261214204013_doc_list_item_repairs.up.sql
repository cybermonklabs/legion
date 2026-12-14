-- 20261214204013_doc_list_item_repairs.up.sql
--
-- The record of each repair a document room made of a list item that an apply left with no
-- leading paragraph, and the catch-up read that hands another process the records of the rows it
-- takes in.
--
--   doc_list_item_repairs
--                      one row per repair: the repaired item and the empty paragraph the room
--                      inserted at its start, each by its Yjs ID (the client, as the bits of its
--                      uint64 id in a bigint, and the clock), and version, the doc_updates row
--                      that stored the paragraph's structs, written in the transaction that
--                      stores that row (docs.appendWrites). The IDs hold across a compaction,
--                      whose fold keeps every live item's ID, so the record is never rewritten.
--                      A room reads the document's rows when it loads and the rows of the
--                      versions a catch-up takes in (doc_catch_up_rows_repairs), and drops from a
--                      page's frame its deletion of a recorded item when the frame deletes none
--                      of the item's recorded paragraphs (docs.listItemRepairs.guard). A room
--                      lets a record go once none of its paragraphs is live. A rebuild and a
--                      deletion of the room's stored history (docs.PgVersioned.Delete) delete
--                      them with that history; a prune deletes those above its ceiling with the
--                      rows it deletes.
--                      A document's delete and its restore keep them, as they keep that history.
--
--   doc_catch_up_rows_repairs(room, through)
--                      doc_catch_up_rows(room, through) with a sixth column: the records of the
--                      rows past through, as a JSON array of [item client, item clock,
--                      paragraph client, paragraph clock], null for none, the same on every row.
--                      The catch-up reads both in the one statement, so a room that applies
--                      another process's repair holds its record before any page sees the batch.
--
-- A row goes with the artifacts row it names (on delete cascade).
--
-- The table and the function are new: the release before this one neither reads nor writes the
-- table and never calls the function, and serves beside this one while the release rolls; its
-- rooms neither repair an item nor refuse a deletion. Neither holds a credential.
--
-- The release before this one rebuilds, deletes and prunes a history without deleting its
-- records, so while the release rolls a record can outlive the rows that held its paragraph, or
-- name a version a later append takes again. Such a record is harmless: a room guards an item
-- only while a paragraph its record names is live, and the IDs of a removed row are never written
-- again, since a Yjs client never reuses a clock and a room's client is new to each instance.
--
-- The way back is an image rollback alone. By hand, with no process of this release serving, the
-- block below also takes the schema back, and the last statement makes the next boot of this
-- release apply this migration again.
--
-- drop function doc_catch_up_rows_repairs(uuid, bigint);
-- drop table doc_list_item_repairs;
-- delete from schema_migrations where version = 20261214204013;
create table doc_list_item_repairs (
    artifact_id uuid not null references artifacts(id) on delete cascade,
    version bigint not null,
    item_client bigint not null,
    item_clock bigint not null,
    paragraph_client bigint not null,
    paragraph_clock bigint not null,
    primary key (artifact_id, version, paragraph_client, paragraph_clock)
);

create or replace function doc_catch_up_rows_repairs(room uuid, through bigint)
returns table (low bigint, high bigint, row_version bigint, row_update bytea, guarded boolean, repairs jsonb)
language plpgsql stable
set plan_cache_mode = force_generic_plan
as $$
begin
	return query
	with bounds as (
		select coalesce(min(version), 0) as low,
		       coalesce((select ceiling from doc_checkpoints where artifact_id = room), max(version), 0) as high
		from doc_updates where artifact_id = room
	), recorded as (
		select jsonb_agg(array[r.item_client, r.item_clock, r.paragraph_client, r.paragraph_clock]) as repairs
		from doc_list_item_repairs r
		where r.artifact_id = room and r.version > through
	)
	select bounds.low, bounds.high, stored.version, stored.update,
	       exists (select 1 from doc_guarded_ranges g where g.artifact_id = room),
	       recorded.repairs
	from bounds
	cross join recorded
	left join doc_updates stored
		on stored.artifact_id = room and stored.version > through and stored.version <= bounds.high
	order by stored.version;
end
$$;
