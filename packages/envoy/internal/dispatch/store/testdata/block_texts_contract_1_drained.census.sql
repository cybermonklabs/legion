-- Counts rows blocking contract migration C1: owed documents, 1 unless document_block_spans_copy
-- has its row with both copied_at and verified_at set, and server_processes rows, live or not yet
-- pruned, with no server_process_block_spans row: what C1's guard,
-- block_texts_contract_unregistered_processes(), counts, written out here since the census runs
-- before C1 creates that function.
select
  (select count(*) from document_block_spans_owed)
  + case when exists (
      select 1 from document_block_spans_copy
      where copied_at is not null and verified_at is not null
    ) then 0 else 1 end
  + (select count(*) from server_processes p
     where not exists (select from server_process_block_spans b where b.instance = p.instance));
