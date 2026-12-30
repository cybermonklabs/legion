-- Commit-time trigger for loadgen's delivery-from-commit latency (loadtest/delivery.go).
--
-- events rows are updated by the outbox after insert (published_at), so an events row's xmin is
-- not the transaction that inserted it. This trigger copies each new event that carries a load
-- marker (the first lgm[0-9]+x in its payload) into public.loadtest_event_commits inside the
-- inserting transaction, so pg_xact_commit_timestamp(xmin) of that row is the event's commit time
-- (track_commit_timestamp = on). It runs inside the transaction, and the commit-order lock, that
-- it measures: one small insert, no round trip. Events without a marker (the seed's, Dispatch's
-- own) insert nothing, and so does an issue.updated or issue.closed whose changed names no title: its
-- payload holds the issue's title, and with it the marker of the write that set that title. A board
-- move to the place that the issue already has names no field at all.
--
-- A handoff.recorded carries the handoff's id, not its body, so its marker is the first in the body
-- of the handoffs row that id names, which the server inserts in the same transaction before it
-- appends the event (internal/dispatch/api/handoffs.go, recordHandoff). The id is compared as text,
-- so a handoff_id that is not a uuid cannot make a cast raise inside the server's own write, and the
-- issue_key match lets that read take the handoffs unique index instead of scanning every handoff.
--
-- A marker is lgm<nonce><counter>x (loadtest/marker.go): the run's 9-digit nonce, then the write's
-- counter in the run. The pattern extracts the whole marker, nonce included, so each run reads
-- back only its own rows, also from a database that earlier runs wrote to without a reset.
--
-- events: id bigserial, issue_key text, type text, payload jsonb
-- (internal/dispatch/store/migrations/0001_init.up.sql); handoffs: id uuid, issue_key text, body
-- text, unique (issue_key, phase, version) (20261101144901_handoffs.up.sql).
-- loadgen seed-finish installs it after the seed's outbox has drained; loadgen trigger-sql prints it.
--
-- Every object below is in public, the schema Dispatch's own tables are in, and this file creates
-- no schema. A schema named as the database's login is - the deployment's login is loadtest -
-- stands in front of public in the default search_path ("$user", public), so creating one would
-- shadow public for every unqualified statement the server itself runs afterwards, Dispatch's own
-- create table if not exists among them.

create table if not exists public.loadtest_event_commits (
  event_id bigint primary key,
  type text not null,
  marker text not null
);

create or replace function public.loadtest_record_event_commit() returns trigger
language plpgsql as $$
declare
  found_marker text;
begin
  if new.type in ('issue.updated', 'issue.closed') and not new.payload->'changed' ? 'title' then
    return null;
  end if;
  found_marker := substring(new.payload::text from 'lgm[0-9]+x');
  if found_marker is null and new.type = 'handoff.recorded' then
    select substring(h.body from 'lgm[0-9]+x') into found_marker
    from public.handoffs h
    where h.issue_key = new.issue_key and h.id::text = new.payload->>'handoff_id';
  end if;
  if found_marker is not null then
    insert into public.loadtest_event_commits (event_id, type, marker) values (new.id, new.type, found_marker);
  end if;
  return null;
end
$$;

drop trigger if exists loadtest_event_commits on public.events;

create trigger loadtest_event_commits
  after insert on public.events
  for each row execute function public.loadtest_record_event_commit();

create or replace function public.loadtest_record_result_commit() returns trigger
language plpgsql as $$
declare
  found_marker text;
begin
  select coalesce(substring(r.observed from 'lgm[0-9]+x'), substring(r.negative_control from 'lgm[0-9]+x')) into found_marker
  from public.check_results r
  where r.id::text = new.payload->>'result_id';
  if found_marker is not null then
    insert into public.loadtest_event_commits (event_id, type, marker) values (new.id, new.type, found_marker)
      on conflict (event_id) do update set type = excluded.type, marker = excluded.marker;
  end if;
  return null;
end
$$;

drop trigger if exists loadtest_result_commits on public.events;

create constraint trigger loadtest_result_commits
  after insert on public.events
  deferrable initially deferred
  for each row when (new.type = 'result.recorded')
  execute function public.loadtest_record_result_commit();

-- Commit time of each doc_updates row that holds a browser editor's durable-latency marker
-- (lge<n>x, loadtest/editors.go), for the editors' durable probe. Dispatch rewrites a doc_updates
-- row in place when a guarded landing moves parked bytes out of it (docs.landedGuardRewrites) or
-- a refusal cuts a client's bytes out of it (docs.PgVersioned.RefuseGuarded), and the rewrite
-- gives the row a new xmin: pg_xact_commit_timestamp of the row itself is then the rewrite's commit,
-- not the store's. So this trigger copies each such row's artifact and version into
-- public.loadtest_doc_update_commits inside the inserting transaction, and nothing updates that copy
-- but a later insert of the same artifact and version, which is a new row: the copy's xmin is the
-- transaction that stored the doc_updates row. The WHEN clause keeps every other insert to one
-- byte search for "lge" (a false match only adds a row nobody reads).

create table if not exists public.loadtest_doc_update_commits (
  artifact_id uuid not null,
  version bigint not null,
  primary key (artifact_id, version)
);

create or replace function public.loadtest_record_doc_update_commit() returns trigger
language plpgsql as $$
begin
  insert into public.loadtest_doc_update_commits (artifact_id, version) values (new.artifact_id, new.version)
    on conflict (artifact_id, version) do update set version = excluded.version;
  return null;
end
$$;

drop trigger if exists loadtest_doc_update_commits on public.doc_updates;

create trigger loadtest_doc_update_commits
  after insert on public.doc_updates
  for each row when (position('\x6c6765'::bytea in new.update) > 0)
  execute function public.loadtest_record_doc_update_commit();
