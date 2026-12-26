-- Completion reads disclose only each fill's boolean; request policies still hide its progress row.
create function public.dispatch_priority_members_filled() returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select done from public.priority_members_fill
$$;
revoke all on function public.dispatch_priority_members_filled() from public, dispatch_row_limited;
grant execute on function public.dispatch_priority_members_filled() to dispatch_app;

create function public.dispatch_priority_members_fields_filled() returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select done from public.priority_members_fields_fill
$$;
revoke all on function public.dispatch_priority_members_fields_filled() from public, dispatch_row_limited;
grant execute on function public.dispatch_priority_members_fields_filled() to dispatch_app;

create function public.dispatch_priority_members_order_filled() returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select done from public.priority_members_order_fill
$$;
revoke all on function public.dispatch_priority_members_order_filled() from public, dispatch_row_limited;
grant execute on function public.dispatch_priority_members_order_filled() to dispatch_app;

create function public.dispatch_issue_resolved_filled() returns boolean
language sql stable security definer
set search_path = pg_catalog, public, pg_temp
as $$
  select done from public.issue_resolved_fill
$$;
revoke all on function public.dispatch_issue_resolved_filled() from public, dispatch_row_limited;
grant execute on function public.dispatch_issue_resolved_filled() to dispatch_app;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    revoke all on function public.dispatch_priority_members_filled(),
      public.dispatch_priority_members_fields_filled(),
      public.dispatch_priority_members_order_filled(),
      public.dispatch_issue_resolved_filled() from dispatch_reader;
  end if;
end
$$;
