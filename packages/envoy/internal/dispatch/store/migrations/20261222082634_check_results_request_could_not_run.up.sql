-- 20261222082634_check_results_request_could_not_run.up.sql
--
-- INFRA-979 plan row 75: two facts of a check attempt that check_results did not hold
-- (api/results.go, recordCheckResult).
--
--   request_id    what asked for the attempt the result records, as its recorder named it in the
--                 request's request_id: `step/<id>`, the record of the Legion step run the
--                 recording session works under (the uuid the daemon writes it under, one per
--                 start of a step), or `delivery/<id>`, a task the daemon delivered outside a
--                 step, the id 1 to 128 of [A-Za-z0-9._:-]. '' where it named none: a person,
--                 and every client before this release.
--   verdict       now also 'could_not_run', the word spec_check_results uses: an attempt that
--                 did not finish, whose observed says why. Every read counts such a result for
--                 nothing (api/results_rows.go, verdictNotCounted), so it neither makes a pass
--                 stand nor ends one.
--
-- One ALTER of check_results alone. The column's default is a constant, so the add rewrites no
-- row, and every stored row reads ''. The verdict check is widened: every row the old check
-- admits, the new one admits; the drop and the add are one statement, and both adds are not
-- valid, so they scan no stored row and still refuse every row written after them. The ALTER
-- takes ACCESS EXCLUSIVE on check_results for the catalog write under the runner's lock bound
-- (pgmigrate/doc.go), as 20261221052955_check_results_commit_sha256 does.
--
-- The release before this one writes neither: its insert names no request_id, which the default
-- fills, and it records only pass and fail. It rolls beside this one
-- (`internal/dispatch/store/README.md`), with one difference while both serve: it reads a
-- could_not_run row that this release recorded as a result that is not a pass, as it reads a fail,
-- until its pods are replaced. Rolling back past this migration is an image rollback alone; the
-- column and the wider check left behind are read by nothing that release does.
alter table check_results
    add column request_id text not null default '',
    -- squawk-ignore ban-drop-constraint
    drop constraint check_results_verdict_check,
    add constraint check_results_verdict_check
        check (verdict in ('pass', 'fail', 'could_not_run')) not valid,
    add constraint check_results_request_id_check
        check (request_id ~ '^((step|delivery)/[A-Za-z0-9._:-]{1,128})?$') not valid;
