-- replaces: 20261223064545_ci_check_maps.up.sql sha256:21dd7c91e5a80434a775e832323cdaf2f90490a9e295b7ea4b51592d37fe753f
create table ci_check_maps (
    id bigint generated always as identity primary key,
    repo text not null,
    commit_sha text not null,
    blob_sha text not null,
    app_id bigint,
    apps jsonb not null,
    status_creator_login text,
    status_creator_id bigint,
    imported_at timestamptz not null default now(),
    -- The lookup of a version by its blob id, and the key that keeps one row for each text.
    unique (repo, blob_sha),
    constraint ci_check_maps_status_creator_together check ((status_creator_login is null) = (status_creator_id is null))
);

create sequence ci_check_map_read_seq;

create table ci_check_map_heads (
    repo text primary key,
    map_id bigint references ci_check_maps (id),
    commit_sha text,
    read_seq bigint not null,
    updated_at timestamptz not null default now(),
    constraint ci_check_map_heads_retired_together check ((map_id is null) = (commit_sha is null))
);

create function ci_check_map_heads_owe() returns trigger language plpgsql as $$
begin
  perform check_states_owe_pull_request(pr.repo, pr.number)
  from (select distinct lower(h.repo) as repo, h.number from pull_request_heads h
        where lower(h.repo) = new.repo and h.state = 'open') pr;
  return null;
end $$;

create trigger ci_check_map_heads_owe_insert after insert on ci_check_map_heads
  for each row when (new.map_id is not null) execute function ci_check_map_heads_owe();
create trigger ci_check_map_heads_owe_update after update on ci_check_map_heads
  for each row when (old.map_id is distinct from new.map_id)
  execute function ci_check_map_heads_owe();
