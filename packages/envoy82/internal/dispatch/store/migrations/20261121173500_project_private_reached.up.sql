-- replaces: 20261121173500_project_private_reached.up.sql sha256:7135ed83a778dcb8c29a363c4d6381bcf84912501de81b8ef2604b4edeeb8e27
-- replaces: 20261121173500_project_private_reached.up.sql sha256:e28fe7a1e217ea30153db20f462f2a8560f818f0e4aad7a32974f01db33c41c7
create function public.record_project_made_private() returns trigger language plpgsql as $$

begin
	perform count(pg_advisory_xact_lock(hashtext('dispatch-session-owner'), hashtext(lost.login)))
	from (select distinct tied.login from public.session_owners tied
		left join public.people tied_person on tied_person.email = tied.login
		where coalesce(/* project access: PersonSeesProjectSQL */ (old.owner = tied.login
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = old.key and listed.principal_kind = 'person' and listed.principal = tied.login
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = old.key and listed.principal_kind = 'group' and member.person = tied.login
			offset 0)
		or (old.visibility = 'public' and coalesce(tied_person.member_kind, 'full') = 'full')), false)
			and not coalesce(/* project access: PersonSeesProjectSQL */ (new.owner = tied.login
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = new.key and listed.principal_kind = 'person' and listed.principal = tied.login
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = new.key and listed.principal_kind = 'group' and member.person = tied.login
			offset 0)
		or (new.visibility = 'public' and coalesce(tied_person.member_kind, 'full') = 'full')), false)
		order by tied.login offset 0) as lost;
	insert into public.session_reached_projects (session_id, project_key)
	select distinct tied.session_id, new.key from public.session_owners tied
		left join public.people tied_person on tied_person.email = tied.login
		where coalesce(/* project access: PersonSeesProjectSQL */ (old.owner = tied.login
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = old.key and listed.principal_kind = 'person' and listed.principal = tied.login
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = old.key and listed.principal_kind = 'group' and member.person = tied.login
			offset 0)
		or (old.visibility = 'public' and coalesce(tied_person.member_kind, 'full') = 'full')), false)
			and not coalesce(/* project access: PersonSeesProjectSQL */ (new.owner = tied.login
		or exists (
			select 1 from public.project_access listed
			where listed.project_key = new.key and listed.principal_kind = 'person' and listed.principal = tied.login
			offset 0)
		or exists (
			select 1
			from public.project_access listed
			join public.access_group_members member on member.group_name = listed.principal
			join public.people full_member on full_member.email = member.person and full_member.member_kind = 'full'
			where listed.project_key = new.key and listed.principal_kind = 'group' and member.person = tied.login
			offset 0)
		or (new.visibility = 'public' and coalesce(tied_person.member_kind, 'full') = 'full')), false)
		and not exists (
			select 1 from public.session_reached_projects recorded
			where recorded.session_id = tied.session_id and recorded.project_key = new.key);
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

create constraint trigger projects_made_private_reached
    after update of visibility on public.projects
    deferrable initially deferred
    for each row
    when (old.visibility = 'public' and new.visibility = 'private')
    execute function public.record_project_made_private();
