-- 20261222082634_check_results_request_could_not_run.up.sql
--
-- INFRA-979 plan row 75: two facts of a check attempt that check_results did not hold
-- (api/results.go, recordCheckResult; api/results_rows.go, verdictColumns).
--
--   request_id    what asked for the attempt the result records, as its recorder named it in the
--                 request's request_id: `step/<id>`, the record of the Legion step run the
--                 recording session works under (the uuid the daemon writes it under, one per
--                 start of a step), or `delivery/<id>`, a task the daemon delivered outside a
--                 step, the id 1 to 128 of [A-Za-z0-9._:-]. '' where it named none: a person,
--                 and every client before this release.
--   outcome       'could_not_run' for an attempt that did not finish, whose observed says why,
--                 and '' for every other result. Such a row keeps 'fail' in verdict, and
--                 check_results_outcome_check holds it to that. The API, the event and every
--                 read of this release answer the verdict could_not_run from it and count the
--                 result for nothing.
--
-- Why verdict says fail and not could_not_run: the release before this one reads verdict alone,
-- and its reading of a live production or graph check counts every verdict but 'fail' as a pass
-- (api/results_pass_stands.go, liveResultStands). A verdict it does not know would read there as a
-- pass while it still serves during the roll, and after a rollback to it. A 'fail' reads as a fail
-- on every path it has: the safe direction. check_results_verdict_check is unchanged.
--
-- One ALTER of check_results alone. Each column's default is a constant, so the adds rewrite no
-- row, and every stored row reads ''. Both checks are not valid, so they scan no stored row and
-- still refuse every row written after them; every stored row holds '' in both columns, which
-- both admit. The ALTER takes ACCESS EXCLUSIVE on check_results for the catalog write under the
-- runner's lock bound (pgmigrate/doc.go), as 20261221052955_check_results_commit_sha256 does.
--
-- The release before this one writes neither column: its insert names neither, which the defaults
-- fill. It rolls beside this one (`internal/dispatch/store/README.md`), and reads a could_not_run
-- row this release recorded as a fail. Rolling back past this migration is an image rollback
-- alone; the columns left behind are read by nothing that release does.
alter table check_results
    add column request_id text not null default '',
    add column outcome text not null default '',
    add constraint check_results_request_id_check
        check (request_id ~ '^((step|delivery)/[A-Za-z0-9._:-]{1,128})?$') not valid,
    add constraint check_results_outcome_check
        check (outcome = '' or (outcome = 'could_not_run' and verdict = 'fail')) not valid;
