-- Installed only in a replay template, after preparing the seed and stopping Dispatch.
-- The baseline records the source text before the first measured write, not what the
-- build has managed to enqueue or embed. Both builds use the same witnesses.
create table public.loadtest_replay_issue_hashes as
select key as issue_key,
       encode(sha256(convert_to(public.issue_embedding_text(title, public.issue_embedding_spec(key)), 'UTF8')), 'hex') as text_hash
from public.issues;
alter table public.loadtest_replay_issue_hashes add primary key (issue_key);

create table public.loadtest_replay_writes (
  id bigint generated always as identity primary key,
  xid xid8 not null,
  issue_key text not null,
  title text,
  version_id uuid,
  text_hash text not null
);

create function public.loadtest_replay_record_write() returns trigger language plpgsql as $$
declare
  v_key text;
  v_title text;
  v_version uuid;
begin
  if tg_table_name = 'issues' then
    v_key := new.key;
    v_title := new.title;
  else
    select i.key, i.title into v_key, v_title
    from public.artifacts a join public.issues i on i.key = a.issue_key
    where a.id = new.artifact_id and a.is_primary;
    if not found then return null; end if;
    v_version := new.id;
  end if;
  insert into public.loadtest_replay_writes (xid, issue_key, title, version_id, text_hash)
  values (pg_current_xact_id(), v_key, case when v_version is null then v_title end, v_version,
    encode(sha256(convert_to(public.issue_embedding_text(v_title, public.issue_embedding_spec(v_key)), 'UTF8')), 'hex'));
  return null;
end
$$;

create trigger loadtest_replay_write
  after insert or update of title on public.issues
  for each row execute function public.loadtest_replay_record_write();
create trigger loadtest_replay_write
  after insert on public.artifact_versions
  for each row execute function public.loadtest_replay_record_write();

create table public.loadtest_replay_stores (
  kind text not null,
  id text not null,
  embedded_hash text not null,
  xid xid8 not null
);

-- A store stamps embedded_at. Enqueues, claims and failure stamps do not; a
-- clear that does stamp it leaves no vector, so it is not a store either.
create function public.loadtest_replay_record_store() returns trigger language plpgsql as $$
begin
  insert into public.loadtest_replay_stores (kind, id, embedded_hash, xid)
  values (new.kind, new.id, new.embedded_hash, pg_current_xact_id());
  return null;
end
$$;

create trigger loadtest_replay_store
  after insert or update of embedded_at on public.embeddings
  for each row when (new.embedding is not null)
  execute function public.loadtest_replay_record_store();
