// Package sidebyside holds the files that the side-by-side run (cmd/dispatch-side-by-side) and the
// list, record and serve modes of package api's test binary exchange, and the change log both read.
//
// The run builds that test binary at a pull request's base and at its head. The base's binary
// lists the mounts and the worlds (ListTest). For each world, in processes of the world's own, it
// then records every request the drives of the selected mounts send there: each request a drive's
// Setup sends, and the request it then sends as each caller, each with the answer the recorder's own
// server gave (RecordTest). The world's seed is its database once built, before any Setup: the
// recorder writes WorldFile and waits for the run's ClonedFile before it runs the drives. It keeps
// the world's fakes up while the run sends. Each side's binary then serves the world on a clone of
// the seed (ServeTest). Each mode runs only when its flag names its file.
//
// ComparisonContext shares the run's reply, published-envelope and stored-row comparison with
// fixture drivers, retaining one logical pair's learned identities and measured clock windows.
package sidebyside

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Form is the version of the files. A binary refuses a file of another form.
const Form = 9

// The flags and tests of package api's test binary.
const (
	ListFlag   = "side-by-side-list"
	RecordFlag = "side-by-side-record"
	ServeFlag  = "side-by-side-serve"

	ListTest   = "TestSideBySideList"
	RecordTest = "TestSideBySideRecord"
	ServeTest  = "TestSideBySideServe"
)

// The files of a world's recording directory. The run writes Selection before the recorder starts;
// the recorder writes WorldFile once the world is built, and waits until the run has copied its
// database and written ClonedFile. It writes RequestsFile as it goes, then RecordFile once the
// world's drives have run and its fakes serve. It appends to ProgressFile a line as each drive
// starts, so that a run that stops shows where, and its world's server writes ServerLogFile
// (ServerLog), so that an answer the run did not expect shows its cause.
const (
	SelectionFile = "selection.json"
	WorldFile     = "world.json"
	ClonedFile    = "world.cloned"
	RequestsFile  = "requests.jsonl"
	RecordFile    = "record.json"
	ProgressFile  = "progress.log"
	ServerLogFile = "server.log"
)

// ServerLog is the handler of a world's servers' log, the recorder's and each side's: it writes to w, as JSON lines, each line
// at warning level or above, and each line whose status is a server fault (5xx), such as the
// access-log line of a request whose handler failed, which follows the handler's own line naming
// the error.
func ServerLog(w io.Writer) slog.Handler {
	return serverLog{next: slog.NewJSONHandler(w, &slog.HandlerOptions{Level: slog.LevelInfo})}
}

type serverLog struct {
	next slog.Handler
	// fault is a server fault's status among the attributes the logger was given.
	fault bool
}

func (h serverLog) Enabled(ctx context.Context, level slog.Level) bool {
	return h.next.Enabled(ctx, level)
}

func (h serverLog) Handle(ctx context.Context, record slog.Record) error {
	keep := h.fault || record.Level >= slog.LevelWarn
	record.Attrs(func(attr slog.Attr) bool {
		keep = keep || serverFault(attr)
		return !keep
	})
	if !keep {
		return nil
	}
	return h.next.Handle(ctx, record)
}

func (h serverLog) WithAttrs(attrs []slog.Attr) slog.Handler {
	return serverLog{next: h.next.WithAttrs(attrs), fault: h.fault || slices.ContainsFunc(attrs, serverFault)}
}

func (h serverLog) WithGroup(name string) slog.Handler {
	return serverLog{next: h.next.WithGroup(name), fault: h.fault}
}

func serverFault(attr slog.Attr) bool {
	if attr.Key != "status" {
		return false
	}
	switch value := attr.Value.Resolve(); value.Kind() {
	case slog.KindInt64:
		return value.Int64() >= http.StatusInternalServerError
	case slog.KindUint64:
		return value.Uint64() >= http.StatusInternalServerError
	default:
		return false
	}
}

// Mount is one route of the route table, or one of the two sockets.
type Mount struct {
	Method  string `json:"method"`
	Pattern string `json:"pattern"`
	// Hook is a test hook's route, which only a server with the test hooks on mounts.
	Hook bool `json:"hook,omitempty"`
	// Writes is a route whose request may change a stored row.
	Writes bool `json:"writes,omitempty"`
	Socket bool `json:"socket,omitempty"`
	// Driven is a route a drive holds a request for.
	Driven bool `json:"driven"`
	// Refusals are the refusals the route declares.
	Refusals []Refusal `json:"refusals,omitempty"`
	// Optional are the parts of a request that the route declares and does not require (OptionalOf).
	Optional []string `json:"optional,omitempty"`
}

// Refusal is a refusal a route declares: its status, and its code, or, for a route that declares a
// body's shape and no code, the shape's name and the members every body of it holds.
type Refusal struct {
	Status  int      `json:"status"`
	Code    string   `json:"code,omitempty"`
	Shape   string   `json:"shape,omitempty"`
	Members []string `json:"members,omitempty"`
}

// Name is the mount's "METHOD pattern".
func (m Mount) Name() string { return m.Method + " " + m.Pattern }

// List is the list mode's file.
type List struct {
	Form   int     `json:"form"`
	Mounts []Mount `json:"mounts"`
	// Worlds names each world the recorder can build.
	Worlds []string `json:"worlds"`
	// Steps is each step of the v2 tour.
	Steps []Step `json:"steps"`
}

// Step is a step of the v2 tour: the mount it sends its request to, its name there, and the file of
// package api that adds it.
type Step struct {
	Mount string `json:"mount"`
	Name  string `json:"name"`
	File  string `json:"file"`
}

// Selection names the world a recorder records and the mounts whose drives it sends there, by
// Mount.Name.
type Selection struct {
	Form   int      `json:"form"`
	World  string   `json:"world"`
	Mounts []string `json:"mounts"`
	// Plan is the plan the recorder sends requests of, or nil.
	Plan *Plan `json:"plan,omitempty"`
}

// Request is one line of RequestsFile: one request the recorder's own server served, as a drive
// sent it, with the answer it got.
type Request struct {
	World string `json:"world"`
	// Mount is the route of the drive that sent the request, and Step the v2 tour's step it
	// belongs to, if any.
	Mount string `json:"mount"`
	Step  string `json:"step,omitempty"`
	// Caller is the kind of caller the drive's own request is sent as.
	Caller string `json:"caller"`
	// Setup numbers the requests a drive's Setup sends before its own, from 1; it is 0 for the
	// drive's own request.
	Setup int `json:"setup,omitempty"`
	// Kind is what the drive's own request is sent to show, and Detail which request of that kind.
	Kind   Kind   `json:"kind,omitempty"`
	Detail string `json:"detail,omitempty"`
	// Server names the sign-in server of the world that answers the request: "" for the world's
	// own, or SignInCookie or SignInIAP.
	Server string      `json:"server,omitempty"`
	Method string      `json:"method"`
	Target string      `json:"target"`
	Host   string      `json:"host,omitempty"`
	Header http.Header `json:"header,omitempty"`
	Body   []byte      `json:"body,omitempty"`
	// Pad makes the long body that is sent out of Body.
	Pad    *Pad `json:"pad,omitempty"`
	Writes bool `json:"writes,omitempty"`
	Socket bool `json:"socket,omitempty"`
	// DPoPKey names, in Record.Keys, the key of a broker token's request: the run signs its proof
	// when it sends it, for Method and the world's Origin plus Target's path.
	DPoPKey string `json:"dpop_key,omitempty"`
	// Answer is what the recorder's own server answered: the run learns from it which id each
	// server made in place of the recorder's.
	Answer *Answer `json:"answer,omitempty"`
	// Replay, where it is set, makes the line no request: it holds the rows a drive's Setup wrote
	// through the store between two of its requests, in the order the recorder's change log holds
	// them, which the run writes to each side's clone at this place in the stream.
	Replay []Change `json:"replay,omitempty"`
	// State, where it is set, makes the line no request either: it is what a drive's Setup set in its
	// server's memory or in a fake there, which the run sets on each side at this place in the stream.
	State *State `json:"state,omitempty"`
	// Names are the rows whose ids the line names and no line before it did.
	Names []Name `json:"names,omitempty"`
	// Clock are the times the line names that its drive read from the recorder's clock.
	Clock []ClockTime `json:"clock,omitempty"`
}

// ClockTime is a time a drive read from the recorder's clock to name in a request: the moment Offset
// from then, which the request names as Text, in Layout.
type ClockTime struct {
	Text   string        `json:"text"`
	Offset time.Duration `json:"offset"`
	Layout string        `json:"layout"`
}

// Sent is whether the line is a request, and neither a replay nor a state.
func (r Request) Sent() bool { return r.Replay == nil && r.State == nil }

// State is one thing a drive's Setup sets outside a request and the database: the member that is
// set says what. The recorder sets it on its own world and each side on its own, by the same code.
type State struct {
	// Interests are the topics a session listens to, in the fake Envoy listener.
	Interests *Interests `json:"interests,omitempty"`
	// Secret is what the fake secrets broker answers a route.
	Secret *SecretAnswer `json:"secret,omitempty"`
	// History is a page of a session's history its agent stream answers.
	History *History `json:"history,omitempty"`
	// Receiving is a keyed request's body the server is still reading.
	Receiving *Receiving `json:"receiving,omitempty"`
	// Evicted is a document whose room the server closes.
	Evicted string `json:"evicted,omitempty"`
	// MergeWindow holds the repositories the server's merge window serves.
	MergeWindow *MergeWindow `json:"merge_window,omitempty"`
}

type Interests struct {
	Session string   `json:"session"`
	Topics  []string `json:"topics"`
}

type SecretAnswer struct {
	Method string `json:"method"`
	Path   string `json:"path"`
	Status int    `json:"status"`
	Body   string `json:"body"`
}

type History struct {
	Session string          `json:"session"`
	Before  string          `json:"before"`
	Frame   json.RawMessage `json:"frame"`
}

type Receiving struct {
	Login  string `json:"login"`
	Key    string `json:"key"`
	Read   int64  `json:"read"`
	Length int64  `json:"length"`
}

type MergeWindow struct {
	Repositories []string `json:"repositories"`
}

// Answer is an HTTP answer.
type Answer struct {
	Status int         `json:"status"`
	Header http.Header `json:"header,omitempty"`
	Body   []byte      `json:"body,omitempty"`
	// QuestionMapAAD is the associated data the producer bound a question-map ETag to.
	QuestionMapAAD []byte `json:"question_map_aad,omitempty"`
}

// PlainBody answers what a body holds: a compressed one's text, since two sides that answer alike but
// for the ids they made compress to bytes that show no likeness.
func PlainBody(header http.Header, body []byte) ([]byte, error) {
	if header.Get("Content-Encoding") != "gzip" || len(body) == 0 {
		return body, nil
	}
	packed, err := gzip.NewReader(bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("read a compressed answer: %w", err)
	}
	return io.ReadAll(packed)
}

// The sign-in servers of a world.
const (
	SignInCookie = "cookie"
	SignInIAP    = "iap"
)

// World is one world of the recording: its server's settings, its seed and its fakes.
type World struct {
	Name             string `json:"name"`
	Writes           bool   `json:"writes"`
	Hooks            bool   `json:"hooks"`
	IssueCreateScope bool   `json:"issue_create_scope"`
	Public           bool   `json:"public"`
	// Database is the name of the recorder's database on the recorder's server: the world's seed
	// until the run writes ClonedFile.
	Database string `json:"database"`
	// Fakes is the URL of each fake the world's server calls, by the name the serve mode reads.
	Fakes map[string]string `json:"fakes"`
	// AppKey is the PEM of the GitHub App key the world's server signs with.
	AppKey string `json:"app_key"`
	// Origin is the server's own origin, which a DPoP proof names.
	Origin string `json:"origin"`
	// Armed is each test-hook pause the world's server armed while the world was built: only that
	// server's memory holds it, so the serve mode arms it again on the server it builds.
	Armed []string `json:"armed,omitempty"`
	// Rooms is each document whose room the world's server holds open once the world is built: its
	// drives read the open rooms, and a room holds its document's live text, so the serve mode opens
	// each on the server it builds.
	Rooms []string `json:"rooms,omitempty"`
	// TagKey is the key the world's servers seal a question map's ETag with.
	TagKey []byte `json:"tag_key,omitempty"`
	// GitHubTokenKey is the key the world's servers seal a person's GitHub tokens with.
	GitHubTokenKey []byte `json:"github_token_key,omitempty"`
	// Unset is each field of package api's Deps that the world's server has unset, so what it turns on
	// is served on no side.
	Unset []string `json:"unset,omitempty"`
}

// Record is RecordFile.
type Record struct {
	Form int `json:"form"`
	// World is the world as the drives left it, or nil where no selected mount sends a request there.
	World *World `json:"world,omitempty"`
	// Keys is the PKCS #8 PEM of each key a broker token of the recording is bound to.
	Keys map[string]string `json:"keys"`
	// Unbuilt is each mount of a world whose drive failed to build its request, or that the recorder
	// sends nothing.
	Unbuilt []Unbuilt `json:"unbuilt,omitempty"`
	// Unmade is each kind of request the recorder could not make for a mount it generated requests for.
	Unmade []UnmadeFor `json:"unmade,omitempty"`
}

// UnmadeFor is a kind of request the recorder could not make for one mount.
type UnmadeFor struct {
	Mount string `json:"mount"`
	Unmade
}

// Unbuilt is a mount the recorder built no request for, on one world, and why.
type Unbuilt struct {
	World  string `json:"world"`
	Mount  string `json:"mount"`
	Step   string `json:"step,omitempty"`
	Reason string `json:"reason"`
	// Failed is whether the drive failed, where the recorder else sends the mount nothing by design.
	Failed bool `json:"failed,omitempty"`
}

// ProcessTables are the tables each server's own process writes on its own clock, each with why:
// the run neither replays nor compares their rows.
var ProcessTables = map[string]string{
	"duty_holds":             "a background duty's lease, which each server's own process takes and renews on its own clock",
	"duty_passes":            "when each background duty last ran, on each server's own clock",
	"duty_lease_generations": "the count of the leases taken of each background duty, which each server's own process advances as it takes one",
}

// Serve is the serve mode's file: a world and the clone of its seed that the server serves.
type Serve struct {
	Form        int    `json:"form"`
	World       World  `json:"world"`
	DatabaseURL string `json:"database_url"`
	// Ready is the file the serve mode writes once the world serves, and ServerLog the one the
	// world's server writes its log to (ServerLog).
	Ready     string `json:"ready"`
	ServerLog string `json:"server_log"`
}

// Ready is the serve mode's ready file.
type Ready struct {
	Form int `json:"form"`
	// Control is the control server's URL: POST /settle, POST /state with a State, GET /published,
	// POST /question-map-tag.
	Control string `json:"control"`
	// Servers holds the URL of each of the world's servers, by Request.Server.
	Servers map[string]string `json:"servers"`
	// TagKey is the key this side's servers seal a question map's ETag with.
	TagKey []byte `json:"tag_key,omitempty"`
}

// Published is the control server's answer to GET /published: each envelope the world's server
// published on the bus since the last read, in order: the outbox relay's, and the agent
// publisher's.
type Published struct {
	Outbox []json.RawMessage `json:"outbox"`
	Agents []json.RawMessage `json:"agents"`
	// Resumed are the documents whose settlement the side's settles had to resume, since nothing the side
	// did for a request had begun one.
	Resumed []string `json:"resumed,omitempty"`
}

// Querier is a connection or a pool.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

// changeLog is a table that each row trigger of every table of public writes the table, the
// operation and the row before and after to, in the writing transaction, with the depth the row
// was written at: 1 for a row a statement wrote itself, more for one a trigger's statement wrote. A
// partitioned table's trigger reaches each partition, those made later included. The trigger is
// enabled always, so a session in replica mode writes the log too. An update that leaves a row as
// it was writes nothing.
const changeLog = `
create schema if not exists side_by_side;
create table if not exists side_by_side.changes (
	seq bigserial primary key,
	tbl text not null,
	op text not null,
	old jsonb,
	new jsonb,
	depth int not null,
	xact xid8 not null default pg_current_xact_id()
);
create index if not exists changes_xact on side_by_side.changes (xact);
create or replace function side_by_side.log() returns trigger language plpgsql as $$
declare
	-- A row of a partition fires the partition's own trigger.
	of_table text := coalesce((select relname from pg_class where oid = pg_partition_root(tg_relid)), tg_table_name);
begin
	if tg_level = 'STATEMENT' then
		insert into side_by_side.changes (tbl, op, depth) values (of_table, tg_op, pg_trigger_depth());
	elsif tg_op = 'INSERT' then
		insert into side_by_side.changes (tbl, op, new, depth) values (of_table, tg_op, to_jsonb(new), pg_trigger_depth());
	elsif tg_op = 'UPDATE' then
		if to_jsonb(old) is distinct from to_jsonb(new) then
			insert into side_by_side.changes (tbl, op, old, new, depth) values (of_table, tg_op, to_jsonb(old), to_jsonb(new), pg_trigger_depth());
		end if;
	else
		insert into side_by_side.changes (tbl, op, old, depth) values (of_table, tg_op, to_jsonb(old), pg_trigger_depth());
	end if;
	return null;
end $$;
`

// PublicTables answers the tables of public, a partitioned table once and none of its partitions.
func PublicTables(ctx context.Context, q Querier) ([]string, error) {
	rows, err := q.Query(ctx, `
		select c.relname from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and (c.relkind = 'p' or (c.relkind = 'r' and not c.relispartition))
		order by c.relname`)
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	tables, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the tables: %w", err)
	}
	return tables, nil
}

// InstallChangeLog adds the change log and its triggers to every table of public, and answers the
// tables it watches.
func InstallChangeLog(ctx context.Context, q Querier) ([]string, error) {
	if _, err := q.Exec(ctx, changeLog); err != nil {
		return nil, fmt.Errorf("add the change log: %w", err)
	}
	tables, err := PublicTables(ctx, q)
	if err != nil {
		return nil, err
	}
	for _, table := range tables {
		name := "public." + pgx.Identifier{table}.Sanitize()
		if _, err := q.Exec(ctx, `
			create or replace trigger zz_side_by_side_rows after insert or update or delete on `+name+` for each row execute function side_by_side.log();
			alter table `+name+` enable always trigger zz_side_by_side_rows;
			create or replace trigger zz_side_by_side_truncate after truncate on `+name+` for each statement execute function side_by_side.log();
			alter table `+name+` enable always trigger zz_side_by_side_truncate;`); err != nil {
			return nil, fmt.Errorf("watch the table %s: %w", table, err)
		}
	}
	return tables, nil
}

// ChangeCursor reads each row of the change log once. Rows are numbered (seq) as they are written,
// not as their transactions commit, so a row can become visible after a later-numbered one: the
// cursor holds the snapshot of its last read, and reads each row that snapshot did not show.
type ChangeCursor struct {
	seen string
}

// showsNothing is a snapshot that shows no transaction's rows.
const showsNothing = "1:1:"

// Change is a row of the change log.
type Change struct {
	Table string          `json:"table"`
	Op    string          `json:"op"`
	Old   json.RawMessage `json:"old,omitempty"`
	New   json.RawMessage `json:"new,omitempty"`
	// Depth is the trigger depth the row was written at: 1 where a statement wrote it itself.
	Depth int `json:"depth"`
	// Xact is the transaction that wrote the row.
	Xact string `json:"-"`
}

// Next answers the rows of the change log the cursor has not read, in the order they were logged.
func (c *ChangeCursor) Next(ctx context.Context, q Querier) ([]Change, error) {
	rows, err := q.Query(ctx, `
		select shown.snapshot::text, logged.tbl, logged.op, logged.old, logged.new, logged.depth, logged.xact::text
		from (select pg_current_snapshot() as snapshot) shown
		left join side_by_side.changes logged
			on logged.xact >= pg_snapshot_xmin($1::text::pg_snapshot) and not pg_visible_in_snapshot(logged.xact, $1::text::pg_snapshot)
		order by logged.seq`, cmp.Or(c.seen, showsNothing))
	if err != nil {
		return nil, fmt.Errorf("read the change log: %w", err)
	}
	defer rows.Close()
	var changes []Change
	var snapshot string
	for rows.Next() {
		var table, op, xact *string
		var depth *int
		var old, new []byte
		if err := rows.Scan(&snapshot, &table, &op, &old, &new, &depth, &xact); err != nil {
			return nil, fmt.Errorf("read the change log: %w", err)
		}
		if table != nil {
			changes = append(changes, Change{Table: *table, Op: *op, Old: old, New: new, Depth: *depth, Xact: *xact})
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the change log: %w", err)
	}
	c.seen = snapshot
	return changes, nil
}
