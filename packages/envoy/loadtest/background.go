package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/cancel"
	"github.com/sjawhar/envoy/internal/mergestate"
	"github.com/sjawhar/envoy/natsconn"
)

const (
	backgroundPhaseBefore = "before"
	backgroundPhaseHeld   = "held"
	backgroundPhaseStart  = "start"
	backgroundPhaseEnd    = "end"
)

const (
	backgroundBeforeFile = "background-before.json"
	backgroundStartFile  = "background-start.json"
	backgroundEndFile    = "background-end.json"
)

const backgroundNATSWait = 30 * time.Second

type backgroundFile struct {
	Phase            string               `json:"phase"`
	Multiple         float64              `json:"multiple"`
	At               time.Time            `json:"at"`
	Loops            []backgroundLoop     `json:"loops"`
	Out              []backgroundOut      `json:"out,omitempty"`
	Embedding        *backgroundEmbedding `json:"embedding,omitempty"`
	EmbeddingAtRaise *backgroundEmbedding `json:"embedding_at_raise,omitempty"`
	SearchUpkeep     *backgroundUpkeep    `json:"search_upkeep,omitempty"`
	Prewindow        *backgroundPrewindow `json:"prewindow,omitempty"`
	Setup            *backgroundSetup     `json:"setup,omitempty"`
	Drained          []backgroundDrained  `json:"drained,omitempty"`
	TextTrees        *textTreeFillState   `json:"text_trees,omitempty"`
}

type textTreeFillState struct {
	Version    int    `json:"version,omitempty"`
	Done       bool   `json:"done"`
	Rows       *int64 `json:"rows,omitempty"`
	Unmeasured string `json:"unmeasured,omitempty"`
}

const textTreeFillQuery = `select b.version, coalesce(r.done, false)
	  from public.text_tree_builds b left join public.text_tree_rebuild r on r.version = b.version
	 where b.version is not null order by b.last_started desc limit 1`

func readTextTreeFill(ctx context.Context, conn *pgx.Conn, countRows bool) (*textTreeFillState, error) {
	var present bool
	if err := conn.QueryRow(ctx, `select to_regclass('public.text_tree_builds') is not null and to_regclass('public.text_tree_rebuild') is not null`).Scan(&present); err != nil {
		return nil, fmt.Errorf("display tree fill: look for text_tree_builds and text_tree_rebuild: %w", err)
	}
	if !present {
		return &textTreeFillState{Unmeasured: "the database holds no text_tree_builds or text_tree_rebuild, so the build it runs has no display tree fill"}, nil
	}
	s := &textTreeFillState{}
	err := conn.QueryRow(ctx, textTreeFillQuery).Scan(&s.Version, &s.Done)
	if errors.Is(err, pgx.ErrNoRows) {
		return &textTreeFillState{Unmeasured: "text_tree_builds holds no build of a known display tree version: no server that records one has started"}, nil
	}
	if err != nil {
		return nil, fmt.Errorf("display tree fill: read the version of the build that started last and its cursor: %w", err)
	}
	if countRows {
		var rows int64
		if err := conn.QueryRow(ctx, `select count(*) from public.text_trees where version = $1`, s.Version).Scan(&rows); err != nil {
			return nil, fmt.Errorf("display tree fill: count text_trees of version %d: %w", s.Version, err)
		}
		s.Rows = &rows
	}
	return s, nil
}

func runTreeFill(args []string) error {
	fs := newCommandFlagSet("tree-fill", "", "")
	var pg, pgFile string
	var pgGiven argvFlag
	pgGiven.register(fs, "pg", &pg, pgValueRefusal, "direct Postgres URL of the copy's dispatch database, with no password in it (required, or -pg-file)")
	fs.StringVar(&pgFile, "pg-file", "", "file holding the -pg value, so no password reaches the command line")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen tree-fill (-pg <postgres url> | -pg-file <path>)")
		_, _ = fmt.Fprintln(fs.Output(), `Prints {"version","done","unmeasured"} on stdout: the display tree version of the build that started last`)
		_, _ = fmt.Fprintln(fs.Output(), "(text_tree_builds) and whether the display tree fill at that version is done (text_tree_rebuild), or why")
		_, _ = fmt.Fprintln(fs.Output(), "neither reads. cluster.sh's wait before a window (--tree-fill-wait) polls it.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if err := readCredentials(credentialFile{"-pg", "-pg-file", pgFile, &pg}); err != nil {
		return err
	}
	if pg == "" {
		return errors.New("-pg or -pg-file is required: the copy's dispatch database")
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	ctx := context.Background()
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return fmt.Errorf("connect to -pg: %w", err)
	}
	defer conn.Close(context.Background())
	state, err := readTextTreeFill(ctx, conn, false)
	if err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(state)
}

type backgroundLoop struct {
	Loop       string            `json:"loop"`
	Owed       int64             `json:"owed"`
	Taken      *int64            `json:"taken,omitempty"`
	Unit       string            `json:"unit"`
	Class      string            `json:"class,omitempty"`
	How        string            `json:"how"`
	Unmeasured string            `json:"unmeasured,omitempty"`
	Inactive   string            `json:"inactive,omitempty"`
	Parts      []backgroundCount `json:"parts,omitempty"`
}

type backgroundCount struct {
	Name string `json:"name"`
	Owed int64  `json:"owed"`
	Unit string `json:"unit"`
}

type backgroundCountDef struct {
	name, unit string
	raise      func(ctx context.Context, tx pgx.Tx, extra int64) (raised int64, how string, err error)
}

type backgroundOut struct {
	Loop   string `json:"loop"`
	Reason string `json:"reason"`
}

type backgroundClass int

const (
	classReMark backgroundClass = iota + 1
	classPhase
	classUngated
	classRecorded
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
	case classRecorded:
		return "covered, recorded with no limit"
	case classOut:
		return "out of R20"
	}
	return ""
}

func (c backgroundClass) covered() bool {
	return c == classReMark || c == classPhase || c == classUngated || c == classRecorded
}

func (c backgroundClass) drained() bool { return c == classPhase || c == classUngated }

type backgroundLoopDef struct {
	name, unit     string
	tables         []string
	count          string
	countInState   string
	parts          []backgroundCountDef
	consumers      []backgroundConsumer
	keys           *backgroundKeys
	lane           *backgroundLane
	class          backgroundClass
	why            string
	raise          func(ctx context.Context, tx pgx.Tx, extra int64) (raised int64, how string, err error)
	summarize      func(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext) []string
	drain          *phaseDrain
	lowerOnly      string
	uncounted      string
	unmeasuredWhen string
	unmeasuredWhy  string
	held           func(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, cancels []cancel.Entry) (heldCount, error)
	segments       func(ctx context.Context, conn *pgx.Conn) (segmentCount, error)
}

type backgroundConsumer struct {
	stream, durable string
}

type backgroundLane struct {
	serving bool
	why     string
}

func (def backgroundLoopDef) inactive(serving bool) string {
	if def.lane == nil || def.lane.serving == serving {
		return ""
	}
	return def.lane.why
}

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
	mergeGroupCancels := fs.String("merge-group-cancels", "", "the copy's DISPATCH_MERGE_GROUP_CANCELS, read as Dispatch reads it (cancel.ParseEntries): "+
		"the merge-group cancel's count adds each event the delivery intake would open from a merge_group delivery its consumer holds (delivery.MergeGroupCancelEvents)")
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
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen background -phase before|drain|held|start|end [-multiple <m>] [-copy <copy.json>] [-embed-pending <n>] [-url <dispatch> -token-file <path> [-api-pods <n>]] [-before <file> -held <file> -phase-record <phase.json>] (-pg <postgres url> | -pg-file <path>) [-nats <url>] [-merge-group-cancels <entries>] -out <file>")
		_, _ = fmt.Fprintln(fs.Output(), "Counts the owed work of each background loop R20 covers, from the copy's database and NATS, and writes")
		_, _ = fmt.Fprintln(fs.Output(), `{"phase","multiple","at","loops":[{"loop","owed","unit","how","unmeasured","inactive","parts":[{"name","owed","unit"}]}],`)
		_, _ = fmt.Fprintln(fs.Output(), `"out":[{"loop","reason"}],"embedding":{"pending","embedded"},"embedding_at_raise","prewindow":{"duration","last_write","cutoff","stop_clocks",`)
		_, _ = fmt.Fprintln(fs.Output(), `"pods":[{"pod","uid","deployment","last_present_at","gone_at","stop_after_last_write":{"low_seconds","high_seconds"}}]}}. A multi-input loop records each part separately.`)
		_, _ = fmt.Fprintln(fs.Output(), "Its owed count is their sum, in input debts, not distinct recomputations; with -phase start a re-mark loop counted by")
		_, _ = fmt.Fprintln(fs.Output(), "parts is raised part by part, each by its own M × max(B, R) − R. A loop that runs in one CI lane mode alone")
		_, _ = fmt.Fprintln(fs.Output(), "(ci_lane_serving) is, in the other, written inactive with why, owing 0, with no class, and neither drained nor judged.")
		_, _ = fmt.Fprintln(fs.Output(), "A stream or durable consumer the server binds for a loop it runs that the copy's NATS lacks leaves the loop unmeasured,")
		_, _ = fmt.Fprintln(fs.Output(), "naming it, and stops the drains of steps 0 and 1 naming it. So does a NATS that gives no read of the loop's work")
		_, _ = fmt.Fprintf(fs.Output(), "within %s, naming the error; the other loops are counted. With -phase start,\n", backgroundNATSWait)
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
		_, _ = fmt.Fprintln(fs.Output(), `"how","bound_seconds","waited_seconds","owed_at_start","left","final_unconfirmed","read","read_failed","unread","refused","owed_deleted",`)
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
		_, _ = fmt.Fprintln(fs.Output(), "If the whole step's bound leaves no final read, final_unconfirmed is true: left is only the last observed count,")
		_, _ = fmt.Fprintln(fs.Output(), "read waited_seconds after that drain started, not a confirmed count at its bound; the phase stops without reading past its total.")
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
	for _, rule := range []struct {
		invalid bool
		phases  []string
		message string
		values  []any
	}{
		{pg == "", nil, "-pg or -pg-file is required: the copy's dispatch database", nil},
		{!backgroundPhase(*phase), nil, "-phase must be %s, %s, %s, %s or %s, not %q",
			[]any{backgroundPhaseBefore, backgroundPhaseDrain, backgroundPhaseHeld, backgroundPhaseStart, backgroundPhaseEnd, *phase}},
		{math.IsNaN(*multiple) || math.IsInf(*multiple, 0) || *multiple < 1, nil, "-multiple must be a number of at least 1, not %g", []any{*multiple}},
		{*beforePath != "" || *heldPath != "" || *phaseRecord != "", []string{backgroundPhaseStart},
			"-before, -held and -phase-record belong to -phase %s, which raises each re-mark loop from them", []any{backgroundPhaseStart}},
		{(*beforePath == "") != (*heldPath == ""), nil, "-before and -held come together: the raise M × max(B, R) − R needs both counts", nil},
		{(*beforePath == "") != (*phaseRecord == ""), nil,
			"-before and -held come with -phase-record: the start of a pre-window phase records its T and its pods' stops (%s), which a base made of the file carries", []any{prewindowFile}},
		{*phase == backgroundPhaseStart && *multiple != 1 && *beforePath == "", nil,
			"-multiple above 1 at -phase start needs -before and -held: each re-mark loop is raised by M × max(B, R) − R, from its count B before the pre-window phase and R after its step 2", nil},
		{*copyPath != "", []string{backgroundPhaseBefore}, "-copy belongs to -phase %s, the pre-window phase's first step", []any{backgroundPhaseBefore}},
		{*phase == backgroundPhaseBefore && *multiple > 1 && *copyPath == "", nil,
			"-phase %s at -multiple %g needs -copy: the phase sends copy k of each write to replica k of its item, so its multiple must be one the copy holds", []any{backgroundPhaseBefore, *multiple}},
		{*embedPending != 0, []string{backgroundPhaseBefore}, "-embed-pending belongs to -phase %s, the pre-window phase's step 0", []any{backgroundPhaseBefore}},
		{*embedPending < 0 || (*embedPending > 0 && *embedPending <= *embedFloor), nil,
			"-embed-pending %d is not above -embed-floor %d: step 0 reads B with the queue between its floor and its target, and a draining queue passes a target at its floor between two reads", []any{*embedPending, *embedFloor}},
		{*dispatchURL != "" || token != "", []string{backgroundPhaseDrain, backgroundPhaseBefore},
			"-url and -token-file belong to -phase %s and -phase %s, which read each owed document through Dispatch", []any{backgroundPhaseDrain, backgroundPhaseBefore}},
		{(*dispatchURL == "") != (token == ""), nil, "-url and -token-file come together: each owed document is read through the copy's Dispatch with its agent token", nil},
		{*phase == backgroundPhaseDrain && *dispatchURL == "", nil, "-phase drain needs -url and -token-file: the compaction sweep's documents are each read through the copy's Dispatch", nil},
		{*apiPods != 0 && *dispatchURL == "", nil, "-api-pods belongs to -phase %s -url, whose setup wait records it beside each loop's rate", []any{backgroundPhaseBefore}},
		{*apiPods != 0, []string{backgroundPhaseBefore}, "-api-pods belongs to -phase %s -url, whose setup wait records it beside each loop's rate", []any{backgroundPhaseBefore}},
		{*apiPods < 0, nil, "-api-pods must be at least 0, not %d", []any{*apiPods}},
		{*out == "", nil, "-out is required: where the file is written", nil},
	} {
		if rule.invalid && (len(rule.phases) == 0 || !slices.Contains(rule.phases, *phase)) {
			return fmt.Errorf(rule.message, rule.values...)
		}
	}
	if _, ok := parsePG(pg); !ok {
		return fmt.Errorf("-pg %s is not a Postgres URL", redactPG(pg))
	}
	cancels, err := parseMergeGroupCancels(*mergeGroupCancels)
	if err != nil {
		return err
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
		nc, stream, err := openBackgroundNATS(*natsURL)
		if err != nil {
			return err
		}
		defer nc.Close()
		js = stream
	}
	var file backgroundFile
	var drainErr error
	switch *phase {
	case backgroundPhaseDrain:
		file, drainErr = runBackgroundDrain(ctx, conn, js, *multiple, *dispatchURL, token)
		if file.Drained == nil {
			return drainErr
		}
	default:
		setup, err := runBackgroundSetup(ctx, conn, js, *dispatchURL, token, *apiPods, *embedPending, *embedFloor, *embedWait)
		if err != nil {
			return err
		}
		if file, err = countBackground(ctx, conn, js, cancels, *phase, *multiple, before, held, time.Now, newLogger("background")); err != nil {
			return err
		}
		if err := validateBackgroundEmbeddingBaseline(file, *embedPending, *embedFloor); err != nil {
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
		switch {
		case l.Unmeasured != "":
			lg.Printf("%s: unmeasured: %s", l.Loop, l.Unmeasured)
			continue
		case l.Inactive != "":
			lg.Printf("%s: inactive: %s", l.Loop, l.Inactive)
			continue
		}
		lg.Printf("%s: %d %s owed (%s)", l.Loop, l.Owed, l.Unit, l.How)
	}
	lg.Printf("wrote %s: %d loops counted, %d drained and %d out of R20, at phase %s, multiple %g", *out, len(file.Loops), len(file.Drained), len(file.Out), *phase, *multiple)
	return nil
}

func openBackgroundNATS(url string) (*nats.Conn, nats.JetStreamContext, error) {
	nc, err := nats.Connect(url, nats.Name("loadgen-background"), nats.Timeout(5*time.Second), nats.RetryOnFailedConnect(true))
	if err != nil {
		return nil, nil, fmt.Errorf("nats connect: %w", natsconn.ConnectionError(err))
	}
	js, err := nc.JetStream(nats.MaxWait(backgroundNATSWait))
	if err != nil {
		nc.Close()
		return nil, nil, fmt.Errorf("jetstream: %w", err)
	}
	return nc, js, nil
}

func backgroundPhase(phase string) bool {
	switch phase {
	case backgroundPhaseBefore, backgroundPhaseDrain, backgroundPhaseHeld, backgroundPhaseStart, backgroundPhaseEnd:
		return true
	}
	return false
}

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

func backgroundLoopNames() string {
	names := make([]string, len(backgroundLoops))
	for i, l := range backgroundLoops {
		names[i] = l.name
	}
	return strings.Join(names, ", ")
}

func countBackground(ctx context.Context, conn *pgx.Conn, js nats.JetStreamContext, cancels []cancel.Entry, phase string, multiple float64, before, held *backgroundFile, now func() time.Time, lg *log.Logger) (backgroundFile, error) {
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
	if short := (*raiseShortError)(nil); errors.As(err, &short) && short.def.summarize != nil {
		for _, line := range short.def.summarize(ctx, conn, js) {
			lg.Printf("%s: %s", short.def.name, line)
		}
	}
	if err != nil {
		return backgroundFile{}, err
	}
	serving, err := ciLaneServes(ctx, conn)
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
	if phase == backgroundPhaseStart || phase == backgroundPhaseEnd {
		if file.TextTrees, err = readTextTreeFill(ctx, conn, true); err != nil {
			return backgroundFile{}, err
		}
	}
	if file.SearchUpkeep, err = readSearchUpkeep(ctx, conn); err != nil {
		return backgroundFile{}, err
	}
	for i, def := range backgroundLoops {
		loop := backgroundLoop{Loop: def.name, Unit: def.unit, Class: def.class.String(), How: hows[i]}
		switch {
		case missing[i] != "":
			loop.How = missing[i]
		case def.inactive(serving) != "":
			loop.Class, loop.Inactive = "", def.inactive(serving)
			loop.How = "inactive: " + loop.Inactive
		case def.held != nil:
			intake, err := def.held(ctx, conn, js, cancels)
			if err != nil {
				return backgroundFile{}, fmt.Errorf("%s: count its owed %s: %w", def.name, def.unit, err)
			}
			if intake.unmeasured != "" {
				loop.Unmeasured, loop.How = intake.unmeasured, "unmeasured: "+intake.unmeasured
				break
			}
			loop.Owed, loop.How = intake.owed, loop.How+"; "+intake.where
		case def.segments != nil:
			read, err := def.segments(ctx, conn)
			if err != nil {
				return backgroundFile{}, fmt.Errorf("%s: count its %s: %w", def.name, def.unit, err)
			}
			if read.unmeasured != "" {
				loop.Unmeasured, loop.How = read.unmeasured, "unmeasured: "+read.unmeasured
				break
			}
			for _, part := range read.parts {
				loop.Owed += part.Owed
			}
			loop.Parts, loop.How = read.parts, loop.How+read.unread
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
			n, err := countNATSLoop(ctx, js, def)
			var absent consumerMissing
			switch {
			case errors.As(err, &absent):
				loop.Unmeasured = string(absent)
				loop.How = "unmeasured: " + loop.Unmeasured
			case err != nil:
				loop.Unmeasured = unreadNATS(err)
				loop.How = "unmeasured: " + loop.Unmeasured
			default:
				loop.Owed, loop.Taken, loop.How = n.owed, n.taken, loop.How+"; "+n.where
			}
		}
		if def.uncounted != "" && loop.Inactive == "" {
			loop.How += "; the count leaves out " + def.uncounted
		}
		file.Loops = append(file.Loops, loop)
	}
	return file, nil
}

func countBackgroundParts(ctx context.Context, conn loopQuerier, def backgroundLoopDef) (int64, []backgroundCount, error) {
	count := def.count
	if def.countInState != "" {
		var err error
		if count, err = byEventDelivery(ctx, conn, def.count, def.countInState); err != nil {
			return 0, nil, err
		}
	}
	if len(def.parts) == 0 {
		var n int64
		err := conn.QueryRow(ctx, count).Scan(&n)
		return n, nil, err
	}
	parts := make([]backgroundCount, len(def.parts))
	dest := make([]any, len(def.parts))
	for i, part := range def.parts {
		parts[i] = backgroundCount{Name: part.name, Unit: part.unit}
		dest[i] = &parts[i].Owed
	}
	if err := conn.QueryRow(ctx, count).Scan(dest...); err != nil {
		return 0, nil, err
	}
	var total int64
	for _, part := range parts {
		total += part.Owed
	}
	return total, parts, nil
}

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

func (f *backgroundFile) partOwed(loop, part string) (int64, error) {
	for _, l := range f.Loops {
		if l.Loop != loop {
			continue
		}
		if l.Unmeasured != "" {
			return 0, fmt.Errorf("the %s file holds %s unmeasured, so the raise has no count of its %s: %s", f.Phase, loop, part, l.Unmeasured)
		}
		for _, p := range l.Parts {
			if p.Name == part {
				return p.Owed, nil
			}
		}
	}
	return 0, fmt.Errorf("the %s file holds no count of %s's %s", f.Phase, loop, part)
}

func unreadNATS(err error) string {
	return "the copy's NATS, which holds its owed work, gave no read of it: " + err.Error()
}

type consumerMissing string

func (e consumerMissing) Error() string { return string(e) }

type natsLoopCount struct {
	owed  int64
	taken *int64
	where string
}

func countNATSLoop(ctx context.Context, js nats.JetStreamContext, def backgroundLoopDef) (natsLoopCount, error) {
	var owed int64
	read, cancel := context.WithTimeout(ctx, backgroundNATSWait)
	defer cancel()
	if def.keys != nil {
		kv, err := js.KeyValue(def.keys.bucket)
		if errors.Is(err, nats.ErrBucketNotFound) && def.keys.owes == nil {
			return natsLoopCount{where: "the copy's NATS holds no bucket " + def.keys.bucket}, nil
		}
		if err != nil {
			return natsLoopCount{}, fmt.Errorf("bucket %s: %w", def.keys.bucket, err)
		}
		now := time.Now()
		for _, filter := range def.keys.filters {
			n, err := countKeys(read, kv, filter, def.keys.owes, now)
			if err != nil {
				return natsLoopCount{}, fmt.Errorf("keys %s of bucket %s: %w", filter, def.keys.bucket, err)
			}
			owed += n
		}
		limits, err := streamLimits(read, js, "KV_"+def.keys.bucket)
		if err != nil {
			return natsLoopCount{}, err
		}
		what := "the keys " + strings.Join(def.keys.filters, " and ")
		if def.keys.what != "" {
			what = "the " + def.keys.what
		}
		return natsLoopCount{owed: owed, where: fmt.Sprintf("%s of bucket %s; %s", what, def.keys.bucket, limits)}, nil
	}
	var taken int64
	var parts, limits []string
	streams := map[string]bool{}
	for _, c := range def.consumers {
		if !streams[c.stream] {
			limit, err := streamLimits(read, js, c.stream)
			switch {
			case errors.Is(err, nats.ErrStreamNotFound):
				return natsLoopCount{}, consumerMissing(fmt.Sprintf("the copy's NATS holds no stream %s, whose consumer %s the server binds where the loop runs, so what it owes cannot be counted", c.stream, c.durable))
			case err != nil:
				return natsLoopCount{}, err
			}
			limits, streams[c.stream] = append(limits, limit), true
		}
		info, err := js.ConsumerInfo(c.stream, c.durable, nats.Context(read))
		switch {
		case errors.Is(err, nats.ErrConsumerNotFound):
			return natsLoopCount{}, consumerMissing(fmt.Sprintf("the copy's NATS holds no consumer %s of %s, which the server binds where the loop runs, so what it owes cannot be counted", c.durable, c.stream))
		case err != nil:
			return natsLoopCount{}, fmt.Errorf("consumer %s of %s: %w", c.durable, c.stream, err)
		}
		owed += int64(info.NumPending) + int64(info.NumAckPending)
		taken += int64(info.Delivered.Consumer) - int64(info.NumAckPending)
		parts = append(parts, fmt.Sprintf("consumer %s of %s: %d undelivered and %d unacknowledged", c.durable, c.stream, info.NumPending, info.NumAckPending))
	}
	return natsLoopCount{owed: owed, taken: &taken, where: strings.Join(append(parts, limits...), "; ")}, nil
}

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

func mergeStateReadDue(key string, value []byte, now time.Time) bool {
	if !mergestate.IsKey(key) {
		return false
	}
	var r mergestate.Record
	if json.Unmarshal(value, &r) != nil || mergestate.Key(r.PullRequest) != key {
		return false
	}
	return mergestate.CheckPulls([]mergestate.PullRequest{r.PullRequest}) == nil && r.Due(now)
}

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

func readBackgroundFile(step, name string) (*backgroundFile, error) {
	f, found, err := readStepFile[backgroundFile](filepath.Join(step, name), "background work", "a background work file", true)
	if err != nil || !found {
		return nil, err
	}
	return &f, nil
}
