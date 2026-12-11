package graphstore

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Issue relations are facts out of an issue's node. The dependency projection keeps its
// existing table kind; the graph and every public interface call the relation needs.
const (
	TupleNeeds       = "needs"
	TupleDuplicateOf = "duplicate_of"
	TupleFiledFrom   = "filed_from"
)

// IssueNeeds states or retracts one dependency, at the time of its projection row.
func IssueNeeds(issue, target string, asserted bool, who model.Actor, at time.Time) Tuple {
	return Tuple{
		FromKind: KindIssue, FromID: issue, Kind: TupleNeeds,
		ToKind: KindIssue, ToID: target, Asserted: asserted,
		At: at, Who: who, SourceEvent: NoEvent,
	}
}
