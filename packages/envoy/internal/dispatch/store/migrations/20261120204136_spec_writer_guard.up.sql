-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:995d0fc6f06a5bb6b201597f2877256446397f92c176702c44702e134b18c89b
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:35ca6e6be199f55859515c8bc980872c604c5c4df5ba9d96d7dab14a07f9ae80
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:7f95d62ce12d87afa1f473ce2793b836f62d32ae58b924d8aa1b5011ddc4473d
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:c716cb07d0cf1d1e5709c7c9ec5513298a00c08974099e13439e73124a7fde71
-- replaces: 20261120204136_spec_writer_guard.up.sql sha256:5a0956a6c129c78ef15636b591cfd30ee786dfbd11b49467e9454b7c72599952
alter table projects add column proven_sessions boolean not null default false;

create table project_role_holder_marks (
  project_key text primary key references projects(key),
  marked_at timestamptz not null default now()
);

insert into project_role_holder_marks (project_key)
select distinct i.project_key
from issue_role_holders h
join issues i on i.key = h.issue_key
on conflict do nothing;
