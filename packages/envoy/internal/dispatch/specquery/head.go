package specquery

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func init() { graphstore.OnConversationWritten(Advance) }

// The two values of an issue's node that hold its spec revision and the digest of its record.
const (
	ValueRevision = "spec_revision"
	ValueDigest   = "spec_digest"
)

// writer is who the revision and digest values name: the store advances them, not a person.
var writer = model.Actor{Kind: "system", ID: "dispatch-spec-query"}

// Head is what an issue's node holds of its spec query: the spec revision, and the digest of the
// record that the last write that changed the digest left.
type Head struct {
	Issue, Digest string
	Revision      int64
}

// headSQL reads the newest spec_revision and spec_digest values of the issue node $1, each through
// the out-direction index of the tuple log (graph_tuples_values).
var headSQL = `select ` + newestValue(ValueRevision) + `, ` + newestValue(ValueDigest)

func newestValue(name string) string {
	return `(select case when t.asserted then t.to_id end from graph_tuples t
		where t.from_kind = '` + graphstore.KindIssue + `' and t.from_id = $1::text
		  and t.kind = '` + name + `' and t.to_kind = '` + graphstore.KindValue + `'
		order by t.seq desc limit 1)`
}

// ReadHead reads the issue's head through q, and false where no write of a requirement or a check
// of the issue has written its digest.
func ReadHead(ctx context.Context, q store.Queryer, issue string) (Head, bool, error) {
	head := Head{Issue: issue}
	var revision, digest *string
	if err := q.QueryRow(ctx, headSQL, issue).Scan(&revision, &digest); err != nil {
		return head, false, fmt.Errorf("read the spec revision and digest of %s: %w", issue, err)
	}
	if revision != nil {
		parsed, err := strconv.ParseInt(*revision, 10, 64)
		if err != nil {
			return head, false, fmt.Errorf("read the spec revision of %s: %w", issue, err)
		}
		head.Revision = parsed
	}
	if digest == nil {
		return head, false, nil
	}
	head.Digest = *digest
	return head, true, nil
}

// Advance advances the spec revision of each issue of issues in tx, the transaction of a write of
// the issue's requirements or checks; the store's common writer runs it after every write of
// either kind (graphstore.OnConversationWritten), once that write holds the row of each issue's
// node. It appends the revision after the one the node holds. Where the write touched a node
// settled before it or after it, or the node holds no digest yet, it reads the issue's query and
// appends the digest of its record where that is not the digest the node holds: the record holds
// settled nodes alone, so no other write changes it. The query is read only once the row is held,
// so a writer that waits for it reads what the writer before it committed, and no two writes of an
// issue's nodes take one revision. It runs under READ COMMITTED, whose each statement reads what
// committed before it began.
func Advance(ctx context.Context, tx pgx.Tx, issues []graphstore.WrittenIssue) error {
	at := time.Now().UTC()
	var tuples []graphstore.Tuple
	for _, issue := range issues {
		head, held, err := ReadHead(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		tuples = append(tuples, value(issue.Key, ValueRevision, strconv.FormatInt(head.Revision+1, 10), at))
		if held && !issue.Settled {
			continue
		}
		digest, err := recordDigest(ctx, tx, issue.Key)
		if err != nil {
			return err
		}
		if !held || digest != head.Digest {
			tuples = append(tuples, value(issue.Key, ValueDigest, digest, at))
		}
	}
	if err := graphstore.Write(ctx, tx, nil, tuples); err != nil {
		return fmt.Errorf("advance the spec revisions of %v: %w", issues, err)
	}
	return nil
}

// recordDigest reads the issue's query through q and answers the digest of its record.
func recordDigest(ctx context.Context, q store.Queryer, issue string) (string, error) {
	query, err := Read(ctx, q, issue)
	if err != nil {
		return "", err
	}
	return Digest(Record(query)), nil
}

func value(issue, name, stated string, at time.Time) graphstore.Tuple {
	return graphstore.Tuple{
		FromKind: graphstore.KindIssue, FromID: issue, Kind: name, ToKind: graphstore.KindValue, ToID: stated,
		At: at, Who: writer, SourceEvent: graphstore.NoEvent, Asserted: true,
	}
}

var nodeIssuesSQL = `
	select distinct o.to_id
	from graph_tuples o
	join issues i on i.key = o.to_id
	where o.to_kind = '` + graphstore.KindIssue + `' and o.kind = '` + graphstore.TupleOfIssue + `'
	  and o.from_kind in ('` + graphstore.KindRequirement + `', '` + graphstore.KindCheck + `')
	order by 1`

// Reconcile brings the head of each issue that holds a requirement or a check to the issue's
// record, each issue in a transaction of its own: it writes the revision and digest of an issue
// whose node holds none, and advances by one the revision of a head whose digest is not the
// record's, as Advance does. A server of a release before Advance leaves both, by a write before
// this release deployed or during its roll, so its caller runs it only once no such server
// serves. It answers the issues whose heads it wrote, and leaves every other head as it stands.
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
		changed, err := reconcileHead(ctx, pool, issue)
		switch {
		case err != nil:
			failed = append(failed, err)
		case changed:
			reconciled = append(reconciled, issue)
		}
	}
	return reconciled, errors.Join(failed...)
}

// reconcileHead takes the issue's owner lock, in the opening of its turn, then its node's row, then
// reads its head and its query: the order every writer of the issue's nodes takes them in.
func reconcileHead(ctx context.Context, pool *store.Pool, issue string) (bool, error) {
	tx, err := pool.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) error {
		return store.LockOwner(ctx, tx, store.IssueOwner(issue))
	})
	if err != nil {
		return false, fmt.Errorf("lock the issue %s for its spec revision: %w", issue, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := graphstore.TakeIssueNodes(ctx, tx, []string{issue}); err != nil {
		return false, err
	}
	head, held, err := ReadHead(ctx, tx, issue)
	if err != nil {
		return false, err
	}
	digest, err := recordDigest(ctx, tx, issue)
	if err != nil || held && digest == head.Digest {
		return false, err
	}
	at := time.Now().UTC()
	tuples := []graphstore.Tuple{
		value(issue, ValueRevision, strconv.FormatInt(head.Revision+1, 10), at),
		value(issue, ValueDigest, digest, at),
	}
	if err := graphstore.Write(ctx, tx, nil, tuples); err != nil {
		return false, fmt.Errorf("advance the spec revision of %s: %w", issue, err)
	}
	if err := tx.Commit(ctx); err != nil {
		return false, fmt.Errorf("commit the spec revision of %s: %w", issue, err)
	}
	return true, nil
}
