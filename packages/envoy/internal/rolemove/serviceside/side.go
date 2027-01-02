// Package serviceside is the role service's side of a move: the streams of role mail, the leases and the outcomes of the
// sends. It also has the two stores of the groups' records.
//
// It asks the leader of each stream, and keeps no watch and no consumer. A reading goes on from where the last one ended.
// "No message found" is what a former leader says too, and a leader that cannot read a block of messages says it of all
// that lies behind. So a reading looks for what the mover wrote last, and asks for each message of the leader's list that
// it does not have. It names the ones that the leader cannot read, and leaves out none but those that came after the list.
package serviceside

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/rolemove"
	"github.com/sjawhar/envoy/internal/rolemove/atleader"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	atOnce     = 16
	reachWait  = 10 * time.Second
	leasesKeep = 3

	leaseSubjects   = "$KV." + bus.RoleLeasesBucket + "."
	outcomeSubjects = "$KV." + bus.RoleOutcomesBucket + "."
)

// Side is the role service's side for one group. Its writes may run at once, and its readings run one after the other.
type Side struct {
	group    contracts.CutoffGroup
	stores   atleader.Request
	log      atleader.Request
	ended    atleader.Stream
	private  func(context.Context) ([]string, error)
	dispatch string
	now      func() time.Time

	mu     sync.Mutex
	mail   [topology.RoleMailStreams]*shelf
	noted  *outcomes
	leases *shelf
}

var _ rolemove.Side = (*Side)(nil)

// New is the role service's side on the servers that stores is connected to. log is a connection to the servers with the
// listeners' log, where EndUnread tells people. The caller closes both, and the side itself has nothing to close. Without
// a name for Dispatch, a reading that finds a message of Dispatch's is an error.
func New(ctx context.Context, stores, log *nats.Conn, options rolemove.SideOptions) (*Side, error) {
	if err := reach(ctx, stores, log); err != nil {
		return nil, err
	}
	return newSide(atleader.On(stores), atleader.On(log), options)
}

func reach(ctx context.Context, conns ...*nats.Conn) error {
	ctx, cancel := context.WithTimeout(ctx, reachWait)
	defer cancel()
	for _, conn := range conns {
		if err := conn.FlushWithContext(ctx); err != nil {
			return fmt.Errorf("serviceside: %w", err)
		}
	}
	return nil
}

func newSide(stores, log atleader.Request, options rolemove.SideOptions) (*Side, error) {
	switch {
	case options.Group != contracts.CutoffSmall && options.Group != contracts.CutoffRest:
		return nil, fmt.Errorf("serviceside: %q is no group of roles", options.Group)
	case options.Private == nil || options.Now == nil:
		return nil, errors.New("serviceside: the private projects and a clock are needed")
	}
	s := &Side{
		group: options.Group, stores: stores, log: log, private: options.Private, dispatch: options.Dispatch, now: options.Now,
		ended:  atleader.Stream{Request: stores, Name: "KV_" + bus.RoleOutcomesBucket},
		leases: newShelf(atleader.Stream{Request: stores, Name: "KV_" + bus.RoleLeasesBucket}, leaseSubjects, leasesKeep),
	}
	s.noted = newOutcomes(s.ended)
	for n := range topology.RoleMailStreams {
		s.mail[n] = newShelf(atleader.Stream{Request: stores, Name: n.Name()}, n.Prefix(), 1)
	}
	return s, nil
}

type question struct {
	group contracts.CutoffGroup
	small map[string]bool
	after map[rolemove.Store]uint64
}

func (q question) asks(role rolelease.Role) bool {
	return q.small[role.Key()] == (q.group == contracts.CutoffSmall)
}

func ofSide(at rolemove.Store) bool {
	return at.Kind == rolemove.StoreMailbox && int(at.Number) < int(topology.RoleMailStreams) || at == rolemove.Store{Kind: rolemove.StoreLeases}
}

// Read says what role mail and the leases hold of the group. A reading that its time cuts off goes on in the next.
//
// A copy that nobody can read has the number 1, since its own is unknown: an end that names a lower number still counts
// for the copy (rolelease.Outcome.EndFor). An outcome that nobody can read counts as none. Its message goes along then
// and can come twice, and else the group would stand still until the value is gone.
//
// The outcomes are read after the mail of every stream: the service notes an end before it deletes the copy, so the other
// way round both could fall between the two and nothing would show of it. Each is asked for once. Later readings take in
// what the store has written since. One that has left the store counts as none from then on, as it does for a service
// that looks for it: under its name a sender can send again, and a remembered end would pass over that message.
func (s *Side) Read(ctx context.Context, request rolemove.ReadRequest) rolemove.SideRead {
	s.mu.Lock()
	defer s.mu.Unlock()
	read, err := s.read(ctx, request)
	if err == nil {
		read.State = rolemove.ReadFound
		return read
	}
	read = rolemove.SideRead{State: rolemove.ReadUnknown, Cause: err.Error()}
	if atleader.NoStream(err) {
		read.State = rolemove.ReadMissing
	}
	return read
}

func (s *Side) read(ctx context.Context, request rolemove.ReadRequest) (read rolemove.SideRead, err error) {
	q := question{group: s.group, small: map[string]bool{}, after: map[rolemove.Store]uint64{}}
	for _, key := range request.Small {
		q.small[key] = true
	}
	for _, own := range request.After {
		if !ofSide(own.Store) {
			return read, fmt.Errorf("the request names a cutoff that the role service's side does not have: %+v", own.Store)
		}
		q.after[own.Store] = own.Revision
	}
	var mail [topology.RoleMailStreams]mailRead
	var holders rolemove.CutoffRead
	reads, reading := errgroup.WithContext(ctx)
	for n := range topology.RoleMailStreams {
		reads.Go(func() (err error) {
			mail[n], err = s.readMail(reading, n, q)
			return err
		})
	}
	reads.Go(func() (err error) {
		holders, read.Holders, err = s.readLeases(reading, q)
		return err
	})
	if err := reads.Wait(); err != nil {
		return read, err
	}
	if read.Ended, err = s.outcomesOf(ctx, mail[:], request.Sent); err != nil {
		return read, err
	}
	for _, m := range mail {
		read.Cutoffs = append(read.Cutoffs, m.cutoff)
		read.Positions = append(read.Positions, m.position)
		read.Messages = append(read.Messages, m.messages...)
		read.Unreadable = append(read.Unreadable, m.unreadable...)
	}
	read.Cutoffs = append(read.Cutoffs, holders)
	slices.SortFunc(read.Messages, func(a, b rolemove.Message) int {
		if order := a.First.Compare(b.First); order != 0 {
			return order
		}
		if a.Store.Number != b.Store.Number {
			return int(a.Store.Number) - int(b.Store.Number)
		}
		return int(int64(a.Sequence) - int64(b.Sequence))
	})
	return read, nil
}
