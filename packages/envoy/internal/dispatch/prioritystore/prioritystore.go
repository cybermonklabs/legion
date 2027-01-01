package prioritystore

import (
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	KindPriority = "priority"
	KindIssue    = "issue"
)

const KindValue = "value"

const RelationAdvances = "advances"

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

type Attributes struct {
	Title       string `json:"title"`
	Description string `json:"description"`
	Owner       string `json:"owner"`
	Rank        string `json:"rank"`
}

func (Attributes) HasSupertag(name string) bool { return name == KindPriority }

type AttributesPatch struct {
	Title       *string `json:"title,omitempty"`
	Description *string `json:"description,omitempty"`
	Owner       *string `json:"owner,omitempty"`
	Rank        *string `json:"rank,omitempty"`
}

type Tuple struct {
	Seq         int64       `json:"seq"`
	FromKind    string      `json:"from_kind"`
	FromID      string      `json:"from_id"`
	Kind        string      `json:"kind"`
	ToKind      string      `json:"to_kind"`
	ToID        string      `json:"to_id"`
	At          time.Time   `json:"at"`
	Who         model.Actor `json:"who"`
	SourceEvent int64       `json:"source_event"`
	Asserted    bool        `json:"asserted"`
}
