package store

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

const (
	landedCommits        = "20261229080712_landed_commits"
	landedCommitsVersion = 20261229080712
)

// landedRowWait is how long a landing waits for a row that another write holds. The order of the locks is what keeps the two
// from a deadlock. The bound is for a write outside that order: it is shorter than PostgreSQL's deadlock_timeout, so the
// landing steps back before that write could be ended.
const landedRowWait = 200 * time.Millisecond

// commitColumns are the columns by which the rows of each relation name a commit whose pull request can be unknown.
var commitColumns = map[string][]string{
	"branch_commits":       {"sha"},
	"ci_check_runs":        {"head_sha"},
	"ci_check_suites":      {"head_sha"},
	"ci_commit_statuses":   {"head_sha"},
	"ci_workflow_jobs":     {"head_sha"},
	"ci_workflow_runs":     {"head_sha"},
	"commit_holds":         {"commit_sha", "merge_sha"},
	"commit_pull_reads":    {"sha"},
	"delivery_runs":        {"head_sha"},
	"deploys":              {"commit_sha"},
	"merge_bot_run_causes": {"group_sha"},
}

// stampLandedRowsSQL renders the statements that stamp the unread rows of the commit in landed, a row of landed_commits.
func (l RowSecurityList) stampLandedRowsSQL(landed string) (string, error) {
	names := slices.SortedFunc(maps.Keys(commitColumns), func(a, b string) int {
		return cmp.Or(cmp.Compare(l[a].place(), l[b].place()), strings.Compare(a, b))
	})
	var statements strings.Builder
	for _, name := range names {
		named := make([]string, len(commitColumns[name]))
		for index, column := range commitColumns[name] {
			named[index] = "t." + column + " = p.commit_sha"
		}
		on := "(" + strings.Join(named, " or ") + ") and lower(t.repo) = p.repo and t.words_unread"
		if len(l[name].KeyOrder) != 0 {
			order, err := l.propagationOrder(name, "t")
			if err != nil {
				return "", err
			}
			fmt.Fprintf(&statements, "        perform 1 from public.%s t, (select (%s).*) p where %s order by %s for update of t;\n", name, landed, on, order)
		}
		statements.WriteString("        " + l.restampBelow(name, landed, on) + "\n")
	}
	return statements.String(), nil
}

// LandedCommitsMigration renders the marks of the commits that reach the default branch of their repository. A row that was
// stored before its commit had a pull request or stood on that branch counts as unread, and nothing else stamps it again
// once the commit lands. settle_landed_commit does, and answers false where a write is still open that cannot have seen the
// landing: such a write holds the shared lock that every stamp takes on its commit before it looks. The function only tries
// that lock, and once it has it, holds it alone until its transaction ends. Without it, a first head of the commit could
// take the lock and a row of the commit while the landing stamps, and then wait for a row that the landing holds, as the
// landing waits for its row. It answers false as well where another write holds a row of the commit for longer than
// landedRowWait.
func LandedCommitsMigration() (RowSecurityMigration, error) {
	stamps, err := repositoryEventRegistry.stampLandedRowsSQL("v_landed")
	if err != nil {
		return RowSecurityMigration{}, err
	}
	return RowSecurityMigration{
		Name: landedCommits,
		Up: `-- A row that knows only a commit counts as unread while Dispatch knows neither a pull request of the commit nor that it is on
-- the default branch. Each way by which a commit gets there leaves a mark, and a worker then stamps the rows of the commit.
set local lock_timeout = '500ms';
alter table public.branch_commits add column on_default_branch boolean not null default false;
create table public.landed_commits (
    id bigint generated always as identity primary key,
    repo text not null,
    commit_sha text not null
);
create index landed_commits_commit on public.landed_commits (repo, commit_sha);
alter table only public.landed_commits enable row level security;
create policy dispatch_row_security on public.landed_commits to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.landed_commits using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.landed_commits from public, dispatch_app, dispatch_row_limited;
` + readerColumnGrantsSQL("    grant select (on_default_branch) on public.branch_commits to dispatch_reader;\n"+
			"    grant select (id, repo, commit_sha) on public.landed_commits to dispatch_reader;\n") + `
create function public.landed_commits_notify() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if exists (select from landed) then
        perform pg_notify('` + ItemClaimMarksChannel + `', '');
    end if;
    return null;
end $$;
create trigger landed_commits_notify after insert on public.landed_commits
    referencing new table as landed for each statement execute function public.landed_commits_notify();

create function public.branch_commits_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if (tg_op = 'INSERT' or not old.on_branch or new.on_default_branch and not old.on_default_branch)
            and (new.on_default_branch or exists (select from public.merge_window_repositories known
            where known.repo = new.repo and known.default_branch = new.branch)) then
        insert into public.landed_commits (repo, commit_sha) values (new.repo, new.sha);
    end if;
    return null;
end $$;
create trigger branch_commits_landed after insert or update of on_branch, on_default_branch on public.branch_commits
    for each row when (new.on_branch) execute function public.branch_commits_landed();

create function public.ci_workflow_runs_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    -- The first run of the branch at a commit has left the mark for all.
    if not exists (select from public.ci_workflow_runs run_row where lower(run_row.repo) = lower(new.repo) and run_row.head_sha = new.head_sha
            and ` + runOfDefaultBranch("run_row") + ` and (run_row.run_id, run_row.run_attempt) <> (new.run_id, new.run_attempt)) then
        insert into public.landed_commits (repo, commit_sha) values (lower(new.repo), new.head_sha);
    end if;
    return null;
end $$;
create trigger ci_workflow_runs_landed after insert or update of on_default_branch, head_sha, event on public.ci_workflow_runs
    for each row when (` + runOfDefaultBranch("new") + `) execute function public.ci_workflow_runs_landed();

create function public.merge_window_repositories_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'INSERT' or new.default_branch is distinct from old.default_branch then
        insert into public.landed_commits (repo, commit_sha)
        select held.repo, held.sha from public.branch_commits held
        where held.repo = new.repo and held.branch = new.default_branch and held.on_branch;
    end if;
    return null;
end $$;
create trigger merge_window_repositories_landed after insert or update of default_branch on public.merge_window_repositories
    for each row execute function public.merge_window_repositories_landed();

create function public.settle_landed_commit(p_repo text, p_commit text) returns boolean
language plpgsql security definer set search_path = pg_catalog, public, pg_temp set lock_timeout = '` + fmt.Sprint(landedRowWait.Milliseconds()) + `ms' as $$
declare
    v_landed public.landed_commits%rowtype;
    v_ids bigint[];
begin
    select array_agg(m.id) into v_ids from public.landed_commits m where m.repo = p_repo and m.commit_sha = p_commit;
    if not pg_try_advisory_xact_lock(` + fmt.Sprint(ValueLockNamespace) + `, ` + ValueLockKey("pull_request_item_heads", "p_commit") + `) then
        return false;
    end if;
    v_landed.repo := p_repo;
    v_landed.commit_sha := p_commit;
    -- The rollback gives back the rows that are locked already.
    begin
` + stamps + `        delete from public.landed_commits m where m.id = any(v_ids);
    exception when lock_not_available then
        return false;
    end;
    return true;
end $$;

revoke all on function
    public.landed_commits_notify(),
    public.branch_commits_landed(),
    public.ci_workflow_runs_landed(),
    public.merge_window_repositories_landed(),
    public.settle_landed_commit(text, text)
from public, dispatch_app, dispatch_row_limited;
`,
		Down: `set local lock_timeout = '500ms';
drop trigger merge_window_repositories_landed on public.merge_window_repositories;
drop trigger ci_workflow_runs_landed on public.ci_workflow_runs;
drop trigger branch_commits_landed on public.branch_commits;
drop function public.settle_landed_commit(text, text);
drop function public.merge_window_repositories_landed();
drop function public.ci_workflow_runs_landed();
drop function public.branch_commits_landed();
drop table public.landed_commits;
alter table public.branch_commits drop column on_default_branch;
drop function public.landed_commits_notify();
`,
	}, nil
}
