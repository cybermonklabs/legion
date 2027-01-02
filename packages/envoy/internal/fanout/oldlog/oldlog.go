// Package oldlog gives the sessions of one slice that are behind the mail that the old log owes them,
// beside the slice's main reading. See README.md for its rules.
package oldlog

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/fanout/logread"
	"github.com/sjawhar/envoy/internal/fanout/look"
	"github.com/sjawhar/envoy/internal/fanout/route"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// ErrLogChanged ends Run once the log is another one than the marks name, which needs a new claim.
var ErrLogChanged = errors.New("oldlog: the log has a new identity")

// Config names a slice and its log, and sets the bounds, each zero one to its default.
type Config struct {
	Slice int
	// LogID is the log's complete present identity, "<stream>.<loss>", under which every mark counts.
	LogID string
	// HubBlocks is how many old blocks a second the whole hub may read, in equal parts for the slices: 4.
	HubBlocks float64
	// BlockBytes is the size of one block of the log: 8 MiB.
	BlockBytes int
	// JoinDistance is how far above a running pass's place a session's mail may start for it to join: 10,000.
	JoinDistance uint64
	// Unwritten is how many read but unwritten copies make a session leave the pass: 1,000.
	Unwritten int
	// MarkEvery is the least time between two writes of one session's mark: 1 min.
	MarkEvery time.Duration
	// RetryEvery is the wait before a failed read, judgement or walk is tried again: 1 s.
	RetryEvery time.Duration
	Clock      clock.Clock
}

func (c Config) withDefaults() Config {
	if c.HubBlocks <= 0 {
		c.HubBlocks = 4
	}
	if c.BlockBytes <= 0 {
		c.BlockBytes = 8 << 20
	}
	if c.JoinDistance == 0 {
		c.JoinDistance = 10000
	}
	if c.Unwritten <= 0 {
		c.Unwritten = 1000
	}
	if c.MarkEvery <= 0 {
		c.MarkEvery = time.Minute
	}
	if c.RetryEvery <= 0 {
		c.RetryEvery = time.Second
	}
	if c.Clock == nil {
		c.Clock = clock.Real()
	}
	return c
}

// Reader reads the log in order from its start; *logread.Reader is one.
type Reader interface {
	Next(ctx context.Context) (route.Message, error)
	Close() error
}

// Slice takes what the pass finds; *slice.Runner is one. The pass's own goroutines make all four calls.
type Slice interface {
	// Read takes each message that the pass reads, before any copy of it, and must not block: the slice
	// compares its number and stored time with the log again.
	Read(m route.Message)
	// Owed queues every copy that one message owes a session, and must not block. It gets none for a message of
	// which no copy can be made, in whose place the slice tells the session. The calls for a session
	// come in the log's order. done runs once: with nil when each of those copies has its stored row, and
	// with an error when the slice gave the message back, after which only a Join of a later turn counts.
	Owed(session string, turn uint64, m route.Message, copies []route.Copy, done func(error))
	// CaughtUp says that the session was handed everything it is owed through log number through. joined is
	// true once the slice gives it its mail live from there; otherwise read is how far the slice has read,
	// and the pass goes on to it before it asks again. An error means that the turn is over.
	CaughtUp(ctx context.Context, session string, turn, through uint64) (joined bool, read uint64, err error)
	// Reached is the log number up to which the slice has read. It must not block.
	Reached() uint64
	// RewriteBehind stores a session's mark on the slice's claim and returns once it stands.
	RewriteBehind(ctx context.Context, session string, mark native.FanoutBehind) error
}

// OwnMail reads, at the log's leader, the mail on a new session's own names from below its first list;
// *slice.OwnMail is one. One goroutine of the pass makes all three calls.
type OwnMail interface {
	// Search begins at the session's own messages below a number. What it returns gives the number of the first one
	// at or above from, and 0 for none, and says how many numbers of the log the leader went through to find it. It
	// gives a number also where the message has ended since it was found.
	Search(session string, below uint64) func(ctx context.Context, from uint64) (seq, passed uint64, err error)
	// Message reads a message by its number, with nats.ErrMsgNotFound only where none stands there.
	Message(ctx context.Context, seq uint64) (route.Message, error)
	// First is the identity of the log's stream, and its first number.
	First(ctx context.Context) (stream string, first uint64, err error)
}

// History reads the list entries that counted at an old number of the log.
type History interface {
	// At returns each entry that route needs to judge the session's mail from mark.LogSeq on: the session's
	// own, which the mark holds, those of every name whose replacement chain can lead to it, and those of the
	// names to which its own handover leads. Each one's Seq is the number from which it counts. Entries above
	// mark.LogSeq are not needed: the pass reads them.
	At(ctx context.Context, session string, mark native.FanoutBehind) ([]route.ListEntry, error)
}

// Dependencies are what a pass works with. All of them are required but Routing.
type Dependencies struct {
	// Open sets the slice's old-log reader back to from: logread.OpenDurable on topology.FanoutOldLogReaderName.
	Open func(ctx context.Context, from uint64) (Reader, error)
	// StoredAt reads at the log's leader when it stored a message: logread.StoredAt.
	StoredAt func(ctx context.Context, seq uint64) (time.Time, error)
	Lists    route.ListDecoder
	Visible  route.Visibility
	Routing  []route.Option
	History  History
	Own      OwnMail
	Slice    Slice
	// RightsReadable reports whether the list of private projects can be read. It must not block.
	RightsReadable func() bool
	// Lost tells that the log no longer holds a part of what a session is owed; the Runner's Lost is one. The
	// pass drops the session, and a Join of a later turn brings it back once the loss is dealt with.
	Lost func(session string, turn uint64, hole *logread.Hole)
}

// Values are what the pass knows of the sessions that are behind.
type Values struct {
	// Late is the stored time of the oldest message that a session may still be owed, in nanoseconds since 1970,
	// zero for none, so that its reader counts the age by the log's clock. It leaves out mail that waited for an
	// absent session and mail that the mailbox refuses.
	Late int64
	// Behind counts the sessions that are not yet served, and OnPass those of them on the running pass.
	Behind, OnPass int
	// Passes and Blocks count the passes begun and the log blocks charged to the budget since New.
	Passes, Blocks uint64
}

// Pass serves the sessions of one slice that are behind, with at most one reading of the old log at a time.
type Pass struct {
	cfg    Config
	d      Dependencies
	stream string
	pace   *pace
	wake   chan struct{}
	ownDue chan struct{}

	mu       sync.Mutex
	sessions map[string]*session
	arrived  []*session
	ownTurns uint64
	readSeq  uint64
	readAt   int64
	passes   uint64
	blocks   uint64
}

// New prepares the old-log passes of one slice. It reads nothing.
func New(cfg Config, d Dependencies) *Pass {
	cfg = cfg.withDefaults()
	log, _ := look.ParseIdentity(cfg.LogID)
	return &Pass{cfg: cfg, d: d, stream: log.Stream, pace: newPace(cfg), wake: make(chan struct{}, 1), ownDue: make(chan struct{}, 1), sessions: make(map[string]*session)}
}

// Join brings a session that is behind, or brings it again: its mail starts at mark.LogSeq, which counts
// under the log's present identity. It is made for the slice's Marked call, runs on that goroutine and
// does not block. A later turn replaces an earlier one, and an earlier turn does nothing.
func (p *Pass) Join(name string, mark native.FanoutBehind, turn uint64) error {
	switch {
	case name == "" || topology.FanoutSliceOf(name) != p.cfg.Slice:
		return fmt.Errorf("oldlog: session %q is not of slice %d", name, p.cfg.Slice)
	case mark.LogSeq == 0:
		return errors.New("oldlog: a mark names no log number")
	case mark.LogID != p.cfg.LogID:
		return fmt.Errorf("oldlog: the mark of session %q counts under %q and not under %q", name, mark.LogID, p.cfg.LogID)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if s := p.sessions[name]; s != nil && s.turn >= turn {
		return nil
	}
	s := newSession(name, mark, turn, p.cfg.Clock.Now())
	s.after = p.passes
	p.sessions[name] = s
	p.arrived = append(p.arrived, s)
	p.wakeUp(s)
	return nil
}

// Values can be read from any goroutine.
func (p *Pass) Values() Values {
	p.mu.Lock()
	defer p.mu.Unlock()
	v := Values{Behind: len(p.sessions), Passes: p.passes, Blocks: p.blocks}
	for _, s := range p.sessions {
		if s.on {
			v.OnPass++
		}
		if at := s.owedSince(p.readSeq, p.readAt); s.late() && at != 0 && (v.Late == 0 || at < v.Late) {
			v.Late = at
		}
	}
	return v
}

func (p *Pass) wakeUp(s *session) {
	due := p.wake
	if s.own {
		due = p.ownDue
	}
	select {
	case due <- struct{}{}:
	default:
	}
}
