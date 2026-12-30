package delivery

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

const serverClocksApart = 5 * time.Second

var errOldEnd = errors.New("NATS answers with an old state of the stream")

type streamPlace struct {
	start, handed uint64
	epoch         int64
}

type oldEnd struct {
	place    streamPlace
	lowest   uint64
	answered time.Time
	said     time.Time
}

func (o *oldEnd) startAt(ctx context.Context, place streamPlace, stream bus.NotificationStreamState,
	storedAt func(context.Context, uint64) (time.Time, error),
) (start uint64, wentBack bool, err error) {
	olderStream := stream.Epoch < place.epoch
	behind := olderStream || place.handed > stream.LastSeq
	first := o.answered.IsZero() || o.place != place
	if first {
		o.forget()
		if !behind {
			return place.start, false, nil
		}
		o.place, o.lowest, o.answered = place, stream.LastSeq, stream.Now
	}
	o.lowest = min(o.lowest, stream.LastSeq)
	cut := behind && stream.Replicas == 1
	if read := min(place.handed, stream.LastSeq); !cut && !first && read != 0 {
		stored, err := storedAt(ctx, read)
		if err != nil {
			return 0, false, err
		}
		cut = stored.After(o.answered.Add(serverClocksApart))
	}
	switch {
	case cut && !olderStream && place.start <= o.lowest+1:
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

func (o *oldEnd) forget() { *o = oldEnd{said: o.said} }

func (o *oldEnd) due(now time.Time) bool {
	if !o.said.IsZero() && now.Sub(o.said) < standbyLogEvery {
		return false
	}
	o.said = now
	return true
}
