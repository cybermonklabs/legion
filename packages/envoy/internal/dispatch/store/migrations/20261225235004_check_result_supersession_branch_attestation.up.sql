-- Older annotations keep their original branch evidence during the rollout.
alter table check_result_supersessions add column legacy_branches_attested boolean not null default false;
