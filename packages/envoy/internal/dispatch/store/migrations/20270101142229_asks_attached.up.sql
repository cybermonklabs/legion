-- What an ask attaches apart from the words of its question: a reference, and pictures. Dispatch renders them into the
-- stored question, a footer for a reference that the wording does not cite and a paragraph of the pictures that it does
-- not show, and records in these columns where it put each, so that an edit takes back what Dispatch added and none of
-- what the author wrote (asks.Open, asks.Reword):
--   attached_ref          the reference, or '' where the author attached none;
--   attached_ref_at       the byte offset of the footer that Dispatch added for attached_ref, or null where the wording
--                         cites it or there is none;
--   attached_pictures     the picture lines of the attached pictures, in order, or '{}' where the author attached none;
--   attached_pictures_at  the byte offset where the paragraph of pictures that Dispatch added begins, or null where it
--                         added none;
--   attached_question_sha256  the SHA-256, in hex, of the UTF-8 question that the record was written for.
-- All five are null for an ask that no build of this change wrote or edited, as every stored ask is: its first edit
-- infers the record from its question. They have no default, since an earlier build writes an ask without them.
--
-- An earlier build that edits an ask during a rolling release, or after a rollback, writes its question and leaves these
-- columns as they were. The trigger asks_attached_question then sets all five to null, so the ask reads as one with no
-- record: the record holds for the question it was written for, and the earlier build's question is another. It stays
-- null when a later write of that build puts the first question back, as a hash compared at the read could not tell.
-- A write of this change sets the hash of the question it writes, so the trigger keeps what it writes; a write of
-- either build that keeps the question keeps the record. A read still takes a hash that names another question as no
-- record (asks.scanKnown), as for a row written with the trigger off.
--
-- Locks: alter table takes ACCESS EXCLUSIVE on asks, and create trigger takes SHARE ROW EXCLUSIVE on it, in this
-- transaction. The trigger function reads no table and runs with the writer's rights; PUBLIC cannot execute it, so no
-- role binds it to a table of its own (20261229060000_trigger_functions_closed).
set local lock_timeout = '3s';
alter table "public"."asks"
  add column "attached_ref" text,
  add column "attached_ref_at" bigint,
  add column "attached_pictures" text[],
  add column "attached_pictures_at" bigint,
  add column "attached_question_sha256" text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("attached_ref", "attached_ref_at", "attached_pictures", "attached_pictures_at", "attached_question_sha256") on "public"."asks" to dispatch_reader;
  end if;
end
$$;

create function public.asks_attached_question() returns trigger
language plpgsql set search_path = pg_catalog, pg_temp as $$
begin
  if new.attached_question_sha256 is distinct from encode(sha256(convert_to(new.question, 'UTF8')), 'hex') then
    new.attached_ref := null;
    new.attached_ref_at := null;
    new.attached_pictures := null;
    new.attached_pictures_at := null;
    new.attached_question_sha256 := null;
  end if;
  return new;
end
$$;
revoke all on function public.asks_attached_question() from public;
create trigger asks_attached_question before insert or update of question, attached_question_sha256 on public.asks
  for each row when (new.attached_question_sha256 is not null) execute function public.asks_attached_question();
