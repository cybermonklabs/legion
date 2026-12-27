package rolestore

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/nats-io/nats.go"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

const (
	// marksHold matches the barrier of a hold of the whole store, in both forms that its writers use.
	marksHold = "hold.>"
	// marksAtOnce is how many marks Standing reads side by side.
	marksAtOnce = 16

	reconciledGet = "$JS.API.DIRECT.GET.KV_" + native.FanoutBucket + ".$KV." + native.FanoutBucket + "." + native.MarksReconciledKey
)

// marks reads the suspend marks that fan-out writes.
type marks struct{ marks *Bucket }

// history tells the store of the marks from one that was made again or restored.
type history struct {
	id      string
	created int64
}

// Read believes a standing mark at once. It believes an ended one, or none, only if no newer mark can be
// missing, and if the store was the same one before and after it looked.
func (m marks) Read(ctx context.Context, session string) (rolelease.Mark, error) {
	before, missing := m.whole(ctx, native.HeldKeyPrefix+session)
	mark, err := m.mark(ctx, session)
	switch {
	case err != nil:
		return rolelease.Mark{}, err
	case mark.Stands == rolelease.Yes:
		return mark, nil
	case missing != nil:
		return rolelease.Mark{}, missing
	}
	if err := m.same(ctx, before); err != nil {
		return rolelease.Mark{}, err
	}
	return mark, nil
}

func (m marks) Standing(ctx context.Context) (map[string]rolelease.Mark, error) {
	before, err := m.whole(ctx, native.HeldKeyPrefix+"*")
	if err != nil {
		return nil, err
	}
	keys, err := m.marks.Keys(ctx, native.MarkRecordKeyPrefix+"*")
	if err != nil {
		return nil, err
	}
	read := make([]rolelease.Mark, len(keys))
	group, each := errgroup.WithContext(ctx)
	group.SetLimit(marksAtOnce)
	for i, key := range keys {
		group.Go(func() (err error) {
			read[i], err = m.mark(each, strings.TrimPrefix(key, native.MarkRecordKeyPrefix))
			return err
		})
	}
	if err := group.Wait(); err != nil {
		return nil, err
	}
	standing := map[string]rolelease.Mark{}
	for i, key := range keys {
		if read[i].Stands == rolelease.Yes {
			standing[strings.TrimPrefix(key, native.MarkRecordKeyPrefix)] = read[i]
		}
	}
	return standing, m.same(ctx, before)
}

// mark reads the session's record. Fan-out never leaves a delete marker, so one is an error like any
// other record that cannot be read. A session without a record has no end that still counts: fan-out keeps
// an ended mark for days, and the rules ask about the last minutes.
func (m marks) mark(ctx context.Context, session string) (rolelease.Mark, error) {
	key := native.MarkRecordKeyPrefix + session
	stored, err := m.marks.Read(ctx, key)
	if err != nil {
		return rolelease.Mark{}, err
	}
	if stored.Revision == 0 {
		return rolelease.Mark{Stands: rolelease.No}, nil
	}
	record, err := native.DecodeMarkRecord(stored.Value)
	if err != nil {
		return rolelease.Mark{}, fmt.Errorf("%s: %w", key, err)
	}
	if record.Ended != nil {
		return rolelease.Mark{Stands: rolelease.No, EndedAt: record.Ended.At}, nil
	}
	return rolelease.Mark{
		Stands: rolelease.Yes, Number: record.N, Actor: record.Actor, Binding: record.BindingGeneration, Lane: record.Lane, Sees: record.Visibility(),
	}, nil
}

// reconciled is fan-out's word about the marks. Its bucket holds a secret beside it, so the service may
// send this one direct get to it and nothing else. A server that is behind can answer: an old word names
// another store or another generation, so it never makes the marks whole.
func (m marks) reconciled(ctx context.Context) (native.MarksReconciled, error) {
	answer, err := atLeader(ctx, func(ctx context.Context) (*nats.Msg, error) {
		return onConn{m.marks.conn}.RequestWithContext(ctx, reconciledGet, nil)
	})
	if err != nil {
		return native.MarksReconciled{}, fmt.Errorf("read %s: %w", native.MarksReconciledKey, err)
	}
	return native.DecodeMarksReconciled(answer.Data)
}

// whole is an error if a mark can be missing: fan-out has not yet reconciled this store after a loss, or
// a hold of the store or of the sessions under held stands. Any message under such a key is a hold, a
// delete marker too.
func (m marks) whole(ctx context.Context, held string) (history, error) {
	now, err := m.history(ctx)
	if err != nil {
		return history{}, err
	}
	reconciled, err := m.reconciled(ctx)
	if err != nil {
		return history{}, err
	}
	stored, err := m.marks.Read(ctx, native.ReconcileGenKey)
	if err != nil {
		return history{}, err
	}
	last := native.ReconcileGen{Ended: true}
	if stored.Revision != 0 {
		if last, err = native.DecodeReconcileGen(stored.Value); err != nil {
			return history{}, err
		}
	}
	if now.id == "" || reconciled.MarksStreamID != now.id || !last.Ended || reconciled.Generation != last.Generation {
		return history{}, fmt.Errorf("a suspend mark can be missing: fan-out reconciled generation %d of store %q, and this is generation %d (ended %t) of store %q",
			reconciled.Generation, reconciled.MarksStreamID, last.Generation, last.Ended, now.id)
	}
	for _, filter := range []string{marksHold, held} {
		holds, err := m.marks.Keys(ctx, filter)
		if err != nil {
			return history{}, err
		}
		if len(holds) > 0 {
			return history{}, fmt.Errorf("a suspend mark can be missing: %s stands", holds[0])
		}
	}
	return now, nil
}

func (m marks) history(ctx context.Context) (history, error) {
	info, err := m.marks.info(ctx)
	return history{id: info.Config.Metadata[bus.StreamIDMetadataKey], created: info.Created.UnixNano()}, err
}

func (m marks) same(ctx context.Context, before history) error {
	now, err := m.history(ctx)
	if err == nil && now != before {
		err = errors.New("the store of the suspend marks was made again while it was read")
	}
	return err
}
