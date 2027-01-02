package specquery

import (
	"context"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// EmptyDigest is the digest of the record of an issue that holds no settled node. An issue whose
// node holds no digest reads as this one: no write of its nodes has moved its record from it.
var EmptyDigest = Digest(Record(Query{}))

// Fact is what an approval of an issue's spec document is read against beside the document's
// versions: the issue's spec digest now (DigestSQL) and whether the issue holds a settled criterion
// (SettledCriterionSQL).
type Fact struct {
	Digest           string
	SettledCriterion bool
}

// ChangedSince is whether the spec of an issue changed after an approval of its spec document given
// for the spec digest approved, now being the issue's Fact: approved names another digest, or it is
// nil, as it is for every approval before spec digests, and the issue holds a settled criterion. It
// is the one rule that every reader of whether such an approval is current asks.
func ChangedSince(approved *string, now Fact) bool {
	if approved == nil {
		return now.SettledCriterion
	}
	return *approved != now.Digest
}

// ApprovalCurrent is whether review approves its document as it stands: an approval of latest, the
// document's newest version, of a document not retired, and, for an issue's spec document (held, spec
// its issue's Fact), one the spec has not changed since (ChangedSince).
func ApprovalCurrent(review model.ArtifactReview, latest int, retired bool, spec Fact, held bool) bool {
	return review.State == "approved" && review.Version == latest && !retired && !(held && ChangedSince(review.SpecDigest, spec))
}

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

// FactSQL selects the Fact of the issue the SQL expression issue names, as its two columns in order.
func FactSQL(issue string) string {
	return DigestSQL(issue) + `, ` + SettledCriterionSQL(issue)
}

// ReadFact reads the Fact of issue through q.
func ReadFact(ctx context.Context, q store.Queryer, issue string) (Fact, error) {
	var fact Fact
	if err := q.QueryRow(ctx, `select `+FactSQL(`$1::text`), issue).Scan(&fact.Digest, &fact.SettledCriterion); err != nil {
		return Fact{}, fmt.Errorf("read the spec facts of %s: %w", issue, err)
	}
	return fact, nil
}

// SpecDocumentFact reads the Fact of the issue whose spec document artifactID is, and whether it is
// one: a document that is no issue's spec holds none.
func SpecDocumentFact(ctx context.Context, q store.Queryer, artifactID string) (Fact, bool, error) {
	var fact Fact
	var held bool
	err := q.QueryRow(ctx, `select true, `+FactSQL(`a.issue_key`)+` from artifacts a
		where a.id = $1 and a.is_primary and a.issue_key is not null`, artifactID).Scan(&held, &fact.Digest, &fact.SettledCriterion)
	if errors.Is(err, pgx.ErrNoRows) {
		return Fact{}, false, nil
	}
	if err != nil {
		return Fact{}, false, fmt.Errorf("read the spec facts of the document %s: %w", artifactID, err)
	}
	return fact, held, nil
}
