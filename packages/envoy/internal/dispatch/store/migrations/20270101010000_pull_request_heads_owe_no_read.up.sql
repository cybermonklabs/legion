-- A write of a pull request's head row no longer writes pull_request_reads_owed, which no server reads.
-- The next migration drops that table. What else the two functions do to the row stays.

create or replace function pull_request_heads_older_read() returns trigger language plpgsql as $$
begin
  if old.event_at = new.event_at and new.github_read_order < old.github_read_order then
    return null;
  end if;
  return new;
end $$;

create or replace function pull_request_heads_unread_write() returns trigger language plpgsql as $$
begin
  if old.github_read_at is not null
     and new.github_read_at is not distinct from old.github_read_at
     and (new.head_sha, new.head_ref, new.base_ref, new.state, new.title, new.url, new.event_at)
         is distinct from
         (old.head_sha, old.head_ref, old.base_ref, old.state, old.title, old.url, old.event_at)
  then
    new.github_read_at := null;
    new.checked_at := null;
    new.attribution_rule := 0;
  end if;
  return new;
end $$;
