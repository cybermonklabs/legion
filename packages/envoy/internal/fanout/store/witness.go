package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/topology"
)

// The takeover's reads of envoy_fanout rest on a write the stream's leader checks: a deposed leader
// answers the checkpoint read and the state read from its older committed prefix, each perhaps
// from a different server, and a failed load answers no message (ErrUndecided). So an owner, and
// the router, rewrites the checkpoint it read unchanged, conditional on the key's last sequence
// being the one the read returned (witnessCheckpoint): the acknowledgement proves the read current,
// and since the takeover's write of the owner key no former owner's batch lands, the witnessed
// checkpoint is final. Then it reads its state from the stream's first message until a read returns
// the message that rewrite stored (ReadState): every state key the partition's batches wrote lies
// below it, a batch's checkpoint being its last message, and an answer that returns a message is
// exact below it.

// witnessedSeqHeader is the header of a checkpoint's witness rewrite (witnessCheckpoint) that names
// the sequence the rewritten value was first stored at, which a later rewrite keeps: whether a
// restore of envoy_fanout took the checkpoint back is read from that sequence, at or below the
// restore's restored_through, and the rewrite's own sequence is above it.
const witnessedSeqHeader = "Envoy-Checkpoint-Stored-Seq"

// storedCheckpoint is a partition's checkpoint as a read at envoy_fanout's leader answered it: the
// value, nil where the key holds none; its bytes as stored; the sequence that holds it, a delete
// marker's where the key holds none, 0 where the subject holds no message; and the sequence its
// value was first stored at (witnessedSeqHeader).
type storedCheckpoint struct {
	value  *listenerwire.FanoutCheckpoint
	data   []byte
	seq    uint64
	stored uint64
}

// readCheckpoint is partition's checkpoint, read at envoy_fanout's leader.
func readCheckpoint(ctx context.Context, client *bus.Client, partition uint32) (storedCheckpoint, error) {
	msg, err := client.LastBySubject(ctx, stateStream, stateSubject(CheckpointKey(partition)))
	if errors.Is(err, bus.ErrNoMessage) {
		return storedCheckpoint{}, nil
	}
	if err != nil {
		return storedCheckpoint{}, fmt.Errorf("store: read %s's checkpoint: %w", slotName(partition), err)
	}
	header := nats.Header(msg.Header)
	if header.Get(kvOperationHeader) != "" {
		return storedCheckpoint{seq: msg.Sequence}, nil
	}
	checkpoint, err := listenerwire.DecodeFanout[listenerwire.FanoutCheckpoint](msg.Data)
	if err != nil {
		return storedCheckpoint{}, fmt.Errorf("store: %s's checkpoint at %d: %w", slotName(partition), msg.Sequence, err)
	}
	stored := msg.Sequence
	if first := header.Get(witnessedSeqHeader); first != "" {
		if stored, err = strconv.ParseUint(first, 10, 64); err != nil {
			return storedCheckpoint{}, fmt.Errorf("store: %s's checkpoint at %d names no stored sequence in %s: %w", slotName(partition), msg.Sequence, witnessedSeqHeader, err)
		}
	}
	return storedCheckpoint{value: &checkpoint, data: msg.Data, seq: msg.Sequence, stored: stored}, nil
}

// witnessCheckpoint reads partition's checkpoint at envoy_fanout's leader and rewrites its bytes
// unchanged, conditional on the key's last sequence being the one the read returned, and answers
// the read and the sequence the rewrite was stored at. A refused rewrite is a read that was stale
// or that a failed load answered, and a read that finds no checkpoint decides nothing, since the
// key is created with the owner key (createKey): each is ErrUndecided, and the caller reads again.
func witnessCheckpoint(ctx context.Context, client *bus.Client, partition uint32) (storedCheckpoint, uint64, error) {
	read, err := readCheckpoint(ctx, client, partition)
	if err != nil {
		return storedCheckpoint{}, 0, err
	}
	if read.value == nil {
		return storedCheckpoint{}, 0, fmt.Errorf("store: %w: the read of %s's checkpoint found none beside its owner key", ErrUndecided, slotName(partition))
	}
	write := bus.SubjectWrite{
		Subject: stateSubject(CheckpointKey(partition)),
		Header:  map[string][]string{witnessedSeqHeader: {strconv.FormatUint(read.stored, 10)}},
		Data:    read.data,
	}
	seq, err := client.PublishIfLastSubjectSequence(ctx, stateStream, write, "", read.seq)
	switch {
	case errors.Is(err, bus.ErrWrongLastSequence), errors.Is(err, bus.ErrUnacknowledged):
		return storedCheckpoint{}, 0, fmt.Errorf("store: %w: the rewrite of %s's checkpoint read at %d: %w", ErrUndecided, slotName(partition), read.seq, err)
	case err != nil:
		return storedCheckpoint{}, 0, fmt.Errorf("store: rewrite %s's checkpoint read at %d: %w", slotName(partition), read.seq, err)
	}
	return read, seq, nil
}

// WitnessCheckpoint is the owner's checkpoint, read at envoy_fanout's leader and witnessed by an
// unchanged rewrite (witnessCheckpoint), nil before any, and the sequence the rewrite was stored
// at: what the router recovers from at its takeover, and what it rewinds to after a writer hold.
// A read the rewrite cannot witness is ErrUndecided, and the caller reads again.
func (o *Owner) WitnessCheckpoint(ctx context.Context) (*listenerwire.FanoutCheckpoint, uint64, error) {
	if err := o.Err(); err != nil {
		return nil, 0, err
	}
	read, witness, err := witnessCheckpoint(ctx, o.h.client, o.cfg.Partition)
	if err != nil {
		return nil, 0, err
	}
	return read.value, witness, nil
}

// ReadState reads, at envoy_fanout's leader, every key of the bucket under one of prefixes that
// holds a value, each by its name: each message of the stream on $KV.envoy_fanout.> in the stream's
// order, from the first, until a read returns the message at witness, a checkpoint's witness
// rewrite (witnessCheckpoint); a key a later message deletes or purges holds no value. A "no
// message" answer below witness decides nothing (ErrUndecided), and the caller reads again; an
// answer past witness finds the witnessed checkpoint replaced, by a later term's takeover
// (ErrSuperseded).
func ReadState(ctx context.Context, client *bus.Client, witness uint64, prefixes ...string) (map[string][]byte, error) {
	all := stateSubject(">")
	out := map[string][]byte{}
	for next := uint64(1); ; {
		msg, err := client.NextBySubject(ctx, stateStream, all, next)
		if errors.Is(err, bus.ErrNoMessage) {
			return nil, fmt.Errorf("store: %w: the read of %s from %d answered no message below the witnessed checkpoint at %d: %w", ErrUndecided, topology.FanoutStateBucket, next, witness, err)
		}
		if err != nil {
			return nil, fmt.Errorf("store: read %s from %d: %w", topology.FanoutStateBucket, next, err)
		}
		if msg.Sequence > witness {
			return nil, fmt.Errorf("store: the read of %s from %d answered %d, past the witnessed checkpoint at %d, which a later takeover replaced: %w", topology.FanoutStateBucket, next, msg.Sequence, witness, ErrSuperseded)
		}
		key := strings.TrimPrefix(msg.Subject, stateSubject(""))
		for _, prefix := range prefixes {
			if !strings.HasPrefix(key, prefix) {
				continue
			}
			if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
				delete(out, key)
			} else {
				out[key] = msg.Data
			}
			break
		}
		if msg.Sequence == witness {
			return out, nil
		}
		next = msg.Sequence + 1
	}
}
