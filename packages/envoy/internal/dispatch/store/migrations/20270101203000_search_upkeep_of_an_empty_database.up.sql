-- 20270101203000_search_upkeep_of_an_empty_database.up.sql: search upkeep is active on a database that holds no content.
--
-- A new database gets both upkeeps from the baseline: the older one, which the next files drop, and search upkeep. The
-- worker of a server activates search upkeep by reading everything that is stored. Where nothing is stored, this file
-- leaves what that activation leaves: no kept state of an issue or a window, a count of zero for each kind that is
-- counted whole, and the times of the activation. The trigger of search_upkeep_state records the switch.
--
-- On a database that has switched, this reads one row and changes nothing. A filled database that has not switched never
-- gets here: the runner refuses it before it applies anything. The share lock holds writers off between the look for
-- content and the commit, so a server that writes first makes this file fail, and the next run of the migrations refuses
-- that database as a filled one.
set local lock_timeout = '3s';

do $$
begin
  if public.search_upkeep_has_switched() then
    return;
  end if;
  lock table public.issues, public.artifacts, public.artifact_versions, public.embeddings, public.components,
    public.check_results, public.handoffs, public.embedding_queue in share mode;
  if exists (select from public.issues) or exists (select from public.artifacts) or exists (select from public.artifact_versions)
    or exists (select from public.embeddings) or exists (select from public.components) or exists (select from public.check_results)
    or exists (select from public.handoffs) or exists (select from public.embedding_queue) then
    raise exception 'content was written while the migrations ran, and search upkeep is not active on this database: run the migrations again';
  end if;
  delete from public.search_upkeep_issues;
  delete from public.search_upkeep_window_ages;
  delete from public.search_upkeep_marks where source in ('count', 'window');
  delete from public.search_upkeep_counts;
  insert into public.search_upkeep_counts (kind, model, matched, dead, items)
  values ('component', '', false, false, 0), ('document_version', '', false, false, 0), ('handoff', '', false, false, 0), ('result', '', false, false, 0);
  update public.search_upkeep_state
  set marking = true, ages_filled_at = clock_timestamp(), ages_cursor = null, activated_at = clock_timestamp() where id;
end
$$;
