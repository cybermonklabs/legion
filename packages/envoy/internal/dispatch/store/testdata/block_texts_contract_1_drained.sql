-- Contract migration C1 (for the follow-up drop release): validated constraints on two small
-- tables that refuse the contract unless every owed document is copied, both sweeps ended, and
-- every server_processes row, live or not yet pruned, has its server_process_block_spans row, which
-- a process of a build that writes document_block_spans registers beside it. C1 alters no table
-- that every page reads.
--
-- A guard holds that last precondition when C1 commits: block_texts_contract_unregistered_processes()
-- counts the server_processes rows with no registration row, and the validated check
-- document_block_spans_copy_every_process_registered on the copy's one row requires the count to be
-- 0. Postgres checks it again only when that row is written, which the copy does only while it
-- sweeps, verifies or copies an owed document, and none of these runs once C1 has committed. So
-- nothing fences server_processes after C1: a process of an earlier build can still register until
-- C2 drops the old tables. After C1, that build's legacy write of document_block_texts fails at
-- document_block_spans_owed_drained, through its trigger's insert.
--
-- The function names each table with its schema: a check runs under its caller's search_path, and
-- pg_restore loads a table's rows under an empty one.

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
