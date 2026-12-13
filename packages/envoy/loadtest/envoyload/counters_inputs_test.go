package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheStoredInputsStopAtTheSideAFence(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	_, v := countersTestCluster(t)
	js, err := jetstream.New(v.conn)
	if err != nil {
		t.Fatal(err)
	}
	tracker := NewOfferedTracker()
	life, cancel := context.WithCancel(ctx)
	defer cancel()
	if err := tracker.ObserveStream(life, js, bus.Stream); err != nil {
		t.Fatal(err)
	}
	for _, payload := range []string{"one", "two", "past the fence"} {
		if _, err := js.Publish(ctx, "notifications.team.inputs", []byte(payload)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tracker.DrainTo(ctx, 3); err != nil {
		t.Fatal(err)
	}
	v.stored = func(ctx context.Context, fence uint64) ([]StoredMessage, error) {
		if err := tracker.DrainTo(ctx, fence); err != nil {
			return nil, err
		}
		return tracker.Stored(), nil
	}
	a := &countersAttempt{run: countersTestRun([]string{countersValuesCheck}, nil), clock: clock.Real(), endRecord: &DriverRecord{}}
	a.readStored(ctx, v, 2)
	record, problems := a.recordOf(v, &FinalizationInput{}, nil)
	if len(problems) != 0 || record.gap(inputStored) != "" || len(record.Stored) != 2 {
		t.Fatalf("stored = %+v, missing %s, problems %v", record.Stored, record.gap(inputStored), problems)
	}
	for i, m := range record.Stored {
		if m.StreamSeq != uint64(i+1) || m.Subject != "notifications.team.inputs" || m.Family != "team" || m.StoredAt.IsZero() || m.Bytes != 3 {
			t.Errorf("message %d = %+v", i, m)
		}
	}
	from := record.Stored[0].StoredAt.Add(-time.Second)
	round := func(at time.Time, n float64) CountersRound {
		return CountersRound{At: at, Metrics: []ProgramMetrics{{Program: programListener, InstanceID: "m0a", Body: minuteTestBody(map[string]float64{"team": n}, 0, 0, 0, 0, 0)}}}
	}
	for _, row := range minuteReadingsOf(&CountersEvidence{Records: record, Rounds: []CountersRound{round(from, 0), round(from.Add(time.Minute), 2)}}, nil, nil, nil, []OwedListener{{InstanceID: "m0a", StartedAt: from.Add(-time.Minute)}}) {
		if row.Reading == "stored" && (row.Verdict != RowPass || row.HarnessValue == nil || *row.HarnessValue != 2) {
			t.Fatalf("stored minute = %+v", row)
		}
	}
	identities, err := a.settleCensus(v).Identities(ctx, SettleFence{StreamSeq: 2})
	if err != nil || !slices.Equal(identities, []uint64{1, 2}) {
		t.Fatalf("identities = %v, %v", identities, err)
	}
	v.stored = func(context.Context, uint64) ([]StoredMessage, error) {
		return nil, errors.New("ordered consumer failed")
	}
	a.readStored(ctx, v, 2)
	record, _ = a.recordOf(v, &FinalizationInput{}, nil)
	if record.Stored != nil || !strings.Contains(record.gap(inputStored), "ordered consumer failed") {
		t.Fatalf("failed stored read became %+v: %s", record.Stored, record.gap(inputStored))
	}
}

func TestTheOwedRuleUsesTheBuildsExpositionLines(t *testing.T) {
	t.Parallel()
	a := &countersAttempt{run: countersTestRun([]string{countersValuesCheck}, nil), harnessCommit: testHarnessCommit, endRecord: &DriverRecord{}}
	for _, row := range []struct {
		name       string
		lines      []string
		buildError *string
		rule       string
		reason     string
	}{
		{"served", []string{"# HELP envoy_session_delivery_owed_oldest_seconds Age.", "# TYPE envoy_session_delivery_owed_oldest_seconds gauge", "envoy_session_delivery_owed_oldest_seconds{recipient_state=\"live\"} 0"}, nil, OwedRuleFramed, ""},
		{"empty file", []string{}, nil, OwedRuleNotCompared, "holds neither"},
		{"absent file", nil, nil, OwedRuleNotCompared, "could not be read"},
		{"failed build", nil, new("cannot read served-series: permission denied"), OwedRuleNotCompared, "permission denied"},
	} {
		t.Run(row.name, func(t *testing.T) {
			out, _ := a.recordOf(&countersTestView{}, &FinalizationInput{Builds: []BuildResult{{Program: programListener, Commit: new(testHarnessCommit), ServedSeries: row.lines, Error: row.buildError}}}, nil)
			choice := ChooseOwedAgeRule(*out.ListenerBuild, []ListenerScrape{{Instance: "m0a", Status: 200, Body: "envoy_session_delivery_owed_oldest_seconds{recipient_state=\"live\"} 0\n"}})
			if choice.Rule != row.rule || row.reason != "" && !strings.Contains(deref(choice.Reason), row.reason) {
				t.Fatalf("choice = %+v", choice)
			}
			if row.lines != nil && out.ListenerBuild.ServedSeries == nil {
				t.Fatal("a readable empty list became absent")
			}
		})
	}
}

func TestTheLedgerInputsFollowMovesEndsAndRefusedRoleSends(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	rec := DriverRecord{At: at(60), Ledger: DriverLedger{Sessions: []LedgerSession{
		{SessionID: "ses_a", Plugin: "omp", PluginVersion: "1", Listeners: []LedgerSpan{{Instance: "m0a", From: at(1), To: new(at(10))}, {Instance: "m1a", From: at(10), To: new(at(30))}}},
		{SessionID: "ses_b", Plugin: "omp", PluginVersion: "2", Listeners: []LedgerSpan{{Instance: "m0a", From: at(2)}}},
	}, Roles: []LedgerRole{{Role: "LOAD.input", SessionID: "ses_a", From: at(3), To: new(at(20))}, {Role: "LOAD.input", SessionID: "ses_b", From: at(20)}}},
		RoleSends: []DriverRoleSend{{Role: "LOAD.input", Path: "publish", CallerClass: "session", Caller: "ses_b", Instance: "m0a", At: at(5), Status: 202},
			{Role: "LOAD.input", Path: "publish", CallerClass: "shared_token", Instance: "m1a", At: at(6), Status: 403}},
	}
	out, problems := countersRecordOf(countersTestRun([]string{trafficCheck}, nil), rec, nil, nil, heldRegistries{})
	if len(problems) != 0 || out.gap(inputLedger) != "" || out.gap(inputRoleSends) != "" {
		t.Fatalf("problems %v, missing %v", problems, out.absent)
	}
	if out.gap(inputOperations) == "" {
		t.Fatal("a traffic run without a scripted operation lost its required evidence gap")
	}
	for _, row := range []struct {
		instance, series, version string
		second                    int
		want                      float64
	}{
		{"m0a", liveSessionsSeries, "1", 9, 1}, {"m0a", liveSessionsSeries, "1", 10, 0}, {"m1a", liveSessionsSeries, "1", 10, 1},
		{"m1a", liveSessionsSeries, "1", 30, 0}, {"m0a", liveSessionsSeries, "2", 30, 1},
		{"m0a", rolesHeldSeries, "", 9, 1}, {"m1a", rolesHeldSeries, "", 10, 1}, {"m1a", rolesHeldSeries, "", 20, 0}, {"m0a", rolesHeldSeries, "", 20, 1},
	} {
		labels := map[string]string{}
		if row.series == liveSessionsSeries {
			labels = map[string]string{"plugin": "omp", "plugin_version": row.version}
		}
		if got := ledgerCount(out.Ledger, row.instance, row.series, labels, at(row.second)); got != row.want {
			t.Errorf("%s %s %v at %d = %v, want %v", row.instance, row.series, labels, row.second, got, row.want)
		}
	}
	values, err := RoleSendValues(out.RoleSends)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.RoleSends) != 1 || out.RoleSends[0].At != at(5) || out.RoleSends[0].Instance != "m0a" || out.RoleSends[0].Caller != "ses_b" || len(out.RoleSendAttempts) != 2 || out.RoleSendAttempts[1].Status != 403 {
		t.Fatalf("sends = %+v, native = %+v", out.RoleSends, out.RoleSendAttempts)
	}
	for _, value := range values {
		if value.Labels["path"] == "publish" && value.Labels["caller"] == "shared_token" && (value.Value == nil || *value.Value != 0) {
			t.Fatal("a refused role send counted as successful")
		}
	}
	rec.RoleSends = append(rec.RoleSends, DriverRoleSend{Path: "publish", CallerClass: "session", Status: 0})
	out, _ = countersRecordOf(countersTestRun([]string{trafficCheck}, nil), rec, nil, nil, heldRegistries{})
	if !strings.Contains(out.gap(inputRoleSends), "no native answer") {
		t.Fatalf("an unanswered send became zero evidence: %v", out.absent)
	}
	machines := map[string]string{"m0a": "machine-0", "m0b": "machine-0", "m1a": "machine-1"}
	if count, why := liveLedgerCount(out, machines, "m0b", rolesHeldSeries, nil, at(25)); count != 1 || why != "" {
		t.Fatalf("replacement generation's roles = %v, %s", count, why)
	}
	out.States = []OwedStateSpan{{SessionID: "ses_b", State: registryUnresponsive, From: at(22)}}
	if count, why := liveLedgerCount(out, machines, "m0b", rolesHeldSeries, nil, at(25)); count != 0 || why != "" {
		t.Fatalf("an unresponsive holder contributes %v roles, %s", count, why)
	}
	if _, why := liveLedgerCount(out, machines, "m0b", rolesHeldSeries, nil, at(21)); why == "" {
		t.Fatal("an unknown registry state became a known zero")
	}
}

func TestTheOfferedInputAdmitsOnlyValuesActuallyOfferedInBothPhases(t *testing.T) {
	t.Parallel()
	run := countersTestRun([]string{trafficCheck}, nil)
	run.Run.Phases[1].Axes = map[string]float64{"live_sessions": 10}
	phase := func(name string, count float64, offered any) map[string]any {
		return map[string]any{"name": name, "profile": map[string]any{"axes": map[string]float64{"live_sessions": count}}, "offered_labels": offered}
	}
	offer := []OfferedLabel{{Metric: liveSessionsSeries, Label: "plugin", Values: []string{"omp"}}, {Metric: liveSessionsSeries, Label: "plugin_version", Values: []string{"2"}}}
	body := []byte("# TYPE envoy_live_sessions gauge\nenvoy_live_sessions{plugin=\"omp\",plugin_version=\"2\"} 10\n")
	for _, row := range []struct {
		name string
		low  any
		want RowVerdict
	}{{"offered twice", offer, RowPass}, {"offered only at high", []OfferedLabel{}, RowFail}} {
		t.Run(row.name, func(t *testing.T) {
			raw, _ := json.Marshal([]any{phase("one", 1, row.low), phase("two", 10, offer)})
			record, problems := countersRecordOf(run, DriverRecord{Phases: raw}, nil, nil, heldRegistries{})
			if len(problems) != 0 {
				t.Fatal(problems)
			}
			metrics := []ProgramMetrics{{Program: programListener, InstanceID: "m0a", Body: body}}
			served, err := servedSamples(metrics, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			c := cardinalityOf(run.Run, &CountersEvidence{Records: record, Phases: []CountersPhaseScrape{{Phase: "two", Metrics: []ProgramMetrics{}}}, Final: metrics, Served: served})
			if c == nil || c.Verdict != row.want {
				t.Fatalf("cardinality = %+v, want %s", c, row.want)
			}
		})
	}
}

func TestTheConnectionInputsKeepLossIntervalsAndIgnoreZeroDrops(t *testing.T) {
	t.Parallel()
	t0 := time.Date(2026, 12, 12, 10, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	registrations := []RegistrationTranscript{{SessionID: "ses_a", Status: 200, At: at(1)}, {SessionID: "ses_a", Status: 200, At: at(40)}}
	rec := DriverRecord{At: at(60), Registrations: registrations, ConnectionGaps: []ConnectionGap{
		{SessionID: "ses_a", Kind: GapSlowConsumer, At: at(10), Subject: "relay.a"},
		{SessionID: "ses_a", Kind: GapDisconnect, At: at(20)},
		{SessionID: "ses_a", Kind: GapReconnect, At: at(30)},
	}, SubscriptionDrops: []SubscriptionDrop{{SessionID: "ses_a", Subject: "relay.a", Dropped: 2}, {SessionID: "ses_zero", Dropped: 0}}}
	out, _ := countersRecordOf(countersTestRun([]string{countersValuesCheck}, nil), rec, nil, nil, heldRegistries{})
	if len(out.SessionGaps) != 4 || slices.ContainsFunc(out.SessionGaps, func(g OwedGap) bool { return g.Session == "ses_zero" }) {
		t.Fatalf("gaps = %+v", out.SessionGaps)
	}
	for _, kind := range []string{GapSlowConsumer, GapDisconnect, GapReconnect, "dropped 2"} {
		if !slices.ContainsFunc(out.SessionGaps, func(g OwedGap) bool {
			return g.Session == "ses_a" && g.ConnectionLoss && !g.From.IsZero() && !g.To.Before(g.From) && strings.Contains(g.Cause, kind)
		}) {
			t.Errorf("no %s gap in %+v", kind, out.SessionGaps)
		}
	}
	rec.ConnectionGaps = append(rec.ConnectionGaps, ConnectionGap{SessionID: "ses_stopped", Kind: GapDisconnect, At: at(45)})
	rec.Phases, _ = json.Marshal([]map[string]any{{"name": "one", "session_stops": []StopTranscript{{SessionID: "ses_stopped", StartedAt: at(41), Delete: StopAnswer{Status: 200, AnsweredAt: at(42)}}}}})
	out, _ = countersRecordOf(countersTestRun([]string{countersValuesCheck}, nil), rec, nil, nil, heldRegistries{})
	stopped := slices.DeleteFunc(slices.Clone(out.SessionGaps), func(g OwedGap) bool { return g.Session != "ses_stopped" })
	if len(stopped) != 1 || stopped[0].ConnectionLoss || !stopped[0].From.Equal(at(42)) {
		t.Fatalf("a deliberate stopped-session close became connection loss: %+v", stopped)
	}
}

func TestTheCensusMutationInputActsOnTheHarnessConnection(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url, v := countersTestCluster(t)
	control := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"events":[]}`) }))
	defer control.Close()
	objects := newMemoryStore()
	line := fmt.Appendf(nil, "{\"msg\":\"observation control listening\",\"addr\":%q}\n", strings.TrimPrefix(control.URL, "http://"))
	v.generations[0].Spool = spooledProbeGeneration(t, objects, "census-inputs", line).Spool
	harness := testnats.Connect(t, url)
	t.Cleanup(harness.Close)
	js, err := jetstream.New(harness)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.CreateKeyValue(ctx, jetstream.KeyValueConfig{Bucket: bus.InterestBucket}); err != nil {
		t.Fatal(err)
	}
	a := &countersAttempt{run: countersTestRun([]string{censusCheck}, nil), censusCase: CensusCaseStoredRowEligibility, clock: clock.Real(), store: objects}
	a.run.Run.Builds[0].Tags = []string{observationBuildTag}
	t.Cleanup(a.stop)
	parts := &ReaderCaseDriver{HarnessConn: harness}
	caseRun, missing := a.censusCaseRun(ctx, v, parts, time.Now())
	if len(missing) != 0 {
		t.Fatal(missing)
	}
	stream := caseRun.Stream
	first, err := stream.Publish(ctx, "notifications.team.inputs", []byte("one"))
	if err != nil {
		t.Fatal(err)
	}
	second, err := stream.Publish(ctx, "notifications.team.inputs", []byte("two"))
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.DeleteMessage(ctx, second); err != nil {
		t.Fatal(err)
	}
	has, raw, err := stream.HasMessage(ctx, second)
	if err != nil || has || !strings.Contains(string(raw), "10037") {
		t.Fatalf("removed = %t, %s, %v", has, raw, err)
	}
	if err := stream.PurgeBelow(ctx, second); err != nil {
		t.Fatal(err)
	}
	if has, _, err := stream.HasMessage(ctx, first); err != nil || has {
		t.Fatalf("purged = %t, %v", has, err)
	}
	row := store.Interest{SessionID: "ses_inputs", Topics: []string{"notifications.>", "*.team.>"}}
	if _, err := stream.PutInterestRow(ctx, row); err != nil {
		t.Fatal(err)
	}
	got, found, err := stream.InterestRow(ctx, row.SessionID)
	if err != nil || !found || !slices.Equal(got.Topics, row.Topics) {
		t.Fatalf("row = %+v, %t, %v", got, found, err)
	}
	before, err := stream.PrivateStream(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := stream.AddPrivateSubject(ctx, "notifications.envoy.exceptions.foo.bar"); err != nil {
		t.Fatal(err)
	}
	after, err := stream.PrivateStream(ctx)
	if err != nil || !slices.Contains(after.Subjects, "notifications.envoy.exceptions.foo.bar") || before.Storage != after.Storage || before.Retention != after.Retention {
		t.Fatalf("private stream = %+v, %v", after, err)
	}
	a.censusCase = CensusCaseStableProfile
	a.run.Run.Builds[0].Tags = nil
	stable, missing := a.censusCaseRun(ctx, v, parts, time.Time{})
	if len(missing) != 0 {
		t.Fatal(missing)
	}
	if _, err := stable.Stream.Publish(ctx, "notifications.team.inputs", nil); err == nil {
		t.Fatal("C0 acquired a mutation")
	}
	v.conn.Close()
	if _, err := stable.Stream.Bounds(ctx); err == nil {
		t.Fatal("C0 read on the harness connection instead of its closed observer connection")
	}
	if _, err := stream.Publish(ctx, "notifications.team.inputs", []byte("harness still open")); err != nil {
		t.Fatal(err)
	}
	harness.Close()
	if has, _, err := stream.HasMessage(ctx, first); err == nil || has {
		t.Fatalf("failed read became removal proof: %t, %v", has, err)
	}
}

func TestTheGaugeInputsReadSpoolsAndActOnTheLedger(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	var acts []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("after") == "1" {
			fmt.Fprint(w, `{"events":[]}`)
			return
		}
		if r.URL.Path == "/test/events" {
			fmt.Fprint(w, `{"events":[{"seq":1,"kind":"binding-read-settled","binding":{"result":"positive","generation":"g1","subject":"binding.a","started":"2026-12-12T10:00:00Z"}}]}`)
			return
		}
		if r.URL.Path == "/test/metric-clock" {
			fmt.Fprint(w, `{"now":"2026-12-12T10:00:00Z"}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer server.Close()
	storage := newMemoryStore()
	output := fmt.Appendf(nil, "{\"msg\":\"observation control listening\",\"addr\":%q}\n{\"msg\":\"session relays follow the durable binding\",\"relaying\":true}\n", strings.TrimPrefix(server.URL, "http://"))
	output = append(output, []byte("{\"time\":\"2026-12-12T10:00:00Z\",\"msg\":\"session relay record\",\"machine_id\":\"machine-0\",\"process_id\":\"00000000000000000000000000000001\",\"event\":\"bind\",\"bind_id\":\"g1\",\"branch\":\"none\",\"deliver_subject\":\"binding.a\",\"process_start\":\"2026-12-12T09:00:00Z\"}\n")...)
	spool := spooledProbeGeneration(t, storage, "m0a", output).Spool
	v := &countersTestView{generations: []DriverGeneration{{Program: programListener, InstanceID: "m0a", MachineID: "machine-0", Spool: spool}}, record: DriverRecord{Ledger: DriverLedger{
		Sessions: []LedgerSession{{SessionID: "ses_input", Listeners: []LedgerSpan{{Instance: "m0a", From: time.Now().Add(-time.Minute)}}}}, Roles: []LedgerRole{{Role: "LOAD.input", SessionID: "ses_input", From: time.Now().Add(-time.Minute)}}}}}
	parts := &ReaderCaseDriver{NextInstance: func(ReplicaProcess) string { return "m0b" }, Register: func(_ context.Context, instance, id string, self bool, topics []string) error {
		acts = append(acts, "register "+instance+" "+id)
		return nil
	},
		ClaimRole: func(_ context.Context, instance, id, role string) error {
			acts = append(acts, "claim "+instance+" "+id+" "+role)
			return nil
		}, DeliverRole: func(_ context.Context, instance, role string) error {
			acts = append(acts, "deliver "+instance+" "+role)
			return nil
		},
		RecreateDurable: func(_ context.Context, machine string) error { acts = append(acts, "recreate "+machine); return nil }}
	a := &countersAttempt{run: countersTestRun([]string{trafficCheck}, nil), gaugeCase: GaugeCaseTwoProcessBinding, clock: clock.Real(), store: storage}
	t.Cleanup(a.stop)
	run, missing := a.gaugeCaseRun(ctx, v, parts)
	if len(missing) != 0 || run.Sessions != 1 || run.Roles != 1 {
		t.Fatalf("case = %+v, missing %v", run, missing)
	}
	if err := run.Setup(ctx, "m0a"); err != nil {
		t.Fatal(err)
	}
	if err := run.DeliverRole(ctx, "m0b"); err != nil {
		t.Fatal(err)
	}
	if err := run.RecreateDurable(ctx); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(acts, []string{"register m0a ses_input", "claim m0a ses_input LOAD.input", "deliver m0b LOAD.input", "recreate machine-0"}) {
		t.Fatalf("acts = %v", acts)
	}
	lines, err := run.Relaying(ctx, "m0a")
	if err != nil || !slices.Equal(lines, []bool{true}) {
		t.Fatalf("relaying = %v, %v", lines, err)
	}
	event, err := run.Control.Await(ctx, "m0a", 0, func(e listenertest.Event) bool {
		return e.Binding != nil && e.Binding.Result == listenertest.BindingReadPositive
	})
	if err != nil || event.Binding.Generation != "g1" {
		t.Fatalf("read = %+v, %v", event, err)
	}
	a.gaugeCase = ""
	a.run.Run.Checks = []string{countersValuesCheck}
	a.run.Run.Builds[0].Tags = []string{observationBuildTag}
	a.run.Settle = time.Nanosecond
	if err := a.beforeEndStop(ctx, v); err != nil {
		t.Fatal(err)
	}
	if len(a.bindingProcesses) != 1 || len(a.bindingProcesses[0].PositiveEvidence) != 1 || a.bindingProcesses[0].PositiveEvidence[0].Report == nil {
		t.Fatalf("binding input = %+v", a.bindingProcesses)
	}
	proof := a.bindingProcesses[0].PositiveEvidence[0].Report
	if _, err := storage.ReadObject(ctx, proof.Object, proof.ObjectGeneration); err != nil {
		t.Fatal(err)
	}
}

func TestTheBindingReplyInputHoldsOnlyTheSelectedGenerationUntilAttemptEnd(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	url, v := countersTestCluster(t)
	js, err := v.conn.JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: bus.ListenerDurable("machine-0"), AckPolicy: nats.AckExplicitPolicy}, nats.Context(ctx)); err != nil {
		t.Fatal(err)
	}
	run := countersTestRun([]string{trafficCheck}, map[string]any{gaugeCaseKnob: GaugeCaseBindingEvidenceExpiry})
	run.Run.Variant = VariantGaugeBindingExpiry
	a, driver := countersPrepare(t, &countersObserver{clock: clock.Real()}, run, startedRecorder(t, newMemoryStore(), "binding-input", "pod-1", time.Now(), ExecutorLoad))
	t.Cleanup(a.stop)
	_, interpose := driver.interposition()
	if interpose == nil {
		t.Fatal("Prepare installed no G2 interposition")
	}
	aURL, err := interpose(ctx, DriverGeneration{Program: programListener, InstanceID: "m0a", MachineID: "machine-0"}, url)
	if err != nil {
		t.Fatal(err)
	}
	bURL, err := interpose(ctx, DriverGeneration{Program: programListener, InstanceID: "m0b", MachineID: "machine-0"}, url)
	if err != nil {
		t.Fatal(err)
	}
	first := testnats.Connect(t, aURL)
	t.Cleanup(first.Close)
	second := testnats.Connect(t, bURL)
	t.Cleanup(second.Close)
	subject := "$JS.API.CONSUMER.INFO." + bus.Stream + "." + bus.ListenerDurable("machine-0")
	if _, err := first.RequestWithContext(ctx, subject, nil); err != nil {
		t.Fatal(err)
	}
	if err := a.holdBindingReplies(ctx, "m0a"); err != nil {
		t.Fatal(err)
	}
	request, cancel := context.WithCancel(ctx)
	defer cancel()
	ended := make(chan error, 1)
	go func() { _, err := first.RequestWithContext(request, subject, nil); ended <- err }()
	testwait.Eventually(t, "A's binding reply held", func() bool { return a.bindingRepliesHeld("m0a") })
	if _, err := first.RequestWithContext(ctx, "$JS.API.INFO", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := second.RequestWithContext(ctx, subject, nil); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := testwait.Receive(t, "the held request canceled", ended); !errors.Is(err, context.Canceled) {
		t.Fatalf("held request = %v", err)
	}
	first.Close()
	second.Close()
	a.stop()
	address := strings.TrimPrefix(aURL, "nats://")
	if conn, err := net.Dial("tcp", address); err == nil {
		conn.Close()
		t.Fatal("attempt end left the reply holder listening")
	}
}

func TestTheProofSearchDistinguishesAbsentResultsFromFailedReads(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	root := newMemoryStore()
	folder, err := NewResultsFolder(root, "proof-inputs")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	write := func(id string, body []byte) {
		attempt := root.at(AttemptPrefix("proof-inputs", id, "pod-1"))
		startedRecorder(t, attempt, id, "pod-1", now, ExecutorLoad)
		if body != nil {
			if _, err := attempt.InsertOnce(ctx, resultsObject, "application/json", body); err != nil {
				t.Fatal(err)
			}
		}
	}
	write("running", nil)
	end := EndRecord{Schema: ResultsSchema, RunID: "proof", Status: StatusComplete, Harness: HarnessMeta{Commit: testHarnessCommit}, Run: RunMeta{Checks: []string{apiProofCheck}},
		Execution: ExecutionRecord{Executor: ExecutorAPIAccounting, ExternalTest: &ExternalTestSpec{Mode: apiProofModeNormal}}, Attempt: AttemptRecord{PodUID: "pod-1", StartedAt: now}}
	body, err := json.Marshal(end)
	if err != nil {
		t.Fatal(err)
	}
	write("proof", body)
	a := &countersAttempt{view: &countersTestView{folder: folder}, harnessCommit: testHarnessCommit}
	proof, problems := a.proofRun(ctx)
	if proof == nil || proof.End.RunID != "proof" || len(problems) != 0 {
		t.Fatalf("proof = %+v, problems %v", proof, problems)
	}
	write("broken", []byte("{not JSON"))
	_, problems = a.proofRun(ctx)
	if len(problems) == 0 || !slices.ContainsFunc(problems, func(s string) bool { return strings.Contains(s, "broken") }) {
		t.Fatalf("failed read disappeared behind the valid proof: %v", problems)
	}
}
