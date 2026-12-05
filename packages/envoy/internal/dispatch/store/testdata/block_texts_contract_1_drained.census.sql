-- Counts rows blocking contract migration C1: owed documents, 1 unless document_block_spans_copy
-- has its row with both copied_at and verified_at set, and server_processes rows with block_spans
-- false.
select
  (select count(*) from document_block_spans_owed)
  + case when exists (
      select 1 from document_block_spans_copy
      where copied_at is not null and verified_at is not null
    ) then 0 else 1 end
  + (select count(*) from server_processes where not block_spans);
