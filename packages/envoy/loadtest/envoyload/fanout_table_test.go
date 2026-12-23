package envoyload

import (
	"bytes"
	"compress/gzip"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// fanoutMade is the made record of run, an arm's load run or kill run, as an editable JSON object.
func fanoutMade(t *testing.T, run string) jobj {
	t.Helper()
	data, _, err := fanoutTableMadeFiles(run)
	if err != nil {
		t.Fatal(err)
	}
	var m jobj
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// fanoutTestRun is a record the table reads, with its trace's requests.
type fanoutTestRun struct {
	record jobj
	trace  []TracedRequest
}

// fanoutMadeRun is made run's record with its made trace.
func fanoutMadeRun(t *testing.T, run string) fanoutTestRun {
	t.Helper()
	_, trace, err := fanoutTableMadeFiles(run)
	if err != nil {
		t.Fatal(err)
	}
	return fanoutTestRun{fanoutMade(t, run), fanoutTraceLines(t, trace)}
}

// fanoutTraceLines is the requests of a trace's lines.
func fanoutTraceLines(t *testing.T, data []byte) []TracedRequest {
	t.Helper()
	var lines []TracedRequest
	for dec := json.NewDecoder(bytes.NewReader(data)); dec.More(); {
		var line TracedRequest
		if err := dec.Decode(&line); err != nil {
			t.Fatal(err)
		}
		lines = append(lines, line)
	}
	return lines
}

// fanoutTableOf is the table of records, each with the made trace whose artifact its
// cluster.fanout_requests names.
func fanoutTableOf(t *testing.T, records ...jobj) (FanoutTable, error) {
	t.Helper()
	made := slices.Concat(fanoutMadeRunNames(NativeLayoutScan), fanoutMadeRunNames(NativeLayoutRouter))
	var runs []fanoutTestRun
	for _, m := range records {
		artifact := m["cluster"].(jobj)["fanout_requests"].(jobj)["artifact"]
		i := slices.IndexFunc(made, func(run string) bool { return fanoutTableTraceFile(run) == artifact })
		if i < 0 {
			t.Fatalf("the record %v names no made trace: %v", m["run_id"], artifact)
		}
		runs = append(runs, fanoutTestRun{m, fanoutMadeRun(t, made[i]).trace})
	}
	return fanoutTableOfRuns(t, runs...)
}

// fanoutTableOfRuns is the table of runs, each record first validated against
// results-v1.schema.json.
func fanoutTableOfRuns(t *testing.T, runs ...fanoutTestRun) (FanoutTable, error) {
	t.Helper()
	schema := resultsSchema(t, "")
	var read []FanoutRun
	for _, run := range runs {
		data, err := json.Marshal(run.record)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(doc); err != nil {
			t.Fatalf("the record %v violates results-v1.schema.json: %v", run.record["run_id"], err)
		}
		var rec EndRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		var trace bytes.Buffer
		for _, line := range run.trace {
			if err := json.NewEncoder(&trace).Encode(line); err != nil {
				t.Fatal(err)
			}
		}
		read = append(read, FanoutRun{Record: &rec, Trace: func() (io.ReadCloser, error) { return io.NopCloser(bytes.NewReader(trace.Bytes())), nil }})
	}
	return FanoutBenchTable(read)
}

// fanoutPhaseOf is the record's phase named name.
func fanoutPhaseOf(t *testing.T, m jobj, name string) jobj {
	t.Helper()
	for _, p := range m["phases"].([]any) {
		if p.(jobj)["name"] == name {
			return p.(jobj)
		}
	}
	t.Fatalf("the record holds no phase %s", name)
	return nil
}

// fanoutFillOf is the record's fill_mailboxes event.
func fanoutFillOf(m jobj) jobj {
	return m["events"].(jobj)[fillMailboxes].([]any)[0].(jobj)
}

// fanoutStoreOf is store stream of phase's stored kinds.
func fanoutStoreOf(t *testing.T, m jobj, phase, stream string) jobj {
	t.Helper()
	for _, s := range fanoutPhaseOf(t, m, phase)["stored_kinds"].(jobj)["stores"].([]any) {
		if s.(jobj)["stream"] == stream {
			return s.(jobj)
		}
	}
	t.Fatalf("phase %s's stored kinds read no %s", phase, stream)
	return nil
}

// fanoutRowOf is the one row of the table of m.
func fanoutRowOf(t *testing.T, m jobj) FanoutTableRow {
	t.Helper()
	table, err := fanoutTableOf(t, m)
	if err != nil || len(table.Rows) != 1 {
		t.Fatalf("the table is %+v (%v), want one row", table, err)
	}
	return table.Rows[0]
}

// fanoutRefused checks that the table refuses records, naming want.
func fanoutRefused(t *testing.T, want string, records ...jobj) {
	t.Helper()
	table, err := fanoutTableOf(t, records...)
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Errorf("the table answers %+v (%v), want a refusal naming %q", table, err, want)
	}
}

// fanoutKindRateOf is phase's growth of the kind of store, form and kind.
func fanoutKindRateOf(t *testing.T, phase FanoutTablePhase, store, form, kind string) FanoutTableKindRate {
	t.Helper()
	for _, k := range phase.Kinds {
		if k.Store == store && k.Form == form && k.Kind == kind {
			return k
		}
	}
	t.Fatalf("phase %s's kinds are %s, with no %s %s %q", phase.Name, workloadRaw(phase.Kinds), store, form, kind)
	return FanoutTableKindRate{}
}

// fanoutAt is the made records' clock at hour 12, minute m and second s of their day.
func fanoutAt(m, s int) time.Time { return time.Date(2026, 12, 21, 12, m, s, 0, time.UTC) }

// The table reads each record, of one arm, partition count and seed, as its made record holds it:
// each measured phase's values from that phase's own record and steps alone, and from the
// full-store phase only its correctness, drain_finished, its arm's window clause, M, the copy-fence
// versions F counts and its stored messages and keys by kind, apart from the kinds outside it that
// the retained bytes read. Each case is a stated edit of a made record, validated against
// results-v1.schema.json before the table reads it. The table refuses a record whose drain
// finished with sources still above the checkpoints, one with a stored message of no kind in or
// outside the phase, one whose ENVOY_CONTROL, as the native setup read it back, allows deletes,
// and one without the deciding mark. Each made run, its record and its trace, is what envoy-judge
// fanout-table -make-record writes, and the command reads each record with its trace from
// artifacts/ beside it, refusing a run whose trace does not open or does not read whole.
func TestTheFanoutTableReadsEachCriterionFromItsPhase(t *testing.T) {
	t.Parallel()
	t.Run("each measured phase from its own record", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutScan)
		row := fanoutRowOf(t, m)
		if row.Arm != NativeLayoutScan || row.Partitions != 2 || row.Seed != 20903 || len(row.Phases) != 2 || row.Phases[0].Name != "one-times" || row.Phases[1].Name != "ten-times" {
			t.Fatalf("the row is %s, want the scan arm at 2 partitions and seed 20903 with its one-times and ten-times phases", workloadRaw(row))
		}
		ten := row.Phases[1]
		phase := fanoutPhaseOf(t, m, "ten-times")
		var counts StorageToReceiptSummary
		if err := json.Unmarshal(workloadRaw(phase["counts"]), &counts); err != nil || !bytes.Equal(workloadRaw(ten.Counts), workloadRaw(counts)) {
			t.Errorf("the ten-times row's counts are %s, want the phase's %s (%v)", workloadRaw(ten.Counts), workloadRaw(phase["counts"]), err)
		}
		if len(ten.Replicas) != 2 || ten.Replicas[0].PeakMemoryBytes == nil || *ten.Replicas[0].PeakMemoryBytes != fanoutMadeReplicaMemory["ten-times"] {
			t.Errorf("the ten-times row's replicas are %s, want each replica's steady window of the phase", workloadRaw(ten.Replicas))
		}
		if got := ten.NATSMemory["nats-0"]; got == nil || *got != fanoutMadeNATSMemory["ten-times"] {
			t.Errorf("the ten-times row's NATS memory is %s, want the phase's step reads", workloadRaw(ten.NATSMemory))
		}
		// The full-store step's measures, far above the measured phases', reach no phase's row.
		edited := fanoutMade(t, NativeLayoutScan)
		for _, p := range edited["processes"].([]any) {
			if rc, ok := p.(jobj)["replica_container"].(jobj); ok {
				for _, w := range rc["windows"].([]any) {
					if w.(jobj)["phase"] == "full-store" {
						w.(jobj)["peak_memory_bytes"] = 1 << 40
					}
				}
			}
		}
		for _, s := range edited["steps"].([]any) {
			if s.(jobj)["phase"] == "full-store" {
				for _, srv := range s.(jobj)["servers"].([]any) {
					srv.(jobj)["memory_current_bytes"] = 1 << 40
				}
			}
		}
		if got := fanoutRowOf(t, edited); !bytes.Equal(workloadRaw(got.Phases), workloadRaw(row.Phases)) {
			t.Errorf("with the full-store step's measures raised the phases read %s, want %s", workloadRaw(got.Phases), workloadRaw(row.Phases))
		}
	})
	t.Run("a drain finished with sources above the checkpoints is refused", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutScan)
		fanoutFillOf(m)["sources_above_checkpoints"] = 3
		fanoutRefused(t, "drain_finished is true while 3 sources stay above the committed checkpoints", m)
	})
	t.Run("each partition's count inside the phase, not a larger one earlier", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutScan)
		// A takeover's catch-up earlier in the run held more sources above the checkpoint than the
		// phase's windows did.
		m["cluster"].(jobj)["fanout_max_unsettled"] = jobj{"0": 900, "1": 900}
		fanoutFillOf(m)["window_max_above_checkpoint"] = jobj{"0": 256, "1": 200}
		full := fanoutRowOf(t, m).FullStore
		if full == nil || full.WindowMaxAboveCheckpoint["0"] != 256 || full.WindowMaxAboveCheckpoint["1"] != 200 {
			t.Errorf("the full-store row is %s, want the phase's own counts 256 and 200", workloadRaw(full))
		}
	})
	t.Run("the read-once clause from the router's record", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutRouter)
		full := fanoutRowOf(t, m).FullStore
		fill := fanoutFillOf(m)
		if full == nil || !bytes.Equal(workloadRaw(full.BacklogAtDrain), workloadRaw(fill["backlog_at_drain"])) || full.Drain == nil || !full.Drain.Finished ||
			!full.DrainFinished || full.WindowMaxAboveCheckpoint["router"] == 0 || full.M == nil {
			t.Errorf("the router's full-store row is %s, want its backlog at the drain's start %s, its drain and the router's own count", workloadRaw(full), workloadRaw(fill["backlog_at_drain"]))
		}
	})
	t.Run("the phase's kinds stay out of the retained bytes", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutScan)
		row := fanoutRowOf(t, m)
		kinds := fanoutPhaseOf(t, m, "full-store")["stored_kinds"].(jobj)["kinds"].([]any)
		var inside, outside uint64
		for _, k := range kinds {
			k := k.(jobj)
			if k["store"] == native.MailboxStream {
				inside += uint64(k["inside"].(jobj)["bytes"].(float64))
				outside += uint64(k["outside"].(jobj)["bytes"].(float64))
			}
		}
		if inside == 0 || row.RetainedBytes[native.MailboxStream] != outside {
			t.Errorf("ENVOY_MAILBOXES retains %d bytes in the row, want the %d outside the phase, apart from its %d inside", row.RetainedBytes[native.MailboxStream], outside, inside)
		}
		burst := slices.IndexFunc(row.FullStore.Kinds, func(k FanoutTableKind) bool { return k.Kind == kindBurstCopy })
		retainedBurst := slices.IndexFunc(row.Retained, func(k FanoutTableKind) bool { return k.Kind == kindBurstCopy && k.Count > 0 })
		if burst < 0 || row.FullStore.Kinds[burst].Count == 0 || retainedBurst >= 0 {
			t.Errorf("the phase's kinds are %s and the retained kinds %s, want the burst copies in the phase's rows alone", workloadRaw(row.FullStore.Kinds), workloadRaw(row.Retained))
		}
	})
	t.Run("a stored message of no kind is refused, in or outside the phase", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct{ phase, side string }{{"full-store", "inside"}, {"one-times", "outside"}} {
			m := fanoutMade(t, NativeLayoutScan)
			store := fanoutStoreOf(t, m, row.phase, "KV_"+topology.FanoutStateBucket)
			store["no_kind"].(jobj)[row.side] = jobj{"count": 1, "bytes": 60}
			store["no_kind_subjects"] = []any{"$KV." + topology.FanoutStateBucket + ".stray"}
			fanoutRefused(t, "1 stored message of no kind", m)
		}
	})
	t.Run("an ENVOY_CONTROL that allows deletes is refused", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutScan)
		m["cluster"].(jobj)["native_setup"].(jobj)["streams"].(jobj)[topology.ControlStream].(jobj)["deny_delete"] = false
		fanoutRefused(t, "its ENVOY_CONTROL, as the native setup read it back, allows deletes", m)
	})
	t.Run("a record without the deciding mark is refused", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutScan)
		delete(m["run"].(jobj)["effective"].(jobj)["native"].(jobj), "deciding")
		fanoutRefused(t, "no deciding record", m)
	})
	t.Run("each stored kind's gain since the step before, its interval, rates and largest record", func(t *testing.T) {
		t.Parallel()
		row := fanoutRowOf(t, fanoutMade(t, NativeLayoutScan))
		// The one-times step is the run's first: it gains each kind from empty stores over the
		// time from its phase's start to its read of the kind's store. The ten-times step gains
		// what the stores hold above the one-times read, over the time between the two reads, which
		// read ENVOY_MAILBOXES at 12:23:00 and 12:42:00 and the liveness bucket 2 seconds later.
		copyForm := native.SessionMailboxPrefix + "<sid>.<ctx>"
		for _, want := range []struct {
			phase       int
			store, form string
			kind        string
			rate        FanoutTableKindRate
		}{
			{0, native.MailboxStream, copyForm, kindCopy, FanoutTableKindRate{Count: 3000, Bytes: 5400000, From: fanoutAt(5, 0), To: fanoutAt(23, 0),
				IntervalS: 1080, CountPerS: new(3000.0 / 1080), BytesPerS: new(5400000.0 / 1080), Largest: 2700}},
			{1, native.MailboxStream, copyForm, kindCopy, FanoutTableKindRate{Count: 30000, Bytes: 54000000, From: fanoutAt(23, 0), To: fanoutAt(42, 0),
				IntervalS: 1140, CountPerS: new(30000.0 / 1140), BytesPerS: new(54000000.0 / 1140), Largest: 2700}},
			{1, "KV_" + topology.FanoutLivenessBucket, "<partition>", "", FanoutTableKindRate{Count: 20, Bytes: 1920, From: fanoutAt(23, 2), To: fanoutAt(42, 2),
				IntervalS: 1140, CountPerS: new(20.0 / 1140), BytesPerS: new(1920.0 / 1140), Largest: 144}},
		} {
			want.rate.Store, want.rate.Form, want.rate.Kind = want.store, want.form, want.kind
			got := fanoutKindRateOf(t, row.Phases[want.phase], want.store, want.form, want.kind)
			if !bytes.Equal(workloadRaw(got), workloadRaw(want.rate)) {
				t.Errorf("the %s row's %s %s %q is %s, want %s", row.Phases[want.phase].Name, want.store, want.form, want.kind, workloadRaw(got), workloadRaw(want.rate))
			}
		}
	})
	t.Run("the phase's own copy lag, NATS CPU and JetStream API requests", func(t *testing.T) {
		t.Parallel()
		row := fanoutRowOf(t, fanoutMade(t, NativeLayoutScan))
		one, ten := row.Phases[0], row.Phases[1]
		if want := (LatencySummary{Count: 30000, P50MS: new(55.0), P99MS: new(400.0), MaxMS: new(1500.0)}); !bytes.Equal(workloadRaw(ten.CopyLag), workloadRaw(want)) {
			t.Errorf("the ten-times row's copy lag is %s, want the phase's %s", workloadRaw(ten.CopyLag), workloadRaw(want))
		}
		// Each NATS container's steady window of the phase's step, never the full-store step's,
		// whose CPU is far above both.
		for _, want := range []struct {
			phase  FanoutTablePhase
			server string
			cpu    FanoutTableCPU
		}{
			{one, "nats-0", FanoutTableCPU{PeakCPUCores: new(0.75), MeanCPUCores: new(0.5)}},
			{ten, "nats-1", FanoutTableCPU{PeakCPUCores: new(2.75), MeanCPUCores: new(2.0)}},
			{ten, "nats-2", FanoutTableCPU{PeakCPUCores: new(3.0), MeanCPUCores: new(2.25)}},
		} {
			if got := want.phase.NATSCPU[want.server]; !bytes.Equal(workloadRaw(got), workloadRaw(want.cpu)) {
				t.Errorf("the %s row's CPU of %s is %s, want %s", want.phase.Name, want.server, workloadRaw(got), workloadRaw(want.cpu))
			}
		}
		want := &PhaseAPIRequests{From: fanoutAt(26, 0), To: fanoutAt(41, 0), Requests: 900000, PerS: 1000, ByFamily: map[string]int{"DIRECT.GET": 600000, "STREAM.INFO": 300000}}
		if !bytes.Equal(workloadRaw(ten.JetStreamAPIRequests), workloadRaw(want)) {
			t.Errorf("the ten-times row's JetStream API requests are %s, want the phase's %s", workloadRaw(ten.JetStreamAPIRequests), workloadRaw(want))
		}
	})
	t.Run("each measured phase's hot recipient as recorded, an unmeasured one null", func(t *testing.T) {
		t.Parallel()
		// The scanning arm's load run records a hot recipient in each measured phase, its copy lag
		// apart from the phase's over every session.
		row := fanoutRowOf(t, fanoutMade(t, NativeLayoutScan))
		for i, want := range []*HotRecipient{
			{SessionID: scheduleSessionID(7), OfferedCopiesPerS: 0.5, CopyLag: LatencySummary{Count: 450, P50MS: new(45.0), P99MS: new(210.0), MaxMS: new(700.0)},
				ReceiptLatency: LatencySummary{Count: 450, P50MS: new(20.0), P99MS: new(160.0), MaxMS: new(450.0)}},
			{SessionID: scheduleSessionID(7), OfferedCopiesPerS: 5, CopyLag: LatencySummary{Count: 4500, P50MS: new(70.0), P99MS: new(650.0), MaxMS: new(1900.0)},
				ReceiptLatency: LatencySummary{Count: 4500, P50MS: new(25.0), P99MS: new(900.0), MaxMS: new(2100.0)}},
		} {
			if got := row.Phases[i].HotRecipient; !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
				t.Errorf("the %s row's hot recipient is %s, want the phase's %s", row.Phases[i].Name, workloadRaw(got), workloadRaw(want))
			}
		}
		// The read-once arm's one-times phase recorded none: its row writes null, never 0, which
		// the fresh reader reads as not measured.
		router := fanoutRowOf(t, fanoutMade(t, NativeLayoutRouter))
		if one := router.Phases[0]; one.HotRecipient != nil || !bytes.Contains(workloadRaw(one), []byte(`"hot_recipient":null`)) || router.Phases[1].HotRecipient == nil {
			t.Errorf("the read-once arm's phases read hot recipients %s and %s, want null where none was recorded and the ten-times phase's",
				workloadRaw(one.HotRecipient), workloadRaw(router.Phases[1].HotRecipient))
		}
	})
	t.Run("both read-once values where the ten-times values miss the marks, unmarked", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, NativeLayoutRouter)
		want := fanoutRowOf(t, m).FullStore
		ten := fanoutPhaseOf(t, m, "ten-times")
		ten["counts"].(jobj)["storage_to_receipt"] = jobj{"count": 4000, "p50_ms": 90000.0, "p99_ms": 600000.0, "max_ms": 900000.0}
		ten["kv_writes_per_s"] = jobj{topology.FanoutStateBucket: 1e6}
		row := fanoutRowOf(t, m)
		if !bytes.Equal(workloadRaw(row.FullStore), workloadRaw(want)) {
			t.Errorf("the router's full-store row beside missed ten-times marks is %s, want %s", workloadRaw(row.FullStore), workloadRaw(want))
		}
		for _, key := range []string{`"pass":`, `"passed":`, `"passes":`, `"verdict":`, `"verdicts":`, `"mark":`, `"marks":`, `"selected":`} {
			if bytes.Contains(workloadRaw(row), []byte(key)) {
				t.Errorf("the row %s holds %s: the table applies no mark", workloadRaw(row), key)
			}
		}
	})
	t.Run("the committed made runs are the command's", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		for _, arm := range []string{NativeLayoutScan, NativeLayoutRouter} {
			if err := runJudgeCommand(t.Context(), []string{"fanout-table", "-make-record", arm, "-out-dir", dir}, io.Discard); err != nil {
				t.Fatalf("envoy-judge fanout-table -make-record %s: %v", arm, err)
			}
			for _, run := range fanoutMadeRunNames(arm) {
				if _, err := fanoutTableOf(t, fanoutMade(t, run)); err != nil {
					t.Errorf("the table refuses the made run %s: %v", run, err)
				}
				// A trace is held by what it holds, not by its compressed bytes, which another
				// release of compress/flate may write otherwise.
				for _, file := range []struct {
					name string
					read func(*testing.T, string) []byte
				}{
					{fanoutTableRecordFile(run), fanoutReadFile},
					{filepath.Join("artifacts", fanoutTableTraceFile(run)), fanoutGunzip},
				} {
					if !bytes.Equal(file.read(t, filepath.Join("testdata", file.name)), file.read(t, filepath.Join(dir, file.name))) {
						t.Errorf("testdata/%s is not what -make-record makes: run `go run ./loadtest envoy-judge fanout-table -make-record %s` in packages/envoy", file.name, arm)
					}
				}
			}
		}
	})
	t.Run("the command reads each record with its trace from artifacts/ beside it", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		if err := runJudgeCommand(t.Context(), []string{"fanout-table", "-make-record", NativeLayoutScan, "-out-dir", dir}, io.Discard); err != nil {
			t.Fatalf("envoy-judge fanout-table -make-record %s: %v", NativeLayoutScan, err)
		}
		kill := NativeLayoutScan + fanoutMadeKillSuffix
		args := []string{"fanout-table", filepath.Join(dir, fanoutTableRecordFile(NativeLayoutScan)), filepath.Join(dir, fanoutTableRecordFile(kill))}
		var out bytes.Buffer
		if err := runJudgeCommand(t.Context(), args, &out); err != nil {
			t.Fatalf("envoy-judge %s: %v", strings.Join(args, " "), err)
		}
		var table FanoutTable
		if err := json.Unmarshal(out.Bytes(), &table); err != nil || len(table.Rows) != 2 || table.Rows[0].RunID != "fanout-table-scan" || table.Rows[1].RunID != "fanout-table-scan-kill" {
			t.Errorf("the command writes %s (%v), want the rows of fanout-table-scan and fanout-table-scan-kill", out.Bytes(), err)
		}
		trace := filepath.Join(dir, "artifacts", fanoutTableTraceFile(kill))
		data := fanoutReadFile(t, trace)
		if err := os.WriteFile(trace, data[:len(data)/2], 0o644); err != nil {
			t.Fatal(err)
		}
		if err := runJudgeCommand(t.Context(), args, io.Discard); err == nil || !strings.Contains(err.Error(), "the fan-out table refuses run fanout-table-scan-kill: its trace does not read") {
			t.Errorf("with the kill run's trace cut short the command answers %v, want its run refused for a trace that does not read", err)
		}
		if err := os.Remove(trace); err != nil {
			t.Fatal(err)
		}
		if err := runJudgeCommand(t.Context(), args, io.Discard); err == nil || !strings.Contains(err.Error(), "the fan-out table refuses run fanout-table-scan-kill: its trace does not open") ||
			!strings.Contains(err.Error(), trace) {
			t.Errorf("with the kill run's trace gone the command answers %v, want its run refused naming %s", err, trace)
		}
	})
	t.Run("each short Job's own record: its one-times phase alone, and the full-store phase apart", func(t *testing.T) {
		t.Parallel()
		for _, short := range fanoutShortJobs {
			run := fanoutShortRun(t, short.job)
			table, err := fanoutTableOfRuns(t, run)
			if err != nil || len(table.Rows) != 1 {
				t.Fatalf("the table of %s is %s (%v), want one row", short.job, workloadRaw(table), err)
			}
			row := table.Rows[0]
			// A short Job's file runs no ten-times phase, so no ten-times criterion has a value.
			if row.Arm != short.arm || row.Partitions != 2 || row.Seed != 20903 || len(row.Phases) != 1 || row.Phases[0].Name != "one-times" {
				t.Fatalf("the row of %s is %s, want the %s arm at 2 partitions and seed 20903 with its one-times phase alone", short.job, workloadRaw(row), short.arm)
			}
			for _, arm := range table.Arms {
				for _, pooled := range []FanoutPooledReading{arm.TakeoverRoundTrip, arm.MailboxFenceDelete} {
					if pooled.Count != 0 || pooled.MS != nil || !pooled.Short {
						t.Errorf("%s's %s arm pools %s, want no ten-times reading", short.job, arm.Arm, workloadRaw(arm))
					}
				}
			}
			one := row.Phases[0]
			var counts StorageToReceiptSummary
			if err := json.Unmarshal(workloadRaw(fanoutPhaseOf(t, run.record, "one-times")["counts"]), &counts); err != nil || !bytes.Equal(workloadRaw(one.Counts), workloadRaw(counts)) {
				t.Errorf("%s's one-times counts read %s, want the phase's own %s (%v)", short.job, workloadRaw(one.Counts), workloadRaw(counts), err)
			}
			if one.DecisionTrace == nil || one.DecisionTrace.Observed != "off" {
				t.Errorf("%s's one-times decision trace reads %s, want observed off", short.job, workloadRaw(one.DecisionTrace))
			}
			full, fill := row.FullStore, fanoutFillOf(run.record)
			if err := json.Unmarshal(workloadRaw(fanoutPhaseOf(t, run.record, "full-store")["counts"]), &counts); err != nil || full == nil || !bytes.Equal(workloadRaw(full.Counts), workloadRaw(counts)) {
				t.Fatalf("%s's full-store row is %s, want the phase's own counts %s (%v)", short.job, workloadRaw(full), workloadRaw(counts), err)
			}
			for _, field := range []struct {
				name      string
				got, want any
			}{
				{"drain_finished", full.DrainFinished, fill["drain_finished"]},
				{"sources_above_checkpoints", full.SourcesAboveCheckpoints, fill["sources_above_checkpoints"]},
				{"window_max_above_checkpoint", full.WindowMaxAboveCheckpoint, fill["window_max_above_checkpoint"]},
				{"backlog_at_drain", full.BacklogAtDrain, fill["backlog_at_drain"]},
				{"m", full.M, fill["m"]},
				{"batch", full.Batch, fill["batch"]},
			} {
				if !bytes.Equal(workloadRaw(field.got), workloadRaw(field.want)) {
					t.Errorf("%s's full-store %s reads %s, want the fill_mailboxes record's %s", short.job, field.name, workloadRaw(field.got), workloadRaw(field.want))
				}
			}

			// The full-store step's measures, far above the one-times phase's, reach no phase's row.
			raised := fanoutShortRun(t, short.job)
			for _, p := range raised.record["processes"].([]any) {
				if rc, ok := p.(jobj)["replica_container"].(jobj); ok {
					for _, w := range rc["windows"].([]any) {
						if w.(jobj)["phase"] == "full-store" {
							w.(jobj)["peak_memory_bytes"] = 1 << 40
						}
					}
				}
			}
			for _, s := range raised.record["steps"].([]any) {
				if s.(jobj)["phase"] == "full-store" {
					for _, srv := range s.(jobj)["servers"].([]any) {
						srv.(jobj)["memory_current_bytes"] = 1 << 40
					}
				}
			}
			if got := fanoutShortRowOf(t, raised); !bytes.Equal(workloadRaw(got.Phases), workloadRaw(row.Phases)) {
				t.Errorf("with %s's full-store step's measures raised the phases read %s, want %s", short.job, workloadRaw(got.Phases), workloadRaw(row.Phases))
			}

			// A source lost below a committed checkpoint inside the phase still counts against
			// correctness, and the one-times phase keeps its own counts.
			lost := fanoutShortRun(t, short.job)
			fanoutPhaseOf(t, lost.record, "full-store")["counts"].(jobj)["lost"] = 1
			if got := fanoutShortRowOf(t, lost); got.FullStore.Counts.Lost != 1 || !bytes.Equal(workloadRaw(got.Phases), workloadRaw(row.Phases)) {
				t.Errorf("with one source of %s lost inside the phase the row reads %s, want 1 lost there and the one-times phase unchanged", short.job, workloadRaw(got))
			}

			// A drain its bound cut, with sources still above the checkpoints, is no loss: the
			// deliveries they hold are owed.
			cut := fanoutShortRun(t, short.job)
			cutFill := fanoutFillOf(cut.record)
			cutFill["drain_finished"], cutFill["sources_above_checkpoints"] = false, 3
			cutFill["drain"].(jobj)["finished"] = false
			fanoutPhaseOf(t, cut.record, "full-store")["counts"].(jobj)["owed"] = 3
			got := fanoutShortRowOf(t, cut).FullStore
			if got.DrainFinished || got.SourcesAboveCheckpoints != 3 || got.Counts.Lost != 0 || got.Counts.Owed == nil || *got.Counts.Owed != 3 {
				t.Errorf("with %s's drain cut by its bound the full-store row reads %s, want drain_finished false, 3 sources above, 3 owed and none lost", short.job, workloadRaw(got))
			}
		}
	})
}

// fanoutReadFile is the bytes of file.
func fanoutReadFile(t *testing.T, file string) []byte {
	t.Helper()
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// fanoutGunzip is what the gzip file file holds.
func fanoutGunzip(t *testing.T, file string) []byte {
	t.Helper()
	zipped, err := gzip.NewReader(bytes.NewReader(fanoutReadFile(t, file)))
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	data, err := io.ReadAll(zipped)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return data
}

// fanoutShortJobs are the short Jobs whose records testdata/fanout-table/ holds, one for each arm,
// each in a folder named for its Job: its results.json gzipped, as results.json.gz, and its trace
// in artifacts/ beside it, as the run stored it.
var fanoutShortJobs = []struct{ arm, job string }{
	{NativeLayoutScan, "envoy-harness-short-p2-s20903-261223-113812-0458-66c4j"},
	{NativeLayoutRouter, "envoy-harness-short-p2-s20903-261223-113815-0277-lp67l"},
}

// fanoutShortRun is job's stored record, as an editable JSON object, with its stored trace.
func fanoutShortRun(t *testing.T, job string) fanoutTestRun {
	t.Helper()
	dir := filepath.Join("testdata", "fanout-table", job)
	var m jobj
	if err := json.Unmarshal(fanoutGunzip(t, filepath.Join(dir, "results.json.gz")), &m); err != nil {
		t.Fatal(err)
	}
	artifact, _ := m["cluster"].(jobj)["fanout_requests"].(jobj)["artifact"].(string)
	return fanoutTestRun{m, fanoutTraceLines(t, fanoutGunzip(t, filepath.Join(dir, "artifacts", artifact)))}
}

// fanoutShortRowOf is the one row of the table of run.
func fanoutShortRowOf(t *testing.T, run fanoutTestRun) FanoutTableRow {
	t.Helper()
	table, err := fanoutTableOfRuns(t, run)
	if err != nil || len(table.Rows) != 1 || table.Rows[0].FullStore == nil {
		t.Fatalf("the table is %s (%v), want one row with its full-store phase", workloadRaw(table), err)
	}
	return table.Rows[0]
}

// The table refuses a deciding record whose decision trace a replica's own lines show on, or not
// off, in a measured one-times or ten-times window, with that reason, so that a record refused
// for another reason does not stand in for it; the trace on from the full-store phase's start, as
// the made records hold it, is read.
func TestTheFanoutTableRefusesADecidingRecordWhoseTraceWasOnInAMeasuredWindow(t *testing.T) {
	t.Parallel()
	if _, err := fanoutTableOf(t, fanoutMade(t, NativeLayoutScan)); err != nil {
		t.Fatalf("the made record, its trace on in the full-store phase alone, is refused: %v", err)
	}
	for _, row := range []struct {
		phase, intended, observed string
	}{
		{"ten-times", "off", "on"},
		{"one-times", "on", "on"},
		{"one-times", "off", "unknown"},
	} {
		m := fanoutMade(t, NativeLayoutScan)
		fanoutPhaseOf(t, m, row.phase)["decision_trace"] = jobj{"intended": row.intended, "observed": row.observed}
		fanoutRefused(t, "its decision trace was observed "+row.observed+" in the measured phase "+row.phase, m)
	}
}

// fanoutSeedRun is made run, its record and trace, as the run of the same file at seed: its run
// id and seed are that seed's.
func fanoutSeedRun(t *testing.T, run string, seed int) fanoutTestRun {
	t.Helper()
	r := fanoutMadeRun(t, run)
	r.record["run_id"] = fmt.Sprintf("%v-s%d", r.record["run_id"], seed)
	r.record["run"].(jobj)["effective"].(jobj)["seed"] = seed
	return r
}

// fanoutPooledTable is the table of runs, which it must read.
func fanoutPooledTable(t *testing.T, runs ...fanoutTestRun) FanoutTable {
	t.Helper()
	table, err := fanoutTableOfRuns(t, runs...)
	if err != nil {
		t.Fatal(err)
	}
	return table
}

// fanoutArmOf is arm's pooled readings in table.
func fanoutArmOf(t *testing.T, table FanoutTable, arm string) FanoutTableArm {
	t.Helper()
	i := slices.IndexFunc(table.Arms, func(a FanoutTableArm) bool { return a.Arm == arm })
	if i < 0 {
		t.Fatalf("the table's arms are %s, with no %s", workloadRaw(table.Arms), arm)
	}
	return table.Arms[i]
}

// fanoutKillOf is the record's one kill_delivering_replica event.
func fanoutKillOf(m jobj) jobj {
	return m["events"].(jobj)["kill_delivering_replica"].([]any)[0].(jobj)
}

// Each arm's readings pool every run of the arm, each partition count and seed: the p99 of a
// takeover request's round trip, over each survivor's requests answered from each kill at ten times
// on, and the p99.9 of the answers to fan-out's mailbox-fence deletes that each run's trace holds
// inside its phases at ten times, each by nearest rank. A phase at scale "10" that climbs a margin
// ladder raises a partition past ten times, so neither pool takes it. Below 1,000 times a reading
// is short: its count stands and its value is null, never one that could pass.
func TestTheFanoutTablePoolsEachArmsTakeoverRequestsAndMailboxFenceDeletesAtTenTimes(t *testing.T) {
	t.Parallel()
	kill := NativeLayoutScan + fanoutMadeKillSuffix
	pooled := func(count int, ms float64) FanoutPooledReading { return FanoutPooledReading{Count: count, MS: &ms} }
	short := func(count int) FanoutPooledReading { return FanoutPooledReading{Count: count, Short: true} }
	t.Run("the p99 of the takeover requests of each kill at ten times", func(t *testing.T) {
		t.Parallel()
		// Each scanning arm's kill, at three seeds, keeps 350 survivor's requests answered from the
		// kill on, after 1 to 350 milliseconds, beside 4 read before the kill and answered after 2
		// seconds and 6 no answer came for; each run's trace holds slower requests that are no
		// takeover's. So the 1,050 times hold each of 1 to 350 thrice, and the p99, at rank
		// ⌈0.99 × 1,050⌉ = 1,040, is 347. The load run has no kill, and the read-once arm's one kill
		// pools apart.
		table := fanoutPooledTable(t, fanoutSeedRun(t, kill, 20903), fanoutSeedRun(t, kill, 20904), fanoutSeedRun(t, kill, 20905),
			fanoutMadeRun(t, NativeLayoutScan), fanoutMadeRun(t, NativeLayoutRouter+fanoutMadeKillSuffix))
		if len(table.Arms) != 2 || table.Arms[0].Arm != NativeLayoutScan || table.Arms[1].Arm != NativeLayoutRouter {
			t.Errorf("the arms are %s, want scan and then router, in the order of each one's first run", workloadRaw(table.Arms))
		}
		for _, want := range []struct {
			arm     string
			reading FanoutPooledReading
		}{{NativeLayoutScan, pooled(1050, 347)}, {NativeLayoutRouter, short(350)}} {
			if got := fanoutArmOf(t, table, want.arm).TakeoverRoundTrip; !bytes.Equal(workloadRaw(got), workloadRaw(want.reading)) {
				t.Errorf("the %s arm's takeover round trip is %s, want %s", want.arm, workloadRaw(got), workloadRaw(want.reading))
			}
		}
		// A kill in a phase at one times is no ten-times takeover.
		once := fanoutSeedRun(t, kill, 20905)
		fanoutPhaseOf(t, once.record, fanoutKillScanPhase)["profile"].(jobj)["scale"] = "1"
		table = fanoutPooledTable(t, fanoutSeedRun(t, kill, 20903), fanoutSeedRun(t, kill, 20904), once)
		if got, want := fanoutArmOf(t, table, NativeLayoutScan).TakeoverRoundTrip, short(700); !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
			t.Errorf("with one kill at one times the takeover round trip is %s, want the other two kills' %s", workloadRaw(got), workloadRaw(want))
		}
	})
	t.Run("the p99.9 of the mailbox-fence delete answers at ten times", func(t *testing.T) {
		t.Parallel()
		// Two seeds' load runs each answer 350 deletes in their ten-times phase, after 1 to 350
		// milliseconds, and their kill runs 350 more, after 351 to 700: 1,400 answers. One of the
		// first load run's, read at 12:25:01, came after 9 seconds, which the p99.9, at rank
		// ⌈0.999 × 1,400⌉ = 1,399, leaves above it: it is 700. The slower deletes each trace holds
		// before a ten-times phase's start, in a phase at one times and in the full-store phase,
		// and those no answer came for, are no answers at ten times.
		load := fanoutSeedRun(t, NativeLayoutScan, 20903)
		i := slices.IndexFunc(load.trace, func(q TracedRequest) bool {
			return q.Subject == fanoutMailboxFenceDelete && q.ReadAt.Equal(fanoutAt(25, 1))
		})
		if i < 0 {
			t.Fatal("the load run's trace holds no delete read at 12:25:01")
		}
		load.trace[i].ReplyAt = new(load.trace[i].ReadAt.Add(9 * time.Second))
		table := fanoutPooledTable(t, load, fanoutSeedRun(t, NativeLayoutScan, 20904), fanoutSeedRun(t, kill, 20903), fanoutSeedRun(t, kill, 20904))
		if got, want := fanoutArmOf(t, table, NativeLayoutScan).MailboxFenceDelete, pooled(1400, 700); !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
			t.Errorf("the scanning arm's mailbox-fence delete answers are %s, want %s", workloadRaw(got), workloadRaw(want))
		}
	})
	t.Run("a phase that climbs a margin ladder is in neither pool", func(t *testing.T) {
		t.Parallel()
		// The arm's margin run answers 350 deletes in its margin phase at scale "10", each slowed
		// here to 9 seconds; beside two seeds' load and kill runs, whose 1,400 answers read a
		// p99.9 of 700, they leave the count and the value as they are.
		margin := fanoutMadeRun(t, NativeLayoutScan+fanoutMadeMarginSuffix)
		slowed := 0
		for i, q := range margin.trace {
			if q.Subject == fanoutMailboxFenceDelete && q.ReplyAt != nil {
				margin.trace[i].ReplyAt = new(q.ReadAt.Add(9 * time.Second))
				slowed++
			}
		}
		if slowed < 350 {
			t.Fatalf("the margin run's trace holds %d answered deletes, want its margin phase's 350 among them", slowed)
		}
		table := fanoutPooledTable(t, fanoutSeedRun(t, NativeLayoutScan, 20903), fanoutSeedRun(t, NativeLayoutScan, 20904),
			fanoutSeedRun(t, kill, 20903), fanoutSeedRun(t, kill, 20904), margin)
		if got, want := fanoutArmOf(t, table, NativeLayoutScan).MailboxFenceDelete, pooled(1400, 700); !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
			t.Errorf("beside the margin run the scanning arm's mailbox-fence delete answers are %s, want %s", workloadRaw(got), workloadRaw(want))
		}
		// A kill in a phase that climbs a ladder is no ten-times takeover: the other two kills'
		// 700 requests are short.
		climbing := fanoutSeedRun(t, kill, 20905)
		phase := fanoutPhaseOf(t, climbing.record, fanoutKillScanPhase)
		phase["events"] = append(phase["events"].([]any), raisePartition)
		table = fanoutPooledTable(t, fanoutSeedRun(t, kill, 20903), fanoutSeedRun(t, kill, 20904), climbing)
		if got, want := fanoutArmOf(t, table, NativeLayoutScan).TakeoverRoundTrip, short(700); !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
			t.Errorf("with one kill in a phase that climbs a ladder the takeover round trip is %s, want the other two kills' %s", workloadRaw(got), workloadRaw(want))
		}
	})
	t.Run("a pooled count below 1,000 is short and has no value", func(t *testing.T) {
		t.Parallel()
		table := fanoutPooledTable(t, fanoutMadeRun(t, NativeLayoutScan))
		if got, want := fanoutArmOf(t, table, NativeLayoutScan), (FanoutTableArm{Arm: NativeLayoutScan, TakeoverRoundTrip: short(0), MailboxFenceDelete: short(350)}); !bytes.Equal(workloadRaw(got), workloadRaw(want)) {
			t.Errorf("the load run's arm alone reads %s, want %s", workloadRaw(got), workloadRaw(want))
		}
		// Three kills whose survivors answered 1,000 requests from the kill on, the last 50 of one
		// dropped, hold each of 1 to 300 thrice and 301 to 350 twice: the p99, at rank 990, is 345.
		// One fewer is short.
		for _, row := range []struct {
			drop int
			want FanoutPooledReading
		}{{50, pooled(1000, 345)}, {51, short(999)}} {
			cut := fanoutSeedRun(t, kill, 20905)
			survivor := fanoutKillOf(cut.record)["takeover_requests"].([]any)[0].(jobj)
			requests, kept := survivor["requests"].([]any), []any{}
			for i, dropped := len(requests)-1, 0; i >= 0; i-- {
				if requests[i].(jobj)["reply_at"] != nil && dropped < row.drop {
					dropped++
					continue
				}
				kept = append(kept, requests[i])
			}
			slices.Reverse(kept)
			survivor["requests"] = kept
			table := fanoutPooledTable(t, fanoutSeedRun(t, kill, 20903), fanoutSeedRun(t, kill, 20904), cut)
			if got := fanoutArmOf(t, table, NativeLayoutScan).TakeoverRoundTrip; !bytes.Equal(workloadRaw(got), workloadRaw(row.want)) {
				t.Errorf("with %d answered requests dropped the takeover round trip is %s, want %s", row.drop, workloadRaw(got), workloadRaw(row.want))
			}
		}
	})
}

// fanoutKillsOf is the kills of the table's one row, of runs.
func fanoutKillsOf(t *testing.T, runs ...fanoutTestRun) []FanoutTableKill {
	t.Helper()
	table := fanoutPooledTable(t, runs...)
	if len(table.Rows) != 1 {
		t.Fatalf("the table's rows are %s, want one", workloadRaw(table.Rows))
	}
	return table.Rows[0].Kills
}

// For each kill and each partition it affected, the table gives the state read of each slot whose
// liveness key the partition's takeover waits for: from the first request after the kill whose
// subjects filter or first multi_last subject names a key of that slot in envoy_fanout to the last
// answer, and its share of the partition's takeover. A state-read request whose key names no one
// partition, by the key forms of envoy_fanout, is reported and given to none.
func TestTheFanoutTableGivesEachPartitionsStateReadShareOfItsTakeover(t *testing.T) {
	t.Parallel()
	at := func(ms int) *time.Time { return new(fanoutAt(14, 0).Add(time.Duration(ms) * time.Millisecond)) }
	read := func(slot string, requests, from, to int, takeover float64) FanoutTableStateRead {
		ms := float64(to - from)
		return FanoutTableStateRead{Slot: slot, Requests: requests, StartedAt: at(from), EndedAt: at(to), MS: &ms, Share: new(ms / takeover)}
	}
	// Each made kill comes at 12:14:00. The survivor's state read of partition 1 is its three
	// subjects filters and two multi_last chunks, the n-th of its requests from the kill read
	// 50 + 30n milliseconds after it and answered n + 1 milliseconds later: the 300th to the
	// 304th, from 9,050 to 9,475 milliseconds. The router's is its routing filter and its chunk,
	// the 280th and 281st, from 8,450 to 8,762.
	one := read("1", 5, 9050, 9475, 14000)
	t.Run("each partition's state reads from its own slots' keys", func(t *testing.T) {
		t.Parallel()
		for _, row := range []struct {
			run  string
			want []FanoutTableTakeover
		}{
			// The scanning arm's kill takes partition 1's owner, whose takeover waits for its own key.
			{NativeLayoutScan + fanoutMadeKillSuffix, []FanoutTableTakeover{{Partition: 1, WaitsFor: []string{"1"}, TakeoverMS: new(14000.0),
				StateReads: []FanoutTableStateRead{one}}}},
			// The read-once arm's kill takes the router's replica, which owns partition 1: partition
			// 0's takeover waits for the router's key alone, partition 1's for both.
			{NativeLayoutRouter + fanoutMadeKillSuffix, []FanoutTableTakeover{
				{Partition: 0, WaitsFor: []string{"router"}, TakeoverMS: new(12000.0), StateReads: []FanoutTableStateRead{read("router", 2, 8450, 8762, 12000)}},
				{Partition: 1, WaitsFor: []string{"1", "router"}, TakeoverMS: new(14000.0), StateReads: []FanoutTableStateRead{one, read("router", 2, 8450, 8762, 14000)}},
			}},
		} {
			kills := fanoutKillsOf(t, fanoutMadeRun(t, row.run))
			if len(kills) != 1 || kills[0].KilledAt == nil || !kills[0].KilledAt.Equal(fanoutAt(14, 0)) || len(kills[0].StateReadsOfNoOnePartition) != 0 ||
				!bytes.Equal(workloadRaw(kills[0].Partitions), workloadRaw(row.want)) {
				t.Errorf("%s's kills are %s, want one at 12:14:00 whose partitions are %s", row.run, workloadRaw(kills), workloadRaw(row.want))
			}
		}
	})
	t.Run("a state read whose key names no one partition is reported and given to none", func(t *testing.T) {
		t.Parallel()
		run := fanoutMadeRun(t, NativeLayoutScan+fanoutMadeKillSuffix)
		survivor := fanoutKillOf(run.record)["takeover_requests"].([]any)[0].(jobj)
		// Each falls inside partition 1's read and is answered long after it: a filter that leaves
		// the partition open, a chunk of the readiness key, which names no slot, and a filter of
		// the owner keys of every partition and the router.
		info, get := "$JS.API.STREAM.INFO.KV_"+topology.FanoutStateBucket, "$JS.API.DIRECT.GET.KV_"+topology.FanoutStateBucket
		state := "$KV." + topology.FanoutStateBucket + "."
		replica := survivor["replica"].(string)
		stray := []TracedRequest{
			{Replica: replica, ProxyRequest: ProxyRequest{Server: "nats-0", Subject: info, SubjectsFilter: state + "context.*.>", ReadAt: *at(9100), ReplyAt: at(12000)}},
			{Replica: replica, ProxyRequest: ProxyRequest{Server: "nats-1", Subject: get, MultiLast: state + "readiness", ReadAt: *at(9200), ReplyAt: at(12500)}},
			{Replica: replica, ProxyRequest: ProxyRequest{Server: "nats-2", Subject: info, SubjectsFilter: state + "owner.*", ReadAt: *at(9300), ReplyAt: at(13000)}},
		}
		for _, q := range stray {
			var m jobj
			if err := json.Unmarshal(workloadRaw(q.ProxyRequest), &m); err != nil {
				t.Fatal(err)
			}
			survivor["requests"] = append(survivor["requests"].([]any), m)
		}
		kills := fanoutKillsOf(t, run)
		want := []FanoutTableTakeover{{Partition: 1, WaitsFor: []string{"1"}, TakeoverMS: new(14000.0), StateReads: []FanoutTableStateRead{one}}}
		if len(kills) != 1 || !bytes.Equal(workloadRaw(kills[0].StateReadsOfNoOnePartition), workloadRaw(stray)) || !bytes.Equal(workloadRaw(kills[0].Partitions), workloadRaw(want)) {
			t.Errorf("the kills are %s, want the requests %s reported apart and partition 1's read %s", workloadRaw(kills), workloadRaw(stray), workloadRaw(want))
		}
	})
}

// fanoutMarginOf is the made record's margin, its ladder's record.
func fanoutMarginOf(m jobj) jobj { return m["margin"].(jobj) }

// fanoutMarginRowOf is the margin the table reads of the record m, which it must read.
func fanoutMarginRowOf(t *testing.T, m jobj) *FanoutTableMargin {
	t.Helper()
	row := fanoutRowOf(t, m)
	if row.Margin == nil {
		t.Fatalf("the row of %v reads no margin rows: %s", m["run_id"], workloadRaw(row))
	}
	return row.Margin
}

// fanoutRecordedRungs is each rung of the record m's margin as its ladder wrote it.
func fanoutRecordedRungs(t *testing.T, m jobj) []MarginRung {
	t.Helper()
	var rungs []MarginRung
	if err := json.Unmarshal(workloadRaw(fanoutMarginOf(m)["rungs"]), &rungs); err != nil {
		t.Fatal(err)
	}
	return rungs
}

// Each arm's made margin run is its deciding margin file at 2 partitions and seed 20903, whose one
// phase climbs the harness's own ladder over made reads of the publication log and the mailboxes:
// rung 0's window offers partition 0 15 copies a second and partition 1 25, each storing 98% of
// them, so o is 20 copies a second and, at rung 0's mean stored copy of 1,812.5 bytes, 36,250
// bytes a second; rungs 1 to 3 keep up, rung 2's window storing rung 1's backlog beside its own
// copies, and rung 4 stores under 90% of what it offered, ending the ladder behind; after its
// drain its correctness holds no lost, owed or twice-delivered delivery. The table writes each
// rung's raw values with partition 0's sustained copies and bytes a second, what it stored in the
// window and never more than it was offered there; once for the run, o beside rung 0's offered
// and stored copies a second over every partition, each divided by the count, read by the 90%
// rule; the ladder's stop; and the step and the run's seed at the head of its margin rows. It
// refuses a margin record with no rung 0, and names why a ladder measures no margin where it can
// see so without a mark: a rung 0 behind, or correctness after the final drain above zero or not
// read. It applies no mark and reads no margin value.
func TestTheFanoutTableReadsEachMarginRung(t *testing.T) {
	t.Parallel()
	t.Run("each arm's made margin run is its ladder's record", func(t *testing.T) {
		t.Parallel()
		type rate struct{ offered, stored float64 }
		want := []rate{{15, 14.7}, {25, 24}, {31.25, 31.5}, {39, 37.5}, {48.8, 39}}
		for _, arm := range []string{NativeLayoutScan, NativeLayoutRouter} {
			m := fanoutMade(t, arm+fanoutMadeMarginSuffix)
			if _, err := fanoutTableOf(t, m); err != nil {
				t.Errorf("the table refuses %s's made margin run: %v", arm, err)
			}
			if file, want := m["run"].(jobj)["file"], "runs/native/"+arm+"/margin-p2-s20903.yaml"; file != want {
				t.Errorf("%s's made margin run is of %v, want %s", arm, file, want)
			}
			fanoutPhaseOf(t, m, "margin")
			var margin MarginRecord
			if err := json.Unmarshal(workloadRaw(fanoutMarginOf(m)), &margin); err != nil {
				t.Fatal(err)
			}
			var got []rate
			for _, r := range margin.Rungs {
				got = append(got, rate{r.OfferedCopiesPerS, r.StoredCopiesPerS})
			}
			if margin.Phase != "margin" || margin.OCopiesPerS == nil || *margin.OCopiesPerS != 20 || margin.OBytesPerS == nil || *margin.OBytesPerS != 36250 ||
				!slices.Equal(got, want) || margin.Stop == nil || *margin.Stop != marginStopBehind || !margin.DrainFinished ||
				margin.Correctness == nil || *margin.Correctness != (MarginCorrectness{}) {
				t.Errorf("%s's made margin is %s, want o of 20 copies and 36,250 bytes a second, partition 0's offered and stored copies a second %v, a stop behind, a finished drain and no failed delivery",
					arm, workloadRaw(fanoutMarginOf(m)), want)
			}
		}
	})
	margin := NativeLayoutScan + fanoutMadeMarginSuffix
	t.Run("each rung's raw values and partition 0's sustained rates", func(t *testing.T) {
		t.Parallel()
		if row := fanoutRowOf(t, fanoutMade(t, NativeLayoutScan)); row.Margin != nil {
			t.Errorf("the load run's row reads margin rows %s, want none: it climbed no ladder", workloadRaw(row.Margin))
		}
		// Each rung that stores no more than its window offered sustains what it stored.
		sustained := map[int][2]float64{0: {14.7, 22050}, 1: {24, 36000}, 3: {37.5, 56250}, 4: {39, 58500}}
		for _, arm := range []string{NativeLayoutScan, NativeLayoutRouter} {
			m := fanoutMade(t, arm+fanoutMadeMarginSuffix)
			got, recorded := fanoutMarginRowOf(t, m), fanoutRecordedRungs(t, m)
			if len(got.Rungs) != len(recorded) {
				t.Fatalf("%s's margin rows hold %d rungs, want the ladder's %d", arm, len(got.Rungs), len(recorded))
			}
			for i, r := range got.Rungs {
				if !bytes.Equal(workloadRaw(r.MarginRung), workloadRaw(recorded[i])) {
					t.Errorf("%s's rung %d reads %s, want the ladder's raw values %s", arm, i, workloadRaw(r.MarginRung), workloadRaw(recorded[i]))
				}
				if want, ok := sustained[i]; ok && (r.SustainedCopiesPerS != want[0] || r.SustainedBytesPerS != want[1]) {
					t.Errorf("%s's rung %d sustains %g copies and %g bytes a second, want what partition 0 stored, %g and %g", arm, i, r.SustainedCopiesPerS, r.SustainedBytesPerS, want[0], want[1])
				}
			}
			for _, key := range []string{`"pass":`, `"passed":`, `"passes":`, `"verdict":`, `"verdicts":`, `"mark":`, `"marks":`, `"selected":`, `"margin_copies_per_s":`} {
				if bytes.Contains(workloadRaw(got), []byte(key)) {
					t.Errorf("%s's margin rows %s hold %s: the table applies no mark and reads no margin value", arm, workloadRaw(got), key)
				}
			}
		}
	})
	t.Run("each rung's sender latency and fan-out's streams as the ladder read them", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, margin)
		got, recorded := fanoutMarginRowOf(t, m), fanoutRecordedRungs(t, m)
		for i, r := range got.Rungs {
			if r.Publish == nil || len(r.FanoutStreams) != len(fanoutStreams) || !bytes.Equal(workloadRaw(r.Publish), workloadRaw(recorded[i].Publish)) ||
				!bytes.Equal(workloadRaw(r.FanoutStreams), workloadRaw(recorded[i].FanoutStreams)) {
				t.Errorf("rung %d reads sender latency %s and streams %s, want the ladder's %s and %s, a read of each stream fan-out writes",
					i, workloadRaw(r.Publish), workloadRaw(r.FanoutStreams), workloadRaw(recorded[i].Publish), workloadRaw(recorded[i].FanoutStreams))
			}
		}
		// Rung 2's window answers its 1,125 sources' publishes, and as it ends at 12:16:00
		// ENVOY_MAILBOXES holds the 17,244 copies rungs 0 to 2 stored beside the 90,000 before them.
		r := got.Rungs[2]
		publish := AnswerSummary{LatencySummary: LatencySummary{Count: 1125, P50MS: new(6.0), P99MS: new(28.0), MaxMS: new(76.0)}, ByStatus: map[string]int{answerPubAck: 1125}}
		mailboxes := FanoutStreamRead{Bytes: new(uint64(107244 * 1800)), Messages: new(uint64(107244)), MaxBytes: new(int64(1e9)), ReadAt: fanoutAt(16, 0)}
		if !bytes.Equal(workloadRaw(r.Publish), workloadRaw(publish)) || !bytes.Equal(workloadRaw(r.FanoutStreams[native.MailboxStream]), workloadRaw(mailboxes)) {
			t.Errorf("rung 2 reads sender latency %s and ENVOY_MAILBOXES %s, want %s and %s",
				workloadRaw(r.Publish), workloadRaw(r.FanoutStreams[native.MailboxStream]), workloadRaw(publish), workloadRaw(mailboxes))
		}
	})
	t.Run("each rung's hot recipient as recorded, an unmeasured one null", func(t *testing.T) {
		t.Parallel()
		m := fanoutMade(t, margin)
		got, recorded := fanoutMarginRowOf(t, m), fanoutRecordedRungs(t, m)
		for i, r := range got.Rungs {
			if r.HotRecipient == nil || !bytes.Equal(workloadRaw(r.HotRecipient), workloadRaw(recorded[i].HotRecipient)) {
				t.Errorf("rung %d's hot recipient is %s, want the ladder's %s", i, workloadRaw(r.HotRecipient), workloadRaw(recorded[i].HotRecipient))
			}
		}
		// Rung 2's window offers partition 0's one session 31.25 copies a second, more than
		// partition 1's 25: it is the hot recipient.
		zero := ""
		for n := 0; zero == ""; n++ {
			if sid := scheduleSessionID(n); native.FanoutPartition(sid, 2) == 0 {
				zero = sid
			}
		}
		want := &HotRecipient{SessionID: zero, OfferedCopiesPerS: 31.25, CopyLag: LatencySummary{Count: 3750, P50MS: new(110.0), P99MS: new(950.0), MaxMS: new(2900.0)},
			ReceiptLatency: LatencySummary{Count: 3750, P50MS: new(35.0), P99MS: new(1100.0), MaxMS: new(2500.0)}}
		if !bytes.Equal(workloadRaw(got.Rungs[2].HotRecipient), workloadRaw(want)) {
			t.Errorf("rung 2's hot recipient is %s, want %s", workloadRaw(got.Rungs[2].HotRecipient), workloadRaw(want))
		}
		// A rung whose window the ladder measured no hot recipient in is written null, never 0.
		delete(fanoutMarginOf(m)["rungs"].([]any)[3].(jobj), "hot_recipient")
		if r := fanoutMarginRowOf(t, m).Rungs[3]; r.HotRecipient != nil || !bytes.Contains(workloadRaw(r), []byte(`"hot_recipient":null`)) {
			t.Errorf("with none recorded rung 3 reads %s, want its hot recipient null", workloadRaw(r))
		}
	})
	t.Run("a window that stores an earlier rung's backlog sustains only what it offered", func(t *testing.T) {
		t.Parallel()
		// Rung 2's window stores 31.5 copies a second, rung 1's backlog among them, of the 31.25 it
		// offered, and 59,850 stored bytes a second, above its 56,640.625 offered bytes.
		r := fanoutMarginRowOf(t, fanoutMade(t, margin)).Rungs[2]
		if r.StoredCopiesPerS != 31.5 || r.StoredBytesPerS != 59850 || r.SustainedCopiesPerS != 31.25 || r.SustainedBytesPerS != 56640.625 {
			t.Errorf("rung 2 stored %g copies and %g bytes a second and sustains %g and %g, want 31.5 and 59,850 stored and its offered 31.25 and 56,640.625 sustained",
				r.StoredCopiesPerS, r.StoredBytesPerS, r.SustainedCopiesPerS, r.SustainedBytesPerS)
		}
	})
	t.Run("o beside rung 0's offered and stored copies over the count", func(t *testing.T) {
		t.Parallel()
		got := fanoutMarginRowOf(t, fanoutMade(t, margin))
		if got.Partitions != 2 || got.OCopiesPerS == nil || *got.OCopiesPerS != 20 || got.OBytesPerS == nil || *got.OBytesPerS != 36250 ||
			got.Rung0OfferedCopiesPerS != 20 || got.Rung0StoredCopiesPerS != 19.6 {
			t.Errorf("the margin reads o %v copies and %v bytes a second beside rung 0's %g offered and %g stored over the count of %d, want o of 20 and 36,250, rung 0's 40 offered and 39.2 stored over the count of 2: 20 and 19.6",
				workloadRaw(got.OCopiesPerS), workloadRaw(got.OBytesPerS), got.Rung0OfferedCopiesPerS, got.Rung0StoredCopiesPerS, got.Partitions)
		}
	})
	t.Run("the stop, and the step and the seed at the head of the margin rows", func(t *testing.T) {
		t.Parallel()
		got := fanoutMarginRowOf(t, fanoutMade(t, margin))
		if head := `{"step":1.25,"seed":20903,`; !bytes.HasPrefix(workloadRaw(got), []byte(head)) || got.Stop == nil || *got.Stop != marginStopBehind {
			t.Errorf("the margin rows are %s, want them headed %s and stopped behind", workloadRaw(got), head)
		}
	})
	t.Run("a margin record with no rung 0 is refused", func(t *testing.T) {
		t.Parallel()
		for _, keep := range []int{1, 5} {
			m := fanoutMade(t, margin)
			fanoutMarginOf(m)["rungs"] = fanoutMarginOf(m)["rungs"].([]any)[keep:]
			fanoutRefused(t, "its margin record holds no rung 0", m)
		}
	})
	t.Run("rung 0 by the 90% rule over the count", func(t *testing.T) {
		t.Parallel()
		// Rung 0 stored 98% of the copies its window offered every partition: in flight at the
		// window's edge, it keeps up. Where every partition stored 34 copies a second of the 40,
		// 85%, it is behind, though partition 0 alone stored 98% of its own.
		for _, row := range []struct {
			stored float64
			behind bool
		}{{39.2, false}, {34, true}} {
			m := fanoutMade(t, margin)
			fanoutMarginOf(m)["rungs"].([]any)[0].(jobj)["all_stored_copies_per_s"] = row.stored
			got := fanoutMarginRowOf(t, m)
			if got.Rung0StoredCopiesPerS != row.stored/2 || got.Rung0Behind != row.behind ||
				len(got.NoMargin) != map[bool]int{false: 0, true: 1}[row.behind] || row.behind && !strings.Contains(got.NoMargin[0], "rung 0 is behind") {
				t.Errorf("with rung 0 storing %g copies a second of 40 over every partition the margin reads rung 0 %g over the count, behind %t, no margin %q; want %g, behind %t",
					row.stored, got.Rung0StoredCopiesPerS, got.Rung0Behind, got.NoMargin, row.stored/2, row.behind)
			}
		}
	})
	t.Run("a ladder whose counts after the final drain hold one lost delivery reads no margin, every rung's marks holding", func(t *testing.T) {
		t.Parallel()
		made := fanoutMarginRowOf(t, fanoutMade(t, margin))
		if len(made.NoMargin) != 0 {
			t.Errorf("the made ladder, its correctness clean, reads no margin: %q", made.NoMargin)
		}
		for _, row := range []struct {
			correctness any
			want        string
		}{
			{jobj{"lost": 1, "owed": 0, "delivered_twice": 0, "failed": true}, "holds 1 lost, 0 owed and 0 twice-delivered deliveries"},
			{nil, "was not read"},
		} {
			m := fanoutMade(t, margin)
			fanoutMarginOf(m)["correctness"] = row.correctness
			got := fanoutMarginRowOf(t, m)
			if len(got.NoMargin) != 1 || !strings.Contains(got.NoMargin[0], row.want) || got.Rung0Behind ||
				!bytes.Equal(workloadRaw(got.Rungs), workloadRaw(made.Rungs)) {
				t.Errorf("with the ladder's correctness %s the margin reads no margin %q beside rungs %s, want one reason naming %q beside the made rungs",
					workloadRaw(row.correctness), got.NoMargin, workloadRaw(got.Rungs), row.want)
			}
		}
	})
}

// The selection takes each arm's count by R2's extension rule from the counts read so far and
// their verdicts: the bracket 1 to 32, then the steps 40 to 128 one at a time where none in the
// bracket passes, stopping at the first passing step, then every integer between the last failing
// count and the first passing one, choosing the lowest passing; and where 128 still fails, no tested
// count up to 128 passes. It asks for the counts the rule needs next, and chooses no count above
// FANOUT_MAX_PARTITIONS whatever verdict one holds.
func TestTheResultsTableSelectsEachArmsCountByTheExtensionRule(t *testing.T) {
	t.Parallel()
	verdicts := func(pass []uint32, fail ...uint32) map[uint32]bool {
		v := map[uint32]bool{}
		for _, n := range fail {
			v[n] = false
		}
		for _, n := range pass {
			v[n] = true
		}
		return v
	}
	span := func(from, to uint32) []uint32 {
		var out []uint32
		for n := from; n <= to; n++ {
			out = append(out, n)
		}
		return out
	}
	bracket := []uint32{1, 2, 4, 8, 16, 32}
	steps := []uint32{40, 48, 56, 64, 80, 96, 112, 128}
	selected := func(n uint32) *uint32 { return &n }
	for _, row := range []struct {
		name     string
		verdicts map[uint32]bool
		want     FanoutSelection
	}{
		{"the bracket unread asks for it", verdicts(nil), FanoutSelection{Next: bracket}},
		{"a pass within 1 to 32 asks for the gap below it", verdicts([]uint32{8, 16, 32}, 1, 2, 4),
			FanoutSelection{Next: []uint32{5, 6, 7}}},
		{"a pass within 1 to 32", verdicts([]uint32{6, 7, 8, 16, 32}, 1, 2, 4, 5), FanoutSelection{Selected: selected(6), Next: []uint32{}}},
		{"none to 32 asks for the first step", verdicts(nil, bracket...), FanoutSelection{Next: []uint32{40}}},
		{"none to 32 and a pass at 64", verdicts([]uint32{64}, slices.Concat(bracket, steps[:3], span(57, 63))...),
			FanoutSelection{Selected: selected(64), Next: []uint32{}}},
		{"a pass only at 128", verdicts([]uint32{128}, slices.Concat(bracket, steps[:7], span(113, 127))...),
			FanoutSelection{Selected: selected(128), Next: []uint32{}}},
		{"none at 128, beside a pass above the partition cap", verdicts([]uint32{300}, slices.Concat(bracket, steps)...),
			FanoutSelection{Next: []uint32{}, NoTestedCountUpTo128Passes: true}},
	} {
		if got := SelectFanoutCount(row.verdicts); !bytes.Equal(workloadRaw(got), workloadRaw(row.want)) {
			t.Errorf("%s: the selection is %s, want %s", row.name, workloadRaw(got), workloadRaw(row.want))
		}
	}
}
