package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock"
)

var heapOnlyWriteKinds = []string{"append", "create", "status", "rank"}

const heapOnlyKindsText = "The kinds phase writes this comment to read the write-ahead log of one event append and of its update of the issue row, alone, while Dispatch and Postgres carry no other load at all."

const heapOnlyReadingStatement = `
select json_build_object('phase', $1::text, 'when', $2::text, 'at', c.t, 'epoch', extract(epoch from c.t),
    'lsn', pg_current_wal_lsn()::text, 'records', w.wal_records, 'fpi', w.wal_fpi, 'bytes', w.wal_bytes,
    'n_tup_ins', s.n_tup_ins, 'n_tup_upd', s.n_tup_upd, 'n_tup_hot_upd', s.n_tup_hot_upd,
    'autovacuum_count', s.autovacuum_count, 'autoanalyze_count', s.autoanalyze_count,
    'total_autovacuum_time', s.total_autovacuum_time, 'total_autoanalyze_time', s.total_autoanalyze_time,
    'issue_last_event', (select json_build_object('n_tup_ins', e.n_tup_ins, 'n_tup_upd', e.n_tup_upd,
      'n_tup_hot_upd', e.n_tup_hot_upd, 'autovacuum_count', e.autovacuum_count,
      'autoanalyze_count', e.autoanalyze_count, 'total_autovacuum_time', e.total_autovacuum_time,
      'total_autoanalyze_time', e.total_autoanalyze_time)
      from pg_stat_user_tables e where e.relid = to_regclass('public.issue_last_event')),
    'events_n_tup_ins', (select v.n_tup_ins from pg_stat_user_tables v where v.relid = 'public.events'::regclass))
  from (select clock_timestamp() as t) c, pg_stat_wal w, pg_stat_user_tables s
 where s.relid = 'public.issues'::regclass`

const heapOnlyWALStatsStatement = `
select json_build_object(
  'by_record_type', (select coalesce(json_agg(json_build_object('record_type', "resource_manager/record_type", 'count', count,
      'record_size', record_size, 'fpi_size', fpi_size, 'combined_size', combined_size)
      order by "resource_manager/record_type"), '[]'::json) from %[1]s.pg_get_wal_stats($1::text::pg_lsn, $2::text::pg_lsn, true)),
  'rows', (select coalesce(json_agg(json_build_object('resource_manager', "resource_manager/record_type", 'count', count,
      'record_size', record_size, 'fpi_size', fpi_size, 'combined_size', combined_size)
      order by "resource_manager/record_type"), '[]'::json) from %[1]s.pg_get_wal_stats($1::text::pg_lsn, $2::text::pg_lsn)))`

const heapOnlyWalinspectSchemaStatement = `
select coalesce((select n.nspname::text from pg_extension e join pg_namespace n on n.oid = e.extnamespace
                  where e.extname = 'pg_walinspect'), '')`

type heapOnlyReading struct {
	Epoch          float64           `json:"epoch"`
	LSN            string            `json:"lsn"`
	Records        int64             `json:"records"`
	NTupIns        int64             `json:"n_tup_ins"`
	NTupUpd        int64             `json:"n_tup_upd"`
	NTupHotUpd     int64             `json:"n_tup_hot_upd"`
	EventsNTupIns  int64             `json:"events_n_tup_ins"`
	IssueLastEvent *heapOnlyRowsRead `json:"issue_last_event"`

	raw []byte
}

type heapOnlyRowsRead struct {
	NTupIns    int64 `json:"n_tup_ins"`
	NTupUpd    int64 `json:"n_tup_upd"`
	NTupHotUpd int64 `json:"n_tup_hot_upd"`
}

type heapOnlyRowCounts struct {
	Issues         [3]int64  `json:"issues"`
	Events         int64     `json:"events"`
	IssueLastEvent *[3]int64 `json:"issue_last_event"`
}

func (r heapOnlyReading) rowCounts() heapOnlyRowCounts {
	c := heapOnlyRowCounts{Issues: [3]int64{r.NTupIns, r.NTupUpd, r.NTupHotUpd}, Events: r.EventsNTupIns}
	if e := r.IssueLastEvent; e != nil {
		c.IssueLastEvent = &[3]int64{e.NTupIns, e.NTupUpd, e.NTupHotUpd}
	}
	return c
}

func (c heapOnlyRowCounts) equal(o heapOnlyRowCounts) bool {
	if c.Issues != o.Issues || c.Events != o.Events || (c.IssueLastEvent == nil) != (o.IssueLastEvent == nil) {
		return false
	}
	return c.IssueLastEvent == nil || *c.IssueLastEvent == *o.IssueLastEvent
}

func (c heapOnlyRowCounts) String() string {
	b, _ := json.Marshal(c)
	return string(b)
}

type heapOnlyRelation struct {
	Reltablespace int64   `json:"reltablespace"`
	Reldatabase   int64   `json:"reldatabase"`
	Relfilenode   int64   `json:"relfilenode"`
	Database      *string `json:"database"`
	Relation      *string `json:"relation"`
	Relkind       *string `json:"relkind"`
	Table         *string `json:"table"`
	RecordType    string  `json:"record_type"`
	Records       int64   `json:"records"`
	BlockRefs     int64   `json:"block_refs"`
}

func heapOnlyRelations(rows []walRelation) []heapOnlyRelation {
	relations := make([]heapOnlyRelation, len(rows))
	for i, r := range rows {
		relations[i] = heapOnlyRelation{Reltablespace: r.Reltablespace, Reldatabase: r.Reldatabase, Relfilenode: r.Relfilenode,
			Database: r.Database, Relation: r.Relation, Relkind: r.Relkind, Table: r.OwningTable,
			RecordType: r.ResourceManager + "/" + r.RecordType, Records: r.Records, BlockRefs: r.BlockRefs}
	}
	return relations
}

type heapOnlyKindsMeta struct {
	Person string `json:"person"`
	Writes int    `json:"writes"`
	Gate   struct {
		EverySeconds int64   `json:"every_s"`
		SpanSeconds  int64   `json:"span_s"`
		BoundPerS    float64 `json:"bound_per_s"`
		LimitSeconds int64   `json:"limit_s"`
	} `json:"gate"`
	QuietSeconds  int64    `json:"quiet_s"`
	FlushSeconds  int64    `json:"flush_s"`
	Walinspect    bool     `json:"walinspect"`
	AutovacuumOff []string `json:"autovacuum_off"`
	Kinds         struct {
		Append struct {
			Request string `json:"request"`
			Issue   string `json:"issue"`
		} `json:"append"`
		Create struct {
			Request string `json:"request"`
			Project string `json:"project"`
		} `json:"create"`
		Status struct {
			Request  string    `json:"request"`
			Issue    string    `json:"issue"`
			Statuses [2]string `json:"statuses"`
		} `json:"status"`
		Rank struct {
			Request        string `json:"request"`
			Issue          string `json:"issue"`
			AfterAndBefore string `json:"after_and_before"`
		} `json:"rank"`
	} `json:"kinds"`
}

type heapOnlyKindsPhase struct {
	api           *api
	db            kindsQuerier
	clock         clock.Clock
	out           io.Writer
	dir           string
	person        string
	writes        int
	project       string
	listed        []string
	gate          walGate
	quiet         time.Duration
	settle        flushSettle
	walinspect    bool
	autovacuumOff []string

	pick       kindsPick
	statuses   [2]string
	ranges     map[string]*[2]string
	inspectsIn string
}

var heapOnlyKindsFiles = []string{"settle.jsonl", "readings.jsonl", "after.jsonl", "writes.tsv", "refused.txt", "walstats.jsonl"}

func (k *heapOnlyKindsPhase) run(ctx context.Context) error {
	for _, name := range heapOnlyKindsFiles {
		if err := os.WriteFile(filepath.Join(k.dir, name), nil, 0o644); err != nil {
			return err
		}
	}
	if k.walinspect {
		if err := k.db.QueryRow(ctx, heapOnlyWalinspectSchemaStatement).Scan(&k.inspectsIn); err != nil {
			return fmt.Errorf("read pg_walinspect's schema: %w", err)
		}
		if k.inspectsIn == "" {
			return errors.New("-walinspect, but the database has no pg_walinspect")
		}
	}
	var err error
	if k.pick, err = pickKindsIssues(ctx, k.db, k.project, k.listed); err != nil {
		return fmt.Errorf("the kinds phase: %w", err)
	}
	k.statuses = [2]string{k.pick.Status.Status, k.pick.OtherStatus()}
	if err := k.writeMeta(); err != nil {
		return err
	}
	inspected := "no pg_walinspect, so autovacuum is off on " + strings.Join(k.autovacuumOff, " ")
	if k.walinspect {
		inspected = "pg_walinspect reads each kind's records by resource manager and by relation"
	}
	fmt.Fprintf(k.out, "kinds: %d writes of each kind as %s: append on %s, create in %s, status of %s (%s %s), rank of %s after and before %s; %s\n",
		k.writes, k.person, k.pick.Append.Key, k.project, k.pick.Status.Key, k.statuses[0], k.statuses[1], k.pick.Rank.Key, k.pick.Anchor.Key, inspected)

	span, waited, err := k.gate.wait(ctx, k.clock, func(ctx context.Context) (walCount, error) {
		r, err := k.read(ctx, "settle", "reading", "settle.jsonl")
		return walCount{Records: r.Records, Epoch: r.Epoch}, err
	})
	if err != nil {
		return fmt.Errorf("the kinds phase: %w (kinds/settle.jsonl in logs.tgz)", err)
	}
	fmt.Fprintf(k.out, "kinds: quiet after %d s: %d WAL records in the last %.1f s, %.1f a second, at most %g\n",
		int64(waited.Seconds()), span.Records, span.Seconds, span.rate(), k.gate.Bound)

	k.ranges = map[string]*[2]string{}
	if err := k.readRange(ctx, "quiet", "before", "readings.jsonl"); err != nil {
		return err
	}
	if err := k.clock.Sleep(ctx, k.quiet); err != nil {
		return err
	}
	if err := k.readRange(ctx, "quiet", "after", "readings.jsonl"); err != nil {
		return err
	}
	for _, kind := range heapOnlyWriteKinds {
		if err := k.measure(ctx, kind); err != nil {
			return err
		}
	}
	if !k.walinspect {
		return nil
	}
	for _, phase := range append([]string{"quiet"}, heapOnlyWriteKinds...) {
		if err := k.walStats(ctx, phase); err != nil {
			return err
		}
	}
	return nil
}

func (k *heapOnlyKindsPhase) measure(ctx context.Context, kind string) error {
	if err := k.readRange(ctx, kind, "before", "readings.jsonl"); err != nil {
		return err
	}
	for i := range k.writes {
		if err := k.write(ctx, kind, i); err != nil {
			return err
		}
	}
	stopped := k.clock.Now()
	if err := k.appendLine("after.jsonl", fmt.Appendf(nil, `{"phase": %q, "when": "stopped", "epoch": %d.%09d}`, kind, stopped.Unix(), stopped.Nanosecond())); err != nil {
		return err
	}
	previous, last, err := settle(ctx, k.settle, k.clock, func(ctx context.Context) (heapOnlyReading, error) {
		return k.read(ctx, kind, "after", "after.jsonl")
	}, func(a, b heapOnlyReading) (bool, error) {
		return a.rowCounts().equal(b.rowCounts()), nil
	})
	if errors.Is(err, errUnsettled) {
		return fmt.Errorf("the kinds phase: the row counts after its %s: %w, %s and then %s (kinds/after.jsonl in logs.tgz)", kind, err, previous.rowCounts(), last.rowCounts())
	}
	if err != nil {
		return err
	}
	k.ranges[kind][1] = last.LSN
	return k.appendLine("readings.jsonl", last.raw)
}

func (k *heapOnlyKindsPhase) read(ctx context.Context, phase, when, name string) (heapOnlyReading, error) {
	var r heapOnlyReading
	var raw []byte
	if err := k.db.QueryRow(ctx, heapOnlyReadingStatement, phase, when).Scan(&raw); err != nil {
		return r, fmt.Errorf("could not read pg_stat_wal %s the kinds phase's %s: %w", when, phase, err)
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return r, fmt.Errorf("the reading %s the kinds phase's %s: %w", when, phase, err)
	}
	end := bytes.LastIndexByte(raw, '}')
	if end < 0 {
		return r, fmt.Errorf("the reading %s the kinds phase's %s is no JSON object: %s", when, phase, raw)
	}
	counts, err := json.Marshal(r.rowCounts())
	if err != nil {
		return r, err
	}
	r.raw = slices.Concat(raw[:end], []byte(`, "row_counts" : `), counts, raw[end:])
	return r, k.appendLine(name, r.raw)
}

func (k *heapOnlyKindsPhase) readRange(ctx context.Context, phase, when, name string) error {
	r, err := k.read(ctx, phase, when, name)
	if err != nil {
		return err
	}
	if k.ranges[phase] == nil {
		k.ranges[phase] = &[2]string{}
	}
	if when == "before" {
		k.ranges[phase][0] = r.LSN
	} else {
		k.ranges[phase][1] = r.LSN
	}
	return nil
}

func (k *heapOnlyKindsPhase) write(ctx context.Context, kind string, i int) error {
	method, path := http.MethodPost, ""
	var body map[string]any
	switch kind {
	case "append":
		path, body = "/api/v1/issues/"+k.pick.Append.Key+"/comments", map[string]any{"body": fmt.Sprintf("kinds append %d of %d: %s", i+1, k.writes, heapOnlyKindsText)}
	case "create":
		path, body = "/api/v1/issues", kindsCreateBody(k.project, fmt.Sprintf("kinds %d", i), 16)
	case "status":
		method, path, body = http.MethodPatch, "/api/v1/issues/"+k.pick.Status.Key, map[string]any{"status": k.statuses[(i+1)%2]}
	case "rank":
		method, path, body = http.MethodPatch, "/api/v1/issues/"+k.pick.Rank.Key, kindsRankBody(i, k.pick.Anchor.Key)
	}
	res := k.api.call(ctx, method, path, who{person: k.person}, body)
	var seconds float64
	if res.start != 0 {
		seconds = time.Duration(res.end - res.start).Seconds()
	}
	status, said := res.status, res.body[:min(len(res.body), 300)]
	if res.err != nil {
		status, said = 0, []byte(res.err.Error())
	}
	if err := k.appendText("writes.tsv", fmt.Sprintf("%s\t%d\t%03d\t%.6f\n", kind, i, status, seconds)); err != nil {
		return err
	}
	if res.ok() {
		return nil
	}
	return k.appendText("refused.txt", fmt.Sprintf("%s write %d: %03d %s\n", kind, i+1, status, bytes.ReplaceAll(said, []byte("\n"), []byte(" "))))
}

func (k *heapOnlyKindsPhase) walStats(ctx context.Context, phase string) error {
	r := k.ranges[phase]
	if r == nil || r[0] == "" || r[1] == "" {
		return fmt.Errorf("the kinds phase's readings name no LSNs before and after its %s (kinds/readings.jsonl)", phase)
	}
	var raw []byte
	if err := k.db.QueryRow(ctx, fmt.Sprintf(heapOnlyWALStatsStatement, pgx.Identifier{k.inspectsIn}.Sanitize()), r[0], r[1]).Scan(&raw); err != nil {
		return fmt.Errorf("pg_get_wal_stats over the kinds phase's %s (%s to %s) failed: %w", phase, r[0], r[1], err)
	}
	var stats struct {
		ByRecordType json.RawMessage `json:"by_record_type"`
		Rows         json.RawMessage `json:"rows"`
	}
	if err := json.Unmarshal(raw, &stats); err != nil {
		return fmt.Errorf("pg_get_wal_stats over the kinds phase's %s: %w", phase, err)
	}
	relations, err := readWALRelations(ctx, k.db, k.inspectsIn, r[0], r[1])
	if err != nil {
		return fmt.Errorf("the kinds phase's %s: %w", phase, err)
	}
	line, err := json.Marshal(struct {
		Phase        string             `json:"phase"`
		FromLSN      string             `json:"from_lsn"`
		ToLSN        string             `json:"to_lsn"`
		ByRecordType json.RawMessage    `json:"by_record_type"`
		ByRelation   []heapOnlyRelation `json:"by_relation"`
		Rows         json.RawMessage    `json:"rows"`
	}{phase, r[0], r[1], stats.ByRecordType, heapOnlyRelations(relations), stats.Rows})
	if err != nil {
		return err
	}
	return k.appendLine("walstats.jsonl", line)
}

func (k *heapOnlyKindsPhase) writeMeta() error {
	var m heapOnlyKindsMeta
	m.Person, m.Writes = k.person, k.writes
	m.Gate.EverySeconds, m.Gate.SpanSeconds = int64(k.gate.Every.Seconds()), int64(k.gate.Span.Seconds())
	m.Gate.BoundPerS, m.Gate.LimitSeconds = k.gate.Bound, int64(k.gate.Limit.Seconds())
	m.QuietSeconds, m.FlushSeconds = int64(k.quiet.Seconds()), int64(k.settle.Flush.Seconds())
	m.Walinspect, m.AutovacuumOff = k.walinspect, k.autovacuumOff
	m.Kinds.Append.Request, m.Kinds.Append.Issue = "POST /api/v1/issues/"+k.pick.Append.Key+"/comments", k.pick.Append.Key
	m.Kinds.Create.Request, m.Kinds.Create.Project = "POST /api/v1/issues", k.project
	m.Kinds.Status.Request, m.Kinds.Status.Issue, m.Kinds.Status.Statuses = "PATCH /api/v1/issues/"+k.pick.Status.Key, k.pick.Status.Key, k.statuses
	m.Kinds.Rank.Request, m.Kinds.Rank.Issue, m.Kinds.Rank.AfterAndBefore = "PATCH /api/v1/issues/"+k.pick.Rank.Key, k.pick.Rank.Key, k.pick.Anchor.Key
	b, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(k.dir, "meta.json"), append(b, '\n'), 0o644)
}

func (k *heapOnlyKindsPhase) appendLine(name string, line []byte) error {
	return k.appendText(name, string(line)+"\n")
}

func (k *heapOnlyKindsPhase) appendText(name, text string) error {
	f, err := os.OpenFile(filepath.Join(k.dir, name), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	_, err = f.WriteString(text)
	return errors.Join(err, f.Close())
}

func runHeapOnlyKinds(args []string) error {
	fs := flag.NewFlagSet("heap-only-kinds", flag.ExitOnError)
	base := fs.String("url", "", "Dispatch's base URL on this machine's loopback")
	pgFile := fs.String("pg-file", "", "file holding the postgres:// URL of the database Dispatch serves, read as its owner")
	corpusPath := fs.String("corpus", "", "issue-list-corpus.json: its largest project is where every kind writes, and its keys come first among the issues the writes go to")
	writes := fs.Int("writes", 0, "each kind's writes")
	person := fs.String("person", "", "the person each write names in Dispatch's identity header")
	walinspect := fs.Bool("walinspect", false, "read each phase's records by resource manager, by record type and by relation with pg_walinspect, which the database must have")
	autovacuumOff := fs.String("autovacuum-off", "", "the tables the script turned autovacuum off on, space-separated, which meta.json names")
	gateEvery := fs.Int("gate-every-s", 0, "the quiet gate reads pg_stat_wal every this many seconds")
	gateSpan := fs.Int("gate-span-s", 0, "over the readings of the last this many seconds, a multiple of -gate-every-s")
	gateBound := fs.Float64("gate-bound", 0, "until they hold at most this many WAL records a second")
	gateLimit := fs.Int("gate-limit-s", 0, "for at most this many seconds")
	quiet := fs.Int("quiet-s", 0, "the quiet window's seconds, with no request")
	flush := fs.Int("flush-s", 0, "the seconds from a kind's last write to its first reading after")
	rowsEvery := fs.Int("rows-every-s", 0, "then a reading every this many seconds, until two in a row hold the same row counts")
	rowsLimit := fs.Int("rows-limit-s", 0, "for at most this many seconds")
	out := fs.String("out", "", "the directory of the phase's files, made where missing")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *corpusPath == "" || *person == "" || *out == "" {
		return errors.New("heap-only-kinds takes -url, -pg-file, -corpus, -person and -out")
	}
	for _, n := range []struct {
		flag  string
		value int
	}{{"-writes", *writes}, {"-gate-every-s", *gateEvery}, {"-gate-span-s", *gateSpan}, {"-gate-limit-s", *gateLimit},
		{"-quiet-s", *quiet}, {"-flush-s", *flush}, {"-rows-every-s", *rowsEvery}, {"-rows-limit-s", *rowsLimit}} {
		if n.value <= 0 {
			return fmt.Errorf("%s %d is not positive", n.flag, n.value)
		}
	}
	if *gateBound <= 0 || *gateSpan%*gateEvery != 0 {
		return fmt.Errorf("-gate-bound %g must be positive and -gate-span-s %d a multiple of -gate-every-s %d", *gateBound, *gateSpan, *gateEvery)
	}
	baseURL, err := loopbackBase(*base)
	if err != nil {
		return err
	}
	var dsn string
	if err := readRequiredCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &dsn}); err != nil {
		return err
	}
	corpus, err := readIssueListCorpus(*corpusPath)
	if err != nil {
		return err
	}
	if corpus.LargestProject == "" {
		return fmt.Errorf("%s names no largest project", *corpusPath)
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, dsn)
	if err != nil {
		return fmt.Errorf("connect to the database -pg-file names: %w", err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	a := newAPI(baseURL, "", 1)
	a.client.Timeout = 60 * time.Second
	s := func(n int) time.Duration { return time.Duration(n) * time.Second }
	k := &heapOnlyKindsPhase{
		api: a, db: conn, clock: clock.Real(), out: os.Stdout, dir: *out,
		person: *person, writes: *writes, project: corpus.LargestProject, listed: corpus.Keys,
		gate:       walGate{Every: s(*gateEvery), Span: s(*gateSpan), Bound: *gateBound, Limit: s(*gateLimit)},
		quiet:      s(*quiet),
		settle:     flushSettle{Flush: s(*flush), Every: s(*rowsEvery), Limit: s(*rowsLimit)},
		walinspect: *walinspect, autovacuumOff: strings.Fields(*autovacuumOff),
	}
	if k.autovacuumOff == nil {
		k.autovacuumOff = []string{}
	}
	return k.run(ctx)
}
