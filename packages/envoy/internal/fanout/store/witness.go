package store

import (
	"bytes"
	"context"
	"encoding/json"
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

// readLast reads subject's last message in stream at the stream's leader, and false where the
// stream holds none, by the guard's reader rule: the stream message get first, whose answer
// carries the message, and after a "no message" answer the guard's reads
// (bus.ReadSubjectMessage), whose get answers the message where the subject is still listed. A
// subject the leader lists and cannot read is ErrKeyUnavailable, reported to log as an alert. Its
// callers write expecting the sequence it answers, 0 for none.
func readLast(ctx context.Context, h handles, log *slog.Logger, stream, subject string) (bus.SubjectMessage, bool, error) {
	msg, err := h.client.LastBySubject(ctx, stream, subject)
	if !errors.Is(err, bus.ErrNoMessage) {
		return msg, err == nil, err
	}
	read, err := bus.ReadSubjectMessage(ctx, h.api, stream, subject, guardWriter)
	switch {
	case errors.Is(err, bus.ErrUnreadableSubject):
		return bus.SubjectMessage{}, false, keyUnavailable(log, stream, subject, err)
	case err != nil:
		return bus.SubjectMessage{}, false, err
	}
	return read.Message, read.Read.Listed, nil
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

// witnessedIdentityHeader names envoy_fanout's stream identity at the witness rewrite: a chunk whose
// checkpoint message carries another identity was read from a restored or replaced stream.
const witnessedIdentityHeader = "Envoy-Checkpoint-Stream-Id"

// storedCheckpoint is a partition's checkpoint as a read at envoy_fanout's leader answered it: the
// value, nil where the key holds none; its bytes as stored; the sequence that holds it, a delete
// marker's where the key holds none, 0 where the subject holds no message; and the sequence its
// value was first stored at (witnessedSeqHeader).
type storedCheckpoint struct {
	value    *listenerwire.FanoutCheckpoint
	data     []byte
	seq      uint64
	stored   uint64
	identity string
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
// opening is the checkpoint the takeover's opening reads returned, with identity the state
// stream's identity they read: the rewrite follows the owner key's compare-and-set with no read of
// its own. Without them, and after any refused rewrite, the checkpoint and identity are read again.
func witnessCheckpoint(ctx context.Context, h handles, log *slog.Logger, partition uint32, ownerRevision uint64, opening *storedCheckpoint, identity string) (storedCheckpoint, uint64, error) {
	var read storedCheckpoint
	status := bus.StreamStatus{ID: identity}
	if opening != nil {
		read = *opening
	} else {
		var readErr, statusErr error
		var reads sync.WaitGroup
		reads.Go(func() { read, readErr = readCheckpoint(ctx, h.client, log, partition) })
		reads.Go(func() { status, statusErr = h.status(ctx, stateStream, "") })
		reads.Wait()
		if err := errors.Join(readErr, statusErr); err != nil {
			return storedCheckpoint{}, 0, err
		}
	}
	if read.value == nil {
		return storedCheckpoint{}, 0, fmt.Errorf("store: %w: the read of %s's checkpoint found none beside its owner key", ErrUndecided, slotName(partition))
	}
	if status.ID == "" {
		return storedCheckpoint{}, 0, errors.New("store: state stream has no identity")
	}
	read.identity = status.ID
	header := map[string][]string{
		witnessedSeqHeader:      {strconv.FormatUint(read.stored, 10)},
		witnessedIdentityHeader: {status.ID},
	}
	// The first entry checks checkpoint currency; the second checks ownership.
	// Both write identical bytes, and neither can commit without the other.
	seq, err := commitBatchSequence(ctx, h.js, stateSubject(OwnerKey(partition)), ownerRevision, []batchEntry{
		{key: CheckpointKey(partition), value: read.data, header: header, last: &read.seq},
		{key: CheckpointKey(partition), value: read.data, header: header},
	})
	switch {
	case wrongStateRevision(err), errors.Is(err, context.DeadlineExceeded), errors.Is(err, nats.ErrTimeout):
		owner, ownerErr := h.client.LastBySubject(ctx, stateStream, stateSubject(OwnerKey(partition)))
		if ownerErr == nil && owner.Sequence != ownerRevision {
			return storedCheckpoint{}, 0, ErrSuperseded
		}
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
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped != nil {
		return nil, 0, o.stopped
	}
	read, witness, err := witnessCheckpoint(ctx, o.h, o.log, o.cfg.Partition, o.revision, nil, "")
	if err != nil {
		return nil, 0, err
	}
	return read.value, witness, nil
}

// ReadState reads, at the witnessed checkpoint at sequence witness, every key under prefixes that
// holds a value, and refuses any partial snapshot with ErrUndecided, so the caller lists and reads
// again. A takeover cannot read state message by message: each STREAM.MSG.GET can be answered by
// a different server, a load failure is passed over as if the record were absent, and a direct
// get's end-of-batch answer repeats the up_to_seq it was asked whatever the answering store holds
// (nats-server v2.15.4: jetstream_api.go jsMsgGetRequest, filestore.go firstMatching, stream.go
// getDirectMulti). A multi_last direct get loads every message of a chunk under one store lock and
// ends with a 404 on a failed load (filestore.go MultiLastMsgs), so a chunk that returns the
// checkpoint message stored at witness proves that its own store reached witness: each chunk names
// the checkpoint's key beside its keys, and a chunk without that exact message proves nothing.
func ReadState(ctx context.Context, client *bus.Client, log *slog.Logger, witness uint64, prefixes ...string) (map[string][]byte, error) {
	checkpoint, err := client.MessageAt(ctx, stateStream, witness)
	if err != nil || !strings.HasPrefix(checkpoint.Subject, stateSubject("checkpoint.")) || nats.Header(checkpoint.Header).Get(witnessedIdentityHeader) == "" {
		return nil, fmt.Errorf("%w: read checkpoint witness %d: %v", ErrUndecided, witness, err)
	}
	status, err := client.StreamStatus(ctx, stateStream, "")
	if err != nil {
		return nil, err
	}
	if status.ID != nats.Header(checkpoint.Header).Get(witnessedIdentityHeader) {
		return nil, fmt.Errorf("%w: checkpoint belongs to another state stream identity", ErrUndecided)
	}
	return readStateAt(ctx, client, log, checkpoint, status.ID, prefixes...)
}

func readStateAt(ctx context.Context, client *bus.Client, log *slog.Logger, checkpoint bus.SubjectMessage, identity string, prefixes ...string) (map[string][]byte, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	indexes := make([]map[string]uint64, len(prefixes))
	errs := make([]error, len(prefixes))
	var wg sync.WaitGroup
	for i, prefix := range prefixes {
		wg.Go(func() {
			indexes[i], errs[i] = client.StreamSubjectsAt(ctx, stateStream, stateSubject(prefix)+">", identity, checkpoint.Sequence)
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%w: list witnessed state: %w", ErrUndecided, err)
	}
	subjects := map[string]bool{}
	for _, index := range indexes {
		for subject := range index {
			subjects[subject] = true
		}
	}
	delete(subjects, checkpoint.Subject)
	chunks := [][]string{}
	chunk := []string{checkpoint.Subject}
	// Include generated direct headers and the stored conditional/batch headers.
	// Authority values, not the subject-count limit, normally bound these chunks.
	responseBytes := len(checkpoint.Subject) + listenerwire.FanoutCheckpointMaxBytes + 4096
	requestBytes := len(checkpoint.Subject) + 128
	for _, subject := range slices.Sorted(maps.Keys(subjects)) {
		key := strings.TrimPrefix(subject, stateSubject(""))
		valueBytes := listenerwire.FanoutContextStateMaxBytes
		switch {
		case strings.HasPrefix(key, "authority."):
			valueBytes = listenerwire.FanoutAuthorityStateMaxBytes
		case strings.HasPrefix(key, "nonce."):
			valueBytes = listenerwire.FanoutNonceMaxBytes
		}
		encoded, _ := json.Marshal(subject)
		size := len(subject) + valueBytes + 4096
		if len(chunk) == 1024 || responseBytes+size >= 64<<20 || requestBytes+len(encoded)+1 > 1<<20 {
			chunks = append(chunks, chunk)
			chunk = []string{checkpoint.Subject}
			responseBytes = len(checkpoint.Subject) + listenerwire.FanoutCheckpointMaxBytes + 4096
			requestBytes = len(checkpoint.Subject) + 128
		}
		chunk = append(chunk, subject)
		responseBytes += size
		requestBytes += len(encoded) + 1
	}
	chunks = append(chunks, chunk)
	results := make([]map[string]bus.SubjectMessage, len(chunks))
	errs = make([]error, len(chunks))
	for i, chunk := range chunks {
		wg.Go(func() {
			values, err := client.DirectMultiLast(ctx, stateStream, chunk, checkpoint.Sequence, 64<<20)
			if err == nil {
				actual := values[checkpoint.Subject]
				if actual.Sequence != checkpoint.Sequence || !bytes.Equal(actual.Data, checkpoint.Data) ||
					nats.Header(actual.Header).Get(witnessedSeqHeader) != nats.Header(checkpoint.Header).Get(witnessedSeqHeader) ||
					nats.Header(actual.Header).Get(witnessedIdentityHeader) != identity {
					err = errors.New("chunk lacks its actual checkpoint witness")
				}
			}
			if err != nil {
				keys := make([]string, 0, len(chunk)-1)
				for _, subject := range chunk[1:] {
					keys = append(keys, strings.TrimPrefix(subject, stateSubject("")))
				}
				log.Error("a witnessed state chunk is unavailable; the takeover lists and reads it again",
					"stream", stateStream, "keys", keys, "error", fmt.Errorf("%w: %w", ErrKeyUnavailable, err))
			}
			results[i], errs[i] = values, err
		})
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, fmt.Errorf("%w: %w: witnessed state chunk: %w", ErrUndecided, ErrKeyUnavailable, err)
	}
	out := map[string][]byte{}
	for _, values := range results {
		for subject, msg := range values {
			if subject != checkpoint.Subject && nats.Header(msg.Header).Get(kvOperationHeader) == "" {
				out[strings.TrimPrefix(subject, stateSubject(""))] = msg.Data
			}
		}
	}
	return out, nil
}
