alter table pull_request_heads
  add column ci_head_version bigint,
  add column ci_read_version bigint;

alter table pull_request_heads alter column ci_head_version set default 1;

create function pull_request_heads_ci_version() returns trigger language plpgsql as $$
begin
  if new.head_sha is distinct from old.head_sha
      or (new.state = 'open' and
          (old.state is distinct from 'open' or new.opened_at is distinct from old.opened_at)) then
    new.ci_head_version := coalesce(old.ci_head_version, 0) + 1;
    new.ci_read_sha := null;
  end if;
  if new.ci_read_sha is null then
    new.ci_read_version := null;
  end if;
  return new;
end $$;

create trigger pull_request_heads_ci_version
  before update of head_sha, state, opened_at, ci_read_sha on pull_request_heads
  for each row when (
    new.head_sha is distinct from old.head_sha
    or (new.state = 'open' and
        (old.state is distinct from 'open' or new.opened_at is distinct from old.opened_at))
    or (new.ci_read_sha is null and old.ci_read_version is not null)
  ) execute function pull_request_heads_ci_version();
