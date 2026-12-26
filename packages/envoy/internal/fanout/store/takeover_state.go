package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
)

// takeoverRead contains raw state only. Restore decisions and every write to
// either destination stream wait for Activate to join this branch with fencing.
type takeoverRead struct {
	done       chan struct{}
	cancel     context.CancelFunc
	checkpoint storedCheckpoint
	witness    uint64
	identity   string
	values     map[string][]byte
	err        error
}

// ContextPrefix selects exactly one partition, independently of session hashes.
func ContextPrefix(partition uint32) string {
	return "context." + listenerwire.PartitionToken(partition) + "."
}

// RoutingPrefix belongs exclusively to the router slot, not partition owners.
const RoutingPrefix = "routing.router."

func statePrefixes(partition uint32) []string {
	if partition == listenerwire.RouterSlot {
		return []string{RoutingPrefix}
	}
	return []string{ContextPrefix(partition), "authority." + listenerwire.PartitionToken(partition) + ".", noncePrefix(partition), WakePrefix(partition)}
}

func (c *Contender) startStateRead(ctx context.Context, opening *storedCheckpoint) {
	ctx, cancel := context.WithCancel(ctx)
	read := &takeoverRead{done: make(chan struct{}), cancel: cancel}
	c.stateRead = read
	go func() {
		defer close(read.done)
		defer cancel()
		var since time.Time
		alerted := false
		for {
			identity := ""
			if opening != nil {
				identity = c.stateIdentity
			}
			read.checkpoint, read.witness, read.err = witnessCheckpoint(ctx, c.h, logger(c.cfg), c.cfg.Partition, c.revision, opening, identity)
			opening = nil
			if read.err == nil {
				checkpoint := bus.SubjectMessage{
					Subject: stateSubject(listenerwire.CheckpointKey(c.cfg.Partition)), Sequence: read.witness,
					Data: read.checkpoint.data,
					Header: map[string][]string{
						witnessedSeqHeader:      {strconv.FormatUint(read.checkpoint.stored, 10)},
						witnessedIdentityHeader: {read.checkpoint.identity},
					},
				}
				read.identity = read.checkpoint.identity
				if read.identity != c.stateIdentity {
					read.err = ErrRestored
					return
				}
				read.values, read.err = readStateAt(ctx, c.h.client, logger(c.cfg), checkpoint, read.identity, statePrefixes(c.cfg.Partition)...)
			}
			if !errors.Is(read.err, ErrUndecided) {
				return
			}
			now := c.clock().Now()
			if since.IsZero() {
				since = now
			}
			if !alerted && now.Sub(since) >= StateReadAlertAfter {
				alerted = true
				logger(c.cfg).Error("a takeover's read of the partition's state has decided nothing for 15 seconds, the time a lost replica's partitions have to resume in; the contender reads it again each retry interval",
					"partition", c.cfg.Partition, "stream", stateStream, "since", since, "error", read.err)
			}
			if err := c.sleep(ctx); err != nil {
				read.err = err
				return
			}
		}
	}()
}

// StateReadAlertAfter is how long a takeover's state read decides nothing before the contender
// alerts, once, and goes on reading: the 15 seconds in which a lost replica's partitions are to
// resume, which a takeover still reading its state by then has missed. A read answered by a
// replica short of the witness decides nothing and is read again with a warning alone
// (readStateAt), so the alert is what shows one that never decides.
const StateReadAlertAfter = 15 * time.Second

// retryEvery is the arms' default retry interval (scan.DefaultRetryEvery), which store cannot
// import: what store makes again by itself waits it, at the pace any other undecided takeover read
// uses: an undecided snapshot's relist, a fence store refused for room, and a delete of a replaced
// mailbox-fence version that failed.
const retryEvery = 250 * time.Millisecond

// clock is the contender's clock, the real one where its Config names none.
func (c *Contender) clock() clock.Clock {
	if c.cfg.Clock == nil {
		return clock.Real()
	}
	return c.cfg.Clock
}

// sleep waits retryEvery on the contender's clock, or until ctx ends.
func (c *Contender) sleep(ctx context.Context) error {
	return c.clock().Sleep(ctx, retryEvery)
}

// Close cancels and joins a contender's outstanding raw-state branch.
func (c *Contender) Close() {
	if c.stateRead != nil {
		c.stateRead.cancel()
		<-c.stateRead.done
	}
}

func (r *takeoverRead) nonces(partition uint32) (map[string]recordedNonce, error) {
	out := map[string]recordedNonce{}
	for key, data := range r.values {
		if id, ok := strings.CutPrefix(key, noncePrefix(partition)); ok {
			n, held, err := heldNonce(bus.SubjectMessage{Subject: stateSubject(key), Data: data})
			if err != nil {
				return nil, err
			}
			if held {
				out[id] = n
			}
		}
	}
	return out, nil
}

// RecoveredState is the raw snapshot joined with both installed fences at
// acquisition. It never reads another partition or executes restore decisions.
func (o *Owner) RecoveredState() (map[string][]byte, error) {
	if err := o.Err(); err != nil {
		return nil, err
	}
	if o.stateRead == nil {
		return nil, fmt.Errorf("store: owner has no acquired snapshot")
	}
	return o.stateRead.values, nil
}

func (o *Owner) acquiredCheckpoint() (storedCheckpoint, uint64, bool) {
	if o.stateRead == nil {
		return storedCheckpoint{}, 0, false
	}
	return o.stateRead.checkpoint, o.stateRead.witness, true
}

// TakeoverCheckpoint is the checkpoint whose raw snapshot joined acquisition.
func (o *Owner) TakeoverCheckpoint() (*listenerwire.FanoutCheckpoint, uint64, error) {
	if err := o.Err(); err != nil {
		return nil, 0, err
	}
	read, witness, ok := o.acquiredCheckpoint()
	if !ok {
		return nil, 0, errors.New("store: no acquired checkpoint")
	}
	return read.value, witness, nil
}
