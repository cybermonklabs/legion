-- Contract migration C1 (for the follow-up drop release): validated constraints on two small
-- tables that refuse the contract unless every owed document is copied, both sweeps ended, and
-- every server_processes row, live or not yet pruned, has its server_process_block_spans row, which
-- a process of a build that writes document_block_spans registers beside it. C1 alters no table
-- that every page reads.
--
-- A guard checks that last precondition once, as C1 commits:
-- block_texts_contract_unregistered_processes() counts the server_processes rows with no
-- registration row, and the validated check document_block_spans_copy_every_process_registered on
-- the copy's one row requires the count to be 0. C1 then drops the check and the function again,
-- so nothing C1 leaves in the schema reads another table, and a restore of a dump taken between C1
-- and C2 loads the copy's row whatever order it loads the tables in. A check of a row is checked
-- again only when the row is written, which the copy does only while it sweeps, verifies or copies
-- an owed document, and none of these runs once C1 has committed, so the standing check gave
-- nothing more. Nothing fences server_processes after C1: a process of an earlier build can still
-- register until C2 drops the old tables. After C1, that build's legacy write of
-- document_block_texts fails at document_block_spans_owed_drained, through its trigger's insert.
--
-- The function names each table with its schema, since a check runs under its caller's
-- search_path.

alter table document_block_spans_owed
  add constraint document_block_spans_owed_drained check (false);

alter table document_block_spans_copy
  add constraint document_block_spans_copy_done
  check (copied_at is not null and verified_at is not null);

create function block_texts_contract_unregistered_processes()
returns bigint language sql stable as $$
  select count(*) from public.server_processes p
  where not exists (select from public.server_process_block_spans b where b.instance = p.instance)
$$;

alter table document_block_spans_copy
  add constraint document_block_spans_copy_every_process_registered
  check (block_texts_contract_unregistered_processes() = 0);

alter table document_block_spans_copy
  drop constraint document_block_spans_copy_every_process_registered;

drop function block_texts_contract_unregistered_processes();
