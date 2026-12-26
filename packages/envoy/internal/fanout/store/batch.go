package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/id"
)

// The headers of a NATS atomic batch (nats-server v2.15.1 server/stream.go, JSBatchId, JSBatchSeq
// and JSBatchCommit). nats.go v1.55.0 has no atomic batch publisher, so a batch is sent with them.
const (
	batchIDHeader       = "Nats-Batch-Id"
	batchSequenceHeader = "Nats-Batch-Sequence"
	batchCommitHeader   = "Nats-Batch-Commit"
)

// batchEntry is one key of envoy_fanout a state batch writes, and its value; or, where purgeTTL is
// not 0, a purge marker of the key that leaves the stream purgeTTL after the stream stores it.
type batchEntry struct {
	key      string
	value    []byte
	purgeTTL time.Duration
	ttl      time.Duration
	witness  *checkpointWitness
	last     *uint64
}

// The header and value by which a KV message purges its key, as nats.go's KeyValue.Purge writes it
// with jetstream.PurgeTTL: the marker rolls up the key's subject (jetstream.MsgRollup naming the
// subject), so the stream drops the key's value as it stores the marker, readers of the bucket
// take the key as holding no value, and the marker leaves the stream after its Nats-TTL.
const (
	kvOperationHeader = "KV-Operation"
	kvOperationPurge  = "PURGE"
)

// commitBatch writes entries to envoy_fanout's stream as one NATS atomic batch under a fresh
// 128-bit batch id, each message conditional on ownerSubject's last sequence being ownerRevision
// (Nats-Expected-Last-Subject-Sequence, with Nats-Expected-Last-Subject-Sequence-Subject naming the
// owner key's subject) and on the stream being envoy_fanout's (Nats-Expected-Stream). The stream's
// leader checks the condition of each message when the last one, which carries
// Nats-Batch-Commit, arrives, against every write it has taken, and stores every message or
// none: a batch whose owner key moved, or that lost a message on its way, commits nothing.
//
// The first message and the commit are requests, so a stream that refuses the batch at once (one
// that allows no atomic batch, say) answers at its first message, and the commit answers the
// batch's outcome; the messages between are publishes the stream does not answer, and one lost on
// its way leaves the batch incomplete, which the commit's answer reports. Each request waits
// stateBatchRequestWait, or less where ctx ends first.
func commitBatch(ctx context.Context, h handles, ownerSubject string, ownerRevision uint64, entries []batchEntry) error {
	_, err := commitBatchSequence(ctx, h, ownerSubject, ownerRevision, entries)
	return err
}

func commitBatchSequence(ctx context.Context, h handles, ownerSubject string, ownerRevision uint64, entries []batchEntry) (uint64, error) {
	js := h.js
	batch := id.New()
	conn := js.Conn()
	request := func(msg *nats.Msg) (*nats.Msg, error) {
		ctx, cancel := context.WithTimeout(ctx, stateBatchRequestWait)
		defer cancel()
		return conn.RequestMsgWithContext(ctx, msg)
	}
	for i, entry := range entries {
		commit := i == len(entries)-1
		msg := &nats.Msg{Subject: stateSubject(entry.key), Header: stateBatchHeader(batch, i+1, ownerSubject, ownerRevision, entry, commit), Data: entry.value}
		if err := h.mayServe(ctx); err != nil {
			return 0, err
		}
		if !commit && i > 0 {
			if err := conn.PublishMsg(msg); err != nil {
				return 0, fmt.Errorf("send message %d of state batch %s: %w", i+1, batch, bus.Reconnecting(err))
			}
			continue
		}
		reply, err := request(msg)
		if err != nil {
			return 0, fmt.Errorf("send message %d of state batch %s: %w", i+1, batch, bus.Reconnecting(err))
		}
		if !commit {
			// The stream answers a message it took into an open batch with an empty message.
			if len(reply.Data) == 0 {
				continue
			}
		}
		sequence, err := batchAnswer(reply.Data, batch, len(entries))
		if err != nil {
			return 0, fmt.Errorf("state batch %s of %d messages on %s's revision %d: %w", batch, len(entries), ownerSubject, ownerRevision, err)
		}
		if !commit {
			return 0, fmt.Errorf("state batch %s: the stream answered its first message with a publish acknowledgement", batch)
		}
		return sequence, nil
	}
	return 0, errors.New("empty state batch")
}

func stateBatchHeader(batch string, sequence int, ownerSubject string, ownerRevision uint64, entry batchEntry, commit bool) nats.Header {
	header := nats.Header{}
	header.Set(batchIDHeader, batch)
	header.Set(batchSequenceHeader, strconv.Itoa(sequence))
	header.Set(jetstream.ExpectedStreamHeader, stateStream)
	header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(ownerRevision, 10))
	header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, ownerSubject)
	if entry.last != nil {
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(*entry.last, 10))
		header.Del(jetstream.ExpectedLastSubjSeqSubjHeader)
	}
	if entry.purgeTTL != 0 {
		header.Set(kvOperationHeader, kvOperationPurge)
		header.Set(jetstream.MsgRollup, jetstream.MsgRollupSubject)
		header.Set(jetstream.MsgTTLHeader, entry.purgeTTL.String())
	}
	if entry.ttl != 0 {
		header.Set(jetstream.MsgTTLHeader, entry.ttl.String())
	}
	if entry.witness != nil {
		header.Set(witnessedSeqHeader, strconv.FormatUint(entry.witness.stored, 10))
		header.Set(witnessedIdentityHeader, entry.witness.identity)
	}
	if commit {
		header.Set(batchCommitHeader, "1")
	}
	return header
}

// createOwnerKey writes owner, a new owner key's value, to key's subject in envoy_fanout's stream,
// conditional on that subject's last sequence being ownerLast, 0 where it holds no message or a
// delete or purge marker's sequence, in one NATS atomic batch after checkpoint, the partition's
// checkpoint as the key's first owner takes it, written to its key's subject conditional on that
// subject's last sequence being checkpointLast: 0 where the partition has no checkpoint, or the
// sequence a read found one at, which the batch writes again unchanged. Each message carries its
// own condition, on its own subject, so the stream stores both or neither: an owner key is never
// found with no checkpoint beside it, which a later term would read as a checkpoint read that
// decides nothing for ever. It answers the owner key's revision, the sequence the stream stored it
// at, which the batch's commit acknowledgement names.
func createOwnerKey(ctx context.Context, h handles, key string, owner []byte, ownerLast uint64, checkpointKey string, checkpoint []byte, checkpointLast uint64) (uint64, error) {
	js := h.js
	ctx, cancel := bounded(ctx, js)
	defer cancel()
	batch := id.New()
	conn := js.Conn()
	entries := []struct {
		key   string
		value []byte
		last  uint64
	}{{checkpointKey, checkpoint, checkpointLast}, {key, owner, ownerLast}}
	for i, entry := range entries {
		commit := i == len(entries)-1
		header := stateBatchHeader(batch, i+1, "", 0, batchEntry{last: &entry.last}, commit)
		if err := h.mayServe(ctx); err != nil {
			return 0, err
		}
		reply, err := conn.RequestMsgWithContext(ctx, &nats.Msg{Subject: stateSubject(entry.key), Header: header, Data: entry.value})
		if err != nil {
			return 0, fmt.Errorf("send message %d of the batch %s that creates %s: %w", i+1, batch, key, bus.Reconnecting(err))
		}
		if !commit {
			if len(reply.Data) == 0 {
				continue
			}
			if _, err := batchAnswer(reply.Data, batch, len(entries)); err != nil {
				return 0, fmt.Errorf("the batch %s that creates %s: %w", batch, key, err)
			}
			return 0, fmt.Errorf("the batch %s that creates %s: the stream answered its first message with a publish acknowledgement", batch, key)
		}
		revision, err := batchAnswer(reply.Data, batch, len(entries))
		if err != nil {
			return 0, fmt.Errorf("the batch %s that creates %s: %w", batch, key, err)
		}
		return revision, nil
	}
	return 0, nil
}

// batchAnswer is the sequence of the batch's last message when data, a stream's answer to a batch
// message, is the acknowledgement of batch committed whole with count messages, and the stream's
// refusal or what is wrong otherwise.
func batchAnswer(data []byte, batch string, count int) (uint64, error) {
	var answer struct {
		jetstream.PubAck
		Batch string              `json:"batch"`
		Count int                 `json:"count"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return 0, fmt.Errorf("decode the stream's answer: %w", err)
	}
	if answer.Error != nil {
		return 0, answer.Error
	}
	if answer.Stream != stateStream || answer.Batch != batch || answer.Count != count {
		return 0, errors.New("the stream acknowledged another batch than the one sent: " + string(data))
	}
	return answer.Sequence, nil
}

func wrongStateRevision(err error) bool {
	var refused *jetstream.APIError
	return errors.As(err, &refused) &&
		(refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequence ||
			refused.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant)
}
