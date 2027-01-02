// Package prioritystore is the one place in the tree that writes priorities: what each one holds,
// its place in the order, and which issues advance it. A priority is a node of the graph of kind
// KindPriority, and each of its fields is an attribute, stated by one value tuple. A write goes
// through graphstore.ChangeNode.
//
// The order is that of the ranks, compared byte by byte (collate "C"). RankAt makes a rank between
// two neighbors and holds the lock of the order to the end of its transaction, so two moves at one
// time do not take the same place.
//
// An issue advances a priority through an `advances` relation, and the newest of an issue and a
// priority counts: Retract writes one that is not asserted and deletes none. A removed priority keeps
// its node in StateGone, so no other priority takes its id and SetState can bring it back.
package prioritystore

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	KindPriority = graphstore.KindPriority
	KindIssue    = "issue"
)

const KindValue = "value"

const RelationAdvances = graphstore.TupleAdvances

const (
	VisibilityProject = "project"
	StateLive         = "live"
	StateGone         = "gone"
)

const (
	AttributeTitle       = "title"
	AttributeDescription = "description"
	AttributeOwner       = "owner"
	AttributeRank        = "rank"
	AttributeVisibility  = "visibility"
	AttributeState       = "state"
)

const NoEvent int64 = 0

var (
	ErrNoPriority     = errors.New("no priority of that id")
	ErrPriorityExists = errors.New("a priority of that id is already written")
	ErrRankNeighbor   = errors.New("rank neighbor")
)

type Node struct {
	Kind, ID, Supertag, Visibility, State string
	Attributes                            Attributes
	MadeAt                                time.Time
	MadeBy                                model.Actor
	SourceEvent                           int64
}

type Attributes = graphstore.PriorityAttributes

type AttributesPatch struct {
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	Owner       *string `json:"owner,omitempty"`
	Rank        *string `json:"rank,omitempty"`
}

type Tuple struct {
	Seq              int64
	FromKind, FromID string
	Kind             string
	ToKind, ToID     string
	At               time.Time
	Who              model.Actor
	SourceEvent      int64
	Asserted         bool
}
