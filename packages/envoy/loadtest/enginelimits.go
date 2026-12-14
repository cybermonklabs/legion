package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
)

// loadgen engine-limits (README.md, "The Markdown engine's costs and limits") sends one request at
// a time, so Dispatch's CPU ticks across a request belong to that request.

// elDocumentLimit is the most bytes of Markdown one document holds.
const elDocumentLimit = pmdoc.MaxDocumentBytes

// elQuietSpan, elQuietTicks and elQuietMax are when Dispatch counts as quiet again after a
// request: no more than elQuietTicks of CPU over elQuietSpan, waited for at most elQuietMax. A
// write leaves work behind its answer (the block index, settlement, the outbox), which the
// request's CPU to quiet counts.
const (
	elQuietSpan  = time.Second
	elQuietTicks = 1
	elQuietMax   = 90 * time.Second
	elPoll       = 100 * time.Millisecond
)

// elSettleMax bounds a room's waits; elSettlePoll is how often the settlement probe reads the
// stored versions, short beside the service's settle delay so the probe adds little to the time
// it reads, and elRoomPoll how often a room wait reads the browser's copy.
const (
	elSettleMax  = 2 * time.Minute
	elSettlePoll = 5 * time.Millisecond
	elRoomPoll   = 50 * time.Millisecond
)

// elControl is the small document written before the inputs past the limits and after each:
// the engine answers correctly after an input when it reads this back as it did before them.
const elControl = "Control: **strong** and *emphasis*.\n"

// elInput is a document of one shape repeated to the document limit: head, unit as many times as
// fit, then tail.
type elInput struct {
	Name, Head, Unit, Tail string
}

// elOverLimitInputs are the inputs sent past the engine's limits. The first five are the inline
// shapes of the engine's cost rows (mdengine's testdata/answers.json costReads), whose read cost
// grew faster than their size; the rest make many small elements, a heap's worth of tree.
var elOverLimitInputs = []elInput{
	{"resource titles", "", "[a](x (", " [@Alice](dispatch://agent/x) now."},
	{"emphasis delimiters", "", ")_", ""},
	{"parentheses and underscores after a reference", "dispatch://CORE-1", ")_", ""},
	{"parentheses and asterisks after a dashboard URL", "https://dispatch.example/issues/CORE-1", ")*", ""},
	{"square brackets after a dashboard URL", "https://dispatch.example/issues/CORE-1", "]", ""},
	{"emphasis runs", "", "*a* ", ""},
	{"links", "", "[a](b) ", ""},
	{"list items", "", "- a\n", ""},
	{"table rows", "| a | b |\n| - | - |\n", "| a | b |\n", ""},
}

// text is the input filled to limit bytes.
func (in elInput) text(limit int) string {
	n := max(0, (limit-len(in.Head)-len(in.Tail))/len(in.Unit))
	return in.Head + strings.Repeat(in.Unit, n) + in.Tail
}

// elRecord is one request: its kind, the document it was on, its answer, the client's time from
// its start to the end of its answer, Dispatch's CPU over that time, and Dispatch's CPU from its
// start until Dispatch was quiet again (null where /proc gave no reading). A write records the
// Markdown bytes it sent, for an upload, and those of the version it stored, where it names one.
// A settlement and an agent message record when they were sent, by the wall clock, which a
// server's log lines are matched to, and a settlement the number of the version that holds it.
type elRecord struct {
	Op           string     `json:"op"`
	Doc          string     `json:"doc"`
	Bytes        int        `json:"bytes"`
	Sample       int        `json:"sample"`
	Status       int        `json:"status"`
	Code         string     `json:"code,omitempty"`
	ElapsedMs    float64    `json:"elapsed_ms"`
	CPUMs        *float64   `json:"cpu_ms"`
	CPUToQuietMs *float64   `json:"cpu_to_quiet_ms"`
	Note         string     `json:"note,omitempty"`
	SentBytes    *int       `json:"sent_bytes,omitempty"`
	StoredBytes  *int       `json:"stored_bytes,omitempty"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	Version      *int       `json:"version,omitempty"`
}

// elSummary is one op on one document over its samples: the failed requests, the writes that
// stored a version of another size than the document's, and over the requests that did not fail,
// nearest-rank percentiles of the elapsed time and the mean and largest CPU per request.
type elSummary struct {
	Op               string         `json:"op"`
	Doc              string         `json:"doc"`
	Bytes            int            `json:"bytes"`
	N                int            `json:"n"`
	Failures         int            `json:"failures"`
	OffSize          int            `json:"off_size"`
	Statuses         map[string]int `json:"statuses"`
	ElapsedP50       float64        `json:"elapsed_ms_p50"`
	ElapsedP90       float64        `json:"elapsed_ms_p90"`
	ElapsedP95       float64        `json:"elapsed_ms_p95"`
	ElapsedP99       float64        `json:"elapsed_ms_p99"`
	ElapsedMax       float64        `json:"elapsed_ms_max"`
	CPUMean          *float64       `json:"cpu_ms_mean"`
	CPUMax           *float64       `json:"cpu_ms_max"`
	CPUToQuietMean   *float64       `json:"cpu_to_quiet_ms_mean"`
	CPUToQuietMax    *float64       `json:"cpu_to_quiet_ms_max"`
	SamplesWithNoCPU int            `json:"samples_with_no_cpu,omitempty"`
}

// elFile is engine-limits.json.
type elFile struct {
	Started      time.Time             `json:"started"`
	Ended        time.Time             `json:"ended"`
	Build        json.RawMessage       `json:"build"`
	Samples      int                   `json:"samples"`
	Documents    []elDocument          `json:"documents"`
	Records      []elRecord            `json:"records"`
	Summaries    []elSummary           `json:"summaries"`
	EngineTraces []elEngineTrace       `json:"engine_traces,omitempty"`
	EngineCalls  []elEngineCallSummary `json:"engine_calls,omitempty"`
	// ControlBefore is elControl as Dispatch read it back before the inputs past the limits.
	ControlBefore string        `json:"control_before,omitempty"`
	OverLimit     []elOverLimit `json:"over_limit"`
	Routes        []elRouteCost `json:"routes,omitempty"`
	// RouteTexts are the texts the route drive sends cut to a JSON body's limit, with their own
	// bytes, which are not their route document's.
	RouteTexts []elRouteText `json:"route_texts,omitempty"`
	Unfinished string        `json:"unfinished,omitempty"`
}

// elDocument is a document the drive generated: its name, its bytes and their sha256.
type elDocument struct {
	Name   string `json:"name"`
	Bytes  int    `json:"bytes"`
	SHA256 string `json:"sha256"`
	Issue  string `json:"issue"`
	ID     string `json:"artifact_id"`
}

// elOverLimit is one input past a limit: the write's answer, then whether the server answered
// the next request (its health read) and whether the next engine call answered correctly (a
// small write, and its text read back as before the inputs).
type elOverLimit struct {
	Input        string    `json:"input"`
	Bytes        int       `json:"bytes"`
	Write        elRecord  `json:"write"`
	Health       elRecord  `json:"health"`
	Control      elRecord  `json:"control"`
	ControlRead  elRecord  `json:"control_read"`
	ReadBack     bool      `json:"read_back_as_before"`
	DispatchLive bool      `json:"dispatch_live"`
	At           time.Time `json:"at"`
}

type elRun struct {
	base, token string
	client      *http.Client
	pg          *pgx.Conn
	pid         int
	ws          string
	lg          *log.Logger
	file        elFile
	project     string
	marker      int
	out, pprof  string
	// traceSeconds is each traced round's trace, and tracing whether one runs now: measure then
	// waits for no quiet, which the tracer's own work can keep Dispatch from reaching.
	traceSeconds int
	tracing      bool
	// nats, listener and listenerToken are the stack's NATS and listener, which the agent-message
	// drive makes its agent on; messageSamples and messageControlSamples are its messages to the
	// live and to the unheld session, and messageWait bounds each message's arrivals (0:
	// elMessageWait).
	nats, listener, listenerToken         string
	messageSamples, messageControlSamples int
	messageWait                           time.Duration
}

// elAnswer is one request's answer, with the entity tag it carried, and, where the request records
// them, when it was sent and the version it stored.
type elAnswer struct {
	status                 int
	code                   string
	etag                   string
	body                   []byte
	elapsed                time.Duration
	err                    error
	sentBytes, storedBytes *int
	started                time.Time
	version                *int
}

func runEngineLimits(args []string) error {
	fs := flag.NewFlagSet("engine-limits", flag.ExitOnError)
	stackPath := fs.String("stack", "", "stack.json (default $LOADTEST_ROOT/stack.json)")
	out := fs.String("out", "", "the directory it writes engine-limits.json and ENGINE-LIMITS.md into (required; created, and refused when it holds either)")
	sizes := fs.String("sizes", strconv.Itoa(elDocumentLimit), "the documents' sizes in bytes, comma-separated, each at most the document limit")
	samples := fs.Int("samples", 20, "the requests of each kind on each document")
	overLimit := fs.Bool("over-limit", true, "send each input of elOverLimitInputs, each followed by a health read and a small write")
	writes := fs.Bool("writes", true, "time the document requests on a generated document of each of -sizes")
	routeSamples := fs.Int("route-samples", 0, "the requests of each busiest-hour read, the Markdown round trip and a new comment in one batch on each of -route-sizes (0: none)")
	routeWriteSamples := fs.Int("route-write-samples", 10, "the requests of each other busiest-hour write in one batch on each of -route-sizes")
	routeRepeats := fs.Int("route-repeats", 3, "the batches of each route; a route's CPU per request is the least batch's, beside the median and each batch's")
	routeSizes := fs.String("route-sizes", "25600,"+strconv.Itoa(elDocumentLimit), "the specs' sizes in bytes of the issues the routes read, comma-separated")
	project := fs.String("project", "ELM", "the project key the drive creates and writes in")
	traceSeconds := fs.Int("trace-seconds", 60, "the execution trace of Dispatch each document's traced round runs under, in seconds (0: no traced round)")
	messageSamples := fs.Int("message-samples", 0, "the messages a person sends to an agent session the stack's listener holds live, each timed to the session and to the agent's first output in the live view (0: none)")
	messageControlSamples := fs.Int("message-control-samples", 3, "the same messages, after them, to the same agent registered with no listener: the control of -message-samples")
	if err := parseArgs(fs, args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	}
	if *out == "" {
		return errors.New("-out is required")
	}
	if *samples < 1 {
		return fmt.Errorf("-samples %d: at least 1", *samples)
	}
	if *routeSamples < 0 {
		return fmt.Errorf("-route-samples %d: at least 0", *routeSamples)
	}
	if *routeWriteSamples < 1 {
		return fmt.Errorf("-route-write-samples %d: at least 1", *routeWriteSamples)
	}
	if *routeRepeats < 1 {
		return fmt.Errorf("-route-repeats %d: at least 1", *routeRepeats)
	}
	if *traceSeconds < 0 {
		return fmt.Errorf("-trace-seconds %d: at least 0", *traceSeconds)
	}
	if *messageSamples < 0 || *messageControlSamples < 0 {
		return fmt.Errorf("-message-samples %d, -message-control-samples %d: each at least 0", *messageSamples, *messageControlSamples)
	}
	docSizes, err := elSizes(*sizes)
	if err != nil {
		return err
	}
	routeDocSizes, err := elSizes(*routeSizes)
	if err != nil {
		return err
	}
	for _, name := range []string{"engine-limits.json", "ENGINE-LIMITS.md"} {
		if _, err := os.Stat(filepath.Join(*out, name)); err == nil {
			return fmt.Errorf("%s already holds %s", *out, name)
		}
	}
	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	if *stackPath == "" {
		*stackPath = filepath.Join(loadtestRoot(), "stack.json")
	}
	st, err := loadStack(*stackPath)
	if err != nil {
		return err
	}
	if st.PIDs.Dispatch == 0 {
		return fmt.Errorf("%s records no running Dispatch: stack.sh reset starts one", *stackPath)
	}
	if *traceSeconds > 0 && st.Ports.Pprof == 0 {
		return fmt.Errorf("%s records no pprof port, which the traced rounds read Dispatch's execution trace from: -trace-seconds 0 runs none", *stackPath)
	}
	base := fmt.Sprintf("http://127.0.0.1:%d", st.Ports.Dispatch)
	r := &elRun{
		base: base, token: st.DispatchToken, pid: st.PIDs.Dispatch, project: *project,
		client:       &http.Client{Timeout: 10 * time.Minute},
		ws:           "ws" + strings.TrimPrefix(base, "http"),
		lg:           log.New(os.Stderr, "engine-limits: ", log.LstdFlags|log.Lmicroseconds),
		out:          *out,
		pprof:        fmt.Sprintf("http://127.0.0.1:%d", st.Ports.Pprof),
		traceSeconds: *traceSeconds,
		nats:         fmt.Sprintf("nats://127.0.0.1:%d", st.Ports.NATS), listener: fmt.Sprintf("http://127.0.0.1:%d", st.Ports.Listener),
		listenerToken: st.ListenerToken, messageSamples: *messageSamples, messageControlSamples: *messageControlSamples,
	}
	r.file.Samples = *samples
	r.file.Started = time.Now().UTC()
	if build, err := os.ReadFile(filepath.Join(filepath.Dir(*stackPath), "bin", "envoy-dispatch.json")); err == nil && json.Valid(build) {
		r.file.Build = build
	}
	ctx := context.Background()
	pg, err := connectAs(ctx, fmt.Sprintf("postgres://postgres@127.0.0.1:%d/dispatch?sslmode=disable", st.Ports.Postgres), "loadgen-settlement-probe")
	if err != nil {
		return fmt.Errorf("open the stack's settlement probe: %w", err)
	}
	defer pg.Close(context.Background())
	r.pg = pg
	err = r.drive(ctx, docSizes, *samples, *writes, routeDocSizes, *routeSamples, *routeWriteSamples, *routeRepeats, *overLimit)
	if err != nil {
		r.file.Unfinished = err.Error()
	}
	r.file.Ended = time.Now().UTC()
	r.file.Summaries = elSummarize(r.file.Records)
	r.file.EngineCalls = elSummarizeEngineCalls(r.file.EngineTraces)
	writeJSONFile(filepath.Join(*out, "engine-limits.json"), r.file, 0o644, r.lg)
	if werr := os.WriteFile(filepath.Join(*out, "ENGINE-LIMITS.md"), []byte(elMarkdown(r.file)), 0o644); werr != nil && err == nil {
		err = werr
	}
	if amiss := elDocumentRowsAmiss(r.file.Summaries); len(amiss) > 0 && err == nil {
		err = fmt.Errorf("document requests failed or stored another size than their document's, so their rows measure no write at that size: %s", strings.Join(amiss, "; "))
	}
	for _, trace := range r.file.EngineTraces {
		if trace.Error != "" && err == nil {
			err = fmt.Errorf("the traced round of %s read no engine calls: %s", trace.Doc, trace.Error)
		}
	}
	if amiss := elRoutesAmiss(r.file.Routes); len(amiss) > 0 && err == nil {
		err = fmt.Errorf("route requests were not answered as asked, so their rows measure no answer: %s", strings.Join(amiss, "; "))
	}
	if amiss := elMessageRowsAmiss(r.file.Summaries); len(amiss) > 0 && err == nil {
		err = fmt.Errorf("agent messages did not measure what their rows are for: %s", strings.Join(amiss, "; "))
	}
	return err
}

// elDocumentOps are the requests of a document's samples, and of its traced round under the same
// names after elTraced.
var elDocumentOps = []string{"upload (first)", "upload", "agent edit", "version snapshot", "display tree, cold",
	"display tree, warm", "text read", "room open", "browser update settlement"}

// elDocumentRowsAmiss names each summary row of elDocumentOps that counts a failed request or a
// write that stored a version of another size than its document's.
func elDocumentRowsAmiss(summaries []elSummary) []string {
	var amiss []string
	for _, s := range summaries {
		if !slices.Contains(elDocumentOps, strings.TrimPrefix(s.Op, elTraced)) || (s.Failures == 0 && s.OffSize == 0) {
			continue
		}
		amiss = append(amiss, fmt.Sprintf("%s on %s: %d of %d failed, %d stored off size", s.Op, s.Doc, s.Failures, s.N, s.OffSize))
	}
	return amiss
}

// elRoutesAmiss names each route row that counts a request not answered as asked.
func elRoutesAmiss(routes []elRouteCost) []string {
	var amiss []string
	for _, c := range routes {
		if c.Failures > 0 {
			amiss = append(amiss, fmt.Sprintf("%s (%s) on %s: %d of %d failed, first %d %s, then %v", c.Route, c.Variant, c.Doc,
				c.Failures, 1+c.N*c.Repeats, c.First.Status, c.First.Note, c.Statuses))
		}
	}
	return amiss
}

// elSizes reads -sizes.
func elSizes(text string) ([]int, error) {
	var sizes []int
	for _, field := range strings.Split(text, ",") {
		n, err := strconv.Atoi(strings.TrimSpace(field))
		if err != nil || n < 1 || n > elDocumentLimit {
			return nil, fmt.Errorf("-sizes: %q is no size from 1 to %d bytes", field, elDocumentLimit)
		}
		sizes = append(sizes, n)
	}
	return sizes, nil
}

func (r *elRun) drive(ctx context.Context, sizes []int, samples int, writes bool, routeSizes []int, routeSamples, routeWriteSamples, routeRepeats int, overLimit bool) error {
	created := r.request(ctx, http.MethodPost, "/api/v1/projects", "person-0", map[string]any{"key": r.project, "name": "Engine limits"}, nil)
	if created.status/100 != 2 && created.status != http.StatusConflict {
		return fmt.Errorf("create project %s: %s", r.project, created)
	}
	if writes {
		for i, name := range elDocumentNames(sizes) {
			if err := r.document(ctx, name, sizes[i], samples); err != nil {
				return err
			}
		}
	}
	if r.messageSamples > 0 {
		if err := r.agentMessages(ctx, elMessageLive, r.messageSamples); err != nil {
			return err
		}
		if r.messageControlSamples > 0 {
			if err := r.agentMessages(ctx, elMessageUnheld, r.messageControlSamples); err != nil {
				return err
			}
		}
	}
	if routeSamples > 0 {
		if err := r.routes(ctx, routeSizes, routeSamples, routeWriteSamples, routeRepeats); err != nil {
			return err
		}
	}
	if overLimit {
		return r.overLimit(ctx)
	}
	return nil
}

// elGenerator makes documents of headings and long prose paragraphs of exactly size bytes, written
// by pmdoc's writer (writeDocument), each holding one revision token. Prose, since a server refuses
// a document of more than pmdoc.MaxDocumentElements elements: a mebibyte of the seed's tables makes
// far more and is refused 413 CAP_EXCEEDED, where a mebibyte of prose reaches the byte limit. The
// prose depends on size alone, so every document of one size is the same but for its token.
type elGenerator struct {
	size   int
	blocks []*pmdoc.Node
	// last is the last paragraph's text, which text pads to size.
	last string
}

// elRevisionRoom is how many bytes under size the generator's calibration leaves, for a revision
// token with more digits than r0's: text pads the rest.
const elRevisionRoom = 8

// newElGenerator calibrates the prose of size: a few tries bring the document, with revision r0,
// within a fiftieth of size less elRevisionRoom, and not over it.
func newElGenerator(size int) (*elGenerator, error) {
	limit := size - elRevisionRoom
	target := limit
	var blocks []*pmdoc.Node
	var text string
	for range 6 {
		r := rand.New(rand.NewPCG(uint64(size), 11))
		blocks = []*pmdoc.Node{headingNode(1, fmt.Sprintf("Spec for ELM-%d", size)), paragraphNode(revisionToken(0))}
		for section, estimate := 1, 0; estimate < target; section++ {
			blocks = append(blocks, headingNode(2, fmt.Sprintf("Section %d", section)))
			for range 6 {
				paragraph := sentence(r, 100) + "."
				blocks = append(blocks, paragraphNode(paragraph))
				estimate += len(paragraph) + 2
			}
		}
		var err error
		if text, err = writeDocument(blocks...); err != nil {
			return nil, err
		}
		if len(text) <= limit && len(text) >= limit-max(limit/50, 4096) {
			break
		}
		target = max(1, int(float64(target)*float64(limit)*0.99/float64(len(text))))
	}
	if len(text) > limit {
		return nil, fmt.Errorf("the generator wrote %d bytes for a document of at most %d", len(text), limit)
	}
	return &elGenerator{size: size, blocks: blocks, last: blocks[len(blocks)-1].Children[0].Text}, nil
}

// text is the document holding revisionToken(rev), its last paragraph lengthened by letters the
// writer writes as they are until the document is exactly the generator's size.
func (g *elGenerator) text(rev int) (string, error) {
	g.blocks[1] = paragraphNode(revisionToken(rev))
	last := g.blocks[len(g.blocks)-1].Children[0]
	last.Text = g.last
	text, err := writeDocument(g.blocks...)
	if err != nil {
		return "", err
	}
	if len(text) > g.size {
		return "", fmt.Errorf("the generator wrote %d bytes for a document of at most %d", len(text), g.size)
	}
	last.Text = strings.TrimSuffix(g.last, ".") + strings.Repeat("s", g.size-len(text)) + "."
	if text, err = writeDocument(g.blocks...); err != nil {
		return "", err
	}
	if len(text) != g.size {
		return "", fmt.Errorf("the generator wrote %d bytes for a document of %d", len(text), g.size)
	}
	return text, nil
}

// elGenerate is the generated document of size bytes holding revisionToken(rev).
func elGenerate(size, rev int) (string, error) {
	g, err := newElGenerator(size)
	if err != nil {
		return "", err
	}
	return g.text(rev)
}

// elDocumentNames names the documents of sizes, one each: spec-<size>, and spec-<size>-<n> for
// the n-th document of a size the list holds more than once.
func elDocumentNames(sizes []int) []string {
	seen := map[int]int{}
	names := make([]string, len(sizes))
	for i, size := range sizes {
		seen[size]++
		names[i] = fmt.Sprintf("spec-%d", size)
		if n := seen[size]; n > 1 {
			names[i] += fmt.Sprintf("-%d", n)
		}
	}
	return names
}

// elNextRevision is the even revision after current. A sample's upload writes it, and the
// sample's agent edit moves it on to the odd one after it, which has no more digits, so neither
// write changes the document's size.
func elNextRevision(current int) int {
	return current + 2 - current%2
}

// elSampleUpload is the document a sample uploads over readBack, the text the document holds: the
// generated document of the generator's size whose revision token is the even revision after the
// one readBack holds, and that revision. It is made afresh, so what the agent edit and the
// settlement of the sample before left in readBack never grows the document.
func elSampleUpload(g *elGenerator, readBack string) (string, int, error) {
	current, ok := currentRevision(readBack)
	if !ok {
		return "", 0, errors.New("the document holds no revision token")
	}
	next := elNextRevision(current)
	text, err := g.text(next)
	return text, next, err
}

// document creates an issue named name, uploads a generated document of size bytes as its spec,
// and times samples rounds of the document's requests on it, then one more round under an
// execution trace of Dispatch where -trace-seconds asks for it (traceDocument).
func (r *elRun) document(ctx context.Context, name string, size, samples int) error {
	g, err := newElGenerator(size)
	if err != nil {
		return err
	}
	text, err := g.text(0)
	if err != nil {
		return err
	}
	issue := r.request(ctx, http.MethodPost, "/api/v1/issues", "", map[string]any{
		"project": r.project, "title": "Engine limits " + name, "spec": "# Engine limits\n\n" + revisionToken(0) + "\n",
		"force": true, "actor": sessionActor("ses-engine-limits"),
	}, nil)
	var made struct {
		Key        string `json:"key"`
		ArtifactID string `json:"primary_artifact_id"`
	}
	if issue.status/100 != 2 || json.Unmarshal(issue.body, &made) != nil || made.Key == "" || made.ArtifactID == "" {
		return fmt.Errorf("create the issue of %s: %s", name, issue)
	}
	doc := elDocument{Name: name, Bytes: len(text), SHA256: sha256Hex([]byte(text)), Issue: made.Key, ID: made.ArtifactID}
	r.file.Documents = append(r.file.Documents, doc)
	r.lg.Printf("%s: %d bytes on %s (%s)", name, len(text), made.Key, made.ArtifactID)
	_, token, err := r.text(ctx, doc.ID)
	if err != nil {
		return err
	}
	first := r.measure(ctx, "upload (first)", doc, 0, func(ctx context.Context) elAnswer {
		return r.upload(ctx, doc, text, token)
	})
	if !elAnswered(first) {
		return fmt.Errorf("the first upload of %s answered %d %s %s", name, first.Status, first.Code, first.Note)
	}
	for sample := 1; sample <= samples; sample++ {
		if err := r.sample(ctx, g, doc, sample); err != nil {
			return err
		}
	}
	if r.traceSeconds > 0 {
		return r.traceDocument(ctx, g, doc, samples+1)
	}
	return nil
}

// sample times one round of doc's requests: the upload and agent edit (rewrite), a version
// snapshot, the first and second display-tree reads of it, a text read, and a browser update's
// settlement in the document's room.
func (r *elRun) sample(ctx context.Context, g *elGenerator, doc elDocument, sample int) error {
	if _, err := r.rewrite(ctx, g, doc, sample, ""); err != nil {
		return err
	}
	var version struct {
		Number int `json:"number"`
	}
	snapshot := r.measure(ctx, "version snapshot", doc, sample, func(ctx context.Context) elAnswer {
		answer := r.request(ctx, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/versions", "", map[string]any{
			"summary": fmt.Sprintf("engine-limits snapshot %d", sample), "actor": sessionActor("ses-engine-limits"),
		}, nil)
		if json.Unmarshal(answer.body, &version) == nil && answer.status/100 == 2 && version.Number > 0 {
			answer.storedBytes = r.versionBytes(ctx, doc, version.Number)
		}
		return answer
	})
	if elAnswered(snapshot) && version.Number > 0 {
		path := fmt.Sprintf("/api/v1/artifacts/%s/versions/%d", doc.ID, version.Number)
		trees := map[string]string{"Dispatch-Trees": "1"}
		r.measure(ctx, "display tree, cold", doc, sample, func(ctx context.Context) elAnswer {
			return r.request(ctx, http.MethodGet, path, "", nil, trees)
		})
		r.measure(ctx, "display tree, warm", doc, sample, func(ctx context.Context) elAnswer {
			return r.request(ctx, http.MethodGet, path, "", nil, trees)
		})
	}
	r.measure(ctx, "text read", doc, sample, func(ctx context.Context) elAnswer {
		return r.request(ctx, http.MethodGet, "/api/v1/artifacts/"+doc.ID+"/text", "", nil, nil)
	})
	if conn := r.openRoom(ctx, doc, sample, ""); conn != nil {
		r.settle(ctx, conn, doc, sample, "")
		conn.close()
	}
	return nil
}

// rewrite uploads doc anew at exactly its size with its revision token moved on (elSampleUpload),
// then has an agent move the token on by one, each measured under prefix and its op, and answers
// the revision the edit wrote, or 0 where it wrote none. The edit names the token the upload
// wrote, so it is sent only after an upload that answered.
func (r *elRun) rewrite(ctx context.Context, g *elGenerator, doc elDocument, sample int, prefix string) (int, error) {
	markdown, token, err := r.text(ctx, doc.ID)
	if err != nil {
		return 0, err
	}
	content, rev, err := elSampleUpload(g, markdown)
	if err != nil {
		return 0, fmt.Errorf("%s sample %d: %w", doc.Name, sample, err)
	}
	uploaded := r.measure(ctx, prefix+"upload", doc, sample, func(ctx context.Context) elAnswer {
		return r.upload(ctx, doc, content, token)
	})
	if !elAnswered(uploaded) {
		r.lg.Printf("%s sample %d: no agent edit, since the upload of revision %d answered %d %s", doc.Name, sample, rev, uploaded.Status, uploaded.Code)
		return 0, nil
	}
	edited := r.measure(ctx, prefix+"agent edit", doc, sample, func(ctx context.Context) elAnswer {
		answer := r.request(ctx, http.MethodPost, "/api/v1/artifacts/"+doc.ID+"/edits", "", map[string]any{
			"ops":     []map[string]any{{"op": "replace", "find": revisionToken(rev), "with": revisionToken(rev + 1)}},
			"summary": fmt.Sprintf("engine-limits edit %d", sample), "actor": sessionActor("ses-engine-limits"),
		}, nil)
		var wrote struct {
			Version *struct {
				Number int `json:"number"`
			} `json:"version"`
		}
		if answer.status/100 == 2 && json.Unmarshal(answer.body, &wrote) == nil && wrote.Version != nil && wrote.Version.Number > 0 {
			answer.storedBytes = r.versionBytes(ctx, doc, wrote.Version.Number)
		}
		return answer
	})
	if !elAnswered(edited) {
		return 0, nil
	}
	return rev + 1, nil
}

// replaceSpec replaces doc's spec with content under token: an upload, whose body Dispatch takes
// past the JSON body limit, as a document at the document limit needs.
func (r *elRun) replaceSpec(ctx context.Context, doc elDocument, content, token string) elAnswer {
	return r.request(ctx, http.MethodPost, "/api/v1/issues/"+doc.Issue+"/artifacts", "", map[string]any{
		"name": specName, "content": content, "summary": "engine-limits upload",
		"precondition": map[string]any{"document": token}, "actor": sessionActor("ses-engine-limits"),
	}, nil)
}

// upload replaces doc's spec with content under token (replaceSpec), and answers the bytes it sent
// and those of the version it stored.
func (r *elRun) upload(ctx context.Context, doc elDocument, content, token string) elAnswer {
	answer := r.replaceSpec(ctx, doc, content, token)
	sent := len(content)
	answer.sentBytes = &sent
	var uploaded struct {
		Version struct {
			Number int `json:"number"`
		} `json:"version"`
	}
	if answer.status/100 == 2 && json.Unmarshal(answer.body, &uploaded) == nil && uploaded.Version.Number > 0 {
		answer.storedBytes = r.versionBytes(ctx, doc, uploaded.Version.Number)
	}
	return answer
}

// versionBytes is the bytes of the Markdown doc's version number stores, nil where the read fails.
func (r *elRun) versionBytes(ctx context.Context, doc elDocument, number int) *int {
	var stored int
	if err := r.pg.QueryRow(ctx, `select octet_length(markdown) from artifact_versions where artifact_id = $1 and number = $2`,
		doc.ID, number).Scan(&stored); err != nil {
		r.lg.Printf("%s: read the size of version %d: %v", doc.Name, number, err)
		return nil
	}
	return &stored
}

// elAnswered is whether rec's request was answered as it asks: 2xx, or the room's 101 upgrade.
func elAnswered(rec elRecord) bool {
	return rec.Note == "" && (rec.Status/100 == 2 || rec.Status == http.StatusSwitchingProtocols)
}

// text is a document's Markdown and its document token.
func (r *elRun) text(ctx context.Context, id string) (string, string, error) {
	answer := r.request(ctx, http.MethodGet, "/api/v1/artifacts/"+id+"/text", "", nil, nil)
	var read struct {
		Markdown string `json:"markdown"`
		Token    string `json:"token"`
	}
	if answer.status != http.StatusOK || json.Unmarshal(answer.body, &read) != nil || read.Token == "" {
		return "", "", fmt.Errorf("read the text of %s: %s", id, answer)
	}
	return read.Markdown, read.Token, nil
}

// openRoom opens doc's room as a browser does, measured from its dial to its sync step 2 under
// prefix+"room open", and answers the connection, or nil where the room did not open.
func (r *elRun) openRoom(ctx context.Context, doc elDocument, sample int, prefix string) *editorConn {
	schema := strconv.Itoa(pmdoc.SchemaVersion())
	url := r.ws + "/ws/doc/" + doc.ID + "?schema_version=" + schema
	ed := &editorDoc{key: doc.Issue, artifactID: doc.ID, editors: 1}
	var conn *editorConn
	open := r.measure(ctx, prefix+"room open", doc, sample, func(ctx context.Context) elAnswer {
		started := time.Now()
		c, err := dialEditor(ctx, url, "person-0", schema, ed, newEditorStats())
		if err != nil {
			return elAnswer{err: err, elapsed: time.Since(started)}
		}
		for !c.synced.Load() {
			select {
			case <-c.ended:
				return elAnswer{err: errors.New("the room closed the connection before its sync step 2"), elapsed: time.Since(started)}
			case <-time.After(10 * time.Millisecond):
			}
			if time.Since(started) > elSettleMax {
				c.close()
				return elAnswer{err: errors.New("no sync step 2"), elapsed: time.Since(started)}
			}
		}
		conn = c
		return elAnswer{status: http.StatusSwitchingProtocols, elapsed: time.Since(started)}
	})
	if conn == nil {
		r.lg.Printf("%s sample %d: the room did not open (%s)", doc.Name, sample, open.Note)
	}
	return conn
}

// settle types a marker over as many characters of the document in conn's room (elTypeMarker)
// and times, under prefix+"browser update settlement", from the update's send until a stored
// version holds it, with that version's number and bytes. Reading the latest stored version avoids
// forcing a render of live text: GET /text can show an un-settled edit already and would measure
// its own rendering work rather than settlement.
func (r *elRun) settle(ctx context.Context, conn *editorConn, doc elDocument, sample int, prefix string) {
	r.marker++
	marker := fmt.Sprintf(" lgx%012dx", r.marker)
	var floor int64
	if err := r.pg.QueryRow(ctx, `select coalesce(max(number), 0) from artifact_versions where artifact_id = $1`, doc.ID).Scan(&floor); err != nil {
		r.lg.Printf("%s sample %d: read the newest version: %v", doc.Name, sample, err)
		return
	}
	r.measure(ctx, prefix+"browser update settlement", doc, sample, func(ctx context.Context) elAnswer {
		var sent time.Time
		if err := conn.sendUpdate(elTypeMarker(conn.ydoc, marker), true, func(at time.Time) { sent = at }); err != nil {
			return elAnswer{err: err}
		}
		for time.Since(sent) < elSettleMax {
			time.Sleep(elSettlePoll)
			var number, stored int
			err := r.pg.QueryRow(ctx, `select number, octet_length(markdown) from artifact_versions where artifact_id = $1 and number > $2 and position($3 in markdown) > 0
				order by number limit 1`, doc.ID, floor, marker).Scan(&number, &stored)
			if errors.Is(err, pgx.ErrNoRows) {
				continue
			}
			if err != nil {
				return elAnswer{err: fmt.Errorf("read the versions after the update: %w", err), elapsed: time.Since(sent), started: sent}
			}
			return elAnswer{status: http.StatusOK, elapsed: time.Since(sent), storedBytes: &stored, started: sent, version: &number}
		}
		return elAnswer{err: fmt.Errorf("no version held the marker %s after its send", elSettleMax), elapsed: time.Since(sent), started: sent}
	})
}

// overLimit writes elControl and reads it back, then sends each input of elOverLimitInputs as a
// new document, then a health read, then elControl again.
func (r *elRun) overLimit(ctx context.Context) error {
	issue := r.request(ctx, http.MethodPost, "/api/v1/issues", "", map[string]any{
		"project": r.project, "title": "Engine limits: inputs past the limits", "spec": "# Inputs past the limits\n",
		"force": true, "actor": sessionActor("ses-engine-limits"),
	}, nil)
	var made struct {
		Key string `json:"key"`
	}
	if issue.status/100 != 2 || json.Unmarshal(issue.body, &made) != nil || made.Key == "" {
		return fmt.Errorf("create the issue of the inputs past the limits: %s", issue)
	}
	before, _, text := r.control(ctx, made.Key, "control-before.md", elDocument{Name: "before the inputs", Issue: made.Key}, 0)
	if text == "" {
		return fmt.Errorf("the control before the inputs past the limits was not read back (write %d %s %s)", before.Status, before.Code, before.Note)
	}
	r.file.ControlBefore = text
	for i, input := range elOverLimitInputs {
		content := input.text(elDocumentLimit)
		doc := elDocument{Name: input.Name, Bytes: len(content), Issue: made.Key}
		result := elOverLimit{Input: input.Name, Bytes: len(content), At: time.Now().UTC()}
		result.Write = r.measure(ctx, "past a limit", doc, i, func(ctx context.Context) elAnswer {
			return r.request(ctx, http.MethodPost, "/api/v1/issues/"+made.Key+"/artifacts", "", map[string]any{
				"name": fmt.Sprintf("over-%02d.md", i), "content": content, "summary": input.Name,
				"actor": sessionActor("ses-engine-limits"),
			}, nil)
		})
		result.Health = r.measure(ctx, "health after", doc, i, func(ctx context.Context) elAnswer {
			return r.request(ctx, http.MethodGet, "/healthz", "", nil, nil)
		})
		result.Control, result.ControlRead, text = r.control(ctx, made.Key, fmt.Sprintf("control-%02d.md", i), doc, i)
		result.ReadBack = text == r.file.ControlBefore
		_, result.DispatchLive = r.ticks()
		r.file.OverLimit = append(r.file.OverLimit, result)
		r.lg.Printf("past a limit, %s (%d bytes): %d %s in %.0f ms; health %d; control %d, read back %t; Dispatch live %t",
			input.Name, len(content), result.Write.Status, result.Write.Code, result.Write.ElapsedMs, result.Health.Status,
			result.Control.Status, result.ReadBack, result.DispatchLive)
		if !result.DispatchLive {
			return fmt.Errorf("Dispatch (pid %d) is gone after the input %q", r.pid, input.Name)
		}
	}
	return nil
}

// control writes elControl as a new document of issue named name, and reads its text back; ""
// where the write named no document or the read answered none.
func (r *elRun) control(ctx context.Context, issue, name string, doc elDocument, sample int) (write, read elRecord, text string) {
	var written struct {
		Artifact struct {
			ID string `json:"id"`
		} `json:"artifact"`
	}
	write = r.measure(ctx, "control write", doc, sample, func(ctx context.Context) elAnswer {
		answer := r.request(ctx, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", "", map[string]any{
			"name": name, "content": elControl, "summary": "control", "actor": sessionActor("ses-engine-limits"),
		}, nil)
		_ = json.Unmarshal(answer.body, &written)
		return answer
	})
	if written.Artifact.ID == "" {
		return write, read, ""
	}
	var got struct {
		Markdown string `json:"markdown"`
	}
	read = r.measure(ctx, "control read", doc, sample, func(ctx context.Context) elAnswer {
		answer := r.request(ctx, http.MethodGet, "/api/v1/artifacts/"+written.Artifact.ID+"/text", "", nil, nil)
		_ = json.Unmarshal(answer.body, &got)
		return answer
	})
	return write, read, got.Markdown
}

// measure waits for Dispatch to be quiet, sends one request, reads Dispatch's CPU across it, and
// waits for quiet again, and records it. Under a traced round it waits for neither quiet, and
// records no CPU to quiet.
func (r *elRun) measure(ctx context.Context, op string, doc elDocument, sample int, send func(context.Context) elAnswer) elRecord {
	if !r.tracing {
		r.quiet()
	}
	before, okBefore := r.ticks()
	answer := send(ctx)
	after, okAfter := r.ticks()
	var quietAt float64
	okQuiet := false
	if !r.tracing {
		quietAt, okQuiet = r.quiet()
	}
	rec := elRecord{Op: op, Doc: doc.Name, Bytes: doc.Bytes, Sample: sample, Status: answer.status, Code: answer.code,
		ElapsedMs: float64(answer.elapsed) / 1e6, SentBytes: answer.sentBytes, StoredBytes: answer.storedBytes, Version: answer.version}
	if !answer.started.IsZero() {
		at := answer.started.UTC()
		rec.StartedAt = &at
	}
	if answer.err != nil {
		rec.Note = answer.err.Error()
	}
	if okBefore && okAfter {
		cpu := (after - before) * 1000 / clkTck
		rec.CPUMs = &cpu
		if okQuiet {
			toQuiet := (quietAt - before) * 1000 / clkTck
			rec.CPUToQuietMs = &toQuiet
		}
	}
	r.file.Records = append(r.file.Records, rec)
	r.lg.Printf("%s %s #%d: %d %s %.0f ms, CPU %s ms, to quiet %s ms, sent %s bytes, stored %s bytes %s", op, doc.Name, sample, rec.Status, rec.Code,
		rec.ElapsedMs, elFloat(rec.CPUMs), elFloat(rec.CPUToQuietMs), elBytes(rec.SentBytes), elBytes(rec.StoredBytes), rec.Note)
	return rec
}

// ticks is Dispatch's CPU time so far, in clock ticks; false once its /proc entry is gone.
func (r *elRun) ticks() (float64, bool) {
	fields, ok := readProcStat(r.pid)
	if !ok || fields.state == "Z" {
		return 0, false
	}
	return fields.utime + fields.stime, true
}

// quiet waits until Dispatch used at most elQuietTicks of CPU over elQuietSpan, and returns its
// CPU ticks at the start of that span; false when it never was within elQuietMax.
func (r *elRun) quiet() (float64, bool) {
	window := int(elQuietSpan / elPoll)
	var seen []float64
	deadline := time.Now().Add(elQuietMax)
	for time.Now().Before(deadline) {
		t, ok := r.ticks()
		if !ok {
			return 0, false
		}
		seen = append(seen, t)
		if len(seen) > window && seen[len(seen)-1]-seen[len(seen)-1-window] <= elQuietTicks {
			return seen[len(seen)-1-window], true
		}
		time.Sleep(elPoll)
	}
	return 0, false
}

// request sends one request as person (the stack's header identity), or with the stack's agent
// token when person is "".
func (r *elRun) request(ctx context.Context, method, path, person string, body any, headers map[string]string) elAnswer {
	var payload io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return elAnswer{err: err}
		}
		payload = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, r.base+path, payload)
	if err != nil {
		return elAnswer{err: err}
	}
	req.Header.Set("Accept", "application/json")
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if person != "" {
		req.Header.Set("X-Dispatch-User", person)
	} else {
		req.Header.Set("Authorization", "Bearer "+r.token)
	}
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	started := time.Now()
	resp, err := r.client.Do(req)
	if err != nil {
		return elAnswer{err: err, elapsed: time.Since(started)}
	}
	answer := elAnswer{status: resp.StatusCode, etag: resp.Header.Get("ETag")}
	answer.body, answer.err = io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	answer.elapsed = time.Since(started)
	if resp.StatusCode/100 != 2 {
		var refusal struct {
			Code string `json:"code"`
		}
		_ = json.Unmarshal(answer.body, &refusal)
		answer.code = refusal.Code
	}
	return answer
}

func (a elAnswer) String() string {
	if a.err != nil {
		return fmt.Sprintf("status %d, %v", a.status, a.err)
	}
	return fmt.Sprintf("status %d %s %s", a.status, a.code, trunc(a.body))
}

func elBytes(v *int) string {
	if v == nil {
		return "-"
	}
	return strconv.Itoa(*v)
}

func elFloat(v *float64) string {
	if v == nil {
		return "-"
	}
	return strconv.FormatFloat(*v, 'f', 0, 64)
}

// elRank is the nearest-rank p-th percentile of sorted.
func elRank(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	i := int(float64(len(sorted))*p/100+0.999999) - 1
	return sorted[min(max(i, 0), len(sorted)-1)]
}

// elSummarize is one row for each op and document of records. A request that failed (elAnswered)
// is counted in Failures and left out of every time and CPU figure, so a refusal never reads as a
// write's time; a write whose stored version is not its document's size is counted in OffSize.
func elSummarize(records []elRecord) []elSummary {
	type key struct{ op, doc string }
	var order []key
	byKey := map[key][]elRecord{}
	for _, rec := range records {
		k := key{rec.Op, rec.Doc}
		if _, seen := byKey[k]; !seen {
			order = append(order, k)
		}
		byKey[k] = append(byKey[k], rec)
	}
	var out []elSummary
	for _, k := range order {
		recs := byKey[k]
		s := elSummary{Op: k.op, Doc: k.doc, Bytes: recs[0].Bytes, N: len(recs), Statuses: map[string]int{}}
		var elapsed, cpu, toQuiet []float64
		for _, rec := range recs {
			label := strconv.Itoa(rec.Status)
			if rec.Code != "" {
				label += " " + rec.Code
			}
			if rec.Note != "" && rec.Status == 0 {
				label = "no answer"
			}
			s.Statuses[label]++
			if rec.StoredBytes != nil && *rec.StoredBytes != rec.Bytes {
				s.OffSize++
			}
			if !elAnswered(rec) {
				s.Failures++
				continue
			}
			elapsed = append(elapsed, rec.ElapsedMs)
			if rec.CPUMs == nil {
				s.SamplesWithNoCPU++
			} else {
				cpu = append(cpu, *rec.CPUMs)
			}
			if rec.CPUToQuietMs != nil {
				toQuiet = append(toQuiet, *rec.CPUToQuietMs)
			}
		}
		if len(elapsed) > 0 {
			slices.Sort(elapsed)
			s.ElapsedP50, s.ElapsedP90, s.ElapsedP95 = elRank(elapsed, 50), elRank(elapsed, 90), elRank(elapsed, 95)
			s.ElapsedP99, s.ElapsedMax = elRank(elapsed, 99), elapsed[len(elapsed)-1]
		}
		s.CPUMean, s.CPUMax = elMeanMax(cpu)
		s.CPUToQuietMean, s.CPUToQuietMax = elMeanMax(toQuiet)
		out = append(out, s)
	}
	return out
}

func elMeanMax(values []float64) (*float64, *float64) {
	if len(values) == 0 {
		return nil, nil
	}
	sum, top := 0.0, values[0]
	for _, v := range values {
		sum += v
		top = max(top, v)
	}
	mean := sum / float64(len(values))
	return &mean, &top
}

func elMarkdown(f elFile) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# The Markdown engine's costs and limits\n\n%s to %s, %d samples of each request on each document.\n",
		f.Started.Format(time.RFC3339), f.Ended.Format(time.RFC3339), f.Samples)
	if len(f.Build) > 0 {
		var build struct {
			Commit string `json:"dispatch_commit"`
			Dirty  bool   `json:"build_dirty"`
		}
		_ = json.Unmarshal(f.Build, &build)
		fmt.Fprintf(&b, "Dispatch built at %s (uncommitted changes: %t).\n", build.Commit, build.Dirty)
	}
	if f.Unfinished != "" {
		fmt.Fprintf(&b, "\n**Unfinished:** %s\n", f.Unfinished)
	}
	b.WriteString("\nA failed request counts in its row's failures and in none of its times; a write whose stored version is not its document's size counts in off size.\n")
	b.WriteString("\n| request | document | bytes | n | failures | off size | answers | p50 ms | p90 ms | p95 ms | p99 ms | max ms | CPU ms mean | CPU ms max | CPU to quiet ms mean | CPU to quiet ms max |\n")
	b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
	for _, s := range f.Summaries {
		var answers []string
		for label, n := range s.Statuses {
			answers = append(answers, fmt.Sprintf("%s ×%d", label, n))
		}
		slices.Sort(answers)
		fmt.Fprintf(&b, "| %s | %s | %d | %d | %d | %d | %s | %.0f | %.0f | %.0f | %.0f | %.0f | %s | %s | %s | %s |\n",
			s.Op, s.Doc, s.Bytes, s.N, s.Failures, s.OffSize, strings.Join(answers, ", "), s.ElapsedP50, s.ElapsedP90, s.ElapsedP95, s.ElapsedP99,
			s.ElapsedMax, elFloat(s.CPUMean), elFloat(s.CPUMax), elFloat(s.CPUToQuietMean), elFloat(s.CPUToQuietMax))
	}
	if len(f.EngineTraces) > 0 {
		elEngineCallsMarkdown(&b, f.EngineTraces, f.EngineCalls)
	}
	if len(f.Routes) > 0 {
		elRoutesMarkdown(&b, f.Routes, f.RouteTexts)
	}
	if len(f.OverLimit) > 0 {
		fmt.Fprintf(&b, "\n## Inputs past the limits\n\nControl read before the inputs: %q.\n\n", f.ControlBefore)
		b.WriteString("| input | bytes | answer | ms | CPU ms | health after | control write | read back as before | Dispatch live |\n")
		b.WriteString("| --- | --- | --- | --- | --- | --- | --- | --- | --- |\n")
		for _, o := range f.OverLimit {
			fmt.Fprintf(&b, "| %s | %d | %d %s | %.0f | %s | %d | %d | %t | %t |\n", o.Input, o.Bytes, o.Write.Status, o.Write.Code,
				o.Write.ElapsedMs, elFloat(o.Write.CPUMs), o.Health.Status, o.Control.Status, o.ReadBack, o.DispatchLive)
		}
	}
	return b.String()
}
