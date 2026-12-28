package envoyload

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestARequestWithALostAnswerEndsWithinItsOwnLimit(t *testing.T) {
	t.Parallel()
	const limit, subject, api = 100 * time.Millisecond, "notifications.load.lost", "lost.api"
	state := "notifications.legion." + profileStateProject + ".state"
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	for _, silent := range []string{subject, state, api + ".>"} {
		if _, err := conn.Subscribe(silent, func(*nats.Msg) {}); err != nil {
			t.Fatal(err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	w, _ := timingTestWorkload(t)
	var err error
	if w.js, err = jetstream.NewWithAPIPrefix(conn, api, jetstream.WithDefaultTimeout(limit)); err != nil {
		t.Fatal(err)
	}
	if w.legacy, err = conn.JetStream(nats.APIPrefix(api), nats.MaxWait(limit)); err != nil {
		t.Fatal(err)
	}
	run, cancel := context.WithTimeout(testwait.Context(t), 25*time.Second)
	t.Cleanup(cancel)
	work := workContext{run}
	source, err := newProfileStateSource(run, "http://dispatch.invalid")
	if err != nil {
		t.Fatal(err)
	}
	profile := &profileRuntime{work: w, state: source, stateBase: 1, terminal: 2, until: time.Now().Add(20 * time.Second)}
	for _, row := range []struct {
		name    string
		request func() error
	}{
		{"an offered publish", func() error { return w.publishOffered(work, subject, json.RawMessage(`{}`)) }},
		{"a state publish inside its measured window", func() error { return profile.publishState(work, resolvedPublication{sequence: 1}) }},
		{"a stored publish", func() error { return w.publishStored(work, subject, []byte(`{}`)) }},
		{"a role claim's read", func() error { _, err := w.readRoleClaim(work, "load-role-0"); return err }},
		{"a stored message's read", func() error { _, err := w.legacy.GetMsg("lost", 1, nats.Context(work)); return err }},
		{"a request on the connection", func() error { _, err := requestNATS(work, conn, subject, nil); return err }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			began := time.Now()
			err := row.request()
			if took := time.Since(began); err == nil || took > natsRequestLimit+5*time.Second {
				t.Fatalf("the request ended after %s with error %v, want it unanswered at its own limit, not at the run's end", took, err)
			}
			if status := loadErrorStatus(err); status != loadTimeout {
				t.Errorf("the lost answer reads as %q, want %q", status, loadTimeout)
			}
		})
	}
}

func TestAnObserversHookSeesTheRunsDeadlineAndTheEventItWrapsDoesNot(t *testing.T) {
	t.Parallel()
	run, cancel := context.WithTimeout(t.Context(), time.Hour)
	defer cancel()
	want, _ := run.Deadline()
	e, _, _ := newEventTestContext(t, 3)
	var hook, maker context.Context
	inner := func(ctx context.Context) (EventRecord, error) {
		maker = ctx
		return EventRecord{}, nil
	}
	wrapped := e.bracketed(ScheduledEvent{Name: "reconnect_all"}, func(ctx context.Context, _ *EventContext, _ ScheduledEvent, run func(context.Context) (EventRecord, error)) (EventRecord, error) {
		hook = ctx
		return run(ctx)
	}, inner)
	if _, err := wrapped(workContext{run}); err != nil {
		t.Fatal(err)
	}
	if at, ok := hook.Deadline(); !ok || !at.Equal(want) {
		t.Errorf("the hook's deadline is %v (%t), want the run's %v", at, ok, want)
	}
	if at, ok := maker.Deadline(); ok {
		t.Errorf("the event sees the deadline %v, so its requests have no limit of their own", at)
	}
}
