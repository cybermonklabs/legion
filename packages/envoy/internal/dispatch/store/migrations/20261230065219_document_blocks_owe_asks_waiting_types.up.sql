-- 20261230065219_document_blocks_owe_asks_waiting_types.up.sql
-- Owe refs_forms_owed the ask of a block of each type that waits on a person, not of 'ask' alone.
--
-- Whether a block type waits on a person is one property of the block schema: waits_on_person of its
-- supertag node in graph_nodes. The server installs the schema from those nodes
-- (schemanodes.InstallFromStore) and tests a held ask with the types it names there
-- (refs.AskBlockHeldSQL, pmdoc.WaitingTypes). The three functions of
-- 20261224033131_document_blocks_asks_refs_forms_trigger named the type 'ask' themselves, so a
-- second waiting type would have changed what the server indexes and owed nothing for it. They now
-- read the same nodes: a live supertag that is a block type and waits on a person.
--
-- Each function reads the types once for each call, into a variable. The read is one lookup by the
-- primary key's leading column. A subquery in the insert itself would not do: PL/pgSQL keeps the
-- plan of a session's first calls, and one made for a write of many blocks then reads all of asks
-- for a write of a few.
--
-- Each statement is a create or replace function, so no lock is taken on document_blocks, on asks or
-- on graph_nodes, no trigger changes, and no stored row is written. 'ask' is the only type that waits
-- on a person, so these functions owe the asks that the replaced ones owed: the release before runs
-- beside them, and an image rollback needs no statement.
create or replace function document_blocks_owe_asks_added() returns trigger language plpgsql as $$
declare
  waiting text[] := array(
    select s.id from graph_nodes s
    where s.kind = 'supertag' and s.state <> 'gone'
      and s.attributes @> '{"block_type": true, "waits_on_person": true}');
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now() from added
  join asks k on k.block_artifact_id = added.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(added.block_id) and k.block_id = added.block_id
  where added.type = any (waiting)
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
create or replace function document_blocks_owe_asks_gone() returns trigger language plpgsql as $$
declare
  waiting text[] := array(
    select s.id from graph_nodes s
    where s.kind = 'supertag' and s.state <> 'gone'
      and s.attributes @> '{"block_type": true, "waits_on_person": true}');
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now() from gone
  join asks k on k.block_artifact_id = gone.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(gone.block_id) and k.block_id = gone.block_id
  where gone.type = any (waiting)
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
create or replace function document_blocks_owe_asks_moved() returns trigger language plpgsql as $$
declare
  waiting text[] := array(
    select s.id from graph_nodes s
    where s.kind = 'supertag' and s.state <> 'gone'
      and s.attributes @> '{"block_type": true, "waits_on_person": true}');
begin
  insert into refs_forms_owed (kind, id, enqueued_at)
  select distinct 'ask', k.id, now()
  from (values (old.artifact_id, old.block_id, old.type), (new.artifact_id, new.block_id, new.type))
       moved (artifact_id, block_id, type)
  join asks k on k.block_artifact_id = moved.artifact_id and k.block_id is not null
    and block_id_key(k.block_id) = block_id_key(moved.block_id) and k.block_id = moved.block_id
  where moved.type = any (waiting)
  on conflict (kind, id) do update set enqueued_at = excluded.enqueued_at;
  return null;
end;
$$;
