package store

import (
	"context"
	"errors"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
)

// StorageRequestWait is how long each request of a replica's storage client (StorageClient) and
// of its pinned client (DialPinned) waits for its answer where its context names no deadline, and
// how long each read of the expect-empty guard waits.
const StorageRequestWait = 2 * time.Second

// StorageClient is the bus client of conn, the replica's storage connection, that its contenders,
// owners, arms and router read through, each request waiting StorageRequestWait.
func StorageClient(conn *nats.Conn) *bus.Client {
	return bus.ClientOn(conn, bus.WithRequestWait(StorageRequestWait))
}

const takeoverRequestWait = time.Second

// OpenRequestWait is how long each request that opens an activation's handles waits: the
// contender's buckets, the owner's reader durables and their resets, and a scan partition's and
// the router's durable. A failed open fails the activation's attempt, and the arm contends again.
const OpenRequestWait = time.Second

const copyRequestWait = 2 * time.Second

const nonceRequestWait = 2 * time.Second

const stateBatchRequestWait = 2 * time.Second

const gapReadWait = 2 * time.Second

func writeInProcess(err error) bool {
	var answer *jetstream.APIError
	return errors.As(err, &answer) && answer.ErrorCode == jetstream.JSErrCodeStreamWrongLastSequenceConstant
}

func readGuarded(ctx context.Context, api bus.JetStreamAPI, stream, subject string) (bus.SubjectMessageRead, error) {
	ctx, cancel := context.WithTimeout(ctx, StorageRequestWait)
	defer cancel()
	return bus.ReadSubjectMessage(ctx, api, stream, subject, guardWriter)
}
