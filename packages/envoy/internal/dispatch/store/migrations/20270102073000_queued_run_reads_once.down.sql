-- Run by hand, in one transaction, at any time: the three functions are again as 20261230193000 made them, and servers of
-- each release work with either form.
create or replace function public.going_runs_fill() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
declare
  copies record;
begin
  select * into copies from public.going_run_copies(new.id);
  new.author_login := coalesce(new.author_login, copies.author_login);
  new.created_at := coalesce(new.created_at, copies.created_at);
  new.conversation_id := coalesce(new.conversation_id, copies.conversation_id);
  return new;
end
$$;
create or replace function public.going_runs_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  perform public.going_run_guard(new.id);
  return null;
end
$$;
create or replace function public.graph_tuples_interaction_guard() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
  if tg_op <> 'INSERT' then
    if old.from_kind = 'interaction' then
      perform public.interaction_guard(old.from_id);
    end if;
  end if;
  if tg_op <> 'DELETE' then
    if new.from_kind = 'interaction' then
      perform public.interaction_guard(new.from_id);
    end if;
  end if;
  return null;
end
$$;
delete from public.schema_migrations where version = 20270102073000;
