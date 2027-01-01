-- 20270101161734_merge_bot_stack_conversions.up.sql
--
-- One row for each chain of pull requests made by hand that the merge bot made a GitHub stack of, in
-- land mode, before any test group held the chain. A person can take such a stack apart again. The bot
-- then makes no stack of that chain until one of its heads changes, also after a restart, so it reads
-- here whether it made a stack of exactly this chain before.
--
--   repo          the repository, in lower case.
--   chain         the layers of the chain, bottom first, each at the head that the bot stacked:
--                 [{"number": <pull request>, "head": "<commit>"}, ...]. Another head, another order,
--                 or a layer more or less is another chain.
--   chain_sha256  the SHA-256 of the text of chain as jsonb, which keys the row with repo, because the
--                 chain of a tall stack is longer than an index row may be. A second record of a chain
--                 adds no row. A read compares chain too.
--   stacked_at    when the bot recorded the stack.
--
-- Only the merge bot reads and writes the table, as the server's own login. No request does, so its
-- policies close it to requests. The read role (dispatch_reader) reads the columns, which hold no
-- credential.
--
-- This makes a new table. It reads and changes no stored row, and the release before names it
-- nowhere, so that release serves beside this one while the release rolls, and a rollback is an image
-- rollback.
set local lock_timeout = '500ms';

create table public.merge_bot_stack_conversions (
  repo text not null check (repo = lower(repo)),
  chain_sha256 bytea not null,
  chain jsonb not null check (jsonb_typeof(chain) = 'array'),
  stacked_at timestamptz not null default clock_timestamp(),
  primary key (repo, chain_sha256)
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, chain_sha256, chain, stacked_at) on public.merge_bot_stack_conversions to dispatch_reader;
  end if;
end
$$;

revoke all on public.merge_bot_stack_conversions from public, dispatch_app;
alter table public.merge_bot_stack_conversions enable row level security;
create policy dispatch_row_security on public.merge_bot_stack_conversions to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.merge_bot_stack_conversions using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
