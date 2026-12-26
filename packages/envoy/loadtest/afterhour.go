package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock"
)

const (
	searchTermQueueTable      = "search_term_queue"
	termStatsRefreshedMessage = "dispatch: search term statistics refreshed"
	afterHourMarkNotDrained   = "not_drained"
	afterHourMarkPassNotEnded = "read_before_pass_ended"
	afterHourBeforeLine       = "after-hour: counted before the restart"
	afterHourLogPrefix        = "after-"
	afterHourFile             = "after-hour.json"
	afterHourReadTimeout      = time.Minute
)

type afterHourDB interface {
	count(ctx context.Context, table string) (int64, error)
	close()
}

type pgxAfterHourDB struct{ conn *pgx.Conn }

func (d pgxAfterHourDB) count(ctx context.Context, table string) (int64, error) {
	var n int64
	err := d.conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{table}.Sanitize()).Scan(&n)
	return n, err
}

func (d pgxAfterHourDB) close() { _ = d.conn.Close(context.Background()) }

var openAfterHourDB = func(ctx context.Context, url string) (afterHourDB, error) {
	conn, err := pgx.Connect(ctx, url)
	if err != nil {
		return nil, err
	}
	return pgxAfterHourDB{conn}, nil
}

type afterHourReady struct {
	Lost           string     `json:"lost,omitempty"`
	ScaleUpAt      time.Time  `json:"scale_up_at"`
	FirstPod       string     `json:"first_pod,omitempty"`
	FirstStartedAt *time.Time `json:"first_started_at"`
	FirstReadyAt   *time.Time `json:"first_ready_at"`
	StepStoppingAt time.Time  `json:"step_stopping_at"`
	StepStoppedAt  time.Time  `json:"step_stopped_at"`
	CollectedAt    time.Time  `json:"collected_at"`
}

type afterHourCounts struct {
	At               time.Time `json:"at"`
	SearchItemsQueue *int64    `json:"search_items_queue"`
	SearchTermQueue  *int64    `json:"search_term_queue"`
	Errors           []string  `json:"errors,omitempty"`
}

type afterHourQueue struct {
	Count *int64     `json:"count"`
	At    *time.Time `json:"at"`
	Mark  string     `json:"mark,omitempty"`
	Error string     `json:"error,omitempty"`
}

type afterHourPass struct {
	Pod      string    `json:"pod"`
	Time     time.Time `json:"time"`
	Duration string    `json:"duration"`
	Start    time.Time `json:"start"`
	WaitedS  float64   `json:"waited_s"`
	Projects string    `json:"projects"`
	Failed   string    `json:"failed"`
	Items    string    `json:"items"`
	Changes  string    `json:"changes"`
	Swept    string    `json:"swept"`
}

type afterHourTimes struct {
	ScaleDownS  *float64 `json:"scale_down_s"`
	CollectionS *float64 `json:"collection_s"`
	RestartS    *float64 `json:"restart_s"`
	DrainS      *float64 `json:"drain_s"`
	PassS       *float64 `json:"pass_s"`
	PassWaitS   *float64 `json:"pass_wait_s"`
}

type afterHourRecord struct {
	BoundS           float64          `json:"bound_s"`
	Lost             string           `json:"lost,omitempty"`
	Cut              string           `json:"cut,omitempty"`
	Before           afterHourCounts  `json:"before"`
	AtReady          *afterHourCounts `json:"at_ready"`
	WriteAtBoot      *bool            `json:"write_at_boot"`
	FirstPod         string           `json:"first_pod,omitempty"`
	FirstStartedAt   *time.Time       `json:"first_started_at"`
	FirstReadyAt     *time.Time       `json:"first_ready_at"`
	BoundEnd         *time.Time       `json:"bound_end"`
	SearchItemsQueue *afterHourQueue  `json:"search_items_queue"`
	SearchTermQueue  *afterHourQueue  `json:"search_term_queue"`
	Pass             *afterHourPass   `json:"pass"`
	PassesBefore     []afterHourPass  `json:"passes_before_restart"`
	ReadsEndedAt     *time.Time       `json:"reads_ended_at"`
	Times            afterHourTimes   `json:"times"`
}

func (r afterHourRecord) marks() []string {
	var marks []string
	for _, q := range []struct {
		table string
		q     *afterHourQueue
	}{{queueCountTable, r.SearchItemsQueue}, {searchTermQueueTable, r.SearchTermQueue}} {
		if q.q != nil && q.q.Mark != "" {
			marks = append(marks, q.table+" "+q.q.Mark)
		}
	}
	return marks
}

type afterHour struct {
	db       afterHourDB
	now      func() time.Time
	sleep    func(context.Context, time.Duration) error
	logs     string
	ready    string
	bound    time.Duration
	interval time.Duration
	readyMax time.Duration
	lg       *log.Logger
	offsets  map[string]int64
}

func (a *afterHour) run(ctx context.Context) afterHourRecord {
	rec := afterHourRecord{BoundS: a.bound.Seconds(), PassesBefore: []afterHourPass{}}
	rec.Before = a.counts(ctx)
	a.lg.Printf("%s: %s", afterHourBeforeLine, describeAfterHourCounts(rec.Before))
	ready, err := a.awaitReady(ctx)
	if err != nil {
		rec.Lost = err.Error()
		return rec
	}
	rec.Times.ScaleDownS = secondsBetween(ready.StepStoppingAt, ready.StepStoppedAt)
	rec.Times.CollectionS = secondsBetween(ready.StepStoppedAt, ready.CollectedAt)
	if ready.Lost != "" {
		rec.Lost = ready.Lost
		return rec
	}
	if ready.FirstReadyAt == nil || ready.FirstStartedAt == nil {
		rec.Lost = "the restart's record " + a.ready + " names no first ready pod and no lost cause"
		return rec
	}
	rec.FirstPod, rec.FirstStartedAt, rec.FirstReadyAt = ready.FirstPod, ready.FirstStartedAt, ready.FirstReadyAt
	rec.Times.RestartS = secondsBetween(ready.ScaleUpAt, *ready.FirstReadyAt)
	at := a.counts(ctx)
	rec.AtReady = &at
	if rec.Before.SearchTermQueue != nil && at.SearchTermQueue != nil {
		rec.WriteAtBoot = new(*at.SearchTermQueue > *rec.Before.SearchTermQueue)
	}
	end := ready.FirstReadyAt.Add(a.bound)
	rec.BoundEnd = &end
	a.offsets = map[string]int64{}
	for {
		now := a.now().UTC()
		var items *afterHourQueue
		if rec.SearchItemsQueue == nil {
			items = a.read(ctx, queueCountTable)
			if items.Count != nil && *items.Count == 0 {
				rec.SearchItemsQueue = items
				rec.Times.DrainS = secondsBetween(*ready.FirstReadyAt, *items.At)
			}
		}
		if rec.Pass == nil {
			rec.Pass = a.pass(*ready.FirstStartedAt, &rec)
			if rec.Pass != nil {
				rec.SearchTermQueue = a.read(ctx, searchTermQueueTable)
				rec.Times.PassS = new(rec.Pass.Time.Sub(rec.Pass.Start).Seconds())
				rec.Times.PassWaitS = new(rec.Pass.WaitedS)
			}
		}
		if rec.SearchItemsQueue != nil && rec.SearchTermQueue != nil {
			break
		}
		if !now.Before(end) || ctx.Err() != nil {
			if ctx.Err() != nil {
				rec.Cut = fmt.Sprintf("the reads were stopped at %s, before the bound %s", now.Format(time.RFC3339), end.Format(time.RFC3339))
			}
			if rec.SearchItemsQueue == nil {
				if items == nil {
					items = a.read(ctx, queueCountTable)
				}
				items.Mark, rec.SearchItemsQueue = afterHourMarkNotDrained, items
			}
			if rec.SearchTermQueue == nil {
				rec.SearchTermQueue = a.read(ctx, searchTermQueueTable)
				rec.SearchTermQueue.Mark = afterHourMarkPassNotEnded
			}
			break
		}
		_ = a.sleep(ctx, a.interval)
	}
	rec.ReadsEndedAt = new(a.now().UTC())
	return rec
}

func secondsBetween(from, to time.Time) *float64 {
	if from.IsZero() || to.IsZero() {
		return nil
	}
	return new(to.Sub(from).Seconds())
}

func describeAfterHourCounts(c afterHourCounts) string {
	n := func(p *int64) string {
		if p == nil {
			return "unread"
		}
		return strconv.FormatInt(*p, 10)
	}
	s := fmt.Sprintf("%s %s, %s %s at %s", queueCountTable, n(c.SearchItemsQueue), searchTermQueueTable, n(c.SearchTermQueue), c.At.Format(time.RFC3339))
	if len(c.Errors) > 0 {
		s += " (" + strings.Join(c.Errors, "; ") + ")"
	}
	return s
}

func (a *afterHour) counts(ctx context.Context) afterHourCounts {
	c := afterHourCounts{At: a.now().UTC()}
	for _, table := range []string{queueCountTable, searchTermQueueTable} {
		q := a.read(ctx, table)
		if q.Error != "" {
			c.Errors = append(c.Errors, table+": "+q.Error)
			continue
		}
		if table == queueCountTable {
			c.SearchItemsQueue = q.Count
		} else {
			c.SearchTermQueue = q.Count
		}
	}
	return c
}

func (a *afterHour) read(ctx context.Context, table string) *afterHourQueue {
	if ctx.Err() != nil {
		ctx = context.Background()
	}
	read, cancel := context.WithTimeout(ctx, afterHourReadTimeout)
	defer cancel()
	q := &afterHourQueue{At: new(a.now().UTC())}
	n, err := a.db.count(read, table)
	if err != nil {
		q.Error = err.Error()
		a.lg.Printf("after-hour: counting %s: %v", table, err)
		return q
	}
	q.Count = &n
	return q
}

func (a *afterHour) awaitReady(ctx context.Context) (afterHourReady, error) {
	give := a.now().Add(a.readyMax)
	for {
		b, err := os.ReadFile(a.ready)
		if err == nil {
			var r afterHourReady
			if err := json.Unmarshal(b, &r); err != nil {
				return afterHourReady{}, fmt.Errorf("the restart's record %s is unreadable: %w", a.ready, err)
			}
			return r, nil
		}
		if !errors.Is(err, os.ErrNotExist) {
			return afterHourReady{}, fmt.Errorf("reading the restart's record %s: %w", a.ready, err)
		}
		if !a.now().Before(give) {
			return afterHourReady{}, fmt.Errorf("no restart's record %s came within %s of the counts before the scale-up", a.ready, a.readyMax)
		}
		if a.sleep(ctx, a.interval) != nil {
			return afterHourReady{}, fmt.Errorf("stopped before the restart's record %s came", a.ready)
		}
	}
}

func (a *afterHour) pass(firstStarted time.Time, rec *afterHourRecord) *afterHourPass {
	logs, err := filepath.Glob(filepath.Join(a.logs, afterHourLogPrefix+"*.log"))
	if err != nil {
		a.lg.Printf("after-hour: listing the restarted pods' logs: %v", err)
		return nil
	}
	slices.Sort(logs)
	var counted *afterHourPass
	for _, path := range logs {
		pod := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), afterHourLogPrefix), ".log")
		for _, line := range a.newLines(path) {
			p, ok := termPassOf(line)
			if !ok {
				continue
			}
			p.Pod = pod
			if p.Start.Before(firstStarted) {
				rec.PassesBefore = append(rec.PassesBefore, p)
				continue
			}
			p.WaitedS = p.Start.Sub(firstStarted).Seconds()
			if counted == nil || p.Start.Before(counted.Start) {
				counted = new(p)
			}
		}
	}
	return counted
}

func (a *afterHour) newLines(path string) []string {
	f, err := os.Open(path)
	if err != nil {
		a.lg.Printf("after-hour: %v", err)
		return nil
	}
	defer f.Close()
	if _, err := f.Seek(a.offsets[path], io.SeekStart); err != nil {
		a.lg.Printf("after-hour: %v", err)
		return nil
	}
	b, err := io.ReadAll(f)
	if err != nil {
		a.lg.Printf("after-hour: %v", err)
		return nil
	}
	whole := bytes.LastIndexByte(b, '\n') + 1
	a.offsets[path] += int64(whole)
	return strings.Split(strings.TrimSuffix(string(b[:whole]), "\n"), "\n")
}

func termPassOf(line string) (afterHourPass, bool) {
	f, ok := serverLineFields(line)
	if !ok || f["msg"] != termStatsRefreshedMessage {
		return afterHourPass{}, false
	}
	at, err := time.Parse(time.RFC3339Nano, f["time"])
	if err != nil {
		return afterHourPass{}, false
	}
	took, err := time.ParseDuration(f["duration"])
	if err != nil {
		ns, nerr := strconv.ParseInt(f["duration"], 10, 64)
		if nerr != nil {
			return afterHourPass{}, false
		}
		took = time.Duration(ns)
	}
	return afterHourPass{Time: at.UTC(), Duration: f["duration"], Start: at.Add(-took).UTC(), Projects: f["projects"], Failed: f["failed"],
		Items: f["items"], Changes: f["changes"], Swept: f["swept"]}, true
}

func serverLineFields(line string) (map[string]string, bool) {
	line = strings.TrimSpace(line)
	if line == "" {
		return nil, false
	}
	out := map[string]string{}
	if strings.HasPrefix(line, "{") {
		var raw map[string]json.RawMessage
		if err := json.Unmarshal([]byte(line), &raw); err != nil {
			return nil, false
		}
		for k, v := range raw {
			var s string
			if json.Unmarshal(v, &s) == nil {
				out[k] = s
			} else {
				out[k] = string(v)
			}
		}
		return out, true
	}
	fields, err := parseLineFields(line)
	if err != nil {
		return nil, false
	}
	for _, f := range fields {
		out[f.Key] = f.Value
	}
	return out, true
}

func runAfterHour(args []string) error {
	fs := newCommandFlagSet("after-hour", "-step <step dir> (-pg <postgres url> | -pg-file <path>) -ready <file> -bound <d> [-interval <d>] [-ready-max <d>] [-out <file>]",
		`Item 2 of a shape run at INFRA-7302's head's build, after its measured step: the two queue counts on
Dispatch's servers started again with no load. It reads search_items_queue's and search_term_queue's row
counts at once, before the servers start ("`+afterHourBeforeLine+`" on stderr then), and waits
for -ready, the restart's record cluster.sh writes once the first restarted pod is ready (scale_up_at,
first_pod, first_started_at, first_ready_at, and the measured step's step_stopping_at, step_stopped_at and
collected_at), or that names the start's lost cause (lost). At the first ready pod it reads both counts
again; then, every -interval, it reads search_items_queue until it holds no row, and reads the restarted
pods' logs in -step (`+afterHourLogPrefix+`<pod>.log) for the end line "`+termStatsRefreshedMessage+`"
of the first related-terms pass that started (the line's time less its duration) after the first
restarted pod started, then reads search_term_queue. Its bound is -bound from the first ready pod: there
each count not yet read is read as it stands and marked, search_items_queue `+afterHourMarkNotDrained+` and
search_term_queue `+afterHourMarkPassNotEnded+`; a SIGTERM or SIGINT does the same at once (cut).

after-hour.json fields: bound_s; lost (why item 2 is lost: no ready pod within the start's own bound,
as -ready names it, or no -ready at all); cut; before and at_ready, each at, search_items_queue,
search_term_queue and errors; write_at_boot (search_term_queue rose between them, a write at boot);
first_pod, first_started_at, first_ready_at and bound_end; search_items_queue and search_term_queue, each
count, at, mark and error; pass (the counted pass: pod, time, duration, start, waited_s from the first
restarted pod's start, projects, failed, items, changes and swept) and passes_before_restart (passes whose
start came before it); reads_ended_at; and times: scale_down_s (the measured step's stop), collection_s
(from that stop to item 2's start), restart_s (scale-up to the first ready pod), drain_s (the first ready
pod to search_items_queue's drain), pass_s and pass_wait_s (the counted pass's length and its wait after
the first restarted pod's start).`)
	step := fs.String("step", "", "the step directory: the restarted pods' logs, "+afterHourLogPrefix+"<pod>.log, are read there (required)")
	ready := fs.String("ready", "", "the restart's record, which cluster.sh writes once the first restarted pod is ready or the start is lost (required)")
	bound := fs.Duration("bound", 0, "how long the reads may run from the first restarted pod's readiness, above 0 (required)")
	interval := fs.Duration("interval", 5*time.Second, "how often the queue is counted and the logs read, above 0")
	readyMax := fs.Duration("ready-max", 45*time.Minute, "how long the job waits for -ready, above 0: the start's own bound and room")
	out := fs.String("out", "", "where the record goes (default <step>/"+afterHourFile+")")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the run's database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the directory of the restarted pods' logs")
	case *ready == "":
		return errors.New("-ready is required: the restart's record, which names the first ready pod")
	case pg == "":
		return errors.New("-pg or -pg-file is required: the run's database")
	case *bound <= 0:
		return fmt.Errorf("-bound must be above 0, not %s: the reads' bound from the first ready pod", *bound)
	case *interval <= 0 || *readyMax <= 0:
		return fmt.Errorf("-interval %s and -ready-max %s must each be above 0", *interval, *readyMax)
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	if *out == "" {
		*out = filepath.Join(*step, afterHourFile)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	connect, cancel := context.WithTimeout(ctx, pgReadTimeout)
	defer cancel()
	db, err := openAfterHourDB(connect, pg)
	if err != nil {
		return err
	}
	defer db.close()
	lg := newLogger("after-hour")
	a := &afterHour{db: db, now: time.Now, sleep: clock.Real().Sleep, logs: *step, ready: *ready, bound: *bound, interval: *interval,
		readyMax: *readyMax, lg: lg}
	rec := a.run(ctx)
	if err := writeIndentedJSON(*out, rec); err != nil {
		return err
	}
	switch {
	case rec.Lost != "":
		lg.Printf("wrote %s: item 2 is lost: %s", *out, rec.Lost)
	case len(rec.marks()) > 0:
		lg.Printf("wrote %s: at the bound %s: %s", *out, rec.BoundEnd.Format(time.RFC3339), strings.Join(rec.marks(), ", "))
	default:
		lg.Printf("wrote %s: %s drained and %s read after the counted pass", *out, queueCountTable, searchTermQueueTable)
	}
	return nil
}
