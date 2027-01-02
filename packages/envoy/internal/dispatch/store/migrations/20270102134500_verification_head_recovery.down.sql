set local lock_timeout = '3s';

alter table merge_window_repositories drop column verification_heads_recovered_at;
