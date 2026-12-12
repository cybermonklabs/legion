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
// its way leaves the batch incomplete, which the commit's answer reports. ctx bounds each request;
// one carrying no deadline is bounded by js's DefaultTimeout.
func commitBatch(ctx context.Context, js jetstream.JetStream, ownerSubject string, ownerRevision uint64, entries []batchEntry) error {
	ctx, cancel := bounded(ctx, js)
	defer cancel()
	batch := id.New()
	conn := js.Conn()
	for i, entry := range entries {
		header := nats.Header{}
		header.Set(batchIDHeader, batch)
		header.Set(batchSequenceHeader, strconv.Itoa(i+1))
		header.Set(jetstream.ExpectedStreamHeader, stateStream)
		header.Set(jetstream.ExpectedLastSubjSeqHeader, strconv.FormatUint(ownerRevision, 10))
		header.Set(jetstream.ExpectedLastSubjSeqSubjHeader, ownerSubject)
		commit := i == len(entries)-1
		if entry.purgeTTL != 0 {
			header.Set(kvOperationHeader, kvOperationPurge)
			header.Set(jetstream.MsgRollup, jetstream.MsgRollupSubject)
			header.Set(jetstream.MsgTTLHeader, entry.purgeTTL.String())
		}
		if commit {
			header.Set(batchCommitHeader, "1")
		}
		msg := &nats.Msg{Subject: stateSubject(entry.key), Header: header, Data: entry.value}
		if !commit && i > 0 {
			if err := conn.PublishMsg(msg); err != nil {
				return fmt.Errorf("send message %d of state batch %s: %w", i+1, batch, bus.Reconnecting(err))
			}
			continue
		}
		reply, err := conn.RequestMsgWithContext(ctx, msg)
		if err != nil {
			return fmt.Errorf("send message %d of state batch %s: %w", i+1, batch, bus.Reconnecting(err))
		}
		if !commit {
			// The stream answers a message it took into an open batch with an empty message.
			if len(reply.Data) == 0 {
				continue
			}
		}
		if err := batchAnswer(reply.Data, batch, len(entries)); err != nil {
			return fmt.Errorf("state batch %s of %d messages on %s's revision %d: %w", batch, len(entries), ownerSubject, ownerRevision, err)
		}
		if !commit {
			return fmt.Errorf("state batch %s: the stream answered its first message with a publish acknowledgement", batch)
		}
	}
	return nil
}

// batchAnswer is nil when data, a stream's answer to a batch message, is the acknowledgement of
// batch committed whole with count messages, and the stream's refusal or what is wrong otherwise.
func batchAnswer(data []byte, batch string, count int) error {
	var answer struct {
		jetstream.PubAck
		Batch string              `json:"batch"`
		Count int                 `json:"count"`
		Error *jetstream.APIError `json:"error"`
	}
	if err := json.Unmarshal(data, &answer); err != nil {
		return fmt.Errorf("decode the stream's answer: %w", err)
	}
	if answer.Error != nil {
		return answer.Error
	}
	if answer.Stream != stateStream || answer.Batch != batch || answer.Count != count {
		return errors.New("the stream acknowledged another batch than the one sent: " + string(data))
	}
	return nil
}
