-- What an ask attaches apart from the words of its question: a reference, and pictures. Dispatch renders them into the
-- stored question, a footer for a reference that the wording does not cite and a paragraph of the pictures that it does
-- not show, and records in these columns where it put each, so that an edit takes back what Dispatch added and none of
-- what the author wrote (asks.Open, asks.Reword):
--   attached_ref          the reference, or '' where the author attached none;
--   attached_ref_at       the byte offset of the footer that Dispatch added for attached_ref, or null where the wording
--                         cites it or there is none;
--   attached_pictures     the picture lines of the attached pictures, in order, or '{}' where the author attached none;
--   attached_pictures_at  the byte offset where the paragraph of pictures that Dispatch added begins, or null where it
--                         added none.
-- All four are null for an ask that no build of this change wrote or edited, as every stored ask is: its first edit
-- infers them from its question. They have no default, since an earlier build writes an ask without them.
set local lock_timeout = '3s';
alter table "public"."asks"
  add column "attached_ref" text,
  add column "attached_ref_at" bigint,
  add column "attached_pictures" text[],
  add column "attached_pictures_at" bigint;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("attached_ref", "attached_ref_at", "attached_pictures", "attached_pictures_at") on "public"."asks" to dispatch_reader;
  end if;
end
$$;
