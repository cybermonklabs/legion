//go:build testhooks

package advisorystore

import "github.com/jackc/pgx/v5"

func init() {
	taggedHoldRows = []holdRow{
		{"one statement over two rows", func(r timerTest) {
			tx := r.tx()
			var batch pgx.Batch
			var tracked Batch
			item := tracked.Queue(&batch, OwnerLocks(Exclusive, []string{"issue:ACME-1", "project:ACME"}))
			batch.Queue(`select 1`)
			results := tracked.Send(r.ctx, tx, &batch)
			defer func() { _ = results.Close() }()
			rows, err := item.Query(results)
			must(r.t, err)
			if !rows.Next() {
				r.t.Fatalf("owner lock gave no row: %v", rows.Err())
			}
			rows.Close()
			must(r.t, rows.Err())
			r.counts(&OwnerIssue, 1, 0)
			r.counts(&OwnerProject, 1, 0)
			must(r.t, results.Close())
			must(r.t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 1, 1)
			r.counts(&OwnerProject, 1, 1)
		}},
		{"only the granted row starts a hold in a multi-row try", func(r timerTest) {
			holder, tx := r.tx(), r.tx()
			sql, args := ownerWrite(&OwnerIssue, "issue:ACME-1").SQL()
			r.sql(holder, sql, args...)
			r.query(tx, OwnerLocks(Tried, []string{"issue:ACME-1", "project:ACME"}))
			r.counts(&OwnerIssue, 1, 0)
			r.counts(&OwnerProject, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&OwnerIssue, 1, 0)
			r.counts(&OwnerProject, 1, 1)
		}},
		{"a try of several issue ranks refused a key holds each key it took below that key", func(r timerTest) {
			recorded := recordTakes(r.t)
			holder, tx := r.tx(), r.tx()
			rows, err := r.pool.Query(r.ctx, `select p from unnest($1::text[]) p order by hashtext('issue-rank:' || p)::bigint`, []string{"ACME", "BETA"})
			must(r.t, err)
			ordered, err := pgx.CollectRows(rows, pgx.RowTo[string])
			must(r.t, err)
			lower, higher := ordered[0], ordered[1]
			r.sql(holder, `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`, higher)
			rows, err = TryIssueRanks([]string{higher, lower}).Query(r.ctx, tx)
			must(r.t, err)
			refused, err := pgx.CollectOneRow(rows, pgx.RowToAddrOfStructByPos[struct {
				Project string
				Key     int64
			}])
			must(r.t, err)
			if refused.Project != higher {
				r.t.Fatalf("the try was refused %s's key; want %s's, which another transaction holds", refused.Project, higher)
			}
			r.counts(&IssueRank, 1, 0)
			must(r.t, holder.Commit(r.ctx))
			r.take(tx, LockIssueRank(lower))
			r.counts(&IssueRank, 1, 0)
			r.take(tx, LockIssueRank(higher))
			r.counts(&IssueRank, 2, 0)
			must(r.t, tx.Rollback(r.ctx))
			r.counts(&IssueRank, 2, 2)
			if takes := recorded(); len(takes) != 2 || takes[0].Class != IssueRank.Name || takes[1].Class != IssueRank.Name {
				r.t.Errorf("the recorder took %v, want the try of %s and the take of its refused key", takes, IssueRank.Name)
			}
		}},
		{"two spellings of one repository take one link-read key, timed once", func(r timerTest) {
			recorded := recordTakes(r.t)
			tx := r.tx()
			for _, lock := range []Take{
				LockPullRequestLinkRead("Example/Wait", 7),
				LockPullRequestLinkRead("example/wait", 7),
				LockPullRequestLinkReadPairs([]string{"EXAMPLE/WAIT", "example/Wait"}, []int{7, 7}),
			} {
				_, err := lock.Exec(r.ctx, tx)
				must(r.t, err)
			}
			must(r.t, tx.Commit(r.ctx))
			r.counts(&PullRequestLinkRead, 1, 1)
			if takes := recorded(); len(takes) != 1 {
				r.t.Errorf("the recorder took %v, want one take of the one key", takes)
			}
		}},
		{"a shared try after a shared take of its key is skipped", func(r timerTest) {
			recorded := recordTakes(r.t)
			tx := r.tx()
			r.take(tx, LockRepositoryHeadWrites([]string{"example/shared"}))
			r.counts(&RepositoryDefaultBranch, 1, 0)
			granted, err := sharedTry(&RepositoryDefaultBranch, "example/shared", "example/shared").Try(r.ctx, tx)
			must(r.t, err)
			if !granted {
				r.t.Fatal("a shared try of a key its transaction holds shared did not grant")
			}
			r.counts(&RepositoryDefaultBranch, 1, 0)
			must(r.t, tx.Commit(r.ctx))
			r.counts(&RepositoryDefaultBranch, 1, 1)
			if takes := recorded(); len(takes) != 1 || takes[0].Class != RepositoryDefaultBranch.Name {
				r.t.Errorf("the recorder took %v, want the shared take of %s alone", takes, RepositoryDefaultBranch.Name)
			}
		}},
	}
}
