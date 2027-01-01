package delivery

import (
	"context"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// CIWholeRead is one whole-read request: pull request Number of Repo, named in any case, at the
// commit SHA.
type CIWholeRead struct {
	Repo   string
	Number int
	SHA    string
}

// RequestCIWholeReads asks the CI reconcile for a whole read of each of reads in one statement,
// whatever their count, so a caller that asks for several heads adds one statement: it sets each
// request to its commit where the winning row is open and holds that commit as its head, and
// writes nothing elsewhere. Every request raises the row's count of them
// (pull_request_heads.ci_read_whole_asks), also where the row names that commit already, so the end
// of a read that began before the request does not clear it (ClearCIWholeRead). The statement locks
// the rows in one order, so two calls that name the same rows cannot deadlock. With no reads it
// sends nothing.
func RequestCIWholeReads(ctx context.Context, q dbWriter, reads []CIWholeRead) error {
	if len(reads) == 0 {
		return nil
	}
	repos, numbers, shas := make([]string, len(reads)), make([]int64, len(reads)), make([]string, len(reads))
	for i, read := range reads {
		repos[i], numbers[i], shas[i] = read.Repo, int64(read.Number), read.SHA
	}
	if _, err := q.Exec(ctx, `
		with v as (
			select h.repo, h.number, asked.sha
			from unnest($1::text[], $2::bigint[], $3::text[]) as asked(repo, number, sha)
			join pull_request_heads h on lower(h.repo) = lower(asked.repo) and h.number = asked.number
			where h.state = 'open' and h.head_sha = asked.sha and `+HeadWinsItsSpellings+`
			order by h.repo, h.number for no key update of h
		)
		update pull_request_heads h set ci_read_whole_sha = v.sha, ci_read_whole_asks = h.ci_read_whole_asks + 1
		from v where h.repo = v.repo and h.number = v.number`, repos, numbers, shas); err != nil {
		return fmt.Errorf("ask a whole CI read of %s#%d at %s and %d more: %w", reads[0].Repo, reads[0].Number, reads[0].SHA, len(reads)-1, err)
	}
	return nil
}

// ClearCIWholeRead clears the whole-read request of pull request number of repo, named in any
// case, where the winning row's request names sha and the row counts asks requests, the count that
// the caller read before the read that answers the request began. A request that a later head's
// settle set, or one made since for the same commit, stays for the reconcile. It runs in a
// transaction of db's, a savepoint where db is one, and a request it clears owes the refused closes
// of the pull request a close-inputs mark there (owePullRequestInputs).
func ClearCIWholeRead(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, repo string, number int, sha string, asks int64) error {
	tx, err := db.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(context.WithoutCancel(ctx)) }()
	cleared, err := tx.Exec(ctx, `
		update pull_request_heads h set ci_read_whole_sha = null
		where lower(h.repo) = lower($1) and h.number = $2 and h.ci_read_whole_sha = $3 and h.ci_read_whole_asks = $4
		  and `+HeadWinsItsSpellings, repo, number, sha, asks)
	if err != nil {
		return fmt.Errorf("clear the whole CI read of %s#%d at %s: %w", repo, number, sha, err)
	}
	// A close reads the head's pending whole read, so a cleared one can lift a refused close.
	if cleared.RowsAffected() > 0 {
		if err := owePullRequestInputs(ctx, tx, repo, []int{number}); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}
