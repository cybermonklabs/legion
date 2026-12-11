-- Scratch proof for a non-key update on check_results.
set local lock_timeout = '500ms';
update check_results set observed = observed;
