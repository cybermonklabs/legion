package telemetry_test

import (
	"bytes"
	"cmp"
	"context"
	"crypto/md5"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"
	"gopkg.in/yaml.v3"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const noLossSubject = "notifications.legion.nl.state"

const (
	killedBatch   = 1000
	oneDownBatch  = 100
	bothDownBatch = 50
)

const (
	killServerAt  = 250
	startServerAt = 400
	killReaderAt  = 600
	startReaderAt = 650
)

const oneDownBound = time.Minute

const bothDownSpan = 5 * time.Minute

const (
	killsBudget    = 9 * time.Minute
	oneDownBudget  = 4 * time.Minute
	bothDownBudget = 9 * time.Minute
	controlBudget  = 4 * time.Minute
	rigBudget      = 3 * time.Minute
	ciBudget       = 6 * time.Minute
)

type phase struct {
	name     string
	deadline time.Time
}

func newPhase(t *testing.T, name string, budget time.Duration) phase {
	t.Helper()
	p := phase{name: name, deadline: time.Now().Add(budget)}
	t.Logf("%s: begins, with %s to take, until %s", name, budget, p.deadline.Format(time.RFC3339))
	return p
}

func twoReplicaStore(t *testing.T) *telemetrytest.Store {
	t.Helper()
	telemetry.ProbeLogf, telemetrytest.ProbeLogf = t.Logf, t.Logf
	t.Cleanup(func() {
		telemetry.ProbeLogf, telemetrytest.ProbeLogf = func(string, ...any) {}, func(string, ...any) {}
	})
	options := telemetrytest.EnvOptions()
	options.Replicas = 2
	began := time.Now()
	store := telemetrytest.Start(t, options)
	t.Logf("probe: setup: Start %d ms", time.Since(began).Milliseconds())
	servers := store.Servers()
	onCluster := func(statement string) bool { return strings.Contains(strings.ToUpper(statement), " ON CLUSTER ") }
	second := store.ServerClient(t, servers[1], telemetrytest.Admin)
	var syncs int
	var synced time.Duration
	telemetry.ProbeQueryParams = func(statement string) url.Values {
		if onCluster(statement) {
			return nil
		}
		return url.Values{"distributed_ddl_task_timeout": {"0"}}
	}
	telemetry.ProbeAfterStatement = func(ctx context.Context, statement string) error {
		if onCluster(statement) {
			return nil
		}
		began := time.Now()
		err := second.Exec(ctx, "SYSTEM SYNC DATABASE REPLICA events")
		syncs++
		synced += time.Since(began)
		return err
	}
	step := time.Now()
	store.MigrateSchema(t)
	migrated := time.Now()
	telemetry.ProbeQueryParams, telemetry.ProbeAfterStatement = nil, nil
	t.Logf("probe: setup: MigrateSchema %d ms (option F: %d SYSTEM SYNC DATABASE REPLICA on %s took %d ms)", migrated.Sub(step).Milliseconds(), syncs, servers[1], synced.Milliseconds())
	tables := "SELECT count(), cityHash64(groupArray((name, create_table_query))) FROM (SELECT name, create_table_query FROM system.tables WHERE database = 'events' ORDER BY name)"
	for _, server := range servers {
		t.Logf("probe F: %s: tables (count, hash) %s; database replica (log_ptr, max_log_ptr, total_replicas, is_readonly) %s", server, store.QueryOn(t, server, telemetrytest.Admin, tables), store.QueryOn(t, server, telemetrytest.Admin, "SELECT log_ptr, max_log_ptr, total_replicas, is_readonly FROM system.database_replicas WHERE database = 'events'"))
	}
	t.Logf("probe F: ON CLUSTER queue (rows, finished, failed): %s", store.QueryOn(t, servers[0], telemetrytest.Admin, "SELECT count(), countIf(status = 'Finished'), countIf(exception_code != 0) FROM system.distributed_ddl_queue"))
	probeQueryLog(t, store, step, migrated)
	t.Logf("probe: setup: query_log read %d ms", time.Since(migrated).Milliseconds())
	step = time.Now()
	store.StartReader(t)
	t.Logf("probe: setup: StartReader %d ms", time.Since(step).Milliseconds())
	step = time.Now()
	if !reaches(store, telemetrytest.TypedTables["legion_state_events"].Lane) {
		t.Fatalf("the listener's stream does not capture %s, so no message of the run reaches events.legion_state_events", noLossSubject)
	}
	if servers := store.Servers(); len(servers) != 2 {
		t.Fatalf("the store runs the servers %v, want two replicas", servers)
	}
	t.Logf("probe: setup: checks %d ms; setup total %d ms", time.Since(step).Milliseconds(), time.Since(began).Milliseconds())
	return store
}

type probeRow struct {
	server, id, initial string
	isInitial           bool
	start, end          int64
	ms                  int64
	kind, user, head    string
}

func probeQueryLog(t *testing.T, store *telemetrytest.Store, from, to time.Time) {
	t.Helper()
	format := "2006-01-02 15:04:05.000000"
	window := fmt.Sprintf("event_time_microseconds >= toDateTime64('%s', 6, 'UTC') AND event_time_microseconds <= toDateTime64('%s', 6, 'UTC')", from.UTC().Format(format), to.UTC().Add(2*time.Second).Format(format))
	rows := map[string][]probeRow{}
	for _, server := range store.Servers() {
		if err := store.ServerClient(t, server, telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
			t.Logf("probe: flush logs on %s: %v", server, err)
		}
		summary := store.QueryOn(t, server, telemetrytest.Admin, "SELECT is_initial_query, query_kind, user, type, count(), sum(query_duration_ms), max(query_duration_ms) FROM system.query_log WHERE type != 'QueryStart' AND "+window+" GROUP BY ALL ORDER BY 6 DESC")
		t.Logf("probe: query_log on %s (is_initial, kind, user, type, count, sum ms, max ms):\n%s", server, summary)
		answer := store.QueryOn(t, server, telemetrytest.Admin, "SELECT query_id, initial_query_id, is_initial_query, toUnixTimestamp64Micro(query_start_time_microseconds), toUnixTimestamp64Micro(event_time_microseconds), query_duration_ms, query_kind, user, replaceRegexpAll(substring(query, 1, 300), '\\\\s+', ' ') FROM system.query_log WHERE type != 'QueryStart' AND "+window+" ORDER BY event_time_microseconds")
		for line := range strings.Lines(answer) {
			cols := strings.Split(strings.TrimRight(line, "\n"), "\t")
			if len(cols) < 9 {
				continue
			}
			start, _ := strconv.ParseInt(cols[3], 10, 64)
			end, _ := strconv.ParseInt(cols[4], 10, 64)
			ms, _ := strconv.ParseInt(cols[5], 10, 64)
			head := strings.Join(strings.Fields(cols[8]), " ")
			if i := strings.Index(head, "CREATE"); i > 0 && strings.HasPrefix(head, "/*") {
				head = head[i:]
			}
			rows[server] = append(rows[server], probeRow{server: server, id: cols[0], initial: cols[1], isInitial: cols[2] == "1", start: start, end: end, ms: ms, kind: cols[6], user: cols[7], head: head[:min(len(head), 90)]})
		}
	}
	servers := store.Servers()
	first, second := servers[0], servers[1]
	local := map[string]map[string]probeRow{}
	for _, server := range servers {
		local[server] = map[string]probeRow{}
		for _, row := range rows[server] {
			if !row.isInitial && row.initial != "" {
				local[server][row.initial] = row
			}
		}
	}
	var n, matched1, matched2 int
	var sumTotal, sumLocal1, sumLocal2, sumLag2, sumSlack, sumBefore1 int64
	type joined struct {
		total, local1, local2, lag2, slack, before1 int64
		kind, head                                  string
	}
	var all []joined
	for _, row := range rows[first] {
		if !row.isInitial || row.user != "legion_schema" {
			continue
		}
		n++
		sumTotal += row.end - row.start
		j := joined{total: (row.end - row.start) / 1000, kind: row.kind, head: row.head}
		l1, ok1 := local[first][row.id]
		l2, ok2 := local[second][row.id]
		if ok1 {
			matched1++
			sumLocal1 += l1.end - l1.start
			sumBefore1 += l1.start - row.start
			j.local1, j.before1 = (l1.end-l1.start)/1000, (l1.start-row.start)/1000
		}
		if ok2 {
			matched2++
			sumLocal2 += l2.end - l2.start
			j.local2 = (l2.end - l2.start) / 1000
		}
		if ok1 && ok2 {
			sumLag2 += l2.end - l1.end
			sumSlack += row.end - l2.end
			j.lag2, j.slack = (l2.end-l1.end)/1000, (row.end-l2.end)/1000
		}
		all = append(all, j)
	}
	t.Logf("probe: join: %d initial statements as legion_schema on %s; local entries matched on %s %d, on %s %d; sums (ms): initial total %d, local on %s %d (start lag after initial start %d), local on %s %d, %s finish after %s finish %d, initial end after %s finish (poll slack) %d",
		n, first, first, matched1, second, matched2, sumTotal/1000, first, sumLocal1/1000, sumBefore1/1000, second, sumLocal2/1000, second, first, sumLag2/1000, second, sumSlack/1000)
	byKind := map[string][7]int64{}
	for _, j := range all {
		k := byKind[j.kind]
		k[0]++
		k[1] += j.total
		k[2] += j.local1
		k[3] += j.local2
		k[4] += j.lag2
		k[5] += j.slack
		k[6] += j.before1
		byKind[j.kind] = k
	}
	for kind, k := range byKind {
		t.Logf("probe: join by kind %s: n %d, total %d ms, local1 %d, local2 %d, lag2 %d, slack %d, before1 %d", kind, k[0], k[1], k[2], k[3], k[4], k[5], k[6])
	}
	ticks := map[int64]int{}
	for _, j := range all {
		if j.kind == "Create" || j.kind == "Alter" {
			ticks[(j.lag2+j.slack)/10*10]++
		}
	}
	var hist []string
	for _, k := range slices.Sorted(maps.Keys(ticks)) {
		hist = append(hist, fmt.Sprintf("%d:%d", k, ticks[k]))
	}
	t.Logf("probe: Create/Alter: initial end after %s local end (ms bucket:count): %s", first, strings.Join(hist, " "))
	events := store.QueryOn(t, first, telemetrytest.Admin, "SELECT query_kind, k, sum(v) AS s, count() FROM system.query_log ARRAY JOIN mapKeys(ProfileEvents) AS k, mapValues(ProfileEvents) AS v WHERE type = 'QueryFinish' AND is_initial_query AND user = 'legion_schema' AND query_kind IN ('Create', 'Alter', 'Grant') AND "+window+" AND (k LIKE '%Microseconds%' OR k LIKE 'ZooKeeper%') GROUP BY ALL ORDER BY s DESC LIMIT 40")
	t.Logf("probe: ProfileEvents of the initial DDL on %s (kind, event, sum, statements):\n%s", first, events)
	for _, server := range servers {
		events := store.QueryOn(t, server, telemetrytest.Admin, "SELECT query_kind, k, sum(v) AS s, count() FROM system.query_log ARRAY JOIN mapKeys(ProfileEvents) AS k, mapValues(ProfileEvents) AS v WHERE type = 'QueryFinish' AND NOT is_initial_query AND query_kind IN ('Create', 'Alter', 'Grant') AND "+window+" AND (k LIKE '%Microseconds%' OR k LIKE 'ZooKeeper%') GROUP BY ALL ORDER BY s DESC LIMIT 20")
		t.Logf("probe: ProfileEvents of the replicated DDL executed on %s (kind, event, sum, statements):\n%s", server, events)
	}
	slow := store.QueryOn(t, first, telemetrytest.Admin, "SELECT query_duration_ms, substring(replaceRegexpAll(query, '\\\\s+', ' '), 1, 90), arrayStringConcat(arrayMap(x -> x.1 || '=' || toString(x.2), arraySlice(arrayReverseSort(x -> x.2, arrayFilter(x -> x.1 LIKE '%Microseconds%', arrayZip(mapKeys(ProfileEvents), mapValues(ProfileEvents)))), 1, 12)), ' ') FROM system.query_log WHERE type = 'QueryFinish' AND is_initial_query AND user = 'legion_schema' AND query_kind = 'Create' AND query_duration_ms > 300 AND "+window+" ORDER BY query_duration_ms DESC LIMIT 8")
	t.Logf("probe: the slowest initial CREATE statements on %s with their largest ProfileEvents:\n%s", first, slow)
	slices.SortFunc(all, func(a, b joined) int { return cmp.Compare(b.total, a.total) })
	for i, j := range all[:min(len(all), 40)] {
		t.Logf("probe: slow %d: total %d ms, before1 %d, local1 %d, local2 %d, lag2 %d, slack %d: %s %s", i+1, j.total, j.before1, j.local1, j.local2, j.lag2, j.slack, j.kind, j.head)
	}
	for _, server := range servers {
		var other []string
		for _, row := range rows[server] {
			if row.user != "legion_schema" && row.isInitial {
				other = append(other, fmt.Sprintf("%s %d ms %s", row.user, row.ms, row.head))
			}
		}
		t.Logf("probe: other initial queries on %s: %d: %s", server, len(other), strings.Join(other[:min(len(other), 20)], " | "))
	}
}

type noLossBatch struct {
	name, run, state string
	n                int
}

func newBatch(name string, n int) noLossBatch {
	return noLossBatch{name: name, run: uuid.NewString(), state: uuid.NewString(), n: n}
}

func (b noLossBatch) publish(t *testing.T, store *telemetrytest.Store, seq int) {
	t.Helper()
	payload := fmt.Sprintf(`{"project":"NL","run":%q,"stateId":%q,"firstSeq":%d,"seq":%d,"at":%q,"events":[{"seq":%d,"kind":"change","issue":"NL-%d","changes":[{"field":"phase","old":"admitted","new":"planning"}]}]}`,
		b.run, b.state, seq, seq, time.Now().UTC().Format(time.RFC3339Nano), seq, seq)
	telemetrytest.Direct(t, store, telemetrytest.Publish{Route: "listener-publish", Topic: noLossSubject,
		Message: fmt.Sprintf("NL state event %d", seq), Source: "legion", DedupeKey: fmt.Sprintf("legion-outbox:%s:%d", b.state, seq),
		Payload: json.RawMessage(payload), Path: b.name + "/" + strconv.Itoa(seq)})
}

func (b noLossBatch) publishRange(t *testing.T, store *telemetrytest.Store, from, to int) {
	t.Helper()
	for seq := from; seq <= to; seq++ {
		b.publish(t, store, seq)
	}
}

func (b noLossBatch) publishAll(t *testing.T, store *telemetrytest.Store) {
	t.Helper()
	b.publishRange(t, store, 1, b.n)
}

const seqOf = "JSONExtractUInt(JSONExtractString(body, 'payload'), 'seq')"

func (b noLossBatch) busRows() string {
	return "stream = 'ENVOY_NOTIFICATIONS' AND subject = '" + noLossSubject + "' AND JSONExtractString(JSONExtractString(body, 'payload'), 'stateId') = '" + b.state + "'"
}

func (b noLossBatch) holdInsert(t *testing.T, store *telemetrytest.Store, seq int) *telemetrytest.InsertBarrier {
	t.Helper()
	return store.HoldInsert(t, b.busRows(), seqOf, uint64(seq))
}

type holding struct {
	copies, rows map[int]int
}

func (h holding) whole(n int) bool {
	if len(h.copies) != n || len(h.rows) != n {
		return false
	}
	for seq := 1; seq <= n; seq++ {
		if h.copies[seq] < 1 || h.rows[seq] != 1 {
			return false
		}
	}
	return true
}

func (h holding) describe(n int) string {
	var lacking, notOneRow []int
	others, copies, rows := map[int]bool{}, 0, 0
	for seq := 1; seq <= n; seq++ {
		if h.copies[seq] == 0 {
			lacking = append(lacking, seq)
		}
		if h.rows[seq] != 1 {
			notOneRow = append(notOneRow, seq)
		}
	}
	for seq, c := range h.copies {
		copies += c
		others[seq] = others[seq] || seq < 1 || seq > n
	}
	for seq, c := range h.rows {
		rows += c
		others[seq] = others[seq] || seq < 1 || seq > n
	}
	var other []int
	for seq, is := range others {
		if is {
			other = append(other, seq)
		}
	}
	slices.Sort(other)
	return fmt.Sprintf("events.bus: %d seqs of 1-%d in %d copies, lacking %s; legion_state_events FINAL: %d rows, seqs of 1-%d not one row %s; seqs outside 1-%d %s",
		n-len(lacking), n, copies, firstOf(lacking), rows, n, firstOf(notOneRow), n, firstOf(other))
}

func firstOf(seqs []int) string {
	if len(seqs) <= 20 {
		return fmt.Sprint(seqs)
	}
	return fmt.Sprintf("%v and %d more", seqs[:20], len(seqs)-20)
}

func (b noLossBatch) read(ctx context.Context, t *testing.T, store *telemetrytest.Store, server string) (holding, error) {
	t.Helper()
	h := holding{copies: map[int]int{}, rows: map[int]int{}}
	for _, part := range []struct {
		into  map[int]int
		query string
	}{
		{h.copies, "SELECT seq, count() FROM (SELECT " + seqOf + " AS seq FROM events.bus WHERE " + b.busRows() + ") GROUP BY seq"},
		{h.rows, "SELECT seq, count() FROM events.legion_state_events FINAL WHERE state_id = '" + b.state + "' GROUP BY seq"},
	} {
		answer, err := store.ServerClient(t, server, telemetrytest.Admin).Query(ctx, part.query+" FORMAT TabSeparated")
		if err != nil {
			return h, err
		}
		for line := range strings.Lines(answer) {
			fields := strings.Fields(line)
			if len(fields) != 2 {
				t.Fatalf("%s: %s on %s answered the line %q", b.name, part.query, server, line)
			}
			part.into[atoi(t, fields[0])] = atoi(t, fields[1])
		}
	}
	return h, nil
}

type sample struct {
	held holding
	at   time.Time
	err  error
}

func (s sample) inTime(n int, deadline time.Time) bool {
	return s.err == nil && s.held.whole(n) && !s.at.After(deadline)
}

func (s sample) describe(n int) string {
	text := fmt.Sprintf("read at %s: %s", s.at.Format(time.RFC3339Nano), s.held.describe(n))
	if s.err != nil {
		text += fmt.Sprintf("; the last read failed: %v", s.err)
	}
	return text
}

func (b noLossBatch) within(t *testing.T, store *telemetrytest.Store, server string, n int, deadline time.Time) sample {
	t.Helper()
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	var good holding
	return testwait.Until(t, fmt.Sprintf("%s: %s to hold seq 1 to %d whole by %s", b.name, server, n, deadline.Format(time.RFC3339)), func() (sample, bool) {
		held, err := b.read(ctx, t, store, server)
		if err == nil {
			good = held
		}
		s := sample{held: good, at: time.Now(), err: err}
		return s, s.inTime(n, deadline) || !s.at.Before(deadline)
	})
}

func (p phase) await(t *testing.T, store *telemetrytest.Store, b noLossBatch, server string, n int, began time.Time) (time.Duration, holding) {
	t.Helper()
	s := b.within(t, store, server, n, p.deadline)
	if !s.inTime(n, p.deadline) {
		t.Fatalf("%s: %s did not hold seq 1 to %d of %s whole by the phase's end at %s: %s\nthe reader's log:\n%s",
			p.name, server, n, b.name, p.deadline.Format(time.RFC3339), s.describe(n), tail(store.ReaderLog(t), 40))
	}
	return s.at.Sub(began).Round(time.Millisecond), s.held
}

func (p phase) awaitRetry(t *testing.T, barrier *telemetrytest.InsertBarrier, held telemetrytest.HeldInsert) {
	t.Helper()
	again := testwait.Until(t, p.name+": the store to insert each held message again", func() (map[uint64][]string, bool) {
		again := barrier.Retried(t, held)
		return again, len(again) == len(held.Keys) || !time.Now().Before(p.deadline)
	})
	if len(again) != len(held.Keys) {
		t.Fatalf("%s: by the phase's end the store inserted %d of the %d messages of the held insert %s again: %v", p.name, len(again), len(held.Keys), held.QueryID, again)
	}
	inserts := map[string]bool{}
	for _, by := range again {
		for _, insert := range by {
			inserts[insert] = true
		}
	}
	t.Logf("%s: the store inserted each of the %d messages of %s again, by %v", p.name, len(held.Keys), held.QueryID, slices.Sorted(maps.Keys(inserts)))
}

func logHeld(t *testing.T, what string, held telemetrytest.HeldInsert) {
	t.Helper()
	t.Logf("k-no-loss: %s: the barrier holds the reader's insert %s on %s, begun at %s, of the %d messages %v",
		what, held.QueryID, held.Server, held.Began.Format(time.RFC3339Nano), len(held.Keys), held.Keys)
}

func requireHeldAtKill(t *testing.T, what string, held telemetrytest.HeldInsert) {
	t.Helper()
	killed := time.Now()
	if !killed.Before(held.HeldUntil()) {
		t.Fatalf("k-no-loss: %s returned at %s, not before %s, when the insert %s may have left its barrier, so the kill may have met no insert", what, killed.Format(time.RFC3339Nano), held.HeldUntil().Format(time.RFC3339Nano), held.QueryID)
	}
	t.Logf("k-no-loss: %s met the insert %s held on %s: it returned at %s, %s before the insert could leave the barrier", what, held.QueryID, held.Server, killed.Format(time.RFC3339Nano), held.HeldUntil().Sub(killed).Round(time.Millisecond))
}

func insertingServer(t *testing.T, store *telemetrytest.Store, running []string) string {
	t.Helper()
	newest, at := "", ""
	for _, server := range running {
		if err := store.ServerClient(t, server, telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
			t.Fatalf("flush the logs of %s: %v", server, err)
		}
		last := store.QueryOn(t, server, telemetrytest.Admin, "SELECT toString(max(event_time_microseconds)) FROM system.query_log WHERE user = '"+telemetrytest.Connect.User+"' AND query_kind = 'Insert' AND type = 'QueryFinish'")
		if !strings.HasPrefix(last, "1970-") && last > at {
			newest, at = server, last
		}
	}
	if newest == "" {
		t.Fatalf("the reader inserted into none of %v", running)
	}
	return newest
}

func other(servers []string, server string) string {
	for _, s := range servers {
		if s != server {
			return s
		}
	}
	return ""
}

type durableState struct {
	floor, delivered    uint64
	pending, ackPending int
}

func readDurable(t *testing.T, store *telemetrytest.Store) durableState {
	t.Helper()
	info, err := store.JS.ConsumerInfo(testnatsstream.NotificationsStream, testnatsstream.NotificationsDurable)
	if err != nil {
		t.Fatalf("read durable %s: %v", testnatsstream.NotificationsDurable, err)
	}
	return durableState{floor: info.AckFloor.Stream, delivered: info.Delivered.Consumer, pending: int(info.NumPending), ackPending: info.NumAckPending}
}

func seqList(keys []uint64) string {
	list := make([]string, 0, len(keys))
	for _, key := range keys {
		list = append(list, strconv.FormatUint(key, 10))
	}
	return strings.Join(list, ", ")
}

func requireReplayed(t *testing.T, store *telemetrytest.Store, servers []string, b noLossBatch, kill string, held telemetrytest.HeldInsert) {
	t.Helper()
	seqs := seqList(held.Keys)
	view := store.TypedView(t, "legion_state_events")
	for _, server := range servers {
		perSeq := map[uint64][4]int{}
		for i, query := range []string{
			"SELECT seq, count() FROM (SELECT " + seqOf + " AS seq FROM events.bus WHERE " + b.busRows() + ") WHERE seq IN (" + seqs + ") GROUP BY seq",
			"SELECT seq, uniqExact(event_id) FROM (SELECT " + seqOf + " AS seq, JSONExtractString(body, 'event_id') AS event_id FROM events.bus WHERE " + b.busRows() + ") WHERE seq IN (" + seqs + ") GROUP BY seq",
			"SELECT seq, count() FROM (" + view + ") WHERE state_id = '" + b.state + "' AND seq IN (" + seqs + ") GROUP BY seq",
			"SELECT seq, count() FROM events.legion_state_events FINAL WHERE state_id = '" + b.state + "' AND seq IN (" + seqs + ") GROUP BY seq",
		} {
			for line := range strings.Lines(store.QueryOn(t, server, telemetrytest.Admin, query)) {
				fields := strings.Fields(line)
				if len(fields) != 2 {
					t.Fatalf("%s on %s answered the line %q", query, server, line)
				}
				seq, err := strconv.ParseUint(fields[0], 10, 64)
				if err != nil {
					t.Fatalf("%s on %s answered the seq %q", query, server, fields[0])
				}
				counts := perSeq[seq]
				counts[i] = atoi(t, fields[1])
				perSeq[seq] = counts
			}
		}
		copies, unkeyed := 0, 0
		for _, seq := range held.Keys {
			counts := perSeq[seq]
			if counts[0] < 2 || counts[1] != 1 || counts[2] < 2 || counts[3] != 1 {
				t.Errorf("control: %s: on %s the held message %d is %d copies in events.bus of %d envelope event_ids, %d rows of the typed view keyed on nothing and %d of legion_state_events FINAL; want two copies or more of one envelope, two rows or more keyed on nothing, and one row FINAL", kill, server, seq, counts[0], counts[1], counts[2], counts[3])
			}
			copies += counts[0]
			unkeyed += counts[2]
		}
		byEnvelope := atoi(t, store.QueryOn(t, server, telemetrytest.Admin, "SELECT uniqExact(envelope_event_id) FROM ("+view+") WHERE state_id = '"+b.state+"' AND seq IN ("+seqs+")"))
		t.Logf("control: %s: on %s the %d messages of the held insert %s are %d copies in events.bus, each message's copies of one envelope event_id; keyed on nothing the typed view counts their events as %d rows, which the one-row check fails, and legion_state_events FINAL as one row each; keyed on the envelope's event_id they would be %d rows, since a delivery again carries its envelope",
			kill, server, len(held.Keys), held.QueryID, copies, unkeyed, byEnvelope)
	}
}

func requireOwnerKeyed(t *testing.T, store *telemetrytest.Store, servers []string, p phase) {
	t.Helper()
	republished := newBatch("k-no-loss one event republished", 1)
	republished.publish(t, store, 1)
	republished.publish(t, store, 1)
	store.SettleBy(t, p.deadline)
	view := store.TypedView(t, "legion_state_events")
	store.CreateControlDatabase(t)
	for _, server := range servers {
		envelopes := testwait.Until(t, server+" to hold both publishes of the republished event", func() (string, bool) {
			answer := store.QueryOn(t, server, telemetrytest.Admin, "SELECT count(), uniqExact(JSONExtractString(body, 'event_id')) FROM events.bus WHERE "+republished.busRows())
			return answer, answer == "2\t2" || !time.Now().Before(p.deadline)
		})
		if envelopes != "2\t2" {
			t.Fatalf("control: by the phase's end %s holds the republished event as %q (copies, envelope event_ids) in events.bus, want two copies of two envelopes", server, envelopes)
		}
		client := store.ServerClient(t, server, telemetrytest.Admin)
		for _, statement := range []string{
			"CREATE TABLE control.legion_state_events_by_envelope (envelope_event_id String, deployment String, project String, state_id String, run String, seq UInt64) ENGINE = ReplacingMergeTree ORDER BY envelope_event_id",
			"INSERT INTO control.legion_state_events_by_envelope SELECT envelope_event_id, deployment, project, state_id, run, seq FROM (" + view + ") WHERE state_id = '" + republished.state + "'",
		} {
			if err := client.Exec(t.Context(), statement); err != nil {
				t.Fatalf("%s on %s: %v", statement, server, err)
			}
		}
		byEnvelope := store.QueryOn(t, server, telemetrytest.Admin, "SELECT count() FROM control.legion_state_events_by_envelope FINAL")
		byOwner := store.QueryOn(t, server, telemetrytest.Admin, "SELECT count() FROM events.legion_state_events FINAL WHERE state_id = '"+republished.state+"'")
		if err := client.Exec(t.Context(), "DROP TABLE control.legion_state_events_by_envelope SYNC"); err != nil {
			t.Fatal(err)
		}
		if byEnvelope != "2" || byOwner != "1" {
			t.Errorf("control: on %s one owner event in two envelopes is %s rows keyed on the envelope's event_id and %s of legion_state_events FINAL; want 2 and 1", server, byEnvelope, byOwner)
			continue
		}
		t.Logf("control: on %s one owner event published in two envelopes of two event_ids is 2 rows of a replacing table keyed on the envelope's event_id and 1 row of legion_state_events FINAL, keyed on the owner's event", server)
	}
}

func TestNoLoss(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()
	killed := newBatch("k-no-loss kills", killedBatch)
	kills := newPhase(t, "k-no-loss kills", killsBudget)

	barrier := killed.holdInsert(t, store, killServerAt)
	killed.publishRange(t, store, 1, killServerAt)
	serverHeld := barrier.Await(t, kills.deadline)
	logHeld(t, "the server's kill", serverHeld)
	barrier.OpenOthers(t, serverHeld)
	down, up := serverHeld.Server, other(servers, serverHeld.Server)
	store.KillServer(t, down)
	requireHeldAtKill(t, "the kill of "+down, serverHeld)
	killed.publishRange(t, store, killServerAt+1, startServerAt)
	kills.awaitRetry(t, barrier, serverHeld)
	took, held := kills.await(t, store, killed, up, startServerAt, time.Now())
	t.Logf("k-no-loss: with %s killed, %s held seq 1 to %d whole %s later: %s", down, up, startServerAt, took, held.describe(startServerAt))
	store.StartServer(t, down)
	barrier.Open(t, down)
	took, held = kills.await(t, store, killed, down, startServerAt, time.Now())
	t.Logf("k-no-loss: %s, started again, held seq 1 to %d whole %s after its start: %s", down, startServerAt, took, held.describe(startServerAt))
	barrier.Remove(t)

	barrier = killed.holdInsert(t, store, killReaderAt)
	killed.publishRange(t, store, startServerAt+1, killReaderAt)
	readerHeld := barrier.Await(t, kills.deadline)
	logHeld(t, "the reader's kill", readerHeld)
	barrier.OpenOthers(t, readerHeld)
	store.KillReader(t)
	requireHeldAtKill(t, "the reader's kill", readerHeld)
	barrier.Open(t, readerHeld.Server)
	t.Logf("k-no-loss: the insert %s, its reader killed, ended on %s as its query log says: %q", readerHeld.QueryID, readerHeld.Server, barrier.Ended(t, readerHeld, kills.deadline))
	killed.publishRange(t, store, killReaderAt+1, startReaderAt)
	store.StartReader(t)
	kills.awaitRetry(t, barrier, readerHeld)
	for _, server := range servers {
		took, held := kills.await(t, store, killed, server, startReaderAt, time.Now())
		t.Logf("k-no-loss: after the reader's kill %s held seq 1 to %d whole %s after the new reader's start: %s", server, startReaderAt, took, held.describe(startReaderAt))
	}
	barrier.Remove(t)

	killed.publishRange(t, store, startReaderAt+1, killed.n)
	store.SettleBy(t, kills.deadline)
	for _, server := range servers {
		_, held := kills.await(t, store, killed, server, killed.n, time.Now())
		t.Logf("k-no-loss: after the two kills %s holds %s", server, held.describe(killed.n))
	}
	requireReplayed(t, store, servers, killed, "the server's kill", serverHeld)
	requireReplayed(t, store, servers, killed, "the reader's kill", readerHeld)
	requireOwnerKeyed(t, store, servers, kills)

	oneDown := newPhase(t, "k-no-loss one replica down", oneDownBudget)
	batch := newBatch("k-no-loss one replica down", oneDownBatch)
	down = insertingServer(t, store, servers)
	up = other(servers, down)
	store.StopServer(t, down)
	began := time.Now()
	deadline := began.Add(oneDownBound)
	batch.publishAll(t, store)
	if s := batch.within(t, store, up, batch.n, deadline); !s.inTime(batch.n, deadline) {
		t.Fatalf("k-no-loss: with %s stopped, %s did not hold each of the %d messages whole within %s of the first publish: %s\nthe reader's log:\n%s", down, up, batch.n, oneDownBound, s.describe(batch.n), tail(store.ReaderLog(t), 40))
	} else {
		t.Logf("k-no-loss: with %s stopped, %s held each of the %d messages whole %s after the first publish, inside the %s bound: %s", down, up, batch.n, s.at.Sub(began).Round(time.Millisecond), oneDownBound, s.held.describe(batch.n))
	}
	store.StartServer(t, down)
	took, held = oneDown.await(t, store, batch, down, batch.n, time.Now())
	t.Logf("k-no-loss: %s, started again, held them %s after its start: %s", down, took, held.describe(batch.n))
	store.SettleBy(t, oneDown.deadline)

	bothDown := newPhase(t, "k-no-loss both servers down", bothDownBudget)
	batch = newBatch("k-no-loss both servers down", bothDownBatch)
	before := readDurable(t, store)
	if before.pending != 0 || before.ackPending != 0 {
		t.Fatalf("k-no-loss: before both servers stop, the durable holds %d messages unread and %d unacknowledged; the phase before settled", before.pending, before.ackPending)
	}
	for _, server := range servers {
		store.StopServer(t, server)
	}
	batch.publishAll(t, store)
	testwait.Span(t, bothDownSpan, "k-no-loss holds both servers down for 5 minutes: nothing the store does marks an outage's end")
	after := readDurable(t, store)
	if after.floor != before.floor || after.pending+after.ackPending != batch.n {
		t.Errorf("k-no-loss: with both servers stopped for %s the durable's acknowledgement floor moved from %d to %d and it holds %d messages unread and %d unacknowledged; want no acknowledgement and exactly the %d published: the reader acknowledged what it did not store", bothDownSpan, before.floor, after.floor, after.pending, after.ackPending, batch.n)
	} else {
		t.Logf("k-no-loss: after %s with both servers stopped the durable acknowledged none of the %d messages (its floor still %d) and holds exactly them: %d unread, %d unacknowledged", bothDownSpan, batch.n, after.floor, after.pending, after.ackPending)
	}
	for _, server := range servers {
		store.StartServer(t, server)
	}
	store.SettleBy(t, bothDown.deadline)
	for _, server := range servers {
		_, held := bothDown.await(t, store, batch, server, batch.n, time.Now())
		t.Logf("k-no-loss: after both servers started again %s holds %s", server, held.describe(batch.n))
	}
}

func TestNoLossControls(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()
	down, up := servers[1], servers[0]
	store.StopReader(t)
	store.StopServer(t, down)

	newPhase(t, "control: the reader at the stopped replica alone", controlBudget)
	alone := newBatch("control reader at the stopped replica alone", oneDownBatch)
	before := readDurable(t, store)
	logFrom := len(store.ReaderLog(t))
	store.StartReaderAt(t, down)
	began := time.Now()
	deadline := began.Add(oneDownBound)
	alone.publishAll(t, store)
	s := alone.within(t, store, up, alone.n, deadline)
	after := readDurable(t, store)
	stored, err := alone.read(t.Context(), t, store, up)
	if err != nil {
		t.Fatalf("read %s on %s: %v", alone.name, up, err)
	}
	switch readerLog := store.ReaderLog(t)[logFrom:]; {
	case s.inTime(alone.n, deadline):
		t.Errorf("control: with %s stopped and the reader pointed at it alone, the check of one replica down passed: %s", down, s.describe(alone.n))
	case len(stored.copies) != 0 || len(stored.rows) != 0:
		t.Errorf("control: with %s stopped and the reader pointed at it alone, %s holds %s; want none of the %d messages", down, up, stored.describe(alone.n), alone.n)
	case after.floor != before.floor:
		t.Errorf("control: with %s stopped, the reader pointed at it alone moved the durable's acknowledgement floor from %d to %d; want no acknowledgement", down, before.floor, after.floor)
	case !strings.Contains(readerLog, "Failed to connect to sql_insert"):
		t.Errorf("control: the reader pointed at %s alone logged no failure to reach it, so nothing shows it ran against the stopped replica:\n%s", down, tail(readerLog, 40))
	default:
		t.Logf("control: with %s stopped and the reader pointed at it alone, the check of one replica down fails: %s holds none of the %d messages after the %s bound (%s), the durable acknowledged none (its floor still %d), and the reader logged %d failures to reach %s", down, up, alone.n, oneDownBound, s.describe(alone.n), after.floor, strings.Count(readerLog, "Failed to connect to sql_insert"), down)
	}
	store.KillReader(t)

	quorum := newPhase(t, "control: quorum 2 with one replica stopped", controlBudget)
	refused := newBatch("control quorum 2", oneDownBatch)
	errorsBefore := tooFewReplicas(t, store, up)
	logFrom = len(store.ReaderLog(t))
	store.StartReaderOn(t, quorumReaderConfig(t, 2))
	began = time.Now()
	refused.publishAll(t, store)
	logged := testwait.Until(t, "the reader at quorum 2 to log ClickHouse's error 285 three times", func() (int, bool) {
		n := strings.Count(store.ReaderLog(t)[logFrom:], "code: 285")
		return n, n >= 3 || !time.Now().Before(quorum.deadline)
	})
	errorsAfter := tooFewReplicas(t, store, up)
	stored, err = refused.read(t.Context(), t, store, up)
	if err != nil {
		t.Fatalf("read %s on %s: %v", refused.name, up, err)
	}
	switch {
	case logged < 3:
		t.Errorf("control: with %s stopped, the reader at quorum 2 logged ClickHouse's error 285 (code: 285) %d times by the phase's end, want 3:\n%s", down, logged, tail(store.ReaderLog(t)[logFrom:], 40))
	case errorsAfter <= errorsBefore:
		t.Errorf("control: with %s stopped, %s's system.errors counts error 285 %d times after the reader at quorum 2 ran and %d before; want more", down, up, errorsAfter, errorsBefore)
	case len(stored.copies) != 0 || len(stored.rows) != 0:
		t.Errorf("control: with %s stopped, the reader at quorum 2 stored on %s %s; want none", down, up, stored.describe(refused.n))
	default:
		t.Logf("control: with %s stopped, the reader at quorum 2 logged ClickHouse's error 285 (code: 285) %d times in %s, %s's system.errors counts it %d times, %d before, and %s holds none of the %d messages", down, logged, time.Since(began).Round(time.Millisecond), up, errorsAfter, errorsBefore, up, refused.n)
	}
	store.KillReader(t)

	drain := newPhase(t, "control: the shipped reader drains both controls", controlBudget)
	store.StartReader(t)
	for _, batch := range []noLossBatch{alone, refused} {
		took, held := drain.await(t, store, batch, up, batch.n, time.Now())
		t.Logf("control: the shipped reader, started in their place, stored %s on %s within %s: %s", batch.name, up, took, held.describe(batch.n))
	}
	store.StartServer(t, down)
	for _, batch := range []noLossBatch{alone, refused} {
		took, held := drain.await(t, store, batch, down, batch.n, time.Now())
		t.Logf("control: %s, started again, held %s within %s: %s", down, batch.name, took, held.describe(batch.n))
	}
	store.SettleBy(t, drain.deadline)

	lateControl := newPhase(t, "control: the last message after the 60-second bound", controlBudget)
	late := newBatch("control last message after the bound", oneDownBatch)
	began = time.Now()
	deadline = began.Add(oneDownBound)
	late.publishRange(t, store, 1, late.n-1)
	bounded := late.within(t, store, up, late.n, deadline)
	lastAt := time.Now()
	late.publish(t, store, late.n)
	_, held := lateControl.await(t, store, late, up, late.n, began)
	whole := sample{held: held, at: time.Now()}
	switch {
	case !lastAt.After(deadline):
		t.Fatalf("control: the check of the late batch returned at %s, before its bound at %s, without the last message", lastAt.Format(time.RFC3339Nano), deadline.Format(time.RFC3339Nano))
	case bounded.inTime(late.n, deadline) || whole.inTime(late.n, deadline):
		t.Errorf("control: with the last of %d messages published after the %s bound, the check passed: by the bound %s; after it %s", late.n, oneDownBound, bounded.describe(late.n), whole.describe(late.n))
	default:
		t.Logf("control: with the last of %d messages published %s after the %s bound, the check fails: its reads ended at the bound (%s), and a whole read made after it (%s) counts for nothing", late.n, lastAt.Sub(deadline).Round(time.Millisecond), oneDownBound, bounded.describe(late.n), whole.describe(late.n))
	}

	drop := newPhase(t, "control: drop fallback with both servers stopped", controlBudget)
	warm := newBatch("control drop fallback warm-up", 1)
	dropped := newBatch("control drop fallback", bothDownBatch)
	store.StopReader(t)
	store.StartReaderOn(t, dropFallbackReaderConfig(t))
	warm.publishAll(t, store)
	for _, server := range servers {
		took, held := drop.await(t, store, warm, server, warm.n, time.Now())
		t.Logf("control: the reader that falls back to drop stored its warm-up message on %s within %s: %s", server, took, held.describe(warm.n))
	}
	store.SettleBy(t, drop.deadline)
	before = readDurable(t, store)
	for _, server := range servers {
		store.StopServer(t, server)
	}
	dropped.publishAll(t, store)
	store.SettleBy(t, drop.deadline)
	after = readDurable(t, store)
	for _, server := range servers {
		store.StartServer(t, server)
	}
	if advance := after.floor - before.floor; advance != uint64(dropped.n) {
		t.Errorf("control: with both servers stopped, the reader that falls back to drop moved the durable's acknowledgement floor by %d, from %d to %d; want exactly the %d messages published", advance, before.floor, after.floor, dropped.n)
	} else {
		t.Logf("control: with both servers stopped, the reader that falls back to drop moved the durable's acknowledgement floor by exactly the %d messages published, from %d to %d, in %d deliveries", dropped.n, before.floor, after.floor, after.delivered-before.delivered)
	}
	for _, server := range servers {
		gone := testwait.Until(t, server+" to answer a read of the dropped messages", func() (sample, bool) {
			held, err := dropped.read(t.Context(), t, store, server)
			return sample{held: held, at: time.Now(), err: err}, err == nil || !time.Now().Before(drop.deadline)
		})
		if gone.err != nil || len(gone.held.copies) != 0 || len(gone.held.rows) != 0 {
			t.Errorf("control: after both servers started again %s holds %s; want none of the %d messages the reader dropped", server, gone.describe(dropped.n), dropped.n)
			continue
		}
		t.Logf("control: after both servers started again %s holds no row of the %d messages, raw or typed, so the check of the last batch fails on the reader that falls back to drop", server, dropped.n)
	}
}

func tooFewReplicas(t *testing.T, store *telemetrytest.Store, server string) int {
	t.Helper()
	return atoi(t, store.QueryOn(t, server, telemetrytest.Admin, "SELECT toUInt64(sum(value)) FROM system.errors WHERE code = 285"))
}

func quorumReaderConfig(t *testing.T, quorum int) []byte {
	t.Helper()
	config := readerConfig(t)
	output := config["output"].(map[string]any)["sql_insert"].(map[string]any)
	output["dsn"] = output["dsn"].(string) + "&insert_quorum=" + strconv.Itoa(quorum)
	return marshalReaderConfig(t, config)
}

func dropFallbackReaderConfig(t *testing.T) []byte {
	t.Helper()
	config := readerConfig(t)
	config["output"] = map[string]any{"fallback": []any{config["output"], map[string]any{"drop": map[string]any{}}}}
	return marshalReaderConfig(t, config)
}

func readerConfig(t *testing.T) map[string]any {
	t.Helper()
	var config map[string]any
	if err := yaml.Unmarshal(telemetry.ReaderConfig, &config); err != nil {
		t.Fatalf("read the shipped reader's configuration: %v", err)
	}
	return config
}

func marshalReaderConfig(t *testing.T, config map[string]any) []byte {
	t.Helper()
	data, err := yaml.Marshal(config)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func TestTwoReplicaRig(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()
	first := newPhase(t, "rig: one message on two replicas", rigBudget)
	message := newBatch("rig one message", 1)
	began := time.Now()
	message.publish(t, store, 1)
	for _, server := range servers {
		took, held := first.await(t, store, message, server, message.n, began)
		t.Logf("two replicas: one message gives one row on %s within %s: %s", server, took, held.describe(message.n))
	}
	for _, way := range []struct {
		name     string
		takeDown func(t testing.TB, name string)
	}{{"stopped", func(t testing.TB, name string) {
		resume := store.PauseFetches(t, other(servers, name))
		store.StopServer(t, name)
		resume()
	}}, {"killed", store.KillServer}} {
		for _, down := range servers {
			p := newPhase(t, "rig: "+down+" "+way.name, rigBudget)
			up := other(servers, down)
			way.takeDown(t, down)
			if _, err := store.ServerClient(t, down, telemetrytest.Admin).Query(t.Context(), "SELECT 1"); err == nil {
				t.Errorf("control: %s answered a query after it was %s", down, way.name)
			}
			batch := newBatch("rig "+way.name+" "+down, 1)
			began := time.Now()
			deadline := began.Add(oneDownBound)
			batch.publish(t, store, 1)
			s := batch.within(t, store, up, batch.n, deadline)
			if !s.inTime(batch.n, deadline) {
				t.Fatalf("two replicas: with %s %s, %s did not hold the message whole within %s of its publish: %s\nthe reader's log:\n%s", down, way.name, up, oneDownBound, s.describe(batch.n), tail(store.ReaderLog(t), 40))
			}
			t.Logf("two replicas: with %s %s, %s read the message whole %s after its publish: %s", down, way.name, up, s.at.Sub(began).Round(time.Millisecond), s.held.describe(batch.n))
			store.StartServer(t, down)
			took, held := p.await(t, store, batch, down, batch.n, time.Now())
			t.Logf("two replicas: %s, started again, held it within %s: %s", down, took, held.describe(batch.n))
			if way.name == "stopped" {
				requireFetched(t, store, p, down, up)
			}
		}
	}
}

const rigControlStream = "RIG_CONTROL"

func requireFetched(t *testing.T, store *telemetrytest.Store, p phase, down, up string) {
	t.Helper()
	subject := "rig.control." + uuid.NewString()
	row := "stream = '" + rigControlStream + "' AND subject = '" + subject + "'"
	insert := "INSERT INTO events.bus (stream, subject, body) VALUES ('" + rigControlStream + "', '" + subject + "', 'a row no view reads, for " + up + " to fetch from " + down + "')"
	inserting, stopInserting := context.WithDeadline(t.Context(), p.deadline)
	err := store.ServerClient(t, down, telemetrytest.Admin).Exec(inserting, insert)
	stopInserting()
	if err != nil {
		t.Fatalf("control: insert on %s the row %s for %s to fetch, by the phase's end at %s: %v", down, subject, up, p.deadline.Format(time.RFC3339), err)
	}
	inserted := time.Now()
	deadline := inserted.Add(oneDownBound)
	if p.deadline.Before(deadline) {
		deadline = p.deadline
	}
	ctx, cancel := context.WithDeadline(t.Context(), deadline)
	defer cancel()
	count := "SELECT count() FROM events.bus WHERE " + row
	var lastErr error
	fetched := testwait.Until(t, fmt.Sprintf("control: %s to fetch the row %s from %s by %s", up, subject, down, deadline.Format(time.RFC3339)), func() (time.Time, bool) {
		answer, err := store.ServerClient(t, up, telemetrytest.Admin).Query(ctx, count+" FORMAT TabSeparated")
		lastErr = err
		if err == nil && strings.TrimSpace(answer) == "1" {
			return time.Now(), true
		}
		return time.Time{}, !time.Now().Before(deadline)
	})
	if fetched.IsZero() || fetched.After(deadline) {
		show := func(server, query string) string {
			reading, stopReading := context.WithTimeout(t.Context(), 10*time.Second)
			defer stopReading()
			answer, err := store.ServerClient(t, server, telemetrytest.Admin).Query(reading, query+" FORMAT TabSeparated")
			if err != nil {
				return fmt.Sprintf("unread (%v)", err)
			}
			return cmp.Or(strings.TrimSuffix(answer, "\n"), "none")
		}
		t.Fatalf("control: %s did not fetch from %s the row %s by %s, %s after its insert there (the last read's error: %v): %s holds it (part, rows): %s; %s holds %s rows of it; %s's replication queue of events.bus (type, part, source replica, tries, postponements, postpone_reason, last_exception):\n%s",
			up, down, subject, deadline.Format(time.RFC3339Nano), deadline.Sub(inserted).Round(time.Millisecond), lastErr,
			down, show(down, "SELECT _part, count() FROM events.bus WHERE "+row+" GROUP BY _part"),
			up, show(up, count),
			up, show(up, "SELECT type, new_part_name, source_replica, num_tries, num_postponed, postpone_reason, last_exception FROM system.replication_queue WHERE database = 'events' AND table = 'bus'"))
	}
	t.Logf("control: %s fetched from %s the row %s %s after its insert there, so its fetches run again", up, down, subject, fetched.Sub(inserted).Round(time.Millisecond))
}

type ciMessage struct {
	what, subject, msgID, delivery, eventID, md5 string
	stream                                       string
	sequence                                     uint64
}

func (m ciMessage) row() string {
	return strings.Join([]string{m.subject, m.delivery, m.eventID, m.md5}, "\t")
}

func TestNoLossCICases(t *testing.T) {
	store := twoReplicaStore(t)
	servers := store.Servers()
	p := newPhase(t, "k-no-loss CI cases", ciBudget)
	stream, err := store.JS.StreamInfo(testnatsstream.CIStream)
	if err != nil {
		t.Fatal(err)
	}
	window := stream.Config.Duplicates
	if window <= 0 {
		t.Fatalf("the CI stream %s keeps no duplicate window, so no redelivery can come after one", testnatsstream.CIStream)
	}
	cfg := stream.Config
	cfg.Duplicates = time.Second
	stream, err = store.JS.UpdateStream(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	window = stream.Config.Duplicates
	jobID := time.Now().UnixNano() % 1_000_000_000
	job := func(delivery string, installation int) telemetrytest.Publish {
		body := fmt.Sprintf(`{"action":"completed","installation":{"id":%d},"repository":{"full_name":"acme/no-loss"},"workflow_job":{"id":%d,"run_id":9100,"run_attempt":1,"name":"test","workflow_name":"CI","head_branch":"main","head_sha":"0123456789abcdef0123456789abcdef01234567","status":"completed","conclusion":"success","labels":["ubuntu-24.04"],"runner_name":"runner-1","created_at":"2026-12-21T06:00:00Z","started_at":"2026-12-21T06:01:00Z","completed_at":"2026-12-21T06:05:00Z"}}`, installation, jobID)
		return telemetrytest.Publish{Route: "github-ci", Event: json.RawMessage(`"workflow_job"`), Delivery: delivery, Body: json.RawMessage(body), Path: "ci-case/" + delivery}
	}
	publish := func(what string, p telemetrytest.Publish) ciMessage {
		t.Helper()
		messages, err := p.Messages()
		if err != nil || len(messages) != 1 {
			t.Fatalf("%s: %v, %d messages", what, err, len(messages))
		}
		message := messages[0]
		var envelope struct {
			EventID       string `json:"event_id"`
			SourceEventID string `json:"source_event_id"`
			DedupeKey     string `json:"dedupe_key"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil || envelope.SourceEventID == "" || envelope.DedupeKey == "" {
			t.Fatalf("%s: the message is no envelope of a delivery (%v): %s", what, err, message.Data)
		}
		sent := ciMessage{what: what, subject: message.Subject, msgID: bus.ForwardMsgID(envelope.DedupeKey, message.Subject),
			delivery: envelope.SourceEventID, eventID: envelope.EventID, md5: md5Hex(message.Data)}
		ack, err := store.JS.Publish(message.Subject, message.Data, nats.MsgId(sent.msgID))
		if err != nil {
			t.Fatalf("%s: publish on %s: %v", what, message.Subject, err)
		}
		if ack.Duplicate {
			t.Fatalf("%s: the stream took the publish on %s under %s for a duplicate and stored nothing", what, message.Subject, sent.msgID)
		}
		stored, err := store.JS.GetMsg(ack.Stream, ack.Sequence)
		if err != nil {
			t.Fatalf("%s: read back message %d of %s: %v", what, ack.Sequence, ack.Stream, err)
		}
		if stored.Subject != sent.subject || stored.Header.Get(nats.MsgIdHdr) != sent.msgID || !bytes.Equal(stored.Data, message.Data) {
			t.Fatalf("%s: the stream stored message %d of %s on %s under %s=%q, want %s under %q with the bytes published", what, ack.Sequence, ack.Stream, stored.Subject, nats.MsgIdHdr, stored.Header.Get(nats.MsgIdHdr), sent.subject, sent.msgID)
		}
		sent.stream, sent.sequence = ack.Stream, ack.Sequence
		return sent
	}
	first, second := uuid.NewString(), uuid.NewString()
	original := publish("GitHub's delivery", job(first, 1))
	testwait.Span(t, window+100*time.Millisecond, "the CI stream does not signal when a message ID expires")
	redelivery := publish("GitHub's redelivery after the duplicate window", job(first, 1))
	originalData, err := store.JS.GetMsg(original.stream, original.sequence)
	if err != nil {
		t.Fatal(err)
	}
	fanOut := publish("a fan-out copy on a second subject", telemetrytest.Publish{Route: "stored", Subject: strings.TrimSuffix(original.subject, ".workflow_job") + "-fanout.workflow_job", Body: json.RawMessage(originalData.Data), Path: "ci-case/fan-out"})
	secondApp := publish("a second App's delivery", job(second, 2))
	sent := []ciMessage{original, redelivery, fanOut, secondApp}
	for _, m := range sent {
		t.Logf("CI cases: %s: message %d of %s on %s, %s=%s, source_event_id %s, event_id %s", m.what, m.sequence, m.stream, m.subject, nats.MsgIdHdr, m.msgID, m.delivery, m.eventID)
	}
	rows := make([]string, 0, len(sent))
	for _, m := range sent {
		rows = append(rows, m.row())
	}
	slices.Sort(rows)
	want := strings.Join(rows, "\n")
	store.SettleBy(t, p.deadline)
	jobText := strconv.FormatInt(jobID, 10)
	for _, server := range servers {
		var raw, final string
		testwait.Until(t, server+" to hold the job's four messages and its one row", func() (string, bool) {
			raw = store.QueryOn(t, server, telemetrytest.Admin, "SELECT DISTINCT subject, JSONExtractString(body, 'source_event_id'), JSONExtractString(body, 'event_id'), hex(MD5(body)) FROM events.bus WHERE stream = 'ENVOY_CI_EVENTS' AND JSONExtractUInt(JSONExtractString(body, 'payload'), 'workflow_job', 'id') = "+jobText+" ORDER BY 1, 2, 3, 4")
			final = store.QueryOn(t, server, telemetrytest.Admin, "SELECT repository, run_id, run_attempt, job_id, action, delivery_id FROM events.ci_jobs FINAL WHERE repository = 'acme/no-loss' AND job_id = "+jobText)
			return "events.bus:\n" + raw + "\nci_jobs FINAL:\n" + final, raw == want && final != "" || !time.Now().Before(p.deadline)
		})
		if raw != want {
			t.Errorf("CI cases: on %s events.bus holds of the job (subject, source_event_id, event_id, body MD5):\n%s\nwant exactly the four messages published:\n%s", server, raw, want)
		}
		wantRow := "acme/no-loss\t9100\t1\t" + jobText + "\tcompleted\t"
		if final != wantRow+first && final != wantRow+second {
			t.Errorf("CI cases: on %s events.ci_jobs FINAL holds of the job:\n%s\nwant the one row %q followed by the delivery %s or %s", server, final, wantRow, first, second)
		}
		noKey := store.QueryOn(t, server, telemetrytest.Admin, "SELECT count() FROM ("+store.TypedView(t, "ci_jobs")+") WHERE repository = 'acme/no-loss' AND job_id = "+jobText)
		if noKey != "4" {
			t.Errorf("control: keyed on nothing, the typed view counts the job %s times on %s, want 4: one for each message", noKey, server)
		}
		t.Logf("CI cases on %s: a redelivery after the %s duplicate window, a fan-out copy on a second subject and a second App's delivery are exactly the four messages published in events.bus and one row of events.ci_jobs read with FINAL, %q (keyed on nothing, %s rows)", server, window, final, noKey)
	}
}

func md5Hex(data []byte) string {
	sum := md5.Sum(data)
	return strings.ToUpper(hex.EncodeToString(sum[:]))
}

func atoi(t *testing.T, text string) int {
	t.Helper()
	n, err := strconv.Atoi(text)
	if err != nil {
		t.Fatalf("%q is not a count", text)
	}
	return n
}

func tail(text string, n int) string {
	lines := strings.Split(strings.TrimRight(text, "\n"), "\n")
	return strings.Join(lines[max(0, len(lines)-n):], "\n")
}
