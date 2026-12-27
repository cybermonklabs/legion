package outbox

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

func TestAHandoverFindsTheCopyItKeptWithNoSearchOfTheLane(t *testing.T) {
	t.Parallel()
	const role, between = "kept-far-outbox", 20
	_, url := testnats.Start(t)
	bustest.ProvisionStream(t, []string{url}, testnatsstream.Settings{})
	reads := bustest.StartUnreadableReads(t, url)
	client, err := bus.Connect([]string{reads.URL()})
	if err != nil {
		t.Fatalf("connect through the relay: %v", err)
	}
	t.Cleanup(func() { bustest.Close(t, client) })
	ctx := testwait.Context(t)
	keep := func(role string, item contracts.Envelope) uint64 {
		t.Helper()
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := client.JS().Publish(bus.KeptRoleSubject(role), data, natsgo.Context(ctx))
		if err != nil {
			t.Fatalf("keep a copy for role %s: %v", role, err)
		}
		return ack.Sequence
	}
	end := func(role string, kept uint64) {
		t.Helper()
		body, err := json.Marshal(bus.KeptRoleCursor{Kept: kept})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := client.PublishCursorAt(ctx, bus.KeptRoleCursorSubject(role), body, 0); err != nil {
			t.Fatalf("end role %s's copy at %d: %v", role, kept, err)
		}
	}
	copyOf := func(role, event string) contracts.Envelope {
		return contracts.Envelope{EventID: event, Source: "dispatch", Topic: contracts.RoleTopicPrefix + role, DedupeKey: "dispatch-" + event}
	}
	end("first", keep("first", copyOf("first", "1")))
	end(role, keep(role, copyOf(role, "2")))
	for i := range between {
		other := fmt.Sprintf("other-%d", i)
		end(other, keep(other, copyOf(other, fmt.Sprintf("1%02d", i))))
	}
	item := copyOf(role, "3")
	kept := keep(role, item)

	before := len(reads.Reads())
	leads, seq, err := keptCopyLeadsTheLane(ctx, client, role, item, 0)
	if err != nil || !leads || seq != kept {
		t.Fatalf("the copy just kept at %d leads role %s's lane: %t at %d (%v), want it to", kept, role, leads, seq, err)
	}
	for _, read := range reads.Reads()[before:] {
		if read.Kind == bustest.NextRead && read.Subject == bus.KeptRoleSubject(role) && read.Seq != kept {
			t.Errorf("a search of role %s's lane started at %d, want it only at the lane's copy, at %d: the server holds every publish while a search crosses blocks", role, read.Seq, kept)
		}
	}
}

type cutKeptWalk struct {
	KeptLaneReader
	starts []uint64
}

func (w *cutKeptWalk) NextKeptMessage(ctx context.Context, subject string, seq uint64) (bus.StoredMessage, uint64, error) {
	w.starts = append(w.starts, seq)
	if len(w.starts) == 1 {
		return bus.StoredMessage{}, seq + 1, context.DeadlineExceeded
	}
	return w.KeptLaneReader.NextKeptMessage(ctx, subject, seq)
}

func TestAnExpiryReadThatRanOutOfTimeGoesOnFromWhereItStopped(t *testing.T) {
	ctx := context.Background()
	rig := newRoleRig(t)
	const role = "expiry-read-cut"
	walk := &cutKeptWalk{KeptLaneReader: rig.client}
	deps := rig.deps()
	deps.KeptLanes = walk
	outbox := holding(t, deps)
	event := expiredOnce(t, rig, outbox, role)

	if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); !full || failed {
		t.Fatalf("the read that ran out of time answered full %t, failed %t; want it to ask for another pass at once", full, failed)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 0 {
		t.Fatalf("the read that ran out of time recorded %+v, want nothing yet", rows)
	}
	if full, failed := outbox.readKeptExpiries(ctx, unfenced{}); full || failed {
		t.Fatalf("the next read answered full %t, failed %t; want it to reach the notices' end", full, failed)
	}
	if len(walk.starts) < 2 || walk.starts[1] != walk.starts[0]+1 {
		t.Fatalf("the reads started at %v, want the second where the first stopped", walk.starts)
	}
	if rows := expiryRows(t, rig.database, event.ID, role); len(rows) != 1 {
		t.Fatalf("the notice past the cut left %+v, want its one record", rows)
	}
}
