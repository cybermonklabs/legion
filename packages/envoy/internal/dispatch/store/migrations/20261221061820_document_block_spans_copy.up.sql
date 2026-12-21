-- 20261221061820_document_block_spans_copy.up.sql
-- State row for the leased background copy and verification pass of document_block_texts into
-- document_block_spans, and server_process_block_spans, the key-only table in which a process of
-- this build registers, beside its server_processes row and in the same statement
-- (processes.Register), that it writes every block text to document_block_spans as well. The
-- contract migration C1 and its explicit precondition query count each server_processes row that
-- has no such row. The table holds no foreign key to server_processes and no row is backfilled, so
-- this migration takes no lock on server_processes, which every page reads.
--
-- The copy's one row starts its sweep at once where document_block_texts holds a row, and reads
-- done where it holds none. Deregistration and the prune delete a process's server_processes row
-- and, in the same statement, its server_process_block_spans row, as they do its other
-- registration rows: server_processes first, the order the registration writes them in.
--
-- The copy is the last arm of every block-index tick, under the lease block-index, so it needs no
-- command and adds no lease. Each tick it copies the documents document_block_spans_owed
-- (20261221061819) names, then, while the copy row is sweeping, the next documents of
-- document_block_texts, and once that sweep reaches the end it sets copied_at and starts a
-- verification sweep, which compares every key of document_block_texts with document_block_spans
-- and sets verified_at at its end. A tick writes at most 20,000 rows, a batch at most 2,000 rows
-- or 8 MiB of text, and a text over 8 MiB is copied in a transaction of its own whose bounds grow
-- with its size at 32 MiB a second. Each transaction that takes a document's owner lock first
-- sets transaction_timeout to 800 ms, idle_in_transaction_session_timeout to 200 ms, and
-- lock_timeout and statement_timeout to 500 ms, so Postgres ends it, and frees its locks, once it
-- passes those bounds, whatever the server process does. Each batch reads its rows back as the
-- contract's view reads them and rolls back on a difference, which leaves the document owed, and
-- a document leaves document_block_spans_owed only once its own check of every key finds no
-- difference and no write has come since.
--
-- A tick that copied, checked or rolled back anything, or after which the copy still owes
-- something, logs "dispatch: block texts copied" with documents, rows, held, mismatches, checked,
-- rolled_back, left_to_copy, lock_held_max_ms, rehold_versions, rehold_oldest_age_s,
-- oversized_texts, oversized_largest_bytes, oversized_lock_held_max_ms, sweeping and verifying.
-- Where document_block_texts is gone, the copy does nothing and logs nothing.
--
-- The copy runs only on PostgreSQL 17 or later, the first release with the transaction_timeout
-- that each of its transactions sets first: on an earlier server it copies nothing and logs, each
-- tick, "dispatch: block texts copy copies nothing: the server lacks transaction_timeout, which
-- PostgreSQL 17 added and every transaction of the copy sets first, so the copy, and the contract
-- migration C1 that waits for it, wait for PostgreSQL 17 or later" with the server's
-- server_version_num.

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
