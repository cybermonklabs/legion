set local lock_timeout = '3s';

alter table pull_request_heads drop column signed_launch_observation;
