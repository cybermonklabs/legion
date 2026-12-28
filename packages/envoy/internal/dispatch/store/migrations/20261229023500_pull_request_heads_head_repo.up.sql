-- 20261229023500_pull_request_heads_head_repo.up.sql
--
-- The repository of a pull request's head, stored beside the row keyed by the pull request's own
-- repository (INFRA-3663):
--
--   pull_request_heads.head_repo     the repository GitHub names for the pull request's head
--                                    (head.repo.full_name; the envelope's head_repo), as each writer
--                                    of this build received it;
--   pull_request_heads.head_repo_id  GitHub's id of that repository (head.repo.id; the envelope's
--                                    head_repo_id), so a renamed fork is known by its id.
--
-- Both are null where the payload names none (a deleted fork) or no writer of this build has
-- written the row: every row before this migration and every row the release before writes during
-- the roll. pull_request_texts.head_repo_id (20261130131134_pull_request_texts_repository_ids.up.sql)
-- holds the same id for the texts.
--
-- There is no backfill from GitHub. A reader takes pull_request_head_repository(repo, head_repo,
-- read_via): a parent row the release before keyed under the parent of a repository the App is not
-- installed on holds its fork in read_via, so it reads right with head_repo null. The backfill of
-- head_repo is code, not this migration: AttributionRuleVersion 19 offers each open or merged row
-- once to the reconcile, which stamps a row of its own repository's head from its stored inputs and
-- refreshes the others from GitHub, and either write stores both columns.
--
-- check_states_owe_commit (20261223055229) gains the arms of a row, or a former head of a row, whose
-- head_repo is another repository than its key and names the record's repository, so a CI fact of
-- a fork at an installed parent's head (read_via null) owes the issue. ci_check_map_heads_owe
-- (20261225113000) keeps its two arms and gains a third: the open rows whose head_repo is another
-- repository than their key and is the map's repository, which pull_request_heads_cross_head
-- (20261229023503) holds, so it scans few entries. check_states_owe_head_update (20261206090020)
-- watches head_repo and read_via too: a rename or a fill of the head's repository changes its
-- placement and its CI record.
--
-- Two nullable columns with no default are a change to the catalog alone; the function is new;
-- check_states_owe_commit and ci_check_map_heads_owe keep their signatures and every arm they had,
-- so the release before, which calls them, reads a superset. The release before neither reads nor
-- writes the columns, every insert of it names its columns, and its updates never name them, so the
-- trigger fires for it as before. Rolling back past this migration is an image rollback alone
-- (internal/dispatch/store/README.md, "Rolling releases").
--
-- dispatch_reader reads both columns, since neither holds a credential.
alter table pull_request_heads add column head_repo text, add column head_repo_id bigint;

create function pull_request_head_repository(p_repo text, p_head_repo text, p_read_via text)
returns text language sql immutable parallel safe
return coalesce(nullif(p_head_repo, ''), nullif(p_read_via, ''), p_repo);

create or replace function check_states_owe_commit(p_repo text, p_sha text) returns void language plpgsql as $$
declare
  spellings text[] := check_states_repo_spellings(p_repo);
begin
  perform check_states_owe_pull_request(at_commit.repo, at_commit.number)
  from (
    select h.repo, h.number from pull_request_heads h
    where lower(h.repo) = any(spellings) and h.head_sha = p_sha and h.state = 'open'
    union
    select h.repo, h.number from pull_request_heads h
    where h.head_sha = p_sha and h.read_via is not null and lower(h.read_via) = any(spellings) and h.state = 'open'
    union
    select h.repo, h.number from pull_request_heads h
    where h.head_sha = p_sha and h.head_repo is not null and lower(h.head_repo) <> lower(h.repo)
      and lower(h.head_repo) = any(spellings) and h.state = 'open'
    union
    select f.repo, f.number from pull_request_former_heads f
    where f.head_sha = p_sha and lower(f.repo) = any(spellings)
    union
    select f.repo, f.number from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number
    where f.head_sha = p_sha and h.read_via is not null and lower(h.read_via) = any(spellings)
    union
    select f.repo, f.number from pull_request_former_heads f
    join pull_request_heads h on h.repo = f.repo and h.number = f.number
    where f.head_sha = p_sha and h.head_repo is not null and lower(h.head_repo) <> lower(h.repo)
      and lower(h.head_repo) = any(spellings)
  ) at_commit;
end $$;

create or replace function ci_check_map_heads_owe() returns trigger language plpgsql as $$
begin
  perform check_states_owe_pull_request(pr.repo, pr.number)
  from (select lower(h.repo) as repo, h.number from pull_request_heads h
        where lower(h.repo) = new.repo and h.state = 'open'
        union
        select lower(h.repo), h.number from pull_request_heads h
        where h.read_via is not null and lower(h.read_via) = new.repo and h.state = 'open'
        union
        select lower(h.repo), h.number from pull_request_heads h
        where h.head_repo is not null and lower(h.head_repo) <> lower(h.repo)
          and lower(h.head_repo) = new.repo and h.state = 'open') pr;
  return null;
end $$;

drop trigger check_states_owe_head_update on pull_request_heads;
create trigger check_states_owe_head_update after update on pull_request_heads
  for each row when ((old.repo, old.number, old.head_sha, old.state, old.issue_key, old.head_repo, old.read_via)
    is distinct from (new.repo, new.number, new.head_sha, new.state, new.issue_key, new.head_repo, new.read_via))
  execute function check_states_owe_head();

do $$
declare
  present text[];
begin
  if not exists (select from pg_catalog.pg_roles where rolname = 'dispatch_reader') then
    return;
  end if;
  present := array(select attname::text from pg_catalog.pg_attribute
    where attrelid = to_regclass('public.pull_request_heads') and attnum > 0 and not attisdropped);
  if 'head_repo' = any (present) and 'head_repo_id' = any (present) then
    grant select (head_repo, head_repo_id) on public.pull_request_heads to dispatch_reader;
  end if;
end
$$;
