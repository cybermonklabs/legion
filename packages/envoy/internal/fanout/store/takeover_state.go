package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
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
	return "context." + strconv.FormatUint(uint64(partition), 10) + "."
}

// RoutingPrefix belongs exclusively to the router slot, not partition owners.
const RoutingPrefix = "routing.router."

func statePrefixes(partition uint32) []string {
	if partition == RouterSlot {
		return []string{RoutingPrefix}
	}
	return []string{ContextPrefix(partition), "authority." + partitionToken(partition) + ".", noncePrefix(partition)}
}

func (c *Contender) startStateRead(ctx context.Context, opening *storedCheckpoint) {
	ctx, cancel := context.WithCancel(ctx)
	read := &takeoverRead{done: make(chan struct{}), cancel: cancel}
	c.stateRead = read
	go func() {
		defer close(read.done)
		defer cancel()
		for {
			identity := ""
			if opening != nil {
				identity = c.stateIdentity
			}
			read.checkpoint, read.witness, read.err = witnessCheckpoint(ctx, c.h, logger(c.cfg), c.cfg.Partition, c.revision, opening, identity)
			opening = nil
			if read.err == nil {
				checkpoint := bus.SubjectMessage{
					Subject: stateSubject(CheckpointKey(c.cfg.Partition)), Sequence: read.witness,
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
			if err := c.sleep(ctx); err != nil {
				read.err = err
				return
			}
		}
	}()
}

// retryEvery is the arms' default retry interval (scan.DefaultRetryEvery), which store cannot
// import: what store makes again by itself waits it, at the pace any other undecided takeover read
// uses: an undecided snapshot's relist, a fence store refused for room, and a delete of a replaced
// mailbox-fence version that failed.
const retryEvery = 250 * time.Millisecond

// sleep waits retryEvery on the contender's clock, or until ctx ends.
func (c *Contender) sleep(ctx context.Context) error {
	clk := c.cfg.Clock
	if clk == nil {
		clk = clock.Real()
	}
	return clk.Sleep(ctx, retryEvery)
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
