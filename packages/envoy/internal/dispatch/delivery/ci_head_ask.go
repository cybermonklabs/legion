package delivery

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cievidence/kvask"
)

// ci_head_ask.go is Dispatch's one sender of intake's read request (cievidence.ReadRequest): the
// request that intake read a head from GitHub and answer with a revision of it, which the
// revisions' reader applies to the copy (ci_head_checks.go). Every caller that asks intake for a
// head asks through CIHeadReads, the backfill among them (AskForBackfill), so the request has one
// path from Dispatch into the CI store.

// ciHeadAskTimeout bounds one ask, the open of the CI store's handle included where the ask makes
// it: the bound jetstream gives a request whose context has none (defaultAPITimeout in nats.go's
// jetstream package), so a store or a link that does not answer costs an ask that, and no more.
const ciHeadAskTimeout = 5 * time.Second

// ciHeadBackfillReason is the reason each read request of the backfill gives intake.
const ciHeadBackfillReason = "the copy holds no revision of the head"

// CIHeadReads asks intake's read for a head (Ask): it puts the contract's read request at the
// head's key of the CI store, cievidence.BucketName, through the contract's own writer
// (kvask.Ask), over one handle of the bucket. NewCIHeadReads makes one.
type CIHeadReads struct {
	// conn is the connection the handle is opened on: the server's revisions reader's, of
	// Dispatch's NATS user, whose inbox prefix is under the reply root
	// (natsgrant.DispatchCIRevisionsInbox).
	conn *natsgo.Conn
	// mu guards kv, the handle of the CI store once an ask has opened it, nil before.
	mu sync.Mutex
	kv jetstream.KeyValue
}

// NewCIHeadReads makes the sender of the read requests on conn. It sends nothing: the first ask
// opens the CI store's handle (bucket).
func NewCIHeadReads(conn *natsgo.Conn) *CIHeadReads {
	return &CIHeadReads{conn: conn}
}

// Ask puts the read request of head, asked for reason at now, in the CI store where none for
// the head waits, and answers whether it put one: a request that waits is kept as it is, and Ask
// answers false, which is no failure, since intake answers the request that waits. The request
// names the head's owner and repository, its repository split at the one '/' of its canonical
// owner/name, and its SHA; a head the contract refuses (cievidence.EncodeReadRequest), one whose
// repository holds no '/' or more than one among them, is Ask's error, as is a store it cannot
// open or a put that fails. The ask ends within ciHeadAskTimeout.
func (r *CIHeadReads) Ask(ctx context.Context, head CIHead, reason string, now time.Time) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, ciHeadAskTimeout)
	defer cancel()
	kv, err := r.bucket(ctx)
	if err != nil {
		return false, err
	}
	owner, repo, _ := strings.Cut(head.Repo, "/")
	return kvask.Ask(ctx, kv, cievidence.ReadRequest{
		Head:   cievidence.Head{Owner: owner, Repo: repo, SHA: head.HeadSHA},
		Reason: reason, AskedAt: now,
	})
}

// AskForBackfill is the backfill's ask (CIHeadAsk): Ask with ciHeadBackfillReason, whose answer
// that a request already waits is no error.
func (r *CIHeadReads) AskForBackfill(ctx context.Context, head CIHead, now time.Time) error {
	_, err := r.Ask(ctx, head, ciHeadBackfillReason, now)
	return err
}

// bucket is the CI store's handle, opened on r's connection at the first ask that finds none:
// opened, never created, since the store is intake's (the listener makes it). A store that is
// absent, or that Dispatch's NATS grant does not let it open, is the ask's error and leaves no
// handle, so the next ask opens it again; once opened, every ask puts through the one handle. An
// ask waits for another's open in flight, which ends within that ask's own bound.
func (r *CIHeadReads) bucket(ctx context.Context) (jetstream.KeyValue, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.kv != nil {
		return r.kv, nil
	}
	js, err := jetstream.New(r.conn)
	if err != nil {
		return nil, fmt.Errorf("open JetStream to ask intake for a read: %w", err)
	}
	kv, err := js.KeyValue(ctx, cievidence.BucketName)
	if err != nil {
		return nil, fmt.Errorf("open the CI store %s to ask intake for a read: %w", cievidence.BucketName, err)
	}
	r.kv = kv
	return kv, nil
}
