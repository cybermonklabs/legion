set local lock_timeout = '5s';

alter table check_results add column ci_absent_repo text not null default '';
