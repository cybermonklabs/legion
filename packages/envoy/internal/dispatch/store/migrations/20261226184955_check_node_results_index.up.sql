-- pgmigrate:non-transactional
create index concurrently if not exists check_results_node
  on public.check_results (check_issue_key, check_block_id, created_at desc, id desc)
  where check_artifact_id is null;
