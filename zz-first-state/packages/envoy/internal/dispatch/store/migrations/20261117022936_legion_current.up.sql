-- replaces: 20261117022936_legion_current.up.sql sha256:3200ab27c6e18479c511c2b22b95e8c9572ee64eb7617a2243b304091b2eac7b
-- replaces: 20261117022936_legion_current.up.sql sha256:ae553351841b0f149dd81d37cd7ef8bc5d06b2198524d79c01be98995ceb73ee
create table legion_current (
  project text not null references projects(key) on delete cascade,
  issue_key text not null,
  field text not null,
  value jsonb not null,
  observed_at timestamptz not null,
  primary key (project, issue_key, field)
);

create function legion_observations_current() returns trigger language plpgsql as $$
begin
  insert into legion_current (project, issue_key, field, value, observed_at)
  select distinct on (project, issue_key, field) project, issue_key, field, value, observed_at
  from written
  order by project, issue_key, field, observed_at desc
  on conflict (project, issue_key, field) do update
     set value = excluded.value, observed_at = excluded.observed_at
   where excluded.observed_at > legion_current.observed_at;
  return null;
end;
$$;

create trigger legion_observations_current after insert on legion_observations
  referencing new table as written
  for each statement execute function legion_observations_current();

insert into legion_current (project, issue_key, field, value, observed_at)
select distinct on (project, issue_key, field) project, issue_key, field, value, observed_at
from legion_observations
order by project, issue_key, field, observed_at desc;
