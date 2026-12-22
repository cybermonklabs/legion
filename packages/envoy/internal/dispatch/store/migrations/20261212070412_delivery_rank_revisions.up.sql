-- The revision changes with an issue's delivery-rank inputs, not every issue event. It lives in a
-- table of its own, so no migration takes ACCESS EXCLUSIVE on issues, which long reads hold. An
-- issue with no row is at revision 0.
set local lock_timeout = '500ms';

create table delivery_rank_issue_revisions (
  issue_key text primary key,
  revision bigint not null
);

create function delivery_rank_advance_issue(key text) returns void language sql as $$
  insert into delivery_rank_issue_revisions (issue_key, revision) values (key, 1)
  on conflict (issue_key) do update set revision = delivery_rank_issue_revisions.revision + 1;
$$;
