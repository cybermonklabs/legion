package scan

import (
	"context"

	"github.com/sjawhar/envoy/internal/fanout/protocol"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// contextRecords is the head-record adapter's bucket at its stream's leader on the partition's
// connection: its reads carry the bucket's identity and leader fence (store.LeaderBucket.Value).
func (l *marksLoop) contextRecords() store.LeaderBucket {
	p := l.p
	return store.LeaderBucket{Client: p.client, Log: p.log, Unreadable: p.cfg.Unreadable}
}

// readStoredContextHead is the raw lifecycle read of key's stored head: its head key's newest value
// at envoy_context_records' leader, read at minimumRevision (store.LeaderBucket.Value), decoded.
// False is the leader's confirmed absence, and an error proves nothing.
func (l *marksLoop) readStoredContextHead(ctx context.Context, key protocol.ContextKey, minimumRevision uint64) (listenerwire.CatchupContextHead, bool, error) {
	headKey, err := native.ContextHeadKey(key.Session, key.Context)
	if err != nil {
		return listenerwire.CatchupContextHead{}, false, err
	}
	value, ok, err := l.contextRecords().Value(ctx, headKey, minimumRevision)
	if err != nil || !ok {
		return listenerwire.CatchupContextHead{}, false, err
	}
	head, err := listenerwire.DecodeCatchup[listenerwire.CatchupContextHead](value)
	if err != nil {
		return listenerwire.CatchupContextHead{}, false, err
	}
	return head, true, nil
}
