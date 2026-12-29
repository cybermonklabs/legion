package delivery

import (
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
)

// A take-over of a durable whose stream one read shows created after it starts no later than the
// floor rule alone starts for that read: after the floor, or after the stream's last message for a
// durable that delivered nothing. It starts lower, at the first message the stream holds, where
// that message lies below the floor rule's start, and only then does the plan name the start it
// moved (pastEnd), which the take-over logs at ERROR and counts.
//
// The first row is the read the red team named: a durable with floor 2, and a stream created after
// it that holds 10 to 12. Fails at 12dce21d, where a stream created after the durable moves the
// start to the first message the stream holds whatever the floor: the take-over plans 10 and names
// 3 as moved, so a stream created again before the create, holding 1 to 12, loses 3 to 9. The
// rows that name no moved start fail there too: the plan names the floor rule's start as moved
// though the take-over starts there.
func TestATakeOverOfADurableWhoseStreamWasCreatedAfterItStartsNoLaterThanTheFloorRuleForTheSameRead(t *testing.T) {
	t.Parallel()
	durableCreated := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	floorTwo := &natsgo.ConsumerInfo{
		Config:   natsgo.ConsumerConfig{OptStartSeq: 3},
		Created:  durableCreated,
		AckFloor: natsgo.SequenceInfo{Stream: 2, Consumer: 2}, Delivered: natsgo.SequenceInfo{Stream: 2, Consumer: 2},
	}
	tip := &natsgo.ConsumerInfo{Created: durableCreated}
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
			name:     "a durable with floor 2 on a stream that holds 1 to 12 starts at 1, the stream's first message, below the sequence after its floor",
			deployed: floorTwo,
			ends:     streamEnds{first: 1, last: 12},
			want:     startPlan{start: 1, pastEnd: 3},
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
			name:     "a durable that delivered nothing, on a stream that holds 4 to 12, starts at 4, the stream's first message, not after its last",
			deployed: tip,
			ends:     streamEnds{first: 4, last: 12},
			want:     startPlan{start: 4, pastEnd: 13},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ends := row.ends
			ends.created = durableCreated.Add(time.Minute)
			if !streamCreatedAfter(row.deployed, ends) {
				t.Fatalf("control: the read of a stream created at %s does not show it created after the durable, created at %s", ends.created, row.deployed.Created)
			}
			if got := takeOverStart(row.deployed, ends); got != row.want {
				t.Fatalf("the take-over plans %+v, want %+v", got, row.want)
			}
		})
	}
}
