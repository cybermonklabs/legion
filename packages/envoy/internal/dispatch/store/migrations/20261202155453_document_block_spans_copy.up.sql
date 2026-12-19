-- 20261202155453_document_block_spans_copy.up.sql
-- State row for the leased background copy and verification pass of document_block_texts into
-- document_block_spans, and server_process_block_spans, the key-only table in which a process of
-- this build registers, beside its server_processes row and in the same statement
-- (processes.Register), that it writes every block text to document_block_spans as well. The
-- contract migration C1 and its explicit precondition query count each server_processes row that
-- has no such row. The table holds no foreign key to server_processes and no row is backfilled, so
-- this migration takes no lock on server_processes, which every page reads.

create table document_block_spans_copy (
  singleton boolean primary key default true check (singleton),
  cursor uuid,
  sweeping boolean not null default true,
  copied_at timestamptz,
  verifying boolean not null default false,
  verify_artifact uuid,
  verify_block text,
  -- The verification cursor names the same integer version as document_block_texts.version.
  -- squawk-ignore prefer-bigint-over-int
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

create table server_process_block_spans (
  instance uuid primary key
);
