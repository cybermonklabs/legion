-- 20261209213003_embeddings_issue_owed.up.sql - a new version of an issue's spec records the
-- issue as owed its embedding text, and writes no row of embeddings.
--
-- Why. Each version insert of an issue's primary document fired embeddings_enqueue_issue_spec
-- (0140, latest body 20261209083726), which upserted the issue's embeddings row with its new text
-- inside the version insert's transaction. That update changes next_attempt_at, a key of
-- embeddings_pending, so it is never HOT, and PostgreSQL inserts the row's unchanged vector into
-- embeddings_cosine and embeddings_cosine_issue again. On a cold cache that one insert read 2,107 to
-- 3,309 pages and waited 4.6 to 6.5 s on I/O, inside the transaction of a document save. The
-- embedder writes the row again with the new vector anyway.
--
-- What changes. embeddings_issue_owed holds one row per issue whose spec changed since the queue
-- last wrote its text: owed_at is when, and next_attempt_at is the queue's claim on the row, as on
-- embeddings. The trigger function keeps its lock of the issue (for no key update of i) and its
-- test that the version is the newest of the statement, and then upserts the issue's owed row in
-- place of the call of embeddings_enqueue, and announces it on dispatch_embeddings, the channel
-- embeddings_enqueue announces a new text on. A conflicting upsert moves owed_at past the value it
-- held by a microsecond at least, so owed_at changes with every version, and it makes the row due
-- at once, as embeddings_enqueue makes a row whose text changed. The queue
-- (internal/dispatch/embedqueue) claims the owed rows beside the pending rows of embeddings,
-- builds each issue's text and hash as embeddings_enqueue does (issue_embedding_text,
-- issue_embedding_spec, sha256), embeds the text, and writes text, hash, vector and model to the
-- issue's embeddings row in one statement of its own, guarded by the content_hash the row held at
-- the claim. A statement after it deletes the owed row only where owed_at is the one the claim
-- read, so a version written while the text was being embedded leaves the issue owed. An issue
-- with no embeddings row gets one there. Meaning search reads the vector alone, so the row keeps
-- its old vector until the queue writes the new one, and search answers as before.
--
-- Locks. The version insert takes the issue row, then the owed row, then the issue's state row
-- (search_coverage_issues, the refresh of search_coverage_artifact_versions_rows, which fires after
-- this trigger since Postgres fires one table's row triggers in the order of their names). It
-- takes no lock on the issue's embeddings row, so it never waits on the queue's write of that row,
-- whose statement carries the HNSW inserts; it waits on the queue only for the commit of a
-- statement that holds the state row or the owed row, which none of them holds across a model
-- call or an HNSW insert. The queue's write takes the embeddings row and, through its statement
-- triggers, the state row. Its delete of the owed row, its claim and its renewal skip an owed row
-- a version insert holds, which that insert moves past the claim anyway, so no statement of the
-- queue waits on an open version insert's owed row.
--
-- The issue's class. search_coverage_issue_refresh (20261124011834) is replaced so that an issue
-- whose owed row names a text other than the one its embeddings row holds counts as the old
-- embeddings_enqueue left it: not dead, and waiting since owed_at. Its other columns are computed
-- as before: matched compares the row's embedded_hash with the hash of the issue's current text,
-- so an owed issue is not current wherever a pending one was not. An owed row changes only beside
-- a write that refreshes the issue: the version insert itself, and the queue's write of the
-- embeddings row, whose delete of the owed row follows it and leaves the class as that write left
-- it. A hand-made write of embeddings_issue_owed alone is followed by the issue's next refresh.
-- The inputs the state row records, and the recount compares, are unchanged.
--
-- No foreign key to issues, as embedding_issue_sources has none: an owed row of an issue that is
-- gone is deleted by the queue's claim, and no write here takes a lock on issues for the key.
--
-- What it costs to apply, and the census. Every statement is a catalog-only kind
-- (internal/pgmigrate/exempt.go): a create table of a new table, a create index on it, and two
-- create or replace function, which write pg_proc and run neither body. So the census admits it
-- whatever the size of the tables the bodies name, and its census answers 0. No table of the
-- release before is locked or rewritten.
--
-- During a roll and after one. The release before this one keeps serving: the trigger and the
-- refresh are the database's, so its spec writes record owed rows too, and its coverage report
-- reads the classes this refresh writes. It never reads embeddings_issue_owed, so while a process
-- of the release before runs alone a spec edit no longer refreshes the issue's embedding: the
-- issue's row keeps the text and the vector of its last embedding, the issue counts as lacking,
-- and its coverage pass at that process's start points each such row at the issue's current text
-- (repairStaleIssues), as for a text written with the trigger off. The owed rows wait, and once a
-- process of this release runs, its queue embeds every one of them, or deletes it where the row
-- already holds the issue's text. Rolling back past this migration is an image rollback alone.
create table public.embeddings_issue_owed (
  issue_key text primary key,
  owed_at timestamptz not null,
  next_attempt_at timestamptz not null default now()
);

-- The queue's claim reads the owed rows due now oldest first, and its scan loop reads the earliest
-- due time, from the first entry of this index.
create index embeddings_issue_owed_due on public.embeddings_issue_owed (next_attempt_at, issue_key);

create or replace function embeddings_enqueue_issue_spec() returns trigger language plpgsql as $$
declare
  v_key text;
begin
  select i.key into v_key
  from artifacts a join issues i on i.key = a.issue_key
  where a.id = new.artifact_id and a.is_primary
  for no key update of i;
  if found and not exists (
    select 1 from artifact_versions v
    where v.artifact_id = new.artifact_id and v.number > new.number
  ) then
    insert into embeddings_issue_owed (issue_key, owed_at, next_attempt_at)
    values (v_key, now(), now())
    on conflict (issue_key) do update
      set owed_at = greatest(excluded.owed_at, embeddings_issue_owed.owed_at + interval '1 microsecond'),
          next_attempt_at = excluded.next_attempt_at;
    perform pg_notify('dispatch_embeddings', '');
  end if;
  return new;
end;
$$;

-- search_coverage_issue_refresh as 20261124011834 wrote it, but for the owed row (o) and the hash
-- of the issue's current text, which the lateral h computes once, and only where the row holds a
-- vector or the issue is owed: the two tests that read it. owes is whether the owed row names a
-- text the embeddings row does not hold; such an issue is not dead and waits since owed_at.
create or replace function public.search_coverage_issue_refresh(p_key text) returns void
language plpgsql as $$
begin
  loop
    perform 1 from public.search_coverage_issues where key = p_key for update;
    exit when found;
    insert into public.search_coverage_issues (key, has_text, matched, model, dead, waited_since, inputs)
    values (p_key, false, false, '', false, pg_catalog.now(), '')
    on conflict (key) do nothing;
  end loop;
  perform 1 from public.issues where key = p_key;
  if not found then
    delete from public.search_coverage_issues where key = p_key;
    return;
  end if;
  update public.search_coverage_issues s
  set has_text = issue.has_text, matched = issue.matched, model = issue.model,
      dead = issue.dead, waited_since = issue.waited_since, inputs = issue.inputs
  from (
    select c.key, c.has_text, c.matched,
           case when c.matched then coalesce(c.model, '') else '' end as model,
           c.dead and not c.owes as dead,
           case when c.owes then greatest(c.owed_at, c.created_at) else c.waited_since end as waited_since,
           c.inputs
    from (
      select i.key,
             (pg_catalog.ascii(i.title) between 33 and 126
              or public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)) ~ '[^[:space:]]') as has_text,
             coalesce(e.embedding is not null and e.embedded_hash = h.hash, false) as matched,
             e.model,
             coalesce(e.dead, false) as dead,
             greatest(e.pending_since, i.created_at) as waited_since,
             o.issue_key is not null and h.hash is distinct from e.content_hash as owes,
             o.owed_at,
             i.created_at,
             public.search_coverage_issue_inputs(src.issue_source, i.created_at, e.id, e.xmin) as inputs
      from public.issues i
      left join lateral (
        select v.id, v.xmin
        from public.artifact_versions v
        where v.artifact_id = (select a.id from public.artifacts a where a.issue_key = i.key and a.is_primary)
        order by v.number desc
        limit 1
      ) spec on true
      left join public.embeddings e on e.kind = 'issue' and e.id = i.key
      left join public.embedding_issue_sources r on r.key = i.key
      left join public.embeddings_issue_owed o on o.issue_key = i.key
      cross join lateral (
        select coalesce(spec.id::text, '-') || ':' || coalesce(spec.xmin::text, '-') || ':'
          || coalesce(e.content_hash, '-') || ':' || i.title as issue_source
      ) src
      cross join lateral (
        select case
          when e.embedding is null and o.issue_key is null then null
          when r.source = src.issue_source then e.content_hash
          else pg_catalog.encode(pg_catalog.sha256(pg_catalog.convert_to(
            public.issue_embedding_text(i.title, public.issue_embedding_spec(i.key)), 'UTF8')), 'hex')
        end as hash
      ) h
      where i.key = p_key
    ) c
  ) issue
  where s.key = issue.key
    and (s.has_text, s.matched, s.model, s.dead, s.waited_since, s.inputs)
      is distinct from (issue.has_text, issue.matched, issue.model, issue.dead, issue.waited_since, issue.inputs);
end $$;
