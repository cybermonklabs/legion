package store

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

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
// exact below it. The scan then checks the keys it returned against the stream's per-subject index
// (ReadState), since every reader passes over a stored record it cannot load.
//
// A read by key or by sequence can answer a stored record as absent once, in the same fault
// (filestore.go, stream.go and jetstream_api.go in nats-server v2.15.4), so no read here takes one
// "no message" answer as absence (readKey): the stream's STREAM.INFO with the key's subject as its
// filter, which the leader answers from its per-subject index and loads no record for, decides
// whether the stream holds the key, and a key it lists is read once more; a second "no message"
// is ErrKeyUnavailable, with an alert.

// readKey reads key's newest message in bucket at the bucket's stream's leader, and false where the
// stream holds no message of it: after a "no message" answer, only where the stream's index counts
// none (listed); a key the index lists is read again once (readListed).
func readKey(ctx context.Context, client *bus.Client, log *slog.Logger, bucket, key string) (bus.SubjectMessage, bool, error) {
	msg, err := client.LastBySubject(ctx, "KV_"+bucket, "$KV."+bucket+"."+key)
	if !errors.Is(err, bus.ErrNoMessage) {
		return msg, err == nil, err
	}
	if held, err := listed(ctx, client, bucket, key); err != nil || !held {
		return bus.SubjectMessage{}, false, err
	}
	msg, err = readListed(ctx, client, log, bucket, key)
	return msg, err == nil, err
}

// listed reports whether the index of the bucket's stream counts a message of key, from the
// stream's STREAM.INFO at its leader with the key's subject as its filter.
func listed(ctx context.Context, client *bus.Client, bucket, key string) (bool, error) {
	subject := "$KV." + bucket + "." + key
	status, err := client.StreamStatus(ctx, "KV_"+bucket, subject)
	if err != nil {
		return false, fmt.Errorf("store: weigh the read of %s that answered no message: %w", key, err)
	}
	return status.Subjects[subject] > 0, nil
}

// readListed reads key's newest message in bucket at the bucket's stream's leader, a key the
// stream's index lists: a "no message" answer is ErrKeyUnavailable (keyUnavailable).
func readListed(ctx context.Context, client *bus.Client, log *slog.Logger, bucket, key string) (bus.SubjectMessage, error) {
	msg, err := client.LastBySubject(ctx, "KV_"+bucket, "$KV."+bucket+"."+key)
	if errors.Is(err, bus.ErrNoMessage) {
		err = keyUnavailable(log, "KV_"+bucket, key, err)
	}
	return msg, err
}

// keyUnavailable is ErrKeyUnavailable for key of stream, a key the stream's index lists that a read
// again answered as why, and reports it as an alert: an Error naming the stream and the key.
func keyUnavailable(log *slog.Logger, stream, key string, why error) error {
	err := fmt.Errorf("%w: %s lists %s and answered no message for it again: %w", ErrKeyUnavailable, stream, key, why)
	log.Error("a key its stream's index lists answered no message again; the step that needs it stops and is taken again later",
		"stream", stream, "key", key, "error", err)
	return err
}

// ErrLiveOwner is the refusal of a contender's step 1 where the partition's liveness key, read
// again together with the step's first reads, holds a value (Contender.TakeOwnerKeyIfFree).
var ErrLiveOwner = errors.New("store: a live owner holds the partition")

// livenessFree answers nil where the partition's liveness key holds no value. A replica contends
// for a partition once a read of the key answered not found, as the bucket answers a deleted key,
// one gone with its age and a stored one a read did not load alike; so the key is read again
// through the bucket's handle while the stream's index of the key (listed) is read, both at once.
// A value is ErrLiveOwner. A not-found is absence where the index counts no message of the key;
// where it counts one, the key's last message is read at the stream's leader (readListed). Its
// delete or purge marker is absence; a value is ErrLiveOwner and a "no message" is ErrKeyUnavailable.
func (c *Contender) livenessFree(ctx context.Context) error {
	key := LivenessKey(c.cfg.Partition)
	type read struct {
		entry jetstream.KeyValueEntry
		err   error
	}
	again := make(chan read, 1)
	go func() {
		entry, err := c.h.liveness.Get(ctx, key)
		again <- read{entry, err}
	}()
	held, err := listed(ctx, c.h.client, topology.FanoutLivenessBucket, key)
	got := <-again
	switch {
	case got.err == nil:
		return c.liveOwner(got.entry.Value())
	case !errors.Is(got.err, jetstream.ErrKeyNotFound):
		return fmt.Errorf("store: read %s's liveness again: %w", slotName(c.cfg.Partition), got.err)
	case err != nil || !held:
		return err
	}
	msg, err := readListed(ctx, c.h.client, logger(c.cfg), topology.FanoutLivenessBucket, key)
	if err != nil {
		return err
	}
	if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
		return nil
	}
	return c.liveOwner(msg.Data)
}

// liveOwner is ErrLiveOwner for data, the value of the partition's liveness key.
func (c *Contender) liveOwner(data []byte) error {
	value, err := listenerwire.DecodeFanout[listenerwire.FanoutLiveness](data)
	if err != nil {
		return fmt.Errorf("store: %s's liveness: %w", slotName(c.cfg.Partition), err)
	}
	return fmt.Errorf("%w: %s's liveness key names %s", ErrLiveOwner, slotName(c.cfg.Partition), value.Holder)
}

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

// readCheckpoint is partition's checkpoint, read at envoy_fanout's leader (readKey).
func readCheckpoint(ctx context.Context, client *bus.Client, log *slog.Logger, partition uint32) (storedCheckpoint, error) {
	msg, found, err := readKey(ctx, client, log, topology.FanoutStateBucket, CheckpointKey(partition))
	if err != nil {
		return storedCheckpoint{}, fmt.Errorf("store: read %s's checkpoint: %w", slotName(partition), err)
	}
	if !found {
		return storedCheckpoint{}, nil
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
func witnessCheckpoint(ctx context.Context, client *bus.Client, log *slog.Logger, partition uint32) (storedCheckpoint, uint64, error) {
	read, err := readCheckpoint(ctx, client, log, partition)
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
	read, witness, err := witnessCheckpoint(ctx, o.h.client, o.log, o.cfg.Partition)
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
//
// A reader passes over a stored record it cannot load (firstMatching, filestore.go in nats-server
// v2.15.4), so beside the scan, sent with its first read so that the listing costs no round trip of
// its own, ReadState reads, for each prefix, the stream's STREAM.INFO at its leader with the
// prefix's subjects as its filter. The caller's witness rewrite was acknowledged before these
// requests go out, so only an answer whose last sequence reaches witness is the leader's index
// after that write; a stale answer below it is ErrUndecided. Once the scan has reached witness, it
// reads by key each key the index lists that the scan did not return (readListed). A key now above
// witness is ErrUndecided: the next witness and scan must cover it, rather than taking later state
// as earlier. A key the index lists that reads as no message is ErrKeyUnavailable, with an alert.
func ReadState(ctx context.Context, client *bus.Client, log *slog.Logger, witness uint64, prefixes ...string) (map[string][]byte, error) {
	all := stateSubject(">")
	out := map[string][]byte{}
	returned := map[string]bool{}
	take := func(key string, msg bus.SubjectMessage) {
		if nats.Header(msg.Header).Get(kvOperationHeader) != "" {
			delete(out, key)
		} else {
			out[key] = msg.Data
		}
	}
	type index struct {
		status bus.StreamStatus
		err    error
	}
	indexes := make([]index, len(prefixes))
	var listing sync.WaitGroup
	defer listing.Wait()
	for i, prefix := range prefixes {
		listing.Add(1)
		go func() {
			defer listing.Done()
			indexes[i].status, indexes[i].err = client.StreamStatus(ctx, stateStream, stateSubject(prefix)+">")
		}()
	}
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
		if slices.ContainsFunc(prefixes, func(prefix string) bool { return strings.HasPrefix(key, prefix) }) {
			returned[key] = true
			take(key, msg)
		}
		if msg.Sequence == witness {
			break
		}
		next = msg.Sequence + 1
	}
	listing.Wait()
	for i, prefix := range prefixes {
		status, err := indexes[i].status, indexes[i].err
		if err != nil {
			return nil, fmt.Errorf("store: read %s's index of the keys under %s: %w", topology.FanoutStateBucket, prefix, err)
		}
		if status.LastSequence < witness {
			return nil, fmt.Errorf("store: %w: %s's index of the keys under %s answered at %d, below the witnessed checkpoint at %d", ErrUndecided, topology.FanoutStateBucket, prefix, status.LastSequence, witness)
		}
		for _, subject := range slices.Sorted(maps.Keys(status.Subjects)) {
			key := strings.TrimPrefix(subject, stateSubject(""))
			if returned[key] {
				continue
			}
			msg, err := readListed(ctx, client, log, topology.FanoutStateBucket, key)
			if err != nil {
				return nil, err
			}
			if msg.Sequence > witness {
				return nil, fmt.Errorf("store: %w: %s's key %s moved to %d above the witnessed checkpoint at %d", ErrUndecided, topology.FanoutStateBucket, key, msg.Sequence, witness)
			}
			take(key, msg)
		}
	}
	return out, nil
}
