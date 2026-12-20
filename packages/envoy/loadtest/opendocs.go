package main

// The open-documents drive (loadgen open-docs, README "Open documents"): it keeps a whole-number
// multiple of a reading's documents open on one Dispatch at the same time, each document of its
// row's size with its row's sockets, for a warm-up and a measured time, every socket typing at the
// drive's own rate, and writes its report open-docs.json. The reading file is open-docs-day's
// (opendocs_mix.go); each socket is a browser editor of editors.go (dialEditor).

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

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/loadtest/signin"
)

const (
	// openDocsReportName is the drive's report in its -out directory.
	openDocsReportName = "open-docs.json"
	// openDocsSeedWorkers bounds the issue creates and the size reads in flight, as loadgen seed's
	// default -workers does its writes.
	openDocsSeedWorkers = 8
	// openDocsCloseWait is how long a socket's clean close waits for the room's answering close
	// frame before it closes the connection all the same.
	openDocsCloseWait = 5 * time.Second
	// openDocsHoldPoll is how often the drive looks whether every socket is synced.
	openDocsHoldPoll = 20 * time.Millisecond
	// openDocsHoldPastWindow is how long the drive holds past its measured window, so the window's
	// last reading, at started + warm-up + duration, falls while every socket is still open. The
	// documents are counted from Dispatch's access lines, whose close Dispatch's clock stamps; that
	// clock runs some milliseconds apart from the drive's, and a second is far past that.
	openDocsHoldPastWindow = time.Second
	// openDocsTimeLayout is the report's form of a time: RFC 3339 in UTC, with microseconds.
	openDocsTimeLayout = "2006-01-02T15:04:05.000000Z07:00"
)

// openDocsNewestVersion is a time after every version's creation, so the size of a document read
// at it (openDocsFetchArtifactSizeAt) is its newest version's.
var openDocsNewestVersion = time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)

// openDocsReport is the drive's report, open-docs.json: what it was asked to hold, the documents
// it held and every socket it opened. open-docs-series reads it for the run's window, its target
// and its sockets, each of which must have an access line. Times are RFC 3339 in UTC; a time the
// drive never reached is null.
type openDocsReport struct {
	URL       string `json:"url"`
	Multiple  int    `json:"multiple"`
	MixFile   string `json:"mix_file"`
	MixSHA256 string `json:"mix_sha256"`
	// RatePerMinute is each socket's typing rate, which the drive chose: production's rate of
	// edits is not in its access log (RateChosenByDrive).
	RatePerMinute     float64 `json:"rate_per_minute"`
	RateChosenByDrive bool    `json:"rate_chosen_by_drive"`
	WarmupS           float64 `json:"warmup_s"`
	DurationS         float64 `json:"duration_s"`
	// PersonPrefix starts every socket's caller, <prefix>-<document>-<socket>: an access line whose
	// caller is the prefix or starts with <prefix>- is the drive's (openDocsDriveCaller).
	PersonPrefix string `json:"person_prefix"`
	// SeedingStarted and SeededAt bound the seeding, or the pick of -docs' documents; Started is
	// the first dial, HoldingAt the first time every socket was synced, Ended the time every
	// socket had closed.
	SeedingStarted *string                  `json:"seeding_started"`
	SeededAt       *string                  `json:"seeded_at"`
	Started        *string                  `json:"started"`
	HoldingAt      *string                  `json:"holding_at"`
	Ended          *string                  `json:"ended"`
	Documents      []openDocsReportDocument `json:"documents"`
	Sockets        []openDocsReportSocket   `json:"sockets"`
	Connects       int                      `json:"connects"`
	// ConnectFailures are the dials that failed, by reason ("http 503" for an upgrade the server
	// refused, "dial" for any other); Closes are the connections the server ended, by close code
	// ("1006" for one with no close frame). The drive's own closes at the end are not among them.
	ConnectFailures map[string]int        `json:"connect_failures"`
	Closes          map[string]int        `json:"closes"`
	Updates         openDocsReportUpdates `json:"updates"`
}

// openDocsReportDocument is one document the drive held: copy c of row r is document
// c·rows + r. StoredBytes is null when its size was never read.
type openDocsReportDocument struct {
	ID          string `json:"id"`
	Row         int    `json:"row"`
	TargetBytes int64  `json:"target_bytes"`
	StoredBytes *int64 `json:"stored_bytes"`
	Sockets     int    `json:"sockets"`
}

// openDocsReportSocket is one connection a socket made: Doc is the document's artifact id, the
// room of its access line, and Process the Dispatch process its upgrade answer named.
type openDocsReportSocket struct {
	Doc     string `json:"doc"`
	Caller  string `json:"caller"`
	Process string `json:"process"`
	Opened  string `json:"opened"`
	Closed  string `json:"closed"`
}

// openDocsReportUpdates counts the typing: Acknowledged and Refused are the sent updates the room
// answered with SyncStatus 1 and 0, NotSent the scheduled updates that were not sent, by reason:
// disconnected or write failed. The drive's rule types into every copy (editParagraph), so none is
// no paragraph.
type openDocsReportUpdates struct {
	Sent         int            `json:"sent"`
	Acknowledged int            `json:"acknowledged"`
	Refused      int            `json:"refused"`
	NotSent      map[string]int `json:"not_sent"`
}

// openDocsDriveDeps are where the drive prints: the holding line on stdout, its log on stderr.
type openDocsDriveDeps struct {
	stdout, stderr io.Writer
}

// openDocsDrive is one run of the drive: its flags, its documents (copy c of mix row r is
// document c·len(rows) + r) and the report it fills.
type openDocsDrive struct {
	api              *api
	project, prefix  string
	docsFile, out    string
	multiple, dials  int
	warmup, duration time.Duration
	perMinute        float64
	rngSeed          uint64
	rows             []openDocsMixRow
	docs             []*openDocsDocument
	stdout, stderr   io.Writer

	// report's Sockets are appended under recordsMu while the sockets run.
	recordsMu sync.Mutex
	report    openDocsReport
}

// openDocsDocument is one document of the drive: its row, and once seeded or picked its id and
// stored size.
type openDocsDocument struct {
	row     int
	target  int64
	sockets int
	id      string
	stored  *int64
}

// openDocsDriveSocket is socket k of document d: who it logs in as, where, and its connection
// while it has one.
type openDocsDriveSocket struct {
	doc     int
	login   string
	url     string
	ed      *editorDoc
	current atomic.Pointer[editorConn]
}

// openDocsDriveRun is `loadgen open-docs`. A SIGINT or SIGTERM ends the hold early, as cleanly as
// its end does, and the report is written all the same.
func openDocsDriveRun(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return openDocsDriveRunWith(ctx, args, openDocsDriveDeps{stdout: os.Stdout, stderr: os.Stderr})
}

// openDocsDefaultPeak is the peak of the reading the binary carries, as the help states it.
func openDocsDefaultPeak() string {
	mix, err := openDocsParseMix(openDocsDefaultMixName, openDocsDefaultMix)
	if err != nil {
		return "its peak is unreadable: " + err.Error()
	}
	return fmt.Sprintf("production's peak of %d documents open at %s, with %d sockets, in %d rows", mix.Peak.Documents, mix.Peak.At, mix.Peak.Sockets, len(mix.Rows))
}

func openDocsDriveRunWith(ctx context.Context, args []string, deps openDocsDriveDeps) error {
	fs := newCommandFlagSet("open-docs", "-url <Dispatch URL> -multiple <M> (-project <KEY> | -docs <file>) -token-file <file> -out <dir> [flags]",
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
lower end), and refuses, naming each row short of documents, before any socket opens.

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
              sockets
  sockets     one record a connection: doc (the artifact id), caller, process (the
              X-Dispatch-Process header of the upgrade answer, "" for none), opened, closed
              ("" for one that never closed)
  connects, connect_failures (by reason: "http <status>" or "dial"), closes (the closes the
              server made, by close code, 1006 with no close frame, or "read error")
  updates     sent, acknowledged and refused (the room's SyncStatus 1 and 0), and not_sent by
              reason (disconnected, write failed)
loadgen open-docs-series turns one run of the drive into series.json, which open-docs-judge judges.`)
	baseURL := fs.String("url", "", "Dispatch's base URL, http://host:port or https://...; the sockets dial its ws:// or wss:// form (required)")
	multiple := fs.Int("multiple", 0, "copies of each row of the mix to hold open, a whole number from 1 to 100 (required)")
	mixPath := fs.String("mix", "", "the reading file whose rows the drive holds open (open-docs-day -mix-out); empty: the committed "+
		openDocsDefaultMixName+", which the binary carries")
	docsFrom := fs.String("docs", "seed", `"seed" to create each document as an issue of -project, or a file of artifact ids, one a line, `+
		"to pick each document from by its stored size")
	project := fs.String("project", "", "the project the drive creates its issues in (required with -docs seed)")
	tokenFile := fs.String("token-file", "", "file holding Dispatch's agent bearer, for the issue creates and size reads (required; never printed)")
	prefix := fs.String("person-prefix", "opendocs", "socket k of document d logs in as <prefix>-<d>-<k> (X-Dispatch-User, or signed in)")
	warmup := fs.Duration("warmup", 5*time.Minute, "the hold before the measured time, from the first dial; 0 or more")
	duration := fs.Duration("duration", time.Hour, "the measured time, after the warm-up; more than 0")
	perMinute := fs.Float64("updates-per-minute", 1, "each socket's typing rate, open-loop Poisson; 0 types nothing")
	dials := fs.Int("dial-concurrency", 16, "socket dials in flight at most, 1 or more")
	rngSeed := fs.Uint64("rng-seed", 1, "seed of the specs' text and of every socket's typing schedule")
	out := fs.String("out", "", "directory to write open-docs.json in (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	switch {
	case *multiple < 1 || *multiple > 100:
		return fmt.Errorf("-multiple must be a whole number from 1 to 100, not %d", *multiple)
	case !strings.HasPrefix(*baseURL, "http://") && !strings.HasPrefix(*baseURL, "https://"):
		return fmt.Errorf("-url must be Dispatch's http:// or https:// base URL, not %q", *baseURL)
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
	case *dials < 1:
		return fmt.Errorf("-dial-concurrency must be at least 1")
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
	var token string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}); err != nil {
		return err
	}
	var ids []string
	if *docsFrom != "seed" {
		if ids, err = openDocsReadIDs(*docsFrom); err != nil {
			return err
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return fmt.Errorf("create -out: %w", err)
	}
	sum := sha256.Sum256(mixBytes)
	dr := &openDocsDrive{
		api: newAPI(*baseURL, token, openDocsSeedWorkers), project: *project, prefix: *prefix, docsFile: *docsFrom, out: *out,
		multiple: *multiple, dials: *dials, warmup: *warmup, duration: *duration, perMinute: *perMinute, rngSeed: *rngSeed,
		rows: mix.Rows, stdout: deps.stdout, stderr: deps.stderr,
		report: openDocsReport{
			URL: *baseURL, Multiple: *multiple, MixFile: mixName, MixSHA256: hex.EncodeToString(sum[:]),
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
	dr.report.SeedingStarted = openDocsStamp(time.Now())
	if ids == nil {
		err = dr.seed(ctx)
	} else {
		err = dr.pick(ctx, ids)
	}
	if err != nil {
		return errors.Join(err, dr.write())
	}
	dr.report.SeededAt = openDocsStamp(time.Now())
	dr.hold(ctx)
	return dr.write()
}

// openDocsReadIDs reads -docs' file: one artifact id a line, blank lines skipped, each id once.
func openDocsReadIDs(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read -docs: %w", err)
	}
	var ids []string
	seen := map[string]bool{}
	for line := range strings.Lines(string(b)) {
		id := strings.TrimSpace(line)
		if id != "" && !seen[id] {
			seen[id] = true
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil, fmt.Errorf("-docs %s holds no artifact id", path)
	}
	return ids, nil
}

// openDocsStamp is t in the report's form.
func openDocsStamp(t time.Time) *string {
	s := t.UTC().Format(openDocsTimeLayout)
	return &s
}

// openDocsWithinTolerance says whether a stored size is within max(64 bytes, 2% of the target)
// of a row's target.
func openDocsWithinTolerance(stored, target int64) bool {
	lo, hi := openDocsTolerance(target)
	return lo <= stored && stored <= hi
}

// openDocsTolerance is the interval of stored sizes within max(64 bytes, 2% of the target) of
// target, both ends included.
func openDocsTolerance(target int64) (lo, hi int64) {
	tol := max(64, target/50)
	return target - tol, target + tol
}

// seed creates each document as an issue of the drive's project, with bounded concurrency, then
// reads each one's stored size, and refuses, naming each row whose document is outside its
// tolerance, before any socket opens.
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

// createIssue creates document d as loadgen seed creates an issue (seedIssueWith), as an agent:
// its spec is a heading and paragraphs of the row's size, and the 0-byte row's issue has no spec.
func (dr *openDocsDrive) createIssue(ctx context.Context, d int, doc *openDocsDocument) error {
	title := fmt.Sprintf("Open document %d of %s: row %d, %d bytes", d, dr.prefix, doc.row, doc.target)
	body := map[string]any{"project": dr.project, "title": title, "force": true, "actor": sessionActor("ses-" + dr.prefix)}
	if doc.target > 0 {
		body["spec"] = openDocsSpecText(rand.New(rand.NewPCG(dr.rngSeed, uint64(d))), title, int(doc.target))
	}
	res := dr.api.callRetry(ctx, "POST", "/api/v1/issues", who{}, body)
	if !res.ok() {
		return fmt.Errorf("create document %d (row %d): %d %s %v", d, doc.row, res.status, trunc(res.body), res.err)
	}
	var created struct {
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	if err := json.Unmarshal(res.body, &created); err != nil || created.PrimaryArtifactID == "" {
		return fmt.Errorf("decode document %d (row %d): %v %s", d, doc.row, err, trunc(res.body))
	}
	doc.id = created.PrimaryArtifactID
	return nil
}

// storedSize is the size of id's newest version (model.VersionSize).
func (dr *openDocsDrive) storedSize(ctx context.Context, id string) (int64, error) {
	return openDocsFetchArtifactSizeAt(ctx, dr.api.client, dr.api.base, dr.api.token, id, openDocsNewestVersion)
}

// openDocsSpecText is a spec of exactly target bytes (4 at least) whose every byte is typeable
// text: a "# " heading of title, then paragraphs of seed.go's vocabulary, the last one cut to fit,
// and no table. A target too small for a paragraph is the heading alone, cut to fit.
func openDocsSpecText(r *rand.Rand, title string, target int) string {
	heading := "# " + title + "\n"
	if target < len(heading)+3 {
		return "# " + openDocsFit(r, title, max(target-3, 1)) + "\n"
	}
	var b strings.Builder
	b.Grow(target)
	b.WriteString(heading)
	// Each paragraph is "\n" + text + "\n"; the last takes what is left.
	for left := target - b.Len(); left > 0; left = target - b.Len() {
		text := sentence(r, 8+r.IntN(40)) + "."
		if left-len(text)-2 < 3 {
			text = openDocsFit(r, text, left-2)
		}
		b.WriteString("\n" + text + "\n")
	}
	return b.String()
}

// openDocsFit is text cut or lengthened with words to exactly n bytes, ending on a letter, since a
// renderer trims a paragraph's trailing space.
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

// pick gives each document a document of -docs' file whose stored size is within its row's
// tolerance, each used once, and refuses, naming each row that is short of documents, before any
// socket opens; it refuses only when no such matching exists. It reads each listed document's size
// once, at most openDocsSeedWorkers at a time. Each document's tolerance is an interval of sizes
// (openDocsTolerance), and the rows' intervals overlap, so it matches as for intervals and points:
// the documents in order of their interval's upper end, lowest first (then its lower end, then
// their order), each taking the smallest size not taken yet at or above its lower end (then the
// earliest in the file), which finds a document for every one whenever the file holds enough.
func (dr *openDocsDrive) pick(ctx context.Context, ids []string) error {
	start := time.Now()
	fmt.Fprintf(dr.stderr, "open-docs: picking %d documents (%d of each of %d rows) of the %d in %s by size\n",
		len(dr.docs), dr.multiple, len(dr.rows), len(ids), dr.docsFile)
	type listed struct {
		id    string
		size  int64
		taken bool
	}
	files := make([]*listed, len(ids))
	for i, id := range ids {
		files[i] = &listed{id: id}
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
	slices.SortStableFunc(files, func(a, b *listed) int { return cmp.Compare(a.size, b.size) })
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
		i, _ := slices.BinarySearchFunc(files, lo, func(f *listed, lo int64) int { return cmp.Compare(f.size, lo) })
		for i < len(files) && files[i].taken {
			i++
		}
		if i == len(files) || files[i].size > hi {
			short[doc.row]++
			continue
		}
		files[i].taken = true
		size := files[i].size
		doc.id, doc.stored = files[i].id, &size
	}
	if len(short) > 0 {
		var rows []string
		for _, row := range slices.Sorted(maps.Keys(short)) {
			rows = append(rows, fmt.Sprintf("row %d (%d bytes): none for %d of %d copies", row, dr.rows[row].Bytes, short[row], dr.multiple))
		}
		return fmt.Errorf("refusing to drive: %s has too few documents within max(64 B, 2%%) of their row, each used once: %s",
			dr.docsFile, strings.Join(rows, "; "))
	}
	fmt.Fprintf(dr.stderr, "open-docs: picked %d documents in %s, each within max(64 B, 2%%) of its row\n",
		len(dr.docs), time.Since(start).Round(time.Millisecond))
	return nil
}

// openDocsTypingSchedule walks socket i's typing schedule from from to to: open-loop Poisson at
// perMinute, on stream i of rngSeed (openLoopPlan), each update with the word it types, drawn from
// the same stream as startEditors draws it. fn returns false to end the walk.
func openDocsTypingSchedule(rngSeed uint64, i int, perMinute float64, from, to time.Time, fn func(at time.Time, word string) bool) {
	plan := []rateSegment{{from: from, rate: perMinute / 60}}
	openLoopPlan(rngSeed, uint64(i), plan, from, to, func(r *rand.Rand, next time.Time, _ bool) bool {
		return fn(next, words[r.IntN(len(words))])
	})
}

// hold opens every socket, holds them from the first dial for the warm-up, the duration and
// openDocsHoldPastWindow, or until ctx ends, then closes each from the drive's side and waits for
// every one to end.
func (dr *openDocsDrive) hold(ctx context.Context) {
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	base := "ws" + strings.TrimPrefix(dr.api.base, "http")
	var sockets []*openDocsDriveSocket
	for d, doc := range dr.docs {
		// The drive's documents are not seeded specs: its editors type by the drive's rule.
		ed := &editorDoc{key: doc.id, artifactID: doc.id, editors: doc.sockets, anyParagraph: true}
		url := base + "/ws/doc/" + doc.id + "?schema_version=" + schema
		for k := range doc.sockets {
			sockets = append(sockets, &openDocsDriveSocket{doc: d, login: fmt.Sprintf("%s-%d-%d", dr.prefix, d, k), url: url, ed: ed})
		}
	}
	stats := newEditorStats()
	started := time.Now()
	end := started.Add(dr.warmup + dr.duration + openDocsHoldPastWindow)
	dr.report.Started = openDocsStamp(started)
	holdCtx, cancel := context.WithDeadline(ctx, end)
	defer cancel()
	inFlight := make(chan struct{}, dr.dials)
	var wg sync.WaitGroup
	for i, s := range sockets {
		wg.Go(func() { dr.keepOpen(holdCtx, s, schema, inFlight, stats) })
		if dr.perMinute > 0 {
			wg.Go(func() { dr.typeOn(holdCtx, i, s, started, end, stats) })
		}
	}
	wg.Go(func() { dr.watchHolding(holdCtx, sockets, started.Add(dr.warmup)) })
	wg.Wait()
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
	stats.mu.Unlock()
}

// keepOpen keeps socket s open until ctx ends, as startEditors keeps an editor open: a dial (at
// most cap(inFlight) of them in flight), and editorReconnectDelay after a failed dial or a close
// the server made, another. Each connection is one record of the report. When ctx ends it closes
// the connection cleanly (openDocsCloseCleanly).
func (dr *openDocsDrive) keepOpen(ctx context.Context, s *openDocsDriveSocket, schema string, inFlight chan struct{}, stats *editorStats) {
	for ctx.Err() == nil {
		select {
		case inFlight <- struct{}{}:
		case <-ctx.Done():
			return
		}
		c, err := dialEditor(ctx, s.url, s.login, schema, s.ed, stats)
		<-inFlight
		if err != nil {
			if ctx.Err() == nil {
				stats.recordDialFailure(err)
			}
			sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
			continue
		}
		record := dr.opened(s, c.process)
		stats.add(func(st *editorStats) { st.connects++ })
		s.current.Store(c)
		select {
		case <-c.ended:
		case <-ctx.Done():
			openDocsCloseCleanly(c)
		}
		s.current.Store(nil)
		dr.closed(record)
		sleepUntil(ctx, time.Now().Add(editorReconnectDelay))
	}
}

// opened records a connection of s that opened now and returns its record's index.
func (dr *openDocsDrive) opened(s *openDocsDriveSocket, process string) int {
	dr.recordsMu.Lock()
	defer dr.recordsMu.Unlock()
	dr.report.Sockets = append(dr.report.Sockets, openDocsReportSocket{
		Doc: s.ed.artifactID, Caller: s.login, Process: process, Opened: *openDocsStamp(time.Now()),
	})
	return len(dr.report.Sockets) - 1
}

// closed records that the connection of record i closed now.
func (dr *openDocsDrive) closed(i int) {
	dr.recordsMu.Lock()
	defer dr.recordsMu.Unlock()
	dr.report.Sockets[i].Closed = *openDocsStamp(time.Now())
}

// openDocsCloseCleanly ends c from the drive's side as a browser ends a socket on a clean exit: a
// close frame (normal closure) first, the room's answering close awaited for openDocsCloseWait at
// most, then the connection's close, once its reader has ended. Its close is not counted.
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

// typeOn types on socket i from started to end on its schedule (openDocsTypingSchedule), one word
// an update into its copy (editorConn.send) by the drive's rule: after the first character of any
// paragraph that holds one text run, the first included, and in a new paragraph at the
// document's end when it holds none, so every copy takes the update. An update due while the
// socket is not connected and synced is not sent, and counts by its reason.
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
		stats.recordSend(c.send(positions, " "+word, true, nil), false)
		return true
	})
}

// watchHolding prints the holding line once every socket is synced, and records when; if that has
// not happened by the warm-up's end, it prints there what the drive holds, so a caller that waits
// for the line never waits past the warm-up.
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

// write writes the report into -out with what the drive has: the documents it seeded or picked,
// and the sockets it opened. It logs the end's counts.
func (dr *openDocsDrive) write() error {
	for _, doc := range dr.docs {
		if doc.id != "" {
			dr.report.Documents = append(dr.report.Documents, openDocsReportDocument{
				ID: doc.id, Row: doc.row, TargetBytes: doc.target, StoredBytes: doc.stored, Sockets: doc.sockets,
			})
		}
	}
	path := filepath.Join(dr.out, openDocsReportName)
	if err := openDocsWriteJSON(path, dr.report); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	u := dr.report.Updates
	fmt.Fprintf(dr.stderr, "open-docs: ended: %d documents, %d socket connections (%d connects, connect failures %v, closes %v); "+
		"updates sent %d, acknowledged %d, refused %d, not sent %v; wrote %s\n",
		len(dr.report.Documents), len(dr.report.Sockets), dr.report.Connects, dr.report.ConnectFailures, dr.report.Closes,
		u.Sent, u.Acknowledged, u.Refused, u.NotSent, path)
	return nil
}
