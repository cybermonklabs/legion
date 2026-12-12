package main

import (
	"encoding/json"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The backlog publisher publishes each planned envelope on its session's agent subject under no
// project, and the envelope it stores there names that subject as its topic: a stream that
// captures every agent subject holds one message on each session's no-project subject and none
// in the old form.
func TestTheBacklogPublishesOnTheNoProjectSubject(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	js, err := testnats.Connect(t, url).JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "BACKLOG", Subjects: []string{contracts.AgentTopicPrefix + ">"}}); err != nil {
		t.Fatalf("add a stream of every agent subject: %v", err)
	}
	plans := planBacklog(2, 1, time.Millisecond, 900)
	sum, err := publishBacklog(url, plans, time.Minute)
	if err != nil {
		t.Fatalf("publish the backlog: %v", err)
	}
	if sum.Published != len(plans) || sum.PublishErrors != 0 || sum.Pending != 0 {
		t.Fatalf("summary %+v, want each of the %d envelopes stored", sum, len(plans))
	}
	info, err := js.StreamInfo("BACKLOG", &nats.StreamInfoRequest{SubjectsFilter: contracts.AgentTopicPrefix + ">"})
	if err != nil {
		t.Fatalf("read the stream: %v", err)
	}
	want := map[string]uint64{}
	for _, p := range plans {
		want[contracts.AgentSubject(contracts.NoProject, p.Session)] = 1
	}
	if !maps.Equal(info.State.Subjects, want) {
		t.Fatalf("the stream holds %v, want one message on each session's no-project subject %v", info.State.Subjects, want)
	}
	for _, subject := range slices.Sorted(maps.Keys(want)) {
		stored, err := js.GetLastMsg("BACKLOG", subject)
		if err != nil {
			t.Fatalf("read the message on %s: %v", subject, err)
		}
		var envelope contracts.Envelope
		if err := json.Unmarshal(stored.Data, &envelope); err != nil {
			t.Fatalf("decode the message on %s: %v", subject, err)
		}
		if envelope.Topic != subject {
			t.Errorf("the message on %s names topic %q, want the subject it is stored on", subject, envelope.Topic)
		}
	}
}
