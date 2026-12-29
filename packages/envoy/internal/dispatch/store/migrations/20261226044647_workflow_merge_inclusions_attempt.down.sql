-- Keep only unscoped answers when restoring the earlier key.
begin;

alter table workflow_merge_inclusions drop constraint workflow_merge_inclusions_pkey;

delete from workflow_merge_inclusions
where accepted_attempt <> '00000000-0000-0000-0000-000000000000'
   or repository_id <> 0
   or pull_number <> 0
   or accepted_report <> '00000000-0000-0000-0000-000000000000'
   or pull_request_id <> 0;

alter table workflow_merge_inclusions
    drop column accepted_attempt,
    drop column repository_id,
    drop column pull_number,
    drop column accepted_report,
    drop column pull_request_id,
    add primary key (repo, reported_sha, head_sha, merge_sha);

alter table workflow_run_reports
    drop column pull_repository_id,
    drop column pull_identity_checked,
    drop column pull_request_id;

alter table pull_request_heads
    drop column pull_repository_id,
    drop column pull_request_id;

commit;
