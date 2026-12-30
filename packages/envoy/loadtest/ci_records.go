package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
)

const ciRecordsFile = "ci-records.json"

const ciRecordKeys = "*.*.*.*"

const ciRecordsApplication = "loadgen-ci-records"

// ciRecordsLateKept bounds the late heads an edge lists one by one; its counts hold all of them.
const ciRecordsLateKept = 100

// ciRecordWatchStatement matches, in any case, the statement that Dispatch's CI record watch runs once
// for each version it takes. The loops that set the same column elsewhere run statements of other shapes.
const ciRecordWatchStatement = `^\s*with expiry as \(\s*update pull_request_heads set ci_record_expires_at = greatest\(`

// ciRecordsRecord says how far Dispatch's CI record watch was behind at the two edges of a window. It
// names no head: the ids of what a copy holds do not go to a Job's log.
type ciRecordsRecord struct {
	StartedAt   time.Time      `json:"started_at"`
	Start       *ciRecordsEdge `json:"start,omitempty"`
	End         *ciRecordsEdge `json:"end,omitempty"`
	RoundTripMS *float64       `json:"round_trip_ms,omitempty"`
	Unread      string         `json:"unread,omitempty"`
}

// ciRecordsEdge is one reading. Versions and Heads count what was stored since the reader started.
type ciRecordsEdge struct {
	At          time.Time          `json:"at"`
	Versions    int64              `json:"versions"`
	Heads       int                `json:"heads"`
	Behind      int                `json:"behind"`
	Expired     int                `json:"expired"`
	Late        []ciRecordLate     `json:"late"`
	Unread      string             `json:"unread,omitempty"`
	Watch       *ciRecordWatchWork `json:"watch,omitempty"`
	WatchUnread string             `json:"watch_unread,omitempty"`
}

type ciRecordLate struct {
	StoredAt time.Time `json:"stored_at"`
	LateS    float64   `json:"late_s"`
}

// ciRecordWatchWork is what pg_stat_statements holds of the watch's statement, since it was last reset.
// Statements is 0 where it holds none, which is not a watch that did nothing.
type ciRecordWatchWork struct {
	Statements int     `json:"statements"`
	Calls      int64   `json:"calls"`
	ExecMS     float64 `json:"exec_ms"`
}

// ciRecordStores holds when the newest version of each CI record was stored, from the keys alone, for
// the records stored since it started. A record stored while no server watched is work the watch never
// has, so an older one would read as late for ever.
type ciRecordStores struct {
	mu       sync.Mutex
	newest   map[string]time.Time
	versions int64
	lost     string
}

func watchCIRecordStores(ctx context.Context, js nats.JetStreamContext) (*ciRecordStores, time.Duration, error) {
	kv, err := js.KeyValue(bus.CIStateBucket)
	if err != nil {
		return nil, 0, fmt.Errorf("open the CI bucket %s: %w", bus.CIStateBucket, err)
	}
	status, err := kv.Status()
	if err != nil {
		return nil, 0, fmt.Errorf("read the age limit of the CI bucket: %w", err)
	}
	w, err := kv.Watch(ciRecordKeys, nats.UpdatesOnly(), nats.MetaOnly(), nats.IgnoreDeletes(), nats.Context(ctx))
	if err != nil {
		return nil, 0, fmt.Errorf("watch the keys of the CI records: %w", err)
	}
	s := &ciRecordStores{newest: map[string]time.Time{}}
	go func() {
		defer func() { _ = w.Stop() }()
		for {
			select {
			case <-ctx.Done():
				return
			case entry, open := <-w.Updates():
				if !open {
					s.mu.Lock()
					s.lost = "the watch of the CI records' keys ended at " + time.Now().UTC().Format(time.RFC3339)
					s.mu.Unlock()
					return
				}
				if entry != nil {
					s.stored(entry.Key(), entry.Created())
				}
			}
		}
	}()
	return s, status.TTL(), nil
}

func (s *ciRecordStores) stored(key string, at time.Time) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.newest[strings.ToLower(key)] = at
	s.versions++
}

type ciRecordsReader struct {
	pg     string
	heads  []prHead
	keys   []string
	maxAge time.Duration
	stores *ciRecordStores
}

func newCIRecordsReader(pg string, heads []prHead, stores *ciRecordStores, maxAge time.Duration) (*ciRecordsReader, error) {
	r := &ciRecordsReader{pg: pg, heads: heads, keys: make([]string, len(heads)), maxAge: maxAge, stores: stores}
	for i, h := range heads {
		owner, name, err := refs.SplitGitHubRepo(h.Repo)
		if err != nil {
			return nil, fmt.Errorf("-heads: %w", err)
		}
		r.keys[i] = strings.ToLower(cistore.Key(owner, name, strconv.Itoa(h.Number), h.SHA))
	}
	return r, nil
}

const ciRecordHeadsQuery = `
	select s.place, h.ci_record_expires_at
	from unnest($1::text[], $2::int[], $3::text[]) with ordinality s (repo, number, sha, place)
	join pull_request_heads h on h.repo = s.repo and h.number = s.number
	where h.state = 'open' and h.head_sha = s.sha`

const ciRecordWatchWorkQuery = `
	select count(*), coalesce(sum(calls), 0)::bigint, coalesce(sum(total_exec_time), 0)::float8
	from ` + pgStatementsExtension + `
	where dbid = (select oid from pg_database where datname = current_database()) and query ~* $1`

// read takes the keys before the heads, so a head that reads as behind was behind when its key was
// taken: the reading is a lower bound of how late the watch is. The edge says what could not be read in
// words of its own, since the words of an error do not go to a Job's log; the error itself is returned.
func (r *ciRecordsReader) read(ctx context.Context) (*ciRecordsEdge, error) {
	edge, asked := r.taken()
	if edge.Unread != "" {
		return edge, nil
	}
	conn, err := connectAs(ctx, r.pg, ciRecordsApplication)
	if err != nil {
		edge.Unread = "the database took no connection"
		return edge, err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	return edge, errors.Join(edge.readWatch(ctx, conn), edge.readHeads(ctx, conn, asked, r.maxAge))
}

type ciRecordsAsked struct {
	repos, shas []string
	numbers     []int
	stored      []time.Time
}

func (r *ciRecordsReader) taken() (*ciRecordsEdge, ciRecordsAsked) {
	r.stores.mu.Lock()
	defer r.stores.mu.Unlock()
	var asked ciRecordsAsked
	for i, h := range r.heads {
		if at, ok := r.stores.newest[r.keys[i]]; ok {
			asked.repos, asked.shas = append(asked.repos, h.Repo), append(asked.shas, h.SHA)
			asked.numbers, asked.stored = append(asked.numbers, h.Number), append(asked.stored, at)
		}
	}
	return &ciRecordsEdge{At: time.Now().UTC(), Versions: r.stores.versions, Unread: r.stores.lost, Late: []ciRecordLate{}}, asked
}

func (e *ciRecordsEdge) readWatch(ctx context.Context, conn *pgx.Conn) error {
	var work ciRecordWatchWork
	if err := conn.QueryRow(ctx, ciRecordWatchWorkQuery, ciRecordWatchStatement).Scan(&work.Statements, &work.Calls, &work.ExecMS); err != nil {
		e.WatchUnread = pgStatementsExtension + " could not be read"
		return err
	}
	e.Watch = &work
	return nil
}

func (e *ciRecordsEdge) readHeads(ctx context.Context, conn *pgx.Conn, asked ciRecordsAsked, maxAge time.Duration) error {
	rows, err := conn.Query(ctx, ciRecordHeadsQuery, asked.repos, asked.numbers, asked.shas)
	if err != nil {
		e.Unread = "the heads could not be read"
		return err
	}
	var place int
	var expires pgtype.Timestamptz
	var largest time.Time
	_, err = pgx.ForEachRow(rows, []any{&place, &expires}, func() error {
		if expires.Time.After(largest) {
			largest = expires.Time
		}
		stored := asked.stored[place-1]
		e.Heads++
		switch ciRecordTaken(stored, maxAge, expires) {
		case ciRecordDone:
		case ciRecordExpired:
			e.Expired++
		case ciRecordBehind:
			e.Behind++
			e.Late = append(e.Late, ciRecordLate{StoredAt: stored.UTC(), LateS: max(0, e.At.Sub(stored).Seconds())})
		}
		return nil
	})
	if err != nil {
		e.Unread = "the heads could not be read"
		return err
	}
	e.Late = slices.DeleteFunc(e.Late, func(l ciRecordLate) bool { return !l.StoredAt.After(largest.Add(-maxAge)) })
	e.Behind = len(e.Late)
	slices.SortFunc(e.Late, func(a, b ciRecordLate) int { return a.StoredAt.Compare(b.StoredAt) })
	e.Late = e.Late[:min(len(e.Late), ciRecordsLateKept)]
	return nil
}

type ciRecordState int

const (
	ciRecordDone ciRecordState = iota
	ciRecordBehind
	ciRecordExpired
)

// ciRecordTaken compares a head's expiry with the one its newest version gives, at Postgres's
// microseconds. The watch leaves a head whose expiry had passed when the version was stored to the CI
// reconcile, so such a head is never one the watch is late for.
func ciRecordTaken(stored time.Time, maxAge time.Duration, expires pgtype.Timestamptz) ciRecordState {
	switch {
	case !expires.Valid:
		return ciRecordBehind
	case expires.InfinityModifier == pgtype.Infinity:
		return ciRecordDone
	case expires.InfinityModifier == pgtype.NegativeInfinity, !expires.Time.After(stored.Truncate(time.Microsecond)):
		return ciRecordExpired
	case maxAge > 0 && !expires.Time.Before(stored.Add(maxAge).Truncate(time.Microsecond)):
		return ciRecordDone
	}
	return ciRecordBehind
}

func runCIRecords(args []string) error {
	fs := newCommandFlagSet("ci-records", "-meta <step>/meta.json -pg-file <path> -nats <url> -heads <seeded-heads.json> -out <file>",
		`Reads how far Dispatch's watch of the CI record bucket is behind, at the window's start (-meta's
window_start) and at its end (SIGTERM). It watches the bucket's keys, not its records, and at each edge
reads the heads with a version stored since it started, and the calls and the time of the watch's
statement in pg_stat_statements. A head is behind while its expiry is below the one its newest version
gives, whichever loop set it. The record names no head. A reading that fails is written as unread.

ci-records.json: {"started_at","start","end"}; an edge holds "at", "versions" (stored since the start),
"heads", "behind", "expired", "late" (each head behind, oldest first, at most 100: "stored_at", "late_s"),
"unread", "watch" ("statements", "calls", "exec_ms": totals, not increases) and "watch_unread".`)
	meta := fs.String("meta", "", "the run's meta.json, whose window_start loadgen run writes before its window opens (required)")
	natsURL := fs.String("nats", "", "the copy's NATS (required)")
	headsPath := fs.String("heads", "", "seeded-heads.json of loadgen pr-heads: the copy's pull request heads (required)")
	out := fs.String("out", "", "where the record is written, at the window's start and again at its end (required)")
	pgFile := fs.String("pg-file", "", "file holding the direct Postgres URL of the copy's database (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *meta == "" || *pgFile == "" || *natsURL == "" || *headsPath == "" || *out == "":
		return errors.New("-meta, -pg-file, -nats, -heads and -out are required")
	}
	var pg string
	if err := readCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg-file holds %s, which is not a Postgres URL", redactPG(pg))
	}
	heads, err := readMergeHeads(*headsPath)
	if err != nil {
		return err
	}
	signals, stopSignals := pgStatementsSignals()
	defer stopSignals()
	return recordCIRecords(ciRecordsOptions{pg: pg, nats: *natsURL, heads: heads, windowStart: metaWindowStart(*meta), out: *out, ended: signals})
}

type ciRecordsOptions struct {
	pg, nats, out string
	heads         []prHead
	windowStart   func() (time.Time, bool)
	ended         <-chan os.Signal
}

func recordCIRecords(opt ciRecordsOptions) error {
	lg := newLogger("ci-records")
	watching, stop := context.WithCancel(context.Background())
	defer stop()
	window, endWindow := context.WithCancel(watching)
	defer endWindow()
	go func() {
		select {
		case <-opt.ended:
			endWindow()
		case <-watching.Done():
		}
	}()
	nc, js, err := openBackgroundNATS(opt.nats)
	if err != nil {
		return err
	}
	defer nc.Close()
	rec := ciRecordsRecord{StartedAt: time.Now().UTC()}
	stores, maxAge, err := watchCIRecordStores(watching, js)
	if err != nil {
		return err
	}
	reader, err := newCIRecordsReader(opt.pg, opt.heads, stores, maxAge)
	if err != nil {
		return err
	}
	edge := func() *ciRecordsEdge {
		reading, cancel := context.WithTimeout(watching, pgReadTimeout)
		defer cancel()
		e, err := reader.read(reading)
		lg.Printf("%d of %d heads with a new CI record are behind, of %d versions stored since the start (unread: %q, the watch's statement unread: %q, error: %v)",
			e.Behind, e.Heads, e.Versions, e.Unread, e.WatchUnread, err)
		return e
	}
	if err := untilWindowStart(window, opt.windowStart, pgLockInterval); err != nil {
		return err
	}
	rec.Start = edge()
	if err := writeIndentedJSON(opt.out, rec); err != nil {
		return err
	}
	<-window.Done()
	rec.End = edge()
	return writeIndentedJSON(opt.out, rec)
}

// readStepCIRecords never fails a step: its reading is no part of the verdict. The round trip is the
// step's own reading from the same runner, where the step has one.
func readStepCIRecords(step string) *ciRecordsRecord {
	rec, found, err := readStepFile[ciRecordsRecord](filepath.Join(step, ciRecordsFile), "CI record watch", "loadgen ci-records' record", true)
	switch {
	case err != nil:
		return &ciRecordsRecord{Unread: err.Error()}
	case !found:
		return nil
	}
	trip, found, err := readStepFile[roundTrip](filepath.Join(step, roundTripBeforeFile), "round trip", "a round trip", true)
	if err == nil && found && trip.Times > 0 {
		rec.RoundTripMS = &trip.MedianMS
	}
	return &rec
}
