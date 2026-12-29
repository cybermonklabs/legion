-- replaces: 20261130131122_pull_request_heads_github_read.up.sql sha256:0bf1d5f180de5ab89002688b259c976fc91330a27a4278ba3405e08f20b353aa
-- replaces: 20261130131122_pull_request_heads_github_read.up.sql sha256:d76700d1294d093ddd02f88511e78c0d3d2add191177a51c178d157f8b7f48e6
alter table pull_request_heads add column github_read_at timestamptz;

create function pull_request_heads_unread_write() returns trigger language plpgsql as $$
begin
  if old.github_read_at is not null
     and new.github_read_at is not distinct from old.github_read_at
     and (new.head_sha, new.head_ref, new.base_ref, new.state, new.issue_key,
          new.attribution_source, new.title, new.url, new.event_at)
         is distinct from
         (old.head_sha, old.head_ref, old.base_ref, old.state, old.issue_key,
          old.attribution_source, old.title, old.url, old.event_at)
  then
    new.github_read_at := null;
    new.checked_at := null;
    new.attribution_rule := 0;
  end if;
  return new;
end $$;

create trigger pull_request_heads_unread_write before update on pull_request_heads
  for each row execute function pull_request_heads_unread_write();
