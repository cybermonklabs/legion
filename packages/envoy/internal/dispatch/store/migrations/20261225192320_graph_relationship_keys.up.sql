-- Relationship rows store the ownership of their source and the project protection of each endpoint.
set local lock_timeout = '500ms';








alter table public.workflow_nodes
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table public.workflow_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[];
alter table public.priority_nodes
  add column project_key text,
  add column owner text,
  add column parties text[];
alter table public.priority_tuples
  add column project_key text,
  add column owner text,
  add column parties text[],
  add column target_project_keys text[];
alter table public.issue_resolved add column project_key text;

insert into public.backlink_pending (kind, key) values ('everything', '');
