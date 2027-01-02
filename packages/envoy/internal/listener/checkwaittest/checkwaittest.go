// Package checkwaittest publishes the settlements that tests of the check wait wait for.
package checkwaittest

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
)

// PublishSettlement stores sha as a settled head of the pull request and publishes its settlement on
// subject. It returns the payload that a wait for sha answers.
func PublishSettlement(t *testing.T, client *bus.Client, subject, repo string, pr int, sha string) string {
	t.Helper()
	owner, name, _ := strings.Cut(repo, "/")
	state := cistore.State{
		Owner: owner, Repo: name, Number: fmt.Sprint(pr), SHA: sha, Generation: 1,
		SettledEmitted: true, EmittedCount: 1,
		Checks: map[string]cistore.Check{"test": {Name: "test", Status: "completed", Conclusion: "success", CheckRunID: 12}},
	}
	records, err := bus.EnsureKeyValue(t.Context(), client.Connection(), client.JS(), &nats.KeyValueConfig{
		Bucket: bus.CIStateBucket, Storage: nats.FileStorage, TTL: bus.CIStateBucketMaxAge,
	})
	if err != nil {
		t.Fatal(err)
	}
	data, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := records.Put(cistore.Key(owner, name, state.Number, sha), data); err != nil {
		t.Fatal(err)
	}
	payload, err := json.Marshal(cistore.SummaryOf(state))
	if err != nil {
		t.Fatal(err)
	}
	Publish(t, client, NewEnvelope("github", subject, string(payload)))
	return string(payload)
}

// Publish returns once the server has taken item.
func Publish(t *testing.T, client *bus.Client, item contracts.Envelope) {
	t.Helper()
	if err := client.Publish(item); err != nil {
		t.Fatalf("publish %s: %v", item.Topic, err)
	}
	if err := client.Conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the publish of %s: %v", item.Topic, err)
	}
}

// NewEnvelope returns an envelope that no other one is a copy of.
func NewEnvelope(source, topic, message string) contracts.Envelope {
	eventID := "evt-" + id.New()
	return contracts.Envelope{
		EventID:        eventID,
		Source:         source,
		SourceEventID:  eventID,
		Topic:          topic,
		DedupeKey:      "live-topics-test." + eventID,
		IssuedAt:       contracts.NowMillis(),
		PayloadSummary: message,
		Payload:        message,
		TraceID:        "trace-" + eventID,
	}
}
