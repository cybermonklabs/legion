-- The deploy that shipped a pull request, which 20261225190405_delivery_relationships keeps equal to pull_request_deploys.
set local lock_timeout = '3s';
alter table public.delivery_pull_requests
  add column deploy_id bigint,
  add column deploy_merge_sha text,
  add column deploy_attributed_at timestamptz;

do $$
begin
  if exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    grant select (deploy_id, deploy_merge_sha, deploy_attributed_at) on public.delivery_pull_requests to dispatch_reader;
  end if;
end
$$;
