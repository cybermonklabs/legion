-- The rollback an operator runs by hand, with psql -v ON_ERROR_STOP=1 --single-transaction -f
-- <file>, once no process of the release that writes these columns serves: an image rollback alone
-- needs none, since the release before names none of them. It discards what each row recorded of
-- its check's cross-project leg.
alter table related_checks
    drop constraint related_checks_cross_project_dropped_check,
    drop constraint related_checks_cross_project_drop_reason_check,
    drop column cross_project_drop_reason,
    drop column cross_project_dropped,
    drop column cross_project_ms;
