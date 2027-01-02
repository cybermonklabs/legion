-- 20261230200017_comments_answer_target.up.sql
--
-- comments.answer_target keeps the target an answer or follow-up was written to for the message
-- read shape. It is not a mention and opens no delivery. The answer's insert writes it once;
-- message_comments_make copies messages.target for an older build's answers, including those
-- with no delivery of their own, before the message tables can be removed in a later release.
--
-- A nullable column with no default rewrites no row. ACCESS EXCLUSIVE lasts only for the catalog
-- write; a 500 ms lock timeout gives waiting readers and writers back their turn before a retry.
-- The older build names its insert columns and leaves this one null on its ordinary comments.
set local lock_timeout = '500ms';

alter table comments add column answer_target text;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (answer_target) on comments to dispatch_reader;
  end if;
end
$$;
