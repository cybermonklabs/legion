// Package sidebyside holds the files that the side-by-side run (cmd/dispatch-side-by-side) and the
// list, record and serve modes of the test binary of api/tests/routes exchange, and the change log both
// read.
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
// Package generate makes the requests the recorder sends out of what a route declares. Package
// comparison compares what two such servers answered, published and stored.
package sidebyside

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// Form is the version of the files. A binary refuses a file of another form.
const Form = 10

// The flags and tests of the test binary of api/tests/routes.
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
// (generate.ServerLog), so that an answer the run did not expect shows its cause.
const (
	SelectionFile = "selection.json"
	WorldFile     = "world.json"
	ClonedFile    = "world.cloned"
	RequestsFile  = "requests.jsonl"
	RecordFile    = "record.json"
	ProgressFile  = "progress.log"
	ServerLogFile = "server.log"
)

// Mount is one route of the route table, or one of the two sockets.
type Mount struct {
	Method   string    `json:"method"`
	Pattern  string    `json:"pattern"`
	Case     string    `json:"case,omitempty"`
	Hook     bool      `json:"hook,omitempty"`
	Writes   bool      `json:"writes,omitempty"`
	Socket   bool      `json:"socket,omitempty"`
	Driven   bool      `json:"driven"`
	Refusals []Refusal `json:"refusals,omitempty"`
	Optional []string  `json:"optional,omitempty"`
}

// Refusal is a refusal a route declares: its status, and its code, or, for a route that declares a
// body's shape and no code, the shape's name and the members every body of it holds.
type Refusal struct {
	Status  int      `json:"status"`
	Code    string   `json:"code,omitempty"`
	Shape   string   `json:"shape,omitempty"`
	Members []string `json:"members,omitempty"`
}

// Name is the mount's "METHOD pattern", and " (case)" after it at a route with cases.
func (m Mount) Name() string {
	if m.Case == "" {
		return m.Method + " " + m.Pattern
	}
	return m.Method + " " + m.Pattern + " (" + m.Case + ")"
}

var wildcard = regexp.MustCompile(`^\{([a-z_]+)(?:\.\.\.)?\}$`)

// PathNames answers the names of the pattern's wildcards.
func PathNames(pattern string) []string {
	var named []string
	for _, segment := range strings.Split(pattern, "/") {
		if found := wildcard.FindStringSubmatch(segment); found != nil {
			named = append(named, found[1])
		}
	}
	return named
}

// List is the list mode's file.
type List struct {
	Form   int      `json:"form"`
	Mounts []Mount  `json:"mounts"`
	Worlds []string `json:"worlds"`
	Steps  []Step   `json:"steps"`
}

// Step is a step of the v2 tour: the mount it sends its request to, its name there, and the file that
// adds it.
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
	Plan   *Plan    `json:"plan,omitempty"`
}

// Request is one line of RequestsFile: one request the recorder's own server served, as a drive
// sent it, with the answer it got.
type Request struct {
	World   string      `json:"world"`
	Mount   string      `json:"mount"`
	Step    string      `json:"step,omitempty"`
	Caller  string      `json:"caller"`
	Setup   int         `json:"setup,omitempty"`
	Kind    Kind        `json:"kind,omitempty"`
	Detail  string      `json:"detail,omitempty"`
	Server  string      `json:"server,omitempty"`
	Method  string      `json:"method"`
	Target  string      `json:"target"`
	Form    *PathForm   `json:"path_form,omitempty"`
	Host    string      `json:"host,omitempty"`
	Header  http.Header `json:"header,omitempty"`
	Body    []byte      `json:"body,omitempty"`
	Pad     *Pad        `json:"pad,omitempty"`
	Writes  bool        `json:"writes,omitempty"`
	Socket  bool        `json:"socket,omitempty"`
	DPoPKey string      `json:"dpop_key,omitempty"`
	Answer  *Answer     `json:"answer,omitempty"`
	Replay  []Change    `json:"replay,omitempty"`
	State   *State      `json:"state,omitempty"`
	Names   []Name      `json:"names,omitempty"`
	Clock   []ClockTime `json:"clock,omitempty"`
}

// Pad makes a long body out of a short one: Filler, Count times, at the offset At. The record holds
// the short body and the pad, since the longest bodies are some tens of megabytes.
type Pad struct {
	At     int    `json:"at"`
	Count  int64  `json:"count"`
	Filler string `json:"filler"`
}

// Of answers body with the filler in its place, and body itself where p is nil.
func (p *Pad) Of(body []byte) []byte {
	if p == nil {
		return body
	}
	long := make([]byte, 0, int64(len(body))+p.Count*int64(len(p.Filler)))
	long = append(long, body[:p.At]...)
	for range p.Count {
		long = append(long, p.Filler...)
	}
	return append(long, body[p.At:]...)
}

// ClockTime is a time by the recorder's clock that a line holds as Text, in Layout: the moment Offset
// from when the line was recorded. A drive read it from that clock to name in a request, or a row
// that the line replays stores it as a deadline (DeadlinesOf).
type ClockTime struct {
	Text   string        `json:"text"`
	Offset time.Duration `json:"offset"`
	Layout string        `json:"layout"`
}

const storedTime = "2006-01-02T15:04:05.999999-07:00"

// DeadlinesOf is each time ahead of now that rows store in a column of times (TimeColumns). A side replays
// the rows later, when a short deadline of the recorder's has passed, so the run moves each to lie as far
// ahead of its own clock. A date too far ahead for a time.Duration to reach stays as it is.
func DeadlinesOf(rows []Change, times map[string]bool, now time.Time) ([]ClockTime, error) {
	var deadlines []ClockTime
	seen := map[string]bool{}
	for _, row := range rows {
		if row.New == nil {
			continue
		}
		var image map[string]any
		if err := json.Unmarshal(row.New, &image); err != nil {
			return nil, fmt.Errorf("read a row of %s: %w", row.Table, err)
		}
		for _, column := range slices.Sorted(maps.Keys(image)) {
			text, _ := image[column].(string)
			at, err := time.Parse(storedTime, text)
			if err != nil || !times[row.Table+"."+column] || !at.After(now) || seen[text] {
				continue
			}
			if ahead := at.Sub(now); now.Add(ahead).Equal(at) {
				seen[text] = true
				deadlines = append(deadlines, ClockTime{Text: text, Offset: ahead, Layout: storedTime})
			}
		}
	}
	return deadlines, nil
}

// Sent is whether the line is a request, and neither a replay nor a state.
func (r Request) Sent() bool { return r.Replay == nil && r.State == nil }

// State is one thing a drive's Setup sets outside a request and the database: the member that is
// set says what. The recorder sets it on its own world and each side on its own, by the same code.
type State struct {
	Interests   *Interests    `json:"interests,omitempty"`
	Secret      *SecretAnswer `json:"secret,omitempty"`
	History     *History      `json:"history,omitempty"`
	Stop        *Stop         `json:"stop,omitempty"`
	Successors  *Successors   `json:"successors,omitempty"`
	Receiving   *Receiving    `json:"receiving,omitempty"`
	Evicted     string        `json:"evicted,omitempty"`
	MergeWindow *MergeWindow  `json:"merge_window,omitempty"`
	Move        *Move         `json:"move,omitempty"`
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

// Stop is what a session answers to a request to stop its turn.
type Stop struct {
	Session string          `json:"session"`
	Frame   json.RawMessage `json:"frame"`
}

// Successors is whether the listener is still reading which sessions follow a session.
type Successors struct {
	Session string `json:"session"`
	Pending bool   `json:"pending"`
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

type Move struct {
	Session      string            `json:"session"`
	Registration map[string]string `json:"registration"`
}

// Answer is an HTTP answer.
type Answer struct {
	Status         int         `json:"status"`
	Header         http.Header `json:"header,omitempty"`
	Body           []byte      `json:"body,omitempty"`
	QuestionMapAAD []byte      `json:"question_map_aad,omitempty"`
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

// World is one world of the recording: its server's settings, its seed and its fakes.
type World struct {
	Name             string            `json:"name"`
	Writes           bool              `json:"writes"`
	Hooks            bool              `json:"hooks"`
	IssueCreateScope bool              `json:"issue_create_scope"`
	Public           bool              `json:"public"`
	Database         string            `json:"database"`
	Fakes            map[string]string `json:"fakes"`
	AppKey           string            `json:"app_key"`
	Origin           string            `json:"origin"`
	Armed            []string          `json:"armed,omitempty"`
	Rooms            []string          `json:"rooms,omitempty"`
	GitHubTokenKey   []byte            `json:"github_token_key,omitempty"`
	Unset            []string          `json:"unset,omitempty"`
}

// Record is RecordFile.
type Record struct {
	Form    int               `json:"form"`
	World   *World            `json:"world,omitempty"`
	Keys    map[string]string `json:"keys"`
	Unbuilt []Unbuilt         `json:"unbuilt,omitempty"`
	Unmade  []UnmadeFor       `json:"unmade,omitempty"`
}

// UnmadeFor is a kind of request the recorder could not make for one mount.
type UnmadeFor struct {
	Mount string `json:"mount"`
	Unmade
}

// Unmade is a kind, or one request of it, that a route's declaration gives nothing to make from.
type Unmade struct {
	Kind   Kind   `json:"kind"`
	Detail string `json:"detail,omitempty"`
	Reason string `json:"reason"`
}

// Unbuilt is a mount the recorder built no request for, on one world, and why. A step that is Sent was
// answered with nothing of what it is for.
type Unbuilt struct {
	World  string `json:"world"`
	Mount  string `json:"mount"`
	Step   string `json:"step,omitempty"`
	Reason string `json:"reason"`
	Failed bool   `json:"failed,omitempty"`
	Sent   bool   `json:"sent,omitempty"`
}

// ProcessTables are the tables each server's own process writes on its own clock, each with why:
// the run neither replays nor compares their rows.
var ProcessTables = map[string]string{
	"duty_holds":             "the lease of a background duty or of one read of GitHub, which each server's own process takes on its own clock",
	"duty_passes":            "when each background duty last ran, on each server's own clock",
	"duty_lease_generations": "the count of the leases taken of each background duty, which each server's own process advances as it takes one",
}

// Serve is the serve mode's file: a world and the clone of its seed that the server serves.
type Serve struct {
	Form        int    `json:"form"`
	World       World  `json:"world"`
	DatabaseURL string `json:"database_url"`
	Ready       string `json:"ready"`
	ServerLog   string `json:"server_log"`
}

// Ready is the serve mode's ready file.
type Ready struct {
	Form    int               `json:"form"`
	Control string            `json:"control"`
	Servers map[string]string `json:"servers"`
	TagKey  []byte            `json:"tag_key,omitempty"`
}

// Published is the control server's answer to GET /published: each envelope the world's server
// published on the bus since the last read, in order: the outbox relay's, and the agent
// publisher's.
type Published struct {
	Outbox  []json.RawMessage `json:"outbox"`
	Agents  []json.RawMessage `json:"agents"`
	Resumed []string          `json:"resumed,omitempty"`
}

// Querier is a connection or a pool.
type Querier interface {
	Exec(ctx context.Context, sql string, arguments ...any) (pgconn.CommandTag, error)
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}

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

// TimeColumns answers the columns of public's tables that hold a moment, each as <table>.<column>.
func TimeColumns(ctx context.Context, q Querier) (map[string]bool, error) {
	rows, err := q.Query(ctx, `
		select c.relname || '.' || a.attname from pg_attribute a join pg_class c on c.oid = a.attrelid join pg_namespace n on n.oid = c.relnamespace
		where n.nspname = 'public' and c.relkind in ('r', 'p') and a.atttypid = 'timestamptz'::regtype and a.attnum > 0 and not a.attisdropped`)
	if err != nil {
		return nil, fmt.Errorf("list the columns that hold a moment: %w", err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("list the columns that hold a moment: %w", err)
	}
	held := make(map[string]bool, len(columns))
	for _, column := range columns {
		held[column] = true
	}
	return held, nil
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

const showsNothing = "1:1:"

// Change is a row of the change log.
type Change struct {
	Table string          `json:"table"`
	Op    string          `json:"op"`
	Old   json.RawMessage `json:"old,omitempty"`
	New   json.RawMessage `json:"new,omitempty"`
	Depth int             `json:"depth"`
	Xact  string          `json:"-"`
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
