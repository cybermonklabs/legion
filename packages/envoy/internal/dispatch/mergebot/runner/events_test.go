package runner

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatsstream"
)

// serverGrant is a natsgrant grant in the shape testnats.StartGranted takes, its deny lists kept.
func serverGrant(grant natsgrant.Permissions) testnats.Grant {
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: grant.Publish, Deny: grant.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: grant.Subscribe, Deny: grant.SubscribeDeny},
	}
}

// grantedUser is one identity of the events test: its seed and the grant natsgrant gives it.
type grantedUser struct {
	name  string
	grant natsgrant.Permissions
	seed  string
}

// connectAs connects to uri as the nkey user seed signs for.
func connectAs(t *testing.T, uri, seed, name string, opts ...natsgo.Option) *natsgo.Conn {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, uri, seed, append([]natsgo.Option{natsgo.Name(t.Name() + "/" + name)}, opts...)...)
	if err != nil {
		t.Fatalf("connect as %s: %v", name, err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// refusal is the error the server answered conn's publishes with, read after a round trip: the
// server answers a refused publish before the round trip's PONG, and the client records that
// answer as the connection's last error when it reads it, so the read needs no wait of its own.
func refusal(t *testing.T, conn *natsgo.Conn) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if err := conn.FlushWithContext(ctx); err != nil {
		t.Fatalf("round trip: %v", err)
	}
	return conn.LastError()
}

// storedOn counts the messages the notification stream holds on subject.
func storedOn(t *testing.T, js natsgo.JetStreamContext, subject string) uint64 {
	t.Helper()
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: subject})
	if err != nil {
		t.Fatalf("read the stream's subjects: %v", err)
	}
	return info.State.Subjects[subject]
}

// Against a real NATS server, its users holding the grants natsgrant gives them and the
// notification stream provisioned as the deployment provisions it, the publisher OpenPublisher
// dials (the runner's identity, on its own inbox prefix) gets the stream's acknowledgement and
// stores a run's event once however often it is published: each try carries the event's identity
// as its Nats-Msg-Id. The stored message is a listenerwire envelope of the run's identity and the
// kind's own fields. A publish on the runner's subject family by Dispatch's, a daemon's or a
// listener's identity is refused by the server. Last, the runner's identity publishes the same
// bytes twice without the header: the server takes both and the stream stores both, so the one
// message above is the header's doing and the refusals above are the grants' doing.
func TestTheRunnersEventsAreStoredOnceAndOnlyTheRunnerPublishesThem(t *testing.T) {
	t.Parallel()
	users := []*grantedUser{
		{name: "merge bot runner", grant: natsgrant.MergeBotRunner()},
		{name: "dispatch", grant: natsgrant.Dispatch("events-machine")},
		{name: "daemon", grant: natsgrant.Daemon()},
		{name: "listener", grant: natsgrant.Listener("events-machine")},
	}
	var granted []testnats.GrantedUser
	for _, u := range users {
		var public string
		u.seed, public = testnats.User(t)
		granted = append(granted, testnats.GrantedUser{Public: public, Grant: serverGrant(u.grant)})
	}
	server := testnats.StartGranted(t, granted...)
	bustest.ProvisionStream(t, []string{server.AdminURL}, testnatsstream.Settings{Environment: testnats.SeedOnly("")})
	admin := testnats.Connect(t, server.AdminURL)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the administrator's JetStream client: %v", err)
	}

	publisher, closer, err := dialPublisher([]string{server.URL()}, "legion", testnats.SeedOnly(users[0].seed))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closer.Close() })
	event := Event{Kind: EventStarted, RunID: "run-a", Repository: "owner/name", StagingID: stagingA, Push: 1, SHA: shaA, Arch: "x86_64",
		OccurredAt: time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC), ExecutorService: "executor.example.invalid:443/legion", RequestedTargets: 3, SelectionDigest: strings.Repeat("a", 64)}
	// Publish returns once the stream's acknowledgement reaches the runner's own inbox; the
	// second try's acknowledgement is the stream's answer to a duplicate.
	for try := range 2 {
		if err := publisher.Publish(t.Context(), event); err != nil {
			t.Fatalf("publish %d of the started event: %v", try+1, err)
		}
	}
	subject := contracts.MergeBotRunSubject("legion", "started")
	if n := storedOn(t, js, subject); n != 1 {
		t.Fatalf("the stream holds %d messages of the event published twice, want 1", n)
	}
	stored, err := js.GetLastMsg(bus.Stream, subject)
	if err != nil {
		t.Fatal(err)
	}
	if id := stored.Header.Get(natsgo.MsgIdHdr); id != "run-a:started" {
		t.Errorf("the stored message's Nats-Msg-Id is %q, want run-a:started", id)
	}
	var envelope listenerwire.Envelope
	if err := json.Unmarshal(stored.Data, &envelope); err != nil {
		t.Fatalf("the stored message is no envelope: %v", err)
	}
	var payload map[string]any
	if err := json.Unmarshal([]byte(envelope.Payload), &payload); err != nil {
		t.Fatalf("the envelope's payload is no JSON object: %v", err)
	}
	for key, want := range map[string]any{
		"source_event_id": "run-a:started", "run_id": "run-a", "repository": "owner/name", "staging_id": stagingA,
		"push": float64(1), "sha": shaA, "arch": "x86_64", "occurred_at": "2026-12-20T08:00:00Z",
		"executor_service": "executor.example.invalid:443/legion", "requested_targets": float64(3), "selection_digest": strings.Repeat("a", 64),
	} {
		if payload[key] != want {
			t.Errorf("the payload's %s is %v, want %v", key, payload[key], want)
		}
	}
	if envelope.SourceEventID != "run-a:started" || envelope.Topic != subject {
		t.Errorf("the envelope names %q on %q, want run-a:started on %s", envelope.SourceEventID, envelope.Topic, subject)
	}

	for _, u := range users[1:] {
		conn := connectAs(t, server.URL(), u.seed, u.name)
		if err := conn.Publish(subject, []byte("not the runner")); err != nil {
			t.Fatalf("send %s's publish: %v", u.name, err)
		}
		if err := refusal(t, conn); !errors.Is(err, natsgo.ErrPermissionViolation) || !strings.Contains(err.Error(), subject) {
			t.Fatalf("%s's publish on %s: got %v, want a permissions violation naming the subject", u.name, subject, err)
		}
	}
	if n := storedOn(t, js, subject); n != 1 {
		t.Fatalf("the stream holds %d messages after the other identities' publishes, want still 1", n)
	}

	runner := connectAs(t, server.URL(), users[0].seed, users[0].name, natsgo.CustomInboxPrefix(natsgrant.MergeBotRunnerInbox))
	raw, err := runner.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	unmarked := contracts.MergeBotRunSubject("legion", "finished")
	for range 2 {
		if _, err := raw.PublishMsg(&natsgo.Msg{Subject: unmarked, Data: stored.Data}, natsgo.Context(t.Context())); err != nil {
			t.Fatalf("publish without the header: %v", err)
		}
	}
	if err := refusal(t, runner); err != nil {
		t.Fatalf("the server refused the runner's own publishes: %v", err)
	}
	if n := storedOn(t, js, unmarked); n != 2 {
		t.Fatalf("the stream holds %d messages of two publishes without the header, want 2", n)
	}
}

// Every Event field crosses the bus in the kind that carries it: a field the codec misses comes
// back zero for every kind. Each kind's payload holds the common keys and its own group's, the
// group written even when zero, and a payload read as another kind is refused by its identity.
func TestEventPayloadCarriesEveryFieldAndOnlyItsKindsKeys(t *testing.T) {
	t.Parallel()
	full := Event{}
	fields := reflect.ValueOf(&full).Elem()
	for i := range fields.NumField() {
		f, name := fields.Field(i), fields.Type().Field(i).Name
		switch {
		case name == "OccurredAt":
			full.OccurredAt = time.Date(2026, 12, 20, 9, 0, 0, 1, time.FixedZone("UTC+1", 3600))
		case f.Kind() == reflect.String:
			f.SetString(name)
		case f.Kind() == reflect.Int:
			f.SetInt(int64(i + 1))
		default:
			t.Fatalf("Event.%s is a %s, which this test cannot fill", name, f.Kind())
		}
	}
	common := []string{"source_event_id", "run_id", "repository", "staging_id", "push", "sha", "arch", "occurred_at"}
	groups := map[EventKind][]string{
		EventStarted:     {"executor_service", "requested_targets", "selection_digest"},
		EventFinished:    {"verdict", "cause", "failed_targets", "failed_targets_digest"},
		EventUnavailable: {"reason", "detail", "failures_seen", "failures_seen_digest"},
		EventPublished:   {"artifact_name", "artifact_digest", "workflow_run_id"},
	}
	carried := make([]bool, fields.NumField())
	for _, kind := range slices.Sorted(maps.Keys(groups)) {
		sent := full
		sent.Kind = kind
		data, err := sent.MarshalPayload()
		if err != nil {
			t.Fatal(err)
		}
		got, err := UnmarshalPayload(kind, data)
		if err != nil {
			t.Fatalf("%s: read back its own payload: %v", kind, err)
		}
		if !got.OccurredAt.Equal(sent.OccurredAt) || got.OccurredAt.Location() != time.UTC {
			t.Errorf("%s: occurred_at came back as %v, want %v in UTC", kind, got.OccurredAt, sent.OccurredAt.UTC())
		}
		got.OccurredAt = sent.OccurredAt
		gotFields, sentFields := reflect.ValueOf(got), reflect.ValueOf(sent)
		for i := range fields.NumField() {
			switch {
			case gotFields.Field(i).Equal(sentFields.Field(i)):
				carried[i] = true
			case !gotFields.Field(i).IsZero():
				t.Errorf("%s: Event.%s came back as %v, want %v or zero", kind, fields.Type().Field(i).Name, gotFields.Field(i), sentFields.Field(i))
			}
		}
		if _, err := UnmarshalPayload(EventUnavailable, data); kind != EventUnavailable && err == nil {
			t.Errorf("%s's payload read as unavailable was accepted, want its identity refused", kind)
		}

		zero, err := Event{Kind: kind}.MarshalPayload()
		if err != nil {
			t.Fatal(err)
		}
		var keys map[string]any
		if err := json.Unmarshal(zero, &keys); err != nil {
			t.Fatal(err)
		}
		want := append(slices.Clone(common), groups[kind]...)
		slices.Sort(want)
		if got := slices.Sorted(maps.Keys(keys)); !slices.Equal(got, want) {
			t.Errorf("%s's zero payload has keys %v, want %v", kind, got, want)
		}
	}
	for i, ok := range carried {
		if !ok {
			t.Errorf("Event.%s does not cross the bus in any kind", fields.Type().Field(i).Name)
		}
	}
}
