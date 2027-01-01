package roombus

import (
	"errors"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

// ErrOwnerGone says that nothing subscribes to the asked process's owner subject, so that process
// has stopped or has left the bus. A timeout, a refusal and a lost connection are other errors: each
// leaves open that the owner lives.
var ErrOwnerGone = errors.New("roombus: the asked process has no responder on the bus")

// ErrRefused says that the owner was past its bound of waiting queries and did not judge the query.
var ErrRefused = errors.New("roombus: the owner refused the query, past its bound of waiting queries")

// Kind is the last token of a room message's subject.
type Kind string

const (
	KindRelay     Kind = "relay"
	KindSignal    Kind = "signal"
	KindAwareness Kind = "awareness"
	KindQuery     Kind = "query"
	KindOwner     Kind = "owner"
)

var (
	publishedKinds = []Kind{KindRelay, KindSignal, KindAwareness}
	everyKind      = []Kind{KindRelay, KindSignal, KindAwareness, KindQuery, KindOwner}
)

// Relay carries the rows of one committed append: Updates[i] is stored at version First+i, and Head
// is the document's head after the append. With no Updates it announces the head alone.
type Relay struct {
	Room       string   `json:"-"`
	Sender     string   `json:"s"`
	Generation int64    `json:"g"`
	First      uint64   `json:"f,omitempty"`
	Head       uint64   `json:"h"`
	Updates    [][]byte `json:"u,omitempty"`
}

// Change is what a Signal says was committed.
type Change string

const (
	ChangeHead    Change = "head"
	ChangeRemoved Change = "removed"
	ChangeRetired Change = "retired"
	ChangeIssue   Change = "issue"
)

// Signal says that stored state changed. It is a hint to read that state, never the state itself.
// ChangeIssue names an Issue and no Room; the other changes name a Room.
type Signal struct {
	Room       string `json:"-"`
	Sender     string `json:"s"`
	Change     Change `json:"c"`
	Generation int64  `json:"g,omitempty"`
	Head       uint64 `json:"h,omitempty"`
	Issue      string `json:"i,omitempty"`
}

// QueryKind is what a Query asks of each process that holds a room of the document.
type QueryKind string

const (
	QueryHolds QueryKind = "holds"
	QueryShare QueryKind = "share"

	queryProbe QueryKind = "probe"
)

// Query binds a holds question to the ownership fence its asker read, since a question can arrive
// late or more than once. A question with no fence gives up no ownership.
type Query struct {
	ID     string    `json:"id"`
	Sender string    `json:"s"`
	Room   string    `json:"r,omitempty"`
	Kind   QueryKind `json:"k"`
	Owner  string    `json:"o"`
	Fence  int64     `json:"f,omitempty"`
}

// Answer is one process's reply to a Query. The Bus sets ID and Process.
type Answer struct {
	ID          string        `json:"id"`
	Process     string        `json:"p"`
	Holds       bool          `json:"holds,omitempty"`
	HearsRemote bool          `json:"hears_remote,omitempty"`
	Actors      []model.Actor `json:"actors,omitempty"`
	Updates     []byte        `json:"updates,omitempty"`
	TooLarge    bool          `json:"too_large,omitempty"`
}

type wireAnswer struct {
	Answer
	Refused bool `json:"refused,omitempty"`
}
