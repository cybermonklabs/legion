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

func NodeStates() []string { return slices.Clone(nodeStates[:]) }

func Visibilities() []string { return slices.Clone(visibilities[:]) }

const KindValue = "value"

const NoEvent int64 = 0

const MaxAddressBytes = 1024

func AddressFits(address string) bool { return len(address) <= MaxAddressBytes }

type Node struct {
	Kind, ID, Supertag, Visibility, State string
	Project                               string
	Parties                               []string
	Attributes                            Attributes
	MadeAt                                time.Time
	MadeBy                                model.Actor
	SourceEvent                           int64
	Restates                              bool
	KeepsCause                            bool
	Changed                               bool
}

type Tuple struct {
	Seq              int64
	FromKind, FromID string
	Kind             string
	ToKind, ToID     string
	At               time.Time
	Who              model.Actor
	SourceEvent      int64
	LegacySourceSeq  *int64
	Asserted         bool
	Changes          bool
}
