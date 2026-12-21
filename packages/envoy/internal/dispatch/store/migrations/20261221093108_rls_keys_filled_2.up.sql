-- A nonempty deployment must have finished storing the keys before its policies read them.
do $$
declare
  tbl text;
  unfilled boolean;
begin
  if exists (select from public.priority_members)
      and not exists (select from public.priority_members_fields_fill where singleton and done) then
    raise exception 'key fill of priority_members is not done';
  end if;
  foreach tbl in array array['check_result_retractions', 'check_results', 'check_state_serials', 'check_state_sets', 'check_states', 'design_gate_publications', 'design_gates', 'embedding_issue_sources', 'handoffs', 'issue_components', 'issue_external_links', 'issue_links', 'issue_resolved', 'issue_role_holders', 'issue_role_session_holders', 'issue_sessions', 'issue_task_progress_rules', 'priority_members', 'search_coverage_issues', 'search_text_versions_spec', 'user_issue_state', 'write_suggestions'] loop
    execute format('select exists (select from public.%I where project_key is null)', tbl) into unfilled;
    if unfilled then
      raise exception 'key fill of % is not done', tbl;
    end if;
  end loop;
  foreach tbl in array array['check_result_retractions', 'check_results', 'issue_links'] loop
    execute format('select exists (select from public.%I where target_project_key is null)', tbl) into unfilled;
    if unfilled then
      raise exception 'target key fill of % is not done', tbl;
    end if;
  end loop;
  if exists (select from public.word_questions where num_nonnulls(project, owner) <> 1) then
    raise exception 'key fill of word_questions is not done';
  end if;
end;
$$;
