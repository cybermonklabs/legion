-- 20270101170858_merge_bot_landing_stacks.up.sql
--
-- One row for each chain of pull requests made by hand that a landing of the merge bot made a GitHub
-- stack of, right before its merge. A person can take such a stack apart while the landing runs. The
-- landing then makes no stack of that chain again, also after a restart, and stops: it reads here the
-- chains that it made a stack of from the same bottom layer at the same head. A later landing does
-- not read these rows.
--
--   repo, staging  the landing: the test commit whose members it merges (merge_bot_stagings). The
--                  rows go with that test commit.
--   chain          the layers of the chain, bottom first, each at the head that the landing stacked:
--                  [{"number": <pull request>, "head": "<commit>"}, ...].
--   chain_sha256   the SHA-256 of the text of chain as jsonb, which keys the row with the landing,
--                  because the chain of a tall stack is longer than an index row may be. A second
--                  record of a chain adds no row.
--   stacked_at     when the landing recorded the stack.
--
-- Only the merge bot reads and writes the table, as the server's own login. No request does, so its
-- policies close it to requests. The read role (dispatch_reader) reads the columns, which hold no
-- credential.
--
-- This makes a new table. It reads and changes no stored row, and the release before names it
-- nowhere, so that release serves beside this one while the release rolls, and a rollback is an image
-- rollback.
set local lock_timeout = '500ms';

create table public.merge_bot_landing_stacks (
  repo text not null,
  staging uuid not null,
  chain_sha256 bytea not null,
  chain jsonb not null check (jsonb_typeof(chain) = 'array'),
  stacked_at timestamptz not null default clock_timestamp(),
  primary key (repo, staging, chain_sha256),
  foreign key (repo, staging) references public.merge_bot_stagings (repo, id) on delete cascade
);

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, staging, chain_sha256, chain, stacked_at) on public.merge_bot_landing_stacks to dispatch_reader;
  end if;
end
$$;

revoke all on public.merge_bot_landing_stacks from public, dispatch_app;
alter table public.merge_bot_landing_stacks enable row level security;
create policy dispatch_row_security on public.merge_bot_landing_stacks to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.merge_bot_landing_stacks using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
