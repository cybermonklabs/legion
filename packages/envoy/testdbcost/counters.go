package testdbcost

import (
	"crypto/sha256"
	"encoding/hex"
	"testing"
	"time"
)

// Counters is one reading of a Postgres server's checkpoint counters and its WAL insertion
// position, with what identifies the server. A reading that failed holds only Unread, its fixed
// reason.
type Counters struct {
	ServerVersionNum int    `json:"server_version_num"`
	SystemIdentifier string `json:"system_identifier"`
	// InstanceID tells apart two servers that share a system identifier, as two servers started
	// on copies of one data directory do (InstanceID).
	InstanceID string `json:"instance_id"`
	// Source is the view the counters were read from: SourceCheckpointer or SourceBgwriter.
	Source       string `json:"source"`
	NumTimed     int64  `json:"num_timed"`
	NumRequested int64  `json:"num_requested"`
	// NumDone counts only the checkpoints that completed, where num_timed and num_requested count
	// skipped ones too. Only PostgreSQL 18 and later have it; it is nil before.
	NumDone        *int64  `json:"num_done"`
	WriteTime      float64 `json:"write_time"`
	SyncTime       float64 `json:"sync_time"`
	BuffersWritten int64   `json:"buffers_written"`
	StatsReset     string  `json:"stats_reset"`
	// WALInsertLSN is the server's WAL insertion position when it was read, the text of the pg_lsn
	// pg_current_wal_insert_lsn() answers (two hexadecimal numbers joined by a slash): the logical
	// end of the log. The difference of two positions of one run of a server, which
	// pg_wal_lsn_diff gives, is the bytes of log the whole server wrote between them. It is nil
	// where the server is in recovery, which has no insertion position, and in a reading that
	// failed.
	WALInsertLSN *string `json:"wal_insert_lsn"`
	Unread       string  `json:"unread,omitempty"`
}

// The views a reading's counters come from: pg_stat_checkpointer from PostgreSQL 17, and
// pg_stat_bgwriter, which held them before.
const (
	SourceCheckpointer = "pg_stat_checkpointer"
	SourceBgwriter     = "pg_stat_bgwriter"
)

// The fixed reasons a reading was not taken, a Counters' Unread.
const (
	UnreadNoReader       = "no reader"
	UnreadConnectFailed  = "connect failed"
	UnreadTimeout        = "timeout"
	UnreadNoCheckpointer = "no pg_stat_checkpointer"
)

// ProbeQuery answers what decides a server's CountersQuery: its server_version_num, whether it
// has pg_stat_checkpointer, and whether that view has num_done.
const ProbeQuery = `select current_setting('server_version_num')::int, ` +
	`to_regclass('pg_catalog.pg_stat_checkpointer') is not null, ` +
	`coalesce((select exists (select 1 from pg_attribute where attrelid = to_regclass('pg_catalog.pg_stat_checkpointer') ` +
	`and attname = 'num_done' and not attisdropped)), false)`

// IdentityQuery answers the three texts InstanceID is made of: the server's system identifier, its
// postmaster's start time and its data directory.
const IdentityQuery = `select (select system_identifier::text from pg_control_system()), ` +
	`pg_postmaster_start_time()::text, current_setting('data_directory')`

// CountersQuery is the query that reads a server's checkpoint counters and its WAL insertion
// position, as ProbeQuery found the server, in the order num_timed, num_requested, num_done,
// write_time, sync_time, buffers_written, stats_reset, wal_insert_lsn: pg_stat_checkpointer with
// num_done on PostgreSQL 18 and later; pg_stat_checkpointer with a null num_done on PostgreSQL 17,
// whose view has none; and on PostgreSQL 16 pg_stat_bgwriter's checkpoint columns, which the later
// view renamed, with a null num_done. The position is pg_current_wal_insert_lsn() as text, and
// null on a server in recovery, where that function fails, so a standby's counters are still
// read.
func CountersQuery(hasCheckpointer, hasNumDone bool) string {
	const position = ", case when pg_is_in_recovery() then null else pg_current_wal_insert_lsn()::text end"
	switch {
	case hasCheckpointer && hasNumDone:
		return "select num_timed, num_requested, num_done, write_time, sync_time, buffers_written, coalesce(stats_reset::text, '')" + position + " from pg_stat_checkpointer"
	case hasCheckpointer:
		return "select num_timed, num_requested, null::bigint, write_time, sync_time, buffers_written, coalesce(stats_reset::text, '')" + position + " from pg_stat_checkpointer"
	default:
		return "select checkpoints_timed, checkpoints_req, null::bigint, checkpoint_write_time, checkpoint_sync_time, buffers_checkpoint, coalesce(stats_reset::text, '')" + position + " from pg_stat_bgwriter"
	}
}

// InstanceID names one run of one server: the first 12 hex digits of the SHA-256 of its system
// identifier, its postmaster's start time and its data directory, one to a line, as IdentityQuery
// answers them. Servers started from copies of one data directory share a system identifier, and
// a server started again on one directory keeps it, so the identifier alone would join them.
func InstanceID(systemID, postmasterStart, dataDir string) string {
	sum := sha256.Sum256([]byte(systemID + "\n" + postmasterStart + "\n" + dataDir))
	return hex.EncodeToString(sum[:6])
}

// ServerReading records one reading of a server the test started itself, its phase "before" for
// the reading taken right after the server starts, before the test's work, and "after" for the one
// taken right before the test stops it: a "server_reading" line of key "own_server" that names
// server, "own:<InstanceID>", and holds read, and that says it failed when read is Unread. The test
// runs CountersQuery with its own client and hands the typed values here.
func ServerReading(t testing.TB, server, phase string, read Counters) {
	dir := directory()
	if dir == "" {
		return
	}
	var test string
	if t != nil {
		test = t.Name()
	}
	record(dir, false, entry{Test: test, Kind: "server_reading", Key: "own_server",
		Attrs: attrMap([]Attr{Server(server), String("phase", phase), {Key: "reading", Value: read}}),
		Start: unixSeconds(time.Now()), Error: read.Unread != ""})
}
