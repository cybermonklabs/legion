-- 20261202155452_document_block_spans.up.sql
-- Expand-phase schema for bounding document_block_texts by storing each block text of a version
-- either whole or as a rune span of a longer text of the same version (document_block_spans).

create table document_block_spans (
  artifact_id uuid not null references artifacts (id) on delete cascade,
  block_id text not null,
  -- Version matches document_block_texts.version and the integer writer argument.
  -- squawk-ignore prefer-bigint-over-int
  version integer not null,
  text text,
  held_in text,
  -- Character offsets use PostgreSQL substr's integer argument.
  -- squawk-ignore prefer-bigint-over-int
  start integer,
  -- Character lengths use PostgreSQL substr's integer argument.
  -- squawk-ignore prefer-bigint-over-int
  length integer,
  primary key (artifact_id, block_id, version),
  foreign key (artifact_id, held_in, version) references document_block_spans (artifact_id, block_id, version),
  check (text is null or held_in is null),
  check ((held_in is null) = (start is null) and (start is null) = (length is null)),
  check (start >= 0 and length >= 0)
);

create index document_block_spans_held_in
  on document_block_spans (artifact_id, version, held_in)
  where held_in is not null;

create view document_block_history (artifact_id, block_id, version, present, text) as
  select artifact_id, block_id, version, text is not null, text
  from document_block_texts;

create table document_block_spans_owed (
  artifact_id uuid primary key references artifacts (id) on delete cascade,
  generation bigint not null default 1,
  -- Rehold names a document version, matching document_block_spans.version.
  -- squawk-ignore prefer-bigint-over-int
  rehold integer,
  rehold_since timestamptz
);

create function write_legacy_block_texts(uuid, integer, text[], text[])
returns void language plpgsql as $$
begin
  perform set_config('dispatch.block_texts_written_with_spans', 'on', true);
  insert into document_block_texts (artifact_id, block_id, version, text)
  select $1, t.id, $2, t.text
  from unnest($3, $4) as t (id, text)
  on conflict (artifact_id, block_id, version) do update set text = excluded.text;
  update document_block_spans_owed
  set generation = generation + 1
  where artifact_id = $1;
  perform set_config('dispatch.block_texts_written_with_spans', '', true);
end;
$$;

create function owe_block_texts_copy()
returns trigger language plpgsql as $$
begin
  if current_setting('dispatch.block_texts_written_with_spans', true) is distinct from 'on' then
    insert into document_block_spans_owed (artifact_id)
    select distinct artifact_id from written
    on conflict (artifact_id) do update
      set generation = document_block_spans_owed.generation + 1;
  end if;
  return null;
end;
$$;

create trigger document_block_texts_owe_insert
  after insert on document_block_texts
  referencing new table as written
  for each statement
  execute function owe_block_texts_copy();

create trigger document_block_texts_owe_update
  after update on document_block_texts
  referencing new table as written
  for each statement
  execute function owe_block_texts_copy();
