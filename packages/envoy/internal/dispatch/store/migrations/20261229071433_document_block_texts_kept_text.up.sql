-- 20261229071433_document_block_texts_kept_text.up.sql
--
-- The two views follow a renamed column by themselves, so this file locks the table alone: a rename
-- that also waited for a view could wait for a reader that holds the view and waits for the table.
--
-- A write through document_block_text_store still assigns kept_text. Its column trigger clears
-- any old range, including when NULL records a removal. Updates of other columns preserve it.
-- The shortening writer only changes unmarked rows and fills the range in the same statement.
--
-- Name a table's columns by its alias: an unqualified text beside another relation can silently
-- select that relation's text after this rename.
-- Roll back with scripts/rollback-block-texts.sh before rolling back past the writer view.
set local lock_timeout = '500ms';
lock table public.document_block_texts in access exclusive mode nowait;

-- Commit 9fd089aa1a199853174641b161c23eeeac76327d stopped using document_block_texts.text.
-- squawk-ignore renaming-column
alter table public.document_block_texts rename column text to kept_text;
alter table public.document_block_texts
  -- squawk-ignore prefer-bigint-over-int
  add column shortened_offset integer,
  -- squawk-ignore prefer-bigint-over-int
  add column shortened_length integer,
  add column shortened_sha256 text,
  add column shortened_opening text,
  -- squawk-ignore prefer-bigint-over-int
  add column shortened_version integer,
  add constraint document_block_texts_shortening_complete check (
    num_nonnulls(shortened_offset, shortened_length, shortened_sha256, shortened_opening, shortened_version) in (0, 5)
    and (shortened_version is null or kept_text is null)) not valid;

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

revoke execute on function public.document_block_texts_clear_shortening() from public;

create trigger document_block_texts_clear_shortening
  before update of kept_text on public.document_block_texts
  for each row
  when (old.shortened_version is not null)
  execute function public.document_block_texts_clear_shortening();

comment on table public.document_block_texts is
  'kept_text omits shortened past texts. Read document_block_history for whole text, removal, SHA-256 and opening. Qualify columns by their relation alias.';

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (shortened_offset, shortened_length, shortened_sha256, shortened_opening, shortened_version)
      on public.document_block_texts to dispatch_reader;
  end if;
end $$;
