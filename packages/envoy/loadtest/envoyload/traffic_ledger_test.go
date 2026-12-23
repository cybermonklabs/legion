package envoyload

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
)

func TestTrafficLedgerValuesCountVersionsAndResumeWithoutNewStarts(t *testing.T) {
	t.Parallel()
	in := trafficLedgerFixture()
	values, problems := TrafficLedgerValues(in)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	for _, want := range []struct {
		version, resume string
		count           float64
	}{
		{"1", "no", 2}, {"1", "yes", 1}, {"1", "other", 0},
		{"2", "no", 2}, {"2", "yes", 1}, {"2", "other", 0},
		{"3", "no", 1}, {"3", "yes", 0}, {"3", "other", 0},
	} {
		labels := map[string]string{"plugin": "omp", "plugin_version": want.version, "resume": want.resume}
		trafficLedgerRequireValue(t, values, "envoy_registrations_total", labels, want.count)
	}
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 4)
	trafficLedgerRequireValue(t, values, sessionEndsSeries, map[string]string{"how": "clean_stop"}, 1)
	trafficLedgerRequireValue(t, values, sessionEndsSeries, map[string]string{"how": "reaped"}, 1)
	trafficLedgerRequireValue(t, values, sessionEndsSeries, map[string]string{"how": "other"}, 0)

	for _, tc := range []struct {
		name     string
		series   string
		labels   map[string]string
		served   float64
		baseline float64
		want     RowVerdict
	}{
		{"pre-baseline registration included", "envoy_registrations_total", map[string]string{"plugin": "omp", "plugin_version": "1", "resume": "no"}, 2, 1, RowPass},
		{"unoffered registration counted", "envoy_registrations_total", map[string]string{"plugin": "omp", "plugin_version": "1", "resume": "no"}, 3, 1, RowFail},
		{"pre-baseline start included", "envoy_session_starts_total", nil, 4, 1, RowPass},
		{"resume and move counted as starts", "envoy_session_starts_total", nil, 7, 1, RowFail},
		{"invented end cause", sessionEndsSeries, map[string]string{"how": "other"}, 1, 0, RowFail},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := trafficLedgerValue(t, values, tc.series, tc.labels)
			rows, err := CompareSeries([]ServedSample{{Program: cmdListener, InstanceID: "m0a", Series: tc.series,
				Labels: tc.labels, Type: "counter", Value: tc.served, Baseline: new(tc.baseline)}}, nil, []HarnessValue{h})
			if err != nil || len(rows) != 1 || rows[0].Verdict != tc.want {
				t.Fatalf("comparison = %+v, %v, want %s", rows, err, tc.want)
			}
		})
	}
}

func TestTrafficLedgerValuesNeverAdmitAnUnansweredRegistration(t *testing.T) {
	t.Parallel()
	in := trafficLedgerFixture()
	r := trafficLedgerRegistration("a", "m1a", "1", 15, false)
	r.Status, r.Err = 0, "connection closed"
	in.Ledger.Registrations = append(in.Ledger.Registrations, r)
	values, problems := TrafficLedgerValues(in)
	if len(problems) == 0 {
		t.Fatal("an unanswered registration supplied complete counts")
	}
	labels := map[string]string{"plugin": "omp", "plugin_version": "1", "resume": "no"}
	trafficLedgerRequireMissing(t, values, "envoy_registrations_total", labels, "no answer")
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 4)
	h := trafficLedgerValue(t, values, "envoy_registrations_total", labels)
	rows, err := CompareSeries([]ServedSample{{Program: cmdListener, InstanceID: "m1a", Series: h.Series, Labels: h.Labels, Type: "counter", Value: 3}}, nil, []HarnessValue{h})
	if err != nil || len(rows) != 1 || rows[0].Verdict != RowIncomplete || rows[0].HarnessValue != nil {
		t.Fatalf("unanswered registration comparison = %+v, %v, want incomplete without a fabricated count", rows, err)
	}
	in = trafficLedgerFixture()
	r.SessionID = "unanswered"
	in.Ledger.Registrations = append(in.Ledger.Registrations, r)
	values, _ = TrafficLedgerValues(in)
	trafficLedgerRequireMissing(t, values, "envoy_session_starts_total", nil, "entry write landed")
	in.Ledger.Registrations = append(in.Ledger.Registrations, trafficLedgerRegistration("unanswered", "m1a", "1", 16, false))
	values, _ = TrafficLedgerValues(in)
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 5)
	trafficLedgerRequireMissing(t, values, "envoy_registrations_total", labels, "no answer")
}

func TestTrafficLedgerValuesKeepMissingNativeEvidenceIncomplete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		change func(*TrafficLedgerInput)
		series string
		labels map[string]string
		reason string
	}{
		{"missing whole-run ledger", func(in *TrafficLedgerInput) { in.Ledger.Registrations = nil }, "envoy_session_starts_total", nil, "ledger"},
		{"missing first registration", func(in *TrafficLedgerInput) { in.Ledger.Registrations = in.Ledger.Registrations[1:] }, "envoy_session_starts_total", nil, "no accepted transcript"},
		{"missing request labels", func(in *TrafficLedgerInput) { in.Ledger.Registrations[0].RequestRecorded = false }, "envoy_registrations_total", map[string]string{"plugin": "omp", "plugin_version": "1", "resume": "no"}, "request labels"},
		{"refusal can follow native write", func(in *TrafficLedgerInput) {
			r := trafficLedgerRegistration("new", "m0a", "1", 18, false)
			r.Status = http.StatusServiceUnavailable
			in.Ledger.Registrations = append(in.Ledger.Registrations, r)
		}, "envoy_session_starts_total", nil, "entry write landed"},
		{"reap without advisory", func(in *TrafficLedgerInput) {
			r := in.Events[1].Fields["silenced"].([]reapedSession)
			r[0].ConsumerDeleted = nil
		}, sessionEndsSeries, map[string]string{"how": "reaped"}, "deletion advisory"},
		{"unobserved reap", func(in *TrafficLedgerInput) { in.Events = in.Events[:1] }, sessionEndsSeries, map[string]string{"how": "reaped"}, "no confirmed reap"},
		{"unreadable reap", func(in *TrafficLedgerInput) { in.Events[1].Fields["silenced"] = "unreadable" }, sessionEndsSeries, map[string]string{"how": "reaped"}, "silenced"},
		{"unknown delete outcome", func(in *TrafficLedgerInput) { in.Ledger.Stops[0].Deleted = nil }, sessionEndsSeries, map[string]string{"how": "clean_stop"}, "delete outcome"},
		{"registration after ambiguous stop", func(in *TrafficLedgerInput) { in.Ledger.Stops[0].Deleted = nil }, "envoy_session_starts_total", nil, "delete outcome"},
		{"missing edge scrape", func(in *TrafficLedgerInput) { in.Listeners = append(in.Listeners, "edge") }, "envoy_session_starts_total", nil, "edge"},
		{"missing ended generation scrape", func(in *TrafficLedgerInput) { in.Cut = in.Cut[:1] }, "envoy_registrations_total", map[string]string{"plugin": "omp", "plugin_version": "1", "resume": "no"}, "m1a"},
		{"registration straddles cut", func(in *TrafficLedgerInput) {
			r := trafficLedgerRegistration("a", "m1a", "1", 102, false)
			r.SentAt = trafficLedgerAt(99)
			in.Ledger.Registrations = append(in.Ledger.Registrations, r)
		}, "envoy_registrations_total", map[string]string{"plugin": "omp", "plugin_version": "1", "resume": "no"}, "straddles"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			in := trafficLedgerFixture()
			tc.change(&in)
			values, problems := TrafficLedgerValues(in)
			if len(problems) == 0 {
				t.Fatal("missing evidence supplied complete counts")
			}
			trafficLedgerRequireMissing(t, values, tc.series, tc.labels, tc.reason)
		})
	}
}

func TestTrafficLedgerValuesDistinguishKeptAndRepeatedDeletes(t *testing.T) {
	t.Parallel()
	in := trafficLedgerFixture()
	in.Ledger.Stops[0].Deleted = new(false)
	values, problems := TrafficLedgerValues(in)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 3)
	trafficLedgerRequireValue(t, values, sessionEndsSeries, map[string]string{"how": "clean_stop"}, 0)
	in = trafficLedgerFixture()
	stop := in.Ledger.Stops[0]
	stop.StartedAt, stop.Delete.AnsweredAt = trafficLedgerAt(41), trafficLedgerAt(42)
	in.Ledger.Stops = append(in.Ledger.Stops, stop)
	values, problems = TrafficLedgerValues(in)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 4)
	trafficLedgerRequireValue(t, values, sessionEndsSeries, map[string]string{"how": "clean_stop"}, 1)
}

func TestTrafficLedgerValuesKeepBlankLabelsAndPostCutActivitySeparate(t *testing.T) {
	t.Parallel()
	in := trafficLedgerFixture()
	for i := range in.Ledger.Registrations {
		in.Ledger.Registrations[i].Plugin, in.Ledger.Registrations[i].PluginVersion = "", ""
	}
	in.Ledger.Registrations = append(in.Ledger.Registrations, trafficLedgerRegistration("late", "m0a", "unoffered", 120, false))
	values, problems := TrafficLedgerValues(in)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	trafficLedgerRequireValue(t, values, "envoy_registrations_total", map[string]string{"plugin": "", "plugin_version": "", "resume": "no"}, 5)
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 4)
	for _, value := range values {
		if value.Labels["plugin_version"] == "unoffered" {
			t.Fatal("a post-cut request created an offered registration value")
		}
	}
	in.Ledger = DriverLedger{Sessions: []LedgerSession{}, Roles: []LedgerRole{}, Registrations: []RegistrationTranscript{}, Stops: []StopTranscript{}}
	in.Events = nil
	values, problems = TrafficLedgerValues(in)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 0)
}

func TestTrafficLedgerValuesReadRawRefusalsWithoutInventingAdmission(t *testing.T) {
	t.Parallel()
	in := trafficLedgerFixture()
	in.Events = append(in.Events, EventRecord{Name: registrationRefusalEvent, StartedAt: trafficLedgerAt(60), Fields: map[string]any{
		"cause": "no_grant", "answers": []RefusalAnswer{{SessionID: "refused", At: trafficLedgerAt(61), Status: http.StatusServiceUnavailable}},
	}})
	values, problems := TrafficLedgerValues(in)
	if len(problems) != 0 {
		t.Fatal(problems)
	}
	trafficLedgerRequireValue(t, values, "envoy_session_starts_total", nil, 4)
	in.Events[2].Fields["answers"] = []RefusalAnswer{{SessionID: "unanswered", At: trafficLedgerAt(61)}}
	values, problems = TrafficLedgerValues(in)
	if len(problems) == 0 {
		t.Fatal("an unanswered raw registration supplied complete counts")
	}
	trafficLedgerRequireMissing(t, values, "envoy_session_starts_total", nil, "raw registration")
	trafficLedgerRequireMissing(t, values, "envoy_registrations_total", map[string]string{"plugin": "omp", "plugin_version": "1", "resume": "no"}, "raw registration")
}

func trafficLedgerFixture() TrafficLedgerInput {
	registrations := []RegistrationTranscript{
		trafficLedgerRegistration("a", "m0a", " 1 ", 1, false),
		trafficLedgerRegistration("b", "m0a", "2", 2, false),
		trafficLedgerRegistration("c", "m1a", "3", 3, false),
		trafficLedgerRegistration("a", "m1a", "1", 10, false),
		trafficLedgerRegistration("a", "m1a", "1", 11, true),
		trafficLedgerRegistration("b", "m0a", "2", 12, true),
		trafficLedgerRegistration("b", "m0a", "2", 50, false),
	}
	registrations[4].ResumeSeq = 0
	ledger := DriverLedger{Registrations: registrations, Sessions: []LedgerSession{
		{SessionID: "a", Plugin: "not-the-request", PluginVersion: "99", Listeners: []LedgerSpan{{Instance: "m0a", From: trafficLedgerAt(1), To: new(trafficLedgerAt(10))}, {Instance: "m1a", From: trafficLedgerAt(10)}}},
		{SessionID: "b", Plugin: "omp", PluginVersion: "2", Listeners: []LedgerSpan{{Instance: "m0a", From: trafficLedgerAt(2), To: new(trafficLedgerAt(40))}, {Instance: "m0a", From: trafficLedgerAt(50)}}},
		{SessionID: "c", Plugin: "omp", PluginVersion: "3", Listeners: []LedgerSpan{{Instance: "m1a", From: trafficLedgerAt(3)}}},
	}, Roles: []LedgerRole{}, Stops: []StopTranscript{{SessionID: "b", ListenerInstance: "m0a", ClientInstanceID: "instance-b", StartedAt: trafficLedgerAt(39),
		Delete: StopAnswer{Status: http.StatusOK, AnsweredAt: trafficLedgerAt(40)}, Deleted: new(true)}}}
	silenced := silencedSession{SessionID: "c", Listener: "m1a", RegisteredAt: trafficLedgerAt(3), HeldAt: trafficLedgerAt(4)}
	events := []EventRecord{
		{Name: reapSessionsEvent, StartedAt: trafficLedgerAt(4), Fields: map[string]any{"silenced": []reapedSession{{silencedSession: silenced}}}},
		{Name: reapSessionsEvent, StartedAt: trafficLedgerAt(25), Fields: map[string]any{"silenced": []reapedSession{{silencedSession: silenced,
			Gone: &registryRead{State: registryGone, Answer: RefusalAnswer{Status: http.StatusNotFound}}, GoneAt: new(trafficLedgerAt(30)),
			ConsumerDeleted: &ConsumerAdvisory{Stream: bus.Stream, Consumer: "s-c", Action: "delete", Timestamp: trafficLedgerAt(29)}}}}},
	}
	return TrafficLedgerInput{Ledger: ledger, Events: events, Listeners: []string{"m0a", "m1a"}, Cut: []ProgramMetrics{
		{Program: programListener, InstanceID: "m0a", StartedAt: trafficLedgerAt(100), CompletedAt: trafficLedgerAt(101)},
		{Program: programListener, InstanceID: "m1a", StartedAt: trafficLedgerAt(100), CompletedAt: trafficLedgerAt(101)},
	}}
}

func trafficLedgerRegistration(session, instance, version string, second int, resume bool) RegistrationTranscript {
	r := RegistrationTranscript{SessionID: session, ListenerInstance: instance, At: trafficLedgerAt(second), SentAt: trafficLedgerAt(second).Add(-time.Millisecond), Status: http.StatusOK,
		RequestRecorded: true, Plugin: " omp ", PluginVersion: version, ClientInstanceID: "instance-" + session, ResumePresent: resume}
	if resume {
		r.ResumeStreamID, r.ResumeSeq = "stream", 7
	}
	return r
}

func trafficLedgerAt(second int) time.Time {
	return time.Date(2026, time.December, 1, 0, 0, 0, 0, time.UTC).Add(time.Duration(second) * time.Second)
}

func trafficLedgerValue(t *testing.T, values []HarnessValue, series string, labels map[string]string) HarnessValue {
	t.Helper()
	want := rowKey(cmdListener, "", series, labels, "")
	for _, value := range values {
		if value.key() == want {
			return value
		}
	}
	t.Fatalf("no harness value for %s", seriesName(series, labels))
	return HarnessValue{}
}

func trafficLedgerRequireValue(t *testing.T, values []HarnessValue, series string, labels map[string]string, want float64) {
	t.Helper()
	got := trafficLedgerValue(t, values, series, labels)
	if got.Value == nil || *got.Value != want || got.Reason != "" {
		t.Fatalf("%s = %+v, want %v", seriesName(series, labels), got, want)
	}
}

func trafficLedgerRequireMissing(t *testing.T, values []HarnessValue, series string, labels map[string]string, reason string) {
	t.Helper()
	got := trafficLedgerValue(t, values, series, labels)
	if got.Value != nil || !strings.Contains(got.Reason, reason) {
		t.Fatalf("%s = %+v, want no value and reason containing %q", seriesName(series, labels), got, reason)
	}
}
