-- Missing transaction-local viewer settings admit no project or unscoped row.
create function public.dispatch_viewer_projects() returns text[]
language sql stable parallel safe
as $$
  select coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[])
$$;

create function public.dispatch_viewer_open() returns boolean
language sql stable parallel safe
as $$ select coalesce(current_setting('dispatch.viewer_open', true) = 'true', false) $$;

create function public.dispatch_viewer_person() returns text
language sql stable parallel safe
as $$ select nullif(current_setting('dispatch.viewer_person', true), '') $$;

create function public.dispatch_viewer_session() returns text
language sql stable parallel safe
as $$ select nullif(current_setting('dispatch.viewer_session', true), '') $$;

create function public.dispatch_viewer_project() returns text
language sql stable parallel safe
as $$ select nullif(current_setting('dispatch.viewer_project', true), '') $$;

create function public.dispatch_viewer_parties() returns text[]
language sql stable parallel safe
as $$ select array_remove(array['person:' || public.dispatch_viewer_person()], null) $$;

create function public.dispatch_request_role() returns boolean
language sql stable parallel safe
as $$ select current_user = 'dispatch_app' or current_setting('role', true) = 'dispatch_app' $$;
