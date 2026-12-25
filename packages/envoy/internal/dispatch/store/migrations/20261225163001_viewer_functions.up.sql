-- 20261225163001_viewer_functions.up.sql: the functions through which a row-security policy or a
-- trigger reads the viewer of the request whose transaction it runs in.
--
-- The request pool sets one setting for each of them at the start of every transaction it runs as
-- dispatch_app (store.WithViewer), local to that transaction. Each function fails closed: where its
-- setting is unset or empty, as on a connection whose earlier transaction set it, it answers no
-- project, false or null, and never raises.
--
-- - dispatch_viewer_projects: the projects the viewer sees.
-- - dispatch_viewer_open: whether the viewer is a full member, who reads a row of no project.
-- - dispatch_viewer_person and dispatch_viewer_session: the person and the session of its credential.
-- - dispatch_viewer_project: the one project its credential is held to, which a row that no parent
--   places takes.
-- - dispatch_viewer_parties: the parties of a row that the viewer is, which are persons alone. A
--   session's name makes nobody a party.
-- - dispatch_request_role: whether the statement runs as the request role, which every role's
--   permissive policy has to leave out. A SECURITY DEFINER function runs as its owner while the
--   role setting still names the request role that called it, so both count.
--
-- A policy calls each as (select dispatch_viewer_projects()), so Postgres runs it once for a
-- statement and not once for a row. They run as their caller, and PUBLIC keeps EXECUTE, since
-- Postgres checks a policy's functions against the role that queries.
--
-- This makes functions alone, which nothing calls yet: it locks no table and reads no row. The
-- release before this one does not name them, and an image rollback needs no change here.
create function public.dispatch_viewer_projects() returns text[]
language sql stable parallel safe
as $$
  select coalesce(string_to_array(nullif(current_setting('dispatch.viewer_sees', true), ''), ','), '{}'::text[])
$$;

create function public.dispatch_viewer_open() returns boolean
language sql stable parallel safe
as $$
  select coalesce(current_setting('dispatch.viewer_open', true) = 'true', false)
$$;

create function public.dispatch_viewer_person() returns text
language sql stable parallel safe
as $$
  select nullif(current_setting('dispatch.viewer_person', true), '')
$$;

create function public.dispatch_viewer_session() returns text
language sql stable parallel safe
as $$
  select nullif(current_setting('dispatch.viewer_session', true), '')
$$;

create function public.dispatch_viewer_project() returns text
language sql stable parallel safe
as $$
  select nullif(current_setting('dispatch.viewer_project', true), '')
$$;

create function public.dispatch_viewer_parties() returns text[]
language sql stable parallel safe
as $$
  select array_remove(array['person:' || public.dispatch_viewer_person()], null)
$$;

create function public.dispatch_request_role() returns boolean
language sql stable parallel safe
as $$
  select current_user = 'dispatch_app' or coalesce(current_setting('role', true) = 'dispatch_app', false)
$$;
