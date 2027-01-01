package telemetry_test

import (
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/githubrateevents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

const githubRateHourCellsBefore = "control.github_rate_hour_cells_before"

const githubRateHourCellsMerged = "SELECT hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, project, deployment, process, process_started, " +
	"sum(messages), sum(calls), maxMap(calls_by_seq) FROM %s " +
	"GROUP BY hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, project, deployment, process, process_started " +
	"ORDER BY hour, row_kind, caller, resource, status_class, scope_kind, scope_id, program, project, deployment, process, process_started"

func githubRateHourCellsKeepBefore(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	statement := githubUseMaterializedViews(t)["github_rate_hour_cells_mv"]
	const into = "events.github_rate_hour_cells_mv TO events.github_rate_hour_cells"
	if strings.Count(statement, into) != 1 {
		t.Fatalf("control: the first statement of events.github_rate_hour_cells_mv names %q %d times, want once", into, strings.Count(statement, into))
	}
	store.CreateControlDatabase(t)
	for _, step := range []string{
		"CREATE TABLE " + githubRateHourCellsBefore + " AS events.github_rate_hour_cells ENGINE = Memory",
		strings.Replace(statement, into, githubRateHourCellsBefore+"_mv TO "+githubRateHourCellsBefore, 1),
	} {
		if err := store.Client(telemetrytest.Admin).Exec(t.Context(), step); err != nil {
			t.Fatalf("keep the first query of events.github_rate_hour_cells_mv beside it: %v", err)
		}
	}
}

func githubRateHourCellsMatchBefore(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	want := store.Query(t, telemetrytest.Admin, fmt.Sprintf(githubRateHourCellsMerged, githubRateHourCellsBefore))
	got := store.Query(t, telemetrytest.Admin, fmt.Sprintf(githubRateHourCellsMerged, "events.github_rate_hour_cells"))
	if want == "" || got != want {
		t.Errorf("events.github_rate_hour_cells holds %d merged rows, the first query of its view %d, and they differ:\n%s\nwant\n%s",
			strings.Count(got, "\n")+1, strings.Count(want, "\n")+1, got, want)
	} else {
		t.Logf("events.github_rate_hour_cells holds the %d merged rows of the first query of its view", strings.Count(got, "\n")+1)
	}
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "DROP VIEW "+githubRateHourCellsBefore+"_mv SYNC"); err != nil {
		t.Fatalf("drop the first query of events.github_rate_hour_cells_mv: %v", err)
	}
}

func githubRateHourCellsTakeFullMessagesUnder256MiB(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	at := time.Date(2026, 12, 18, 14, 30, 0, 0, time.UTC)
	identity := githubrateevents.Identity{Program: githubrateevents.ProgramDispatch, Deployment: "dispatch", Process: "cells-0/1", StartedAt: at.Add(-time.Hour)}
	classes := []string{"2xx", "304", "3xx", "4xx", "5xx", "error", "refused"}
	callers := func(caller string, cells int) []githubrate.CallerCalls {
		calls := make([]githubrate.CallCount, cells)
		for i := range calls {
			calls[i] = githubrate.CallCount{Resource: fmt.Sprintf("r%03d", i/len(classes)), StatusClass: classes[i%len(classes)], Count: 1}
		}
		return []githubrate.CallerCalls{{Caller: caller, Calls: calls}}
	}
	message := func(scope githubrateevents.Scope, seq int64, callers []githubrate.CallerCalls) (string, int) {
		t.Helper()
		var previous *time.Time
		if seq > 1 {
			previous = &at
		}
		envelope, err := githubrateevents.Envelope(identity, scope, seq, at, previous, false, nil, callers, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(envelope)
		if err != nil {
			t.Fatal(err)
		}
		row, err := json.Marshal(map[string]string{"stream": "ENVOY_NOTIFICATIONS", "subject": envelope.Topic, "body": string(body)})
		if err != nil {
			t.Fatal(err)
		}
		headers := len("NATS/1.0\r\nNats-Msg-Id: \r\nNats-Expected-Stream: ENVOY_NOTIFICATIONS\r\n\r\n") + len(envelope.SourceEventID)
		return string(row), 22 + len(envelope.Topic) + 4 + headers + len(body) + 8
	}
	long := strings.Repeat("c", 1024)
	widest := githubrateevents.InstallationScope(5341305, 371974100, "widest-message")
	cells := sort.Search(4096, func(n int) bool {
		_, stored := message(widest, 1, callers(long, n+1))
		return stored > 65536
	})
	row, stored := message(widest, 1, callers(long, cells))
	if cells < 1000 || stored > 65536 {
		t.Fatalf("the widest message holds %d calls in %d stored bytes, want at least 1,000 in at most 65,536", cells, stored)
	}
	type batch struct {
		name  string
		scope githubrateevents.Scope
		rows  []string
		cells int
	}
	batches := []batch{{fmt.Sprintf("1 message of %d calls of a 1,024-byte caller, %d stored bytes", cells, stored), widest, []string{row}, cells}}
	for i, size := range []int{1, 4, 8, 16} {
		scope := githubrateevents.InstallationScope(5341305, 371974101+int64(i), "batch-"+strconv.Itoa(size))
		next := batch{name: fmt.Sprintf("%d messages of 1,000 calls of a 24-byte caller", size), scope: scope, cells: 1000}
		for seq := range int64(size) {
			row, _ := message(scope, seq+1, callers(strings.Repeat("b", 24), 1000))
			next.rows = append(next.rows, row)
		}
		batches = append(batches, next)
	}
	admin := store.Client(telemetrytest.Admin)
	for i, each := range batches {
		marker := "github_rate_hour_cells " + strconv.Itoa(i) + " " + strconv.FormatInt(time.Now().UnixNano(), 10)
		insert := "INSERT INTO events.bus_in (stream, subject, body) SETTINGS max_memory_usage = 268435456, log_comment = '" + marker + "' FORMAT JSONEachRow\n" +
			strings.Join(each.rows, "\n")
		if err := admin.Exec(t.Context(), insert); err != nil {
			t.Errorf("insert %s under a 256 MiB query limit: %v", each.name, err)
			continue
		}
		if err := admin.Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatal(err)
		}
		memory := store.Query(t, telemetrytest.Admin, "SELECT formatReadableSize(max(memory_usage)) FROM system.query_log WHERE type = 'QueryFinish' AND log_comment = '"+marker+"'")
		check := fmt.Sprintf("SELECT sumIf(messages, row_kind = 0), sumIf(calls, row_kind = 1), uniqExactIf((caller, resource, status_class), row_kind = 1) "+
			"FROM events.github_rate_hour_cells WHERE scope_id = '%s'", each.scope.ID)
		if got, want := store.Query(t, telemetrytest.Admin, check), fmt.Sprintf("%d\t%d\t%d", len(each.rows), len(each.rows)*each.cells, each.cells); got != want {
			t.Errorf("%s: events.github_rate_hour_cells holds (messages, calls, keys) %q, want %q", each.name, got, want)
		}
		t.Logf("%s: the insert used %s", each.name, memory)
	}
}
