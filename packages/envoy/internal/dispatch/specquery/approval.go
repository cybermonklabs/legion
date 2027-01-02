package specquery

import (
	"context"
	"fmt"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EmptyDigest is the digest of the record of an issue that holds no settled node. An issue whose
// node holds no digest reads as this one: no write of its nodes has moved its record from it.
var EmptyDigest = Digest(Record(Query{}))

// DigestSQL is the spec digest of the issue the SQL expression issue names: the newest digest its
// node holds, or EmptyDigest. It reads graph_tuples by that name, so at a cut it reads the
// digest the node held then.
func DigestSQL(issue string) string {
	return `coalesce((select case when t.asserted then t.to_id end from graph_tuples t
		where t.from_kind = '` + graphstore.KindIssue + `' and t.from_id = ` + issue + `
		  and t.kind = '` + ValueDigest + `' and t.to_kind = '` + graphstore.KindValue + `'
		order by t.seq desc limit 1), '` + EmptyDigest + `')`
}

// SettledCriterionSQL is whether the issue the SQL expression issue names holds a settled
// criterion: a criterion of the issue whose newest state is settled. It reads the state from
// graph_tuples by that name, so at a cut it reads the state the criterion held then.
func SettledCriterionSQL(issue string) string {
	return `exists (select 1 from graph_tuples o
		where o.to_kind = '` + graphstore.KindIssue + `' and o.to_id = ` + issue + `
		  and o.kind = '` + graphstore.TupleOfIssue + `' and o.from_kind = '` + graphstore.KindCriterion + `' and o.asserted
		  and (select s.asserted and s.to_id = '` + graphstore.StateSettled + `' from graph_tuples s
		       where s.from_kind = o.from_kind and s.from_id = o.from_id and s.kind = '` + graphstore.AttributeState + `'
		         and s.to_kind = '` + graphstore.KindValue + `'
		       order by s.seq desc limit 1))`
}

// ReadDigest reads the spec digest of issue through q, as DigestSQL gives it.
func ReadDigest(ctx context.Context, q store.Queryer, issue string) (string, error) {
	var digest string
	if err := q.QueryRow(ctx, `select `+DigestSQL(`$1::text`), issue).Scan(&digest); err != nil {
		return "", fmt.Errorf("read the spec digest of %s: %w", issue, err)
	}
	return digest, nil
}
