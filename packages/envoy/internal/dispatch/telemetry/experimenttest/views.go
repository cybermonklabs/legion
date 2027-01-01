// Package experimenttest gives a test event store stand-ins for the store's two experiment views,
// which another team's store defines and this repository does not hold: two tables a test fills
// with tie and hour rows, and two parameterized views over them that take the views' parameters,
// declare their columns and apply the rules REFERENCE.md lists, so Dispatch's reader can be tested
// against them.
package experimenttest

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
	"github.com/sjawhar/envoy/internal/dispatch/telemetry/telemetrytest"
)

// TiesView and HoursView are the names of the store's two experiment views, which Create makes as
// stand-ins: the sessions tied to the issues of a read, and the built hours of those sessions.
// TiesTable and HoursTable are the tables under them, which WriteTies, WriteHours and
// WriteSessions fill.
const (
	TiesView   = "events.experiment_session_ties_public"
	HoursView  = "events.experiment_session_hours_public"
	TiesTable  = "events.experiment_session_ties_fixture"
	HoursTable = "events.experiment_session_hours_fixture"
)

const (
	issuesParameter    = "{issues:Array(String)}"
	tiesSinceParameter = "{since:DateTime64(9, 'UTC')}"
	tiesUntilParameter = "{until:DateTime64(9, 'UTC')}"
	hourSinceParameter = "{since:DateTime64(3, 'UTC')}"
	hourUntilParameter = "{until:DateTime64(3, 'UTC')}"
	firstIDParameter   = "{first_id:String}"
	endIDParameter     = "{end_id:String}"
	hostParameter      = "{host_filter:String}"
)

const (
	hostFilterArgument  = ", host_filter = " + hostParameter
	hostFilterPredicate = " AND (" + hostParameter + " = '' OR host = " + hostParameter + ")"
)

const tiesTable = "CREATE TABLE IF NOT EXISTS " + TiesTable + ` (
    session_id String,
    host String,
    issue_key String,
    version UInt64,
    worker_role String,
    found_by String,
    started_at DateTime64(9, 'UTC'),
    ended_at Nullable(DateTime64(9, 'UTC')),
    periods Array(Tuple(Int64, Int64))
) ENGINE = ReplicatedMergeTree
ORDER BY (issue_key, host, session_id)
SETTINGS replicated_deduplication_window = 0`

const hoursTable = "CREATE TABLE IF NOT EXISTS " + HoursTable + ` (
    host String,
    session_id String,
    hour_utc DateTime('UTC'),
    open_ms UInt64,
    states Array(Tuple(String, UInt64)),
    tools Array(Tuple(String, UInt64, UInt64)),
    priced_usd Nullable(Float64),
    priced_pusd Nullable(Int64),
    pusd_overflow UInt8,
    model_calls UInt64,
    unpriced UInt64,
    session_batch Int32,
    set_version UInt64,
    tool_version UInt64,
    usage_batch Int32,
    published_at DateTime64(6, 'UTC')
) ENGINE = ReplicatedMergeTree
ORDER BY (hour_utc, session_id, host)
SETTINGS replicated_deduplication_window = 0, index_granularity = 256`

type viewColumn struct{ name, kind, value string }

var tieColumns = []viewColumn{
	{"issue_key", "String", "issue_key"},
	{"host", "String", "host"},
	{"session_id", "String", "session_id"},
	{"worker_role", "String", "worker_role"},
	{"found_by", "String", "found_by"},
	{"started_at", "DateTime64(9, 'UTC')", "started_at"},
	{"ended_at", "Nullable(DateTime64(9, 'UTC'))", "ended_at"},
	{"version", "UInt64", "version"},
	{"periods", "Array(Tuple(from_ms Int64, to_ms Int64))", "arraySort(periods)"},
}

var hourColumns = []viewColumn{
	{"host", "String", "hours.host"},
	{"session_id", "String", "hours.session_id"},
	{"hour_utc", "DateTime('UTC')", "hours.hour_utc"},
	{"issue_key", "String", "ties.issue_key"},
	{"tie_version", "UInt64", "ties.version"},
	{"open_ms", "UInt64", "hours.open_ms"},
	{"states", "Array(Tuple(state String, ms UInt64))", "hours.states"},
	{"tools", "Array(Tuple(class String, ms UInt64, starts UInt64))", "hours.tools"},
	{"priced_usd", "Nullable(Float64)", "hours.priced_usd"},
	{"model_calls", "UInt64", "hours.model_calls"},
	{"unpriced", "UInt64", "hours.unpriced"},
	{"session_batch", "Int32", "hours.session_batch"},
	{"set_version", "UInt64", "hours.set_version"},
	{"tool_version", "UInt64", "hours.tool_version"},
	{"usage_batch", "Int32", "hours.usage_batch"},
	{"published_at", "DateTime64(6, 'UTC')", "hours.published_at"},
	// The store appends its two exact cost columns after the others, in this order.
	{"priced_pusd", "Nullable(Int64)", "hours.priced_pusd"},
	{"pusd_overflow", "UInt8", "hours.pusd_overflow"},
}

func tiesSource(hostPredicate string) string {
	return `FROM (
    WITH
        (SELECT groupArray((issue_key, host, session_id, worker_role, found_by, started_at, ended_at, version, periods))
         FROM ` + TiesTable + `
         WHERE issue_key IN ` + issuesParameter + hostPredicate + `
             AND splitByChar('-', issue_key)[1] IN (SELECT project_key FROM events.public_projects)
             AND ` + onPage("session_id") + `
             AND ` + tiesSinceParameter + ` < ` + tiesUntilParameter + `
             AND started_at < ` + tiesUntilParameter + `
             AND ifNull(ended_at, started_at) >= ` + tiesSinceParameter + `) AS page,
        readable AS (
            SELECT row.1 AS issue_key, row.2 AS host, row.3 AS session_id, row.4 AS worker_role, row.5 AS found_by,
                row.6 AS started_at, row.7 AS ended_at, row.8 AS version, row.9 AS periods
            FROM (SELECT arrayJoin(page) AS row)
        )
    SELECT * FROM readable
    WHERE (host, session_id) NOT IN (
        SELECT host, session_id
        FROM ` + TiesTable + `
        WHERE ` + onPage("session_id") + hostPredicate + `
            AND session_id IN (SELECT session_id FROM readable)
        GROUP BY host, session_id
        HAVING count() > 1
    )
)`
}

func hoursSource(hostArgument string) string {
	keptTies := TiesView + "(issues = " + issuesParameter + ", since = " + hourSinceParameter + ", until = " + hourUntilParameter +
		", first_id = " + firstIDParameter + ", end_id = " + endIDParameter + hostArgument + ")"
	return "FROM " + HoursTable + ` AS hours
INNER JOIN (SELECT host, session_id, issue_key, version FROM ` + keptTies + `) AS ties
    ON hours.host = ties.host AND hours.session_id = ties.session_id
WHERE hours.hour_utc < ` + hourUntilParameter + `
    AND hours.hour_utc > ` + hourSinceParameter + ` - INTERVAL 1 HOUR
    AND ` + onPage("hours.session_id") + `
    AND (hours.session_id, hours.host) IN (SELECT session_id, host FROM ` + keptTies + `)`
}

func onPage(sessionID string) string {
	return sessionID + " >= " + firstIDParameter + " AND (" + endIDParameter + " = '' OR " + sessionID + " < " + endIDParameter + ")"
}

func viewStatement(name string, columns []viewColumn, named bool, source string) string {
	declared := make([]string, len(columns))
	selected := make([]string, len(columns))
	for i, column := range columns {
		declared[i] = column.name + " " + column.kind
		value := column.value
		if named && strings.Contains(column.kind, "Tuple(") {
			value = "CAST(" + value + " AS " + column.kind + ")"
		}
		selected[i] = value + " AS " + column.name
	}
	return "CREATE OR REPLACE VIEW " + name + " (\n    " + strings.Join(declared, ",\n    ") + "\n)\n" +
		"DEFINER = CURRENT_USER SQL SECURITY DEFINER AS\nSELECT " + strings.Join(selected, ",\n    ") + "\n" + source
}

func create(t testing.TB, store *telemetrytest.Store, named bool) {
	t.Helper()
	for _, statement := range []string{
		tiesTable,
		hoursTable,
		viewStatement(TiesView, tieColumns, named, tiesSource(hostFilterPredicate)),
		viewStatement(HoursView, hourColumns, named, hoursSource(hostFilterArgument)),
		"GRANT ON CLUSTER events SELECT ON " + TiesView + ", SELECT ON " + HoursView + " TO " + telemetry.RoleDispatchReader,
	} {
		exec(t, store, statement)
	}
}

// Create makes on store, as the login the migrations run as, the two tables a test fills and the
// two stand-in views over them, and grants Dispatch's read role SELECT on the two views and on
// nothing else. The views answer each tuple column with unnamed elements, as the store's own views
// do, so a JSON format writes each tuple as an array. A table that already exists keeps its rows,
// so Create after CreateNamedTuples changes the views' tuple form alone. By default the views
// return whole overlapping hours and uncut tie periods. UseTimedCalls lets a test check exact
// bounds against timestamped model and tool calls.
func Create(t testing.TB, store *telemetrytest.Store) {
	t.Helper()
	create(t, store, false)
}

var tieScopeBinding = viewColumn{"scope_binding", "String", "concat(issue_key, ':', host, ':', session_id)"}

var hourScopeBinding = viewColumn{"scope_binding", "String", "concat(ties.issue_key, ':', hours.host, ':', hours.session_id)"}

var hourCoverage = viewColumn{"coverage", "String", "multiIf(hours.published_at <= greatest(" + tiesSinceParameter + ", hours.hour_utc), 'none', " +
	"hours.published_at >= least(" + tiesUntilParameter + ", hours.hour_utc + INTERVAL 1 HOUR), 'full', 'partial')"}

func creditedTieColumns(partial, full string) []viewColumn {
	return append(slices.Clone(tieColumns),
		viewColumn{"unattributed_overlap", "UInt8", "toUInt8(session_id IN (" + quote(partial) + ", " + quote(full) + "))"},
		viewColumn{"fully_unattributed", "UInt8", "toUInt8(session_id = " + quote(full) + ")"},
		tieScopeBinding,
	)
}

// UseUnattributedOverlap gives the fixture the Store's credited measurements schema.
// The hour rows supply only the measurements of the periods still attributed.
func UseUnattributedOverlap(t testing.TB, store *telemetrytest.Store, partial, full string) {
	t.Helper()
	ties := creditedTieColumns(partial, full)
	hours := append(slices.Clone(hourColumns),
		viewColumn{"attributed_hour", "UInt8", "toUInt8(1)"},
		hourCoverage,
		viewColumn{"duration_precise", "UInt8", "toUInt8(1)"},
		hourScopeBinding,
		viewColumn{"measurement_binding", "String", "concat(hours.host, ':', hours.session_id, ':', toString(hours.hour_utc))"},
	)
	exec(t, store, viewStatement(TiesView, ties, false, tiesSource(hostFilterPredicate)))
	source := strings.ReplaceAll(hoursSource(hostFilterArgument), "DateTime64(3, 'UTC')", "DateTime64(9, 'UTC')")
	exec(t, store, viewStatement(HoursView, hours, false, source))
}

// UseExactPeriodsUnknown gives the exact ties view of UseExactViews, with no credited sessions,
// the Store's periods_unknown column: no_covering_build for each session named and empty for every
// other.
func UseExactPeriodsUnknown(t testing.TB, store *telemetrytest.Store, sessions ...string) {
	t.Helper()
	quoted := make([]string, len(sessions))
	for i, session := range sessions {
		quoted[i] = quote(session)
	}
	unknown := viewColumn{"periods_unknown", "String", "if(session_id IN (" + strings.Join(quoted, ", ") + "), 'no_covering_build', '')"}
	exec(t, store, viewStatement("events.experiment_session_ties_exact_public", append(slices.Clone(tieColumns), tieScopeBinding, unknown),
		false, tiesSource(hostFilterPredicate)))
}

// CreditedHourFixture identifies the synthetic hours to exclude and to mark as imprecise.
type CreditedHourFixture struct {
	Unattributed, Imprecise time.Time
}

// UseExactViews adds the exact projections to a Store set up by Create.
// Non-nil credited hours upgrade both hours views. Partial and full session IDs upgrade
// both ties views independently of the hours views.
func UseExactViews(t testing.TB, store *telemetrytest.Store, partial, full string, credited *CreditedHourFixture) {
	t.Helper()
	const exactTiesView = "events.experiment_session_ties_exact_public"
	const exactHoursView = "events.experiment_session_hours_exact_public"
	exactTies := append(slices.Clone(tieColumns), tieScopeBinding)
	tieSource := tiesSource(hostFilterPredicate)
	if partial != "" || full != "" {
		exactTies = creditedTieColumns(partial, full)
		exec(t, store, viewStatement(TiesView, exactTies, false, tieSource))
	}
	exec(t, store, viewStatement(exactTiesView, exactTies, false, tieSource))

	exactHours := []viewColumn{
		{"issue_key", "String", "ties.issue_key"},
		{"host", "String", "hours.host"},
		{"session_id", "String", "hours.session_id"},
		hourScopeBinding,
		{"hour_utc", "DateTime('UTC')", "hours.hour_utc"},
		hourCoverage,
		{"published_at", "DateTime64(6, 'UTC')", "hours.published_at"},
	}
	hourSource := strings.ReplaceAll(hoursSource(hostFilterArgument), "DateTime64(3, 'UTC')", "DateTime64(9, 'UTC')")
	if credited != nil {
		except := func(at time.Time) string {
			return "toUInt8(hours.hour_utc != " + storeTime(at, 0, secondLayout) + ")"
		}
		attributed := viewColumn{"attributed_hour", "UInt8", except(credited.Unattributed)}
		binding := viewColumn{"measurement_binding", "String", "concat(hours.session_id, '/', toString(hours.set_version))"}
		heldHours := append(slices.Clone(hourColumns), hourScopeBinding, hourCoverage, attributed, binding,
			viewColumn{"duration_precise", "UInt8", except(credited.Imprecise)})
		exec(t, store, viewStatement(HoursView, heldHours, false, hourSource))
		exactHours = append(exactHours, attributed, binding)
	}
	exec(t, store, viewStatement(exactHoursView, exactHours, false, hourSource))
	exec(t, store, "GRANT ON CLUSTER events SELECT ON "+exactTiesView+", SELECT ON "+exactHoursView+" TO "+telemetry.RoleDispatchReader)
}

// UseLegacyViews replaces the two stand-ins with five-parameter views over their existing rows.
// It keeps the read grants and uses the default hour and tuple forms.
func UseLegacyViews(t testing.TB, store *telemetrytest.Store) {
	t.Helper()
	exec(t, store, viewStatement(TiesView, tieColumns, false, tiesSource("")))
	exec(t, store, viewStatement(HoursView, hourColumns, false, hoursSource("")))
}

// UseTimedCalls makes the hours view derive cost and tool time from synthetic calls in each
// fixture hour. Each call belongs to one fixture hour. The view follows the store's rule
// (HourPUSD's): a call marked NoCost is unpriced, counts in unpriced and adds 0 to priced_usd. A
// call whose cost is NaN or infinite is priced but has no price: it does not count in unpriced,
// it makes priced_usd, the Float64 sum of the calls' costs, a NaN or an infinity, and it makes
// priced_pusd NULL, never the sum of the other calls. A priced call whose pico-dollars reach 2^63,
// or an hour whose exact sum passes 2^63 - 1, gives priced_pusd NULL and pusd_overflow 1, never the
// sum of the calls that fit. Each range check is on the Float64 y or the Int128 sum, before any
// cast to Int64.
func UseTimedCalls(t testing.TB, store *telemetrytest.Store) {
	t.Helper()
	exec(t, store, "ALTER TABLE "+HoursTable+`
    ADD COLUMN model_facts Array(Tuple(DateTime64(3, 'UTC'), Float64, UInt8)),
    ADD COLUMN tool_facts Array(Tuple(String, DateTime64(3, 'UTC'), DateTime64(3, 'UTC')))`)
	models := "arrayFilter(call -> call.1 >= " + hourSinceParameter + " AND call.1 < " + hourUntilParameter + ", hours.model_facts)"
	tools := "arrayFilter(call -> call.2 < " + hourUntilParameter + " AND call.3 > " + hourSinceParameter + ", hours.tool_facts)"
	duration := "dateDiff('millisecond', greatest(call.2, " + hourSinceParameter + "), least(call.3, " + hourUntilParameter + "))"
	// greatest(nan, 0.) is 0, so a price is tested for isFinite before it is clamped.
	priced := "arrayMap(call -> call.2, arrayFilter(call -> call.3 = 0 AND isFinite(call.2), " + models + "))"
	nonFinite := "arrayExists(call -> call.3 = 0 AND NOT isFinite(call.2), " + models + ")"
	ys := "arrayMap(usd -> greatest(usd, 0.) * 1e12, " + priced + ")"
	// The store's per-call rule, PicoUSD's: ClickHouse's round is half to even, and floor(y + 0.5)
	// is wrong near 0.5 and past 2^52, so the half is added from the fraction floor leaves. The
	// picos are summed as Int128, so the sum cannot wrap before it is compared.
	picos := "arrayMap(y -> toInt128(floor(y)) + toInt128((y - floor(y)) >= 0.5), arrayFilter(y -> y < exp2(63), " + ys + "))"
	overflow := "(arrayExists(y -> y >= exp2(63), " + ys + ") OR arraySum(" + picos + ") > 9223372036854775807)"
	unpriced := "arrayCount(call -> call.3 != 0, " + models + ")"
	columns := slices.Clone(hourColumns)
	for i := range columns {
		switch columns[i].name {
		case "priced_usd":
			// The calls' costs added in order from 0, a call with no cost as 0.
			columns[i].value = "if(" + unpriced + " = length(" + models + "), NULL, " +
				"arrayFold((sum, call) -> sum + if(call.3 != 0, 0., call.2), " + models + ", toFloat64(0)))"
		case "priced_pusd":
			columns[i].value = "if(empty(" + priced + ") OR " + nonFinite + " OR " + overflow + ", NULL, toInt64(arraySum(" + picos + ")))"
		case "pusd_overflow":
			columns[i].value = "toUInt8(" + overflow + ")"
		case "model_calls":
			columns[i].value = "length(" + models + ")"
		case "unpriced":
			columns[i].value = "toUInt64(" + unpriced + ")"
		case "tools":
			columns[i].value = "arrayMap(call -> (call.1, toUInt64(" + duration + "), toUInt64(call.2 >= " + hourSinceParameter + ")), " + tools + ")"
		}
	}
	exec(t, store, viewStatement(HoursView, columns, false, hoursSource(hostFilterArgument)))
}

// CreateNamedTuples does what Create does, but its views answer each tuple column with the element
// names the view declares, so a JSON format writes each tuple as an object.
func CreateNamedTuples(t testing.TB, store *telemetrytest.Store) {
	t.Helper()
	create(t, store, true)
}

// Public marks each of projects public in the store's projects-visibility snapshot, which the
// stand-in views read: it stores a snapshot row of each (telemetry.StoreSnapshot) at the event id
// 0, as Dispatch's boot does for a project whose visibility no event states, so the row of any
// visibility event the store holds of the project outranks it. No project is no insert.
func Public(t testing.TB, store *telemetrytest.Store, projects ...string) {
	t.Helper()
	visibilities := make([]telemetry.Visibility, len(projects))
	for i, project := range projects {
		visibilities[i] = telemetry.Visibility{Project: project, Visibility: model.ProjectPublic}
	}
	if err := telemetry.StoreSnapshot(t.Context(), store.Client(telemetrytest.Schema), visibilities); err != nil {
		t.Fatalf("mark the projects %v public: %v", projects, err)
	}
}
