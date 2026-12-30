-- replaces: 20261130131126_pull_request_heads_read_start.up.sql sha256:b6972e093a86bc9babd0055257a44b004fb2dc21c0b3532de0bc7dc6364225d0
-- replaces: 20261130131126_pull_request_heads_read_start.up.sql sha256:72a0996b2ad456dd58b307172b955291b893932c262981664520775b179053b8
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
  if old.event_at = new.event_at and new.github_read_at < old.github_read_at then
    return null;
  end if;
  return new;
end $$;
