-- 20261229110400_row_security_issue_projects.up.sql
--
-- Adds to each other table with an issue the foreign key that holds the copied project to the issue's. NOT VALID
-- reads no stored row: the server validates the keys once it runs. Writers of these tables wait until the commit,
-- and readers do not. This takes all of its locks at once and waits for none: where a table is held, the runner
-- starts it again.
set local lock_timeout = '500ms';

lock table public.issues,
    public.check_results,
    public.handoffs,
    public.check_state_serials,
    public.check_state_sets,
    public.check_states,
    public.design_gate_changes,
    public.design_gate_publications,
    public.design_gates,
    public.issue_external_links,
    public.issue_resolved,
    public.issue_role_holders,
    public.issue_role_session_holders,
    public.related_checks,
    public.user_issue_state,
    public.write_suggestions
    in share row exclusive mode nowait;

alter table public."check_results" add constraint "check_results_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."handoffs" add constraint "handoffs_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."check_state_serials" add constraint "check_state_serials_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."check_state_sets" add constraint "check_state_sets_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."check_states" add constraint "check_states_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."design_gate_changes" add constraint "design_gate_changes_issue_row_security_fkey" foreign key ("issue", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."design_gate_publications" add constraint "design_gate_publications_issue_row_security_fkey" foreign key ("issue", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."design_gates" add constraint "design_gates_issue_row_security_fkey" foreign key ("issue", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."issue_external_links" add constraint "issue_external_links_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."issue_resolved" add constraint "issue_resolved_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."issue_role_holders" add constraint "issue_role_holders_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."issue_role_session_holders" add constraint "issue_role_session_holders_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."related_checks" add constraint "related_checks_source_issue_key_row_security_fkey" foreign key ("source_issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
alter table public."user_issue_state" add constraint "user_issue_state_issue_key_row_security_fkey" foreign key ("issue_key", "project_key") references public."issues" ("key", "project_key") not valid;
alter table public."write_suggestions" add constraint "write_suggestions_source_issue_key_row_security_fkey" foreign key ("source_issue_key", "project_key") references public."issues" ("key", "project_key") on delete cascade not valid;
