package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	gws "github.com/gorilla/websocket"
	"golang.org/x/sync/errgroup"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest/schemapage"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/loadtest/signin"
)

const (
	openDocsReportName        = "open-docs.json"
	openDocsMarkersName       = "markers.json"
	openDocsStoredTextName    = "stored-text.jsonl"
	openDocsSeedWorkers       = 8
	openDocsCloseWait         = 5 * time.Second
	openDocsHoldPoll          = 20 * time.Millisecond
	openDocsAwarenessEvery    = 15 * time.Second
	openDocsHoldPastWindow    = time.Second
	openDocsTargetsRefresh    = 5 * time.Second
	openDocsMarkersPoll       = time.Second
	openDocsLiveReadWait      = 10 * time.Second
	openDocsMarkersDeadline   = 2 * time.Minute
	openDocsMarkerFaultsNamed = 20
	openDocsTimeLayout        = "2006-01-02T15:04:05.000000Z07:00"
)

var openDocsNewestVersion = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

type openDocsReport struct {
	URL               string                   `json:"url"`
	URLs              []string                 `json:"urls"`
	Markers           bool                     `json:"markers"`
	Multiple          int                      `json:"multiple"`
	MixFile           string                   `json:"mix_file"`
	MixSHA256         string                   `json:"mix_sha256"`
	RatePerMinute     float64                  `json:"rate_per_minute"`
	RateChosenByDrive bool                     `json:"rate_chosen_by_drive"`
	WarmupS           float64                  `json:"warmup_s"`
	DurationS         float64                  `json:"duration_s"`
	PersonPrefix      string                   `json:"person_prefix"`
	SeedingStarted    *string                  `json:"seeding_started"`
	SeededAt          *string                  `json:"seeded_at"`
	Started           *string                  `json:"started"`
	HoldingAt         *string                  `json:"holding_at"`
	Ended             *string                  `json:"ended"`
	Documents         []openDocsReportDocument `json:"documents"`
	Sockets           []openDocsReportSocket   `json:"sockets"`
	Connects          int                      `json:"connects"`
	ConnectFailures   map[string]int           `json:"connect_failures"`
	Closes            map[string]int           `json:"closes"`
	Updates           openDocsReportUpdates    `json:"updates"`
	AwarenessSent     int                      `json:"awareness_sent"`
	AwarenessReceived int                      `json:"awareness_received"`
	PhaseReceipts     *phaseReceiptLedger      `json:"phase_receipts,omitempty"`
}

type openDocsReportDocument struct {
	ID          string `json:"id"`
	Row         int    `json:"row"`
	TargetBytes int64  `json:"target_bytes"`
	StoredBytes *int64 `json:"stored_bytes"`
	Sockets     int    `json:"sockets"`
	Pick        string `json:"pick"`
}

const (
	openDocsPickSeed     = "seed"
	openDocsPickSize     = "size"
	openDocsPickFallback = "fallback"
)

type openDocsReportSocket struct {
	Doc         string `json:"doc"`
	Caller      string `json:"caller"`
	Process     string `json:"process"`
	Opened      string `json:"opened"`
	Closed      string `json:"closed"`
	OpenedEvent uint64 `json:"opened_event,omitempty"`
	ClosedEvent uint64 `json:"closed_event,omitempty"`
}

type openDocsReportUpdates struct {
	Sent         int            `json:"sent"`
	Acknowledged int            `json:"acknowledged"`
	Refused      int            `json:"refused"`
	NotSent      map[string]int `json:"not_sent"`
}

type openDocsDriveDeps struct {
	stdout, stderr io.Writer
	lookup         openDocsLookup
}

type openDocsDrive struct {
	api              *api
	targets          *openDocsTargets
	markers          *openDocsMarkers
	stored           openDocsStoredRead
	project, prefix  string
	docsFile, out    string
	fallbackFile     string
	fallback         []string
	multiple, dials  int
	warmup, duration time.Duration
	perMinute        float64
	rngSeed          uint64
	rows             []openDocsMixRow
	docs             []*openDocsDocument
	stdout, stderr   io.Writer
	phaseReceipts    *phaseReceiptCollector

	recordsMu sync.Mutex
	report    openDocsReport
}

type openDocsDocument struct {
	row     int
	target  int64
	sockets int
	id      string
	stored  *int64
	pick    string
	deletes int64
}

type openDocsDriveSocket struct {
	doc     int
	place   int
	login   string
	path    string
	schema  string
	ed      *editorDoc
	current atomic.Pointer[editorConn]
	moving  atomic.Pointer[editorConn]
}

func (s *openDocsDriveSocket) dial(ctx context.Context, base string, ed *editorDoc, stats *editorStats) (*editorConn, error) {
	return dialEditor(ctx, "ws"+strings.TrimPrefix(base, "http")+s.path, s.login, s.schema, ed, stats)
}

func (s *openDocsDriveSocket) awaitsAnswers() bool {
	for _, c := range []*editorConn{s.current.Load(), s.moving.Load()} {
		if c != nil && c.awaitsAnswer() {
			return true
		}
	}
	return false
}

func openDocsDriveRun(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return openDocsDriveRunWith(ctx, args, openDocsDriveDeps{stdout: os.Stdout, stderr: os.Stderr, lookup: net.DefaultResolver.LookupHost})
}

func openDocsDefaultPeak() string {
	mix, err := openDocsParseMix(openDocsDefaultMixName, openDocsDefaultMix)
	if err != nil {
		return "its peak is unreadable: " + err.Error()
	}
	return fmt.Sprintf("production's peak of %d documents open at %s, with %d sockets, in %d rows", mix.Peak.Documents, mix.Peak.At, mix.Peak.Sockets, len(mix.Rows))
}

func openDocsDriveRunWith(ctx context.Context, args []string, deps openDocsDriveDeps) error {
	fs := newCommandFlagSet("open-docs", "-url <Dispatch URL> -multiple <M> (-project <KEY> | -docs <file> [-fallback <file>]) -token-file <file> -out <dir> [flags]",
		`Holds a whole-number multiple of a reading's concurrently open documents open on one Dispatch:
each copy of a row of the reading has that row's size and that row's count of sockets, and every
socket types -updates-per-minute updates, open-loop Poisson. The drive chose that rate, and its
report says so (rate_chosen_by_drive): a browser's edit goes over its socket and writes no access
line, so production's rate of edits is not read. A room stays resident while one socket is in it.
Without -mix the drive holds `+openDocsDefaultMixName+`, which the binary carries: `+openDocsDefaultPeak()+`.

Copy c of row r is document c x R + r, where R is the reading's count of rows. With -docs seed the
drive creates each document as an issue of -project, `+fmt.Sprint(openDocsSeedWorkers)+` at a time, as loadgen seed creates one as an
agent: its spec is a heading and paragraphs of the seed's vocabulary of the row's size, with no
table, and the 0-byte row's issue has no spec. It then reads each stored size and refuses, naming
each row whose document is outside max(64 bytes, 2%) of the row, before any socket opens.
-docs <file> takes the documents from a file of artifact ids, one a line: it reads each id's stored
size once and gives each document an id within the same tolerance, each id once (the documents in
order of their tolerance's upper end, each taking the smallest size not yet taken at or above its
lower end), and refuses, naming each row short of documents, before any socket opens. With
-fallback <file>, a second file of artifact ids, the documents the size match leaves short take
those ids in their order instead, each id once and none -docs gave a document, whatever their size,
and the drive reads each one's stored size for the report; it refuses only when those run out too.
It then reads each picked document's count of deletes (the delete_count of its text read): a
document deleted and restored stands at a count above 0, and Dispatch admits a socket to it only
from a page with the document-delete capability that sends that count, so the drive dials that
document's sockets with `+contracts.WebCapabilitiesParam+`=`+contracts.WebCapabilityDocumentDelete+` and delete_count=<count>.

Then it opens every socket, at most -dial-concurrency dials at a time. Socket k of document d is an
editor (loadgen run -editors) that logs in as <person-prefix>-<d>-<k>: in the X-Dispatch-User header,
as the local stack's Dispatch takes a person, or, with `+signin.IssuerEnv+` set, signed in through the
cluster copy's stand-in issuer. A socket whose dial fails, or that the server closes, dials again `+editorReconnectDelay.String()+` later;
each connection is one record of the report. Each socket types one word an update after the first
character of a paragraph of its copy that holds one text run; a copy with no such paragraph gets a
new paragraph at its end. An update due while its socket is not connected and synced is not sent,
and counts by its reason.

Once every socket is synced it prints "open-docs: holding <n> documents, <k> sockets"; if that has
not happened by the warm-up's end it prints "open-docs: holding <d> of <n> documents, <s> of <k>
sockets at the warm-up's end". It holds for -warmup, -duration and `+openDocsHoldPastWindow.String()+` more from the first
dial, so the window's last reading falls while every socket is open, then closes each socket with
a close frame, waits at most `+openDocsCloseWait.String()+` for the room's close, and writes open-docs.json. A SIGINT or
SIGTERM ends the hold early the same way. A refusal of the seed or of the pick writes the report
with the documents the drive has, and exits 1.

A Dispatch process refuses a document socket past its room and connection caps (maxLiveRooms and
maxRoomConnections, internal/dispatch/docs/service.go): multiple M opens the reading's documents
x M rooms and its sockets x M sockets, and the report counts each refused upgrade under
connect_failures as "http 503". The drive's own memory grows with M, since each socket keeps its
own copy of its document. cluster.sh open-docs, and --open-docs on its step and replay, run the
drive in a Job of its own on the cluster copy.

open-docs.json, times RFC 3339 in UTC with microseconds, null where the drive never reached one:
  url, multiple, mix_file, mix_sha256   -url, -multiple, -mix (or the embedded file's name with
                                        " (embedded)") and the reading file's sha256
  rate_per_minute, rate_chosen_by_drive -updates-per-minute, and true
  warmup_s, duration_s, person_prefix   -warmup and -duration in seconds, -person-prefix
  seeding_started, seeded_at            the start and end of the seed, or of the pick
  started, holding_at, ended            the first dial, the first time every socket was synced,
                                        and the time every socket had closed
  documents   each document held: id, row, target_bytes, stored_bytes (null when never read),
              sockets, pick ("seed" for -docs seed, "size" for the size match of -docs <file>,
              "fallback" for an id of -fallback)
  sockets     one record a connection: doc (the artifact id), caller, process (the
              X-Dispatch-Process header of the upgrade answer, "" for none), opened, closed
              ("" for one that never closed)
  connects, connect_failures (by reason: "http <status>" or "dial"), closes (the closes the
              server made, by close code, 1006 with no close frame, or "read error")
  updates     sent, acknowledged and refused (the room's SyncStatus 1 and 0), and not_sent by
              reason (disconnected, write failed)
  phase_receipts with -phase-probe: each sync/update attempt's writer, sequence, transport interval,
                 process from the upgrade, FIFO receipt time and outcome, and begin/end event counters.
                 Coordinator probe snapshots bound those counters on the same monotonic clock as the stops.
  awareness_sent, awareness_received     the awareness frames that the sockets sent and received over
                                        the whole drive, the warm-up and the reconnects included

With -markers the drive reads every copy of each document once its last update is answered, while its
own sockets are still open: the stored one, folded from doc_updates in PostgreSQL; the live one of
each process that serves a socket, which it reads through one more socket to that process; and each
socket's own. It reads them again for up to two minutes until they agree, closes its sockets, and
then reads the stored text. It exits 1 where an acknowledged marker is not in the stored text or in
a copy read after its answer, a marker is there twice or in another document, the copies of a
document differ, the live copy of a process that serves it could not be read, or no update was
acknowledged. A process's or a socket's copy with such a fault stays in the count until it is read
again, also where its last page left. An unanswered marker can be stored or not. The drive writes:
  markers.json                nonce, and for each document: id, sockets, its acknowledged, refused and
                              unanswered marker numbers, acknowledged_at (when each was acknowledged),
                              serving (the processes that served it when its copies were read),
                              copies (source, process, read_at, state_vector and markers, the marker
                              numbers in its text; a source "live <address>" is the process's own
                              copy), unread (each process whose copy could not be read, and why)
                              and left_out (each socket whose own copy is not compared, and why: it
                              had an update refused or unanswered)
  stored-text.jsonl           each document's id and stored text
-recount reads those two files, and refuses a stored-text.jsonl without exactly one row of each
document. -handover adds a file with ends (process and ended, the time a Dispatch process ended),
running (the processes that still ran after the drive), owners (doc, at, owner and fence, each an
observed row of doc_room_state) and owners_unread (how many observations failed). The recount then
fails unless one document of several sockets meets all of this inside the measured
window: a process that served it ended, two processes or more serve it at the end, its owner changed
with a raised fence, and markers of it were acknowledged before and after that change. It also fails
where an observation failed, or where a process that served a document is gone and nothing saw it
end. markers.json keeps this evidence, and a later -recount judges it again; without it, a recount
says that the handover is not judged.

loadgen open-docs-series turns one run of the drive into series.json, which open-docs-judge judges.`)
	var urls []string
	fs.Func("url", "Dispatch's base URL, http://host:port (required); repeat it to spread each document's sockets over several", func(v string) error {
		urls = append(urls, strings.TrimRight(v, "/"))
		return nil
	})
	multiple := fs.Int("multiple", 0, "copies of each row of the mix to hold open, a whole number from 1 to 100 (required)")
	mixPath := fs.String("mix", "", "the reading file whose rows the drive holds open (open-docs-day -mix-out); empty: the committed "+
		openDocsDefaultMixName+", which the binary carries")
	docsFrom := fs.String("docs", "seed", `"seed" to create each document as an issue of -project, or a file of artifact ids, one a line, `+
		"to pick each document from by its stored size")
	fallbackFrom := fs.String("fallback", "", "with -docs <file>: a file of artifact ids, one a line, whose ids in order take the documents the size match leaves short, whatever their size")
	project := fs.String("project", "", "the project the drive creates its issues in (required with -docs seed)")
	tokenFile := fs.String("token-file", "", "file holding Dispatch's agent bearer, for the issue creates and size reads (required; never printed)")
	prefix := fs.String("person-prefix", "opendocs", "socket k of document d logs in as <prefix>-<d>-<k> (X-Dispatch-User, or signed in)")
	warmup := fs.Duration("warmup", 5*time.Minute, "the hold before the measured time, from the first dial; 0 or more")
	duration := fs.Duration("duration", time.Hour, "the measured time, after the warm-up; more than 0")
	perMinute := fs.Float64("updates-per-minute", 1, "each socket's typing rate, open-loop Poisson; 0 types nothing")
	dials := fs.Int("dial-concurrency", 16, "socket dials in flight at most, 1 or more")
	rngSeed := fs.Uint64("rng-seed", 1, "seed of the specs' text and of every socket's typing schedule")
	markers := fs.Bool("markers", false, "type a unique marker at a paragraph's end in each edit, spread each document's sockets over every address "+
		"that an http -url's host resolves to, and at the end count each marker in the stored text and in every copy, and compare the copies' state vectors "+
		"(needs -pg-file); writes markers.json and stored-text.jsonl")
	pgFile := fs.String("pg-file", "", "with -markers, file holding the URL of Dispatch's PostgreSQL database, which the drive reads each document's stored updates from (never printed)")
	recount := fs.String("recount", "", "count the markers of an earlier run again from the markers.json and stored-text.jsonl of this directory, and drive nothing")
	handover := fs.String("handover", "", "with -recount, read process end times and owner observations from this JSON file. Use the measured window in open-docs.json")
	out := fs.String("out", "", "directory to write open-docs.json in (required)")
	phaseProbe := fs.String("phase-probe", "", "unix socket for the phase coordinator's causal event snapshots; empty disables phase receipts")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *recount != "" {
		if *handover != "" {
			if err := openDocsRecordHandover(*recount, *handover); err != nil {
				return err
			}
		}
		return openDocsCheckMarkers(*recount, deps.stdout)
	}
	if *handover != "" {
		return fmt.Errorf("-handover requires -recount")
	}
	if len(urls) == 0 {
		return fmt.Errorf("-url is required")
	}
	for _, base := range urls {
		if !strings.HasPrefix(base, "http://") && !strings.HasPrefix(base, "https://") {
			return fmt.Errorf("-url must be Dispatch's http:// or https:// base URL, not %q", base)
		}
	}
	switch {
	case *multiple < 1 || *multiple > 100:
		return fmt.Errorf("-multiple must be a whole number from 1 to 100, not %d", *multiple)
	case *out == "":
		return fmt.Errorf("-out is required")
	case *tokenFile == "":
		return fmt.Errorf("-token-file is required: the drive creates issues and reads sizes as an agent")
	case *docsFrom == "seed" && *project == "":
		return fmt.Errorf("-project is required with -docs seed")
	case *prefix == "":
		return fmt.Errorf("-person-prefix must not be empty")
	case *warmup < 0 || *duration <= 0:
		return fmt.Errorf("-warmup must be 0 or more and -duration more than 0")
	case *perMinute < 0 || !finite(*perMinute):
		return fmt.Errorf("-updates-per-minute must be a finite 0 or more")
	case *markers && *perMinute == 0:
		return fmt.Errorf("-markers needs an -updates-per-minute above 0")
	case *markers != (*pgFile != ""):
		return fmt.Errorf("-markers and -pg-file go together: the count reads the stored documents from PostgreSQL")
	case *dials < 1:
		return fmt.Errorf("-dial-concurrency must be at least 1")
	case *fallbackFrom != "" && *docsFrom == "seed":
		return fmt.Errorf("-fallback takes the documents the size match of -docs <file> leaves short, and -docs is seed")
	}
	mixName, mixBytes := openDocsDefaultMixName+" (embedded)", openDocsDefaultMix
	if *mixPath != "" {
		b, err := os.ReadFile(*mixPath)
		if err != nil {
			return fmt.Errorf("read -mix: %w", err)
		}
		mixName, mixBytes = *mixPath, b
	}
	mix, err := openDocsParseMix(mixName, mixBytes)
	if err != nil {
		return err
	}
	var token, pg string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}, credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	var ids, fallback []string
	if *docsFrom != "seed" {
		if ids, err = openDocsReadIDs("-docs", *docsFrom); err != nil {
			return err
		}
		if *fallbackFrom != "" {
			if fallback, err = openDocsReadIDs("-fallback", *fallbackFrom); err != nil {
				return err
			}
		} else if len(ids) == 0 {
			return fmt.Errorf("-docs %s holds no artifact id", *docsFrom)
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return fmt.Errorf("create -out: %w", err)
	}
	sum := sha256.Sum256(mixBytes)
	dr := &openDocsDrive{
		api: newAPI(urls[0], token, openDocsSeedWorkers), targets: newOpenDocsTargets(urls),
		project: *project, prefix: *prefix, docsFile: *docsFrom, out: *out,
		fallbackFile: *fallbackFrom, fallback: fallback,
		multiple: *multiple, dials: *dials, warmup: *warmup, duration: *duration, perMinute: *perMinute, rngSeed: *rngSeed,
		rows: mix.Rows, stdout: deps.stdout, stderr: deps.stderr,
		report: openDocsReport{
			URL: urls[0], URLs: urls, Markers: *markers, Multiple: *multiple, MixFile: mixName, MixSHA256: hex.EncodeToString(sum[:]),
			RatePerMinute: *perMinute, RateChosenByDrive: true, WarmupS: warmup.Seconds(), DurationS: duration.Seconds(),
			PersonPrefix: *prefix, Documents: []openDocsReportDocument{}, Sockets: []openDocsReportSocket{},
			ConnectFailures: map[string]int{}, Closes: map[string]int{}, Updates: openDocsReportUpdates{NotSent: map[string]int{}},
		},
	}
	for range *multiple {
		for r, row := range mix.Rows {
			dr.docs = append(dr.docs, &openDocsDocument{row: r, target: row.Bytes, sockets: row.Sockets})
		}
	}
	if *markers {
		dr.targets.lookup = deps.lookup
		dr.markers = newOpenDocsMarkers(len(dr.docs))
		pool, err := workerPool(ctx, pg, openDocsSeedWorkers)
		if err != nil {
			return errors.New("-pg-file holds no postgres:// or postgresql:// URL that pgx accepts")
		}
		defer pool.Close()
		dr.stored = openDocsStoredFrom(pool)
	}
	dr.report.SeedingStarted = openDocsStamp(time.Now())
	if *docsFrom == "seed" {
		err = dr.seed(ctx)
	} else if err = dr.pick(ctx, ids); err == nil {
		err = dr.readDeletes(ctx)
	}
	if err != nil {
		return errors.Join(err, dr.write())
	}
	dr.report.SeededAt = openDocsStamp(time.Now())
	if *phaseProbe != "" {
		stopProbe, ready, err := servePhaseProbe(context.Background(), *phaseProbe)
		if err != nil {
			return err
		}
		defer stopProbe()
		select {
		case <-ready:
		case <-ctx.Done():
			return ctx.Err()
		}
		dr.phaseReceipts = newPhaseReceiptCollector("rooms")
	}
	return errors.Join(dr.hold(ctx), dr.write())
}

func openDocsReadIDs(flag, path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", flag, err)
	}
	ids := []string{}
	seen := map[string]bool{}
	for line := range strings.Lines(string(b)) {
		id := strings.TrimSpace(line)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	return ids, nil
}

func openDocsStamp(t time.Time) *string {
	s := t.UTC().Format(openDocsTimeLayout)
	return &s
}

func openDocsWithinTolerance(stored, target int64) bool {
	lo, hi := openDocsTolerance(target)
	return lo <= stored && stored <= hi
}

func openDocsTolerance(target int64) (lo, hi int64) {
	tol := max(64, target/50)
	return target - tol, target + tol
}

func (dr *openDocsDrive) seed(ctx context.Context) error {
	start := time.Now()
	fmt.Fprintf(dr.stderr, "open-docs: seeding %d documents (%d of each of %d rows) in project %s\n",
		len(dr.docs), dr.multiple, len(dr.rows), dr.project)
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for d, doc := range dr.docs {
		g.Go(func() error { return dr.createIssue(gctx, d, doc) })
	}
	if err := g.Wait(); err != nil {
		return err
	}
	g, gctx = errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for _, doc := range dr.docs {
		g.Go(func() error {
			size, err := dr.storedSize(gctx, doc.id)
			if err != nil {
				return err
			}
			doc.stored = &size
			return nil
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	var misses []string
	for d, doc := range dr.docs {
		if !openDocsWithinTolerance(*doc.stored, doc.target) {
			misses = append(misses, fmt.Sprintf("row %d (%d bytes): document %d (%s) stores %d bytes", doc.row, doc.target, d, doc.id, *doc.stored))
		}
	}
	if len(misses) > 0 {
		return fmt.Errorf("refusing to drive: a document's stored size must be within max(64 B, 2%%) of its row: %s", strings.Join(misses, "; "))
	}
	fmt.Fprintf(dr.stderr, "open-docs: seeded %d documents in %s, each within max(64 B, 2%%) of its row\n",
		len(dr.docs), time.Since(start).Round(time.Millisecond))
	return nil
}

func (dr *openDocsDrive) createIssue(ctx context.Context, d int, doc *openDocsDocument) error {
	title := fmt.Sprintf("Open document %d of %s: row %d, %d bytes", d, dr.prefix, doc.row, doc.target)
	body := map[string]any{"project": dr.project, "title": title, "force": true, "actor": sessionActor("ses-" + dr.prefix)}
	if doc.target > 0 {
		body["spec"] = openDocsSpecText(rand.New(rand.NewPCG(dr.rngSeed, uint64(d))), title, int(doc.target))
	}
	res := dr.api.callRetry(ctx, "POST", "/api/v2/issues", who{}, body)
	if !res.ok() {
		return fmt.Errorf("create document %d (row %d): %d %s %v", d, doc.row, res.status, trunc(res.body), res.err)
	}
	var created struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(res.body, &created); err != nil || created.PrimaryArtifactID == "" {
		return fmt.Errorf("decode document %d (row %d): %v %s", d, doc.row, err, trunc(res.body))
	}
	doc.id, doc.pick = created.PrimaryArtifactID, openDocsPickSeed
	return nil
}

func (dr *openDocsDrive) storedSize(ctx context.Context, id string) (int64, error) {
	return openDocsFetchArtifactSizeAt(ctx, dr.api, id, openDocsNewestVersion)
}

func (dr *openDocsDrive) readDeletes(ctx context.Context) error {
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for _, doc := range dr.docs {
		g.Go(func() error {
			res := dr.api.callRetry(gctx, "GET", "/api/v1/artifacts/"+doc.id+"/text", who{}, nil)
			if !res.ok() {
				return fmt.Errorf("read the count of deletes of document %s (row %d): %d %s %v", doc.id, doc.row, res.status, trunc(res.body), res.err)
			}
			var text struct {
				DeleteCount int64 `json:"delete_count"`
			}
			if err := json.Unmarshal(res.body, &text); err != nil {
				return fmt.Errorf("decode the text of document %s (row %d): %w", doc.id, doc.row, err)
			}
			doc.deletes = text.DeleteCount
			return nil
		})
	}
	return g.Wait()
}

func openDocsSpecText(r *rand.Rand, title string, target int) string {
	heading := "# " + title + "\n"
	if target < len(heading)+3 {
		return "# " + openDocsFit(r, title, max(target-3, 1)) + "\n"
	}
	var b strings.Builder
	b.Grow(target)
	b.WriteString(heading)
	for left := target - b.Len(); left > 0; left = target - b.Len() {
		text := sentence(r, 8+r.IntN(40)) + "."
		if left-len(text)-2 < 3 {
			text = openDocsFit(r, text, left-2)
		}
		b.WriteString("\n" + text + "\n")
	}
	return b.String()
}

func openDocsFit(r *rand.Rand, text string, n int) string {
	for len(text) < n {
		text += " " + words[r.IntN(len(words))]
	}
	text = text[:n]
	if strings.HasSuffix(text, " ") {
		text = text[:n-1] + "s"
	}
	return text
}

type openDocsListed struct {
	id    string
	size  int64
	taken bool
}

func (dr *openDocsDrive) pick(ctx context.Context, ids []string) error {
	start := time.Now()
	fmt.Fprintf(dr.stderr, "open-docs: picking %d documents (%d of each of %d rows) of the %d in %s by size\n",
		len(dr.docs), dr.multiple, len(dr.rows), len(ids), dr.docsFile)
	files := make([]*openDocsListed, len(ids))
	for i, id := range ids {
		files[i] = &openDocsListed{id: id}
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for _, f := range files {
		g.Go(func() error {
			size, err := dr.storedSize(gctx, f.id)
			f.size = size
			return err
		})
	}
	if err := g.Wait(); err != nil {
		return err
	}
	slices.SortStableFunc(files, func(a, b *openDocsListed) int { return cmp.Compare(a.size, b.size) })
	order := make([]int, len(dr.docs))
	for d := range order {
		order[d] = d
	}
	slices.SortStableFunc(order, func(a, b int) int {
		la, ha := openDocsTolerance(dr.docs[a].target)
		lb, hb := openDocsTolerance(dr.docs[b].target)
		return cmp.Or(cmp.Compare(ha, hb), cmp.Compare(la, lb))
	})
	short := map[int]int{}
	for _, d := range order {
		doc := dr.docs[d]
		lo, hi := openDocsTolerance(doc.target)
		i, _ := slices.BinarySearchFunc(files, lo, func(f *openDocsListed, lo int64) int { return cmp.Compare(f.size, lo) })
		for i < len(files) && files[i].taken {
			i++
		}
		if i == len(files) || files[i].size > hi {
			short[doc.row]++
			continue
		}
		files[i].taken = true
		size := files[i].size
		doc.id, doc.stored, doc.pick = files[i].id, &size, openDocsPickSize
	}
	fellBack, err := dr.pickFallback(ctx, files, short)
	if err != nil {
		return err
	}
	if len(short) > 0 {
		var rows []string
		for _, row := range slices.Sorted(maps.Keys(short)) {
			rows = append(rows, fmt.Sprintf("row %d (%d bytes): none for %d of %d copies", row, dr.rows[row].Bytes, short[row], dr.multiple))
		}
		also := ""
		if dr.fallbackFile != "" {
			also = fmt.Sprintf(", and -fallback %s has too few ids left for them", dr.fallbackFile)
		}
		return fmt.Errorf("refusing to drive: %s has too few documents within max(64 B, 2%%) of their row, each used once%s: %s",
			dr.docsFile, also, strings.Join(rows, "; "))
	}
	_, _ = fmt.Fprintf(dr.stderr, "open-docs: picked %d documents in %s: %d within max(64 B, 2%%) of their row and %d from -fallback, whatever their size\n",
		len(dr.docs), time.Since(start).Round(time.Millisecond), len(dr.docs)-fellBack, fellBack)
	return nil
}

func (dr *openDocsDrive) pickFallback(ctx context.Context, sized []*openDocsListed, short map[int]int) (int, error) {
	if len(short) == 0 || len(dr.fallback) == 0 {
		return 0, nil
	}
	taken := map[string]bool{}
	for _, f := range sized {
		if f.taken {
			taken[f.id] = true
		}
	}
	var picked []*openDocsDocument
	next := 0
	for _, doc := range dr.docs {
		if doc.id != "" {
			continue
		}
		for next < len(dr.fallback) && taken[dr.fallback[next]] {
			next++
		}
		if next == len(dr.fallback) {
			break
		}
		doc.id, doc.pick = dr.fallback[next], openDocsPickFallback
		taken[doc.id] = true
		picked = append(picked, doc)
		if short[doc.row]--; short[doc.row] == 0 {
			delete(short, doc.row)
		}
	}
	g, gctx := errgroup.WithContext(ctx)
	g.SetLimit(openDocsSeedWorkers)
	for _, doc := range picked {
		g.Go(func() error {
			size, err := dr.storedSize(gctx, doc.id)
			doc.stored = &size
			return err
		})
	}
	return len(picked), g.Wait()
}

func openDocsTypingSchedule(rngSeed uint64, i int, perMinute float64, from, to time.Time, fn func(at time.Time, word string) bool) {
	plan := []rateSegment{{from: from, rate: perMinute / 60}}
	openLoopPlan(rngSeed, uint64(i), plan, from, to, func(r *rand.Rand, next time.Time, _ bool) bool {
		return fn(next, words[r.IntN(len(words))])
	})
}

func (dr *openDocsDrive) hold(ctx context.Context) error {
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	var sockets []*openDocsDriveSocket
	for d, doc := range dr.docs {
		ed := &editorDoc{key: doc.id, artifactID: doc.id, editors: doc.sockets, anyParagraph: true, awarenessEvery: openDocsAwarenessEvery}
		if dr.markers != nil {
			ed.atEnd = true
			ed.answered = func(marker int64, applied bool) { dr.markers.answer(d, marker, applied) }
		}
		path := "/ws/doc/" + doc.id + "?" + schemapage.QueryTyping()
		if doc.deletes > 0 {
			path += "&" + contracts.WebCapabilitiesParam + "=" + contracts.WebCapabilityDocumentDelete + "&delete_count=" + strconv.FormatInt(doc.deletes, 10)
		}
		for k := range doc.sockets {
			sockets = append(sockets, &openDocsDriveSocket{doc: d, place: d + k, login: fmt.Sprintf("%s-%d-%d", dr.prefix, d, k), path: path, schema: schema, ed: ed})
		}
	}
	stats := newEditorStats()
	stats.receipts = dr.phaseReceipts
	if dr.markers != nil {
		if err := dr.checkTargets(ctx); err != nil {
			return err
		}
	}
	started := time.Now()
	end := started.Add(dr.warmup + dr.duration + openDocsHoldPastWindow)
	dr.report.Started = openDocsStamp(started)
	fmt.Fprintf(dr.stdout, "open-docs: measured from=%s to=%s\n",
		*openDocsStamp(started.Add(dr.warmup)), *openDocsStamp(started.Add(dr.warmup + dr.duration)))
	limit := end
	if dr.markers != nil {
		limit = end.Add(2 * openDocsMarkersDeadline)
	}
	holdCtx, cancel := context.WithDeadline(ctx, limit)
	defer cancel()
	inFlight := make(chan struct{}, dr.dials)
	var typing, wg sync.WaitGroup
	for i, s := range sockets {
		wg.Go(func() { dr.keepOpen(holdCtx, s, inFlight, stats) })
		if dr.perMinute > 0 {
			typing.Go(func() { dr.typeOn(holdCtx, i, s, started, end, stats) })
		}
	}
	wg.Go(func() { dr.watchHolding(holdCtx, sockets, started.Add(dr.warmup)) })
	var checked error
	var markerFile openDocsMarkersFile
	if dr.markers != nil {
		wg.Go(func() {
			for sleepUntil(holdCtx, time.Now().Add(openDocsTargetsRefresh)) {
				if err := dr.targets.refresh(holdCtx); err != nil && holdCtx.Err() == nil {
					fmt.Fprintf(dr.stderr, "open-docs: look up Dispatch's addresses: %v; keeping the last ones\n", err)
				}
			}
		})
		wg.Go(func() {
			defer cancel()
			typing.Wait()
			sleepUntil(holdCtx, end)
			markerFile, checked = dr.collectMarkers(holdCtx, sockets)
		})
	}
	typing.Wait()
	wg.Wait()
	if dr.markers != nil && checked == nil {
		checked = dr.finishMarkers(ctx, markerFile)
	}
	ended := time.Now()
	dr.report.Ended = openDocsStamp(ended)
	if ended.Before(end) {
		fmt.Fprintf(dr.stderr, "open-docs: a signal ended the hold at %s, before its end at %s\n", *dr.report.Ended, *openDocsStamp(end))
	}
	stats.mu.Lock()
	dr.report.Connects = stats.connects
	dr.report.ConnectFailures = stats.connectFailures
	dr.report.Closes = stats.closes
	dr.report.Updates = openDocsReportUpdates{Sent: stats.sent, Acknowledged: stats.acked, Refused: stats.refused, NotSent: stats.notSent}
	dr.report.AwarenessSent = stats.awarenessSent
	dr.report.AwarenessReceived = stats.awarenessReceived
	stats.mu.Unlock()
	if stats.receipts != nil {
		receipts := stats.receipts.snapshot()
		dr.report.PhaseReceipts = &receipts
	}
	return checked
}

func (dr *openDocsDrive) keepOpen(ctx context.Context, s *openDocsDriveSocket, inFlight chan struct{}, stats *editorStats) {
	shift := 0
	for ctx.Err() == nil {
		select {
		case inFlight <- struct{}{}:
		case <-ctx.Done():
			return
		}
		base, changed := dr.targets.at(s.place + shift)
		c, err := s.dial(ctx, base, s.ed, stats)
		<-inFlight
		if err != nil {
			shift++
			if ctx.Err() == nil {
				stats.recordDialFailure(err)
			}
			sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
			continue
		}
		record := dr.opened(s, c.process)
		dr.targets.recordProcess(base, c.process)
		stats.add(func(st *editorStats) { st.connects++ })
		s.current.Store(c)
		shift = 1
		if dr.holdOpen(ctx, s, c, base, changed) || c.givenUp() {
			shift = 0
		}
		s.current.Store(nil)
		dr.closed(record)
		sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
	}
}

func (c *editorConn) givenUp() bool {
	return c.synced.Load() && c.closeCode == contracts.DocumentAdmissionRevokedCloseCode
}

func (dr *openDocsDrive) holdOpen(ctx context.Context, s *openDocsDriveSocket, c *editorConn, base string, changed <-chan struct{}) (moved bool) {
	for {
		select {
		case <-c.ended:
			return false
		case <-ctx.Done():
			openDocsCloseCleanly(c)
			return false
		case <-changed:
			var place string
			if place, changed = dr.targets.at(s.place); place != base {
				s.moving.Store(c)
				s.current.Store(nil)
				openDocsAwait(ctx, time.Now().Add(openDocsCloseWait), func() bool { return !c.awaitsAnswer() })
				openDocsCloseCleanly(c)
				s.moving.Store(nil)
				return true
			}
		}
	}
}

func (dr *openDocsDrive) opened(s *openDocsDriveSocket, process string) int {
	dr.recordsMu.Lock()
	defer dr.recordsMu.Unlock()
	record := openDocsReportSocket{Doc: s.ed.artifactID, Caller: s.login, Process: process, Opened: *openDocsStamp(time.Now())}
	if dr.phaseReceipts != nil {
		record.OpenedEvent = phaseEvent()
	}
	dr.report.Sockets = append(dr.report.Sockets, record)
	return len(dr.report.Sockets) - 1
}

func (dr *openDocsDrive) closed(i int) {
	dr.recordsMu.Lock()
	defer dr.recordsMu.Unlock()
	dr.report.Sockets[i].Closed = *openDocsStamp(time.Now())
	if dr.phaseReceipts != nil {
		dr.report.Sockets[i].ClosedEvent = phaseEvent()
	}
}

func openDocsCloseCleanly(c *editorConn) {
	c.closing.Store(true)
	deadline := time.Now().Add(openDocsCloseWait)
	if err := c.ws.WriteControl(gws.CloseMessage, gws.FormatCloseMessage(gws.CloseNormalClosure, ""), deadline); err == nil {
		timer := time.NewTimer(time.Until(deadline))
		select {
		case <-c.ended:
		case <-timer.C:
		}
		timer.Stop()
	}
	c.close()
}

func (dr *openDocsDrive) typeOn(ctx context.Context, i int, s *openDocsDriveSocket, started, end time.Time, stats *editorStats) {
	positions := rand.New(rand.NewPCG(dr.rngSeed, 1<<32+uint64(i)))
	openDocsTypingSchedule(dr.rngSeed, i, dr.perMinute, started, end, func(at time.Time, word string) bool {
		if !sleepUntil(ctx, at) {
			return false
		}
		c := s.current.Load()
		if c == nil || !c.synced.Load() {
			stats.add(func(st *editorStats) { st.notSent["disconnected"]++ })
			return true
		}
		text, marker := " "+word, int64(0)
		if dr.markers != nil {
			marker = dr.markers.next(s.doc)
			text = " " + markerTag(dr.markers.nonce, marker)
		}
		stats.recordSend(c.send(positions, text, marker, true, nil), false)
		return true
	})
}

func (dr *openDocsDrive) watchHolding(ctx context.Context, sockets []*openDocsDriveSocket, warmupEnd time.Time) {
	tick := time.NewTicker(openDocsHoldPoll)
	defer tick.Stop()
	told := false
	held := make([]bool, len(dr.docs))
	for {
		clear(held)
		docs, synced := 0, 0
		for _, s := range sockets {
			if c := s.current.Load(); c != nil && c.synced.Load() {
				synced++
				if !held[s.doc] {
					held[s.doc] = true
					docs++
				}
			}
		}
		if synced == len(sockets) {
			dr.report.HoldingAt = openDocsStamp(time.Now())
			fmt.Fprintf(dr.stdout, "open-docs: holding %d documents, %d sockets\n", len(dr.docs), len(sockets))
			return
		}
		if !told && !time.Now().Before(warmupEnd) {
			told = true
			fmt.Fprintf(dr.stdout, "open-docs: holding %d of %d documents, %d of %d sockets at the warm-up's end\n",
				docs, len(dr.docs), synced, len(sockets))
		}
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
	}
}

func (dr *openDocsDrive) write() error {
	for _, doc := range dr.docs {
		if doc.id != "" {
			dr.report.Documents = append(dr.report.Documents, openDocsReportDocument{
				ID: doc.id, Row: doc.row, TargetBytes: doc.target, StoredBytes: doc.stored, Sockets: doc.sockets, Pick: doc.pick,
			})
		}
	}
	path := filepath.Join(dr.out, openDocsReportName)
	if err := openDocsWriteJSON(path, dr.report); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	u := dr.report.Updates
	fmt.Fprintf(dr.stderr, "open-docs: ended: %d documents, %d socket connections (%d connects, connect failures %v, closes %v); "+
		"updates sent %d, acknowledged %d, refused %d, not sent %v; awareness sent %d, received %d; wrote %s\n",
		len(dr.report.Documents), len(dr.report.Sockets), dr.report.Connects, dr.report.ConnectFailures, dr.report.Closes,
		u.Sent, u.Acknowledged, u.Refused, u.NotSent, dr.report.AwarenessSent, dr.report.AwarenessReceived, path)
	return nil
}
