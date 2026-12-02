-- Contract migration C1 (for the follow-up drop release): validated constraints on three small
-- tables that refuse the contract unless every owed document is copied, both sweeps ended, and no
-- server_processes row from an earlier build remains. Once committed, legacy writes and earlier
-- build registrations fail at these constraints.

alter table document_block_spans_owed
  add constraint document_block_spans_owed_drained check (false);

alter table document_block_spans_copy
  add constraint document_block_spans_copy_done
  check (copied_at is not null and verified_at is not null);

alter table server_processes
  add constraint server_processes_block_spans check (block_spans);
