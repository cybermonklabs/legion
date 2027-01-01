-- 20270101224121_request_keys_answer_form.up.sql
--
-- The form of the answer that a write under an Idempotency-Key gives, as the row that runs the
-- write states it (AnswerForm). The claim of the key writes it, so an answer that is built again
-- has it too. A repeat is answered by a row of the same address and the same form. The empty word is
-- the form of each row that states none.
--
-- Additive: the release before names its columns of request_keys, and a row that it inserts has the
-- empty form. A constant default is a catalog change that rewrites no row, and each stored row reads
-- as the empty form.
--
-- Locks: ACCESS EXCLUSIVE on request_keys for the catalog write. Each keyed write waits behind it, so
-- its wait for the lock ends after half a second, and the runner tries again.
set local lock_timeout = '500ms';
alter table public.request_keys add column answer_form text not null default '';
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (answer_form) on public.request_keys to dispatch_reader;
  end if;
end
$$;
