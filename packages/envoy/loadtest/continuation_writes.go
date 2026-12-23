package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

const (
	writesWarmup      = 10
	writesQuietWindow = 60 * time.Second
	writesQuietTries  = 5
	writesHTTPTimeout = 60 * time.Second
	// The inspection of a phase of 1,000 creates decodes every block reference of its WAL, which
	// can outlast the 60 s every other statement of the run is held to.
	writesInspectTimeout = "10min"
	writesCleanupTimeout = 25 * time.Second

	writesTenTimes = 10
	writesGiB      = 1 << 30
)

// writesGate is the quiet gate before the first phase and after a quiet window a background write
// disturbed. Its bound, which each quiet window is held to too, is the WAL records a second that a
// quiet database may still write: the checkpointer's and the server's own background.
var writesGate = walGate{Every: 10 * time.Second, Span: 30 * time.Second, Bound: 10, Limit: time.Hour}

// writesSettle reads Dispatch's backends only once they have flushed their table counters: 12 s
// after the last request, then 5 s apart until two readings agree, for at most 60 s more.
var writesSettle = flushSettle{Flush: 12 * time.Second, Every: 5 * time.Second, Limit: 60 * time.Second}

var writesKinds = []string{"append", "status", "close", "rank", "create"}

// writesDailyRates is each kind's writes a day in production's access log and event log of
// 2026-12-02T21:00:00Z to 2026-12-03T21:00:00Z.
var writesDailyRates = map[string]int64{
	// The issue events of every type but those below.
	"append": 111557,
	// 4,722 issue.updated events that changed the status, and 455 updates of other fields, each of
	// which moves updated_at once as a status change does.
	"status": 5177,
	// issue.closed events.
	"close": 334,
	"rank":  15,
	// The access log's 201 answers of POST /api/v1/issues.
	"create": 467,
}

var writesTriggers = []string{"issues_issue_list_times_insert", "issues_issue_list_times_update"}

var writesTables = []string{"issues", "issue_list_times", "events"}

var writesTableFields = [8]string{"n_tup_ins", "n_tup_upd", "n_tup_hot_upd", "n_tup_del",
	"vacuum_count", "autovacuum_count", "analyze_count", "autoanalyze_count"}

// pg_stat_checkpointer's counters, and pg_stat_bgwriter's before PostgreSQL 17.
var writesCheckpointFields = []string{"num_timed", "num_requested", "num_done", "checkpoints_timed", "checkpoints_req"}

var (
	writesKeyIndex     = regexp.MustCompile(`USING btree \(key\)$`)
	writesPostgresURL  = regexp.MustCompile(`postgres(?:ql)?://[^\s"']+`)
	writesPasswordText = regexp.MustCompile(`(?i)(password\s*=\s*)(?:'[^']*'|\S+)`)
)

const writesPreflightStatement = `
select json_build_object(
  'server_version', current_setting('server_version'),
  'server_version_num', current_setting('server_version_num')::integer,
  'database', current_database(),
  'lc_collate', (select datcollate from pg_database where datname = current_database()),
  'locale_provider', (select datlocprovider from pg_database where datname = current_database()),
  'lc_ctype', (select datctype from pg_database where datname = current_database()),
  'wal_level', current_setting('wal_level'),
  'full_page_writes', current_setting('full_page_writes'),
  'wal_compression', current_setting('wal_compression'),
  'checkpoint_timeout', current_setting('checkpoint_timeout'),
  'max_wal_size', current_setting('max_wal_size'),
  'has_checkpointer', to_regclass('pg_catalog.pg_stat_checkpointer') is not null,
  'side_name', to_regclass('public.issue_list_times')::text,
  'side', (select json_build_object('kind', relkind, 'persistence', relpersistence, 'reloptions', reloptions, 'oid', oid)
             from pg_class where oid = to_regclass('public.issue_list_times')),
  'side_columns', (select json_agg(json_build_object('name', attname, 'type', format_type(atttypid, atttypmod)) order by attnum)
                     from pg_attribute where attrelid = to_regclass('public.issue_list_times') and attnum > 0 and not attisdropped),
  'side_indexes', (select json_agg(json_build_object('name', indexrelid::regclass::text, 'primary', indisprimary,
                                                     'valid', indisvalid, 'definition', pg_get_indexdef(indexrelid)))
                     from pg_index where indrelid = to_regclass('public.issue_list_times')),
  'issues_indexes', (select json_agg(pg_get_indexdef(indexrelid) order by indexrelid)
                       from pg_index where indrelid = 'public.issues'::regclass),
  'issues_triggers', (select json_agg(pg_get_triggerdef(oid) order by tgname)
                        from pg_trigger where tgrelid = 'public.issues'::regclass and not tgisinternal),
  'triggers', (select coalesce(json_object_agg(tgname, tgenabled), '{}'::json) from pg_trigger
                where tgrelid = 'public.issues'::regclass
                  and tgname in ('issues_issue_list_times_insert', 'issues_issue_list_times_update')),
  'walinspect', (select json_build_object('version', e.extversion, 'schema', n.nspname,
                   'functions', (select json_agg(json_build_object('name', p.proname, 'arguments', oidvectortypes(p.proargtypes),
                                                                   'allowed', has_function_privilege(p.oid, 'EXECUTE')))
                                   from pg_proc p
                                  where p.pronamespace = e.extnamespace
                                    and p.proname in ('pg_get_wal_records_info', 'pg_get_wal_block_info')))
                   from pg_extension e join pg_namespace n on n.oid = e.extnamespace where e.extname = 'pg_walinspect'))`

const writesSnapshotStatement = `
select json_build_object(
  'epoch', extract(epoch from clock_timestamp()),
  'lsn', pg_current_wal_lsn()::text,
  'wal', (select to_jsonb(w) from pg_stat_wal w),
  'database_stats_reset', (select stats_reset from pg_stat_database where datname = current_database()),
  'checkpoints', (select to_jsonb(c) from %s c),
  'tables', (select json_object_agg(c.relname, to_jsonb(s))
               from pg_stat_user_tables s join pg_class c on c.oid = s.relid
              where s.relid in ('public.issues'::regclass, 'public.issue_list_times'::regclass, 'public.events'::regclass)))`

// writesRecordsStatement is a WAL range's records from pg_walinspect's schema %[1]s, in all and by
// record type; each relation's are readWALRelations'.
const writesRecordsStatement = `
with records as materialized (
  select * from %[1]s.pg_get_wal_records_info($1::text::pg_lsn, $2::text::pg_lsn)
), typed as (
  select resource_manager, record_type, count(*) as records,
         sum(record_length)::bigint as bytes, sum(fpi_length)::bigint as fpi_bytes,
         count(*) filter (where fpi_length > 0) as fpi_records
    from records group by 1, 2
)
select json_build_object(
  'totals', (select json_build_object('records', count(*), 'bytes', coalesce(sum(record_length), 0),
               'fpi_bytes', coalesce(sum(fpi_length), 0), 'fpi_records', count(*) filter (where fpi_length > 0)) from records),
  'by_record_type', (select coalesce(json_agg(t order by resource_manager, record_type), '[]'::json) from typed t))`

const writesClosePoolStatement = `
select coalesce(json_agg(key order by number), '[]'::json) from (
  select i.key, i.number from public.issues i
   where i.project_key = $3 and i.status <> 'done' and i.closed_at is null and not ('legion' = any(i.labels))
     and i.key <> all($1::text[])
     and not exists (select 1 from public.issues c where c.parent_key = i.key and c.status <> 'done')
   order by i.number limit $2::int) p`

const writesStateStatement = `
select json_build_object(
  'issues', (select json_agg(json_build_object('key', i.key, 'status', i.status, 'rank', i.rank,
               'updated_at', i.updated_at, 'last_seq', i.last_seq, 'side_updated_at', s.updated_at) order by i.key)
               from public.issues i left join public.issue_list_times s using (key) where i.key = any($1::text[])),
  'issue_count', (select count(*) from public.issues),
  'side_count', (select count(*) from public.issue_list_times),
  'side_mismatches', (select count(*) from public.issues i full join public.issue_list_times s using (key)
                       where i.key is null or s.key is null or i.updated_at is distinct from s.updated_at
                          or i.closed_at is distinct from s.closed_at))`

const writesTriggersStatement = `alter table public.issues %[1]s trigger issues_issue_list_times_insert;
alter table public.issues %[1]s trigger issues_issue_list_times_update`

// The "where true" keeps the parser from reading "on conflict" as a join's condition.
const writesSyncStatement = `
with synced as (
  insert into public.issue_list_times as side (key, updated_at, closed_at)
  select key, updated_at, closed_at from public.issues where true
  on conflict (key) do update set updated_at = excluded.updated_at, closed_at = excluded.closed_at
   where side.updated_at is distinct from excluded.updated_at or side.closed_at is distinct from excluded.closed_at
  returning 1
) select json_build_object('side_rows_synchronized', count(*)) from synced`

const writesCreatedProofStatement = `
select json_build_object('issues', count(*),
  'exact_side_rows', count(*) filter (where s.key is not null and s.updated_at is not distinct from i.updated_at))
  from public.issues i left join public.issue_list_times s using (key)
 where i.key = any($1::text[])`

const writesClosedProofStatement = `
select json_build_object('issues', count(*) filter (where i.status = 'done' and i.closed_at is not null),
  'exact_side_rows', count(*) filter (where s.key is not null and s.updated_at is not distinct from i.updated_at
                                        and s.closed_at is not distinct from i.closed_at))
  from public.issues i left join public.issue_list_times s using (key)
 where i.key = any($1::text[])`

const writesCapabilitiesStatement = `
select json_build_object(
  'physical replication slot', (select rolsuper or rolreplication from pg_roles where rolname = current_user)
    and has_function_privilege('pg_catalog.pg_create_physical_replication_slot(name,boolean,boolean)', 'EXECUTE'),
  'CHECKPOINT', pg_has_role(current_user, 'pg_checkpoint', 'USAGE'),
  'alter issues and issue_list_times', (select bool_and(pg_has_role(relowner, 'USAGE')) from pg_class
    where oid in ('public.issues'::regclass, 'public.issue_list_times'::regclass)),
  'read issues, events and side rows', has_table_privilege('public.issues', 'SELECT')
    and has_table_privilege('public.events', 'SELECT') and has_table_privilege('public.issue_list_times', 'SELECT'),
  'synchronize side rows', has_table_privilege('public.issue_list_times', 'INSERT,UPDATE'),
  'read WAL and table statistics', pg_has_role(current_user, 'pg_read_all_stats', 'USAGE')
    and has_function_privilege('pg_catalog.pg_current_wal_lsn()', 'EXECUTE')
    and has_function_privilege('pg_catalog.pg_stat_force_next_flush()', 'EXECUTE')
    and has_function_privilege('pg_catalog.pg_stat_clear_snapshot()', 'EXECUTE'),
  'writable primary with replication slots', not pg_is_in_recovery() and current_setting('transaction_read_only') = 'off'
    and current_setting('wal_level') <> 'minimal' and current_setting('max_replication_slots')::integer > 0)`

type writesSummary struct {
	SchemaVersion                   int                          `json:"schema_version"`
	Status                          string                       `json:"status"`
	RunNonce                        string                       `json:"run_nonce"`
	Node                            string                       `json:"node,omitempty"`
	BaseURL                         string                       `json:"base_url"`
	Project                         string                       `json:"project"`
	Triggers                        []string                     `json:"triggers"`
	CheckpointBeforeEachQuietWindow bool                         `json:"checkpoint_before_each_quiet_window"`
	CountPerKindPerState            int                          `json:"count_per_kind_per_state"`
	StartedAt                       string                       `json:"started_at,omitempty"`
	EndedAt                         string                       `json:"ended_at,omitempty"`
	OwnedReplicationSlot            string                       `json:"owned_replication_slot,omitempty"`
	WALSource                       string                       `json:"wal_source,omitempty"`
	Pick                            kindsPick                    `json:"pick,omitzero"`
	Statuses                        []string                     `json:"statuses,omitempty"`
	WarmupRequestsPerArm            int                          `json:"warmup_requests_per_arm,omitempty"`
	ClosePool                       int                          `json:"close_pool,omitempty"`
	Sequence                        []writesSequence             `json:"sequence,omitempty"`
	Phases                          []*writesPhase               `json:"phases"`
	Comparisons                     map[string]*writesComparison `json:"comparisons"`
	Cleanup                         []writesCleanup              `json:"cleanup"`
	Limitations                     []string                     `json:"limitations"`
	Error                           string                       `json:"error,omitempty"`
	Report                          *writesReport                `json:"report,omitempty"`
}

type writesSequence struct {
	Kind   string `json:"kind"`
	States []bool `json:"states"`
}

type writesCleanup struct {
	Action  string `json:"action"`
	Success bool   `json:"success"`
	Error   string `json:"error,omitempty"`
}

type writesPhase struct {
	Phase                string                     `json:"phase"`
	Kind                 string                     `json:"kind"`
	Trigger              bool                       `json:"trigger"`
	Status               string                     `json:"status"`
	StateBefore          *writesState               `json:"state_before,omitempty"`
	QuietAttempts        []writesQuietAttempt       `json:"quiet_attempts,omitempty"`
	Quiet                *writesQuiet               `json:"quiet,omitempty"`
	Before               *writesSnapshot            `json:"before,omitempty"`
	HTTP                 *writesHTTP                `json:"http,omitempty"`
	Error                string                     `json:"error,omitempty"`
	HTTPEnd              *writesSnapshot            `json:"http_end,omitempty"`
	After                *writesSnapshot            `json:"after,omitempty"`
	StableReadings       *writesStable              `json:"stable_readings,omitempty"`
	Rows                 map[string]writesRowsDelta `json:"rows,omitempty"`
	WAL                  *writesPhaseWAL            `json:"wal,omitempty"`
	CheckpointDelta      map[string]int64           `json:"checkpoint_delta,omitempty"`
	CheckpointConfounded bool                       `json:"checkpoint_confounded"`
	StateAfter           *writesState               `json:"state_after,omitempty"`
	CreatedRows          *writesProof               `json:"created_rows,omitempty"`
	ClosedRows           *writesProof               `json:"closed_rows,omitempty"`
	TargetSequenceDelta  *int64                     `json:"target_sequence_delta,omitempty"`

	latencies []time.Duration
}

type writesQuietAttempt struct {
	Attempt          int               `json:"attempt"`
	PgStatWAL        writesWALDelta    `json:"pg_stat_wal"`
	Exact            *writesInspection `json:"exact"`
	CountersMoved    bool              `json:"counters_moved"`
	RecordsPerSecond float64           `json:"records_per_second"`
}

type writesQuiet struct {
	PgStatWAL writesWALDelta    `json:"pg_stat_wal"`
	Exact     *writesInspection `json:"exact"`
}

type writesStable struct {
	IdleSeconds float64            `json:"idle_seconds"`
	LastTwo     [2]*writesSnapshot `json:"last_two"`
}

type writesHTTP struct {
	Attempted                    int                   `json:"attempted"`
	Succeeded                    int                   `json:"succeeded"`
	StatusCounts                 map[string]int        `json:"status_counts,omitempty"`
	LatencySeconds               *writesLatencySeconds `json:"latency_seconds,omitempty"`
	SuccessfulMeanLatencySeconds *float64              `json:"successful_mean_latency_seconds,omitempty"`
	LatencyPopulation            string                `json:"latency_population,omitempty"`
}

type writesLatencySeconds struct {
	Min  float64 `json:"min"`
	Mean float64 `json:"mean"`
	P50  float64 `json:"p50"`
	P95  float64 `json:"p95"`
	P99  float64 `json:"p99"`
	Max  float64 `json:"max"`
}

type writesPhaseWAL struct {
	Method                  string             `json:"method"`
	PgStatWALRaw            writesWALDelta     `json:"pg_stat_wal_raw"`
	Exact                   *writesInspection  `json:"exact"`
	SideTable               writesSideWAL      `json:"side_table"`
	PgStatWALPerWrite       map[string]float64 `json:"pg_stat_wal_per_http_write,omitempty"`
	PgStatWALQuietCorrected map[string]float64 `json:"pg_stat_wal_quiet_corrected_per_http_write,omitempty"`
	ExactPerWrite           map[string]float64 `json:"exact_per_http_write,omitempty"`
	ExactQuietCorrected     map[string]float64 `json:"exact_quiet_corrected_per_http_write,omitempty"`
}

type writesSideWAL struct {
	Table   string `json:"table"`
	Records int64  `json:"records"`
	Bytes   int64  `json:"bytes"`
}

type writesWALDelta struct {
	Records     int64   `json:"records"`
	Bytes       int64   `json:"bytes"`
	FPIImages   int64   `json:"fpi_images"`
	SpanSeconds float64 `json:"span_seconds"`
	FromLSN     string  `json:"from_lsn"`
	ToLSN       string  `json:"to_lsn"`
	LSNBytes    int64   `json:"lsn_bytes"`
}

func (d writesWALDelta) metrics() map[string]float64 {
	return map[string]float64{"bytes": float64(d.Bytes), "records": float64(d.Records), "fpi_images": float64(d.FPIImages)}
}

type writesInspection struct {
	Totals       writesWALTotals    `json:"totals"`
	ByRecordType []writesRecordType `json:"by_record_type"`
	ByRelation   []walRelation      `json:"by_relation"`
	FromLSN      string             `json:"from_lsn"`
	ToLSN        string             `json:"to_lsn"`
	SpanSeconds  float64            `json:"span_seconds"`
}

type writesWALTotals struct {
	Records    int64 `json:"records"`
	Bytes      int64 `json:"bytes"`
	FPIBytes   int64 `json:"fpi_bytes"`
	FPIRecords int64 `json:"fpi_records"`
	FPIImages  int64 `json:"fpi_images"`
}

func (t writesWALTotals) metrics() map[string]float64 {
	return map[string]float64{"bytes": float64(t.Bytes), "records": float64(t.Records), "fpi_images": float64(t.FPIImages),
		"fpi_bytes": float64(t.FPIBytes), "fpi_records": float64(t.FPIRecords)}
}

type writesRecordType struct {
	ResourceManager string `json:"resource_manager"`
	RecordType      string `json:"record_type"`
	Records         int64  `json:"records"`
	Bytes           int64  `json:"bytes"`
	FPIBytes        int64  `json:"fpi_bytes"`
	FPIRecords      int64  `json:"fpi_records"`
}

// writesSnapshot keeps the statistics rows whole as evidence; numbers in them are json.Number.
type writesSnapshot struct {
	Label              string                    `json:"label"`
	Epoch              float64                   `json:"epoch"`
	LSN                string                    `json:"lsn"`
	WAL                map[string]any            `json:"wal"`
	DatabaseStatsReset any                       `json:"database_stats_reset"`
	Checkpoints        map[string]any            `json:"checkpoints"`
	Tables             map[string]map[string]any `json:"tables"`
}

func (s *writesSnapshot) signature() (map[string][8]int64, error) {
	sig := map[string][8]int64{}
	for name, row := range s.Tables {
		var values [8]int64
		for i, field := range writesTableFields {
			v, ok := writesInteger(row[field])
			if !ok {
				return nil, fmt.Errorf("snapshot %s: %s.%s is %v, not an integer", s.Label, name, field, row[field])
			}
			values[i] = v
		}
		sig[name] = values
	}
	return sig, nil
}

func writesCountersMoved(before, after *writesSnapshot) (bool, error) {
	b, err := before.signature()
	if err != nil {
		return false, err
	}
	a, err := after.signature()
	if err != nil {
		return false, err
	}
	return !maps.Equal(b, a), nil
}

func writesWALDeltaOf(before, after *writesSnapshot) (writesWALDelta, error) {
	var d writesWALDelta
	if !reflect.DeepEqual(before.WAL["stats_reset"], after.WAL["stats_reset"]) {
		return d, errors.New("pg_stat_wal reset inside a measurement")
	}
	if !reflect.DeepEqual(before.DatabaseStatsReset, after.DatabaseStatsReset) {
		return d, errors.New("database statistics reset inside a measurement")
	}
	for _, f := range []struct {
		dest   *int64
		source string
	}{{&d.Records, "wal_records"}, {&d.Bytes, "wal_bytes"}, {&d.FPIImages, "wal_fpi"}} {
		b, okBefore := writesInteger(before.WAL[f.source])
		a, okAfter := writesInteger(after.WAL[f.source])
		if !okBefore || !okAfter {
			return d, fmt.Errorf("pg_stat_wal's %s is no integer", f.source)
		}
		*f.dest = a - b
	}
	if d.Records < 0 || d.Bytes < 0 || d.FPIImages < 0 {
		return d, errors.New("WAL counters decreased inside a measurement")
	}
	from, err := writesLSN(before.LSN)
	if err != nil {
		return d, err
	}
	to, err := writesLSN(after.LSN)
	if err != nil {
		return d, err
	}
	d.SpanSeconds = after.Epoch - before.Epoch
	d.FromLSN, d.ToLSN, d.LSNBytes = before.LSN, after.LSN, int64(to-from)
	return d, nil
}

func writesLSN(s string) (uint64, error) {
	hi, lo, ok := strings.Cut(s, "/")
	h, errHi := strconv.ParseUint(hi, 16, 32)
	l, errLo := strconv.ParseUint(lo, 16, 32)
	if !ok || errHi != nil || errLo != nil {
		return 0, fmt.Errorf("%q is no LSN", s)
	}
	return h<<32 | l, nil
}

type writesRowsDelta struct {
	NTupIns          int64    `json:"n_tup_ins"`
	NTupUpd          int64    `json:"n_tup_upd"`
	NTupHotUpd       int64    `json:"n_tup_hot_upd"`
	NTupDel          int64    `json:"n_tup_del"`
	VacuumCount      int64    `json:"vacuum_count"`
	AutovacuumCount  int64    `json:"autovacuum_count"`
	AnalyzeCount     int64    `json:"analyze_count"`
	AutoanalyzeCount int64    `json:"autoanalyze_count"`
	HotShare         *float64 `json:"hot_share"`
}

func writesRowsDeltaOf(before, after *writesSnapshot) (map[string]writesRowsDelta, error) {
	b, err := before.signature()
	if err != nil {
		return nil, err
	}
	a, err := after.signature()
	if err != nil {
		return nil, err
	}
	rows := map[string]writesRowsDelta{}
	for _, name := range writesTables {
		bt, okBefore := b[name]
		at, okAfter := a[name]
		if !okBefore || !okAfter {
			return nil, fmt.Errorf("pg_stat_user_tables holds no row of %s", name)
		}
		var d [8]int64
		for i := range d {
			if d[i] = at[i] - bt[i]; d[i] < 0 {
				return nil, fmt.Errorf("table counters decreased: %s", name)
			}
		}
		delta := writesRowsDelta{NTupIns: d[0], NTupUpd: d[1], NTupHotUpd: d[2], NTupDel: d[3],
			VacuumCount: d[4], AutovacuumCount: d[5], AnalyzeCount: d[6], AutoanalyzeCount: d[7]}
		if delta.NTupUpd != 0 {
			share := float64(delta.NTupHotUpd) / float64(delta.NTupUpd)
			delta.HotShare = &share
		}
		rows[name] = delta
	}
	return rows, nil
}

type writesState struct {
	Issues         []writesStateIssue `json:"issues"`
	IssueCount     int64              `json:"issue_count"`
	SideCount      int64              `json:"side_count"`
	SideMismatches int64              `json:"side_mismatches"`
}

type writesStateIssue struct {
	Key           string  `json:"key"`
	Status        string  `json:"status"`
	Rank          string  `json:"rank"`
	UpdatedAt     string  `json:"updated_at"`
	LastSeq       int64   `json:"last_seq"`
	SideUpdatedAt *string `json:"side_updated_at"`
}

type writesProof struct {
	Issues        int `json:"issues"`
	ExactSideRows int `json:"exact_side_rows"`
}

type writesComparison struct {
	OffPhases              []string                      `json:"off_phases"`
	OnPhase                string                        `json:"on_phase"`
	CheckpointConfounded   bool                          `json:"checkpoint_confounded"`
	WALSource              string                        `json:"wal_source"`
	LatencyMs              map[string]map[string]float64 `json:"latency_ms"`
	QuietCorrectedPerWrite map[string]map[string]float64 `json:"quiet_corrected_per_http_write"`
	OnMinusOff             map[string]map[string]float64 `json:"on_minus_off_quiet_corrected_per_http_write"`
	SideHotShareOn         *float64                      `json:"side_hot_share_on"`
	IssuesHotShare         map[string]*float64           `json:"issues_hot_share"`
}

type writesHTTPEntry struct {
	RequestNumber  int            `json:"request_number"`
	Phase          string         `json:"phase"`
	Stage          string         `json:"stage"`
	Kind           string         `json:"kind"`
	Index          int            `json:"index"`
	Method         string         `json:"method"`
	Path           string         `json:"path"`
	Request        map[string]any `json:"request"`
	StartedEpoch   float64        `json:"started_epoch"`
	Success        bool           `json:"success"`
	Status         int            `json:"status,omitempty"`
	LatencySeconds float64        `json:"latency_seconds"`
	Response       any            `json:"response,omitempty"`
	ResponseBody   *string        `json:"response_body,omitempty"`
	Error          string         `json:"error,omitempty"`
	EndedEpoch     float64        `json:"ended_epoch"`

	latency time.Duration
	answer  map[string]any
}

type writesSQLEntry struct {
	Number       int             `json:"number"`
	Label        string          `json:"label"`
	StartedEpoch float64         `json:"started_epoch"`
	EndedEpoch   float64         `json:"ended_epoch"`
	Result       json.RawMessage `json:"result,omitempty"`
	Error        string          `json:"error,omitempty"`
}

type writesMeta struct {
	ServerVersion     string            `json:"server_version"`
	ServerVersionNum  int               `json:"server_version_num"`
	Database          string            `json:"database"`
	LCCollate         string            `json:"lc_collate"`
	LocaleProvider    string            `json:"locale_provider"`
	LCCtype           string            `json:"lc_ctype"`
	HasCheckpointer   bool              `json:"has_checkpointer"`
	SideName          string            `json:"side_name"`
	Side              *writesMetaSide   `json:"side"`
	SideColumns       []writesColumn    `json:"side_columns"`
	SideIndexes       []writesMetaIndex `json:"side_indexes"`
	Triggers          map[string]string `json:"triggers"`
	Walinspect        *writesWalinspect `json:"walinspect"`
	CheckpointTimeout string            `json:"checkpoint_timeout"`
	MaxWALSize        string            `json:"max_wal_size"`
}

type writesMetaSide struct {
	Kind        string   `json:"kind"`
	Persistence string   `json:"persistence"`
	Reloptions  []string `json:"reloptions"`
}

type writesColumn struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type writesMetaIndex struct {
	Primary    bool   `json:"primary"`
	Valid      bool   `json:"valid"`
	Definition string `json:"definition"`
}

type writesWalinspect struct {
	Schema    string `json:"schema"`
	Functions []struct {
		Name      string `json:"name"`
		Arguments string `json:"arguments"`
		Allowed   bool   `json:"allowed"`
	} `json:"functions"`
}

func (s *writesMetaSide) options() map[string]string {
	options := map[string]string{}
	for _, o := range s.Reloptions {
		k, v, _ := strings.Cut(o, "=")
		options[k] = v
	}
	return options
}

// refusal is the first reason the database cannot be measured: the side table, its triggers and
// pg_walinspect must be those the report reads.
func (m *writesMeta) refusal() error {
	if !writesProductionLocale(m.LCCollate) || !writesProductionLocale(m.LCCtype) || m.LocaleProvider != "c" {
		return errors.New("measurement requires libc en_US.UTF-8 collation and character classification")
	}
	if m.Side == nil || m.Side.Kind != "r" || m.Side.Persistence != "p" {
		return errors.New("the database must hold a logged table public.issue_list_times")
	}
	if !slices.Equal(m.SideColumns, []writesColumn{{"key", "text"}, {"updated_at", "timestamp with time zone"}, {"closed_at", "timestamp with time zone"}}) {
		return errors.New("issue_list_times must hold only key text, updated_at and closed_at timestamptz")
	}
	if m.Side.options()["fillfactor"] != "90" {
		return errors.New("issue_list_times must have fillfactor 90")
	}
	if len(m.SideIndexes) != 1 || !m.SideIndexes[0].Primary || !m.SideIndexes[0].Valid || !writesKeyIndex.MatchString(m.SideIndexes[0].Definition) {
		return errors.New("issue_list_times must have only its primary-key index on key")
	}
	if len(m.Triggers) != len(writesTriggers) || m.Triggers[writesTriggers[0]] != "O" || m.Triggers[writesTriggers[1]] != "O" {
		return fmt.Errorf("issues must carry both enabled triggers of migration 20261220171500: %v", m.Triggers)
	}
	needed := map[string]string{"pg_get_wal_records_info": "pg_lsn, pg_lsn", "pg_get_wal_block_info": "pg_lsn, pg_lsn, boolean"}
	if m.Walinspect != nil {
		for _, f := range m.Walinspect.Functions {
			if f.Allowed && needed[f.Name] == f.Arguments {
				delete(needed, f.Name)
			}
		}
	}
	if m.Walinspect == nil || len(needed) > 0 {
		return errors.New("pg_walinspect must be installed in the database with pg_get_wal_records_info(pg_lsn, pg_lsn) and pg_get_wal_block_info(pg_lsn, pg_lsn, boolean) executable: the report reads issue_list_times's WAL from them")
	}
	return nil
}

// writesProductionLocale says whether name is production's locale, en_US.UTF-8, in any spelling of
// its encoding (en_US.UTF8, en_US.utf8): a copy keeps the name the server that made it wrote.
func writesProductionLocale(name string) bool {
	return strings.EqualFold(strings.ReplaceAll(name, "-", ""), "en_US.utf8")
}

// writesPhaseFigures is one phase's figures; p50, p95 and p99 are nearest-rank over its measured
// writes.
type writesPhaseFigures struct {
	Phase             string  `json:"phase"`
	Writes            int     `json:"writes"`
	P50Ms             float64 `json:"p50_ms"`
	P95Ms             float64 `json:"p95_ms"`
	P99Ms             float64 `json:"p99_ms"`
	WALBytesPerWrite  float64 `json:"wal_bytes_per_write"`
	SideBytesPerWrite float64 `json:"side_wal_bytes_per_write"`

	p50, p95, p99 time.Duration
}

func writesLatencies(phase string, latencies []time.Duration) writesPhaseFigures {
	ns := make([]int64, len(latencies))
	for i, d := range latencies {
		ns[i] = int64(d)
	}
	p := percentilesOf(ns)
	f := writesPhaseFigures{Phase: phase, Writes: len(latencies), p50: time.Duration(p.P50), p95: time.Duration(p.P95), p99: time.Duration(p.P99)}
	f.P50Ms, f.P95Ms, f.P99Ms = writesMs(f.p50), writesMs(f.p95), writesMs(f.p99)
	return f
}

func writesMs(d time.Duration) float64 { return d.Seconds() * 1000 }

type writesKindReport struct {
	Kind              string               `json:"kind"`
	With              writesPhaseFigures   `json:"with_triggers"`
	Without           []writesPhaseFigures `json:"without_triggers"`
	SideRecords       int64                `json:"side_wal_records"`
	SideBytes         int64                `json:"side_wal_bytes"`
	SideBytesPerWrite float64              `json:"side_wal_bytes_per_write"`
	SideShare         float64              `json:"side_share_of_wal_with_triggers"`
	DailyRate         int64                `json:"production_writes_a_day"`
	DailyBytes        float64              `json:"side_wal_bytes_a_day_at_ten_times"`
}

type writesReport struct {
	Kinds      []writesKindReport `json:"kinds"`
	DailyBytes float64            `json:"side_wal_bytes_a_day_at_ten_times"`
}

// reportWrites fills in each kind's side WAL a write, its share of the phase's WAL and its bytes a
// day at ten times production's writes, and sums the days over the kinds. It judges nothing.
func reportWrites(kinds []writesKindReport) writesReport {
	var r writesReport
	for _, k := range kinds {
		k.DailyRate = writesDailyRates[k.Kind]
		if k.With.Writes > 0 {
			k.SideBytesPerWrite = float64(k.SideBytes) / float64(k.With.Writes)
			k.DailyBytes = float64(k.SideBytes) * writesTenTimes * float64(k.DailyRate) / float64(k.With.Writes)
		}
		if k.With.WALBytesPerWrite > 0 {
			k.SideShare = k.SideBytesPerWrite / k.With.WALBytesPerWrite
		}
		r.DailyBytes += k.DailyBytes
		r.Kinds = append(r.Kinds, k)
	}
	return r
}

// writeWritesReport writes the report as Markdown: the kinds' latencies, the side table's WAL, and
// last the line `continuation-writes: done`.
func writeWritesReport(w io.Writer, r writesReport) error {
	var b strings.Builder
	b.WriteString("Each cell is p50 / p95 / p99 in ms, by nearest rank over the phase's measured writes.\n\n")
	b.WriteString("| kind | with the triggers | without, before | without, after |\n| --- | --- | --- | --- |\n")
	figures := func(f writesPhaseFigures) string {
		return fmt.Sprintf("%.1f / %.1f / %.1f (`%s`)", f.P50Ms, f.P95Ms, f.P99Ms, f.Phase)
	}
	for _, k := range r.Kinds {
		without := []string{"-", "-"}
		for i, f := range k.Without[:min(len(k.Without), 2)] {
			without[i] = figures(f)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", k.Kind, figures(k.With), without[0], without[1])
	}
	b.WriteString("\nThe WAL of issue_list_times (the records of its heap, its index and its TOAST, from pg_walinspect) in each kind's phase with the triggers, its share of that phase's WAL a write, and its bytes a day at ten times production's writes; beside it all of each phase's WAL a write:\n\n")
	b.WriteString("| kind | writes | its records | its bytes | its bytes a write | its share | all WAL bytes a write without / with / without | production's writes a day | its bytes a day at ten times |\n| --- | ---: | ---: | ---: | ---: | ---: | --- | ---: | ---: |\n")
	for _, k := range r.Kinds {
		all := []string{"-", fmt.Sprintf("%.1f", k.With.WALBytesPerWrite), "-"}
		for i, f := range k.Without[:min(len(k.Without), 2)] {
			all[2*i] = fmt.Sprintf("%.1f", f.WALBytesPerWrite)
		}
		fmt.Fprintf(&b, "| %s | %d | %d | %d | %.1f | %.1f%% | %s | %d | %.0f |\n", k.Kind, k.With.Writes, k.SideRecords, k.SideBytes, k.SideBytesPerWrite,
			100*k.SideShare, strings.Join(all, " / "), k.DailyRate, k.DailyBytes)
	}
	fmt.Fprintf(&b, "\nSummed over the kinds: %.0f bytes a day (%.3f GiB) at ten times production's writes.\n", r.DailyBytes, r.DailyBytes/writesGiB)
	b.WriteString("\ncontinuation-writes: done\n")
	_, err := io.WriteString(w, b.String())
	return err
}

type continuationWrites struct {
	base       string
	dsn        string
	out        string
	count      int
	project    string
	createdKey *regexp.Regexp
	api        *api
	clock      clock.Clock
	conn       *pgx.Conn
	nonce      string
	slot       string
	secrets    []string

	sqlNumber  int
	httpNumber int
	fileErr    error
	attempts   []*writesHTTPEntry

	triggerAttempted   bool
	slotCreated        bool
	autovacuumChanged  bool
	originalAutovacuum *string
	inspectSchema      string
	sideName           string
	checkpointView     string

	pick        kindsPick
	closePool   []string
	closeNext   int
	closedKeys  map[string]bool
	createdKeys map[string]bool
	commentIDs  map[string]bool
	lastPatch   map[string]map[string]any

	summary writesSummary
}

// runContinuationWrites is `loadgen continuation-writes`: 1,000 writes of each kind (an event
// append, a status change that does not close, a close, a rank change, a create) as person-0 on
// issues of one project, one at a time, in three phases each, without the triggers of
// issue_list_times, with them, and without them again, each after a CHECKPOINT and a quiet window;
// the WAL of each phase by relation from pg_walinspect, kept by a temporary physical slot that the
// run's session owns, so the WAL goes free with that session even where cleanup cannot run; and the
// report of each kind's latencies and of the side table's WAL, which judges nothing. It exits with an
// error only on a harness failure, and prints `continuation-writes: done` last on success. On every
// way out, a TERM or an INT among them, it puts the triggers, the side table's autovacuum and its
// rows back through fresh sessions within writesCleanupTimeout.
func runContinuationWrites(args []string) error {
	fs := flag.NewFlagSet("continuation-writes", flag.ExitOnError)
	base := fs.String("url", "", "Dispatch's base URL on this machine's loopback, written to as person-0 (X-Dispatch-User)")
	pgFile := fs.String("pg-file", "", "file holding the postgres:// URL of the database Dispatch serves, as a role that may alter issues and issue_list_times, run CHECKPOINT, make a replication slot and execute pg_walinspect's functions")
	project := fs.String("project", "", "the project whose issues the writes go to and in which they create issues: the largest, whose list the cost run timed")
	out := fs.String("out", "", "an empty directory, made where missing, for summary.json, report.md, http.jsonl, snapshots.jsonl, sequence.jsonl, sql.jsonl, meta.json and each window's <phase>-wal.json")
	count := fs.Int("count", 1000, "the measured writes of each kind in each of its three phases")
	node := fs.String("node", "", "the node the run's pod runs on (the Job's spec.nodeName), which summary.json and report.md name")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *out == "" || *project == "" {
		return errors.New("continuation-writes takes -url, -pg-file, -project and -out")
	}
	if *count <= 0 {
		return fmt.Errorf("-count %d is not positive", *count)
	}
	baseURL, err := loopbackBase(*base)
	if err != nil {
		return err
	}
	var dsn string
	if err := readRequiredCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &dsn}); err != nil {
		return err
	}
	secrets, err := writesURLSecrets(dsn)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if entries, err := os.ReadDir(*out); err != nil {
		return err
	} else if len(entries) > 0 {
		return fmt.Errorf("-out %s is not empty: it would mix this run's evidence with an earlier run's", *out)
	}
	// pgx takes PGOPTIONS from the environment; the run's sessions hold only the settings it gives them.
	if err := os.Unsetenv("PGOPTIONS"); err != nil {
		return err
	}
	nonce := make([]byte, 16)
	_, _ = rand.Read(nonce)
	w := &continuationWrites{
		base: baseURL, dsn: dsn, out: *out, count: *count, project: *project, secrets: secrets,
		createdKey: regexp.MustCompile("^" + regexp.QuoteMeta(*project) + "-[0-9]+$"),
		nonce:      hex.EncodeToString(nonce),
		api:        newAPI(baseURL, "", 1),
		clock:      clock.Real(),
		closedKeys: map[string]bool{}, createdKeys: map[string]bool{}, commentIDs: map[string]bool{},
		lastPatch: map[string]map[string]any{},
	}
	w.api.client.Timeout = writesHTTPTimeout
	w.slot = "zz_continuation_writes_" + w.nonce[:20]
	w.summary = writesSummary{
		SchemaVersion: 1, Status: "running", RunNonce: w.nonce, Node: *node, BaseURL: baseURL, Project: *project,
		Triggers: writesTriggers, CheckpointBeforeEachQuietWindow: true, CountPerKindPerState: *count,
		Phases: []*writesPhase{}, Comparisons: map[string]*writesComparison{}, Cleanup: []writesCleanup{},
		Limitations: []string{
			"One database and the same four keys of the project; no database restore between arms.",
			"Status and rank are normalized before each arm; append history, creates, caches, heap layout and FPI history accumulate.",
			"Arm order is counterbalanced by kind, not a repeated randomized experiment.",
			"WAL ranges and pg_stat_wal are cluster-wide, not proof of the emitting process or HTTP transaction.",
			"Relation WAL bytes count the whole record once per referenced relation; relation totals are not additive, and the side table's WAL sums its relations' rows, so it can only count high.",
			"Quiet-window subtraction is an estimate; raw values, negative corrections, FPI and checkpoint counters are retained.",
			"Only the side table has autovacuum disabled; issues maintenance remains unchanged and is reported.",
			"pg_stat_force_next_flush affects only the run's own backend; HTTP backend counters are read after idle and stable checks.",
			"Warm-up, normalization, side-row synchronization and trigger DDL are outside measured ranges.",
			"TERM and INT attempt restoration within 25 seconds; SIGKILL, database unavailability or conflicting locks can leave triggers disabled or side-table autovacuum changed and require operator repair. The temporary WAL slot ends with its owning database session.",
		},
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	return w.run(ctx)
}

// writesURLSecrets is dsn and the password it gives, decoded and escaped as a URL's user
// information or query holds it, which nothing the run writes may hold.
func writesURLSecrets(dsn string) ([]string, error) {
	config, ok := parsePG(dsn)
	if !ok || strings.ContainsAny(dsn, "\r\n") {
		return nil, errors.New("-pg-file must hold one postgres:// or postgresql:// URL")
	}
	secrets := []string{dsn}
	if pw := config.Password; pw != "" {
		secrets = append(secrets, pw, strings.TrimPrefix(url.UserPassword("", pw).String(), ":"), url.QueryEscape(pw))
	}
	return secrets, nil
}

func (w *continuationWrites) redact(text string) string {
	for _, s := range w.secrets {
		if s != "" {
			text = strings.ReplaceAll(text, s, "[REDACTED]")
		}
	}
	text = writesPostgresURL.ReplaceAllString(text, "[REDACTED_POSTGRES_URL]")
	return writesPasswordText.ReplaceAllString(text, "${1}[REDACTED]")
}

func (w *continuationWrites) cleanValue(v any) any {
	switch v := v.(type) {
	case string:
		return w.redact(v)
	case map[string]any:
		for k, item := range v {
			v[k] = w.cleanValue(item)
		}
	case []any:
		for i, item := range v {
			v[i] = w.cleanValue(item)
		}
	}
	return v
}

// cleanJSON is v as JSON with every string redacted.
func (w *continuationWrites) cleanJSON(v any, indent bool) ([]byte, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var tree any
	if err := writesDecodeJSON(b, &tree); err != nil {
		return nil, err
	}
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if indent {
		enc.SetIndent("", "  ")
	}
	if err := enc.Encode(w.cleanValue(tree)); err != nil {
		return nil, err
	}
	return out.Bytes(), nil
}

// writesDecodeJSON decodes the one JSON value b holds, its numbers as json.Number where v leaves
// their type open.
func writesDecodeJSON(b []byte, v any) error {
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()
	if err := d.Decode(v); err != nil {
		return err
	}
	if _, err := d.Token(); err != io.EOF {
		return errors.New("data after the JSON value")
	}
	return nil
}

// keepFileErr keeps the first failure to write evidence, which persist answers: a run whose
// evidence is incomplete is a harness failure.
func (w *continuationWrites) keepFileErr(name string, err error) {
	if err != nil && w.fileErr == nil {
		w.fileErr = fmt.Errorf("write %s: %w", filepath.Join(w.out, name), err)
	}
}

func (w *continuationWrites) save(name string, v any) {
	b, err := w.cleanJSON(v, true)
	if err == nil {
		err = writeFileAtomic(filepath.Join(w.out, name), b)
	}
	w.keepFileErr(name, err)
}

func (w *continuationWrites) appendJSONL(name string, v any) {
	b, err := w.cleanJSON(v, false)
	if err == nil {
		var f *os.File
		if f, err = os.OpenFile(filepath.Join(w.out, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644); err == nil {
			_, err = f.Write(b)
			if closeErr := f.Close(); err == nil {
				err = closeErr
			}
		}
	}
	w.keepFileErr(name, err)
}

func (w *continuationWrites) event(action string, fields map[string]any) {
	entry := map[string]any{"epoch": writesEpoch(time.Now()), "action": action}
	maps.Copy(entry, fields)
	w.appendJSONL("sequence.jsonl", entry)
}

func (w *continuationWrites) persist() error {
	w.save("summary.json", &w.summary)
	return w.fileErr
}

func writesEpoch(t time.Time) float64 { return float64(t.UnixNano()) / 1e9 }

// A cancelled statement can close its session, so restoration uses fresh connections.
func (w *continuationWrites) connect(ctx context.Context) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(w.dsn)
	if err != nil {
		return nil, fmt.Errorf("parse the -pg-file URL: %s", w.redact(err.Error()))
	}
	config.ConnectTimeout = 10 * time.Second
	config.RuntimeParams["application_name"] = w.slot
	config.RuntimeParams["statement_timeout"] = "60s"
	config.RuntimeParams["lock_timeout"] = "5s"
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		return nil, fmt.Errorf("connect to the Postgres -pg-file names: %s", w.redact(err.Error()))
	}
	return conn, nil
}

// sql runs one labelled statement through run and keeps its time, its JSON answer or its error in
// sql.jsonl.
func (w *continuationWrites) sql(ctx context.Context, label string, run func(ctx context.Context) ([]byte, error)) ([]byte, error) {
	w.sqlNumber++
	started := time.Now()
	raw, err := run(ctx)
	entry := writesSQLEntry{Number: w.sqlNumber, Label: label, StartedEpoch: writesEpoch(started), EndedEpoch: writesEpoch(time.Now())}
	if err != nil {
		entry.Error = err.Error()
	} else if json.Valid(raw) {
		entry.Result = raw
	}
	w.appendJSONL("sql.jsonl", entry)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", label, err)
	}
	return raw, nil
}

func (w *continuationWrites) sqlJSON(ctx context.Context, label, statement string, dest any, args ...any) error {
	raw, err := w.sql(ctx, label, func(ctx context.Context) ([]byte, error) {
		var raw []byte
		err := w.conn.QueryRow(ctx, statement, args...).Scan(&raw)
		return raw, err
	})
	if err != nil {
		return err
	}
	if err := writesDecodeJSON(raw, dest); err != nil {
		return fmt.Errorf("%s: invalid JSON result: %w", label, err)
	}
	return nil
}

func (w *continuationWrites) exec(ctx context.Context, label, statement string, args ...any) error {
	_, err := w.sql(ctx, label, func(ctx context.Context) ([]byte, error) {
		_, err := w.conn.Exec(ctx, statement, args...)
		return nil, err
	})
	return err
}

func (w *continuationWrites) run(ctx context.Context) error {
	w.summary.StartedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if err := w.persist(); err != nil {
		return err
	}
	cleaned := false
	defer func() {
		if !cleaned {
			w.cleanup()
		}
	}()
	err := w.measureAll(ctx)
	if err != nil && ctx.Err() != nil {
		err = fmt.Errorf("%w: %w", context.Cause(ctx), err)
	}
	if err != nil {
		for _, p := range w.summary.Phases {
			if p.Status != "complete" {
				p.Status = "failed"
			}
		}
		w.summary.Status, w.summary.Error = "failed", w.redact(err.Error())
		w.event("abort", map[string]any{"error": w.summary.Error})
	} else {
		w.summary.Status = "complete"
	}
	w.cleanup()
	cleaned = true
	w.summary.EndedAt = time.Now().UTC().Format(time.RFC3339Nano)
	if w.summary.Status == "complete" {
		r := w.report()
		w.summary.Report = &r
	}
	persistErr := w.persist()
	writeErr := errors.Join(persistErr, w.writeReport())
	if w.summary.Status != "complete" {
		var why []string
		if w.summary.Error != "" {
			why = append(why, w.summary.Error)
		}
		for _, c := range w.summary.Cleanup {
			if !c.Success {
				why = append(why, "cleanup "+c.Action+": "+c.Error)
			}
		}
		if writeErr != nil {
			why = append(why, w.redact(writeErr.Error()))
		}
		return errors.New(strings.Join(why, "; "))
	}
	if writeErr != nil {
		return errors.New(w.redact(writeErr.Error()))
	}
	return writeWritesReport(os.Stdout, *w.summary.Report)
}

func (w *continuationWrites) measureAll(ctx context.Context) error {
	conn, err := w.connect(ctx)
	if err != nil {
		return err
	}
	w.conn = conn
	if err := w.setup(ctx); err != nil {
		return err
	}
	ordinal := 0
	for _, kind := range writesKinds {
		for _, enabled := range []bool{false, true, false} {
			ordinal++
			if err := w.measure(ctx, ordinal, kind, enabled); err != nil {
				return err
			}
			w.compare()
			if err := w.persist(); err != nil {
				return err
			}
		}
	}
	return nil
}

func (w *continuationWrites) setup(ctx context.Context) error {
	raw, err := w.sql(ctx, "preflight", func(ctx context.Context) ([]byte, error) {
		var raw []byte
		err := w.conn.QueryRow(ctx, writesPreflightStatement).Scan(&raw)
		return raw, err
	})
	if err != nil {
		return err
	}
	w.save("meta.json", json.RawMessage(raw))
	var meta writesMeta
	if err := writesDecodeJSON(raw, &meta); err != nil {
		return fmt.Errorf("preflight: invalid JSON result: %w", err)
	}
	if err := meta.refusal(); err != nil {
		return err
	}
	var capabilities map[string]bool
	if err := w.sqlJSON(ctx, "capabilities", writesCapabilitiesStatement, &capabilities); err != nil {
		return err
	}
	for _, capability := range []string{
		"physical replication slot", "CHECKPOINT", "alter issues and issue_list_times",
		"read issues, events and side rows", "synchronize side rows", "read WAL and table statistics",
		"writable primary with replication slots",
	} {
		if !capabilities[capability] {
			return fmt.Errorf("preflight requires %s capability before changing the database", capability)
		}
	}
	fmt.Printf("continuation-writes: preflight: PostgreSQL %s, %s; checkpoint_timeout %s, max_wal_size %s\n", meta.ServerVersion, meta.LCCollate, meta.CheckpointTimeout, meta.MaxWALSize)
	w.sideName, w.inspectSchema = meta.SideName, meta.Walinspect.Schema
	w.checkpointView = "pg_catalog.pg_stat_bgwriter"
	if meta.HasCheckpointer {
		w.checkpointView = "pg_catalog.pg_stat_checkpointer"
	}
	if v, ok := meta.Side.options()["autovacuum_enabled"]; ok {
		w.originalAutovacuum = &v
	}
	// Session ownership releases retained WAL even if the process cannot run cleanup.
	var slot any
	if err := w.sqlJSON(ctx, "retain-wal", "select to_json(s) from pg_create_physical_replication_slot($1::text::name, true, true) s", &slot, w.slot); err != nil {
		return err
	}
	w.slotCreated = true
	w.summary.OwnedReplicationSlot = w.slot
	w.summary.WALSource = "pg_walinspect exact before-to-stable LSN ranges, retained by one connection-owned temporary physical slot"
	// An autovacuum of the side table inside a phase would be charged to that phase's writes.
	if w.originalAutovacuum == nil || *w.originalAutovacuum != "false" {
		w.autovacuumChanged = true
		if err := w.exec(ctx, "side-autovacuum-off", "alter table public.issue_list_times set (autovacuum_enabled = false)"); err != nil {
			return err
		}
	}
	if _, err := w.sql(ctx, "pick-issues", func(ctx context.Context) ([]byte, error) {
		var err error
		if w.pick, err = pickKindsIssues(ctx, w.conn, w.project, nil); err != nil {
			return nil, err
		}
		return json.Marshal(w.pick)
	}); err != nil {
		return err
	}
	need := 3*(w.count+writesWarmup) + 50
	picks := []string{w.pick.Append.Key, w.pick.Rank.Key, w.pick.Anchor.Key, w.pick.Status.Key}
	if err := w.sqlJSON(ctx, "pick-close-pool", writesClosePoolStatement, &w.closePool, picks, need, w.project); err != nil {
		return err
	}
	if len(w.closePool) < need {
		return fmt.Errorf("%s holds %d open leaf issues to close, fewer than %d", w.project, len(w.closePool), need)
	}
	w.summary.Pick, w.summary.Statuses = w.pick, []string{w.pick.Status.Status, w.pick.OtherStatus()}
	w.summary.WarmupRequestsPerArm, w.summary.ClosePool = writesWarmup, len(w.closePool)
	for _, kind := range writesKinds {
		w.summary.Sequence = append(w.summary.Sequence, writesSequence{Kind: kind, States: []bool{false, true, false}})
	}
	w.triggerAttempted = true
	if err := w.persist(); err != nil {
		return err
	}
	return w.walQuiet(ctx)
}

func (w *continuationWrites) snapshot(ctx context.Context, label string) (*writesSnapshot, error) {
	for _, statement := range []string{"select pg_stat_force_next_flush()", "select pg_stat_clear_snapshot()"} {
		if _, err := w.conn.Exec(ctx, statement); err != nil {
			return nil, fmt.Errorf("%s: %w", label, err)
		}
	}
	s := &writesSnapshot{}
	if err := w.sqlJSON(ctx, label, fmt.Sprintf(writesSnapshotStatement, w.checkpointView), s); err != nil {
		return nil, err
	}
	s.Label = label
	w.appendJSONL("snapshots.jsonl", s)
	return s, nil
}

// settled waits until Dispatch's backends have flushed their table counters (writesSettle).
func (w *continuationWrites) settled(ctx context.Context, label string) (*writesSnapshot, *writesStable, error) {
	stopped := w.clock.Now()
	w.event("idle_for_http_backend_statistics", map[string]any{"label": label, "minimum_seconds": writesSettle.Flush.Seconds()})
	suffix := "-idle"
	previous, last, err := settle(ctx, writesSettle, w.clock, func(ctx context.Context) (*writesSnapshot, error) {
		s, err := w.snapshot(ctx, label+suffix)
		suffix = "-stable"
		return s, err
	}, func(a, b *writesSnapshot) (bool, error) {
		moved, err := writesCountersMoved(a, b)
		return !moved, err
	})
	if errors.Is(err, errUnsettled) {
		return nil, nil, fmt.Errorf("table counters did not stabilize after HTTP idle: %s: %w", label, err)
	}
	if err != nil {
		return nil, nil, err
	}
	return last, &writesStable{IdleSeconds: w.clock.Now().Sub(stopped).Seconds(), LastTwo: [2]*writesSnapshot{previous, last}}, nil
}

func (w *continuationWrites) walQuiet(ctx context.Context) error {
	span, waited, err := writesGate.wait(ctx, w.clock, func(ctx context.Context) (walCount, error) {
		s, err := w.snapshot(ctx, "quiet-gate")
		if err != nil {
			return walCount{}, err
		}
		records, ok := writesInteger(s.WAL["wal_records"])
		if !ok {
			return walCount{}, fmt.Errorf("quiet-gate: pg_stat_wal's wal_records is %v, not an integer", s.WAL["wal_records"])
		}
		return walCount{Records: records, Epoch: s.Epoch}, nil
	})
	if err != nil {
		return err
	}
	w.event("quiet_gate", map[string]any{"records": span.Records, "span_seconds": span.Seconds, "records_per_second": span.rate(), "waited_seconds": waited.Seconds()})
	return nil
}

// inspect reads the WAL from before to after with pg_walinspect: its records in all and by record
// type, and by relation (readWALRelations), in one transaction under writesInspectTimeout.
func (w *continuationWrites) inspect(ctx context.Context, label string, before, after *writesSnapshot) (*writesInspection, error) {
	data := &writesInspection{ByRecordType: []writesRecordType{}, ByRelation: []walRelation{}}
	if before.LSN != after.LSN {
		statement := fmt.Sprintf(writesRecordsStatement, pgx.Identifier{w.inspectSchema}.Sanitize())
		var relations []walRelation
		raw, err := w.sql(ctx, label+"-walinspect", func(ctx context.Context) ([]byte, error) {
			var raw []byte
			err := pgx.BeginFunc(ctx, w.conn, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, "set local statement_timeout = '"+writesInspectTimeout+"'"); err != nil {
					return err
				}
				if err := tx.QueryRow(ctx, statement, before.LSN, after.LSN).Scan(&raw); err != nil {
					return err
				}
				var err error
				relations, err = readWALRelations(ctx, tx, w.inspectSchema, before.LSN, after.LSN)
				return err
			})
			return raw, err
		})
		if err != nil {
			return nil, err
		}
		if err := writesDecodeJSON(raw, data); err != nil {
			return nil, fmt.Errorf("%s-walinspect: invalid JSON result: %w", label, err)
		}
		data.ByRelation = relations
		for _, r := range relations {
			data.Totals.FPIImages += r.FPIImages
		}
	}
	data.FromLSN, data.ToLSN, data.SpanSeconds = before.LSN, after.LSN, after.Epoch-before.Epoch
	w.save(label+"-wal.json", data)
	return data, nil
}

func (w *continuationWrites) selectedState(ctx context.Context, label string) (*writesState, error) {
	var s writesState
	keys := []string{w.pick.Status.Key, w.pick.Append.Key, w.pick.Rank.Key, w.pick.Anchor.Key}
	if err := w.sqlJSON(ctx, label, writesStateStatement, &s, keys); err != nil {
		return nil, err
	}
	return &s, nil
}

// target is the key of the issue a write of kind changes: the pick's Append issue for an append,
// its Status issue for a status change and its Rank issue for a rank change.
func (w *continuationWrites) target(kind string) string {
	switch kind {
	case "append":
		return w.pick.Append.Key
	case "status":
		return w.pick.Status.Key
	}
	return w.pick.Rank.Key
}

func (w *continuationWrites) writeKind(ctx context.Context, phase, stage, kind string, index int) (*writesHTTPEntry, error) {
	method, path := http.MethodPatch, ""
	var payload map[string]any
	switch kind {
	case "append":
		method, path = http.MethodPost, "/api/v1/issues/"+w.pick.Append.Key+"/comments"
		payload = map[string]any{"body": "Reviewed the proposed scheduling change and checked the dependency order against the current plan. " +
			"The worker should preserve existing assignments while recording the new result for the next review. " +
			fmt.Sprintf("Measurement %s %s-%s %d.", w.nonce, phase, stage, index)}
	case "create":
		method, path = http.MethodPost, "/api/v1/issues"
		payload = kindsCreateBody(w.project, w.nonce+phase+stage+strconv.Itoa(index), 24)
	case "close":
		if w.closeNext >= len(w.closePool) {
			return nil, errors.New("the pool of open issues to close is spent")
		}
		path = "/api/v1/issues/" + w.closePool[w.closeNext]
		w.closeNext++
		payload = map[string]any{"status": "done"}
	case "status":
		path = "/api/v1/issues/" + w.pick.Status.Key
		current := any(w.pick.Status.Status)
		if last, ok := w.lastPatch[w.pick.Status.Key]["status"]; ok {
			current = last
		}
		next := "todo"
		if current == "todo" {
			next = "backlog"
		}
		payload = map[string]any{"status": next}
	default:
		path, payload = "/api/v1/issues/"+w.pick.Rank.Key, kindsRankBody(index, w.pick.Anchor.Key)
	}
	return w.send(ctx, phase, stage, kind, index, method, path, payload)
}

// send sends one write and keeps it in http.jsonl, its latency from the request to the answer's
// last byte, whatever its outcome.
func (w *continuationWrites) send(ctx context.Context, phase, stage, kind string, index int, method, path string, payload map[string]any) (*writesHTTPEntry, error) {
	w.httpNumber++
	entry := &writesHTTPEntry{RequestNumber: w.httpNumber, Phase: phase, Stage: stage, Kind: kind, Index: index,
		Method: method, Path: path, Request: payload, StartedEpoch: writesEpoch(time.Now())}
	started := time.Now()
	err := w.exchange(ctx, entry)
	if entry.latency == 0 {
		entry.latency = time.Since(started)
	}
	if err == nil {
		err = w.checkAnswer(kind, stage, path, payload, entry.answer)
	}
	entry.LatencySeconds, entry.EndedEpoch = entry.latency.Seconds(), writesEpoch(time.Now())
	if err != nil {
		entry.Error = w.redact(err.Error())
	} else {
		entry.Success = true
	}
	w.attempts = append(w.attempts, entry)
	w.appendJSONL("http.jsonl", entry)
	if err != nil {
		return nil, fmt.Errorf("HTTP write failed; see http.jsonl request %d", entry.RequestNumber)
	}
	return entry, nil
}

// exchange sends entry's request as person-0 (api.call) and keeps its status, its latency from the
// request to the answer's last byte, and its answer.
func (w *continuationWrites) exchange(ctx context.Context, entry *writesHTTPEntry) error {
	res := w.api.call(ctx, entry.Method, entry.Path, who{person: "person-0"}, entry.Request)
	entry.latency, entry.Status = time.Duration(res.end-res.start), res.status
	if res.err != nil {
		return res.err
	}
	var answer any
	if writesDecodeJSON(res.body, &answer) == nil {
		entry.Response = answer
	} else {
		text := string(res.body)
		entry.ResponseBody = &text
	}
	if !res.ok() {
		return fmt.Errorf("HTTP refusal, request %d", entry.RequestNumber)
	}
	object, ok := answer.(map[string]any)
	if !ok {
		return fmt.Errorf("HTTP success did not contain an object, request %d", entry.RequestNumber)
	}
	entry.answer = object
	return nil
}

// checkAnswer refuses an answer that does not prove the write it answers: a new comment, a new
// issue of the project, a newly closed issue, or a change of the target issue's status or rank.
func (w *continuationWrites) checkAnswer(kind, stage, path string, payload, answer map[string]any) error {
	same := reflect.DeepEqual
	switch kind {
	case "append":
		id, _ := answer["id"].(string)
		if id == "" || w.commentIDs[id] || !same(answer["body"], payload["body"]) || !same(answer["issue_key"], w.pick.Append.Key) {
			return errors.New("comment response did not prove a new matching comment")
		}
		w.commentIDs[id] = true
	case "create":
		key, _ := answer["key"].(string)
		if !w.createdKey.MatchString(key) || w.createdKeys[key] || !same(answer["title"], payload["title"]) || !same(answer["project"], w.project) {
			return errors.New("create response did not prove a new matching issue of the project")
		}
		w.createdKeys[key] = true
	case "close":
		key := path[strings.LastIndex(path, "/")+1:]
		if !same(answer["key"], key) || !same(answer["status"], "done") || !writesTruthy(answer["closed_at"]) || w.closedKeys[key] {
			return errors.New("close response did not prove the issue closed")
		}
		w.closedKeys[key] = true
	default:
		key := w.target(kind)
		if !same(answer["key"], key) {
			return errors.New("patch response named a different issue")
		}
		if kind == "status" && !same(answer["status"], payload["status"]) {
			return errors.New("status response did not match the requested status")
		}
		if old := w.lastPatch[key]; len(old) > 0 && stage != "normalize" {
			field := "rank"
			if kind == "status" {
				field = "status"
			}
			seq, isInt := writesInteger(answer["last_seq"])
			oldSeq, oldIsInt := int64(-1), true
			if v, ok := old["last_seq"]; ok {
				oldSeq, oldIsInt = writesInteger(v)
			}
			if same(answer[field], old[field]) || same(answer["updated_at"], old["updated_at"]) || !isInt || !oldIsInt || seq <= oldSeq {
				return errors.New("patch response did not prove a changed issue")
			}
		}
		w.lastPatch[key] = answer
	}
	return nil
}

func writesInteger(v any) (int64, bool) {
	n, ok := v.(json.Number)
	if !ok {
		return 0, false
	}
	i, err := n.Int64()
	return i, err == nil
}

func writesTruthy(v any) bool {
	switch v := v.(type) {
	case nil:
		return false
	case string:
		return v != ""
	case bool:
		return v
	}
	return true
}

func (w *continuationWrites) setTriggers(ctx context.Context, tx pgx.Tx, enabled bool) error {
	verb := "disable"
	if enabled {
		verb = "enable"
	}
	_, err := tx.Exec(ctx, fmt.Sprintf(writesTriggersStatement, verb))
	return err
}

// prepare puts the phase's arm in place outside the measured range: the triggers off while status
// and rank go back to where every arm starts, then the triggers as the phase has them with the side
// table synchronized in one transaction, and the warm-up.
func (w *continuationWrites) prepare(ctx context.Context, phase, kind string, enabled bool) error {
	w.event("prepare_arm", map[string]any{"phase": phase, "kind": kind, "trigger": enabled})
	if err := w.exec(ctx, "trigger-off", fmt.Sprintf(writesTriggersStatement, "disable")); err != nil {
		return err
	}
	if kind == "status" {
		if _, err := w.send(ctx, phase, "normalize", kind, -1, http.MethodPatch, "/api/v1/issues/"+w.pick.Status.Key, map[string]any{"status": w.pick.Status.Status}); err != nil {
			return err
		}
	}
	if kind == "rank" {
		for i := range 2 {
			if _, err := w.send(ctx, phase, "normalize", kind, -1, http.MethodPatch, "/api/v1/issues/"+w.pick.Rank.Key, kindsRankBody(i, w.pick.Anchor.Key)); err != nil {
				return err
			}
		}
	}
	if _, err := w.sql(ctx, "synchronize-side", func(ctx context.Context) ([]byte, error) {
		var raw []byte
		err := pgx.BeginFunc(ctx, w.conn, func(tx pgx.Tx) error {
			if err := w.setTriggers(ctx, tx, enabled); err != nil {
				return err
			}
			return tx.QueryRow(ctx, writesSyncStatement).Scan(&raw)
		})
		return raw, err
	}); err != nil {
		return err
	}
	w.event("warmup_start", map[string]any{"phase": phase, "requests": writesWarmup, "trigger": enabled})
	for index := range writesWarmup {
		if _, err := w.writeKind(ctx, phase, "warmup", kind, index); err != nil {
			return err
		}
	}
	if _, _, err := w.settled(ctx, phase+"-warmup"); err != nil {
		return err
	}
	w.event("warmup_end", map[string]any{"phase": phase})
	return nil
}

// quietWindow checkpoints and then watches the database for writesQuietWindow, until a window
// writes at most writesGate's bound of WAL records a second and moves no table counter.
func (w *continuationWrites) quietWindow(ctx context.Context, p *writesPhase) error {
	for attempt := 1; ; attempt++ {
		if err := w.exec(ctx, fmt.Sprintf("%s-checkpoint-%d", p.Phase, attempt), "checkpoint"); err != nil {
			return err
		}
		before, err := w.snapshot(ctx, p.Phase+"-quiet-before")
		if err != nil {
			return err
		}
		w.event("quiet_window_start", map[string]any{"phase": p.Phase, "seconds": writesQuietWindow.Seconds(), "attempt": attempt})
		if err := w.clock.Sleep(ctx, writesQuietWindow); err != nil {
			return err
		}
		after, err := w.snapshot(ctx, p.Phase+"-quiet-after")
		if err != nil {
			return err
		}
		quiet, err := writesWALDeltaOf(before, after)
		if err != nil {
			return err
		}
		exact, err := w.inspect(ctx, fmt.Sprintf("%s-quiet-%d", p.Phase, attempt), before, after)
		if err != nil {
			return err
		}
		moved, err := writesCountersMoved(before, after)
		if err != nil {
			return err
		}
		rate := float64(quiet.Records) / quiet.SpanSeconds
		p.QuietAttempts = append(p.QuietAttempts, writesQuietAttempt{Attempt: attempt, PgStatWAL: quiet, Exact: exact, CountersMoved: moved, RecordsPerSecond: rate})
		if !moved && rate <= writesGate.Bound {
			p.Quiet = &writesQuiet{PgStatWAL: quiet, Exact: exact}
			return nil
		}
		// Autovacuum of the rows the previous arm changed, or a periodic server pass, can land in
		// the window; that background would be charged to this arm's writes, so wait it out.
		if err := w.persist(); err != nil {
			return err
		}
		fmt.Printf("continuation-writes: %s: quiet window %d disturbed (%.1f WAL records a second, table counters moved: %t)\n", p.Phase, attempt, rate, moved)
		if attempt == writesQuietTries {
			return fmt.Errorf("quiet window disturbed in all %d attempts: %s", writesQuietTries, p.Phase)
		}
		if err := w.walQuiet(ctx); err != nil {
			return err
		}
	}
}

func (w *continuationWrites) measure(ctx context.Context, ordinal int, kind string, enabled bool) error {
	state := "off"
	if enabled {
		state = "on"
	}
	name := fmt.Sprintf("%02d-%s-%s", ordinal, kind, state)
	p := &writesPhase{Phase: name, Kind: kind, Trigger: enabled, Status: "preparing"}
	w.summary.Phases = append(w.summary.Phases, p)
	if err := w.persist(); err != nil {
		return err
	}
	fmt.Printf("continuation-writes: %s: preparing, the triggers %s\n", name, state)
	if err := w.prepare(ctx, name, kind, enabled); err != nil {
		return err
	}
	var err error
	if p.StateBefore, err = w.selectedState(ctx, name+"-state-before"); err != nil {
		return err
	}
	if err := w.quietWindow(ctx, p); err != nil {
		return err
	}
	w.attempts = nil
	before, err := w.snapshot(ctx, name+"-before")
	if err != nil {
		return err
	}
	p.Before, p.Status, p.HTTP = before, "measuring", &writesHTTP{}
	if err := w.persist(); err != nil {
		return err
	}
	w.event("measured_writes_start", map[string]any{"phase": name, "trigger": enabled, "count": w.count})
	var successes []*writesHTTPEntry
	var failure error
	for index := range w.count {
		p.HTTP.Attempted++
		entry, err := w.writeKind(ctx, name, "measured", kind, index)
		if err != nil {
			failure = err
			p.Error = w.redact(err.Error())
			break
		}
		successes = append(successes, entry)
		p.HTTP.Succeeded++
	}
	w.event("measured_writes_end", map[string]any{"phase": name, "attempted": p.HTTP.Attempted, "succeeded": p.HTTP.Succeeded})
	if p.HTTPEnd, err = w.snapshot(ctx, name+"-http-end"); err != nil {
		return err
	}
	if p.After, p.StableReadings, err = w.settled(ctx, name+"-after"); err != nil {
		return err
	}
	stats, err := writesWALDeltaOf(before, p.After)
	if err != nil {
		return err
	}
	exact, err := w.inspect(ctx, name, before, p.After)
	if err != nil {
		return err
	}
	if p.Rows, err = writesRowsDeltaOf(before, p.After); err != nil {
		return err
	}
	w.recordLatencies(p, successes)
	p.WAL = &writesPhaseWAL{Method: "pg_walinspect", PgStatWALRaw: stats, Exact: exact, SideTable: writesSideWAL{Table: w.sideName}}
	p.WAL.SideTable.Records, p.WAL.SideTable.Bytes = walOfTable(exact.ByRelation, w.sideName)
	if n := len(successes); n > 0 && failure == nil {
		p.WAL.PgStatWALPerWrite, p.WAL.PgStatWALQuietCorrected = writesWALPerWrite(stats.metrics(), p.Quiet.PgStatWAL.metrics(), stats.SpanSeconds, p.Quiet.PgStatWAL.SpanSeconds, n)
		p.WAL.ExactPerWrite, p.WAL.ExactQuietCorrected = writesWALPerWrite(exact.Totals.metrics(), p.Quiet.Exact.Totals.metrics(), exact.SpanSeconds, p.Quiet.Exact.SpanSeconds, n)
	}
	p.CheckpointDelta = map[string]int64{}
	for _, field := range writesCheckpointFields {
		b, inBefore := writesInteger(before.Checkpoints[field])
		a, inAfter := writesInteger(p.After.Checkpoints[field])
		if inBefore && inAfter {
			p.CheckpointDelta[field] = a - b
			p.CheckpointConfounded = p.CheckpointConfounded || a != b
		}
	}
	if p.StateAfter, err = w.selectedState(ctx, name+"-state-after"); err != nil {
		return err
	}
	if failure == nil {
		if err := w.validate(ctx, p, successes); err != nil {
			failure = err
			p.Error = w.redact(err.Error())
		}
	}
	p.Status = "complete"
	if failure != nil {
		p.Status = "failed"
	}
	if err := w.persist(); err != nil {
		return err
	}
	f := writesLatencies(name, p.latencies)
	fmt.Printf("continuation-writes: %s: %s, %d of %d writes; p50 %.1f ms, p95 %.1f ms, p99 %.1f ms; WAL %d bytes, issue_list_times %d bytes\n",
		name, p.Status, p.HTTP.Succeeded, p.HTTP.Attempted, f.P50Ms, f.P95Ms, f.P99Ms, exact.Totals.Bytes, p.WAL.SideTable.Bytes)
	return failure
}

// recordLatencies keeps the latencies of every measured attempt, refusals among them.
func (w *continuationWrites) recordLatencies(p *writesPhase, successes []*writesHTTPEntry) {
	p.HTTP.StatusCounts = map[string]int{}
	p.latencies = nil
	for _, e := range w.attempts {
		status := "transport_error"
		if e.Status != 0 {
			status = strconv.Itoa(e.Status)
		}
		p.HTTP.StatusCounts[status]++
		p.latencies = append(p.latencies, e.latency)
	}
	p.HTTP.LatencyPopulation = "all measured attempts, including refusals and transport errors"
	if len(p.latencies) > 0 {
		f := writesLatencies(p.Phase, p.latencies)
		var sum time.Duration
		for _, d := range p.latencies {
			sum += d
		}
		p.HTTP.LatencySeconds = &writesLatencySeconds{
			Min: slices.Min(p.latencies).Seconds(), Mean: sum.Seconds() / float64(len(p.latencies)),
			P50: f.p50.Seconds(), P95: f.p95.Seconds(), P99: f.p99.Seconds(), Max: slices.Max(p.latencies).Seconds(),
		}
	}
	if len(successes) > 0 {
		var sum time.Duration
		for _, e := range successes {
			sum += e.latency
		}
		mean := sum.Seconds() / float64(len(successes))
		p.HTTP.SuccessfulMeanLatencySeconds = &mean
	}
}

// writesWALPerWrite is raw over n writes, and raw less the background's rate over raw's span.
func writesWALPerWrite(raw, background map[string]float64, rawSpan, backgroundSpan float64, n int) (plain, corrected map[string]float64) {
	plain, corrected = map[string]float64{}, map[string]float64{}
	for field, value := range raw {
		plain[field] = value / float64(n)
		corrected[field] = (value - background[field]/backgroundSpan*rawSpan) / float64(n)
	}
	return plain, corrected
}

// walOfTable sums the records and bytes of the rows whose owning table is table: its heap, its
// indexes, its TOAST table and the TOAST table's index.
func walOfTable(rows []walRelation, table string) (records, bytes int64) {
	for _, r := range rows {
		if r.OwningTable != nil && *r.OwningTable == table {
			records += r.Records
			bytes += r.Bytes
		}
	}
	return records, bytes
}

// validate refuses a phase whose database does not hold what its successful writes say they did.
func (w *continuationWrites) validate(ctx context.Context, p *writesPhase, successes []*writesHTTPEntry) error {
	n := len(successes)
	switch p.Kind {
	case "create":
		var keys []string
		for _, e := range successes {
			key, _ := e.answer["key"].(string)
			keys = append(keys, key)
		}
		p.CreatedRows = &writesProof{}
		if err := w.sqlJSON(ctx, p.Phase+"-created-proof", writesCreatedProofStatement, p.CreatedRows, keys); err != nil {
			return err
		}
		if p.CreatedRows.Issues != n {
			return errors.New("created issue rows do not match successful HTTP writes")
		}
	case "close":
		var keys []string
		for _, e := range successes {
			keys = append(keys, e.Path[strings.LastIndex(e.Path, "/")+1:])
		}
		p.ClosedRows = &writesProof{}
		if err := w.sqlJSON(ctx, p.Phase+"-closed-proof", writesClosedProofStatement, p.ClosedRows, keys); err != nil {
			return err
		}
		if p.ClosedRows.Issues != n {
			return errors.New("closed issue rows do not match successful HTTP writes")
		}
		if p.Trigger && p.ClosedRows.ExactSideRows != n {
			return errors.New("trigger-on side rows do not hold the closed issues' updated_at and closed_at")
		}
	default:
		key := w.target(p.Kind)
		before := slices.IndexFunc(p.StateBefore.Issues, func(i writesStateIssue) bool { return i.Key == key })
		after := slices.IndexFunc(p.StateAfter.Issues, func(i writesStateIssue) bool { return i.Key == key })
		if before < 0 || after < 0 {
			return fmt.Errorf("the state of %s holds no row of the target issue %s", p.Phase, key)
		}
		b, a := p.StateBefore.Issues[before], p.StateAfter.Issues[after]
		delta := a.LastSeq - b.LastSeq
		p.TargetSequenceDelta = &delta
		if delta < int64(n) || a.UpdatedAt == b.UpdatedAt {
			return errors.New("target issue did not record all successful writes")
		}
	}
	side := p.Rows["issue_list_times"]
	switch {
	case !p.Trigger:
		if side.NTupIns != 0 || side.NTupUpd != 0 || side.NTupDel != 0 {
			return errors.New("side table changed while the measurement trigger was off")
		}
	case p.StateAfter.SideMismatches != 0:
		return errors.New("trigger-on side timestamps are not exactly equal to issues.updated_at")
	case p.Kind == "create":
		if side.NTupIns != int64(n) || p.CreatedRows.ExactSideRows != n {
			return errors.New("trigger-on side insert counts do not match created issues")
		}
	default:
		if side.NTupIns != 0 || side.NTupUpd < int64(n) {
			return errors.New("trigger-on side updates do not cover the successful HTTP writes")
		}
	}
	return nil
}

func (w *continuationWrites) compare() {
	for _, kind := range writesKinds {
		var done, offs []*writesPhase
		var on *writesPhase
		for _, p := range w.summary.Phases {
			if p.Kind != kind || p.Status != "complete" {
				continue
			}
			done = append(done, p)
			if !p.Trigger {
				offs = append(offs, p)
			} else if on == nil {
				on = p
			}
		}
		if on == nil || len(offs) == 0 {
			continue
		}
		perWrite := func(p *writesPhase) map[string]float64 {
			return map[string]float64{"bytes": p.WAL.ExactQuietCorrected["bytes"], "records": p.WAL.ExactQuietCorrected["records"]}
		}
		c := &writesComparison{OnPhase: on.Phase, WALSource: "exact", LatencyMs: map[string]map[string]float64{},
			QuietCorrectedPerWrite: map[string]map[string]float64{}, OnMinusOff: map[string]map[string]float64{},
			SideHotShareOn: on.Rows["issue_list_times"].HotShare, IssuesHotShare: map[string]*float64{}}
		for _, p := range done {
			c.CheckpointConfounded = c.CheckpointConfounded || p.CheckpointConfounded
			l := p.HTTP.LatencySeconds
			c.LatencyMs[p.Phase] = map[string]float64{"p50": l.P50 * 1000, "p95": l.P95 * 1000, "p99": l.P99 * 1000}
			c.QuietCorrectedPerWrite[p.Phase] = perWrite(p)
			c.IssuesHotShare[p.Phase] = p.Rows["issues"].HotShare
		}
		for _, p := range offs {
			c.OffPhases = append(c.OffPhases, p.Phase)
			onWAL, offWAL := perWrite(on), perWrite(p)
			c.OnMinusOff[p.Phase] = map[string]float64{"bytes": onWAL["bytes"] - offWAL["bytes"], "records": onWAL["records"] - offWAL["records"]}
		}
		w.summary.Comparisons[kind] = c
	}
}

func (w *continuationWrites) report() writesReport {
	var kinds []writesKindReport
	for _, kind := range writesKinds {
		k := writesKindReport{Kind: kind}
		for _, p := range w.summary.Phases {
			if p.Kind != kind || p.Status != "complete" {
				continue
			}
			f := writesLatencies(p.Phase, p.latencies)
			f.Writes = p.HTTP.Succeeded
			f.WALBytesPerWrite = p.WAL.ExactPerWrite["bytes"]
			if f.Writes > 0 {
				f.SideBytesPerWrite = float64(p.WAL.SideTable.Bytes) / float64(f.Writes)
			}
			if p.Trigger {
				k.With, k.SideRecords, k.SideBytes = f, p.WAL.SideTable.Records, p.WAL.SideTable.Bytes
			} else {
				k.Without = append(k.Without, f)
			}
		}
		kinds = append(kinds, k)
	}
	return reportWrites(kinds)
}

func (w *continuationWrites) cleanup() {
	ctx, cancel := context.WithTimeout(context.Background(), writesCleanupTimeout)
	defer cancel()
	if w.conn != nil {
		closeCtx, closeCancel := context.WithTimeout(ctx, time.Second)
		_ = w.conn.Close(closeCtx)
		closeCancel()
		// pgx can still be cancelling asynchronously after marking a connection closed.
		_ = w.conn.PgConn().Conn().Close()
	}
	type action struct {
		label   string
		timeout time.Duration
		run     func(ctx context.Context, conn *pgx.Conn) error
	}
	var actions []action
	if w.triggerAttempted {
		actions = append(actions, action{"enable-migration-triggers", 5 * time.Second, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, fmt.Sprintf(writesTriggersStatement, "enable"))
			return err
		}})
	}
	if w.autovacuumChanged {
		statement := "alter table public.issue_list_times reset (autovacuum_enabled)"
		if w.originalAutovacuum != nil {
			statement = "alter table public.issue_list_times set (autovacuum_enabled = '" + strings.ReplaceAll(*w.originalAutovacuum, "'", "''") + "')"
		}
		actions = append(actions, action{"restore-side-autovacuum", 5 * time.Second, func(ctx context.Context, conn *pgx.Conn) error {
			_, err := conn.Exec(ctx, statement)
			return err
		}})
	}
	if w.triggerAttempted {
		// Commit trigger restoration before a full-table repair that can fail or time out.
		actions = append(actions, action{"synchronize-side-rows", 10 * time.Second, func(ctx context.Context, conn *pgx.Conn) error {
			return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
				// Without this lock a trigger can write a newer row than the repair's snapshot.
				if _, err := tx.Exec(ctx, "lock table public.issues in share row exclusive mode"); err != nil {
					return err
				}
				_, err := tx.Exec(ctx, writesSyncStatement)
				return err
			})
		}})
	}
	if w.slotCreated {
		actions = append(actions, action{"remove-own-slot", 2 * time.Second, func(ctx context.Context, conn *pgx.Conn) error {
			ticker := time.NewTicker(20 * time.Millisecond)
			defer ticker.Stop()
			for {
				var retained bool
				if err := conn.QueryRow(ctx, "select exists (select from pg_replication_slots where slot_name = $1)", w.slot).Scan(&retained); err != nil {
					return err
				}
				if !retained {
					return nil
				}
				select {
				case <-ctx.Done():
					return fmt.Errorf("the temporary WAL slot still exists after closing its owning connection: %w", ctx.Err())
				case <-ticker.C:
				}
			}
		}})
	}
	for _, a := range actions {
		actionCtx, actionCancel := context.WithTimeout(ctx, a.timeout)
		_, err := w.sql(actionCtx, a.label, func(ctx context.Context) ([]byte, error) {
			connectCtx, connectCancel := context.WithTimeout(ctx, 2*time.Second)
			conn, err := w.connect(connectCtx)
			connectCancel()
			if err != nil {
				return nil, err
			}
			defer func() {
				_ = conn.Close(ctx)
				_ = conn.PgConn().Conn().Close()
			}()
			return nil, a.run(ctx, conn)
		})
		actionCancel()
		c := writesCleanup{Action: a.label, Success: err == nil}
		if err != nil {
			c.Error = w.redact(err.Error())
			w.summary.Status = "failed"
		}
		w.summary.Cleanup = append(w.summary.Cleanup, c)
		fmt.Printf("continuation-writes: cleanup %s: success %t\n", a.label, c.Success)
	}
}

func (w *continuationWrites) writeReport() error {
	var b strings.Builder
	s := w.summary
	fmt.Fprintf(&b, "# The write cost of issue_list_times (loadgen continuation-writes), run %s\n\n", s.RunNonce)
	fmt.Fprintf(&b, "Dispatch at %s, written as person-0 one request at a time: %d measured writes of each kind in each of its phases without the triggers, with them and without them again, each after %d warm-up writes, a CHECKPOINT and a quiet window. Started %s, ended %s.\n\n",
		s.BaseURL, s.CountPerKindPerState, writesWarmup, s.StartedAt, s.EndedAt)
	if s.Node != "" {
		fmt.Fprintf(&b, "The run's pod ran on the node `%s`.\n\n", s.Node)
	}
	fmt.Fprintf(&b, "Status: %s.\n", s.Status)
	if s.Error != "" {
		fmt.Fprintf(&b, "\nThe run failed: %s\n", s.Error)
	}
	for _, c := range s.Cleanup {
		if !c.Success {
			fmt.Fprintf(&b, "\nCleanup %s failed: %s\n", c.Action, c.Error)
		}
	}
	if s.Report != nil {
		b.WriteString("\n## The writes\n\n")
		if err := writeWritesReport(&b, *s.Report); err != nil {
			return err
		}
	}
	err := writeFileAtomic(filepath.Join(w.out, "report.md"), []byte(w.redact(b.String())))
	w.keepFileErr("report.md", err)
	return err
}
