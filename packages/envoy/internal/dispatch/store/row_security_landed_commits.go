package store

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	commitsOfDefaultBranch = "20261230220005_branch_commits_on_default_branch"
	landedCommits          = "20261230220012_landed_commits"
	landedCommitsVersion   = 20261230220012
)

const landedRowWait = 200 * time.Millisecond

var landingTables = []string{"branch_commits", "ci_workflow_runs", "delivery_runs", "merge_window_repositories", "repository_default_branches"}

var storedColumn = regexp.MustCompile(`\bt\.(\w+)`)

func (l RowSecurityList) columnsAwaitingLanding() map[string][]string {
	columns := map[string][]string{}
	for name, table := range l {
		for _, edge := range table.Targets {
			for _, stored := range storedColumn.FindAllStringSubmatch(edge.Value, -1) {
				if strings.Contains(edge.Awaited, onDefaultBranch(stored[0])) && !slices.Contains(columns[name], stored[1]) {
					columns[name] = append(columns[name], stored[1])
				}
			}
		}
	}
	return columns
}

func (l RowSecurityList) stampLandedRowsSQL(landed string) (string, error) {
	awaiting := l.columnsAwaitingLanding()
	names := slices.SortedFunc(maps.Keys(awaiting), func(a, b string) int {
		return cmp.Or(cmp.Compare(l[a].place(), l[b].place()), strings.Compare(a, b))
	})
	var statements strings.Builder
	for _, name := range names {
		named := make([]string, len(awaiting[name]))
		for index, column := range awaiting[name] {
			named[index] = "t." + column + " = p.commit_sha"
		}
		on := "(" + strings.Join(named, " or ") + ") and lower(t.repo) = p.repo"
		if !slices.ContainsFunc(l[name].Targets, func(edge RowSecurityParent) bool {
			return slices.ContainsFunc(awaiting[name], func(column string) bool { return strings.Contains(edge.On, onDefaultBranch("t."+column)) })
		}) {
			on += " and t.words_unread"
		}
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

func marksOfDefaultBranchSQL(other string) string {
	name := defaultBranchOf("new.repo")
	return `    -- While the name was no older than an hour, each commit of the branch took it from here at its own write.
    if tg_op = 'INSERT' or new.default_branch is distinct from old.default_branch
            or coalesce(old.read_at, '-infinity') <= statement_timestamp() - ` + defaultBranchProof + `
            or exists (select from public.` + other + ` other where other.repo = new.repo and other.default_branch <> new.default_branch) then
        insert into public.landed_commits (repo, commit_sha)
        select held.repo, held.sha from public.branch_commits held
        where held.repo = new.repo and held.branch = ` + name + ` and held.on_branch and not held.on_default_branch
        union
        select lower(run_row.repo), run_row.head_sha from public.delivery_runs run_row
        where lower(run_row.repo) = new.repo and run_row.head_branch = ` + name + ` and run_row.words_unread;
    end if;
`
}

// LandedCommitsMigrations renders the marks of the commits that reach the default branch of their repository. A row that was
// stored before its commit had a pull request or stood on that branch counts as unread, and nothing else stamps it again
// once the commit lands. settle_landed_commit does, and answers false where a write is still open that cannot have seen the
// landing: such a write holds the shared lock that every stamp takes on its commit before it looks. The function only tries
// that lock, and once it has it, holds it alone until its transaction ends. Without it, a first head of the commit could
// take the lock and a row of the commit while the landing stamps, and then wait for a row that the landing holds, as the
// landing waits for its row. It answers false as well where another write holds a row of the commit for longer than
// landedRowWait, and while the name of the repository's default branch is being written: that write cannot see a commit
// whose record is still open, and the record cannot see the new name.
func LandedCommitsMigrations() ([]RowSecurityMigration, error) {
	stamps, err := repositoryEventRegistry.stampLandedRowsSQL("v_landed")
	if err != nil {
		return nil, err
	}
	return []RowSecurityMigration{{
		Name: commitsOfDefaultBranch,
		Up: `-- A commit keeps that it has reached the default branch. The triggers of the landed commits set it (20261230220012).
set local lock_timeout = '500ms';
alter table public.branch_commits add column on_default_branch boolean not null default false;
` + readerColumnGrantsSQL("    grant select (on_default_branch) on public.branch_commits to dispatch_reader;\n"),
		Down: `set local lock_timeout = '500ms';
alter table public.branch_commits drop column on_default_branch;
` + forgetsVersion(commitsOfDefaultBranch),
	}, {
		Name: landedCommits,
		Up: `-- A row that knows only a commit counts as unread while Dispatch knows neither a pull request of the commit nor that it is on
-- the default branch. Each way by which a commit gets there leaves a mark, and a worker then stamps the rows of the commit.
set local lock_timeout = '500ms';
` + lockAtOnce("share row exclusive", landingTables) + `create table public.landed_commits (
    id bigint generated always as identity primary key,
    repo text not null,
    commit_sha text not null
);
create index landed_commits_commit on public.landed_commits (repo, commit_sha);
alter table only public.landed_commits enable row level security;
create policy dispatch_row_security on public.landed_commits to dispatch_app using (false) with check (false);
create policy dispatch_other_roles on public.landed_commits using (not (select public.dispatch_request_role() or current_user = 'dispatch_open'));
revoke all on public.landed_commits from public, dispatch_app, dispatch_row_limited;
` + readerColumnGrantsSQL("    grant select (id, repo, commit_sha) on public.landed_commits to dispatch_reader;\n") + `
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

create function public.branch_commits_default() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if new.on_branch and not new.on_default_branch then
        new.on_default_branch := ` + namesDefaultBranch("new.repo", "new.branch") + `;
    end if;
    return new;
end $$;
create trigger branch_commits_default before insert or update of on_branch on public.branch_commits
    for each row execute function public.branch_commits_default();

create function public.branch_commits_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if tg_op = 'INSERT' or not old.on_branch or new.on_default_branch and not old.on_default_branch then
        insert into public.landed_commits (repo, commit_sha) values (new.repo, new.sha);
    end if;
    return null;
end $$;
create trigger branch_commits_landed after insert or update of on_branch on public.branch_commits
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

create function public.delivery_runs_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    insert into public.landed_commits (repo, commit_sha) values (lower(new.repo), new.head_sha);
    return null;
end $$;
create trigger delivery_runs_landed after insert or update of head_branch, event, head_sha, pr_number on public.delivery_runs
    for each row when (new.words_unread and new.pr_number is null and ` + isRunOfPush("new") + `) execute function public.delivery_runs_landed();

create function public.merge_window_repositories_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
    if new.base_sha <> '' and (tg_op = 'INSERT' or new.base_sha is distinct from old.base_sha) then
        insert into public.landed_commits (repo, commit_sha) values (new.repo, new.base_sha);
    end if;
` + marksOfDefaultBranchSQL("repository_default_branches") + `    return null;
end $$;
create trigger merge_window_repositories_landed after insert or update of default_branch, read_at, base_sha on public.merge_window_repositories
    for each row execute function public.merge_window_repositories_landed();

create function public.repository_default_branches_landed() returns trigger
language plpgsql security definer set search_path = pg_catalog, public, pg_temp as $$
begin
` + marksOfDefaultBranchSQL("merge_window_repositories") + `    return null;
end $$;
create trigger repository_default_branches_landed after insert or update of default_branch, read_at on public.repository_default_branches
    for each row execute function public.repository_default_branches_landed();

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
    if not pg_try_advisory_xact_lock_shared(` + strings.ReplaceAll(RepositoryBranchLockKey, "(repo)", "(p_repo)") + `) then
        return false;
    end if;
    v_landed.repo := p_repo;
    v_landed.commit_sha := p_commit;
    -- The rollback gives back the rows that are locked already.
    begin
        update public.branch_commits held set on_default_branch = true
        where held.repo = p_repo and held.sha = p_commit and held.on_branch and not held.on_default_branch
            and ` + namesDefaultBranch("held.repo", "held.branch") + `;
` + stamps + `        delete from public.landed_commits m where m.id = any(v_ids);
    exception when lock_not_available then
        return false;
    end;
    return true;
end $$;

revoke all on function
    public.landed_commits_notify(),
    public.branch_commits_default(),
    public.branch_commits_landed(),
    public.ci_workflow_runs_landed(),
    public.delivery_runs_landed(),
    public.merge_window_repositories_landed(),
    public.repository_default_branches_landed(),
    public.settle_landed_commit(text, text)
from public, dispatch_app, dispatch_row_limited;
`,
		Down: `set local lock_timeout = '500ms';
` + lockAtOnce("access exclusive", append([]string{"landed_commits"}, landingTables...)) + `drop trigger repository_default_branches_landed on public.repository_default_branches;
drop trigger merge_window_repositories_landed on public.merge_window_repositories;
drop trigger delivery_runs_landed on public.delivery_runs;
drop trigger ci_workflow_runs_landed on public.ci_workflow_runs;
drop trigger branch_commits_landed on public.branch_commits;
drop trigger branch_commits_default on public.branch_commits;
drop function public.settle_landed_commit(text, text);
drop function public.repository_default_branches_landed();
drop function public.merge_window_repositories_landed();
drop function public.delivery_runs_landed();
drop function public.ci_workflow_runs_landed();
drop function public.branch_commits_landed();
drop function public.branch_commits_default();
drop table public.landed_commits;
drop function public.landed_commits_notify();
` + forgetsVersion(landedCommits),
	}}, nil
}
