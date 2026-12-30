package delivery

import (
	"testing"

	natsgo "github.com/nats-io/nats.go"
)

func TestATakeOverKeepsThePlannedStartAtOrBelowTheStreamsNextSequence(t *testing.T) {
	t.Parallel()
	floorTwo := &natsgo.ConsumerInfo{
		Config:   natsgo.ConsumerConfig{OptStartSeq: 3},
		AckFloor: natsgo.SequenceInfo{Stream: 2, Consumer: 2}, Delivered: natsgo.SequenceInfo{Stream: 2, Consumer: 2},
	}
	tip := &natsgo.ConsumerInfo{}
	for _, row := range []struct {
		name     string
		deployed *natsgo.ConsumerInfo
		ends     streamEnds
		want     startPlan
	}{
		{
			name:     "a durable with floor 2 on a stream that holds 10 to 12 starts at 3, the sequence after its floor, below the stream's first message",
			deployed: floorTwo,
			ends:     streamEnds{first: 10, last: 12},
			want:     startPlan{start: 3},
		},
		{
			name:     "a durable with floor 2 on a stream that holds 3 to 12 starts at 3 and names no moved start",
			deployed: floorTwo,
			ends:     streamEnds{first: 3, last: 12},
			want:     startPlan{start: 3},
		},
		{
			name:     "a durable with floor 2 on a stream that holds 1 to 12 starts at 3 and names no moved start",
			deployed: floorTwo,
			ends:     streamEnds{first: 1, last: 12},
			want:     startPlan{start: 3},
		},
		{
			name:     "a durable that delivered nothing, on a stream that never stored a message, starts at 1 and names no moved start",
			deployed: tip,
			want:     startPlan{start: 1},
		},
		{
			name:     "a durable that delivered nothing, on a stream whose messages up to 5 were all removed, starts at 6 and names no moved start",
			deployed: tip,
			ends:     streamEnds{first: 6, last: 5},
			want:     startPlan{start: 6},
		},
		{
			name:     "a durable that delivered nothing, on a stream that holds 4 to 12, starts at 13",
			deployed: tip,
			ends:     streamEnds{first: 4, last: 12},
			want:     startPlan{start: 13},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := takeOverStart(row.deployed, row.ends); got != row.want {
				t.Fatalf("the take-over plans %+v, want %+v", got, row.want)
			}
		})
	}
}
