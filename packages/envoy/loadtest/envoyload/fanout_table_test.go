package envoyload

import (
	"bytes"
	"encoding/json"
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

// fanoutMade is the made record of arm as an editable JSON object.
func fanoutMade(t *testing.T, arm string) jobj {
	t.Helper()
	data, err := fanoutTableRecordJSON(arm)
	if err != nil {
		t.Fatal(err)
	}
	var m jobj
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

// fanoutTableOf is the table of records, each first validated against results-v1.schema.json.
func fanoutTableOf(t *testing.T, records ...jobj) (FanoutTable, error) {
	t.Helper()
	schema := resultsSchema(t, "")
	var recs []*EndRecord
	for _, m := range records {
		data, err := json.Marshal(m)
		if err != nil {
			t.Fatal(err)
		}
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := schema.Validate(doc); err != nil {
			t.Fatalf("the record %v violates results-v1.schema.json: %v", m["run_id"], err)
		}
		var rec EndRecord
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		recs = append(recs, &rec)
	}
	return FanoutBenchTable(recs)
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
// and one without the deciding mark. Both made records are what envoy-judge fanout-table
// -make-record writes.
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
	t.Run("the committed made records are the command's", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		for _, arm := range []string{NativeLayoutScan, NativeLayoutRouter} {
			var out bytes.Buffer
			if err := runJudgeCommand(t.Context(), []string{"fanout-table", "-make-record", arm, "-out-dir", dir}, &out); err != nil {
				t.Fatalf("envoy-judge fanout-table -make-record %s: %v", arm, err)
			}
			file := fanoutTableRecordFile(arm)
			made, err := os.ReadFile(filepath.Join(dir, file))
			if err != nil {
				t.Fatal(err)
			}
			committed, err := os.ReadFile(filepath.Join("testdata", file))
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(committed, made) {
				t.Errorf("testdata/%s is not what -make-record makes: run `go run ./loadtest envoy-judge fanout-table -make-record %s` in packages/envoy", file, arm)
			}
		}
	})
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
