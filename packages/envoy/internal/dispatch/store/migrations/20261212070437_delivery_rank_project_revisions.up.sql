set local lock_timeout = '500ms';
create table delivery_rank_project_revisions (
  project_key text primary key,
  revision bigint not null
);
