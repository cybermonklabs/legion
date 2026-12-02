-- 20261202155453_document_block_spans_copy.up.sql
-- State row for the leased background copy and verification pass of document_block_texts into
-- document_block_spans, and the server_processes capability column read by the contract migration.

create table document_block_spans_copy (
  singleton boolean primary key default true check (singleton),
  cursor uuid,
  sweeping boolean not null default true,
  copied_at timestamptz,
  verifying boolean not null default false,
  verify_artifact uuid,
  verify_block text,
  verify_version integer,
  verified_at timestamptz,
  mismatches bigint not null default 0
);

insert into document_block_spans_copy (sweeping, copied_at, verified_at)
select
  e.held,
  case when e.held then null else now() end,
  case when e.held then null else now() end
from (select exists (select 1 from document_block_texts) as held) e;

alter table server_processes
  add column block_spans boolean not null default false;
