package store

import (
	"errors"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

// Each request an owner or a contender sends on its storage connection waits for its answer a
// bound of its class, never nats.go's default of five seconds, which a context with no deadline
// leaves it: a request the stream's leader drops, as an old leader does at a leader change, then
// costs that bound, and the caller's retry lands within what waits on it. A liveness request's
// bound is LivenessRequestWait.

// takeoverRequestWait is how long each write of a takeover waits, an attempt of the owner-key
// write, the activation's and every owner-key write after it, each fence install and each
// validation record: a takeover attempt with no answer within it is attempted again, within the
// takeover's attempts, so a takeover that one dropped write meets still resumes within R5's 15 s.
const takeoverRequestWait = time.Second

// OpenRequestWait is how long each request that opens an activation's handles waits: the
// contender's buckets, the owner's reader durables and their resets, and a scan partition's and
// the router's durable. A failed open fails the activation's attempt, and the arm contends again.
const OpenRequestWait = time.Second

// copyRequestWait is how long each copy or term marker the copy writer stores waits; the
// partition's loop holds every later copy behind it, and a refusal is stored again at the retry
// interval under the same copy id. It is at least ten times above the copy write's acknowledgement
// p99.9 at ten times the deciding run's load, as that run measures it.
const copyRequestWait = 2 * time.Second

// nonceRequestWait is how long each attempt to create a nonce key waits; only the copy that needs
// the key waits on it, since no other write waits on a nonce.
const nonceRequestWait = 2 * time.Second

// stateBatchRequestWait is how long each request of a state batch waits, its first message and its
// commit: Owner.Run's commit, a drain's commit step and the fence refreshes, which wait on the
// owner's writes, wait on it. maxAttempts batches with no answer take 10 s before the commit
// answers ErrWriteUnavailable.
const stateBatchRequestWait = 2 * time.Second

// gapReadWait is how long the read of ENVOY_NOTIFICATIONS' deleted list waits (readGap), which
// the partition's loop waits on at a skipped source.
const gapReadWait = 2 * time.Second

// writeInProcess reports whether err carries a replicated stream's refusal of a write that expects
// a subject's last sequence while another write on that subject is still being applied
// (JSStreamWrongLastSequenceConstantErr, 10164, server/jetstream_batching.go in nats-server
// v2.15.4). It proves no other value on the subject: the write in process may leave the subject
// where the writer read it, so the writer waits and reads again, which a moved subject's refusal,
// 10071, does not ask. nats.go names both a revision mismatch (jetstream.ErrKeyRevisionMismatch).
func writeInProcess(err error) bool {
	var answer *jetstream.APIError
	return errors.As(err, &answer) && answer.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}
