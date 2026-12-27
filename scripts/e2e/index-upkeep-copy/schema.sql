-- `embeddings` as cybermonklabs/legion main's migrations left it on 2026-12-16 (0072_embeddings_core, 0118,
-- 20261102233625, 20261109120000, 20261110064913), columns in migration order. Indexes are in
-- indexes_btree.sql and indexes_hnsw.sql so the load runs before them. main's meaning_vectors triggers
-- (20261212052521) are left out: production's release of 2026-12-16 did not hold them.
create extension if not exists vector;
create extension if not exists pageinspect;
create extension if not exists pgstattuple;

create table embeddings (
  kind text not null,
  id text not null,
  text_snapshot text not null,
  content_hash text not null,
  embedded_hash text,
  model text,
  embedding vector(1536),
  attempt_count integer not null default 0,
  confirmed_failures integer not null default 0,
  next_attempt_at timestamptz not null default now(),
  dead boolean not null default false,
  embedded_at timestamptz,
  created_at timestamptz not null default now(),
  pending_since timestamptz not null default now(),
  dead_model text,
  covers text[],
  project_key text
);
alter table embeddings add constraint embeddings_kind_check check (
  kind in ('issue', 'document', 'comment', 'ask', 'message',
           'document_block', 'comment_block', 'message_block', 'ask_part')
) not valid;

create function embeddings_owner_project_key(p_kind text, p_id text) returns text
language plpgsql stable as $$
begin
  -- production's body reads issues, artifacts, comments, messages and asks; every insert of this copy
  -- names project_key, so the trigger below never calls it (as production's enqueue functions name it).
  raise exception 'embeddings_owner_project_key is not used on the copy';
end;
$$;

create function embeddings_label_project_key() returns trigger language plpgsql as $$
begin
  if new.project_key is null then
    new.project_key := embeddings_owner_project_key(new.kind, new.id);
  end if;
  return new;
end;
$$;

create trigger embeddings_project_key_label before insert on embeddings
  for each row execute function embeddings_label_project_key();
