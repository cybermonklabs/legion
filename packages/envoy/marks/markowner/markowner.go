// Package markowner is the loop of an owner of suspended agents: it sets, keeps and ends their marks, and says
// in the owner's record which agent may be frozen and which must start.
//
// The program that owns the agents keeps the record, behind Records. It asks for a change with the methods of
// marks.Agent (Suspend, Start, ReportBack), in the same write as its own fields. It freezes an agent only
// while the record has it as marks.AgentSuspended, and starts each one that the record has as
// marks.AgentStarting. The loop knows nothing of how a program freezes or starts an agent. After a loss of the store
// of marks every agent that slept is starting at once: to start them in batches is the program's part.
//
// # A pass
//
// The loop makes a pass when it starts and every 30 seconds:
//
//  1. It asks which store of marks there is. Where the record names another one, its marks are lost: the loop
//     writes each again under a new id, then the complete key, and then the store's identity into the record.
//     Each of these agents is started. A mark that cannot be written, or a row that cannot be read, holds back
//     the last two alone, and the next pass begins the repair again.
//  2. It looks at the complete key, and writes it again where it does not name the store.
//  3. It looks at the mark and at both answers of each agent that is not at rest.
//  4. It has its reader bring every mark from the first one again, and ends those that no record expects.
//
// It judges what its readers bring between two passes in the same way. It finds a key first, then reads the
// record, and then does what marks.Agent says about the two: with the other order, a paused process of the
// owner could end a mark that its successor has set since.
//
// A value that a server could not give in time says nothing, and after two such looks in a row a pass leaves the
// other keys of that store to the next one, which begins where this one stopped.
//
// # Side by side
//
// In a pass a process works on up to 32 sessions at once, and so it does on those that each reader brings, with
// one act at a time on each session. Any number of processes of one owner may run the loop: each change of a
// record and each write of a key is conditional on what was read.
package markowner

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/marks"
	"github.com/sjawhar/envoy/marks/markstore"
)

// ErrChanged is wrapped by the error of a Save or a SetRightIn whose record is no longer the one that was read.
// After a Save the loop then judges what it had found by the new record.
var ErrChanged = errors.New("the owner's record has changed since it was read")

// Records is the owner's durable record. Its methods are called from many goroutines at once, up to 32 for a pass
// and as many for what each reader brings.
type Records interface {
	// Sessions names each session whose agent is not at rest (marks.Agent.IsAtRest). It may name others.
	Sessions(ctx context.Context) ([]string, error)
	// Load reads the record of the agent that has session. isKnown is false where the owner has no such agent,
	// and the loop then ends a mark that stands for it. A record that could not be read is an error.
	Load(ctx context.Context, session string) (row Row, isKnown bool, err error)
	// RightIn is the identity of the store in which every mark of the record is right, empty at first.
	RightIn(ctx context.Context) (string, error)
	// SetRightIn replaces the identity before with store, or returns ErrChanged where before is not the one
	// that the record holds.
	SetRightIn(ctx context.Context, before, store string) error
}

// Row is the record of one agent as Load read it.
type Row interface {
	Agent() marks.Agent
	// Label is what the agent's mark shows to people: the machine and the title. The loop makes both fit for a
	// mark, which holds a limited length and no control characters.
	Label() (host, title string)
	// Save writes agent in place of what Load read, or returns ErrChanged where the row has changed since, in
	// any field. The loop calls it once at most. why says what the loop found where it starts the agent or
	// gives its suspend up, as "mail: refused: not_owner" or "mark: ended: operator", and is empty otherwise.
	// A program that must act on a new state wakes itself here, and calls Loop.Look only after Save has returned.
	Save(ctx context.Context, agent marks.Agent, why string) error
}

// Keys is the owner's side of the marks and their answers: a markstore.Owner.
type Keys interface {
	Store(ctx context.Context) (string, error)
	Look(ctx context.Context, kind, session string) (markstore.Look, error)
	Changes(ctx context.Context, kind string, wait time.Duration) ([]markstore.Look, error)
	Restart(ctx context.Context) error
	Set(ctx context.Context, store string, at markstore.Look, mark native.Mark) (uint64, error)
	End(ctx context.Context, at markstore.Look, reason string, when time.Time) (uint64, error)
	SetComplete(ctx context.Context, store string, at markstore.Look) (uint64, error)
}

var _ Keys = (*markstore.Owner)(nil)
