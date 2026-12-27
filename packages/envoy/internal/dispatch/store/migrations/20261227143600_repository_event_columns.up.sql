-- An event that copies a row about a GitHub repository stores the source rule of that row, and every other event holds
-- null in both columns. They have no default: the statement rewrites no event, and an earlier build writes without them.
set local lock_timeout = '500ms';
lock table only public.events in access exclusive mode nowait;
alter table public.events add column "source_rule_required" boolean, add column "words_unread" boolean;
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("source_rule_required", "words_unread") on public.events to dispatch_reader;
  end if;
end
$$;
