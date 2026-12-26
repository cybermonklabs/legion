package envoyload

import (
	"context"
	"encoding/json"
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
)

func TestTheRunRecordsEachAxisOfItsOfferedLoad(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	end := start.Add(2 * time.Minute)
	at := func(offset time.Duration) time.Time { return start.Add(offset) }
	tracker := NewOfferedTracker()

	stored := []StoredMessage{
		{StreamSeq: 1, Subject: "notifications.github.acme.widgets.push", StoredAt: at(-5 * time.Second)},
		{StreamSeq: 2, Subject: contracts.LegacyAgentSubject("ses_a"), StoredAt: at(5 * time.Second)},
		{StreamSeq: 3, Subject: "notifications.github.acme.widgets.pull_request", StoredAt: at(10 * time.Second)},
		{StreamSeq: 4, Subject: bus.DispatchTopicPrefix + "issue.demo.comment.created", StoredAt: at(20 * time.Second)},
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
		t.Fatalf("the stored families are %v, want %v (eventline.SubjectFamily of each subject)", families, wantFamilies)
	}

	github := func(subject string) bool { return strings.HasPrefix(subject, "notifications.github.") }
	for _, row := range []struct {
		seq  uint64
		want []uint64
	}{
		{0, []uint64{1, 3, 6, 9}},
		{3, []uint64{6, 9}},
		{9, nil},
		{10, nil},
	} {
		selected := tracker.storedAfterMatching(row.seq, github)
		var sequences []uint64
		for _, m := range selected {
			sequences = append(sequences, m.StreamSeq)
		}
		if !slices.Equal(sequences, row.want) {
			t.Fatalf("the github messages after %d are %v, want %v", row.seq, sequences, row.want)
		}
		if len(selected) > 0 {
			first := selected[0]
			selected[0].Subject = "changed"
			if got := tracker.Stored()[first.StreamSeq-1]; got != first {
				t.Fatalf("changing the selected snapshot changed the recorded message: %+v, want %+v", got, first)
			}
		}
	}

	for seq, byKind := range map[uint64]map[string]int{
		1: {RecipientSession: 100, RecipientServiceDurable: 100},
		2: {RecipientSession: 1, RecipientRole: 0, RecipientServiceDurable: 0},
		3: {RecipientSession: 2, RecipientRole: 0, RecipientServiceDurable: 4},
		4: {RecipientSession: 1, RecipientRole: 0, RecipientServiceDurable: 5},
		5: {RecipientSession: 0, RecipientRole: 0, RecipientServiceDurable: 0},
		6: {RecipientSession: 2, RecipientRole: 0, RecipientServiceDurable: 4},
		7: {RecipientSession: 0, RecipientRole: 1, RecipientServiceDurable: 0},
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
	tracker.RecordWebhookDelivery(at(-time.Nanosecond), "github", "push")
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
		{"webhook_deliveries_per_s/github_busiest_minute", 9},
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

	tracker.RecordWebhookDelivery(at(5*time.Second), "github", "issues")
	afterArrival := tracker.MeasureSteadyWindow(start, end)
	if afterArrival.GitHubBusiestMinute != 10 || afterArrival.Burst != 4 {
		t.Errorf("after an extra GitHub arrival: busiest minute = %g, stored burst = %g, want 10 and 4", afterArrival.GitHubBusiestMinute, afterArrival.Burst)
	}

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

func TestGitHubArrivalMinutesUseSteadyWindowBounds(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 12, 1, 0, 0, 37, 0, time.UTC)
	end := start.Add(90 * time.Second)
	tracker := NewOfferedTracker()
	for _, arrival := range []struct {
		offset time.Duration
		event  string
	}{
		{0, "push"},
		{22 * time.Second, "check_run"},
		{23 * time.Second, "workflow_run"},
		{time.Minute - time.Nanosecond, "check_suite"},
		{time.Minute, "issues"},
		{90*time.Second - time.Nanosecond, "pull_request"},
	} {
		tracker.RecordWebhookDelivery(start.Add(arrival.offset), "github", arrival.event)
	}
	for range 6 {
		tracker.RecordWebhookDelivery(start.Add(-time.Nanosecond), "github", "push")
		tracker.RecordWebhookDelivery(end, "github", "push")
		tracker.RecordWebhookDelivery(start, "slack", "event_callback")
	}
	if got := tracker.MeasureSteadyWindow(start, end).GitHubBusiestMinute; got != 4 {
		t.Fatalf("GitHub arrivals in start-anchored minutes = %g, want 4", got)
	}
	if got := tracker.MeasureSteadyWindow(start.Add(time.Minute), end).GitHubBusiestMinute; got != 2 {
		t.Errorf("GitHub arrivals in the partial final minute = %g, want 2", got)
	}
	for _, bounds := range [][2]time.Time{{start, start}, {end, start}, {end.Add(time.Nanosecond), end.Add(time.Minute)}} {
		if got := tracker.MeasureSteadyWindow(bounds[0], bounds[1]).GitHubBusiestMinute; got != 0 {
			t.Errorf("GitHub arrivals over [%s, %s) = %g, want 0", bounds[0], bounds[1], got)
		}
	}
}

func TestOfferedSchemaKeepsGitHubArrivalMinuteOptional(t *testing.T) {
	t.Parallel()
	schema := resultsSchema(t, "#/$defs/offered")
	tracker := NewOfferedTracker()
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tracker.RecordWebhookDelivery(start, "github", "push")
	var offered map[string]any
	if err := json.Unmarshal(runTestJSON(t, tracker.MeasureSteadyWindow(start, start.Add(time.Minute))), &offered); err != nil {
		t.Fatal(err)
	}
	if got := offered["github_busiest_minute"]; got != float64(1) {
		t.Fatalf("serialized GitHub arrival minute = %v, want 1", got)
	}
	for _, row := range []struct {
		name  string
		value any
		omit  string
		valid bool
	}{
		{name: "observed", value: 1.0, valid: true},
		{name: "empty", value: 0.0, valid: true},
		{name: "historical", omit: "github_busiest_minute", valid: true},
		{name: "negative", value: -1.0},
		{name: "fractional", value: 0.5},
		{name: "string", value: "1"},
		{name: "null"},
		{name: "missing stored burst", value: 1.0, omit: "burst"},
		{name: "missing keep-alives", value: 1.0, omit: "keep_alives_per_s"},
	} {
		t.Run(row.name, func(t *testing.T) {
			value := make(map[string]any, len(offered))
			for key, field := range offered {
				value[key] = field
			}
			value["github_busiest_minute"] = row.value
			delete(value, row.omit)
			if err := schema.Validate(value); (err == nil) != row.valid {
				t.Errorf("offered schema validation = %v, want valid %t", err, row.valid)
			}
		})
	}
}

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
	flat["webhook_deliveries_per_s/github_busiest_minute"] = m.GitHubBusiestMinute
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
