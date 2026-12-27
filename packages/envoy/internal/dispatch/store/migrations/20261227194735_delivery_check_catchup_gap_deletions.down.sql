update delivery_check_catchup_gaps set outcome = 'unavailable', reason = 'run_not_found' where outcome = 'deleted';
update delivery_check_catchup_gaps set reason = 'jobs_not_found' where reason = 'jobs_listing_changed';

alter table delivery_check_catchup_gaps
    drop constraint delivery_check_catchup_gaps_outcome,
    add constraint delivery_check_catchup_gaps_outcome check ((
        (outcome is null and reason is null and failed_attempt is null)
        or (outcome = 'closed' and reason is null and failed_attempt is null)
        or (outcome = 'unavailable' and (reason = 'run_not_found'
            or (reason in ('jobs_not_found', 'jobs_empty_unproved') and failed_attempt is not null)))
    ) is true) not valid,
    drop column run_read_status,
    drop column repository_read_status,
    drop column repository_read_error,
    drop column jobs_attempt,
    drop column jobs_next_page,
    drop column jobs_total,
    drop column jobs_restarted,
    drop column jobs_listed;
