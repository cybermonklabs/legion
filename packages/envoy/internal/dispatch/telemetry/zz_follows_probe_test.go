package telemetry_test

// Scratch only (INFRA-9347 TimelineCut evidence; never merged): compares, at each boundary of
// followsEachChangeParts, every column of every MergeTree table of the store and of TL's live
// views, between the sequential path (the steps run one after another from the fixture store, with
// the original settle's real wait) and the replay path (startFollowsEachChange). Clock values (any
// timestamp on or after the run's day) are blanked, and an open visit's or segment's clock-derived
// minutes are dropped. timeline_changes and tree_fact_rows' snapshot count are reported apart.
// v2 also drops what each run draws at random or from the clock: every snapshot_id, and the bus
// envelope's event_id, source_event_id, issued_at and trace_id; it compares an aggregate column by
// its finalized value (sorted), and a Dispatch event's subject without the project segment (the
// outbox publishes each issue event to both forms and the store keeps one copy).

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var zzSequentialDumps = map[int]map[string][]string{}

func zzBoundaries() []int {
	var starts []int
	for _, part := range followsEachChangeParts {
		if part.first > 0 {
			starts = append(starts, part.first)
		}
	}
	slices.Sort(starts)
	return starts
}

var zzTimestamp = regexp.MustCompile(`^(\d{4}-\d{2}-\d{2})[ T]\d{2}:\d{2}:\d{2}(\.\d+)?Z?$`)

var zzSubjectProject = regexp.MustCompile(`^notifications\.dispatch\.issue\.[A-Z0-9]+\.([A-Z0-9]+-[0-9]+)\.`)

// zzRandom drops a row's values that a run draws at random or from the clock, and sorts the
// finalized aggregate columns' arrays.
func zzRandom(t *testing.T, table string, row map[string]any, aggregates []string) {
	t.Helper()
	delete(row, "snapshot_id")
	if table == "bus" {
		if body, ok := row["body"].(string); ok {
			var envelope map[string]any
			decoder := json.NewDecoder(strings.NewReader(body))
			decoder.UseNumber()
			if err := decoder.Decode(&envelope); err == nil {
				for _, key := range []string{"event_id", "source_event_id", "issued_at", "trace_id"} {
					delete(envelope, key)
				}
				row["body"] = envelope
			}
		}
	}
	if table == "dispatch_events" {
		if subject, ok := row["subject"].(string); ok {
			row["subject"] = zzSubjectProject.ReplaceAllString(subject, "notifications.dispatch.issue.$1.")
		}
	}
	for _, column := range aggregates {
		if values, ok := row[column].([]any); ok {
			sort.Slice(values, func(i, j int) bool { return fmt.Sprint(values[i]) < fmt.Sprint(values[j]) })
		}
	}
}

func zzNormalize(v any, cutoff string) any {
	switch x := v.(type) {
	case string:
		if m := zzTimestamp.FindStringSubmatch(x); m != nil && m[1] >= cutoff {
			return "CLOCK"
		}
		return x
	case []any:
		for i := range x {
			x[i] = zzNormalize(x[i], cutoff)
		}
		return x
	case map[string]any:
		if open, ok := x["open"]; ok && fmt.Sprint(open) != "0" && fmt.Sprint(open) != "false" {
			for _, key := range []string{"minutes", "age_minutes", "working_minutes", "idle_minutes", "starting_minutes"} {
				if _, has := x[key]; has {
					x[key] = "OPEN-CLOCK"
				}
			}
		}
		for k := range x {
			x[k] = zzNormalize(x[k], cutoff)
		}
		return x
	}
	return v
}

func zzDump(t *testing.T, store *telemetrytest.Store, cutoff string) map[string][]string {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	tables := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT name || ':' || engine FROM system.tables WHERE database = 'events' AND engine LIKE '%MergeTree' ORDER BY name"))
	queries := map[string]string{}
	aggregates := map[string][]string{}
	for _, entry := range tables {
		name, engine, _ := strings.Cut(entry, ":")
		final := ""
		if strings.Contains(engine, "Replacing") || strings.Contains(engine, "Collapsing") || strings.Contains(engine, "Aggregating") || strings.Contains(engine, "Summing") {
			final = " FINAL"
		}
		columns := store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(groupArray(if(startsWith(type, 'AggregateFunction'), "+
			"concat('finalizeAggregation(`', name, '`) AS `', name, '`'), concat('`', name, '`'))), ', ') FROM (SELECT name, type FROM system.columns WHERE database = 'events' AND table = '"+name+"' "+
			"AND default_kind NOT IN ('ALIAS', 'MATERIALIZED', 'EPHEMERAL') ORDER BY position)")
		aggregates[name] = strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT arrayStringConcat(groupArray(name), ' ') FROM system.columns WHERE database = 'events' AND table = '"+name+"' AND startsWith(type, 'AggregateFunction')"))
		queries["table "+name] = "SELECT " + columns + " FROM events." + name + final
	}
	for _, view := range []string{"issue_timeline", "stage_visits", "issue_intervals", "issue_state_spans", "issue_pull_requests", "issue_lives", "person_waits", "issue_events"} {
		queries["live "+view] = "SELECT * FROM events." + view + " WHERE project = 'TL'"
	}
	dump := map[string][]string{}
	for _, key := range slices.Sorted(maps.Keys(queries)) {
		answer, err := admin.Query(t.Context(), queries[key]+" FORMAT JSONEachRow SETTINGS output_format_json_named_tuples_as_objects = 1, output_format_json_quote_64bit_integers = 1")
		if err != nil {
			t.Fatalf("%s: %v", queries[key], err)
		}
		var rows []string
		for _, line := range strings.Split(strings.TrimSpace(answer), "\n") {
			if line == "" {
				continue
			}
			decoder := json.NewDecoder(strings.NewReader(line))
			decoder.UseNumber()
			var row map[string]any
			if err := decoder.Decode(&row); err != nil {
				t.Fatalf("%s: decode %q: %v", key, line, err)
			}
			if key == "table tree_fact_rows" {
				delete(row, "snapshot_at")
			}
			if table, ok := strings.CutPrefix(key, "table "); ok {
				zzRandom(t, table, row, aggregates[table])
			}
			var out bytes.Buffer
			if err := json.NewEncoder(&out).Encode(zzNormalize(row, cutoff)); err != nil {
				t.Fatal(err)
			}
			rows = append(rows, strings.TrimSpace(out.String()))
		}
		sort.Strings(rows)
		dump[key] = rows
	}
	dump["count tree_fact_rows snapshots"] = []string{store.Query(t, telemetrytest.Admin, "SELECT uniqExact(snapshot_id) FROM events.tree_fact_rows")}
	return dump
}

func zzCutoff() string { return time.Now().UTC().AddDate(0, 0, -1).Format("2006-01-02") }

// TestZZFollowsProbeSequential runs every step in order from the fixture store and dumps the store
// before each later part's first step (after the original settle's real wait before step 16).
func TestZZFollowsProbeSequential(t *testing.T) {
	cutoff := zzCutoff()
	c := startFollowsEachChange(t, 0)
	boundaries := zzBoundaries()
	for i, step := range followsEachChangeSteps {
		if i == followsEachChangeSettled {
			testwait.Until(t, "the newest change past the refresh's 10-second margin", func() (string, bool) {
				got := c.store.Query(t, telemetrytest.Admin, "SELECT now64(3, 'UTC') > max(changed_at) + INTERVAL 10 SECOND FROM events.timeline_changes")
				return got, got == "1"
			})
			refreshUntilStored(t, c.store)
		}
		if slices.Contains(boundaries, i) {
			zzSequentialDumps[i] = zzDump(t, c.store, cutoff)
			t.Logf("dumped the sequential store before step %d", i)
		}
		step(c)
	}
}

func zzCompare(t *testing.T, first int) {
	t.Helper()
	sequential, ok := zzSequentialDumps[first]
	if !ok {
		t.Fatalf("no sequential dump before step %d: run TestZZFollowsProbeSequential first in this binary", first)
	}
	c := startFollowsEachChange(t, first)
	replay := zzDump(t, c.store, zzCutoff())
	for _, key := range slices.Sorted(maps.Keys(sequential)) {
		a, b := sequential[key], replay[key]
		if slices.Equal(a, b) {
			t.Logf("PROBE boundary %d %s: equal (%d rows)", first, key, len(a))
			continue
		}
		onlyA, onlyB := zzMinus(a, b), zzMinus(b, a)
		report := t.Errorf
		if key == "table timeline_changes" || key == "count tree_fact_rows snapshots" {
			report = t.Logf
		}
		report("PROBE boundary %d %s: DIFFER: sequential %d rows, replay %d; only sequential %d %s; only replay %d %s",
			first, key, len(a), len(b), len(onlyA), zzHead(onlyA), len(onlyB), zzHead(onlyB))
	}
	for key := range replay {
		if _, ok := sequential[key]; !ok {
			t.Errorf("PROBE boundary %d %s: only in the replay's store", first, key)
		}
	}
}

func zzMinus(a, b []string) []string {
	counts := map[string]int{}
	for _, x := range b {
		counts[x]++
	}
	var out []string
	for _, x := range a {
		if counts[x] > 0 {
			counts[x]--
			continue
		}
		out = append(out, x)
	}
	return out
}

func zzHead(rows []string) string {
	if len(rows) > 3 {
		rows = rows[:3]
	}
	return strings.Join(rows, " | ")
}

func TestZZFollowsProbeReplay03(t *testing.T) { zzCompare(t, zzBoundaries()[0]) }
func TestZZFollowsProbeReplay06(t *testing.T) { zzCompare(t, zzBoundaries()[1]) }
func TestZZFollowsProbeReplay09(t *testing.T) { zzCompare(t, zzBoundaries()[2]) }
func TestZZFollowsProbeReplay12(t *testing.T) { zzCompare(t, zzBoundaries()[3]) }
func TestZZFollowsProbeReplay16(t *testing.T) { zzCompare(t, zzBoundaries()[4]) }
func TestZZFollowsProbeReplay18(t *testing.T) { zzCompare(t, zzBoundaries()[5]) }
