-- Run by hand, outside a transaction. No older release reads this index, so an image rollback can leave it in place.
drop index concurrently if exists ci_check_runs_other_apps;
