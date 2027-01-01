package fanouttest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/topology"
)

// Sets are the servers of a run: those of the log, and those of the mailboxes and fan-out's bucket. Both are
// the same rig where the log has no servers of its own.
type Sets struct{ Log, Mailboxes *Rig }

// Of is the rig on whose servers stream stands, as topology.ServersOf divides them.
func (s *Sets) Of(stream string) (*Rig, error) {
	servers, err := topology.ServersOf(stream)
	if err != nil {
		return nil, err
	}
	if servers == topology.LogServers {
		return s.Log, nil
	}
	return s.Mailboxes, nil
}

// ServerName is the name of the server i, from 0 on, of the log's own servers or of the others.
func ServerName(ofLog bool, i int) string {
	if ofLog {
		return "log-" + memberName(i)
	}
	return memberName(i)
}

func oneSet(r *Rig) *Sets { return &Sets{Log: r, Mailboxes: r} }

// OpenSets meets the members of mailboxes, and those of log where the log has servers of its own. It refuses a
// stream whose servers topology does not name.
func OpenSets(ctx context.Context, mailboxes RigConfig, log *RigConfig) (*Sets, error) {
	for _, stream := range rigStreams {
		if _, err := topology.ServersOf(stream); err != nil {
			return nil, err
		}
	}
	if log == nil {
		rig, err := OpenRig(ctx, mailboxes)
		return oneSet(rig), err
	}
	var s Sets
	var err error
	if s.Mailboxes, err = openRig(ctx, mailboxes, false); err != nil {
		return nil, err
	}
	if s.Log, err = openRig(ctx, *log, true); err != nil {
		return nil, fmt.Errorf("the log's servers: %w", errors.Join(err, s.Mailboxes.Stop()))
	}
	for _, r := range s.each() {
		r.streams = slices.DeleteFunc(slices.Clone(rigStreams), func(stream string) bool {
			on, err := s.Of(stream)
			return err != nil || on != r
		})
	}
	return &s, nil
}

// Two is whether the log has servers of its own.
func (s *Sets) Two() bool { return s.Log != s.Mailboxes }

func (s *Sets) each() []*Rig {
	if s.Two() {
		return []*Rig{s.Mailboxes, s.Log}
	}
	return []*Rig{s.Mailboxes}
}

func (s *Sets) together(do func(*Rig) error) error {
	rigs := s.each()
	errs := make([]error, len(rigs))
	var wg sync.WaitGroup
	for i, r := range rigs {
		wg.Go(func() { errs[i] = do(r) })
	}
	wg.Wait()
	return errors.Join(errs...)
}

// Apart is whether a server runs on another machine than this process, whose clock can then differ.
func (s *Sets) Apart() bool { return slices.ContainsFunc(s.each(), (*Rig).Apart) }

// Start starts the servers of each set, as Rig.Start does.
func (s *Sets) Start(ctx context.Context) error {
	return s.together(func(r *Rig) error { return r.Start(ctx) })
}

// Stop stops the servers of each set, as Rig.Stop does.
func (s *Sets) Stop() error { return s.together((*Rig).Stop) }

func (s *Sets) urls(stream string) ([]string, error) {
	r, err := s.Of(stream)
	if err != nil {
		return nil, err
	}
	return r.URLs, nil
}

// MakeStores makes each of the stores that MakeStores names on the servers where it stands.
func (s *Sets) MakeStores(ctx context.Context, mailboxMaxBytes int64) error {
	return makeStores(ctx, s.urls, mailboxMaxBytes)
}

// RequireClocks is an error where the clocks of the run's machines can now differ by more than within. Servers
// on this machine have its clock.
func (s *Sets) RequireClocks(ctx context.Context, within time.Duration) error {
	if !s.Apart() {
		return nil
	}
	reading, err := s.readClocks(ctx)
	if err != nil {
		return err
	}
	if can := ClocksApart([]ClockReading{reading}); can > within {
		return fmt.Errorf("the machines' clocks can differ by %.1f ms, over %s", 1e3*can.Seconds(), within)
	}
	return nil
}
