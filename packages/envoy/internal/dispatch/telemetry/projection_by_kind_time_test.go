package telemetry_test

import (
	"strconv"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/telemetry/telemetrytest"
)

// closedPullRequestRead is INFRA-9398's read of the pull requests merged in a window, through the
// view legion_reader reads GitHub's lane by: each closed pull request delivered since the window's
// start, with its latest merged_at inside the window, from the payload alone in the aggregate.
const closedPullRequestRead = `WITH toDateTime64('2026-11-22 00:00:00', 3, 'UTC') AS since,
    toDateTime64('2026-12-22 00:00:00', 3, 'UTC') AS until,
    parseDateTime64BestEffortOrNull(JSONExtractString(payload, 'merged_at'), 3, 'UTC') AS mt
SELECT repository, number, maxOrNullIf(mt, mt >= since AND mt < until) AS merged_at
FROM events.github_deliveries_public
WHERE kind = 'pr' AND action = 'closed' AND received_at >= since
GROUP BY repository, number
HAVING isNotNull(merged_at)
ORDER BY repository, number`

// kindTimeDeliveries fills events.github_deliveries with 160,000 deliveries, as INFRA-9398's
// measure held: 32,000 received in the read's window (from 2026-11-22) and 128,000 before it, a
// third of each of a private project's repository (acme/private) and the rest of a public
// project's (acme/public). The kinds take turns (pr, review, comment, checks, push), a pull
// request's action takes turns among opened, closed, synchronize and labeled, every other closed
// pull request is merged at the time it was received, and each payload carries a body of 1,000
// bytes, as a pull request's does.
const kindTimeDeliveries = `INSERT INTO events.github_deliveries
    (fact_key, delivery_id, event_id, repository, kind, action, number, received_at, payload, subject, project_key, written_at)
SELECT concat('github.d', toString(n)), concat('d', toString(n)), concat('e', toString(n)), repository, kind, action, pull_number,
    received_at,
    concat('{"kind":"', kind, '","action":"', action, '","repo":"', repository, '","number":"', toString(pull_number), '"',
        if(merged, concat(',"merged":"true","merged_at":"', formatDateTime(received_at, '%Y-%m-%dT%H:%i:%SZ', 'UTC'), '"'), ''),
        ',"body":"', repeat('x', 1000), '"}'),
    concat('notifications.github.acme.', splitByChar('/', repository)[2], '.', kind),
    '', now64(3, 'UTC')
FROM (
    SELECT n,
        if(n % 3 = 0, 'acme/private', 'acme/public') AS repository,
        ['pr', 'review', 'comment', 'checks', 'push'][n % 5 + 1] AS kind,
        if(kind = 'pr', ['opened', 'closed', 'synchronize', 'labeled'][intDiv(n, 5) % 4 + 1], 'created') AS action,
        n % 4000 + 1 AS pull_number,
        if(n < 32000, toDateTime64('2026-11-22 00:00:00', 3, 'UTC') + toIntervalSecond(n * 80),
            toDateTime64('2026-11-21 23:59:00', 3, 'UTC') - toIntervalSecond((n - 32000) * 60)) AS received_at,
        kind = 'pr' AND action = 'closed' AND intDiv(n, 20) % 2 = 0 AS merged
    FROM (SELECT number AS n FROM numbers(160000))
)`

// projectionRead is a read of query as login, with the projections on or off
// (optimize_use_projections): its answer, the rows and bytes system.query_log says it read, and,
// from its plan (EXPLAIN indexes = 1, projections = 1), the step that reads the table (its name
// says the projection it reads, if any) and the granules that step reads of those it holds.
// system.query_log's projections, and force_optimize_projection_name, name no projection a read
// through a view uses on ClickHouse 26.8, so the plan says which it reads.
type projectionRead struct {
	answer             string
	rows, bytes        int
	reads, granules    string
	explained, setting string
}

func readWithProjections(t *testing.T, store *telemetrytest.Store, login telemetry.Login, query string, use bool) projectionRead {
	t.Helper()
	comment := "by-kind-time-" + uuid.NewString()
	setting := "optimize_use_projections = 1"
	if !use {
		setting = "optimize_use_projections = 0"
	}
	answer := store.Query(t, login, query+" SETTINGS log_comment = '"+comment+"', "+setting)
	if err := store.Client(telemetrytest.Admin).Exec(t.Context(), "SYSTEM FLUSH LOGS"); err != nil {
		t.Fatal(err)
	}
	logged := store.Query(t, telemetrytest.Admin, "SELECT read_rows, read_bytes FROM system.query_log WHERE log_comment = '"+comment+"' AND type = 'QueryFinish'")
	fields := strings.Split(logged, "\t")
	if len(fields) != 2 {
		t.Fatalf("system.query_log of the read answered %q, want one finished read", logged)
	}
	rows, err := strconv.Atoi(fields[0])
	if err != nil {
		t.Fatal(err)
	}
	bytes, err := strconv.Atoi(fields[1])
	if err != nil {
		t.Fatal(err)
	}
	read := projectionRead{answer: answer, rows: rows, bytes: bytes, setting: setting}
	read.explained = store.Query(t, login, "EXPLAIN indexes = 1, projections = 1 "+query+" SETTINGS "+setting)
	for line := range strings.Lines(read.explained) {
		line = strings.TrimSpace(line)
		if _, step, ok := strings.Cut(line, "ReadFromMergeTree "); ok {
			read.reads = step
		}
		if granules, ok := strings.CutPrefix(line, "Granules: "); ok && strings.Contains(granules, "/") {
			read.granules = granules
		}
	}
	return read
}

// INFRA-9398's read of the pull requests merged in a window reads its rows from
// events.github_deliveries' projection by_kind_time, which holds them ordered by (repository, kind,
// received_at): through events.github_deliveries_public it reads fewer granules, rows and bytes than
// the same read of the table's own order, with the same answer, and legion_reader reads it the
// same way and none of the private repository's rows. Control: the same read with the projections
// off (optimize_use_projections = 0) reads the table in its own order. The store holds
// kindTimeDeliveries, inserted in one block, so its part has the projection from its insert. The
// migration's statements run again over what they made. The store runs on 2 GiB, with
// a room of 512 MiB in /dev/shm (//bazel/clickhouse:server_volume_timeline): the insert of one block
// went past the 819 MiB cap of a 1 GiB server in CI (runs 51085437231 and 51155846925), and
// ClickHouse refuses it where 398 MiB are not free.
func TestAClosedPullRequestReadReadsTheKindTimeProjection(t *testing.T) {
	store := migratedStoreWith(t, telemetrytest.EnvOptions())
	ctx := t.Context()
	if err := telemetry.StoreSnapshot(ctx, store.Client(telemetrytest.Schema), []telemetry.Visibility{
		{Project: "PV", Visibility: model.ProjectPrivate, EventID: 2, Repositories: []string{"acme/private"}},
		{Project: "PB", Visibility: model.ProjectPublic, EventID: 1, Repositories: []string{"acme/public"}},
	}); err != nil {
		t.Fatalf("store the snapshot of PV and PB: %v", err)
	}
	if err := store.Client(telemetrytest.Admin).Exec(ctx, kindTimeDeliveries); err != nil {
		t.Fatalf("fill events.github_deliveries: %v", err)
	}
	if stored := store.Query(t, telemetrytest.Admin, "SELECT count(), countIf(received_at >= '2026-11-22 00:00:00') FROM events.github_deliveries"); stored != "160000\t32000" {
		t.Fatalf("events.github_deliveries holds %q deliveries and in-window deliveries, want 160000 and 32000", stored)
	}
	text, err := telemetry.SchemaFiles.ReadFile("schema/20261222150031_github_deliveries_by_kind_time.up.sql")
	if err != nil {
		t.Fatal(err)
	}
	for statement := range strings.SplitSeq(string(text), ";\n") {
		if strings.TrimSpace(statement) == "" {
			continue
		}
		if err := store.Client(telemetrytest.Schema).Exec(ctx, statement); err != nil {
			t.Fatalf("the migration's statement run again over what it made: %v", err)
		}
	}
	t.Logf("the table's parts take %s bytes on disk, their projections %s of them",
		store.Query(t, telemetrytest.Admin, "SELECT sum(bytes_on_disk) FROM system.parts WHERE database = 'events' AND table = 'github_deliveries' AND active"),
		store.Query(t, telemetrytest.Admin, "SELECT sum(bytes_on_disk) FROM system.projection_parts WHERE database = 'events' AND table = 'github_deliveries' AND active"))

	projected := readWithProjections(t, store, telemetrytest.Admin, closedPullRequestRead, true)
	control := readWithProjections(t, store, telemetrytest.Admin, closedPullRequestRead, false)
	reader := readWithProjections(t, store, telemetrytest.Reader, closedPullRequestRead, true)
	for _, each := range []struct {
		name string
		read projectionRead
	}{{"admin", projected}, {"control, admin", control}, {"legion_reader", reader}} {
		t.Logf("%s, %s: reads %s, granules %s, %d rows, %d bytes", each.name, each.read.setting, each.read.reads, each.read.granules, each.read.rows, each.read.bytes)
	}
	t.Logf("legion_reader's plan:\n%s", reader.explained)

	// The window's merged pull requests are the deliveries n = 40i + 5 for i from 0 to 799, of 100
	// numbers ((n mod 4000) + 1), each number of both repositories.
	merged := strings.Count(control.answer, "\n") + 1
	if control.answer == "" || merged != 100 {
		t.Fatalf("control: the read without the projection answers %d merged pull requests, want 100, the public repository's merged in the window", merged)
	}
	if strings.Contains(control.answer, "acme/private") {
		t.Errorf("control: the read answers a row of the private repository acme/private")
	}
	if private := store.Query(t, telemetrytest.Admin, "SELECT uniqExact(number) FROM events.github_deliveries "+
		"WHERE repository = 'acme/private' AND kind = 'pr' AND action = 'closed' AND received_at >= '2026-11-22 00:00:00' AND JSONHas(payload, 'merged_at')"); private != "100" {
		t.Errorf("events.github_deliveries holds merged pull requests of %s numbers of acme/private in the window, want 100, so the private check reads none", private)
	}
	if strings.Contains(control.reads, "by_kind_time") {
		t.Errorf("control: the read with the projections off reads %s", control.reads)
	}
	for _, each := range []struct {
		name string
		read projectionRead
	}{{"admin", projected}, {"legion_reader", reader}} {
		if each.read.answer != control.answer {
			t.Errorf("%s's read with the projection answers otherwise than the control:\n%s\nwant:\n%s", each.name, each.read.answer, control.answer)
		}
		if each.read.reads != "(by_kind_time)" {
			t.Errorf("%s's read reads %q, not the projection (by_kind_time)", each.name, each.read.reads)
		}
		if each.read.rows*2 > control.rows || each.read.bytes*2 > control.bytes {
			t.Errorf("%s's read with the projection read %d rows and %d bytes, want at most half the control's %d rows and %d bytes",
				each.name, each.read.rows, each.read.bytes, control.rows, control.bytes)
		}
	}
}
