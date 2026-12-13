-- Keep the fast-path write policy: this additional permission is for SELECT alone.
create policy viewer_project on public.priority_members for select to public
    using ((select dispatch_viewer_open())
        and cardinality(priority_members.rule_projects) > 0
        and (select dispatch_viewer_project_keys()) @> priority_members.rule_projects);
