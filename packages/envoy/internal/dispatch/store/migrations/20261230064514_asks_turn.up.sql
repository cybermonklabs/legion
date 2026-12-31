-- asks.turn is whose turn an ask opens on, before any reply in its thread decides it: 'agent' for a
-- question a person writes under a node of its issue's conversation tree and asks of nobody, which
-- waits on agents; null for every other ask, which waits on a person until a reply decides its
-- turn, as every stored ask did before this column. askrows.WhoseTurn reads it. The column has no
-- default, since an earlier build writes without it, and every stored row holds null, so the check
-- is added not valid and reads no stored row.
set local lock_timeout = '3s';
alter table "public"."asks" add column "turn" text, add constraint "asks_turn_agent" check ("turn" = 'agent') not valid;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select ("turn") on "public"."asks" to dispatch_reader;
  end if;
end
$$;
