-- replaces: 20261121200500_project_private_listed.up.sql sha256:e610a346cd2578cfac81562be48005446943574f7bea36679bd68ecda7f8967f
-- replaces: 20261121200500_project_private_listed.up.sql sha256:8a3b8690d3541dac3b7c53fd126ec5eff0bb56621c9f64bafeea8e6bb61db1f3
create or replace function public.record_project_made_private() returns trigger language plpgsql as $$
begin
	insert into public.session_reached_projects (session_id, project_key)
	select distinct held.session, new.key
	from public.route_roster_session_projects listener
	cross join lateral jsonb_each(listener.projects) as held (session, projects)
	where listener.id = true and held.session <> ''
		and jsonb_typeof(held.projects) = 'array' and held.projects ? new.key
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = held.session and recorded.project_key = new.key);
	return null;
end
$$;
