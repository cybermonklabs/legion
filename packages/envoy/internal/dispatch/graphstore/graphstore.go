package graphstore

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	VisibilityProject = "project"
	VisibilityAuthor  = "author"
	StateLive         = "live"
	StateGone         = "gone"
	StateProposed     = "proposed"
	StateSettled      = "settled"
	StateOvertaken    = "overtaken"
)

var (
	nodeStates   = [...]string{StateLive, StateGone, StateProposed, StateSettled, StateOvertaken}
	visibilities = [...]string{VisibilityProject, VisibilityAuthor}
)

func Visibilities() []string { return slices.Clone(visibilities[:]) }

const KindValue = "value"

const NoEvent int64 = 0

const MaxAddressBytes = 1024

func AddressFits(address string) bool { return len(address) <= MaxAddressBytes }

type Node struct {
	Type                  NodeType
	ID, Visibility, State string
	Project               string
	Parties               []string
	Attributes            Attributes
	MadeAt                time.Time
	MadeBy                model.Actor
	SourceEvent           int64
	Restates              bool
	KeepsCause            bool
	Changed               bool
}

// Link is a current tuple without its writer, which a login that holds dispatch_reader alone may
// not look up.
type Link struct {
	FromKind, FromID string
	Kind             string
	ToKind, ToID     string
}

// Followed is an ask, or a comment's thread by its first comment, that a session follows since At.
type Followed struct {
	Kind, ID string
	At       time.Time
}

// Tuple is a link from one node to another, which has a Kind, or a value of a node, which has the
// name of an Attribute in its place and KindValue as its ToKind.
type Tuple struct {
	Seq              int64
	FromKind, FromID string
	Kind             LinkKind
	Attribute        string
	ToKind, ToID     string
	At               time.Time
	Who              model.Actor
	SourceEvent      int64
	LegacySourceSeq  *int64
	Asserted         bool
	Changes          bool
}
