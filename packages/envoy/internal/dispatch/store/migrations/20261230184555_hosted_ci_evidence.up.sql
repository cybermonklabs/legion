-- Hosted CI evidence (INFRA-3663, decision v2): what a GitHub-hosted job on a protected branch reads
-- from Dispatch in place of GitHub's API. The worker job hosted-ci-intake copies each workflow_run
-- and workflow_job delivery of a served repository (one that a DISPATCH_HOSTED_CI_GRANTS grant reads
-- and the topology provisioner's filter of the durable names) from the stream ENVOY_CI_EVENTS,
-- through its durable dispatch-hosted-ci, into
-- hosted_ci_runs and hosted_ci_jobs. A row moves only to a higher status rank (queued, requested,
-- waiting and pending, then in_progress, then completed); a completed delivery whose conclusion
-- differs from the stored completed one sets conflict, which nothing clears. A redelivered message
-- changes nothing, and each row keeps its earliest first_received_at.
--
-- hosted_ci_holes records what the worker could not keep: a served repository's delivery whose
-- body the listener left out (reason body_omitted), a message it could not read, whose repository
-- it cannot tell (repo '*', reason undecodable), a stream loss of messages the worker had not seen
-- or a durable made again (repo '*', reason stream_loss), or a repository the worker first serves,
-- which is copied only from then on (reason enrolled). Each hole is recorded once: a redelivered
-- message adds no second row. hosted_ci_coverage holds, for the durable, when the copy began
-- (covered_since), the publish time of the newest message at or below its ack floor
-- (applied_through), the stream sequence through which the worker has seen every message of the
-- durable's filter (applied_seq: the ack floor, or the stream's last sequence while the durable
-- holds nothing pending or unacknowledged), the repositories the worker serves (served): each that
-- a grant reads and the provisioner's filter of the durable names, and the repositories it has
-- copied a delivery of under exactly that lower-case name (named), written with the copy, which
-- shows that GitHub names the repository as the filter does. The facts of a repository that is not
-- both served and named are refused. A stream whose first sequence passes applied_seq + 1 dropped
-- messages the worker had not seen: a loss.
--
-- hosted_ci_census_requests and hosted_ci_censuses hold the shared census of a workflow's
-- dispatched runs: a hosted job registers a request for a scope (repository, workflow, branch,
-- event); the first read of an unbound request elects it producer of a new census, binding every
-- unbound request of the scope registered in the two minutes before, in one transaction; the
-- producer publishes the receipt once, before the census's deadline. A request's census_id never
-- changes once it is set.
--
-- No release before this one reads or writes these tables, so the two roll side by side.
create table hosted_ci_runs (
  repo text not null,
  run_id bigint not null,
  run_attempt bigint not null,
  workflow_path text not null default '',
  head_branch text not null default '',
  head_sha text not null default '',
  event text not null default '',
  status text not null,
  conclusion text not null default '',
  run_started_at timestamptz,
  github_updated_at timestamptz,
  delivery_id text not null,
  stream_seq bigint not null,
  published_at timestamptz not null,
  first_received_at timestamptz not null,
  last_received_at timestamptz not null,
  conflict boolean not null default false,
  primary key (repo, run_id, run_attempt)
);

create table hosted_ci_jobs (
  repo text not null,
  run_id bigint not null,
  run_attempt bigint not null,
  job_id bigint not null,
  name text not null default '',
  head_sha text not null default '',
  status text not null,
  conclusion text not null default '',
  started_at timestamptz,
  completed_at timestamptz,
  delivery_id text not null,
  stream_seq bigint not null,
  published_at timestamptz not null,
  first_received_at timestamptz not null,
  last_received_at timestamptz not null,
  conflict boolean not null default false,
  primary key (repo, run_id, run_attempt, job_id)
);

create index hosted_ci_jobs_job on hosted_ci_jobs (repo, job_id);

create table hosted_ci_holes (
  repo text not null,
  at timestamptz not null,
  reason text not null check (reason in ('body_omitted', 'undecodable', 'stream_loss', 'enrolled')),
  stream_seq bigint not null,
  delivery_id text not null default '',
  unique (repo, reason, stream_seq, delivery_id)
);

create index hosted_ci_holes_at on hosted_ci_holes (repo, at);

create table hosted_ci_coverage (
  durable text primary key,
  consumer_created timestamptz not null,
  covered_since timestamptz not null,
  applied_through timestamptz,
  applied_seq bigint not null default 0,
  served text[] not null default '{}',
  named text[] not null default '{}',
  updated_at timestamptz not null
);

create table hosted_ci_censuses (
  id text primary key,
  repo text not null,
  workflow text not null,
  branch text not null,
  event text not null,
  producer_request_id text not null,
  created_at timestamptz not null,
  deadline_at timestamptz not null,
  receipt jsonb,
  receipt_sha256 text,
  published_at timestamptz,
  check ((receipt is null) = (receipt_sha256 is null) and (receipt is null) = (published_at is null))
);

create index hosted_ci_censuses_scope on hosted_ci_censuses (repo, workflow, branch, event, deadline_at);

create table hosted_ci_census_requests (
  id text primary key,
  repo text not null,
  workflow text not null,
  branch text not null,
  event text not null,
  grant_name text not null,
  principal text not null default '',
  caller_repository_id text not null,
  caller_run_id text not null,
  caller_run_attempt text not null,
  registered_at timestamptz not null,
  census_id text references hosted_ci_censuses (id)
);

create index hosted_ci_census_requests_unbound on hosted_ci_census_requests (repo, workflow, branch, event, registered_at)
  where census_id is null;

create index hosted_ci_census_requests_census on hosted_ci_census_requests (census_id) where census_id is not null;

-- The read role reads every column: none holds a credential.
do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (repo, run_id, run_attempt, workflow_path, head_branch, head_sha, event, status, conclusion,
      run_started_at, github_updated_at, delivery_id, stream_seq, published_at, first_received_at, last_received_at,
      conflict) on public.hosted_ci_runs to dispatch_reader;
    grant select (repo, run_id, run_attempt, job_id, name, head_sha, status, conclusion, started_at, completed_at,
      delivery_id, stream_seq, published_at, first_received_at, last_received_at, conflict) on public.hosted_ci_jobs to dispatch_reader;
    grant select (repo, at, reason, stream_seq, delivery_id) on public.hosted_ci_holes to dispatch_reader;
    grant select (durable, consumer_created, covered_since, applied_through, applied_seq, served, named, updated_at)
      on public.hosted_ci_coverage to dispatch_reader;
    grant select (id, repo, workflow, branch, event, producer_request_id, created_at, deadline_at, receipt, receipt_sha256,
      published_at) on public.hosted_ci_censuses to dispatch_reader;
    grant select (id, repo, workflow, branch, event, grant_name, principal, caller_repository_id, caller_run_id,
      caller_run_attempt, registered_at, census_id) on public.hosted_ci_census_requests to dispatch_reader;
  end if;
end
$$;
