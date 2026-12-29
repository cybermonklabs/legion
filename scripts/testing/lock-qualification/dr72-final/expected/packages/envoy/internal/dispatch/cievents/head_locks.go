package cievents

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type ciRows struct {
	kinds       []string
	ids         []int64
	repos, shas []string
}

func (r *ciRows) add(kind string, id int64, repo, sha string) {
	r.kinds, r.ids = append(r.kinds, kind), append(r.ids, id)
	r.repos, r.shas = append(r.repos, repo), append(r.shas, sha)
}

func lockHeads(ctx context.Context, tx pgx.Tx, registry *Registry, batch []decoded) error {
	var rows ciRows
	for _, d := range batch {
		if d.err != nil || d.msg.Receipt != nil {
			continue
		}
		rows.addParkedRead(d.msg.Repair)
		if len(registry.Handlers(d.msg.Kind)) > 0 {
			rows.addApplied(d.msg)
		}
	}
	if len(rows.kinds) == 0 {
		return nil
	}
	return lockHeadRows(ctx, tx, rows)
}

func (r *ciRows) addParkedRead(answer *contracts.CIRepair) {
	if answer == nil {
		return
	}
	switch answer.Kind {
	case contracts.GithubCheckRun, contracts.GithubCheckSuite, contracts.GithubWorkflowRun:
		r.add(answer.Kind, answer.ObjectID, clean(answer.Repo), clean(answer.HeadSHA))
	}
}

func (r *ciRows) addApplied(msg Message) {
	switch msg.Kind {
	case contracts.GithubCheckRun:
		if in, err := incomingOf(msg); err == nil {
			r.add(msg.Kind, in.id, in.repo, in.sha)
		}
	case contracts.GithubCheckSuite:
		if in, err := incomingSuiteOf(msg); err == nil {
			r.add(msg.Kind, in.id, in.repo, in.sha)
		}
	case contracts.GithubWorkflowRun:
		if in, err := incomingAttemptOf(msg); err == nil && !in.marker {
			r.add(msg.Kind, in.run, in.repo, in.sha)
		}
	case contracts.GithubWorkflowJob:
		if in, ok, err := jobMessageOf(msg); err == nil && ok {
			r.add(msg.Kind, in.id, in.repo, in.sha)
		}
	case contracts.GithubStatusKind:
		if in, err := incomingStatusOf(msg); err == nil {
			r.add(msg.Kind, 0, in.repo, in.sha)
		}
	}
}

const ciCommits = `with named as materialized (
		select kind, id, lower(repo) as repo, head_sha
		from unnest($1::text[], $2::bigint[], $3::text[], $4::text[]) as n (kind, id, repo, head_sha)
	), objects as materialized (
		select kind, id, repo, head_sha from named where id > 0
		union
		select n.kind, n.id, lower(r.repo), r.head_sha from named n
			join ci_check_runs r on n.kind = 'check_run' and r.check_run_id = n.id
		union
		select n.kind, n.id, lower(s.repo), s.head_sha from named n
			join ci_check_suites s on n.kind = 'check_suite' and s.check_suite_id = n.id
		union
		select n.kind, n.id, lower(w.repo), w.head_sha from named n
			join ci_workflow_runs w on n.kind = 'workflow_run' and w.run_id = n.id
		union
		select n.kind, n.id, lower(j.repo), j.head_sha from named n
			join ci_workflow_jobs j on n.kind = 'workflow_job' and j.job_id = n.id
	), commits as materialized (
		select repo, head_sha from named
		union
		select a.repo, b.head_sha from objects a join objects b on a.kind = b.kind and a.id = b.id
	)
	`

// batchCommitsLock takes the lock on each commit of a batch, as the stamps of its rows do. A first head of a commit takes
// that lock alone and then changes every stored row of the commit, so it comes before the first row.
var batchCommitsLock = ciCommits + fmt.Sprintf(`select pg_advisory_xact_lock_shared(%d, named.key) from (
		select distinct %s as key from commits order by key
	) named`, store.ValueLockNamespace, store.ValueLockKey("pull_request_item_heads", "head_sha"))

func lockHeadRows(ctx context.Context, tx pgx.Tx, rows ciRows) error {
	batch := &pgx.Batch{}
	store.QueueLockWait(batch, "current and former heads", ciCommits+`select 1 from pull_request_heads p join (
			select h.repo, h.number from commits c
				join pull_request_heads h on lower(h.repo) = c.repo and h.head_sha = c.head_sha
			union
			select h.repo, h.number from commits c
				join pull_request_former_heads f on lower(f.repo) = c.repo and f.head_sha = c.head_sha
				join pull_request_heads h on lower(h.repo) = c.repo and h.number = f.number
			union
			select h.repo, h.number from commits c
				join pull_request_heads h on h.read_via is not null and lower(h.read_via) = c.repo and h.head_sha = c.head_sha
			union
			select h.repo, h.number from commits c
				join pull_request_former_heads f on f.head_sha = c.head_sha
				join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number
					and h.read_via is not null and lower(h.read_via) = c.repo
		) held using (repo, number)
		order by p.repo, p.number for key share of p`, rows.kinds, rows.ids, rows.repos, rows.shas)
	store.QueueLockWait(batch, "commits", batchCommitsLock, rows.kinds, rows.ids, rows.repos, rows.shas)
	store.QueueLockWait(batch, "retained heads", ciCommits+`select 1 from pull_request_item_heads p join (
			select i.repo, i.number, i.head_sha, i.head_ref, i.read_via from commits c
				join pull_request_item_heads i on i.repo = `+store.ItemRepositorySQL("c.repo")+` and i.head_sha = c.head_sha
			union
			select i.repo, i.number, i.head_sha, i.head_ref, i.read_via from commits c
				join pull_request_item_heads i on i.read_via <> '' and i.read_via = `+store.ItemRepositorySQL("c.repo")+` and i.head_sha = c.head_sha
		) held using (repo, number, head_sha, head_ref, read_via)
		order by p.repo, p.number, p.head_sha, p.head_ref, p.read_via for key share of p`, rows.kinds, rows.ids, rows.repos, rows.shas)
	store.QueueLockWait(batch, "merge groups", ciCommits+`select 1 from `+store.MergeGroupsFromTheFront("commits")+` c
			join merge_window_merge_groups p using (repo, head_sha)
		order by c.place, p.repo, p.head_sha for key share of p`, rows.kinds, rows.ids, rows.repos, rows.shas)
	store.QueueLockWait(batch, "stagings", ciCommits+`select 1 from commits c
			join merge_bot_stagings p on p.sha = c.head_sha and lower(p.repo) = c.repo
		order by p.repo, p.id for key share of p`, rows.kinds, rows.ids, rows.repos, rows.shas)
	if err := tx.SendBatch(ctx, batch).Close(); err != nil {
		return fmt.Errorf("cievents: lock the pull requests of %d CI rows: %w", len(rows.kinds), err)
	}
	return nil
}
