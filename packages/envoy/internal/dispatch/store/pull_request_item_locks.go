package store

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
)

// PullRequestHeadLockKeyOf is the deployed link-read key of the raw repository spelling, in lower case.
func PullRequestHeadLockKeyOf(repo string) string {
	return `hashtextextended('pull-request-link-read:' || lower(` + repo + `) || '#' || number::text, 0)`
}

func newItemLockKeysSQL(items, given string) string {
	return fmt.Sprintf(`with items as materialized (%s), given as materialized (%s), vias as materialized (
		select repo, number, read_via from given where read_via <> ''
		union
		select items.repo, items.number, regexp_replace(lower(h.read_via), '\.git$', '') from items
		join public.pull_request_heads h on regexp_replace(lower(h.repo), '\.git$', '') = items.repo and h.number = items.number
		where coalesce(h.read_via, '') <> ''
	), brought as (
		select repo, number, head_sha, head_ref, read_via from given
		union all
		select stored.* from items cross join lateral (
			%s
		) stored(repo, number, head_sha, head_ref, read_via)
		where not exists (select from public.pull_request_items held where held.repo = items.repo and held.number = items.number)
		union all
		select held.repo, held.number, held.head_sha, held.head_ref, vias.read_via from vias
		join public.pull_request_item_heads held on held.repo = vias.repo and held.number = vias.number
	)
	select distinct looked.place, looked.key from (
		select 0 as place, %s as key from items
		where not exists (select from public.pull_request_items held where held.repo = items.repo and held.number = items.number)
		union all
		select 1, %s from brought
		where not exists (select from public.pull_request_item_heads held where held.repo = brought.repo and held.number = brought.number
			and held.head_sha = brought.head_sha and held.read_via = brought.read_via and (brought.head_ref = '' or held.head_ref = brought.head_ref))
	) looked where looked.key is not null order by looked.place, looked.key`, items, given, StoredItemCommitsSQL("items.repo", "items.number"),
		ValueLockKey("pull_request_items", "items.repo || '#' || items.number"), ValueLockKey("pull_request_item_heads", "brought.head_sha"))
}

// NewItemLocksSQL renders the statement that takes those locks. An open transaction that stored a row about a number
// without an item holds the lock on it until it ends, so each wait has a bound: 10 s for a writer whose message comes
// again, or the shorter one that its transaction has already. The statement leaves its bound in force, and
// EndNewItemLocksBound ends it.
func NewItemLocksSQL(items, given string) string {
	return fmt.Sprintf(`with bound as materialized (
		select set_config('lock_timeout', case when current_setting('lock_timeout') = '0' then '10s' else current_setting('lock_timeout') end, true))
	select pg_advisory_xact_lock(%d, missing.key) from bound cross join (%s) missing`, ValueLockNamespace, newItemLockKeysSQL(items, given))
}

// EndNewItemLocksBound has the statements after it wait for locks as the session does.
const EndNewItemLocksBound = `set local lock_timeout to default`

// StoredItemCommitsSQL renders the query of the commits that the heads and former heads of a pull request hold, as its
// item takes them.
func StoredItemCommitsSQL(repo, number string) string {
	return `select distinct ` + repo + `, ` + number + `, lower(stored.head_sha), coalesce(stored.head_ref, ''),
        regexp_replace(lower(coalesce(stored.read_via, '')), '\.git$', '')
    from (
        select h.head_sha, h.head_ref, h.read_via
        from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = ` + repo + ` and h.number = ` + number + `
        union all
        select f.head_sha, null, (
            select h.read_via from public.pull_request_heads h where lower(h.repo) = lower(f.repo) and h.number = f.number limit 1)
        from public.pull_request_former_heads f
        where regexp_replace(lower(f.repo), '\.git$', '') = ` + repo + ` and f.number = ` + number + `
    ) stored
    where stored.head_sha <> '' and (stored.head_ref is not null or not exists (
        select from public.pull_request_heads h
        where regexp_replace(lower(h.repo), '\.git$', '') = ` + repo + ` and h.number = ` + number + ` and lower(h.head_sha) = lower(stored.head_sha)))`
}

var settledItemLocks = NewItemLocksSQL(`select $1::text as repo, $2::integer as number`,
	`select items.repo, items.number, lower(m.head_sha) as head_sha, coalesce(m.head_ref, '') as head_ref,
			regexp_replace(lower(coalesce(m.read_via, '')), '\.git$', '') as read_via
		from items join public.pull_request_item_claim_marks m on m.repo = items.repo and m.number = items.number
		where m.head_sha <> ''`)

// QueueItemSettlement queues the settlement of the marks of pull request number of repo, a name in lower case. The
// settlement stores the item and its commits one by one, so the locks on all of them come ahead.
func QueueItemSettlement(batch *pgx.Batch, repo string, number int) {
	QueueLockWait(batch, "lock the head of the pull request", `select pg_advisory_xact_lock(`+PullRequestHeadLockKeyOf("$1")+`) from (values ($2::bigint)) pr(number)`, repo, number)
	QueueLockWait(batch, "lock the stored heads of the pull request", `select 1 from public.pull_request_heads h
		where regexp_replace(lower(h.repo), '\.git$', '') = $1 and h.number = $2 order by h.repo for no key update`, repo, number)
	QueueExec(batch, "lock the number and the commits of the pull request", settledItemLocks, repo, number)
	batch.Queue(EndNewItemLocksBound)
	QueueLockWait(batch, "settle the marks", `select public.settle_pull_request_item_claim_marks($1, $2)`, repo, number)
}

func probing(source, table, on string) string {
	return source + ` cross join lateral (select t.* from public.` + table + ` t where ` + on + ` offset 0) t`
}

func mergeGroupsOf(moved string) string {
	return `(with recursive reached (repo, head_sha) as (
		(select t.repo, t.head_sha from ` + probing("("+moved+") p", "merge_window_merge_groups", queueBranchPullRequest("t.head_ref")+" = p.number::text and p.repo = lower(t.repo)") + `
		union
		select t.repo, t.head_sha from ` + probing(retainedHeadsOf(moved), "merge_window_merge_groups", itemHeadsOf.On) + `)
		union
		select t.repo, t.head_sha from ` + probing("reached p", "merge_window_merge_groups", groupInFront().On) + `
	) select repo, head_sha from reached)`
}

func retainedHeadsOf(moved string) string {
	return `(` + moved + `) moved join public.pull_request_item_heads p on p.repo = moved.repo and p.number = moved.number`
}

func stagingsOf(moved string) string {
	return `(select t.repo, t.id, t.sha, t.commits from ` + probing("("+moved+") p", "merge_bot_stagings", arrayLists(stagingPullRequests)+" and p.repo = lower(t.repo)") + `
		union
		select t.repo, t.id, t.sha, t.commits from ` + probing(retainedHeadsOf(moved), "merge_bot_stagings", headTargetOf("t.sha", "").On) + `)`
}

// MergeGroupLocksSQL, StagingLocksSQL and RunLocksSQL render the statements that lock the merge groups, then the stagings and
// then the runs that a change of the keys of the pull requests of moved reaches, in the order in which it does.
func MergeGroupLocksSQL(moved string) string {
	return `with reached as materialized (select * from ` + MergeGroupsFromTheFront(mergeGroupsOf(moved)) + ` c)
		select 1 from public.merge_window_merge_groups p join reached c using (repo, head_sha)
		where p.repo = any(array(select repo from reached)) and p.head_sha = any(array(select head_sha from reached))
		order by c.place, p.repo, p.head_sha for update of p`
}

func StagingLocksSQL(moved string) string {
	return `with reached as materialized (select repo, id from ` + stagingsOf(moved) + ` s)
		select 1 from public.merge_bot_stagings p
		where p.repo = any(array(select repo from reached)) and p.id = any(array(select id from reached))
			and exists (select from reached r where r.repo = p.repo and r.id = p.id)
		order by p.repo, p.id for update of p`
}

func RunLocksSQL(moved string) string {
	joins := joinsOfCommit("delivery_runs", "t.head_sha")
	return `with reached as materialized (
			select t.repo, t.run_id from ` + probing("("+moved+") p", "delivery_runs", "p.number = t.pr_number and p.repo = lower(t.repo)") + `
			union
			select t.repo, t.run_id from ` + probing(retainedHeadsOf(moved), "delivery_runs", headTargetOf("t.head_sha", "t.pr_number is null").On) + `
			union
			select t.repo, t.run_id from ` + probing(mergeGroupsOf(moved)+" p", "delivery_runs", joins[0].On) + `
			union
			select t.repo, t.run_id from ` + probing(stagingsOf(moved)+" p", "delivery_runs", joins[1].Lookup+" and "+joins[1].On) + `
		)
		select 1 from public.delivery_runs p
		where p.repo = any(array(select repo from reached)) and p.run_id = any(array(select run_id from reached))
			and exists (select from reached r where r.repo = p.repo and r.run_id = p.run_id)
		order by p.repo, p.run_id for update of p`
}

// NamedPullRequest is a pull request that a stored row names.
type NamedPullRequest struct {
	Repo   string
	Number int
}

// PullRequestsOf are the pull requests numbers of repo.
func PullRequestsOf(repo string, numbers ...int) []NamedPullRequest {
	named := make([]NamedPullRequest, len(numbers))
	for i, number := range numbers {
		named[i] = NamedPullRequest{Repo: repo, Number: number}
	}
	return named
}

// LockItemsOfRows takes the locks that the stamps of rows take on the items of the pull requests and on the commits that
// the rows name, in the order of the items' own writers. Such a writer locks the item and then every stored row about it.
// So a transaction that locks a row about a pull request, or changes one, and then stores another one calls this before
// both: with the item's lock last, each of the two would wait for the other.
func LockItemsOfRows(ctx context.Context, tx pgx.Tx, named []NamedPullRequest, commits ...string) error {
	if len(named) == 0 {
		return nil
	}
	repos, numbers := make([]string, len(named)), make([]int, len(named))
	for i, pr := range named {
		repos[i], numbers[i] = pr.Repo, pr.Number
	}
	commits = slices.DeleteFunc(slices.Clone(commits), func(commit string) bool { return commit == "" })
	batch := &pgx.Batch{}
	QueueLockWait(batch, "lock the names of the pull requests and commits", namesOfRows, repos, numbers, commits)
	QueueLockWait(batch, "lock the items of the pull requests", itemsOfRows, repos, numbers)
	if len(commits) > 0 {
		QueueLockWait(batch, "lock the retained commits", commitsOfRows, repos, commits)
	}
	return tx.SendBatch(ctx, batch).Close()
}

const namedByRows = `select distinct regexp_replace(lower(given.repo), '\.git$', '') as repo, given.number
	from unnest($1::text[], $2::int[]) given(repo, number)`

var namesOfRows = fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, ordered.key) from (
	select distinct place, key from (
		select 0 as place, %s as key from (%s) named
		where not exists (select from public.pull_request_items held where held.repo = named.repo and held.number = named.number)
		union all
		select 1, %s from unnest($3::text[]) commit_sha
	) looked where key is not null order by place, key
) ordered`, ValueLockNamespace, ValueLockKey("pull_request_items", "named.repo || '#' || named.number"), namedByRows,
	ValueLockKey("pull_request_item_heads", "commit_sha"))

const (
	itemsOfRows = `select 1 from public.pull_request_items p join (` + namedByRows + `) named using (repo, number)
		order by p.repo, p.number for key share of p`
	commitsOfRows = `select 1 from public.pull_request_item_heads p
		where p.head_sha = any($2::text[]) and exists (select from unnest($1::text[]) given(repo)
			where p.repo = regexp_replace(lower(given.repo), '\.git$', '')
				or p.read_via <> '' and p.read_via = regexp_replace(lower(given.repo), '\.git$', ''))
		order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share`
)
