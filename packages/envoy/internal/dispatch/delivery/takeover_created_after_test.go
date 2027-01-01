package delivery

import (
	"context"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
)

func TestATakeOverKeepsThePlannedStartAtOrBelowTheStreamsNextSequence(t *testing.T) {
	t.Parallel()
	floorTwo := &natsgo.ConsumerInfo{
		Config:   natsgo.ConsumerConfig{OptStartSeq: 3},
		AckFloor: natsgo.SequenceInfo{Stream: 2, Consumer: 2}, Delivered: natsgo.SequenceInfo{Stream: 2, Consumer: 2},
	}
	tip := &natsgo.ConsumerInfo{}
	for _, row := range []struct {
		name        string
		deployed    *natsgo.ConsumerInfo
		first, last uint64
		start       uint64
	}{
		{
			name:     "a durable with floor 2 on a stream that holds 10 to 12 starts at 3, the sequence after its floor, below the stream's first message",
			deployed: floorTwo, first: 10, last: 12,
			start: 3,
		},
		{
			name:     "a durable with floor 2 on a stream that holds 3 to 12 starts at 3 and names no moved start",
			deployed: floorTwo, first: 3, last: 12,
			start: 3,
		},
		{
			name:     "a durable with floor 2 on a stream that holds 1 to 12 starts at 3 and names no moved start",
			deployed: floorTwo, first: 1, last: 12,
			start: 3,
		},
		{
			name:     "a durable that delivered nothing, on a stream that never stored a message, starts at 1 and names no moved start",
			deployed: tip,
			start:    1,
		},
		{
			name:     "a durable that delivered nothing, on a stream whose messages up to 5 were all removed, starts at 6 and names no moved start",
			deployed: tip, first: 6, last: 5,
			start: 6,
		},
		{
			name:     "a durable that delivered nothing, on a stream that holds 4 to 12, starts at 13",
			deployed: tip, first: 4, last: 12,
			start: 13,
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			plan := takeOverStart(row.deployed, 0, row.last)
			var ends oldEnd
			stream := bus.NotificationStreamState{FirstSeq: row.first, LastSeq: row.last, Epoch: 7, Now: time.Date(2026, 12, 31, 0, 0, 0, 0, time.UTC), Replicas: 1}
			start, wentBack, err := ends.StartAt(context.Background(), bus.StreamPlace{Start: plan.start, Handed: plan.handed}, stream,
				func(context.Context, uint64) (time.Time, error) {
					t.Fatal("the take-over asked when a message was stored, though the stream holds what the durable was handed")
					return time.Time{}, nil
				})
			if err != nil || start != row.start || wentBack {
				t.Fatalf("the take-over plans %+v and starts at %d (went back %t, %v), want %d, not moved", plan, start, wentBack, err, row.start)
			}
		})
	}
}
