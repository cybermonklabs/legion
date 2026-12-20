-- 20261220105300_issue_spec_search.up.sql - an issue's spec lexemes in a table of their own, so no
-- issue write enters them in issues_search.
--
-- issues.search held the key and the title at weight A and the whole spec at weight C
-- (issue_search_vector), so every write of an issues row that was not HOT - a title, a status, an
-- assignee, a rank - entered one issues_search entry for each lexeme of the spec, thousands of
-- index pages read cold for a large spec, inside the request's transaction.
--
-- issue_spec_search holds the spec's half, issue_spec_vector(issue_embedding_spec(key)), under a
-- GIN of its own (fastupdate off, as issues_search, 20261108015800). Once the cutover is set
-- (issue_spec_search_state.cut_at) the issues trigger writes the key and title alone
-- (issue_head_vector), and a reader of an issue's keyword vector reads issue_search_effective: the
-- stored vector where it still holds weight C (a row written whole), else the head joined with the
-- spec row, byte for byte the vector issue_search_vector gives. Before the cutover every row is
-- written whole, so a process of the release before, which reads issues.search alone, finds every
-- issue by its spec.
--
-- A spec whose vector lies within 16 KiB of the tsvector limit (1,048,575 bytes) has a spec row
-- whose search is null: the 16 KiB leaves room for the head of any title (contracts.IssueTitleMax),
-- so head || spec never passes the limit where the spec row holds a vector, and an issue whose spec
-- row is null keeps its own row whole.
--
-- issue_search_owed holds the writes a version of a primary document owes its issue: part 'issue',
-- issues.search rewritten whole from the newest spec (before the cutover), and part 'spec', the
-- spec row written from it. A background pass writes each in a bounded transaction of its own, so
-- the version write enters no spec lexeme in either GIN. lexemes is the spec's lexeme count, which
-- sizes the pass's batches.
--
-- issue_spec_search_state is the fill's cursor (fill_cursor, fill_retry, filled_at), the cutover
-- (cut_at; cut_refused_at, set by envoy-dispatch issue-search-widen, holds it off) and the narrowing
-- pass's cursor. migration_xid is the transaction this migration ran in, which the fill waits past.
-- server_process_issue_spec_search records each process whose build reads issue_search_effective,
-- written and deleted with its server_processes row as server_process_rank_lock_order is
-- (20261217112819); the cutover waits until no process without a row is in the fleet.
--
-- search_term_queue.part is 'spec' for a row the spec table's trigger queues after the cutover, so
-- the term pass composes an issue's old vector from the part each row describes.
--
-- Locks: the one table of an earlier migration this takes a lock on is search_term_queue, ACCESS
-- EXCLUSIVE for its new column, which every item write inserts into, so it waits at most 500 ms as
-- 20261101182522 gives. The rest are new tables and functions. Rolling back before the cutover is an
-- image rollback; after it, issue-search-widen first (the down file says why).
set local lock_timeout = '500ms';

create table issue_spec_search (
  issue_key text primary key,
  search tsvector
);
create index issue_spec_search_search on issue_spec_search using gin (search) with (fastupdate = off);

create table issue_spec_search_state (
  id boolean primary key default true check (id),
  migration_xid xid8 not null default pg_current_xact_id(),
  fill_cursor text not null default '',
  fill_retry text[] not null default '{}',
  filled_at timestamptz,
  cut_at timestamptz,
  cut_refused_at timestamptz,
  narrow_cursor text not null default '',
  narrow_retry text[] not null default '{}',
  narrowed_at timestamptz
);
insert into issue_spec_search_state default values;

create table issue_search_owed (
  issue_key text not null,
  part text not null check (part in ('issue', 'spec')),
  lexemes bigint not null,
  owed_at timestamptz not null,
  next_attempt_at timestamptz not null default now(),
  primary key (issue_key, part)
);
create index issue_search_owed_due on issue_search_owed (next_attempt_at, issue_key, part);

create table server_process_issue_spec_search (
  instance uuid primary key,
  issue_spec_search bigint not null
);

alter table search_term_queue add column part text check (part = 'spec');

create function issue_head_vector(p_key text, p_title text) returns tsvector
language sql immutable parallel safe as $$
  select setweight(search_vector(search_text(p_key), search_text(p_title)), 'A')
$$;

create function issue_spec_vector(p_spec text) returns tsvector
language plpgsql immutable as $$
declare
  v tsvector;
begin
  v := setweight(to_tsvector('english', search_document_text(coalesce(p_spec, ''))), 'C');
  if pg_column_size(v) > 1048575 - 16384 then
    return null;
  end if;
  return v;
exception when program_limit_exceeded then
  return null;
end $$;

-- A head never holds weight C: issue_head_vector sets every lexeme to A.
create function issue_search_whole(p_search tsvector) returns boolean
language sql immutable parallel safe as $$
  select p_search is not null and ts_filter(p_search, '{c}') <> ''::tsvector
$$;

create function issue_search_effective(p_search tsvector, p_spec tsvector) returns tsvector
language sql immutable parallel safe as $$
  select case when p_search is null or issue_search_whole(p_search) then p_search
              else p_search || coalesce(p_spec, ''::tsvector) end
$$;

create function issue_spec_search_cut() returns boolean
language sql stable as $$
  select cut_at is not null from issue_spec_search_state
$$;
