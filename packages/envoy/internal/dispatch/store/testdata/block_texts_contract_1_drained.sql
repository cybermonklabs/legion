-- Contract migration C1 (for the follow-up drop release): validated constraints on two small
-- tables that refuse the contract unless every owed document is copied, both sweeps ended, and
-- every server_processes row, live or not yet pruned, has its server_process_block_spans row, which
-- a process of a build that writes document_block_spans registers beside it. C1 alters no table
-- that every page reads.
--
-- A guard checks that last precondition once, as C1 adds it:
-- block_texts_contract_unregistered_processes() counts the server_processes rows with no
-- registration row, and the validated check document_block_spans_copy_every_process_registered on
-- the copy's one row requires the count to be 0. Postgres runs the check while ADD CONSTRAINT
-- runs, over the server_processes rows C1's snapshot holds, so a process that registers after
-- that statement is not counted. C1 then drops the check and the function again, since a dump
-- taken between C1 and C2 must restore: nothing C1 leaves in the schema reads another table, so a
-- restore loads the copy's row whatever order it loads the tables in. Nothing fences
-- server_processes after C1: a process of an earlier build can still register until C2 drops the
-- old tables. After C1, that build's legacy write of document_block_texts fails at
-- document_block_spans_owed_drained, through its trigger's insert.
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
