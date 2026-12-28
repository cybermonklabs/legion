package envoyload

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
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
		if !tracker.recordStored(m, nil, "") {
			t.Fatalf("the tracker refused the new sequence %d", m.StreamSeq)
		}
	}
	if tracker.recordStored(StoredMessage{StreamSeq: 3, Subject: "notifications.github.acme.widgets.push", StoredAt: at(11 * time.Second)}, nil, "") {
		t.Fatal("the tracker took sequence 3 a second time")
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
	tracker.recordStored(StoredMessage{StreamSeq: 10, Subject: "notifications.team.late", StoredAt: end.Add(time.Second)}, nil, "")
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

func TestObservedUndecodableRoleFrameIsTrackedAsRoleNotSession(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	srv, err := natsserver.NewServer(&natsserver.Options{
		Host: "127.0.0.1", Port: -1, JetStream: true, StoreDir: t.TempDir(), NoSigs: true, NoLog: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	go srv.Start()
	defer srv.Shutdown()
	if !srv.ReadyForConnections(10 * time.Second) {
		t.Fatal("nats server not ready")
	}
	conn, err := nats.Connect(srv.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	js, err := jetstream.New(conn)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, FirstSeq: 19043}); err != nil {
		t.Fatal(err)
	}
	tracker := NewOfferedTracker()
	if err := tracker.ObserveStream(ctx, js, bus.Stream); err != nil {
		t.Fatal(err)
	}
	const (
		role      = "load-role-0"
		holder    = "load-session-00000000"
		other     = "load-session-00000001"
		mark      = "envoyload-drive-1798361356324571529"
		copyKey   = "agent.takeover.e9d8e7a718b55aa6c0a7fce51178dfb8"
		copyMsgID = "envoyload-drive-1798361356324571529:notifications.envoy.kept.role.load-role-0:frame:19043"
	)
	ledger := NewRecipientLedger()
	ledger.PutSession(SessionRecord{SessionID: other, State: SessionLive, ValidRow: true})
	ledger.PutSession(SessionRecord{SessionID: holder, State: SessionLive, ValidRow: true})
	ledger.PutRole(RoleRecord{Role: "other-role", HolderSessionID: other})
	ledger.PutRole(RoleRecord{Role: role, HolderSessionID: holder, KeptCopy: true})
	frame, err := undecodableRoleFrame(role, 1798361356324571529)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.Publish(ctx, contracts.LegacyAgentSubject(other), frame); err != nil {
		t.Fatal(err)
	}
	if err := tracker.DrainTo(ctx, 19043); err != nil {
		t.Fatal(err)
	}
	original := tracker.Stored()
	if len(original) != 1 {
		t.Fatalf("original stores = %+v, want only sequence 19043", original)
	}
	if got := ledger.EligibleRecipients(original[0]); !slices.Equal(got.Recipients, []Recipient{{Kind: RecipientRole, ID: holder}}) || got.ByKind[RecipientSession] != 0 {
		t.Errorf("original on another role holder's subject eligible = %+v, want only role/%s", got, holder)
	}
	var missing []LostDelivery
	gotMissing := (DeliveryAccounting{Each: func(outcome DeliveryOutcome, d LostDelivery) {
		if outcome == DeliveryLost {
			missing = append(missing, d)
		}
	}}).
		CountStorageToReceipt(original, ledger, nil)
	wantMissing := []LostDelivery{{SessionID: holder, StreamSeq: 19043, Subject: contracts.LegacyAgentSubject(other), StoredAt: original[0].StoredAt}}
	if gotMissing.Stored != 1 || gotMissing.Eligible != 1 || gotMissing.Lost != 1 || !slices.Equal(missing, wantMissing) {
		t.Errorf("original without any copy = %+v, lost = %+v; want its obligation at 19043 lost to %s", gotMissing, missing, holder)
	}
	kept := contracts.Envelope{Topic: contracts.RoleTopicPrefix + role, Source: "envoyload", SourceEventID: mark, DedupeKey: copyKey}
	publish := func(subject string, item contracts.Envelope, header nats.Header, sequence uint64) {
		t.Helper()
		data, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.PublishMsg(ctx, &nats.Msg{Subject: subject, Header: header, Data: data})
		if err != nil {
			t.Fatal(err)
		}
		if ack.Sequence != sequence {
			t.Fatalf("stored sequence = %d, want %d", ack.Sequence, sequence)
		}
		if err := tracker.DrainTo(ctx, sequence); err != nil {
			t.Fatal(err)
		}
	}
	keptAt := original[0].StoredAt.UnixMilli()
	since := strconv.FormatInt(keptAt, 10)
	publish(bus.KeptRoleSubject(role), kept, nats.Header{nats.MsgIdHdr: {copyMsgID}, bus.KeptSinceHeader: {since}}, 19044)
	if got := (DeliveryAccounting{}).CountStorageToReceipt(tracker.Stored(), ledger, nil); got.Stored != 2 || got.Eligible != 1 || got.Delivered != 0 || got.Lost != 1 {
		t.Errorf("kept storage without a holder receipt = %+v, want Stored=2 Eligible=1 Delivered=0 Lost=1", got)
	}
	unrelated := kept
	unrelated.DedupeKey = "envoy.role.forward.agent.takeover.unrelated"
	publish(contracts.LegacyAgentSubject(holder), unrelated, nil, 19045)
	forward := kept
	forward.DedupeKey = "envoy.role.forward.agent.takeover.e9d8e7a718b55aa6c0a7fce51178dfb8"
	forward.KeptAt = &keptAt
	publish(contracts.LegacyAgentSubject(holder), forward, nats.Header{nats.MsgIdHdr: {"envoy.caller.envoy.role.forward.agent.takeover.e9d8e7a718b55aa6c0a7fce51178dfb8:" + contracts.LegacyAgentSubject(holder)}, bus.KeptSinceHeader: {since}}, 19046)
	stored := tracker.Stored()
	if len(stored) != 4 || stored[0].RecipientKind != RecipientRole || stored[3].EventID != "" {
		t.Fatalf("observed original/kept/unrelated/forward = %+v, want four stores with a role original and empty forward event_id", stored)
	}
	at := stored[3].StoredAt.Add(5 * time.Millisecond)
	if !stored[0].Control {
		t.Errorf("the drive's frame is stored as %+v, want it marked as sent for control", stored[0])
	}
	offered := stored[0]
	offered.Control = false
	for _, row := range []struct {
		name       string
		stored     []StoredMessage
		frames     []FrameTranscript
		away       sessionAbsences
		want       StorageToReceiptSummary
		wantLost   []uint64
		latencyMin time.Duration
	}{
		{
			name: "all stores without receipts remain losses", stored: stored,
			want: StorageToReceiptSummary{Stored: 4, Eligible: 3, Lost: 3}, wantLost: []uint64{19043, 19045, 19046},
		},
		{
			name: "an unrelated holder receipt with the same empty event ID does not pay the original", stored: stored,
			frames: []FrameTranscript{{SessionID: holder, StreamSeq: 19045, ReceivedAt: at}},
			want:   StorageToReceiptSummary{Stored: 4, Eligible: 3, Delivered: 1, Lost: 2}, wantLost: []uint64{19043, 19046},
		},
		{
			name: "another role holder's receipts do not pay the original", stored: stored,
			frames: []FrameTranscript{{SessionID: other, StreamSeq: 19043, ReceivedAt: at}, {SessionID: other, StreamSeq: 19046, ReceivedAt: at}},
			want:   StorageToReceiptSummary{Stored: 4, Eligible: 3, Lost: 3}, wantLost: []uint64{19043, 19045, 19046},
		},
		{
			name: "the holder's actual forward receipt pays the original and forward", stored: stored,
			frames: []FrameTranscript{{SessionID: holder, StreamSeq: 19046, ReceivedAt: at}},
			want:   StorageToReceiptSummary{Stored: 4, Eligible: 3, Delivered: 2, Lost: 1}, wantLost: []uint64{19045},
		},
		{
			name: "a duplicate forward receipt preserves both stored obligations", stored: stored,
			frames: []FrameTranscript{{SessionID: holder, StreamSeq: 19046, ReceivedAt: at}, {SessionID: holder, StreamSeq: 19046, ReceivedAt: at.Add(time.Millisecond)}},
			want:   StorageToReceiptSummary{Stored: 4, Eligible: 3, Delivered: 2, DeliveredTwice: 2, Lost: 1}, wantLost: []uint64{19045},
		},
		{
			name: "a forward outside the original's measurement window still proves receipt", stored: []StoredMessage{offered},
			frames: []FrameTranscript{{SessionID: holder, StreamSeq: 19046, ReceivedAt: at}},
			want:   StorageToReceiptSummary{Stored: 1, Eligible: 1, Delivered: 1}, latencyMin: at.Sub(stored[0].StoredAt),
		},
		{
			name: "an intentionally absent holder keeps the original obligation", stored: stored[:1],
			away: sessionAbsences{holder: {{from: stored[0].StoredAt}}},
			want: StorageToReceiptSummary{Stored: 1, Eligible: 1, Absent: 1},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			var lost []uint64
			got := (DeliveryAccounting{Away: row.away, Each: func(outcome DeliveryOutcome, d LostDelivery) {
				if outcome != DeliveryLost {
					return
				}
				if d.SessionID != holder {
					t.Errorf("lost recipient = %s, want %s", d.SessionID, holder)
				}
				lost = append(lost, d.StreamSeq)
			}}).CountStorageToReceipt(row.stored, ledger, row.frames)
			latency := got.StorageToReceipt
			got.StorageToReceipt = LatencySummary{}
			if got != row.want || !slices.Equal(lost, row.wantLost) {
				t.Errorf("accounting = %+v, lost = %v; want %+v, lost = %v", got, lost, row.want, row.wantLost)
			}
			if got.Delivered+got.Lost+got.Absent != got.Eligible {
				t.Errorf("recipient conservation failed: %+v", got)
			}
			if row.latencyMin > 0 && (latency.Count != 1 || latency.MaxMS == nil || *latency.MaxMS != float64(row.latencyMin)/float64(time.Millisecond)) {
				t.Errorf("original storage to forwarded receipt = %s, want one sample of %s", latencyText(latency), row.latencyMin)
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

func TestARoleMessageWhoseRoleMovesIsCountedOnceByWhoReceivesIt(t *testing.T) {
	t.Parallel()
	const role, first, next, last, key = "load-role-0", "ses_first", "ses_next", "ses_last", "publish.1"
	start := time.Date(2026, 12, 27, 18, 0, 0, 0, time.UTC)
	at := func(ms int) time.Time { return start.Add(time.Duration(ms) * time.Millisecond) }
	message := func(dedupe string) listenerwire.Envelope {
		return listenerwire.Envelope{EventID: "e1", Topic: contracts.RoleTopicPrefix + role, DedupeKey: dedupe, SourceSession: "sender"}
	}
	stored := func(seq uint64, subject string) StoredMessage {
		return StoredMessage{StreamSeq: seq, Subject: subject, StoredAt: at(int(seq)), EventID: "e1", RecipientKind: RecipientRole, SenderSession: "sender"}
	}
	type store struct {
		m      StoredMessage
		dedupe string
		msgID  string
	}
	copyID := func(dedupe string, frame int) string {
		return fmt.Sprintf("%s:%s:frame:%d", dedupe, bus.KeptRoleSubject(role), frame)
	}
	original := store{stored(10, contracts.LegacyAgentSubject(first)), contracts.RoleForwardDedupePrefix + key, ""}
	copied := store{stored(11, bus.KeptRoleSubject(role)), "agent.takeover.a", copyID(key, 10)}
	forward := store{stored(12, contracts.LegacyAgentSubject(next)), contracts.RoleForwardDedupePrefix + "agent.takeover.a", ""}
	copiedAgain := store{stored(13, bus.KeptRoleSubject(role)), "agent.takeover.b", copyID("agent.takeover.a", 12)}
	forwardAgain := store{stored(14, contracts.LegacyAgentSubject(last)), contracts.RoleForwardDedupePrefix + "agent.takeover.b", ""}
	for _, row := range []struct {
		name   string
		stores []store
		frames []FrameTranscript
		want   StorageToReceiptSummary
	}{
		{"the first holder receives it", []store{original}, []FrameTranscript{{SessionID: first, StreamSeq: 10, ReceivedAt: at(11)}}, StorageToReceiptSummary{Eligible: 1, Delivered: 1}},
		{"no forward follows its kept copy", []store{original, copied}, nil, StorageToReceiptSummary{Eligible: 1, Lost: 1}},
		{"the next holder receives its forward", []store{original, copied, forward}, []FrameTranscript{{SessionID: next, StreamSeq: 12, ReceivedAt: at(13)}}, StorageToReceiptSummary{Eligible: 2, Delivered: 2}},
		{"nobody receives its forward", []store{original, copied, forward}, nil, StorageToReceiptSummary{Eligible: 2, Lost: 2}},
		{"the role moves twice before anybody receives it", []store{original, copied, forward, copiedAgain, forwardAgain}, []FrameTranscript{{SessionID: last, StreamSeq: 14, ReceivedAt: at(15)}}, StorageToReceiptSummary{Eligible: 3, Delivered: 3}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ledger, tracker := NewRecipientLedger(), NewOfferedTracker()
			for i, id := range []string{first, next, last} {
				ledger.PutSession(SessionRecord{SessionID: id, State: SessionLive, ValidRow: true})
				ledger.PutRole(RoleRecord{Role: role, HolderSessionID: id, AskedAt: at([]int{0, 11, 13}[i]), Since: at([]int{0, 30, 40}[i]), KeptCopy: true})
			}
			for _, s := range row.stores {
				envelope := message(s.dedupe)
				tracker.recordStored(s.m, &envelope, s.msgID)
			}
			got := (DeliveryAccounting{}).CountStorageToReceipt(tracker.Stored(), ledger, row.frames)
			got.StorageToReceipt, row.want.Stored = LatencySummary{}, len(row.stores)
			if got != row.want {
				t.Errorf("the counts are %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestAMissedRoleMessageIsJudgedByTheSessionThatWasOwedItLast(t *testing.T) {
	t.Parallel()
	const role, first, next, sender, key = "load-role-0", "ses_first", "ses_next", "ses_sender", "publish.1"
	start := time.Date(2026, 12, 28, 3, 0, 0, 0, time.UTC)
	at := func(offset time.Duration) time.Time { return start.Add(offset) }
	const second = time.Second
	window := phaseWindow{rampEnd: at(0), ended: at(2 * time.Hour), settled: at(2*time.Hour + 10*second), cut: at(2*time.Hour + 10*second), onTheWay: 10 * second}
	type store struct {
		at            time.Duration
		subject       string
		dedupe, msgID string
		keep          bus.Keep
	}
	const forwarded = contracts.RoleForwardDedupePrefix
	copyID := fmt.Sprintf("%s:%s:frame:1", forwarded+key, bus.KeptRoleSubject(role))
	alone := func(at time.Duration) store { return store{at: at, subject: bus.KeptRoleSubject(role), dedupe: key} }
	original := func(at time.Duration) store {
		return store{at: at, subject: contracts.LegacyAgentSubject(first), dedupe: forwarded + key}
	}
	copied := func(at time.Duration) store {
		return store{at: at, subject: bus.KeptRoleSubject(role), dedupe: "agent.takeover.a", msgID: copyID}
	}
	forward := func(at time.Duration, key string) store {
		return store{at: at, subject: contracts.LegacyAgentSubject(next), dedupe: forwarded + key}
	}
	const never = time.Duration(-1)
	for _, row := range []struct {
		name       string
		held       bool
		claimed    time.Duration
		claimer    string
		firstLeft  time.Duration
		nextLeft   time.Duration
		stores     []store
		received   []uint64
		want       StorageToReceiptSummary
		wantOwedTo string
		wantReason string
	}{
		{name: "the former holder was away, the next one reads, and no forward came", held: true, claimed: 60 * second, firstLeft: 30 * second, nextLeft: never,
			stores: []store{original(40 * second), copied(61 * second)}, want: StorageToReceiptSummary{Eligible: 1, Lost: 1}, wantOwedTo: next},
		{name: "the former holder was away and the next one has the forward", held: true, claimed: 60 * second, firstLeft: 30 * second, nextLeft: never,
			stores: []store{original(40 * second), copied(61 * second), forward(62*second, "agent.takeover.a")}, received: []uint64{3}, want: StorageToReceiptSummary{Eligible: 2, Delivered: 2}},
		{name: "the former holder had long enough to read it and did not", held: true, claimed: 60 * second, firstLeft: never, nextLeft: 50 * second,
			stores: []store{original(40 * second), copied(61 * second)}, want: StorageToReceiptSummary{Eligible: 1, Lost: 1}},
		{name: "both holders were away", held: true, claimed: 60 * second, firstLeft: 30 * second, nextLeft: 50 * second,
			stores: []store{original(40 * second), copied(61 * second)}, want: StorageToReceiptSummary{Eligible: 1, Absent: 1}},
		{name: "a message on the kept lane alone that no forward follows", claimed: 60 * second, firstLeft: never, nextLeft: never,
			stores: []store{alone(40 * second)}, want: StorageToReceiptSummary{Eligible: 1, Lost: 1}},
		{name: "a message on the kept lane alone counts once, by its forward", claimed: 60 * second, firstLeft: never, nextLeft: never,
			stores: []store{alone(40 * second), forward(61*second, key)}, received: []uint64{2}, want: StorageToReceiptSummary{Eligible: 1, Delivered: 1}},
		{name: "a message on the kept lane alone whose forward came after the window", claimed: 60 * second, firstLeft: never, nextLeft: never,
			stores: []store{alone(40 * second), forward(2*time.Hour+second, key)}, received: []uint64{2}, want: StorageToReceiptSummary{Eligible: 1, Delivered: 1}},
		{name: "nobody claims the role", claimed: never, firstLeft: never, nextLeft: never,
			stores: []store{alone(40 * second)}},
		{name: "the keep time ended before the claim", claimed: 61*time.Minute + 40*second, firstLeft: never, nextLeft: never,
			stores: []store{alone(40 * second)}},
		{name: "a shorter keep time that the message names ended before the claim", claimed: 60 * second, firstLeft: never, nextLeft: never,
			stores: []store{{at: 40 * second, subject: bus.KeptRoleSubject(role), dedupe: key, keep: bus.Keep{For: 10 * second}}}},
		{name: "the message's own sender claims the role", claimed: 60 * second, claimer: sender, firstLeft: never, nextLeft: never,
			stores: []store{alone(40 * second)}},
		{name: "the claim came just before the window ended", claimed: 2*time.Hour + 5*second, firstLeft: never, nextLeft: never,
			stores: []store{alone(2*time.Hour - 10*time.Minute)}, want: StorageToReceiptSummary{Eligible: 1, Undecided: 1}, wantReason: UndecidedForwardLate},
		{name: "kept while the role is held, with the sweep not due", held: true, claimed: never, firstLeft: never, nextLeft: never,
			stores: []store{alone(2*time.Hour - 2*time.Minute)}, want: StorageToReceiptSummary{Eligible: 1, Undecided: 1}, wantReason: UndecidedSweepDue},
		{name: "kept while the role is held, with the sweep long past", held: true, claimed: never, firstLeft: never, nextLeft: never,
			stores: []store{alone(time.Hour)}, want: StorageToReceiptSummary{Eligible: 1, Lost: 1}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ledger, tracker := NewRecipientLedger(), NewOfferedTracker()
			for id, left := range map[string]time.Duration{first: row.firstLeft, next: row.nextLeft, sender: never} {
				followed(ledger, id, at(-time.Hour))
				if left != never {
					ledger.reads(id, false, at(left))
				}
			}
			if row.held {
				ledger.PutRole(RoleRecord{Role: role, HolderSessionID: first, KeptCopy: true})
			}
			if row.claimed != never {
				ledger.PutRole(RoleRecord{Role: role, HolderSessionID: cmp.Or(row.claimer, next), AskedAt: at(row.claimed), Since: at(row.claimed + time.Millisecond), KeptCopy: true})
			}
			for i, s := range row.stores {
				envelope := listenerwire.Envelope{Topic: contracts.RoleTopicPrefix + role, DedupeKey: s.dedupe, SourceSession: sender}
				tracker.recordStored(StoredMessage{StreamSeq: uint64(i + 1), Subject: s.subject, StoredAt: at(s.at), RecipientKind: RecipientRole, Role: role, SenderSession: sender,
					KeepUntil: roleKeepUntil(s.keep, nil, at(s.at))}, &envelope, s.msgID)
			}
			var frames []FrameTranscript
			for _, seq := range row.received {
				s := row.stores[seq-1]
				frames = append(frames, FrameTranscript{SessionID: next, StreamSeq: seq, Subject: s.subject, StoredAt: at(s.at), ReceivedAt: at(s.at + time.Millisecond)})
			}
			got := countPhase(window, tracker.Stored(), frames, []RegistrationTranscript{}, ledger.changes())
			summary := got.summary
			summary.StorageToReceipt, summary.Stored = LatencySummary{}, 0
			if summary != row.want {
				t.Errorf("the counts are %+v, want %+v", summary, row.want)
			}
			for _, d := range slices.Concat(got.lost, got.undecided) {
				if d.OwedTo != row.wantOwedTo || d.Reason != row.wantReason {
					t.Errorf("the delivery is owed to %q later and undecided for %q, want %q and %q", d.OwedTo, d.Reason, row.wantOwedTo, row.wantReason)
				}
			}
			if issues := recordIssues(t, historySettle, PhaseRecord{PhaseMeasures: PhaseMeasures{RampEndAt: window.rampEnd, EndedAt: window.ended, SettledAt: &window.settled, ComparisonCutAt: window.cut, Counts: &got.summary,
				LostDeliveries: got.lost, UndecidedDeliveries: got.undecided, UnowedReceipts: got.unowed, RoleForwards: got.forwarded},
				Registrations: []RegistrationTranscript{}, Frames: nonNilSlice(frames), StoredMessages: got.followed, UnfollowedStored: got.others}, ledger.changes()); len(issues) > 0 {
				t.Errorf("the judge does not find the phase's counts in its record: %v", issues)
			}
		})
	}
}

func TestAKeptFrameThatNoListenerCanReadIsOwedToNobody(t *testing.T) {
	t.Parallel()
	const role, holder = "load-role-0", "load-session-00000000"
	unreadable, err := unreadableRoleFrame("envoyload-drive-1")
	if err != nil {
		t.Fatal(err)
	}
	readable, err := json.Marshal(contracts.Envelope{Topic: contracts.RoleTopicPrefix + role, EventID: "evt-1", Source: "envoyload"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	_, uri := testnats.Start(t)
	js, err := jetstream.New(testnats.Connect(t, uri))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}}); err != nil {
		t.Fatal(err)
	}
	tracker := NewOfferedTracker()
	if err := tracker.ObserveStream(ctx, js, bus.Stream); err != nil {
		t.Fatal(err)
	}
	for _, data := range [][]byte{unreadable, readable} {
		if _, err := js.Publish(ctx, bus.KeptRoleSubject(role), data); err != nil {
			t.Fatal(err)
		}
	}
	if err := tracker.DrainTo(ctx, 2); err != nil {
		t.Fatal(err)
	}
	ledger := NewRecipientLedger()
	ledger.PutSession(SessionRecord{SessionID: holder, State: SessionLive, ValidRow: true})
	ledger.PutRole(RoleRecord{Role: role, HolderSessionID: holder, KeptCopy: true})
	stored := tracker.Stored()
	if len(stored) != 2 || !stored[0].Unreadable || stored[1].Unreadable {
		t.Fatalf("the tracker stored %+v, want the first message alone unreadable", stored)
	}
	var lost []uint64
	counts := (DeliveryAccounting{Each: func(outcome DeliveryOutcome, d LostDelivery) {
		if outcome == DeliveryLost {
			lost = append(lost, d.StreamSeq)
		}
	}}).CountStorageToReceipt(stored, ledger, nil)
	if !slices.Equal(lost, []uint64{2}) || counts.Lost != 1 {
		t.Errorf("with no receipt, the lost deliveries are of %v (%d), want of the readable message 2 alone", lost, counts.Lost)
	}
}

// A listener reports a message that it cannot hand to its session as a wake, which it stores itself.
func TestTheWakeOfAControlMessageIsNoOfferedLoad(t *testing.T) {
	t.Parallel()
	const session, other = "load-session-00000000", "load-session-00000001"
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	tracker, seq := NewOfferedTracker(), uint64(0)
	store := func(subject string, item contracts.Envelope, control bool) {
		seq++
		tracker.recordStored(StoredMessage{StreamSeq: seq, Subject: subject, StoredAt: start.Add(time.Duration(seq) * time.Second), Control: control}, &item, "")
	}
	wake := func(session string, of contracts.Envelope) contracts.Envelope {
		return contracts.Envelope{Topic: bus.LegionWakeTopic, Source: "envoy", DedupeKey: "legion.wake.agent." + session + "." + bus.MsgIDKey(of).String()}
	}
	control, offered := contracts.Envelope{Source: "agent", DedupeKey: "control"}, contracts.Envelope{Source: "agent", DedupeKey: "offered"}
	store(contracts.LegacyAgentSubject(session), control, true)
	store(contracts.LegacyAgentSubject(session), offered, false)
	store(bus.LegionWakeTopic, wake(session, control), false)
	store(bus.LegionWakeTopic, wake(session, offered), false)
	store(bus.LegionWakeTopic, wake(other, control), false)
	store(contracts.LegionWakeSubject("LOAD"), wake(session, control), false)
	var marked []uint64
	for _, m := range tracker.Stored() {
		if m.Control {
			marked = append(marked, m.StreamSeq)
		}
	}
	if want := []uint64{1, 3, 6}; !slices.Equal(marked, want) {
		t.Errorf("the messages %v are for control, want %v: the marked message and its own wakes", marked, want)
	}
	if got := tracker.MeasureSteadyWindow(start, start.Add(time.Minute)); got.Burst != 3 {
		t.Errorf("the busiest minute holds %v offered messages, want the 3 that no control message caused", got.Burst)
	}
}
