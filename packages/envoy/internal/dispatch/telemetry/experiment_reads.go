package telemetry

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
)

const (
	experimentTiesView       = "events.experiment_session_ties_public"
	experimentHoursView      = "events.experiment_session_hours_public"
	experimentExactTiesView  = "events.experiment_session_ties_exact_public"
	experimentExactHoursView = "events.experiment_session_hours_exact_public"
)

// ExperimentPageRank is the rank the key-discovery read splits the distinct session ids at: the ids
// at ranks ExperimentPageRank + 1, 2 * ExperimentPageRank + 1 and so on bound the pages, so a page
// holds the sessions of at most ExperimentPageRank ids.
const ExperimentPageRank = 12000

// DispatchReaderRowLimit is the most rows one read as the role legion_dispatch_reader may answer:
// the role's max_result_rows, with result_overflow_mode 'throw', so a read past it fails whole.
const DispatchReaderRowLimit = 100000

const experimentIssueArgument = "(issues = {issues:Array(String)}, "

const experimentPageArguments = "first_id = {first_id:String}, end_id = {end_id:String}, host_filter = {host_filter:String})"

const experimentSince = "{since:DateTime64(3, 'UTC')}"

const experimentUntil = "{until:DateTime64(3, 'UTC')}"

const experimentHoursArguments = experimentIssueArgument + "since = " + experimentSince + ", until = " + experimentUntil + ", " + experimentPageArguments

const experimentTieArguments = experimentIssueArgument + "since = {since:DateTime64(9, 'UTC')}, until = {until:DateTime64(9, 'UTC')}, " + experimentPageArguments

const experimentEdgeArguments = experimentIssueArgument + "since = {edge_since:DateTime64(3, 'UTC')}, until = " + experimentSince + ", " + experimentPageArguments

const experimentScoped = ")\n" + experimentScopeFilter

const experimentScopeFilter = "WHERE project = {project:String} AND has({visible:Array(String)}, project)" +
	" AND ({host_filter:String} = '' OR host = {host_filter:String})"

const experimentScopedTies = "(SELECT *, splitByChar('-', issue_key)[1] AS project\nFROM " + experimentTiesView + experimentTieArguments + experimentScoped

const experimentScopedExactTies = "(SELECT *, splitByChar('-', issue_key)[1] AS project\nFROM " + experimentExactTiesView + experimentTieArguments + experimentScoped

const experimentExactHourFields = "issue_key, host, session_id, scope_binding, hour_utc, coverage, published_at"

const experimentOptionalMeasurementMarker = ", COLUMNS('^measurement_binding$')"
const experimentAggregatedMeasurementMarker = experimentOptionalMeasurementMarker + " APPLY(max)"
const experimentSelectedMeasurementMarker = ", COLUMNS('^max[(]measurement_binding[)]$')"
const experimentMeasurementBeforeTies = "credited measurements need credited session ties"

const experimentScopedExactHours = "(SELECT " + experimentExactHourFields + experimentOptionalMeasurementMarker + ", " +
	"splitByChar('-', issue_key)[1] AS project\nFROM " + experimentExactHoursView + experimentTieArguments + experimentScoped

// experimentNullPUSDHour marks an hour whose priced_pusd is NULL with no pusd_overflow and more
// model calls than unpriced. It is computed on the view's own columns, in the rows the sums read,
// because the sums' aliases of the same names hide those columns there.
const experimentNullPUSDHour = "toUInt8(pusd_overflow = 0 AND priced_pusd IS NULL AND model_calls > unpriced) AS null_pusd_hour"

const experimentScopedHours = "(SELECT *, splitByChar('-', issue_key)[1] AS project, " + experimentNullPUSDHour + "\nFROM " + experimentHoursView + experimentHoursArguments + experimentScoped

const experimentScopedCreditedExactHours = "(SELECT " + experimentExactHourFields + ", attributed_hour, measurement_binding, " +
	"splitByChar('-', issue_key)[1] AS project\nFROM " + experimentExactHoursView + experimentTieArguments + experimentScoped

const experimentScopedCreditedHeldHours = "(SELECT host, session_id, issue_key, tie_version, scope_binding, hour_utc, " +
	"states, tools, open_ms, priced_usd, priced_pusd, pusd_overflow, model_calls, unpriced, published_at, coverage, attributed_hour, measurement_binding, duration_precise, " +
	"splitByChar('-', issue_key)[1] AS project, " + experimentNullPUSDHour + "\nFROM " + experimentHoursView + experimentTieArguments + ") AS held_rows\n" + experimentScopeFilter

const experimentDistinctIDs = "(SELECT DISTINCT session_id\nFROM " + experimentScopedTies + ")"
const experimentDistinctExactIDs = "(SELECT DISTINCT session_id\nFROM " + experimentScopedExactTies + ")"

const experimentBoundsStart = "SELECT session_id\nFROM (SELECT session_id, row_number() OVER (ORDER BY session_id) AS rank\nFROM "
const experimentBoundsEnd = ")\nWHERE rank > 1 AND (rank - 1) % {rank:UInt64} = 0\nORDER BY session_id"
const experimentBoundsStatement = experimentBoundsStart + experimentDistinctIDs + experimentBoundsEnd
const experimentExactBoundsStatement = experimentBoundsStart + experimentDistinctExactIDs + experimentBoundsEnd

const experimentMidpointStart = "SELECT ids, session_id\nFROM (SELECT session_id, row_number() OVER (ORDER BY session_id) AS rank, count() OVER () AS ids\nFROM "
const experimentMidpointEnd = ")\nWHERE rank = intDiv(ids, 2) + 1"
const experimentMidpointStatement = experimentMidpointStart + experimentDistinctIDs + experimentMidpointEnd
const experimentExactMidpointStatement = experimentMidpointStart + experimentDistinctExactIDs + experimentMidpointEnd

const experimentTieFields = "SELECT session_id, host, issue_key, version, worker_role, found_by, started_at, ended_at, periods"
const experimentTieOverlapFields = ", COLUMNS('^unattributed_overlap$'), COLUMNS('^fully_unattributed$')"
const experimentTieOrder = "\nORDER BY session_id, host"
const experimentTiesStatement = experimentTieFields + ", COLUMNS('^scope_binding$')" + experimentTieOverlapFields +
	"\nFROM " + experimentScopedTies + experimentTieOrder
const experimentExactTiesStatement = experimentTieFields + ", scope_binding, COLUMNS('^periods_unknown$')" + experimentTieOverlapFields +
	"\nFROM " + experimentScopedExactTies + experimentTieOrder
const experimentExactTieBindingsStatement = "SELECT issue_key, host, session_id, scope_binding, version" +
	experimentTieOverlapFields + "\nFROM " + experimentScopedExactTies

const experimentExactHoursStatement = "SELECT issue_key, host, session_id, scope_binding, " +
	"uniqExact(hour_utc) AS hours, uniqExactIf(hour_utc, coverage != 'none') AS observed_hours, max(published_at) AS published_at" +
	experimentAggregatedMeasurementMarker + "\nFROM " + experimentScopedExactHours + "\nGROUP BY issue_key, host, session_id, scope_binding"

const experimentMeasurementBindings = ", arraySort(groupArray(measurement_binding)) AS measurement_bindings"

const experimentCreditedHoursStatement = "SELECT issue_key, host, session_id, scope_binding, " +
	"uniqExact(hour_utc) AS hours, uniqExactIf(hour_utc, coverage != 'none') AS observed_hours, max(published_at) AS published_at" +
	experimentMeasurementBindings + "\nFROM " + experimentScopedCreditedExactHours + " AND attributed_hour = 1" +
	"\nGROUP BY issue_key, host, session_id, scope_binding"

const experimentSumsHeader = "SELECT host, session_id, issue_key, tie_version, hours, first_hour, last_hour, unmeasured, open_ms,\n" +
	"tupleElement(state_sums, 1) AS state_names, tupleElement(state_sums, 2) AS state_ms,\n" +
	"tupleElement(tool_sums, 1) AS tool_names, tupleElement(tool_sums, 2) AS tool_ms, tupleElement(tool_sums, 3) AS tool_starts,\n" +
	"priced_pusd, pusd_overflow, nonfinite_hours, null_pusd_hours, model_calls, unpriced, published_at"

const experimentSumsGroup = "\nFROM (SELECT host, session_id, issue_key, tie_version, " +
	"min(hour_utc) AS first_hour, max(hour_utc) AS last_hour, "

// experimentMetricSums sums priced_pusd as Int128, so no sum of Int64 subtotals can wrap, and
// keeps whether any hour has pusd_overflow: that hour's priced_pusd is NULL, so the sum leaves it
// out, and only the flag says the cost is not known. nonfinite_hours counts the hours whose
// priced_usd is a NaN or an infinity: the store counts only a call with no cost in unpriced, and a
// call whose cost is not a finite number shows only there. It is read as a count, so no NaN is
// ever sent as JSON, where it would read as NULL. null_pusd_hours counts the hours whose
// priced_pusd is NULL with no pusd_overflow and more model calls than unpriced: the store gives
// that for a call whose cost is not a finite number, and the sum would otherwise add the hour as 0.
const experimentMetricSums = "sum(open_ms) AS open_ms,\n" +
	"sumMap(arrayMap(s -> tupleElement(s, 1), states), arrayMap(s -> tupleElement(s, 2), states)) AS state_sums,\n" +
	"sumMap(arrayMap(c -> tupleElement(c, 1), tools), arrayMap(c -> tupleElement(c, 2), tools), arrayMap(c -> tupleElement(c, 3), tools)) AS tool_sums,\n" +
	"sum(ifNull(toInt128(priced_pusd), 0)) AS priced_pusd, max(pusd_overflow) AS pusd_overflow,\n" +
	"countIf(priced_usd IS NOT NULL AND NOT isFinite(priced_usd)) AS nonfinite_hours,\n" +
	"sum(null_pusd_hour) AS null_pusd_hours,\n" +
	"sum(model_calls) AS model_calls, sum(unpriced) AS unpriced, max(published_at) AS published_at"

const experimentSumsOrder = "\nGROUP BY host, session_id, issue_key, tie_version)\nORDER BY session_id, host, issue_key, tie_version"

const experimentSumsStatement = experimentSumsHeader + experimentSelectedMeasurementMarker + experimentSumsGroup +
	"count() AS hours,\ncountIf(empty(states)) AS unmeasured, " + experimentMetricSums + experimentAggregatedMeasurementMarker +
	"\nFROM " + experimentScopedHours + experimentSumsOrder

const experimentCreditedSumsStatement = experimentSumsHeader + ", scope_binding, measurement_bindings, duration_precise, edge_hours, measured_published_at" +
	experimentSumsGroup + "scope_binding, uniqExact(hour_utc) AS hours, " +
	"hours - uniqExactIf(hour_utc, coverage != 'none') AS edge_hours,\n" +
	"countIf(coverage != 'none' AND empty(states)) AS unmeasured, " + experimentMetricSums +
	experimentMeasurementBindings + ", min(duration_precise) AS duration_precise, maxIf(held_rows.published_at, coverage != 'none') AS measured_published_at" +
	"\nFROM " + experimentScopedCreditedHeldHours + " AND attributed_hour = 1" +
	"\nGROUP BY host, session_id, issue_key, tie_version, scope_binding)\nORDER BY session_id, host, issue_key, tie_version, scope_binding"

const experimentEdgeCounts = "uniqExact(hour_utc) AS hours, countIf(in_metrics AND empty(states)) AS unmeasured,\n" +
	"hours - countIf(in_metrics) AS edge_hours, "

const experimentEdgeRows = "\nFROM (SELECT host, session_id, hour_utc, issue_key, tie_version, published_at,\n" +
	"open_ms, states, tools, priced_usd, priced_pusd, pusd_overflow, model_calls, unpriced, null_pusd_hour, 1 AS in_metrics" + experimentOptionalMeasurementMarker + "\n" +
	"FROM " + experimentScopedHours + " AND " + experimentSince + " < " + experimentUntil + "\n" +
	"UNION ALL\n" +
	"SELECT host, session_id, hour_utc, issue_key, tie_version, published_at,\n" +
	"0 AS open_ms, [] AS states, [] AS tools, NULL AS priced_usd, NULL AS priced_pusd, toUInt8(0) AS pusd_overflow, 0 AS model_calls, 0 AS unpriced, toUInt8(0) AS null_pusd_hour, 0 AS in_metrics" +
	experimentOptionalMeasurementMarker + "\nFROM (SELECT *, splitByChar('-', issue_key)[1] AS project\nFROM " +
	experimentHoursView + experimentEdgeArguments + experimentScoped + ")"

const experimentEdgeSumsStatement = experimentSumsHeader + ", edge_hours" + experimentSelectedMeasurementMarker + experimentSumsGroup +
	experimentEdgeCounts + experimentMetricSums + experimentAggregatedMeasurementMarker + experimentEdgeRows + experimentSumsOrder

const experimentExactEdgeSumsStatement = experimentSumsHeader + ", edge_hours, measured_published_at" + experimentSelectedMeasurementMarker +
	experimentSumsGroup + experimentEdgeCounts + experimentMetricSums + ", maxIf(held_rows.published_at, in_metrics) AS measured_published_at" +
	experimentAggregatedMeasurementMarker + experimentEdgeRows + " AS held_rows" + experimentSumsOrder

// ExperimentPeriod is one period of a session's tie: a half-open window in UTC milliseconds, within
// which the session's work counts towards the issue.
type ExperimentPeriod struct {
	FromMS int64 `json:"from_ms"`
	ToMS   int64 `json:"to_ms"`
}

// UnmarshalJSON reads the period as a tuple of two elements, which ClickHouse writes as an array
// where the view's body names neither element and as an object where it names both.
func (p *ExperimentPeriod) UnmarshalJSON(data []byte) error {
	if isJSONArray(data) {
		return unmarshalTuple(data, &p.FromMS, &p.ToMS)
	}
	type named ExperimentPeriod
	return json.Unmarshal(data, (*named)(p))
}

// ExperimentStateTime is one R6 state of a session and the milliseconds the session spent in it in
// a window. The state is the store's raw name; the layer above groups it.
type ExperimentStateTime struct {
	State string
	MS    uint64
}

// ExperimentToolTime is one class of tool call of a session in a window: the milliseconds its calls
// held, and Starts, the calls of that class that began in the window.
type ExperimentToolTime struct {
	Class  string
	MS     uint64
	Starts uint64
}

// ExperimentSessionTie is a row of events.experiment_session_ties_public: one session tied to one
// issue of the request, the role it worked as, how the tie was found, and the periods of the
// window the tie covers. A nil EndedAt is a session the store has seen no end of. A nil overlap
// marker means the Store did not supply it. FullyUnattributed set to 1 certifies zero credited
// work even when the Store has published no hour for the tie. A PeriodsUnknown that is not empty
// is the exact view's reason that it cannot give the tie's periods, such as no_covering_build for
// an open session that started before the window with no published build that covers the window's
// start; the tie then has no periods and no hours, and its hours are unknown, not zero.
type ExperimentSessionTie struct {
	IssueKey            string             `json:"issue_key"`
	Host                string             `json:"host"`
	SessionID           string             `json:"session_id"`
	WorkerRole          string             `json:"worker_role"`
	FoundBy             string             `json:"found_by"`
	StartedAt           time.Time          `json:"started_at"`
	EndedAt             *time.Time         `json:"ended_at"`
	Version             uint64             `json:"version"`
	Periods             []ExperimentPeriod `json:"periods"`
	ScopeBinding        string             `json:"scope_binding"`
	PeriodsUnknown      string             `json:"periods_unknown,omitempty"`
	UnattributedOverlap *uint8             `json:"unattributed_overlap,omitempty"`
	FullyUnattributed   *uint8             `json:"fully_unattributed,omitempty"`
}

// ExperimentSessionSum is one tie's hours of events.experiment_session_hours_public in a window,
// summed for its host, session, issue and tie version. FirstHour and LastHour are the earliest
// and latest returned UTC hour identities, including EdgeHours from the legacy read. Unmeasured
// counts metric rows with an empty state list. MeasuredPublishedAt gives the newest publication
// among metric rows for exact and credited reads. PricedPUSD is the exact sum of the hours'
// priced_pusd, whole pico-dollars (10^-12 USD), where a null hour adds nothing; nil reads as 0. It
// may be shared, so a reader adds it into a new value and never changes it in place. PUSDOverflow
// is whether any of the hours has pusd_overflow: a model call, or the hour's sum, too large for a
// signed 64-bit count of pico-dollars. Such an hour's priced_pusd is NULL, so PricedPUSD leaves it
// out, and no cost that includes the hour is known. NonFiniteHours counts the hours whose
// priced_usd is a NaN or an infinity: the hour has a model call whose cost is not a finite number,
// which the store counts as priced, not in Unpriced, so no cost that includes the hour is known.
// NullPUSDHours counts the hours whose priced_pusd is NULL with no pusd_overflow and more model
// calls than unpriced: PricedPUSD leaves them out, so no cost that includes such an hour is known.
type ExperimentSessionSum struct {
	Host, SessionID, IssueKey string
	TieVersion                uint64
	Hours, EdgeHours          uint64
	FirstHour, LastHour       time.Time
	Unmeasured                uint64
	OpenMS                    uint64
	States                    []ExperimentStateTime
	Tools                     []ExperimentToolTime
	PricedPUSD                *big.Int
	PUSDOverflow              bool
	NonFiniteHours            uint64
	NullPUSDHours             uint64
	ModelCalls, Unpriced      uint64
	PublishedAt               time.Time
	MeasuredPublishedAt       time.Time
	ScopeBinding              string
	MeasurementBindings       []string
	DurationPrecise           uint8
}

// ExperimentPage is a half-open session-id range [FirstID, EndID) of one read: an empty FirstID is
// the first page and an empty EndID is the last, so one page of two empty ids is every session id.
type ExperimentPage struct{ FirstID, EndID string }

// ExperimentPageBounds reads distinct authorized session ids in the window on hostFilter, or
// across hosts when it is empty. It returns consecutive pages that cover every id once. Up to
// ExperimentPageRank ids, including zero, yield one page with two empty bounds. No issue yields
// no page or Store read.
func (r *Reader) ExperimentPageBounds(ctx context.Context, scope Scope, issues []string, since, until time.Time, hostFilter string) ([]ExperimentPage, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	params, err := experimentTieParams(scope, issues, since, until, ExperimentPage{}, hostFilter)
	if err != nil {
		return nil, err
	}
	params["rank"] = strconv.Itoa(ExperimentPageRank)
	type row struct {
		SessionID string `json:"session_id"`
	}
	view, statement := experimentTiesView, experimentBoundsStatement
	if r.exactExperimentHours {
		view, statement = experimentExactTiesView, experimentExactBoundsStatement
	}
	bounds, err := queryWith[row](ctx, r, view, statement, params)
	if err != nil {
		return nil, err
	}
	pages := make([]ExperimentPage, len(bounds)+1)
	for i, bound := range bounds {
		pages[i].EndID = bound.SessionID
		pages[i+1].FirstID = bound.SessionID
	}
	return pages, nil
}

// ExperimentPageMidpoint reads the distinct authorized session ids of issues in the window and
// page on hostFilter, or across hosts when it is empty. It answers how many it found and the first
// id in the page's upper half, so [page.FirstID, the id) and [the id, page.EndID) each hold about
// half of them. A page of one id answers that id, and a page of none answers no id and 0. No issue
// yields no Store read.
func (r *Reader) ExperimentPageMidpoint(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) (string, uint64, error) {
	if len(issues) == 0 {
		return "", 0, nil
	}
	params, err := experimentTieParams(scope, issues, since, until, page, hostFilter)
	if err != nil {
		return "", 0, err
	}
	type row struct {
		IDs       uint64 `json:"ids"`
		SessionID string `json:"session_id"`
	}
	view, statement := experimentTiesView, experimentMidpointStatement
	if r.exactExperimentHours {
		view, statement = experimentExactTiesView, experimentExactMidpointStatement
	}
	rows, err := queryWith[row](ctx, r, view, statement, params)
	if err != nil || len(rows) == 0 {
		return "", 0, err
	}
	return rows[0].SessionID, rows[0].IDs, nil
}

// ExperimentSessionTies reads the selected public tie view for issues of the scope's project
// over [since, until) and the page, ordered by (session_id, host). Exact mode includes the scope
// binding. An empty hostFilter reads across hosts. No issue yields no read.
func (r *Reader) ExperimentSessionTies(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) ([]ExperimentSessionTie, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	params, err := experimentTieParams(scope, issues, since, until, page, hostFilter)
	if err != nil {
		return nil, err
	}
	type row struct {
		ExperimentSessionTie
		StartedAt storedTime `json:"started_at"`
		EndedAt   storedTime `json:"ended_at"`
	}
	view, statement := experimentTiesView, experimentTiesStatement
	if r.exactExperimentHours {
		view, statement = experimentExactTiesView, experimentExactTiesStatement
	}
	rows, err := queryWith[row](ctx, r, view, statement, params)
	if err != nil {
		return nil, err
	}
	ties := make([]ExperimentSessionTie, len(rows))
	for i, row := range rows {
		ties[i] = row.ExperimentSessionTie
		ties[i].StartedAt = row.StartedAt.value()
		ties[i].EndedAt = row.EndedAt.at
	}
	return ties, nil
}

// ExperimentExactTieBindings rereads the complete binding set for an exact page.
func (r *Reader) ExperimentExactTieBindings(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) ([]ExperimentSessionTie, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	params, err := experimentTieParams(scope, issues, since, until, page, hostFilter)
	if err != nil {
		return nil, err
	}
	return queryWith[ExperimentSessionTie](ctx, r, experimentExactTiesView, experimentExactTieBindingsStatement, params)
}

// ExperimentPublishedHours contains the distinct published and observed hours for one exact tie
// binding. A published hour counts even when no part of it was observed in the window.
type ExperimentPublishedHours struct {
	IssueKey            string   `json:"issue_key"`
	Host                string   `json:"host"`
	SessionID           string   `json:"session_id"`
	ScopeBinding        string   `json:"scope_binding"`
	Hours               uint64   `json:"hours"`
	ObservedHours       uint64   `json:"observed_hours"`
	MeasurementBindings []string `json:"measurement_bindings,omitempty"`
	PublishedAt         time.Time
}

// ExperimentExactHours reports committed hour identities and their newest publication under the
// same scope as ExperimentSessionTies, using the exact window and half-open session ID bounds.
func (r *Reader) ExperimentExactHours(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) ([]ExperimentPublishedHours, error) {
	return r.experimentPublishedHours(ctx, scope, issues, since, until, page, hostFilter, experimentExactHoursStatement)
}

// ExperimentCreditedHours reports committed attributed hour identities, their bindings and their
// newest publication for the exact window and page.
func (r *Reader) ExperimentCreditedHours(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) ([]ExperimentPublishedHours, error) {
	if !since.Before(until) {
		return nil, nil
	}
	return r.experimentPublishedHours(ctx, scope, issues, since, until, page, hostFilter, experimentCreditedHoursStatement)
}

func (r *Reader) experimentPublishedHours(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter, statement string) ([]ExperimentPublishedHours, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	params, err := experimentTieParams(scope, issues, since, until, page, hostFilter)
	if err != nil {
		return nil, err
	}
	type row struct {
		ExperimentPublishedHours
		PublishedAt    storedTime `json:"published_at"`
		CreditedMarker *string    `json:"max(measurement_binding)"`
	}
	rows, err := queryWith[row](ctx, r, experimentExactHoursView, statement, params)
	if err != nil {
		return nil, err
	}
	hours := make([]ExperimentPublishedHours, len(rows))
	for i, row := range rows {
		if row.CreditedMarker != nil {
			return nil, fmt.Errorf("read %s: %s", experimentExactHoursView, experimentMeasurementBeforeTies)
		}
		hours[i] = row.ExperimentPublishedHours
		hours[i].PublishedAt = row.PublishedAt.value()
	}
	return hours, nil
}

// ExperimentSessionSums reads events.experiment_session_hours_public for issues, each an issue key
// of the scope's project, and answers each tie's hours summed in the store. Each hour [h, h+1h)
// overlaps [since, until) iff h < ceil(until) and h+1h > floor(since), since both hour endpoints
// are whole milliseconds. The two adjacent view reads cover those rounded bounds. Only the
// ceil/ceil read contributes metrics, so a point at floor(since) stays outside the measurement.
// An empty hostFilter reads across hosts. No issue or an empty window is no read.
func (r *Reader) ExperimentSessionSums(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) ([]ExperimentSessionSum, error) {
	if len(issues) == 0 || !since.Before(until) {
		return nil, nil
	}
	floor := since.Truncate(time.Millisecond)
	params, err := experimentParams(scope, issues, storeTime(experimentCeilMillis(since)), storeTime(experimentCeilMillis(until)), page, hostFilter)
	if err != nil {
		return nil, err
	}
	statement := experimentSumsStatement
	exactEdges := r.exactExperimentHours && floor.Before(since)
	if floor.Before(since) {
		statement = experimentEdgeSumsStatement
		if exactEdges {
			statement = experimentExactEdgeSumsStatement
		}
		params["edge_since"] = storeTime(floor)
	}
	return r.experimentSessionSums(ctx, statement, params, r.exactExperimentHours && !exactEdges)
}

// ExperimentCreditedSums sums the Store's attributed measurements for the exact window and page,
// keeping their scope and per-hour bindings. DurationPrecise is 1 when all credited durations
// can be represented exactly in milliseconds.
func (r *Reader) ExperimentCreditedSums(ctx context.Context, scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) ([]ExperimentSessionSum, error) {
	if len(issues) == 0 || !since.Before(until) {
		return nil, nil
	}
	params, err := experimentTieParams(scope, issues, since, until, page, hostFilter)
	if err != nil {
		return nil, err
	}
	return r.experimentSessionSums(ctx, experimentCreditedSumsStatement, params, false)
}

func (r *Reader) experimentSessionSums(ctx context.Context, statement string, params map[string]string, useLatestPublication bool) ([]ExperimentSessionSum, error) {
	type row struct {
		Host                string      `json:"host"`
		SessionID           string      `json:"session_id"`
		IssueKey            string      `json:"issue_key"`
		TieVersion          uint64      `json:"tie_version"`
		Hours               uint64      `json:"hours"`
		EdgeHours           uint64      `json:"edge_hours"`
		FirstHour           storedTime  `json:"first_hour"`
		LastHour            storedTime  `json:"last_hour"`
		Unmeasured          uint64      `json:"unmeasured"`
		OpenMS              uint64      `json:"open_ms"`
		StateNames          []string    `json:"state_names"`
		StateMS             []uint64    `json:"state_ms"`
		ToolNames           []string    `json:"tool_names"`
		ToolMS              []uint64    `json:"tool_ms"`
		ToolStarts          []uint64    `json:"tool_starts"`
		PricedPUSD          picoDollars `json:"priced_pusd"`
		PUSDOverflow        *uint8      `json:"pusd_overflow"`
		NonFiniteHours      *uint64     `json:"nonfinite_hours"`
		NullPUSDHours       *uint64     `json:"null_pusd_hours"`
		ModelCalls          uint64      `json:"model_calls"`
		Unpriced            uint64      `json:"unpriced"`
		PublishedAt         storedTime  `json:"published_at"`
		MeasuredPublishedAt storedTime  `json:"measured_published_at"`
		ScopeBinding        string      `json:"scope_binding"`
		MeasurementBindings []string    `json:"measurement_bindings"`
		DurationPrecise     uint8       `json:"duration_precise"`
		CreditedMarker      *string     `json:"max(measurement_binding)"`
	}
	rows, err := queryWith[row](ctx, r, experimentHoursView, statement, params)
	if err != nil {
		return nil, err
	}
	sums := make([]ExperimentSessionSum, len(rows))
	for i, row := range rows {
		if row.CreditedMarker != nil {
			return nil, fmt.Errorf("read %s: %s", experimentHoursView, experimentMeasurementBeforeTies)
		}
		if len(row.StateMS) != len(row.StateNames) || len(row.ToolMS) != len(row.ToolNames) || len(row.ToolStarts) != len(row.ToolNames) {
			return nil, fmt.Errorf("read %s: the sums of session %s on %s answer lists of unequal lengths", experimentHoursView, row.SessionID, row.Host)
		}
		if row.PricedPUSD.value == nil {
			return nil, fmt.Errorf("read %s: the sums of session %s on %s answer no priced_pusd", experimentHoursView, row.SessionID, row.Host)
		}
		// A missing flag or count must not read as 0, which would count an hour whose cost is not
		// known as one that costs only what the other hours do.
		if row.PUSDOverflow == nil || *row.PUSDOverflow > 1 {
			return nil, fmt.Errorf("read %s: the sums of session %s on %s answer no pusd_overflow of 0 or 1", experimentHoursView, row.SessionID, row.Host)
		}
		if row.NonFiniteHours == nil {
			return nil, fmt.Errorf("read %s: the sums of session %s on %s answer no nonfinite_hours", experimentHoursView, row.SessionID, row.Host)
		}
		if row.NullPUSDHours == nil {
			return nil, fmt.Errorf("read %s: the sums of session %s on %s answer no null_pusd_hours", experimentHoursView, row.SessionID, row.Host)
		}
		sum := ExperimentSessionSum{
			Host: row.Host, SessionID: row.SessionID, IssueKey: row.IssueKey, TieVersion: row.TieVersion,
			Hours: row.Hours, EdgeHours: row.EdgeHours, FirstHour: row.FirstHour.value(), LastHour: row.LastHour.value(),
			Unmeasured: row.Unmeasured, OpenMS: row.OpenMS,
			States: make([]ExperimentStateTime, len(row.StateNames)), Tools: make([]ExperimentToolTime, len(row.ToolNames)),
			PricedPUSD: row.PricedPUSD.value, PUSDOverflow: *row.PUSDOverflow == 1, NonFiniteHours: *row.NonFiniteHours,
			NullPUSDHours: *row.NullPUSDHours,
			ModelCalls:    row.ModelCalls, Unpriced: row.Unpriced, PublishedAt: row.PublishedAt.value(),
			ScopeBinding: row.ScopeBinding, MeasurementBindings: row.MeasurementBindings, DurationPrecise: row.DurationPrecise,
		}
		if sum.Hours > sum.EdgeHours {
			sum.MeasuredPublishedAt = row.MeasuredPublishedAt.value()
			if useLatestPublication {
				sum.MeasuredPublishedAt = sum.PublishedAt
			}
		}
		for at, state := range row.StateNames {
			sum.States[at] = ExperimentStateTime{State: state, MS: row.StateMS[at]}
		}
		for at, class := range row.ToolNames {
			sum.Tools[at] = ExperimentToolTime{Class: class, MS: row.ToolMS[at], Starts: row.ToolStarts[at]}
		}
		sums[i] = sum
	}
	return sums, nil
}

func experimentTieParams(scope Scope, issues []string, since, until time.Time, page ExperimentPage, hostFilter string) (map[string]string, error) {
	const layout = "2006-01-02 15:04:05.000000000"
	return experimentParams(scope, issues, since.UTC().Format(layout), until.UTC().Format(layout), page, hostFilter)
}

func experimentCeilMillis(at time.Time) time.Time {
	ms := at.Truncate(time.Millisecond)
	if ms.Before(at) {
		return ms.Add(time.Millisecond)
	}
	return ms
}

func experimentParams(scope Scope, issues []string, since, until string, page ExperimentPage, hostFilter string) (map[string]string, error) {
	if err := checkScope(scope); err != nil {
		return nil, err
	}
	for _, issue := range issues {
		if project, ok := contracts.IssueProject(issue); !ok || project != scope.Project {
			return nil, fmt.Errorf("read the event store: %q is not an issue key of project %s", issue, scope.Project)
		}
	}
	return map[string]string{
		"project": paramString(scope.Project), "visible": paramStrings(scope.Visible), "issues": paramStrings(issues),
		"since": since, "until": until, "first_id": paramString(page.FirstID), "end_id": paramString(page.EndID),
		"host_filter": paramString(hostFilter),
	}, nil
}

var paramEscapes = strings.NewReplacer(`\`, `\\`, "\t", `\t`, "\n", `\n`)

func paramString(text string) string { return paramEscapes.Replace(text) }

func paramStrings(texts []string) string {
	quoted := make([]string, len(texts))
	for i, text := range texts {
		quoted[i] = quote(text)
	}
	return "[" + strings.Join(quoted, ",") + "]"
}

func isJSONArray(data []byte) bool {
	trimmed := bytes.TrimLeft(data, " \t\r\n")
	return len(trimmed) > 0 && trimmed[0] == '['
}

func unmarshalTuple(data []byte, into ...any) error {
	var elements []json.RawMessage
	if err := json.Unmarshal(data, &elements); err != nil {
		return err
	}
	if len(elements) != len(into) {
		return fmt.Errorf("a tuple of %d elements, want %d", len(elements), len(into))
	}
	for i, element := range elements {
		if err := json.Unmarshal(element, into[i]); err != nil {
			return err
		}
	}
	return nil
}

// picoDollars is a sum of priced_pusd as the store writes it: a bare JSON integer, or one in
// quotes where a setting quotes 64-bit integers. It is read straight from its digits, never
// through a float64, which is exact only up to 2^53 pico-dollars (about 9,007 USD). A sign, a
// fraction, an exponent or null is refused, since a cost is a non-negative whole number.
type picoDollars struct{ value *big.Int }

func (p *picoDollars) UnmarshalJSON(data []byte) error {
	digits := string(data)
	if strings.HasPrefix(digits, `"`) {
		if err := json.Unmarshal(data, &digits); err != nil {
			return err
		}
	}
	if !wholeDecimal(digits) {
		return fmt.Errorf("priced_pusd %s is not a non-negative whole number of pico-dollars", data)
	}
	p.value, _ = new(big.Int).SetString(digits, 10)
	return nil
}

// wholeDecimal is whether text is a JSON integer of no sign: 0, or digits that do not start with 0.
func wholeDecimal(text string) bool {
	if text == "" || (text[0] == '0' && text != "0") {
		return false
	}
	for _, digit := range []byte(text) {
		if digit < '0' || digit > '9' {
			return false
		}
	}
	return true
}
