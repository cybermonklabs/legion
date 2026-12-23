package main

// loadgen background counts the owed work of each background loop of Dispatch that R20 of
// dispatch://INFRA-7159 covers, from the copy's database and its NATS, at each point of the
// pre-window phase that cluster.sh replay-mix --background-multiple runs: before it (-phase
// before, its step 0), after its step 1 drained each loop it feeds (-phase drain), with the worker
// stopped before its writes (-phase held, its step 2), and at the window's start and end (-phase
// start, end), which judge-input carries into the report's Background work section. At the start,
// given the step 0 and step 2 counts, it first raises each re-mark loop.
//
// backgroundLoops and backgroundOutLoops are the inventory of the loops the server starts, each in
// one class (backgroundClass); background_inventory_test.go derives the loops from the server's
// code and fails on one the inventory does not class. A covered loop's owed work is work stored
// for it (rows, the events past a cursor, a consumer's messages, a bucket's keys) that writes,
// requests or published messages add, so it grows with the copy's data or the load. A re-mark
// loop's raise marks done work owed again, by M × max(B, R) − R units to M × max(B, R), where
// doing the work again repeats no side effect. The phase's step 1 drains each phase loop and its
// step 3 feeds it with writes at the multiple, with the worker stopped; loadgen background only
// counts it. A loop whose ratio is not gated is drained and fed the same way, and its class says
// why no run shows it at the multiple. A loop out of R20 says why, with the code it rests on.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/natsconn"
)

// The phases of a run loadgen background counts at.
const (
	backgroundPhaseBefore = "before"
	backgroundPhaseHeld   = "held"
	backgroundPhaseStart  = "start"
	backgroundPhaseEnd    = "end"
)

// The files loadgen background writes at each phase.
const (
	backgroundBeforeFile = "background-before.json"
	backgroundStartFile  = "background-start.json"
	backgroundEndFile    = "background-end.json"
)

// backgroundNATSWait bounds each read of the copy's NATS.
const backgroundNATSWait = 30 * time.Second

// backgroundFile is one phase's file: the phase it was counted at, the multiple the run asked for,
// when it was counted, each counted loop's owed work then, each loop out of R20 that is not
// counted, with its reason, and the embedding queue's pending and embedded rows then; at the
// start, also those rows before the raise (the pre-window phase's step 5) and the phase's T and
// pod stops, in step 0's file its setup wait on the work the copy or the setup left owed, and in
// step 1's file each phase loop's drain.
type backgroundFile struct {
	Phase            string               `json:"phase"`
	Multiple         float64              `json:"multiple"`
	At               time.Time            `json:"at"`
	Loops            []backgroundLoop     `json:"loops"`
	Out              []backgroundOut      `json:"out,omitempty"`
	Embedding        *backgroundEmbedding `json:"embedding,omitempty"`
	EmbeddingAtRaise *backgroundEmbedding `json:"embedding_at_raise,omitempty"`
	Prewindow        *backgroundPrewindow `json:"prewindow,omitempty"`
	Setup            *backgroundSetup     `json:"setup,omitempty"`
	Drained          []backgroundDrained  `json:"drained,omitempty"`
}

// backgroundLoop is one loop's owed work in units of unit, and how what the count reads was made:
// what a raise did, what raises it apart from loadgen background, or why it is out of R20.
// Unmeasured says why a loop was not counted, in which case Owed is no count.
type backgroundLoop struct {
	Loop       string            `json:"loop"`
	Owed       int64             `json:"owed"`
	Unit       string            `json:"unit"`
	Class      string            `json:"class,omitempty"`
	How        string            `json:"how"`
	Unmeasured string            `json:"unmeasured,omitempty"`
	Parts      []backgroundCount `json:"parts,omitempty"`
}

type backgroundCount struct {
	Name string `json:"name"`
	Owed int64  `json:"owed"`
	Unit string `json:"unit"`
}

type backgroundCountDef struct {
	name, unit string
}

// backgroundOut is a loop out of R20 that loadgen background does not count, and why.
type backgroundOut struct {
	Loop   string `json:"loop"`
	Reason string `json:"reason"`
}

// backgroundClass is a loop's class in R20's inventory.
type backgroundClass int

const (
	// classReMark is covered, raised by loadgen background marking done work owed again (raise).
	classReMark backgroundClass = iota + 1
	// classPhase is covered, drained by the pre-window phase's step 1 and fed by its step 3.
	classPhase
	// classUngated is covered and drained and fed as a phase loop is, with its ratio not gated:
	// what it owes at a start does not grow with the multiple, for the reason its why gives, so no
	// run shows R20's "at a chosen multiple of today's" for it.
	classUngated
	// classOut is out of R20, for the reason its why gives, with the code it rests on.
	classOut
)

// String is the class as the files and the report name it.
func (c backgroundClass) String() string {
	switch c {
	case classReMark:
		return "covered, re-marked"
	case classPhase:
		return "covered, by the pre-window phase"
	case classUngated:
		return "covered, ratio not gated"
	case classOut:
		return "out of R20"
	}
	return ""
}

// covered is whether R20 covers a loop of the class.
func (c backgroundClass) covered() bool {
	return c == classReMark || c == classPhase || c == classUngated
}

// drained is whether the pre-window phase drains and feeds a loop of the class.
func (c backgroundClass) drained() bool { return c == classPhase || c == classUngated }

// backgroundLoopDef is one counted loop: its name, the unit of its owed work, where its count
// reads (tables of the database and count, durable consumers of bus.Stream, or keys of a bucket),
// its class and why: for a phase loop what drains and feeds it, for one whose ratio is not gated
// and one out of R20 the reason, and for a re-mark loop whose drain is last why step 2's stop of
// the worker does not hold it. A re-mark loop's raise marks its done work owed again, and a loop
// the pre-window phase drains has its drain, by the server's own path, as has a re-mark loop step
// 1 drains last (phaseDrain.last). lowerOnly says why the judge holds only the lower side of the
// loop's start to M times its base, where it does.
// uncounted names each part of its owed work the count leaves out, with why: a part the phase
// neither drains nor feeds would break the multiple. unmeasuredWhen answers true in a state whose
// owed work count does not measure, and unmeasuredWhy says why. A raise the copy holds too little
// done work for first logs summarize's lines, what the loop's count counted, read from the copy's
// database and NATS (js nil where loadgen background was given no -nats), so the refusal's log
// says why the work stays owed.
type backgroundLoopDef struct {
	name, unit     string
	tables         []string
	count          string
	parts          []backgroundCountDef
	consumers      []string
	keys           *backgroundKeys
	class          backgroundClass
	why            string
	raise          func(ctx context.Context, tx pgx.Tx, extra int64) (raised int64, how string, err error)
	summarize      func(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext) []string
	drain          *phaseDrain
	lowerOnly      string
	uncounted      string
	unmeasuredWhen string
	unmeasuredWhy  string
}

// backgroundKeys are the keys of bucket that match any of filters, each a key's last value that is
// no delete; with owes, only those whose value owes the loop work at the count's time, which what
// names. A loop whose count reads the values (owes) is unmeasured where the bucket cannot be read.
type backgroundKeys struct {
	bucket  string
	filters []string
	owes    func(key string, value []byte, now time.Time) bool
	what    string
}

func runBackground(args []string) error {
	fs := newCommandFlagSet("background", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	natsURL := fs.String("nats", "", "the copy's NATS URL, whose consumers and CI bucket hold the NATS loops' owed work; without it those loops are written unmeasured, with no count")
	phase := fs.String("phase", "", "before (the pre-window phase's step 0), drain (its step 1), held (its step 2), start (the window's start, which raises each re-mark loop first) or end (the window's end) (required)")
	multiple := fs.Float64("multiple", 1, "the run's multiple M, at least 1; -phase start raises each re-mark loop by M × max(B, R) − R, and every phase records it")
	beforePath := fs.String("before", "", "with -phase start: the -phase before file, which holds each loop's count B")
	heldPath := fs.String("held", "", "with -phase start: the -phase held file, which holds each loop's count R")
	phaseRecord := fs.String("phase-record", "", "with -before and -held: the pre-window phase's "+prewindowFile+", beside its step 3 writes' directory "+prewindowWritesDir+"/, whose T and each pod's stop after the phase's last write the start file records (required with -before)")
	copyPath := fs.String("copy", "", "with -phase before: the copy's copy.json, whose multiple -multiple may not pass: the phase sends copy k of each write to replica k of its item (required above multiple 1)")
	embedPending := fs.Int64("embed-pending", 0, "with -phase before: first wait until the embedding queue holds at most this many pending rows, above -embed-floor, the stated backlog B is read at")
	embedFloor := fs.Int64("embed-floor", 1000, "with -embed-pending: the fewest pending rows the queue may hold when B is read; fewer stops the count, naming the embedding queue")
	embedWait := fs.Duration("embed-wait", 30*time.Minute, "with -embed-pending: the most it waits for the queue to come down to its target")
	dispatchURL := fs.String("url", "", "with -phase drain, and with -phase before for its setup wait: the copy's Dispatch, through which each live document the compaction sweep owes is read")
	var token, tokenFile string
	fs.StringVar(&tokenFile, "token-file", "", "with -url: file holding the copy's Dispatch agent token, with which each owed document is read and each of their projects asked whether it sees it")
	apiPods := fs.Int("api-pods", 0, "with -phase before -url: how many api pods take the setup wait's reads, which the file records beside each loop's rate")
	out := fs.String("out", "", "where the file is written, <step>/background-<phase>.json (required)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen background -phase before|drain|held|start|end [-multiple <m>] [-copy <copy.json>] [-embed-pending <n>] [-url <dispatch> -token-file <path> [-api-pods <n>]] [-before <file> -held <file> -phase-record <phase.json>] (-pg <postgres url> | -pg-file <path>) [-nats <url>] -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Counts the owed work of each background loop R20 covers, from the copy's database and NATS, and writes")
		_, _ = fmt.Fprintln(fs.Output(), `{"phase","multiple","at","loops":[{"loop","owed","unit","how","unmeasured","parts":[{"name","owed","unit"}]}],`)
		_, _ = fmt.Fprintln(fs.Output(), `"out":[{"loop","reason"}],"embedding":{"pending","embedded"},"embedding_at_raise","prewindow":{"duration","last_write",`)
		_, _ = fmt.Fprintln(fs.Output(), `"pods":[{"pod","deployment","gone_at","seconds_after_last_write"}]}}. A multi-input loop records each part separately.`)
		_, _ = fmt.Fprintln(fs.Output(), "Its owed count is their sum, in input debts, not distinct recomputations. With -phase start,")
		_, _ = fmt.Fprintln(fs.Output(), "-before, -held and -phase-record it first raises each re-mark loop by M × max(B, R) − R, by marking done work owed")
		_, _ = fmt.Fprintln(fs.Output(), "again (the check states settler's: each issue no mark names that a trigger of check_states_owed can mark, by issue")
		_, _ = fmt.Fprintln(fs.Output(), "key), and stops naming a loop whose done work is too little, first logging what that loop's count counted where")
		_, _ = fmt.Fprintln(fs.Output(), "it has a summary (the check states settler's: its marks due now and later by failures, samples, and the heads of")
		_, _ = fmt.Fprintln(fs.Output(), "the issues with failures with their keys in the copy's CI-record bucket), and records the phase's T and pod stops (prewindow),")
		_, _ = fmt.Fprintln(fs.Output(), "which a base made of the file carries. It raises no other loop: how says what raises it, or why it is out of R20.")
		_, _ = fmt.Fprintln(fs.Output(), "-phase before -multiple M refuses an M above -copy's multiple before it reads anything. -phase before -url first")
		_, _ = fmt.Fprintln(fs.Output(), "drains the work the copy or the setup left owed in each loop the pre-window phase feeds, reading each live document")
		_, _ = fmt.Fprintln(fs.Output(), "the compaction sweep owes through Dispatch, each loop beginning to drain within its -phase drain bound, or its")
		_, _ = fmt.Fprintf(fs.Output(), "begin bound where the server holds work back until it is due (%s), then\n", setupBegins())
		_, _ = fmt.Fprintln(fs.Output(), "within twice the time the rate of its first minute of draining gives its work, or that bound where it is longer,")
		_, _ = fmt.Fprintln(fs.Output(), "and records it as \"setup\":{\"api_pods\",")
		_, _ = fmt.Fprintln(fs.Output(), `"drained":[{"loop","unit","owed_at_start","read","read_failed","refused","owed_deleted","owed_no_row","set_apart_count",`)
		_, _ = fmt.Fprintln(fs.Output(), `"set_apart":[{"id","answer","project"}],"mark","drain_start_seconds","after_minute","rate_per_second","bound_seconds",`)
		_, _ = fmt.Fprintln(fs.Output(), `"waited_seconds","left"}]}; -phase before -embed-pending then waits for the embedding queue to come down to its`)
		_, _ = fmt.Fprintln(fs.Output(), "target. -phase drain drains each loop the pre-window phase feeds, each by the server's own path within its bound,")
		_, _ = fmt.Fprintln(fs.Output(), "its document reads among it, and once they have ended each loop whose drain is last, which those drains feed and")
		_, _ = fmt.Fprintln(fs.Output(), "step 2's stop of the worker cannot hold (the check states settler, whose count there is its issues with a mark")
		_, _ = fmt.Fprintln(fs.Output(), "due now, since no pass takes a mark due later before it falls due), until its count reads 0 and 0 again a poll")
		_, _ = fmt.Fprintf(fs.Output(), "later, within its bound of its own start; the whole step within %s, and writes {\"phase\",\"multiple\",\"at\",\"drained\":[{\"loop\",\n", phaseDrainBound)
		_, _ = fmt.Fprintln(fs.Output(), `"how","bound_seconds","waited_seconds","owed_at_start","left","read","read_failed","unread","refused","owed_deleted",`)
		_, _ = fmt.Fprintln(fs.Output(), `"owed_no_row","set_apart_count","set_apart","mark","written_during"}]}; a loop that work outside the phase keeps writing`)
		_, _ = fmt.Fprintln(fs.Output(), "to drains the rows at or below the mark it read at the start.")
		_, _ = fmt.Fprintln(fs.Output(), "Both drains of the compaction sweep count and read only its live documents: an owed document deleted, or with")
		_, _ = fmt.Fprintln(fs.Output(), "no document row, queues nothing when read, so each drain counts those apart at its start (owed_deleted,")
		_, _ = fmt.Fprintln(fs.Output(), "owed_no_row) and leaves them to the server's hourly sweep. Each drain first asks the copy's Dispatch, with the")
		_, _ = fmt.Fprintln(fs.Output(), "-token-file token, whether it sees each project of those documents ("+phaseProjectProbe+"), and stops when")
		_, _ = fmt.Fprintln(fs.Output(), "it cannot tell; a read Dispatch answers 410, or 404 for a document of a project the token does not see, sets its")
		_, _ = fmt.Fprintf(fs.Output(), "document apart too (set_apart_count, and the first %d in set_apart), counted no more by the drain; refused names\n", refusedKept)
		_, _ = fmt.Fprintf(fs.Output(), "the first %d reads Dispatch refused otherwise, a 404 in a project the token sees among them. It exits non-zero\n", refusedKept)
		_, _ = fmt.Fprintln(fs.Output(), "naming each loop that still owed work at its bound, with the reads Dispatch refused and the documents left unread.")
		_, _ = fmt.Fprintln(fs.Output(), "Loops: "+backgroundLoopNames()+". Drained by -phase drain: "+strings.Join(phaseLoops(), ", ")+".")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}, credentialFile{"-token", "-token-file", tokenFile, &token}); err != nil {
		return err
	}
	switch {
	case pg == "":
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	case !backgroundPhase(*phase):
		return fmt.Errorf("-phase must be %s, %s, %s, %s or %s, not %q", backgroundPhaseBefore, backgroundPhaseDrain, backgroundPhaseHeld, backgroundPhaseStart, backgroundPhaseEnd, *phase)
	case math.IsNaN(*multiple) || math.IsInf(*multiple, 0) || *multiple < 1:
		return fmt.Errorf("-multiple must be a number of at least 1, not %g", *multiple)
	case (*beforePath != "" || *heldPath != "" || *phaseRecord != "") && *phase != backgroundPhaseStart:
		return fmt.Errorf("-before, -held and -phase-record belong to -phase %s, which raises each re-mark loop from them", backgroundPhaseStart)
	case (*beforePath == "") != (*heldPath == ""):
		return errors.New("-before and -held come together: the raise M × max(B, R) − R needs both counts")
	case (*beforePath == "") != (*phaseRecord == ""):
		return fmt.Errorf("-before and -held come with -phase-record: the start of a pre-window phase records its T and its pods' stops (%s), which a base made of the file carries", prewindowFile)
	case *phase == backgroundPhaseStart && *multiple != 1 && *beforePath == "":
		return errors.New("-multiple above 1 at -phase start needs -before and -held: each re-mark loop is raised by M × max(B, R) − R, from its count B before the pre-window phase and R after its step 2")
	case *copyPath != "" && *phase != backgroundPhaseBefore:
		return fmt.Errorf("-copy belongs to -phase %s, the pre-window phase's first step", backgroundPhaseBefore)
	case *phase == backgroundPhaseBefore && *multiple > 1 && *copyPath == "":
		return fmt.Errorf("-phase %s at -multiple %g needs -copy: the phase sends copy k of each write to replica k of its item, so its multiple must be one the copy holds", backgroundPhaseBefore, *multiple)
	case *embedPending != 0 && *phase != backgroundPhaseBefore:
		return fmt.Errorf("-embed-pending belongs to -phase %s, the pre-window phase's step 0", backgroundPhaseBefore)
	case *embedPending < 0 || (*embedPending > 0 && *embedPending <= *embedFloor):
		return fmt.Errorf("-embed-pending %d is not above -embed-floor %d: step 0 reads B with the queue between its floor and its target, and a draining queue passes a target at its floor between two reads", *embedPending, *embedFloor)
	case (*dispatchURL != "" || token != "") && *phase != backgroundPhaseDrain && *phase != backgroundPhaseBefore:
		return fmt.Errorf("-url and -token-file belong to -phase %s and -phase %s, which read each owed document through Dispatch", backgroundPhaseDrain, backgroundPhaseBefore)
	case (*dispatchURL == "") != (token == ""):
		return errors.New("-url and -token-file come together: each owed document is read through the copy's Dispatch with its agent token")
	case *phase == backgroundPhaseDrain && *dispatchURL == "":
		return errors.New("-phase drain needs -url and -token-file: the compaction sweep's documents are each read through the copy's Dispatch")
	case *apiPods != 0 && (*phase != backgroundPhaseBefore || *dispatchURL == ""):
		return fmt.Errorf("-api-pods belongs to -phase %s -url, whose setup wait records it beside each loop's rate", backgroundPhaseBefore)
	case *apiPods < 0:
		return fmt.Errorf("-api-pods must be at least 0, not %d", *apiPods)
	case *out == "":
		return errors.New("-out is required: where the file is written")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	if *copyPath != "" {
		rec, _, err := readCopyRecordPath(*copyPath)
		if err != nil {
			return err
		}
		if *multiple > float64(rec.Multiple) {
			return fmt.Errorf("-multiple %g is above the copy's multiple %d (%s): the phase sends copy k of each write to replica k of its item, and the copy holds no replica past %d, so the phase does not start", *multiple, rec.Multiple, *copyPath, rec.Multiple)
		}
	}
	var before, held *backgroundFile
	var prewindow *backgroundPrewindow
	if *beforePath != "" {
		var err error
		if before, err = readBackgroundCounts(*beforePath, "-before", backgroundPhaseBefore); err != nil {
			return err
		}
		if held, err = readBackgroundCounts(*heldPath, "-held", backgroundPhaseHeld); err != nil {
			return err
		}
		if prewindow, err = readPhaseRun(*phaseRecord, *multiple); err != nil {
			return err
		}
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", redactPG(pg), err)
	}
	defer func() { _ = conn.Close(context.Background()) }()
	var js nats.JetStreamContext
	if *natsURL != "" {
		nc, err := nats.Connect(*natsURL, nats.Name("loadgen-background"), nats.Timeout(5*time.Second))
		if err != nil {
			return fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
		}
		defer nc.Close()
		if js, err = nc.JetStream(); err != nil {
			return fmt.Errorf("jetstream: %w", err)
		}
	}
	var file backgroundFile
	var drainErr error
	wait := func(ctx context.Context, d time.Duration) bool {
		return sleepUntil(ctx, time.Now().Add(d))
	}
	switch *phase {
	case backgroundPhaseDrain:
		client := &http.Client{Timeout: time.Minute}
		file = backgroundFile{Phase: *phase, Multiple: *multiple, At: time.Now().UTC()}
		file.Drained, drainErr = drainPhaseLoops(ctx, conn, js, backgroundLoops, phaseDrainBound, phaseDrainPoll, httpDocumentReader(client, *dispatchURL, token), httpProjectsSeen(client, *dispatchURL, token), wait)
		if file.Drained == nil {
			return drainErr
		}
	default:
		var setup *backgroundSetup
		if *dispatchURL != "" {
			client := &http.Client{Timeout: time.Minute}
			setup = &backgroundSetup{APIPods: *apiPods}
			if setup.Drained, err = drainSetupDebts(ctx, conn, js, backgroundLoops, httpDocumentReader(client, *dispatchURL, token), httpProjectsSeen(client, *dispatchURL, token), phaseDrainPoll, time.Now, wait); err != nil {
				return err
			}
			for _, d := range setup.Drained {
				newLogger("background").Print(d.logLine(setup.APIPods))
			}
		}
		if *embedPending > 0 {
			if _, err := waitEmbeddingPending(ctx, conn, *embedPending, *embedFloor, *embedWait, wait); err != nil {
				return err
			}
		}
		if file, err = countBackground(ctx, conn, js, *phase, *multiple, before, held, time.Now, newLogger("background")); err != nil {
			return err
		}
		file.Setup, file.Prewindow = setup, prewindow
	}
	if dir := filepath.Dir(*out); dir != "" {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err
		}
	}
	if err := writeIndentedJSON(*out, file); err != nil {
		return err
	}
	lg := newLogger("background")
	for _, d := range file.Drained {
		lg.Print(d.logLine())
	}
	if drainErr != nil {
		return drainErr
	}
	for _, l := range file.Loops {
		if l.Unmeasured != "" {
			lg.Printf("%s: unmeasured: %s", l.Loop, l.Unmeasured)
			continue
		}
		lg.Printf("%s: %d %s owed (%s)", l.Loop, l.Owed, l.Unit, l.How)
	}
	lg.Printf("wrote %s: %d loops counted, %d drained and %d out of R20, at phase %s, multiple %g", *out, len(file.Loops), len(file.Drained), len(file.Out), *phase, *multiple)
	return nil
}

func backgroundPhase(phase string) bool {
	switch phase {
	case backgroundPhaseBefore, backgroundPhaseDrain, backgroundPhaseHeld, backgroundPhaseStart, backgroundPhaseEnd:
		return true
	}
	return false
}

// readBackgroundCounts reads the file flag names, which -phase phase wrote.
func readBackgroundCounts(path, flag, phase string) (*backgroundFile, error) {
	f, _, err := readStepFile[backgroundFile](path, flag+" counts", "a background file", false)
	if err != nil {
		return nil, err
	}
	if f.Phase != phase {
		return nil, fmt.Errorf("%s %s holds the counts of phase %q, not %s", flag, path, f.Phase, phase)
	}
	return &f, nil
}

// backgroundLoopNames is every counted loop's name, comma separated, for the command's help.
func backgroundLoopNames() string {
	names := make([]string, len(backgroundLoops))
	for i, l := range backgroundLoops {
		names[i] = l.name
	}
	return strings.Join(names, ", ")
}

// countBackground counts every loop of backgroundLoops on conn and js at phase and, at the start
// with the counts before and held, first raises each re-mark loop by multiple × max(B, R) − R,
// every loop in one transaction (backgroundHows). A loop whose tables, consumer or bucket the copy
// does not hold is counted 0, named so. With no js, each NATS loop is unmeasured. now stamps the
// file at the counts. The file holds the embedding queue's pending and embedded rows at the counts
// and, where the start raises, before the raise. A raise refused for too little done work first
// logs on lg its loop's summary of what the count counted, where the loop has one (summarize).
func countBackground(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, phase string, multiple float64, before, held *backgroundFile, now func() time.Time, lg *log.Logger) (backgroundFile, error) {
	missing := make([]string, len(backgroundLoops))
	for i, def := range backgroundLoops {
		for _, table := range def.tables {
			var found bool
			if err := conn.QueryRow(ctx, `select to_regclass('public.' || $1) is not null`, table).Scan(&found); err != nil {
				return backgroundFile{}, fmt.Errorf("%s: look for table %s: %w", def.name, table, err)
			}
			if !found {
				missing[i] = "the database holds no table " + table + ", so the build it runs has no such loop"
				break
			}
		}
	}
	var atRaise *backgroundEmbedding
	queue := embeddingQueueIndex()
	if missing[queue] == "" && phase == backgroundPhaseStart && before != nil {
		var err error
		if atRaise, err = countEmbedding(ctx, conn); err != nil {
			return backgroundFile{}, err
		}
	}
	hows, err := backgroundHows(ctx, conn, phase, multiple, before, held, missing)
	// backgroundHows has rolled the raises back, so the summary reads what the count counted.
	if short := (*raiseShortError)(nil); errors.As(err, &short) && short.def.summarize != nil {
		for _, line := range short.def.summarize(ctx, conn, js) {
			lg.Printf("%s: %s", short.def.name, line)
		}
	}
	if err != nil {
		return backgroundFile{}, err
	}
	file := backgroundFile{Phase: phase, Multiple: multiple, At: now().UTC(), Out: backgroundOutLoops, EmbeddingAtRaise: atRaise}
	if missing[queue] == "" {
		var err error
		if file.Embedding, err = countEmbedding(ctx, conn); err != nil {
			return backgroundFile{}, err
		}
	}
	for i, def := range backgroundLoops {
		loop := backgroundLoop{Loop: def.name, Unit: def.unit, Class: def.class.String(), How: hows[i]}
		switch {
		case missing[i] != "":
			loop.How = missing[i]
		case def.count != "":
			var unmeasured bool
			if def.unmeasuredWhen != "" {
				if err := conn.QueryRow(ctx, def.unmeasuredWhen).Scan(&unmeasured); err != nil {
					return backgroundFile{}, fmt.Errorf("%s: read whether its count measures it: %w", def.name, err)
				}
			}
			if unmeasured {
				loop.Unmeasured = def.unmeasuredWhy
				loop.How = "unmeasured: " + def.unmeasuredWhy
				break
			}
			var err error
			if loop.Owed, loop.Parts, err = countBackgroundParts(ctx, conn, def); err != nil {
				return backgroundFile{}, fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
			}
		case js == nil:
			loop.Unmeasured = "no -nats was given, so the copy's NATS, which holds its owed work, was not read"
			loop.How = "unmeasured: " + loop.Unmeasured
		default:
			n, where, err := countNATSLoop(ctx, js, def)
			switch {
			case err != nil && def.keys != nil && def.keys.owes != nil:
				loop.Unmeasured = "the copy's NATS gave no read of bucket " + def.keys.bucket + ", whose records hold its owed work: " + err.Error()
				loop.How = "unmeasured: " + loop.Unmeasured
			case err != nil:
				return backgroundFile{}, fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
			default:
				loop.Owed, loop.How = n, loop.How+"; "+where
			}
		}
		if def.uncounted != "" {
			loop.How += "; the count leaves out " + def.uncounted
		}
		file.Loops = append(file.Loops, loop)
	}
	return file, nil
}

func countBackgroundParts(ctx context.Context, conn *pgx.Conn, def backgroundLoopDef) (int64, []backgroundCount, error) {
	if len(def.parts) == 0 {
		var n int64
		err := conn.QueryRow(ctx, def.count).Scan(&n)
		return n, nil, err
	}
	parts := make([]backgroundCount, len(def.parts))
	dest := make([]any, len(def.parts))
	for i, part := range def.parts {
		parts[i] = backgroundCount{Name: part.name, Unit: part.unit}
		dest[i] = &parts[i].Owed
	}
	if err := conn.QueryRow(ctx, def.count).Scan(dest...); err != nil {
		return 0, nil, err
	}
	var total int64
	for _, part := range parts {
		total += part.Owed
	}
	return total, parts, nil
}

// owed is loop's count in f.
func (f *backgroundFile) owed(loop string) (int64, error) {
	for _, l := range f.Loops {
		if l.Loop == loop && l.Unmeasured != "" {
			return 0, fmt.Errorf("the %s file holds %s unmeasured, so the raise has no count of it: %s", f.Phase, loop, l.Unmeasured)
		}
		if l.Loop == loop {
			return l.Owed, nil
		}
	}
	return 0, fmt.Errorf("the %s file holds no count of %s", f.Phase, loop)
}

// countNATSLoop counts def's owed work on js: the messages each durable consumer of bus.Stream
// holds that its intake has not acknowledged, delivered or not, or the keys of def's bucket that
// its filters match, and that owe work now where def counts by value. where says where the count
// was read and the stream's limits, which would cut the count were it to reach one. A bucket
// counted by value that is missing is an error: its loop's owed work cannot be read.
func countNATSLoop(ctx context.Context, js nats.JetStreamContext, def backgroundLoopDef) (owed int64, where string, err error) {
	read, cancel := context.WithTimeout(ctx, backgroundNATSWait)
	defer cancel()
	if def.keys != nil {
		kv, err := js.KeyValue(def.keys.bucket)
		if errors.Is(err, nats.ErrBucketNotFound) && def.keys.owes == nil {
			return 0, "the copy's NATS holds no bucket " + def.keys.bucket, nil
		}
		if err != nil {
			return 0, "", fmt.Errorf("bucket %s: %w", def.keys.bucket, err)
		}
		now := time.Now()
		for _, filter := range def.keys.filters {
			n, err := countKeys(read, kv, filter, def.keys.owes, now)
			if err != nil {
				return 0, "", fmt.Errorf("keys %s of bucket %s: %w", filter, def.keys.bucket, err)
			}
			owed += n
		}
		limits, err := streamLimits(read, js, "KV_"+def.keys.bucket)
		if err != nil {
			return 0, "", err
		}
		what := "the keys " + strings.Join(def.keys.filters, " and ")
		if def.keys.what != "" {
			what = "the " + def.keys.what
		}
		return owed, fmt.Sprintf("%s of bucket %s; %s", what, def.keys.bucket, limits), nil
	}
	limits, err := streamLimits(read, js, bus.Stream)
	if errors.Is(err, nats.ErrStreamNotFound) {
		return 0, "the copy's NATS holds no stream " + bus.Stream + ", so no intake has bound a consumer", nil
	}
	if err != nil {
		return 0, "", err
	}
	var parts []string
	for _, durable := range def.consumers {
		info, err := js.ConsumerInfo(bus.Stream, durable, nats.Context(read))
		if errors.Is(err, nats.ErrConsumerNotFound) {
			parts = append(parts, fmt.Sprintf("the copy's NATS holds no consumer %s of %s, so no intake has bound it", durable, bus.Stream))
			continue
		}
		if err != nil {
			return 0, "", fmt.Errorf("consumer %s of %s: %w", durable, bus.Stream, err)
		}
		owed += int64(info.NumPending) + int64(info.NumAckPending)
		parts = append(parts, fmt.Sprintf("consumer %s: %d undelivered and %d unacknowledged", durable, info.NumPending, info.NumAckPending))
	}
	return owed, strings.Join(parts, "; ") + "; " + limits, nil
}

// countKeys counts the keys of kv that match filter and whose last value is no delete and, given
// owes, owes work at now.
func countKeys(ctx context.Context, kv nats.KeyValue, filter string, owes func(key string, value []byte, now time.Time) bool, now time.Time) (int64, error) {
	opts := []nats.WatchOpt{nats.IgnoreDeletes(), nats.Context(ctx)}
	if owes == nil {
		opts = append(opts, nats.MetaOnly())
	}
	w, err := kv.Watch(filter, opts...)
	if err != nil {
		return 0, err
	}
	defer func() { _ = w.Stop() }()
	var n int64
	for {
		select {
		case entry, ok := <-w.Updates():
			if !ok {
				return 0, errors.New("the watch ended before it listed every key")
			}
			if entry == nil {
				return n, nil
			}
			if owes == nil || owes(entry.Key(), entry.Value(), now) {
				n++
			}
		case <-ctx.Done():
			return 0, fmt.Errorf("the watch did not list every key in time: %w", ctx.Err())
		}
	}
}

// mergeStateReadDue is whether the merge-state record stored at key owes Dispatch's reader work at
// now, as its pass decides (mergestate.Reader.Pass): a record it can read, as mergestate decodes
// one, of a number a query can name, whose read is due (mergestate.Record.Due). A due pull request
// owes a read of GitHub's mergeable, and a due topic the discovery of its repositories, which owes
// each one's pull request a read.
func mergeStateReadDue(key string, value []byte, now time.Time) bool {
	if !mergestate.IsKey(key) {
		return false
	}
	var r mergestate.Record
	if json.Unmarshal(value, &r) != nil || mergestate.Key(r.PullRequest) != key {
		return false
	}
	return mergestate.CheckNumbers([]string{r.Number}) == nil && r.Due(now)
}

// streamLimits is stream's messages, bytes and oldest message's age, each beside the limit the
// stream holds it to (MaxMsgs, MaxBytes, MaxAge), or none.
func streamLimits(ctx context.Context, js nats.JetStreamContext, stream string) (string, error) {
	info, err := js.StreamInfo(stream, nats.Context(ctx))
	if err != nil {
		return "", fmt.Errorf("stream info %s: %w", stream, err)
	}
	limit := func(n int64) string {
		if n <= 0 {
			return "none"
		}
		return fmt.Sprint(n)
	}
	age, maxAge := "none", "none"
	if info.State.Msgs > 0 {
		age = time.Since(info.State.FirstTime).Round(time.Second).String()
	}
	if info.Config.MaxAge > 0 {
		maxAge = info.Config.MaxAge.String()
	}
	return fmt.Sprintf("stream %s holds %d messages (limit %s), %d bytes (limit %s), the oldest %s old (limit %s)",
		stream, info.State.Msgs, limit(info.Config.MaxMsgs), info.State.Bytes, limit(info.Config.MaxBytes), age, maxAge), nil
}

// readBackgroundFile reads one of the step's background files; found is false for a step without
// it, a run that counted no background work.
func readBackgroundFile(step, name string) (*backgroundFile, error) {
	f, found, err := readStepFile[backgroundFile](filepath.Join(step, name), "background work", "a background work file", true)
	if err != nil || !found {
		return nil, err
	}
	return &f, nil
}
