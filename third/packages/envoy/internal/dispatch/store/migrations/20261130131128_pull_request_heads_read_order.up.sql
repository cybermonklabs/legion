-- replaces: 20261130131128_pull_request_heads_read_order.up.sql sha256:db1e90c554af19060fd42cbe79cdaa5bdfaff795adaa3a2c1a070ba92b1dff4e
-- replaces: 20261130131128_pull_request_heads_read_order.up.sql sha256:838905eefdcc28efc5cef0ef3b1c870734fee96f3ae71bd0d8961e9446e29523
alter table pull_request_heads add column github_read_order bigint;

create or replace function pull_request_heads_older_read() returns trigger language plpgsql as $$
begin
  if (new.github_read_at is not null and old.github_read_at is null and old.event_at > new.event_at)
     or (coalesce(new.github_read_at, old.github_read_at) is not null
         and old.event_at = new.event_at
         and (new.head_sha, new.head_ref, new.base_ref, new.state, new.title, new.url)
             is distinct from
             (old.head_sha, old.head_ref, old.base_ref, old.state, old.title, old.url))
  then
    insert into pull_request_reads_owed (repo, number, reason) values (new.repo, new.number, 'failure')
    on conflict (repo, number) do update
      set reason = excluded.reason, owed_at = excluded.owed_at, revision = excluded.revision;
  end if;
  if old.event_at = new.event_at and new.github_read_order < old.github_read_order then
    return null;
  end if;
  return new;
end $$;
