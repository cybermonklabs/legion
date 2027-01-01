-- A release before legion-envoy-v98.1.0 reads this table for every agent that it shows. Before such a release serves, run this
-- file, then the down file of 20270101195000, then that of 20270101080200.
--
-- The table gets the projects that the stored answer of the listener names now. Requests have no right on it, as
-- 20270101080000 leaves it.
--
-- A write of route_roster queues behind the lock that the foreign key waits for, so the wait ends after 500 ms. Run the file
-- again when it does.
set local lock_timeout = '500ms';

create table public.route_roster_session_projects (
    id boolean primary key default true check (id) references public.route_roster (id) on delete cascade,
    projects jsonb not null
);

insert into public.route_roster_session_projects (id, projects)
select roster.id, coalesce((
    select jsonb_object_agg(listed->>'session_id', listed->'projects')
    from jsonb_array_elements(roster.sessions) listed
    where listed->>'session_id' is not null and jsonb_typeof(listed->'projects') = 'array'
), '{}'::jsonb)
from public.route_roster roster;

grant select (id, projects) on public.route_roster_session_projects to dispatch_reader;
alter table only public.route_roster_session_projects enable row level security;
create policy dispatch_row_security on public.route_roster_session_projects to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.route_roster_session_projects
    using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke select, insert, update, delete on public.route_roster_session_projects from dispatch_app;

delete from public.schema_migrations where version = 20270101195001;
