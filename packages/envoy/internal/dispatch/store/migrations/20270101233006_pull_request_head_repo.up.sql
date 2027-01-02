-- 20270101233006_pull_request_head_repo.up.sql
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
-- head_repo is code, not this migration: each write of this build stores both columns, and the
-- reconcile stamps a row of its own repository's head at AttributionGitHubReadRule under
-- AttributionRuleVersion 23 from its stored inputs, and refreshes from GitHub a row below
-- AttributionGitHubReadRule, as the release before refreshes it.
--
-- check_states_owe_head_update (20261206090020) watches head_repo and read_via too: a rename or a
-- fill of the head's repository changes its placement and its CI record. The arms that
-- check_states_owe_commit and ci_check_map_heads_owe gain for such a head are
-- 20270101233008_check_states_owe_fork_heads, numbered after 20261231191500, which wrote both last.
--
-- Two nullable columns with no default are a change to the catalog alone; the function is new. The
-- release before neither reads nor writes the columns, every insert of it names its columns, and its
-- updates never name them. The trigger now also fires when the release before changes read_via
-- alone, and check_scope_owe_head_update already owes the check states of that row's issue for such a
-- change. Rolling back past this migration is an image rollback (internal/dispatch/store/README.md,
-- "Rolling releases"); its down file puts the schema back once no process of this release serves.
--
-- Its number is above every migration of the set it was merged into, as the view and the functions
-- that read its columns (20270101233007, 20270101233008) are: the runner applies each file a database
-- has not recorded in version order (pgmigrate.PlanRun), and no file of the branch carries a version
-- below the newest of that set.
--
-- dispatch_reader reads both columns, since neither holds a credential.
alter table pull_request_heads add column head_repo text, add column head_repo_id bigint;

create function pull_request_head_repository(p_repo text, p_head_repo text, p_read_via text)
returns text language sql immutable parallel safe
return coalesce(nullif(p_head_repo, ''), nullif(p_read_via, ''), p_repo);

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
