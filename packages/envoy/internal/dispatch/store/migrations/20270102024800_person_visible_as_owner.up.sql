-- 20270102024800_person_visible_as_owner.up.sql: whether a reader sees another person, asked as the tables' owner.
--
-- A reader who is neither open nor that person sees a person who sees at least one project that the reader sees too. For a
-- public project that depends on the other person's kind of membership. The link clauses of a list ask it inside their one
-- statement, where the role cannot change. So the function runs as the owner and gives back one boolean, and never the kind.
--
-- For a request the reader's projects come from the viewer settings of its transaction, and the argument counts for nothing.
-- For any other login the argument names them.
--
-- The rule in its body is the text that accessrule.PersonSeesProjectSQLIn writes, and
-- access.TestThePersonVisibleFunctionStoresTheRuleOfAProject compares the two.
--
-- This makes one function. It neither reads nor locks any table.
create function public.dispatch_person_visible(person text, viewer jsonb) returns boolean
language sql stable security definer parallel safe cost 0.0001 set search_path = pg_catalog, public, pg_temp
begin atomic
    select exists (
        select from unnest(case when public.dispatch_request_role() then public.dispatch_viewer_projects()
            else array(select jsonb_array_elements_text($2->'sees')) end) sees (key)
        join public.projects seen on seen.key = sees.key
        where (seen.owner = $1
            or exists (
                select 1 from public.project_access listed
                where listed.project_key = seen.key and listed.principal_kind = 'person' and listed.principal = $1
                offset 0)
            or exists (
                select 1
                from public.project_access listed
                join public.access_group_members member on member.group_name = listed.principal
                where listed.project_key = seen.key and listed.principal_kind = 'group' and member.person = $1
                offset 0)
            or (seen.visibility = 'public' and (select kind.member_kind from public.people kind where kind.email = $1) = 'full'))
        offset 0);
end;
revoke all on function public.dispatch_person_visible(text, jsonb) from public;
grant execute on function public.dispatch_person_visible(text, jsonb) to dispatch_app;
