-- Scratch proof for a non-key update on check_results at a 10 s bound.
set local lock_timeout = '10s';
update check_results set observed = observed;
