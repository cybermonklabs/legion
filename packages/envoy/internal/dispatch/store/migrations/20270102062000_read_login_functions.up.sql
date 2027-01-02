-- The read login's row rules are on while the row security switch is on, a person is limited, or a project is private or
-- being made private: dispatch_read_rules_on(). Some tables hold no row that belongs to a person or a session. The read
-- login loses those only while a project is private or being made private: dispatch_read_closed_on().
--
-- An error inside either function counts as yes, and so does an answer that is unknown. Each tells the login nothing but
-- that one word. The dump runs them too, since PostgreSQL asks for the right when a statement starts.
create function public.dispatch_read_rules_on() returns boolean
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return coalesce(public.dispatch_privacy_active() or public.dispatch_may_hide(), true);
exception when others then
  return true;
end
$$;

create function public.dispatch_read_closed_on() returns boolean
language plpgsql stable parallel safe security definer
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return coalesce(public.dispatch_privacy_active(), true);
exception when others then
  return true;
end
$$;

revoke all on function public.dispatch_read_rules_on(), public.dispatch_read_closed_on() from public;

do $$
begin
  if to_regrole('dispatch_reader') is not null then
    grant execute on function public.dispatch_read_rules_on(), public.dispatch_read_closed_on() to dispatch_reader;
  end if;
  if to_regrole('dispatch_dump_reader') is not null then
    grant execute on function public.dispatch_read_rules_on(), public.dispatch_read_closed_on() to dispatch_dump_reader;
  end if;
end
$$;

-- Each function below runs with the rights of its caller, so it tells no more than the caller can read by itself.
create function public.dispatch_reads_every_row() returns boolean
language plpgsql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return coalesce(pg_has_role(current_user, to_regrole('dispatch_dump_reader')::oid, 'USAGE'), false)
    or not public.dispatch_read_rules_on();
end
$$;

-- The rule of a table of which the read login reads every row or none. It refuses, because a count of 0 would say that the
-- table is empty.
create function public.dispatch_reads_table(relation text, closed_while_private_alone boolean) returns boolean
language plpgsql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
declare
  rule constant text := case when closed_while_private_alone then 'dispatch_read_closed_on' else 'dispatch_read_rules_on' end;
  closed constant boolean := case when closed_while_private_alone then public.dispatch_read_closed_on() else public.dispatch_read_rules_on() end;
begin
  if not closed or coalesce(pg_has_role(current_user, to_regrole('dispatch_dump_reader')::oid, 'USAGE'), false) then
    return true;
  end if;
  raise exception 'the read login may not read % now: %() says that the rules are on (packages/envoy/internal/dispatch/store/README.md, "What the read login reads")', relation, rule
    using errcode = 'insufficient_privilege';
end
$$;

-- These two repeat an answer while PostgreSQL plans a statement, and only for that they are declared immutable. A policy
-- that asks one of them has to ask the stable function beside it when the statement runs, because a plan can be older than
-- the rules. Any change of either function, as alter function public.dispatch_read_rules_planned() cost 100, makes every
-- session plan anew the statements that ask it.
create function public.dispatch_read_rules_planned() returns boolean
language plpgsql immutable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return public.dispatch_read_rules_on();
end
$$;

create function public.dispatch_reads_table_planned(relation text, closed_while_private_alone boolean) returns boolean
language plpgsql immutable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
begin
  return public.dispatch_reads_table(relation, closed_while_private_alone);
end
$$;

-- What the rule of a table that is judged by its keys asks about a row.
create function public.dispatch_read_public_projects() returns text[]
language sql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
  select array(select key from public.projects where visibility = 'public')
$$;

-- The id of a project's daemon names the project. An agent of which nothing is known is in no public project.
create function public.dispatch_read_public_agent(agent text) returns boolean
language sql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
  select coalesce(substring(agent from '^legion-daemon:(.*)$') = any(public.dispatch_read_public_projects()),
    exists (select from public.agent_sessions known where known.id = agent and known.project_key = any(public.dispatch_read_public_projects())))
$$;

create function public.dispatch_read_post_shown(kind text, post uuid) returns boolean
language sql stable parallel safe
set search_path = pg_catalog, public, pg_temp
as $$
  select case kind when 'comment' then exists (select from public.comments where id = post)
    when 'message' then exists (select from public.messages where id = post) else false end
$$;
