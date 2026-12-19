package envoyload

import (
	"context"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// Each of the eleven axes of the offered load comes from the tracker's own record over the steady
// window [start, end), two minutes here, and from no metric of a program: a record just before the
// window and one at its end count in none of them. The message stored on a team topic no session
// follows, which no session ever received, still counts in its family's rate and in its minute's
// burst: without it the first minute would hold 3, as the second does.
func TestTheRunRecordsEachAxisOfItsOfferedLoad(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Minute)
	at := func(offset time.Duration) time.Time { return start.Add(offset) }
	tracker := NewOfferedTracker()

	// The stream as the ordered ledger read it, in stream order.
	stored := []StoredMessage{
		{StreamSeq: 1, Subject: "notifications.github.acme.widgets.push", StoredAt: at(-5 * time.Second)},
		{StreamSeq: 2, Subject: contracts.LegacyAgentSubject("ses_a"), StoredAt: at(5 * time.Second)},
		{StreamSeq: 3, Subject: "notifications.github.acme.widgets.pull_request", StoredAt: at(10 * time.Second)},
		{StreamSeq: 4, Subject: bus.DispatchTopicPrefix + "issue.demo.comment.created", StoredAt: at(20 * time.Second)},
		// Stored, followed by no session, received by none.
		{StreamSeq: 5, Subject: "notifications.team.nobody-follows", StoredAt: at(30 * time.Second)},
		{StreamSeq: 6, Subject: "notifications.github.acme.widgets.push", StoredAt: at(70 * time.Second)},
		{StreamSeq: 7, Subject: bus.KeptRoleSubject("reviewer"), StoredAt: at(80 * time.Second), RecipientKind: RecipientRole},
		{StreamSeq: 8, Subject: "notifications.elsewhere.thing", StoredAt: at(90 * time.Second)},
		{StreamSeq: 9, Subject: "notifications.github.acme.widgets.push", StoredAt: end},
	}
	for _, m := range stored {
		if !tracker.RecordStored(m) {
			t.Fatalf("RecordStored(%d) refused a new sequence", m.StreamSeq)
		}
	}
	if tracker.RecordStored(StoredMessage{StreamSeq: 3, Subject: "notifications.github.acme.widgets.push", StoredAt: at(11 * time.Second)}) {
		t.Fatal("RecordStored took sequence 3 a second time")
	}
	wantFamilies := []string{"github", "agent", "github", "dispatch", "team", "github", "envoy_kept", "other", "github"}
	var families []string
	for _, m := range tracker.Stored() {
		families = append(families, m.Family)
	}
	if !slices.Equal(families, wantFamilies) {
		t.Fatalf("the stored families are %v, want %v (bus.SubjectFamily of each subject)", families, wantFamilies)
	}

	for seq, byKind := range map[uint64]map[string]int{
		1: {RecipientSession: 100, RecipientServiceDurable: 100},
		2: {RecipientSession: 1, RecipientRole: 0, RecipientServiceDurable: 0},
		3: {RecipientSession: 2, RecipientRole: 0, RecipientServiceDurable: 4},
		4: {RecipientSession: 1, RecipientRole: 0, RecipientServiceDurable: 5},
		5: {RecipientSession: 0, RecipientRole: 0, RecipientServiceDurable: 0},
		6: {RecipientSession: 2, RecipientRole: 0, RecipientServiceDurable: 4},
		7: {RecipientSession: 0, RecipientRole: 1, RecipientServiceDurable: 0},
		// 8 has no record: its recipients count 0 of each kind.
		9: {RecipientSession: 100, RecipientRole: 100, RecipientServiceDurable: 100},
	} {
		tracker.RecordEligibleRecipients(seq, byKind)
	}

	tracker.RecordGaugeSample(at(-10*time.Second), 1000, 1000)
	for i, live := range []int{9, 11, 9, 11, 9, 11, 9, 11, 9, 11, 9, 11} {
		roles := 4
		switch i {
		case 2, 3:
			roles = 7
		case 8, 9:
			roles = 1
		}
		tracker.RecordGaugeSample(at(time.Duration(i)*10*time.Second), live, roles)
	}
	tracker.RecordGaugeSample(end, 1000, 1000)

	for _, offset := range []time.Duration{time.Second, 50 * time.Second, 100 * time.Second, 130 * time.Second} {
		tracker.RecordSessionStart(at(offset))
	}
	for _, offset := range []time.Duration{-time.Second, 2 * time.Second, 101 * time.Second} {
		tracker.RecordSessionEnd(at(offset))
	}
	for i := range 12 {
		tracker.RecordRegistration(at(time.Duration(i)*10*time.Second+time.Second), i%3+1)
	}
	tracker.RecordRegistration(end, 141)
	for i := range 6 {
		tracker.RecordRoleSend(at(time.Duration(i) * 20 * time.Second))
	}
	tracker.RecordRoleSend(at(-time.Second))
	for i := range 12 {
		tracker.RecordWebhookDelivery(at(time.Duration(i)*10*time.Second), "github", "push")
	}
	for i := range 6 {
		tracker.RecordWebhookDelivery(at(time.Duration(i)*20*time.Second), "github", "check_run")
	}
	tracker.RecordWebhookDelivery(at(time.Minute), "slack", "event_callback")
	tracker.RecordWebhookDelivery(end, "github", "push")
	for i := range 24 {
		tracker.RecordQuestionMap(at(time.Duration(i) * 5 * time.Second))
	}
	tracker.RecordQuestionMap(at(-time.Millisecond))

	got := flattenOffered(tracker.MeasureSteadyWindow(start, end))
	want := []struct {
		key   string
		value float64
	}{
		{"live_sessions", 10},
		{"session_starts_and_ends_per_min/starts", 3.0 / 2},
		{"session_starts_and_ends_per_min/ends", 2.0 / 2},
		{"stored_per_s_by_family/agent", 1.0 / 120},
		{"stored_per_s_by_family/github", 2.0 / 120},
		{"stored_per_s_by_family/dispatch", 1.0 / 120},
		{"stored_per_s_by_family/team", 1.0 / 120},
		{"stored_per_s_by_family/envoy_kept", 1.0 / 120},
		{"stored_per_s_by_family/other", 1.0 / 120},
		{"recipients_per_message_by_kind/session", 6.0 / 7},
		{"recipients_per_message_by_kind/role", 1.0 / 7},
		{"recipients_per_message_by_kind/service_durable", 13.0 / 7},
		{"registrations_per_s", 12.0 / 120},
		{"topics_per_session", 2},
		{"roles_held", 4},
		{"role_sends_per_s", 6.0 / 120},
		{"webhook_deliveries_per_s/github/push", 12.0 / 120},
		{"webhook_deliveries_per_s/github/check_run", 6.0 / 120},
		{"webhook_deliveries_per_s/slack/event_callback", 1.0 / 120},
		{"burst", 4},
		{"question_map_per_s", 24.0 / 120},
	}
	wanted := make(map[string]bool, len(want))
	for _, w := range want {
		wanted[w.key] = true
		g, ok := got[w.key]
		if !ok {
			t.Errorf("%s is missing from the measure", w.key)
			continue
		}
		if math.Abs(g-w.value) > 1e-9*math.Max(1, math.Abs(w.value)) {
			t.Errorf("%s = %g, want %g", w.key, g, w.value)
		}
	}
	axes := map[string]bool{}
	for key, g := range got {
		if !wanted[key] {
			t.Errorf("the measure holds %s = %g, which nothing in the window offered", key, g)
		}
		axis, _, _ := strings.Cut(key, "/")
		axes[axis] = true
	}
	for _, axis := range profileAxisNames {
		if !axes[axis] {
			t.Errorf("the measure holds no value of axis %s", axis)
		}
	}

	// The fence: the ledger holds the stream through 9, so a drain to 9 ends at once, and a drain
	// to 10, which nothing stores, ends at its bound naming how far the ledger got.
	if last := tracker.LastObservedSeq(); last != 9 {
		t.Fatalf("LastObservedSeq() = %d, want 9", last)
	}
	if err := tracker.DrainTo(context.Background(), 9); err != nil {
		t.Fatalf("DrainTo(9) with the ledger at 9: %v", err)
	}
	bounded, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := tracker.DrainTo(bounded, 10); err == nil {
		t.Fatal("DrainTo(10) ended with no error though the ledger holds only 9")
	}
	later := make(chan error, 1)
	go func() { later <- tracker.DrainTo(context.Background(), 10) }()
	tracker.RecordStored(StoredMessage{StreamSeq: 10, Subject: "notifications.team.late", StoredAt: end.Add(time.Second)})
	if err := <-later; err != nil {
		t.Fatalf("DrainTo(10) once 10 was recorded: %v", err)
	}
}

// A drain completes from the stream itself when the observer's ordered consumer stalls. Here its
// server-side consumer is deleted and the stream's one consumer slot taken, so each re-creation is
// refused, as a JetStream API too busy to create it refuses it, and the consumer delivers nothing
// more. The drain reads the messages stored after the stall directly, in stream order, accounts
// for a sequence the stream deleted meanwhile with no message, and the consumer's report of its
// deletion is recorded.
func TestADrainReadsTheStreamItsStalledConsumerHasNotDelivered(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn, err := nats.Connect(url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	stream, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "OFFERED", Subjects: []string{"offered.>"}, MaxConsumers: 1})
	if err != nil {
		t.Fatal(err)
	}
	publish := func(subject string) {
		t.Helper()
		if _, err := js.Publish(ctx, subject, []byte(`{"event_id":"`+subject+`"}`)); err != nil {
			t.Fatal(err)
		}
	}
	publish("offered.one")
	publish("offered.two")
	tracker := NewOfferedTracker()
	observing, stop := context.WithCancel(ctx)
	t.Cleanup(stop)
	if err := tracker.ObserveStream(observing, js, "OFFERED"); err != nil {
		t.Fatal(err)
	}
	if err := tracker.DrainTo(ctx, 2); err != nil {
		t.Fatalf("DrainTo(2) with the consumer running: %v", err)
	}
	testwait.Eventually(t, "the observer's consumer deleted and the stream's one consumer slot taken", func() bool {
		names := stream.ConsumerNames(ctx)
		for name := range names.Name() {
			if name != "squatter" {
				_ = stream.DeleteConsumer(ctx, name)
			}
		}
		_, err := stream.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{Durable: "squatter"})
		return err == nil
	})
	publish("offered.three")
	publish("offered.four")
	publish("offered.five")
	if err := stream.DeleteMsg(ctx, 4); err != nil {
		t.Fatal(err)
	}
	if err := tracker.DrainTo(ctx, 5); err != nil {
		t.Fatalf("DrainTo(5) with the consumer stalled: %v", err)
	}
	var got []string
	for _, m := range tracker.Stored() {
		got = append(got, m.Subject+"="+m.EventID)
	}
	want := []string{"offered.one=offered.one", "offered.two=offered.two", "offered.three=offered.three", "offered.five=offered.five"}
	if !slices.Equal(got, want) {
		t.Errorf("stored %q, want %q", got, want)
	}
	if n := tracker.DirectReads(); n != 2 {
		t.Errorf("DirectReads() = %d, want 2: sequences 3 and 5, stored after the stall", n)
	}
	if last := tracker.LastObservedSeq(); last != 5 {
		t.Errorf("LastObservedSeq() = %d, want 5", last)
	}
	errs := tracker.ConsumerErrors()
	if !slices.ContainsFunc(errs, func(e ConsumerError) bool { return strings.Contains(e.Error, "consumer deleted") }) {
		t.Errorf("ConsumerErrors() = %+v, want the consumer's deletion reported", errs)
	}
}

// flattenOffered is m as one value per axis and key: the axis alone for a scalar, axis/key for a
// map, and axis/route/event for the webhook deliveries.
func flattenOffered(m OfferedMeasures) map[string]float64 {
	flat := make(map[string]float64)
	flat["live_sessions"] = m.LiveSessions
	flat["session_starts_and_ends_per_min/starts"] = m.SessionStartsAndEndsPerMin.Starts
	flat["session_starts_and_ends_per_min/ends"] = m.SessionStartsAndEndsPerMin.Ends
	flat["registrations_per_s"] = m.RegistrationsPerS
	flat["topics_per_session"] = m.TopicsPerSession
	flat["roles_held"] = m.RolesHeld
	flat["role_sends_per_s"] = m.RoleSendsPerS
	flat["burst"] = m.Burst
	flat["question_map_per_s"] = m.QuestionMapPerS
	for family, v := range m.StoredPerSByFamily {
		flat["stored_per_s_by_family/"+family] = v
	}
	for kind, v := range m.RecipientsPerMessageByKind {
		flat["recipients_per_message_by_kind/"+kind] = v
	}
	for route, events := range m.WebhookDeliveriesPerS {
		for event, v := range events {
			flat["webhook_deliveries_per_s/"+route+"/"+event] = v
		}
	}
	return flat
}
