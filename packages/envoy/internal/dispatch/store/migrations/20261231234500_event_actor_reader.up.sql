-- The actor of an event, for a row of graph_tuples that holds no writer of its own. It runs as the tables' owner,
-- because whoever sees the row gets its writer, also where the reader does not see the event. It answers for any
-- event, so the statement that calls it must have read the row with the reader's rights. It is closed to PUBLIC and
-- open to the request role alone.
--
-- The file only adds a function and changes no row. Nothing calls it before this release, and a rollback is an image
-- rollback, which leaves it unused.
create function public.dispatch_event_actor(event bigint) returns jsonb
language sql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select e.actor from public.events e where e.id = event
$$;
revoke execute on function public.dispatch_event_actor(bigint) from public;
grant execute on function public.dispatch_event_actor(bigint) to dispatch_app;
