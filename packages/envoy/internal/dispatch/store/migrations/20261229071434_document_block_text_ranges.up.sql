-- 20261229071434_document_block_text_ranges.up.sql
--
-- Both views must be locked before their table changes. Otherwise a reader can hold the history
-- view while waiting on the table, and the migration can wait on that reader to replace the view.
-- NOWAIT and the runner's retries release every lock between attempts.
--
-- A write through document_block_text_store still assigns kept_text. Its column trigger clears
-- any old range, including when NULL records a removal. Updates of other columns preserve it.
-- The shortening writer only changes unmarked rows and fills the range in the same statement.
--
-- A shortened text whose version is missing or whose digest differs raises an error. Returning
-- NULL would make a reader report that the block was removed.
--
-- Name a table's columns by its alias: an unqualified text beside another relation can silently
-- select that relation's text after this rename.
-- Roll back with scripts/rollback-block-texts.sh before rolling back past the writer view.
lock table public.document_block_history, public.document_block_text_store
  in access exclusive mode nowait;

-- Commit 9fd089aa1a199853174641b161c23eeeac76327d stopped using document_block_texts.text.
-- squawk-ignore renaming-column
alter table public.document_block_texts rename column text to kept_text;
alter table public.document_block_texts
  add column shortened_offset integer,
  add column shortened_length integer,
  add column shortened_sha256 text,
  add column shortened_opening text,
  add column shortened_version integer;

create function public.document_block_history_text(
  p_artifact uuid, p_version integer, p_offset integer, p_length integer, p_sha256 text)
returns text language plpgsql stable parallel safe as $$
declare
  markdown bytea;
  cut bytea;
begin
  if p_artifact is null or p_version is null or p_offset is null or p_offset < 1
    or p_length is null or p_length < 0 or p_sha256 is null then
    raise exception 'invalid shortened block text range for artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  markdown := convert_to(public.artifact_version_text(p_artifact, p_version), 'UTF8');
  if markdown is null then
    raise exception 'missing version for shortened block text of artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  cut := substring(markdown from p_offset for p_length);
  if octet_length(cut) <> p_length or encode(sha256(cut), 'hex') <> p_sha256 then
    raise exception 'shortened block text SHA-256 mismatch for artifact % version %', p_artifact, p_version
      using errcode = 'XX001';
  end if;
  return convert_from(cut, 'UTF8');
end $$;

create function public.document_block_texts_clear_shortening()
returns trigger language plpgsql as $$
begin
  new.shortened_offset := null;
  new.shortened_length := null;
  new.shortened_sha256 := null;
  new.shortened_opening := null;
  new.shortened_version := null;
  return new;
end $$;

create trigger document_block_texts_clear_shortening
  before update of kept_text on public.document_block_texts
  for each row
  when (old.shortened_offset is not null or old.shortened_length is not null
    or old.shortened_sha256 is not null or old.shortened_opening is not null
    or old.shortened_version is not null)
  execute function public.document_block_texts_clear_shortening();

create or replace view public.document_block_history
  (artifact_id, block_id, version, present, text, text_sha256, opening)
  with (security_invoker = on) as
  select b.artifact_id, b.block_id, b.version,
         b.kept_text is not null or b.shortened_offset is not null or b.shortened_length is not null
           or b.shortened_sha256 is not null or b.shortened_opening is not null or b.shortened_version is not null,
         case when b.shortened_offset is not null or b.shortened_length is not null
           or b.shortened_sha256 is not null or b.shortened_opening is not null or b.shortened_version is not null
           then public.document_block_history_text(b.artifact_id, b.shortened_version,
             b.shortened_offset, b.shortened_length, b.shortened_sha256)
           else b.kept_text end,
         case when b.shortened_version is not null then b.shortened_sha256
           else encode(sha256(convert_to(b.kept_text, 'UTF8')), 'hex') end,
         case when b.shortened_version is not null then b.shortened_opening else left(b.kept_text, 300) end
  from public.document_block_texts b;

create table public.document_block_text_compaction (
  singleton boolean primary key default true check (singleton),
  paused boolean not null default true,
  changed_since timestamptz,
  changed_due_at timestamptz,
  changed_began timestamptz,
  changed_artifact uuid,
  whole_due_at timestamptz,
  whole_artifact uuid,
  whole_block text,
  whole_version integer,
  constraint document_block_text_compaction_changed_place
    check (num_nulls(changed_began, changed_artifact) in (0, 2)),
  constraint document_block_text_compaction_whole_place
    check (num_nulls(whole_artifact, whole_block, whole_version) in (0, 3))
);
insert into public.document_block_text_compaction (singleton, paused) values (true, true);

comment on table public.document_block_texts is
  'kept_text omits shortened past texts. Read document_block_history for whole text, removal, SHA-256 and opening. Qualify columns by their relation alias.';
comment on view public.document_block_text_store is
  'Write block texts through kept_text. kept_text omits shortened past texts. Read document_block_history for whole text and removals. Qualify columns by their relation alias.';
comment on table public.document_block_text_compaction is
  'The server migration role owns this table and may update paused. dispatch_reader can only read it. Start: UPDATE public.document_block_text_compaction SET paused = false WHERE singleton. Stop: UPDATE public.document_block_text_compaction SET paused = true WHERE singleton. The update waits for a running batch, at most about six seconds. The server keeps the other columns. changed_due_at and whole_due_at: when the next pass over the changed documents and over the whole table starts. changed_since: that pass reads each document with a version created after this time less 12 hours, or with a block text written after this time less one hour. changed_began and changed_artifact: when the unfinished pass over the changed documents began, and the last document that it finished. whole_artifact, whole_block and whole_version: the last row that the unfinished pass over the whole table judged.';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (shortened_offset, shortened_length, shortened_sha256, shortened_opening, shortened_version)
      on public.document_block_texts to dispatch_reader;
    grant select (singleton, paused, changed_since, changed_due_at, changed_began, changed_artifact, whole_due_at, whole_artifact, whole_block, whole_version)
      on public.document_block_text_compaction to dispatch_reader;
  end if;
end $$;
