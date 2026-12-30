package specquery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// Head is an issue's row of spec_query_heads: the revision of its spec query, the digest of the
// record the last write of its requirement and check nodes left, the definition that digest
// follows, and when that write was made.
type Head struct {
	Issue, Digest, Definition string
	Revision                  int64
	ChangedAt                 time.Time
}

// ReadHead reads the issue's head through q, and false where no write of a requirement or a check
// of the issue has made one.
func ReadHead(ctx context.Context, q store.Queryer, issue string) (Head, bool, error) {
	head := Head{Issue: issue}
	err := q.QueryRow(ctx, `select revision, digest, definition, changed_at from spec_query_heads where issue_key = $1`, issue).
		Scan(&head.Revision, &head.Digest, &head.Definition, &head.ChangedAt)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return head, false, nil
	case err != nil:
		return head, false, fmt.Errorf("read the spec query head of %s: %w", issue, err)
	}
	head.ChangedAt = head.ChangedAt.UTC()
	return head, true, nil
}

const issuesOfSQL = `
	select distinct named.to_id
	from unnest($1::text[], $2::text[]) as written(kind, id)
	cross join lateral (
		select n.to_id from graph_tuples n
		where n.from_kind = written.kind and n.from_id = written.id and n.kind = 'of_issue'
		  and n.to_kind = 'issue' and n.asserted
		order by n.seq desc
		limit 1
	) named
	order by 1`

const headsMadeSQL = `
	insert into spec_query_heads (issue_key, revision, digest, definition, changed_at)
	select key, 0, $2, $3, now() from unnest($1::text[]) as key
	where not exists (select from spec_query_heads h where h.issue_key = key)
	on conflict (issue_key) do nothing`

var headLock = ` for no key update`

const headsAdvancedSQL = `
	update spec_query_heads h
	set revision = h.revision + 1, digest = advanced.digest, definition = $3, changed_at = now()
	from unnest($1::text[], $2::text[]) as advanced(issue_key, digest)
	where h.issue_key = advanced.issue_key`

// Advance advances the head of each issue whose requirements or checks the nodes kinds/ids are, in
// tx, the transaction that wrote them: it makes the head where the issue has none, takes the heads
// in issue order and holds them to the end of tx, then reads each issue's query and stores the
// digest of its record at the next revision. The query is read only once the head is held, so a
// writer that waits for it reads what the writer before it committed, and no two writes of an
// issue's nodes take one revision. It runs under READ COMMITTED, whose each statement reads what
// committed before it began.
func Advance(ctx context.Context, tx pgx.Tx, kinds, ids []string) error {
	rows, err := tx.Query(ctx, issuesOfSQL, kinds, ids)
	if err != nil {
		return fmt.Errorf("read the issues of the requirements and checks a write changed: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("read the issues of the requirements and checks a write changed: %w", err)
	}
	if len(issues) == 0 {
		return nil
	}
	if _, err := tx.Exec(ctx, headsMadeSQL, issues, Digest(nil), Definition); err != nil {
		return fmt.Errorf("make the spec query heads of %v: %w", issues, err)
	}
	if err := takeHeads(ctx, tx, issues); err != nil {
		return err
	}
	digests := make([]string, len(issues))
	for index, issue := range issues {
		query, err := Read(ctx, tx, issue)
		if err != nil {
			return err
		}
		digests[index] = Digest(Record(query))
	}
	if _, err := tx.Exec(ctx, headsAdvancedSQL, issues, digests, Definition); err != nil {
		return fmt.Errorf("advance the spec query heads of %v: %w", issues, err)
	}
	return nil
}

func takeHeads(ctx context.Context, tx pgx.Tx, issues []string) error {
	if err := store.ExecLockWait(ctx, tx, `select from spec_query_heads where issue_key = any($1) order by issue_key`+headLock, issues); err != nil {
		return fmt.Errorf("take the spec query heads of %v: %w", issues, err)
	}
	return nil
}

const nodeIssuesSQL = `
	select distinct o.to_id
	from graph_tuples o
	join issues i on i.key = o.to_id
	where o.to_kind = 'issue' and o.kind = 'of_issue'
	  and o.from_kind in ('` + kindRequirement + `', '` + kindCheck + `')
	order by 1`

// Reconcile brings the head of each issue that holds a requirement or a check to the issue's
// record, each issue in a transaction of its own: it makes the head of an issue that has none, and
// advances by one the head whose digest or definition is not the record's, as Advance does. A
// server of a release before Advance leaves both, by a write before this release deployed or
// during its roll, so its caller runs it only once no such server serves. It answers the issues
// whose heads it made or advanced, and leaves every other head as it stands.
func Reconcile(ctx context.Context, pool *store.Pool) ([]string, error) {
	rows, err := pool.Query(ctx, nodeIssuesSQL)
	if err != nil {
		return nil, fmt.Errorf("read the issues that hold a requirement or a check: %w", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the issues that hold a requirement or a check: %w", err)
	}
	var reconciled []string
	var failed []error
	for _, issue := range issues {
		if err := ctx.Err(); err != nil {
			return reconciled, errors.Join(append(failed, err)...)
		}
		var changed bool
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) (err error) {
			changed, err = reconcileHead(ctx, tx, issue)
			return err
		})
		switch {
		case err != nil:
			failed = append(failed, err)
		case changed:
			reconciled = append(reconciled, issue)
		}
	}
	return reconciled, errors.Join(failed...)
}

func reconcileHead(ctx context.Context, tx pgx.Tx, issue string) (bool, error) {
	issues := []string{issue}
	made, err := tx.Exec(ctx, headsMadeSQL, issues, Digest(nil), Definition)
	if err != nil {
		return false, fmt.Errorf("make the spec query head of %s: %w", issue, err)
	}
	if err := takeHeads(ctx, tx, issues); err != nil {
		return false, err
	}
	head, _, err := ReadHead(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	query, err := Read(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	digest := Digest(Record(query))
	if made.RowsAffected() == 0 && head.Digest == digest && head.Definition == Definition {
		return false, nil
	}
	if _, err := tx.Exec(ctx, headsAdvancedSQL, issues, []string{digest}, Definition); err != nil {
		return false, fmt.Errorf("advance the spec query head of %s: %w", issue, err)
	}
	return true, nil
}
