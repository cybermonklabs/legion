-- Run by hand, in one transaction, at any time: the function is again as 20261230193000 made it, and servers of each
-- release work with either form.
create or replace function public.going_requests_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_request_guard(new.id);
  return null;
end
$$;
delete from public.schema_migrations where version = 20270102073100;
