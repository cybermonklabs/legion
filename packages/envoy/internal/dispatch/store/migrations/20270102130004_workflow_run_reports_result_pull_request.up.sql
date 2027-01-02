-- pgmigrate:non-transactional
-- 20270102130004_workflow_run_reports_result_pull_request.up.sql
--
-- The index behind the report arm of verification_pull_owners (20270102130001): the task run
-- reports whose result is one pull request, by the repository name in lower case and the number,
-- as workflowstore.TaskRunNames reads them. A change to a head row on a merge-target chain looks
-- up the reports that name each pull request that landed through it.
--
-- It is built `concurrently`, outside the runner's transaction, so no read or write of a report
-- waits for it: a concurrent build takes SHARE UPDATE EXCLUSIVE. A large table or a spent build
-- budget moves the build to the background index job, and until it is built the arm reads the
-- whole table. The runner or the job drops a leftover INVALID index before it builds again.
create index concurrently if not exists workflow_run_reports_result_pull_request
    on workflow_run_reports (lower(result_pull_request ->> 'repository'), (result_pull_request -> 'number'));
