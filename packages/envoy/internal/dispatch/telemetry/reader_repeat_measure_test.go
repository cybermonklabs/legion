package telemetry_test

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// readerMemory answers the resident and peak memory of this binary's Redpanda Connect, in MiB.
func readerMemory(t *testing.T) (rss, peak int) {
	t.Helper()
	dirs, err := filepath.Glob("/proc/[0-9]*")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		command, err := os.ReadFile(dir + "/cmdline")
		if err != nil || !bytes.Contains(command, []byte("redpanda-connect")) || !bytes.Contains(command, []byte("\x00run\x00")) {
			continue
		}
		status, err := os.ReadFile(dir + "/status")
		if err != nil || !strings.Contains(string(status), fmt.Sprintf("\nPPid:\t%d\n", os.Getpid())) {
			continue
		}
		for line := range strings.Lines(string(status)) {
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			n, _ := strconv.Atoi(fields[1])
			switch fields[0] {
			case "VmRSS:":
				rss = n / 1024
			case "VmHWM:":
				peak = n / 1024
			}
		}
		return rss, peak
	}
	t.Fatal("no Redpanda Connect of this process runs")
	return 0, 0
}

func TestMeasureMemory(t *testing.T) {
	store := migratedStore(t)
	filler := strings.Repeat("0123456789abcdef", 1<<20/16)
	for _, arm := range []struct {
		name     string
		bytes, n int
		batching map[string]any
	}{
		{"10 KB, 100 and 100 ms", 10_400, 3000, map[string]any{"count": 100, "period": "100ms"}},
		{"10 KB, 500 and 5 s, no size", 10_400, 3000, map[string]any{"count": 500, "period": "5s"}},
		{"10 KB, 500, 8 MiB and 5 s", 10_400, 3000, map[string]any{"count": 500, "byte_size": 8 << 20, "period": "5s"}},
		{"50 KB, 500 and 5 s, no size", 50_000, 2000, map[string]any{"count": 500, "period": "5s"}},
		{"50 KB, 500, 8 MiB and 5 s", 50_000, 2000, map[string]any{"count": 500, "byte_size": 8 << 20, "period": "5s"}},
		{"1 MB, 500, 8 MiB and 5 s", 1_000_000, 400, map[string]any{"count": 500, "byte_size": 8 << 20, "period": "5s"}},
		{"1 MB, 100 and 100 ms", 1_000_000, 400, map[string]any{"count": 100, "period": "100ms"}},
		{"1 MB, 500 and 5 s, no size", 1_000_000, 400, map[string]any{"count": 500, "period": "5s"}},
	} {
		store.StopReader(t)
		body := fmt.Appendf(nil, `{"filler":%q}`, filler[:arm.bytes])
		for i := range arm.n {
			if _, err := store.JS.Publish("notifications.legion.lg.state", body); err != nil {
				t.Fatalf("%s: message %d: %v", arm.name, i, err)
			}
		}
		began, at := storeNow(t, store), time.Now()
		store.StartReaderOn(t, batchConfig(t, arm.batching))
		done := false
		for time.Since(at) < 90*time.Second && !done {
			time.Sleep(200 * time.Millisecond)
			done = count(t, store, "SELECT count() FROM events.bus WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC')") >= arm.n
		}
		rss, peak := readerMemory(t)
		t.Logf("MEASURE memory %s: all stored %t in %s; reader rss %d MiB, peak %d MiB; inserts, rows max, bytes max = %s", arm.name, done, time.Since(at).Round(100*time.Millisecond), rss, peak,
			store.Query(t, telemetrytest.Admin, "SELECT count(), max(n), max(b) FROM (SELECT count() AS n, sum(length(body)) AS b FROM events.bus WHERE written_at >= toDateTime64('"+began+"', 3, 'UTC') GROUP BY written_at)"))
		if !done {
			t.Logf("MEASURE memory %s: the reader's log: %s", arm.name, tail(store.ReaderLog(t), 600))
		}
	}
}

// figures answers, for each table and view of events a reader reads, its row count and a hash of
// each column over all rows.
func figures(t *testing.T, store *telemetrytest.Store) map[string]map[string]string {
	t.Helper()
	admin := store.Client(telemetrytest.Admin)
	views := strings.Fields(store.Query(t, telemetrytest.Admin, "SELECT view FROM system.view_refreshes WHERE database = 'events' ORDER BY view"))
	for range 2 {
		for _, view := range views {
			for _, statement := range []string{"SYSTEM REFRESH VIEW events." + view, "SYSTEM WAIT VIEW events." + view} {
				if err := admin.Exec(t.Context(), statement); err != nil {
					t.Logf("%s: %v", statement, err)
				}
			}
		}
	}
	held := map[string]map[string]string{}
	for line := range strings.Lines(store.Query(t, telemetrytest.Admin, "SELECT name, engine FROM system.tables WHERE database = 'events' AND engine NOT IN ('MaterializedView', 'Null') ORDER BY name")) {
		fields := strings.Fields(line)
		name, final := fields[0], ""
		if strings.Contains(fields[1], "Replacing") || strings.Contains(fields[1], "Aggregating") {
			final = " FINAL"
		}
		answer, err := admin.Query(t.Context(), "SELECT count() AS `#rows`, * APPLY(x -> sum(cityHash64(toString(x)))) FROM events."+name+final+" FORMAT JSONEachRow")
		if err != nil {
			t.Logf("MEASURE figures skipped %s: %.160s", name, err)
			continue
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(answer), &raw); err != nil {
			t.Fatalf("%s: %v: %s", name, err, answer)
		}
		held[name] = map[string]string{}
		for column, value := range raw {
			held[name][column] = string(value)
		}
	}
	return held
}

func TestMeasureRepeat(t *testing.T) {
	mix := loadMix(t)
	var messages []telemetrytest.Message
	for _, ci := range []bool{true, false} {
		for i := range 300 {
			messages = append(messages, mix.message(t, ci, i+1)...)
		}
	}
	dirs, err := filepath.Glob(filepath.Join("testdata", "one-record", "*"))
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range dirs {
		loaded, err := telemetrytest.LoadCase(dir)
		if err != nil {
			t.Fatal(err)
		}
		for _, publish := range loaded.Publishes {
			more, err := publish.Messages()
			if err != nil {
				t.Fatal(err)
			}
			messages = append(messages, more...)
		}
	}
	const slow = "events.bus WHERE (SELECT count() FROM control.held) < 2"
	run := func(t *testing.T, repeat bool) map[string]map[string]string {
		store := migratedStore(t)
		store.StopReader(t)
		admin := store.Client(telemetrytest.Admin)
		config := batchConfig(t, map[string]any{"count": 500, "byte_size": 8 << 20, "period": "5s"})
		if repeat {
			store.CreateControlDatabase(t)
			for _, statement := range []string{
				"CREATE TABLE control.held (slept UInt8) ENGINE = Memory",
				"CREATE MATERIALIZED VIEW control.hold_mv TO control.held DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleep(2.9) AS slept FROM " + slow + " LIMIT 1",
				"CREATE MATERIALIZED VIEW control.hold_again_mv TO control.held DEFINER = CURRENT_USER SQL SECURITY DEFINER AS SELECT sleep(2.9) AS slept FROM " + slow + " LIMIT 1",
			} {
				if err := admin.Exec(t.Context(), statement); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			config = bytes.Replace(config, []byte("read_timeout=60s"), []byte("read_timeout=4s"), 1)
		}
		for _, message := range messages {
			if _, err := store.JS.Publish(message.Subject, message.Data); err != nil {
				t.Fatal(err)
			}
		}
		store.StartReaderOn(t, config)
		store.Settle(t)
		t.Logf("MEASURE repeat %t: %d messages published; rows of events.bus by insert: %s", repeat, len(messages), strings.ReplaceAll(store.Query(t, telemetrytest.Admin, "SELECT count() FROM events.bus GROUP BY written_at ORDER BY written_at"), "\n", " "))
		for line := range strings.Lines(store.ReaderLog(t)) {
			if strings.Contains(line, "level=error") {
				t.Logf("MEASURE repeat %t reader: %.300s", repeat, strings.TrimSpace(line))
				break
			}
		}
		return figures(t, store)
	}
	var once, repeated map[string]map[string]string
	t.Run("once", func(t *testing.T) { once = run(t, false) })
	t.Run("again", func(t *testing.T) { repeated = run(t, true) })
	same, filled := 0, 0
	for _, name := range slices.Sorted(maps.Keys(once)) {
		var differs []string
		for _, column := range slices.Sorted(maps.Keys(once[name])) {
			if once[name][column] != repeated[name][column] {
				differs = append(differs, column)
			}
		}
		if once[name]["#rows"] != `"0"` && once[name]["#rows"] != "0" {
			filled++
		}
		if len(differs) == 0 {
			same++
			continue
		}
		t.Logf("MEASURE repeat %s: rows %s once, %s repeated; columns that differ: %s", name, once[name]["#rows"], repeated[name]["#rows"], strings.Join(differs, ", "))
	}
	t.Logf("MEASURE repeat: %d tables and views compared, %d with rows, %d the same in every column", len(once), filled, same)
}
