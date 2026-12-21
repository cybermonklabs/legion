-- 20261221032447_issue_spec_search.up.sql - an issue's spec lexemes in a table of their own, so no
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
-- spec row, byte for byte the vector issue_search_vector gives. Before the cutover a row is written
-- whole, so a process of the release before, which reads issues.search alone, finds the issue by its
-- spec, unless its whole vector would hold more lexemes than issue_search_whole_rewrite_bound(): a
-- write of such a row enters more GIN entries than one transaction writes within 5 s cold, so it is
-- narrowed then too (narrowed_before_cut), and the release before misses its spec's words while it
-- serves. The issues trigger keeps a narrowed row's head; the release's boot narrows each row stored
-- over the bound before it serves, and the owed writes narrow one whose new spec passes it.
--
-- A spec whose vector lies within 16 KiB of the tsvector limit (1,048,575 bytes) has a spec row
-- whose search is null: the 16 KiB leaves room for the head of any title (contracts.IssueTitleMax),
-- so head || spec never passes the limit where the spec row holds a vector, and an issue whose spec
-- row is null keeps its own row whole.
--
-- A version of a primary document writes no issues row (artifact_versions_issues_search): it
-- records what it owes its issue in issue_search_owed, part 'issue' (before the cutover: issues.search
-- rewritten whole from the newest spec, so the release before still finds the new spec once the pass
-- has run, or, for a narrowed row or one whose whole vector would pass the bound, the spec row and the
-- head) and part 'spec' (the spec row written from the newest spec; after the cutover also the
-- issue row's head where that row is still whole). A background pass writes each in a bounded
-- transaction of its own, so the version write enters no spec lexeme in either GIN. lexemes is the
-- spec's lexeme count, which sizes the pass's batches.
--
-- A title write rewrites no embeddings row that holds a vector (embeddings_enqueue_issue): it
-- records the issue in embeddings_issue_owed, which the queue embeds in its own transaction.
--
-- issue_spec_search_state is the fill's cursor (fill_cursor, fill_retry, filled_at), the cutover
-- (cut_at; cut_refused_at, set by envoy-dispatch issue-search-widen, holds it off), the narrowing
-- pass's cursor and the widen's: while widen_started_at is set the widen rebuilds each issue's
-- whole vector in issues.search_whole, a column it adds and swaps in as issues.search, which the
-- issues trigger writes at each key and title write (widen_cursor, widen_retry, widened_at: its
-- rebuild batches). migration_xid is the transaction this migration ran in, which the fill waits
-- past.
-- server_process_issue_spec_search records each process whose build reads issue_search_effective,
-- written and deleted with its server_processes row as server_process_rank_lock_order is
-- (20261217112819); the cutover waits until no process without a row is in the fleet.
--
-- search_term_queue.part is 'spec' for a row the spec table's trigger queues after the cutover, so
-- the term pass composes an issue's old vector from the part each row describes.
--
-- Locks: issue_spec_search's foreign key takes SHARE ROW EXCLUSIVE on issues, to add the trigger
-- that deletes an issue's spec row with the issue, and search_term_queue takes ACCESS EXCLUSIVE for
-- its new column; issue writes take both tables' row locks, so the migration takes them in the
-- writers' order, issues first, and waits for either at most 500 ms as 20261101182522 gives. The
-- rest are new tables, functions and function bodies, so no other table is locked. Rolling back
-- needs issue-search-widen first once any row is narrowed, before the cutover too (the down file
-- says why).
set local lock_timeout = '500ms';

create table issue_spec_search (
  issue_key text primary key references issues (key) on delete cascade,
  search tsvector,
  narrowed_before_cut boolean not null default false
);
create index issue_spec_search_search on issue_spec_search using gin (search) with (fastupdate = off);
-- The cutover queues each issue narrowed before it for its search table row again, from these few.
create index issue_spec_search_narrowed_before_cut on issue_spec_search (issue_key) where narrowed_before_cut;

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
  narrowed_at timestamptz,
  widen_started_at timestamptz,
  widen_cursor text not null default '',
  widen_retry text[] not null default '{}',
  widened_at timestamptz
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

create function issue_search_widening() returns boolean
language sql stable as $$
  select widen_started_at is not null from issue_spec_search_state
$$;

-- store.IssueSearchWholeRewriteBound: the most lexemes a row holds whole before the cutover, the
-- largest count at which each issue write of a whole row measured under 5 s cold.
create function issue_search_whole_rewrite_bound() returns integer
language sql immutable parallel safe as $$
  select 5493
$$;

-- Before the cutover, and while issue-search-widen has not refused it, the trigger keeps the head of
-- a row narrowed before it, whichever build writes the row, and writes the head in place of a whole
-- vector over issue_search_whole_rewrite_bound(), whose spec the owed writes then put in its spec
-- row. A whole vector within 16 KiB of the tsvector limit stays whole, as its spec row would be null.
-- search_whole exists only while issue_search_widening(): the widen adds it with widen_started_at
-- and swaps it in as search when it clears it, each in one transaction.
create or replace function issues_search() returns trigger language plpgsql as $$
declare
  v_cut boolean;
  v_refused boolean;
  v_whole tsvector;
begin
  select cut_at is not null, cut_refused_at is not null into v_cut, v_refused from issue_spec_search_state;
  if v_cut and not exists (
    select 1 from issue_spec_search s where s.issue_key = new.key and s.search is null
  ) then
    new.search := issue_head_vector(new.key, new.title);
  elsif not v_cut and not v_refused and exists (
    select 1 from issue_spec_search s where s.issue_key = new.key and s.narrowed_before_cut and s.search is not null
  ) then
    new.search := issue_head_vector(new.key, new.title);
  else
    v_whole := issue_search_vector(new.key, new.title, issue_embedding_spec(new.key));
    if not v_cut and not v_refused and length(v_whole) > issue_search_whole_rewrite_bound()
        and pg_column_size(v_whole) <= 1048575 - 16384 then
      new.search := issue_head_vector(new.key, new.title);
    else
      new.search := v_whole;
    end if;
  end if;
  if issue_search_widening() then
    new.search_whole := coalesce(v_whole, issue_search_vector(new.key, new.title, issue_embedding_spec(new.key)));
  end if;
  new.title_lexemes := title_lexemes(new.title);
  return new;
end $$;

create or replace function artifact_versions_issues_search() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number and v.markdown is not null
  ) then
    insert into issue_search_owed as o (issue_key, part, lexemes, owed_at, next_attempt_at)
    select v_key, p.part, coalesce(length(new.search), 0), now(), now()
      from unnest(case when issue_spec_search_cut() then array['spec'] else array['issue', 'spec'] end) as p(part)
    on conflict (issue_key, part) do update
      set lexemes = excluded.lexemes,
          owed_at = greatest(excluded.owed_at, o.owed_at + interval '1 microsecond'),
          next_attempt_at = excluded.next_attempt_at;
  end if;
  return null;
end $$;

-- Before the cutover a spec row changes the vector of this release's readers alone, and only of an
-- issue narrowed before it, so only such a row queues its issue's search table row then; the term
-- counts are rebuilt at the cutover (issueSearchTermsReset).
create function issue_spec_search_queue() returns trigger language plpgsql as $$
begin
  if issue_spec_search_cut() then
    insert into search_items_queue (kind, item_id) values ('issue', new.issue_key);
    insert into search_term_queue (kind, issue_key, part, old_search)
    values ('issue', new.issue_key, 'spec',
            case when tg_op = 'UPDATE' then coalesce(old.search, ''::tsvector) else ''::tsvector end);
  elsif new.narrowed_before_cut then
    insert into search_items_queue (kind, item_id) values ('issue', new.issue_key);
  end if;
  return null;
end $$;
create trigger issue_spec_search_queue after insert or update on issue_spec_search
  for each row execute function issue_spec_search_queue();

-- A title write rewrites no embeddings row that holds a vector, which would enter the unchanged
-- vector in both HNSW indexes again: as a spec version does (20261215120225), it writes the issue's
-- text only to a vectorless row no claim holds, under the owner key's shared try, and otherwise
-- records the issue owed for the queue to embed in its own transaction.
create or replace function embeddings_enqueue_issue() returns trigger language plpgsql as $$
begin
  if tg_op = 'UPDATE' then
    perform 1 from embeddings e
    where e.kind = 'issue' and e.id = new.key and e.embedding is null
    for update skip locked;
    if not (found and pg_try_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || 'issue' || '/' || split_part(new.key, '#', 1), 0))) then
      insert into embeddings_issue_owed (issue_key, owed_at, next_attempt_at)
      values (new.key, now(), now())
      on conflict (issue_key) do update
        set owed_at = greatest(excluded.owed_at, embeddings_issue_owed.owed_at + interval '1 microsecond'),
            next_attempt_at = excluded.next_attempt_at;
      perform pg_notify('dispatch_embeddings', '');
      return new;
    end if;
  end if;
  perform embeddings_enqueue('issue', new.key, issue_embedding_text(new.title, issue_embedding_spec(new.key)));
  return new;
end $$;
