-- 20261229010500_document_block_text_store.up.sql — the name and the column that every write of a
-- block's text uses.
--
-- Why it exists. A later release drops this view and, in the same transaction, gives the table
-- document_block_texts its name and the column text the name kept_text. A server of this release
-- already writes by these names, so its saves go on before, during and after that migration.
--
-- PostgreSQL writes through a view that takes its columns unchanged from one table, on conflict
-- included. A computed column, a join or a grouping here would end that.
--
-- security_invoker: a write through the view needs the caller's own right to the table, and a row
-- policy on the table judges the caller. Without it both would be judged as the view's owner.
--
-- dispatch_reader, the operators' read role, reads a column only once a migration grants it, so this
-- one grants the view's columns where the database holds the role.
--
-- What it locks. create view takes ACCESS SHARE on document_block_texts, which a write of a block
-- text does not wait for. A server of the release before never names the view, so a rollback leaves
-- it in place.
create view public.document_block_text_store (artifact_id, block_id, version, kept_text)
  with (security_invoker = on) as
  select artifact_id, block_id, version, text
  from public.document_block_texts;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (artifact_id, block_id, version, kept_text)
      on public.document_block_text_store to dispatch_reader;
  end if;
end
$$;
