package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

const serverClocksApart = 5 * time.Second

var errOldEnd = errors.New("NATS answers with an old state of the stream")

type streamPlace struct {
	start, handed uint64
	epoch         int64
}

type oldEnd struct {
	place    streamPlace
	epoch    int64
	lowest   uint64
	answered time.Time
	said     time.Time
}

func (o *oldEnd) startAt(ctx context.Context, place streamPlace, stream bus.NotificationStreamState,
	storedAt func(context.Context, uint64) (time.Time, error),
) (start uint64, wentBack bool, err error) {
	olderStream := stream.Epoch < place.epoch
	behind := olderStream || place.handed > stream.LastSeq
	same := o.place == place || olderStream && o.epoch == stream.Epoch && o.place.epoch == place.epoch
	first := !o.unsettled() || !same
	if first {
		o.forget()
		if !behind {
			return place.start, false, nil
		}
		o.epoch, o.lowest, o.answered = stream.Epoch, stream.LastSeq, stream.Now
	}
	o.place = place
	o.lowest = min(o.lowest, stream.LastSeq)
	if olderStream || stream.Epoch != o.epoch {
		o.lowest = 0
	}
	read := min(place.handed, stream.LastSeq)
	if olderStream {
		read = stream.LastSeq
	}
	cut := behind && stream.Replicas == 1
	if !cut && !first && read != 0 {
		stored, err := storedAt(ctx, read)
		if err != nil {
			return 0, false, err
		}
		cut = stored.After(o.answered.Add(serverClocksApart))
	}
	switch {
	case cut && place.start <= o.lowest+1:
		return place.start, true, nil
	case cut:
		return min(max(stream.FirstSeq, 1), stream.LastSeq+1), true, nil
	case behind:
		return 0, false, fmt.Errorf("%w: message %d was handed out, and at %s NATS named message %d as the last of the stream created at %s",
			errOldEnd, place.handed, stream.Now.Format(time.RFC3339Nano), stream.LastSeq, time.UnixMicro(stream.Epoch).UTC().Format(time.RFC3339Nano))
	}
	o.forget()
	return place.start, false, nil
}

func (o *oldEnd) unsettled() bool { return !o.answered.IsZero() }

func (o *oldEnd) forget() { *o = oldEnd{said: o.said} }

func (o *oldEnd) due(now time.Time) bool {
	if !o.said.IsZero() && now.Sub(o.said) < standbyLogEvery {
		return false
	}
	o.said = now
	return true
}
