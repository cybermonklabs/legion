package envoyload

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/cmd/envoy-probe/probe"
	"github.com/sjawhar/envoy/internal/clock"
)

// The probe's control and its stops (COUNTERS.md, "The probe and its stops (H11)"): a client of
// each route of the probe's observation build (cmd/envoy-probe/README.md, "The observation
// build"), the probe's output lines as the harness reads them, and the stops P1 to P5, the live
// alert controls of h-v-probe. Each stop is timed to a line of the probe's, acts within 1 s of the
// harness reading it, and keeps in its record the line, each control call and the wall clock's
// moment of its act and of its end. Whether the stop's alert fired is the judge's to read from the
// evaluator's record; a stop's verdict is its own timing and acts.

// The stops' timings.
const (
	// probeStopHold is how long P1 to P4 keep the probe stopped.
	probeStopHold = 3 * time.Minute
	// probeStopBound is how soon after the harness read the line it is timed to a stop acts.
	probeStopBound = time.Second
	// probeStopCallTimeout bounds each control call of a stop: a role release or claim waits for
	// a registration pass in flight (package probe's ReleaseRole), whose three listener calls
	// each wait up to the probe's 10 s, and then makes its own.
	probeStopCallTimeout = 45 * time.Second
	// probeLateAge is P5's receipt age: late, and before the probe's 60 s receipt bound.
	probeLateAge = 58 * time.Second
	// probeAnswerLimit bounds the bytes the client reads of a control answer.
	probeAnswerLimit = 64 << 10
	// probeLinesPoll is how often ProbeLines.Follow reads the spooled output for new bytes.
	probeLinesPoll = 200 * time.Millisecond
	// probeOverdueScan is the probe's overdue scan, armed a second on from its clock's start
	// (package probe's overdueScan): a deadline beyond it at the start is the first send.
	probeOverdueScan = time.Second
	// probeStartLead is how long after a whole second a process timed to that second starts: the
	// probe's clock starts at the whole second its process reads at its start, so a start this
	// soon after the second, and its few milliseconds before that read, keep it there.
	probeStartLead = 50 * time.Millisecond
)

// The stops, as the record names them.
const (
	stopRolePath  = "P1"
	stopBothPaths = "P2"
	stopSends     = "P3"
	stopProcess   = "P4"
	stopLate      = "P5"
)

// The alerts the stops make fire (alerts/README.md): a delivery stop on one path or both, and a
// stop of the probe's sends, with its process running or ended. P5 makes none.
const (
	alertProbeOverdue = "envoy_probe_delivery_overdue"
	alertProbeStopped = "envoy_probe_stopped"
)

// The phases of the probe's scrape P5 answers a message at: the scrape interval in thirds, from
// just after a scrape to just before the next.
const (
	ScrapePhaseJustAfter  = "just_after"
	ScrapePhaseBetween    = "between"
	ScrapePhaseJustBefore = "just_before"
)

// scrapePhases are the phases in the order of the scrape interval's thirds.
var scrapePhases = []string{ScrapePhaseJustAfter, ScrapePhaseBetween, ScrapePhaseJustBefore}

// The events of the probe's lines the stops and the probe section read (cmd/envoy-probe/README.md,
// "Standard output").
const (
	probeEventSend    = "send"
	probeEventReceipt = "receipt"
	probeEventHeld    = "held"
	probeEventOverdue = "overdue"
)

// ErrNoProbeControl is a control route the probe does not serve: only its observation build (the
// build tag envoy_observation_test) serves /test/, and the normal build answers each 404.
var ErrNoProbeControl = errors.New("the probe serves no control: only its observation build (the build tag envoy_observation_test) serves /test/")

// ProbeControlClient is a client of the probe's control server: each route of the observation
// build, each call stamped on the harness's clock. The run's probe control (ProbeControl) starts
// and kills the probe's generations; this client drives one generation's control routes.
type ProbeControlClient struct {
	base  string
	http  *http.Client
	clock clock.Clock
}

// NewProbeControlClient is the client of the control server at addr, the host:port of the probe's
// listening line of its control server (ProbeGeneration.ControlAddress); clk stamps each call.
func NewProbeControlClient(addr string, clk clock.Clock) *ProbeControlClient {
	return &ProbeControlClient{base: "http://" + addr, http: &http.Client{Transport: &http.Transport{}}, clock: clk}
}

// ProbeClock is what GET and POST /test/clock answer: the probe's clock and every deadline armed
// on it, earliest first.
type ProbeClock struct {
	Now   time.Time   `json:"now"`
	Armed []time.Time `json:"armed"`
}

// ProbeControlCall is one call of the probe's control: its request, when it was made and when it
// returned on the harness's clock, the status, the answer of a call the control refused, and the
// error of one that failed.
type ProbeControlCall struct {
	Method    string          `json:"method"`
	Route     string          `json:"route"`
	Body      json.RawMessage `json:"body"`
	RequestAt time.Time       `json:"request_at"`
	AnswerAt  time.Time       `json:"answer_at"`
	Status    int             `json:"status"`
	Answer    string          `json:"answer"`
	Error     *string         `json:"error"`
}

// ProbeControlError is a control call answered with a status the route does not answer on
// success: a 400 for a body the probe refuses, or a role release or claim the listener refused
// (502, with the listener's answer).
type ProbeControlError struct {
	Call ProbeControlCall
}

func (e *ProbeControlError) Error() string {
	return fmt.Sprintf("%s %s on the probe's control answered %d: %s", e.Call.Method, e.Call.Route, e.Call.Status, e.Call.Answer)
}

// ReadClock reads the probe's clock (GET /test/clock).
func (c *ProbeControlClient) ReadClock(ctx context.Context) (ProbeClock, ProbeControlCall, error) {
	return c.clockCall(ctx, http.MethodGet, nil)
}

// SetClock moves the probe's clock to at (POST /test/clock {"set"}), firing each timer due by then
// and waiting for what each does, and answers the clock after the move.
func (c *ProbeControlClient) SetClock(ctx context.Context, at time.Time) (ProbeClock, ProbeControlCall, error) {
	return c.clockCall(ctx, http.MethodPost, struct {
		Set time.Time `json:"set"`
	}{at})
}

// AdvanceClock moves the probe's clock d forward (POST /test/clock {"advance"}), as SetClock does.
func (c *ProbeControlClient) AdvanceClock(ctx context.Context, d time.Duration) (ProbeClock, ProbeControlCall, error) {
	return c.clockCall(ctx, http.MethodPost, struct {
		Advance string `json:"advance"`
	}{d.String()})
}

// PauseSends pauses the probe's sends, or resumes them with false (POST /test/sends).
func (c *ProbeControlClient) PauseSends(ctx context.Context, paused bool) (ProbeControlCall, error) {
	call, _, err := c.call(ctx, http.MethodPost, "/test/sends", struct {
		Paused bool `json:"paused"`
	}{paused}, http.StatusNoContent)
	return call, err
}

// HoldPaths holds each path's frames unanswered and unrecorded (POST /test/holds).
func (c *ProbeControlClient) HoldPaths(ctx context.Context, paths ...string) (ProbeControlCall, error) {
	call, _, err := c.call(ctx, http.MethodPost, "/test/holds", struct {
		Paths []string `json:"paths"`
	}{paths}, http.StatusNoContent)
	return call, err
}

// ReleasePaths answers the newest held copy of each message of the paths and records its receipt
// (POST /test/holds/release).
func (c *ProbeControlClient) ReleasePaths(ctx context.Context, paths ...string) (ProbeControlCall, error) {
	call, _, err := c.call(ctx, http.MethodPost, "/test/holds/release", struct {
		Paths []string `json:"paths"`
	}{paths}, http.StatusNoContent)
	return call, err
}

// HoldNextReceipt holds the path's next receipt until its message is age old on the probe's clock
// (POST /test/holds/next).
func (c *ProbeControlClient) HoldNextReceipt(ctx context.Context, path string, age time.Duration) (ProbeControlCall, error) {
	call, _, err := c.call(ctx, http.MethodPost, "/test/holds/next", struct {
		Path string `json:"path"`
		Age  string `json:"age"`
	}{path, age.String()}, http.StatusNoContent)
	return call, err
}

// ClaimRole claims the probe's role again through the listener, or releases it with false (POST
// /test/role). Either waits for a registration pass the probe has in flight.
func (c *ProbeControlClient) ClaimRole(ctx context.Context, claim bool) (ProbeControlCall, error) {
	call, _, err := c.call(ctx, http.MethodPost, "/test/role", struct {
		Claim bool `json:"claim"`
	}{claim}, http.StatusNoContent)
	return call, err
}

// clockCall is a call of /test/clock, which answers the clock with 200.
func (c *ProbeControlClient) clockCall(ctx context.Context, method string, body any) (ProbeClock, ProbeControlCall, error) {
	call, answer, err := c.call(ctx, method, "/test/clock", body, http.StatusOK)
	if err != nil {
		return ProbeClock{}, call, err
	}
	var read ProbeClock
	if err := json.Unmarshal(answer, &read); err != nil || read.Now.IsZero() {
		return ProbeClock{}, call, failCall(&call, fmt.Errorf("%s /test/clock answered %q, no clock: %v", method, answer, err))
	}
	return read, call, nil
}

// call sends method to route with body as JSON where it is not nil, and answers the call, the
// answer's body and an error unless the control answered want.
func (c *ProbeControlClient) call(ctx context.Context, method, route string, body any, want int) (ProbeControlCall, []byte, error) {
	call := ProbeControlCall{Method: method, Route: route}
	var reader io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			return call, nil, err
		}
		call.Body, reader = raw, bytes.NewReader(raw)
	}
	request, err := http.NewRequestWithContext(ctx, method, c.base+route, reader)
	if err != nil {
		return call, nil, err
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	call.RequestAt = c.clock.Now()
	response, err := c.http.Do(request)
	if err != nil {
		call.AnswerAt = c.clock.Now()
		return call, nil, failCall(&call, fmt.Errorf("%s %s on the probe's control: %w", method, route, err))
	}
	answer, err := io.ReadAll(io.LimitReader(response.Body, probeAnswerLimit))
	_ = response.Body.Close()
	call.AnswerAt, call.Status = c.clock.Now(), response.StatusCode
	switch {
	case err != nil:
		return call, nil, failCall(&call, fmt.Errorf("read the answer of %s %s on the probe's control: %w", method, route, err))
	case response.StatusCode == want:
		return call, answer, nil
	}
	call.Answer = strings.TrimSpace(string(answer))
	if response.StatusCode == http.StatusNotFound || response.StatusCode == http.StatusMethodNotAllowed {
		return call, nil, failCall(&call, fmt.Errorf("%s %s answered %d: %w", method, route, response.StatusCode, ErrNoProbeControl))
	}
	return call, nil, failCall(&call, &ProbeControlError{Call: call})
}

// failCall keeps err in call's record and answers it.
func failCall(call *ProbeControlCall, err error) error {
	text := err.Error()
	call.Error = &text
	return err
}

// closeIdle closes the client's idle connections, once its process has ended.
func (c *ProbeControlClient) closeIdle() { c.http.CloseIdleConnections() }

// ProbeLine is one line of the probe's standard output (cmd/envoy-probe/README.md, "Standard
// output"), its times on the probe's clock, with ReadAt, the moment on the harness's clock the
// harness read it.
type ProbeLine struct {
	Event         string     `json:"event"`
	Server        string     `json:"server,omitempty"`
	Addr          string     `json:"addr,omitempty"`
	Session       string     `json:"session,omitempty"`
	Sender        string     `json:"sender,omitempty"`
	Role          string     `json:"role,omitempty"`
	Path          string     `json:"path,omitempty"`
	ID            string     `json:"id,omitempty"`
	Result        string     `json:"result,omitempty"`
	Status        int        `json:"status,omitempty"`
	Detail        string     `json:"detail,omitempty"`
	SentAt        *time.Time `json:"sent_at,omitempty"`
	At            *time.Time `json:"at,omitempty"`
	Seconds       *float64   `json:"seconds,omitempty"`
	Overdue       bool       `json:"overdue,omitempty"`
	Copies        int        `json:"copies,omitempty"`
	SourceSession string     `json:"source_session,omitempty"`
	Topic         string     `json:"topic,omitempty"`
	ReadAt        time.Time  `json:"read_at"`
}

// moment is the line's own time on the probe's clock: a receipt's or a hold's moment, else a
// send's.
func (l ProbeLine) moment() *time.Time {
	if l.At != nil {
		return l.At
	}
	return l.SentAt
}

// ProbeLines is one probe process's standard output as the harness reads it: an io.Writer the
// process's standard output is copied into, which keeps each JSON line with the moment on clk it
// arrived. The probe writes nothing else there; a line that is no JSON object with an event is no
// probe line, and the process's spooled output keeps it. failed is what ended a follow of the
// process's spooled output (Follow) that could not read it, after which no line comes.
type ProbeLines struct {
	clock clock.Clock

	mu      sync.Mutex
	partial []byte
	lines   []ProbeLine
	changed chan struct{}
	failed  error
}

// NewProbeLines is an empty ProbeLines whose lines are stamped on clk.
func NewProbeLines(clk clock.Clock) *ProbeLines {
	return &ProbeLines{clock: clk, changed: make(chan struct{})}
}

// Write takes the next bytes of the process's standard output.
func (l *ProbeLines) Write(p []byte) (int, error) {
	at := l.clock.Now()
	l.mu.Lock()
	defer l.mu.Unlock()
	rest := append(l.partial, p...)
	added := false
	for {
		end := bytes.IndexByte(rest, '\n')
		if end < 0 {
			break
		}
		var line ProbeLine
		if json.Unmarshal(rest[:end], &line) == nil && line.Event != "" {
			line.ReadAt = at
			l.lines = append(l.lines, line)
			added = true
		}
		rest = rest[end+1:]
	}
	l.partial = append(l.partial[:0], rest...)
	if added {
		close(l.changed)
		l.changed = make(chan struct{})
	}
	return len(p), nil
}

// LineMark is a moment of a process's lines: how many it had read, and the harness's clock then.
// A stop's phase starts at a mark: the lines it is timed to come after it.
type LineMark struct {
	Index int
	At    time.Time
}

// Mark is the lines' mark now.
func (l *ProbeLines) Mark() LineMark {
	l.mu.Lock()
	defer l.mu.Unlock()
	return LineMark{Index: len(l.lines), At: l.clock.Now()}
}

// All is every line read so far.
func (l *ProbeLines) All() []ProbeLine {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.lines)
}

// Await waits for the first line from the from-th on that match takes, until ctx ends or a follow
// of the process's output fails (Follow); what names the line for the error.
func (l *ProbeLines) Await(ctx context.Context, from int, what string, match func(ProbeLine) bool) (ProbeLine, error) {
	line, _, err := l.await(ctx, from, what, match)
	return line, err
}

// await is Await that also answers the line's index.
func (l *ProbeLines) await(ctx context.Context, from int, what string, match func(ProbeLine) bool) (ProbeLine, int, error) {
	for {
		l.mu.Lock()
		for ; from < len(l.lines); from++ {
			if match(l.lines[from]) {
				line := l.lines[from]
				l.mu.Unlock()
				return line, from, nil
			}
		}
		changed, failed := l.changed, l.failed
		l.mu.Unlock()
		if failed != nil {
			return ProbeLine{}, 0, fmt.Errorf("the probe wrote no %s before its output could no longer be read: %w", what, failed)
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return ProbeLine{}, 0, fmt.Errorf("the probe wrote no %s: %w", what, context.Cause(ctx))
		}
	}
}

// Follow takes the probe process's standard output as spool, side A's spool of the process,
// keeps it: every probeLinesPoll of the lines' clock it reads the stream's bytes past the ones it
// has taken (ProcessSpool.StreamSince), through reader for the parts already stored, and writes
// them to the lines, so each line is taken once and stamped at most a poll after the spool read
// it. It returns nil once the process's output has ended and its last bytes are taken, the error
// of a stream the spool could not keep, which the lines keep too, so a wait for a later line
// (Await) ends with it, or ctx's error.
func (l *ProbeLines) Follow(ctx context.Context, spool *ProcessSpool, reader ObjectReader) error {
	var taken int64
	for {
		var ended bool
		select {
		case <-spool.Done():
			ended = true
		default:
		}
		data, err := spool.StreamSince(ctx, reader, "stdout", taken)
		if len(data) > 0 {
			_, _ = l.Write(data)
			taken += int64(len(data))
		}
		if err != nil {
			err = fmt.Errorf("follow the probe's standard output: %w", err)
			l.mu.Lock()
			l.failed = err
			close(l.changed)
			l.changed = make(chan struct{})
			l.mu.Unlock()
			return err
		}
		if ended {
			return nil
		}
		if err := l.clock.Sleep(ctx, probeLinesPoll); err != nil {
			return err
		}
	}
}

// StreamSince is one stream of the child's output, stdout or stderr, from its byte from on, as the
// spool holds it now: the stored parts that hold those bytes, read through reader, then the bytes
// still in memory. The parts and the bytes in memory are copied under the spool's lock, as
// Snapshot copies them, so a part stored meanwhile is neither missed nor read twice. A stream
// with an error returns that error with the bytes it kept; before Start there is nothing.
func (s *ProcessSpool) StreamSince(ctx context.Context, reader ObjectReader, stream string, from int64) ([]byte, error) {
	s.mu.Lock()
	i := slices.IndexFunc(s.out.Streams, func(st OutputStream) bool { return st.Stream == stream })
	if i < 0 {
		started := len(s.out.Streams) > 0
		s.mu.Unlock()
		if started {
			return nil, fmt.Errorf("process spool %s: no stream %q", s.InstanceID, stream)
		}
		return nil, nil
	}
	parts := slices.Clone(s.out.Streams[i].Parts)
	stored := int64(0)
	if n := len(parts); n > 0 {
		stored = parts[n-1].Offset + parts[n-1].Length
	}
	var tail []byte
	if skip := max(from-stored, 0); skip < int64(len(s.pending[i])) {
		tail = slices.Clone(s.pending[i][skip:])
	}
	var problems []error
	for _, e := range s.out.Streams[i].Errors {
		problems = append(problems, fmt.Errorf("%s %s: %s", stream, e.Op, e.Detail))
	}
	s.mu.Unlock()
	var out []byte
	for _, part := range parts {
		if part.Offset+part.Length <= from {
			continue
		}
		data, err := reader.ReadObject(ctx, part.Object, part.ObjectGeneration)
		if err != nil {
			return out, fmt.Errorf("process spool %s: reading %s: %w", s.InstanceID, part.Object, err)
		}
		if int64(len(data)) != part.Length {
			return out, fmt.Errorf("process spool %s: %s holds %d bytes, its part %d", s.InstanceID, part.Object, len(data), part.Length)
		}
		out = append(out, data[max(from-part.Offset, 0):]...)
	}
	return append(out, tail...), errors.Join(problems...)
}

// ProbeProcess is one process generation of the probe's observation build: the client of its
// control, its standard output's lines, and Kill, which ends it with SIGKILL. ProbeStarterOf builds
// one from each generation the run's probe control starts.
type ProbeProcess struct {
	Control *ProbeControlClient
	Lines   *ProbeLines
	Kill    func() error
}

// ProbeStarterOf is the stops' ProbeStarter on the run's probe control (EventContext.Probe):
// generation 1 is the generation the run started itself, before its rule evaluator (Current), and
// each later one is the run file's next generation, which control starts (StartNext) once the one
// before it is killed. Each generation's ProbeProcess is built from its ProbeGeneration: the client
// of its control address, its lines, which follow its spool's standard output through reader on
// clk until its output ends or the start's ctx does, and Kill, control's SIGKILL of that
// generation, which waits for its exit and both its output streams' ends. The start's ctx also
// bounds the pacer's life (StartPacedProbe), so it bounds the follow and the kill. A generation
// with no control address, of a build other than the observation build, is refused: the stops
// drive its control.
func ProbeStarterOf(control ProbeControl, clk clock.Clock, reader ObjectReader) ProbeStarter {
	return func(ctx context.Context, generation int) (*ProbeProcess, error) {
		var g ProbeGeneration
		if generation == 1 {
			current, ok := control.Current()
			if !ok {
				return nil, errors.New("the run's probe runs no generation for the stops to take: its first ended")
			}
			g = current
		} else {
			next, err := control.StartNext(ctx)
			if err != nil {
				return nil, err
			}
			g = next
		}
		if g.ControlAddress == "" {
			return nil, fmt.Errorf("probe generation %s serves no control, which the stops drive: they need the probe's observation build (the build tag %s)", g.InstanceID, observationBuildTag)
		}
		lines := NewProbeLines(clk)
		// A follow that cannot read the spool keeps its error in the lines, where each stop's
		// wait for a line reads it.
		go func() { _ = lines.Follow(ctx, g.Spool, reader) }()
		kill := func() error {
			killed, err := control.Kill(ctx)
			if err == nil && killed.InstanceID != g.InstanceID {
				err = fmt.Errorf("the run's probe control killed generation %s, not the stops' %s", killed.InstanceID, g.InstanceID)
			}
			return err
		}
		return &ProbeProcess{Control: NewProbeControlClient(g.ControlAddress, clk), Lines: lines, Kill: kill}, nil
	}
}

// ProbeStops runs the stops on the run's probe. Clock is the harness's wall clock. Scrapes reads
// the lastScrape times Prometheus has reported for the target of the probe's process generation
// generation (ProbeLastScrapes), from which P5 times each process's start and judges its receipts.
type ProbeStops struct {
	Clock   clock.Clock
	Scrapes func(generation int) []time.Time
}

// ProbeStopRecord is one stop as the comparison record's probe section keeps it
// (testdata/comparison-v1.schema.json, $defs.probe): the line it was timed to, its moment on the
// probe's clock, the wall clock's moments of its act and its end, each control call, the alert it
// makes fire, and its verdict, with what failed it. P4 adds the process's end, its restart, the
// pacer's calls while it was down and the restarted probe's first send; P5 its late receipts and
// its two restarts of the probe's process, each an event of its own: the first, which starts the
// process its first two phases run on, and the restart for its third phase.
type ProbeStopRecord struct {
	Stop              string             `json:"stop"`
	Alert             *string            `json:"alert"`
	Verdict           string             `json:"verdict"`
	Failure           *string            `json:"failure"`
	PhaseStartedAt    time.Time          `json:"phase_started_at"`
	Line              *ProbeLine         `json:"line"`
	TimedToLineAt     *time.Time         `json:"timed_to_line_at"`
	ActionAt          *time.Time         `json:"action_at"`
	EndedAt           *time.Time         `json:"ended_at"`
	Calls             []ProbeControlCall `json:"calls"`
	End               *ProbeEnd          `json:"end,omitempty"`
	Restart           *ProbeStart        `json:"restart,omitempty"`
	ReadsWhileDown    *int               `json:"reads_while_down,omitempty"`
	FirstSend         *ProbeLine         `json:"first_send,omitempty"`
	Receipts          []ProbeLateReceipt `json:"receipts,omitempty"`
	FirstRestartEvent *ProbeRestart      `json:"first_restart_event,omitempty"`
	RestartEvent      *ProbeRestart      `json:"restart_event,omitempty"`
}

// ProbeLateReceipt is one message P5 answered late: the phase of the probe's scrape it was timed
// to, the process generation and the message, the hold of its receipt, the receipt's line, the
// scrape before the receipt, how long after it the receipt came, and the phase that reached.
type ProbeLateReceipt struct {
	Phase      string            `json:"phase"`
	Generation int               `json:"generation"`
	ID         string            `json:"id"`
	Hold       *ProbeControlCall `json:"hold"`
	Receipt    *ProbeLine        `json:"receipt"`
	ScrapeAt   *time.Time        `json:"scrape_at"`
	OffsetS    *float64          `json:"offset_s"`
	Reached    string            `json:"reached"`
	Failure    *string           `json:"failure"`
}

// ProbeRestart is one of P5's restarts of the probe's process, a short P4: the send line it was
// timed to, the process's end (its pacer stopped and joined, then SIGKILL), the pacer's calls while
// it was down, the moment chosen for the next process's start, and that start. The gap from the
// kill to the next process's first send is the restart's; a rule of a send or receipt every 15 s
// leaves it out, as it leaves out P4's.
type ProbeRestart struct {
	Line           ProbeLine  `json:"line"`
	End            ProbeEnd   `json:"end"`
	ReadsWhileDown int        `json:"reads_while_down"`
	StartAt        time.Time  `json:"start_at"`
	Start          ProbeStart `json:"start"`
}

// ProbeSection is the comparison record's probe section (testdata/comparison-v1.schema.json,
// $defs.probe): the pacer's record, the stops, the run's evaluator's intervals and each path's
// sends, receipts and overdue counts from the probe's lines. The judge decides probe.intervals and
// probe.delivery-each-15s from it.
type ProbeSection struct {
	Pacer     ProbePacerRecord  `json:"pacer"`
	Stops     []ProbeStopRecord `json:"stops"`
	Intervals *ProbeIntervals   `json:"intervals"`
	Paths     []ProbePath       `json:"paths"`
}

// ProbeIntervals are the run's evaluator's intervals in seconds (EvaluatorRecord.Intervals): how
// often it scraped the probe and the listener, and evaluated the rules.
type ProbeIntervals struct {
	ProbeScrapeS    *float64 `json:"probe_scrape_s"`
	ListenerScrapeS *float64 `json:"listener_scrape_s"`
	EvaluationS     *float64 `json:"evaluation_s"`
}

// ProbeIntervalsOf is the probe section's intervals of the evaluator's.
func ProbeIntervalsOf(ev EvaluatorIntervals) *ProbeIntervals {
	return &ProbeIntervals{ProbeScrapeS: new(ev.ProbeScrapeS), ListenerScrapeS: new(ev.ListenerScrapeS), EvaluationS: new(ev.EvaluationS)}
}

// ProbePath is one path's events from the probe's lines: each send, receipt and overdue count.
type ProbePath struct {
	Path     string       `json:"path"`
	Sends    []ProbeEvent `json:"sends"`
	Receipts []ProbeEvent `json:"receipts"`
	Overdue  []ProbeEvent `json:"overdue"`
}

// ProbeEvent is one send, receipt or overdue count of a probe message: the process generation that
// wrote its line, the message's id and send time and, for a receipt or an overdue count, its
// moment, each on the probe's clock, and a send's result.
type ProbeEvent struct {
	Generation int        `json:"generation"`
	ID         string     `json:"id"`
	SentAt     time.Time  `json:"sent_at"`
	At         *time.Time `json:"at"`
	Result     string     `json:"result,omitempty"`
}

// AddLines adds the sends, receipts and overdue counts of the lines of process generation
// generation to the section's paths, the direct path and the role path each once.
func (s *ProbeSection) AddLines(generation int, lines []ProbeLine) {
	for _, name := range []string{probe.PathDirect, probe.PathRole} {
		if !slices.ContainsFunc(s.Paths, func(p ProbePath) bool { return p.Path == name }) {
			s.Paths = append(s.Paths, ProbePath{Path: name, Sends: []ProbeEvent{}, Receipts: []ProbeEvent{}, Overdue: []ProbeEvent{}})
		}
	}
	for _, l := range lines {
		i := slices.IndexFunc(s.Paths, func(p ProbePath) bool { return p.Path == l.Path })
		if i < 0 || l.SentAt == nil {
			continue
		}
		event := ProbeEvent{Generation: generation, ID: l.ID, SentAt: *l.SentAt, At: l.At}
		switch path := &s.Paths[i]; l.Event {
		case probeEventSend:
			event.Result = l.Result
			path.Sends = append(path.Sends, event)
		case probeEventReceipt:
			path.Receipts = append(path.Receipts, event)
		case probeEventOverdue:
			path.Overdue = append(path.Overdue, event)
		}
	}
}

// The judge's readers of the probe section (judge_counters.go): each judges its clause again from
// the section's own fields.
func init() {
	RegisterCountersClauseReader("probe.intervals", readProbeIntervals)
	RegisterCountersClauseReader("probe.delivery-each-15s", readProbeDeliveries)
}

// probeDeliveryBound is the longest a path may go with no receipt while delivery runs: the probe's
// send interval, and the 1 s within which the pacer holds the probe's clock, which the receipts'
// moments are on, to the wall clock, which the stops' moments are on.
const probeDeliveryBound = probe.DefaultInterval + pacerBound

// probeSectionOf is the record's probe section, or why it has none to read.
func probeSectionOf(rec *ComparisonRecord) (*ProbeSection, string) {
	if !presentJSON(rec.Probe) {
		return nil, "the record holds no probe section: comparison.probe is null"
	}
	var s ProbeSection
	if err := json.Unmarshal(rec.Probe, &s); err != nil {
		return nil, "comparison.probe does not read: " + err.Error()
	}
	return &s, ""
}

// path is the section's path name, nil where it holds none.
func (s *ProbeSection) path(name string) *ProbePath {
	i := slices.IndexFunc(s.Paths, func(p ProbePath) bool { return p.Path == name })
	if i < 0 {
		return nil
	}
	return &s.Paths[i]
}

// probeVerdict is the verdict of failed and missing: a fail where a condition broke, else
// incomplete where a field is missing, else a pass with passed.
func probeVerdict(failed, missing issueList, passed string) ClauseVerdict {
	switch {
	case len(failed) > 0:
		return ClauseVerdict{Status: ClauseFail, Detail: joinIssues(failed)}
	case len(missing) > 0:
		return ClauseVerdict{Status: ClauseIncomplete, Detail: joinIssues(missing)}
	}
	return ClauseVerdict{Status: ClausePass, Detail: passed}
}

// readProbeIntervals is probe.intervals: the run ran at the production intervals. The run's
// evaluator scraped the probe at most every probeScrapeInterval and the listener every
// listenerScrapeInterval, and evaluated the rules every evaluationInterval (the section's
// intervals); the probe sent each path on a grid of its interval, every two sends of one process
// a whole number of intervals apart and some two one interval apart; and it counted each overdue
// message its receipt bound after its send (the section's paths).
func readProbeIntervals(rec *ComparisonRecord) ClauseVerdict {
	s, why := probeSectionOf(rec)
	if s == nil {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: why}
	}
	var failed, missing issueList
	if s.Intervals == nil {
		missing.addf("the record holds no evaluator intervals: comparison.probe.intervals is null")
	} else {
		for _, iv := range []struct {
			name   string
			got    *float64
			want   time.Duration
			atMost bool
		}{
			{"the probe's scrape", s.Intervals.ProbeScrapeS, probeScrapeInterval, true},
			{"the listener's scrape", s.Intervals.ListenerScrapeS, listenerScrapeInterval, false},
			{"the rules' evaluation", s.Intervals.EvaluationS, evaluationInterval, false},
		} {
			switch got := iv.got; {
			case got == nil:
				missing.addf("the record holds no interval of %s", iv.name)
			case iv.atMost && (*got <= 0 || *got > iv.want.Seconds()):
				failed.addf("%s came every %gs, not at most every %s", iv.name, *got, iv.want)
			case !iv.atMost && *got != iv.want.Seconds():
				failed.addf("%s came every %gs, not every %s", iv.name, *got, iv.want)
			}
		}
	}
	overdue := 0
	if s.Paths == nil {
		missing.addf("the record holds no path: comparison.probe.paths is null")
	}
	for _, name := range []string{probe.PathDirect, probe.PathRole} {
		p := s.path(name)
		if p == nil {
			if s.Paths != nil {
				missing.addf("the record holds no %s path", name)
			}
			continue
		}
		gaps := sendGaps(p.Sends)
		if len(gaps) == 0 {
			missing.addf("the record holds no two sends of one process on the %s path", name)
		} else if shortest := slices.Min(gaps); shortest != probe.DefaultInterval {
			failed.addf("the %s path's sends came at least %s apart, not every %s", name, shortest, probe.DefaultInterval)
		}
		if i := slices.IndexFunc(gaps, func(g time.Duration) bool { return g%probe.DefaultInterval != 0 }); i >= 0 {
			failed.addf("two sends of the %s path came %s apart, no whole number of %s", name, gaps[i], probe.DefaultInterval)
		}
		for _, o := range p.Overdue {
			overdue++
			switch {
			case o.At == nil:
				missing.addf("the overdue count of %s holds no moment", o.ID)
			case o.At.Sub(o.SentAt) != probe.DefaultReceiptBound:
				failed.addf("%s was counted overdue %s after its send, not %s", o.ID, o.At.Sub(o.SentAt), probe.DefaultReceiptBound)
			}
		}
	}
	if s.Paths != nil && overdue == 0 {
		missing.addf("no overdue count of the record gives the probe's receipt bound")
	}
	if len(failed) > 0 || len(missing) > 0 {
		return probeVerdict(failed, missing, "")
	}
	return probeVerdict(nil, nil, fmt.Sprintf("the evaluator scraped the probe every %gs and the listener every %gs and evaluated every %gs; each path sent every %s, and each of %d overdue counts came %s after its send",
		*s.Intervals.ProbeScrapeS, *s.Intervals.ListenerScrapeS, *s.Intervals.EvaluationS, probe.DefaultInterval, overdue, probe.DefaultReceiptBound))
}

// sendGaps is the time between each two sends of one process generation that follow each other.
func sendGaps(sends []ProbeEvent) []time.Duration {
	byGeneration := map[int][]time.Time{}
	for _, e := range sends {
		byGeneration[e.Generation] = append(byGeneration[e.Generation], e.SentAt)
	}
	var gaps []time.Duration
	for _, generation := range slices.Sorted(maps.Keys(byGeneration)) {
		times := byGeneration[generation]
		slices.SortFunc(times, time.Time.Compare)
		for i := 1; i < len(times); i++ {
			gaps = append(gaps, times[i].Sub(times[i-1]))
		}
	}
	return gaps
}

// readProbeDeliveries is probe.delivery-each-15s: while delivery runs, each path records a receipt
// at least every probeDeliveryBound, from its first send to its last. The stops' windows excuse a
// longer gap on their paths: P1's on the role path, P2's, P3's and P4's on both, from the act to
// the end; each message P5 held on its path, from its send to its receipt; and each of P5's
// restarts on both, from the kill to the next process's resume. A gap excused only in part fails
// where the stretch no window covers is longer than the bound.
func readProbeDeliveries(rec *ComparisonRecord) ClauseVerdict {
	s, why := probeSectionOf(rec)
	if s == nil {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: why}
	}
	if s.Paths == nil {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: "the record holds no path: comparison.probe.paths is null"}
	}
	windows, unknown := s.stopWindows()
	if len(unknown) > 0 {
		return ClauseVerdict{Status: ClauseIncomplete, Detail: joinIssues(unknown)}
	}
	var failed, missing, counts issueList
	for _, name := range []string{probe.PathDirect, probe.PathRole} {
		p := s.path(name)
		switch {
		case p == nil:
			missing.addf("the record holds no %s path", name)
			continue
		case len(p.Sends) == 0:
			missing.addf("the record holds no send of the %s path", name)
			continue
		}
		sent := make([]time.Time, 0, len(p.Sends))
		for _, e := range p.Sends {
			sent = append(sent, e.SentAt)
		}
		marks := []time.Time{slices.MinFunc(sent, time.Time.Compare), slices.MaxFunc(sent, time.Time.Compare)}
		for _, e := range p.Receipts {
			if e.At != nil {
				marks = append(marks, *e.At)
			}
		}
		slices.SortFunc(marks, time.Time.Compare)
		for i := 1; i < len(marks); i++ {
			if gap := uncovered(marks[i-1], marks[i], windows[name]); gap > probeDeliveryBound {
				failed.addf("the %s path recorded no receipt from %s to %s, %s outside the stops' windows, past %s", name, marks[i-1].Format(time.RFC3339Nano), marks[i].Format(time.RFC3339Nano), gap, probeDeliveryBound)
			}
		}
		counts.addf("%d receipts on the %s path", len(p.Receipts), name)
	}
	return probeVerdict(failed, missing, fmt.Sprintf("a receipt at least every %s outside the stops' windows: %s", probeDeliveryBound, joinIssues(counts)))
}

// probeWindow is a stretch a stop excuses on its paths.
type probeWindow struct{ from, to time.Time }

// stopWindows is the windows of the section's stops by path, each path's in the order they open,
// and each stop whose window the section cannot tell.
func (s *ProbeSection) stopWindows() (map[string][]probeWindow, issueList) {
	windows := map[string][]probeWindow{}
	var unknown issueList
	both := []string{probe.PathDirect, probe.PathRole}
	add := func(from, to time.Time, paths ...string) {
		for _, p := range paths {
			windows[p] = append(windows[p], probeWindow{from: from, to: to})
		}
	}
	for _, stop := range s.Stops {
		switch stop.Stop {
		case stopRolePath, stopBothPaths, stopSends, stopProcess:
			if stop.ActionAt == nil || stop.EndedAt == nil || stop.EndedAt.Before(*stop.ActionAt) {
				unknown.addf("the stop %s holds no act or no end after it, so its window is unknown", stop.Stop)
				continue
			}
			paths := both
			if stop.Stop == stopRolePath {
				paths = []string{probe.PathRole}
			}
			add(*stop.ActionAt, *stop.EndedAt, paths...)
		case stopLate:
			for _, late := range stop.Receipts {
				r := late.Receipt
				if r == nil || r.SentAt == nil || r.At == nil || !slices.Contains(both, r.Path) {
					unknown.addf("P5's hold of %s holds no receipt on a path, so its window is unknown", late.ID)
					continue
				}
				add(*r.SentAt, *r.At, r.Path)
			}
			for _, e := range []struct {
				name    string
				restart *ProbeRestart
			}{{"first restart", stop.FirstRestartEvent}, {"restart", stop.RestartEvent}} {
				if e.restart == nil {
					continue
				}
				if r := e.restart; r.End.KilledAt.IsZero() || !r.Start.Resume.AnswerAt.After(r.End.KilledAt) {
					unknown.addf("P5's %s holds no kill or no resume after it, so its window is unknown", e.name)
					continue
				}
				add(e.restart.End.KilledAt, e.restart.Start.Resume.AnswerAt, both...)
			}
		default:
			unknown.addf("a stop %q of no row P1 to P5", stop.Stop)
		}
	}
	for _, p := range windows {
		slices.SortFunc(p, func(a, b probeWindow) int { return a.from.Compare(b.from) })
	}
	return windows, unknown
}

// uncovered is the longest stretch from a to b that none of windows, in the order they open,
// covers.
func uncovered(a, b time.Time, windows []probeWindow) time.Duration {
	longest, cursor := time.Duration(0), a
	for _, w := range windows {
		if !w.to.After(cursor) || !w.from.Before(b) {
			continue
		}
		if w.from.After(cursor) {
			longest = max(longest, w.from.Sub(cursor))
		}
		if cursor = w.to; !cursor.Before(b) {
			return longest
		}
	}
	return max(longest, b.Sub(cursor))
}

func newStopRecord(stop, alert string, from LineMark) ProbeStopRecord {
	record := ProbeStopRecord{Stop: stop, Verdict: VerdictPass, PhaseStartedAt: from.At, Calls: []ProbeControlCall{}}
	if alert != "" {
		record.Alert = &alert
	}
	return record
}

// timedTo records l as the line the stop is timed to.
func (r *ProbeStopRecord) timedTo(l ProbeLine) {
	r.Line, r.TimedToLineAt = &l, l.moment()
}

// fail records err with verdict, VerdictFail or VerdictIncomplete: the first error is the one
// kept, and a failure outranks an incomplete stop.
func (r *ProbeStopRecord) fail(verdict string, err error) {
	if r.Failure == nil {
		text := err.Error()
		r.Failure = &text
	}
	if r.Verdict != VerdictFail {
		r.Verdict = verdict
	}
}

// within fails r when the stop's act at came more than probeStopBound after the harness read the
// line it is timed to.
func (r *ProbeStopRecord) within(line ProbeLine, at time.Time) bool {
	if lag := at.Sub(line.ReadAt); lag > probeStopBound {
		r.fail(VerdictFail, fmt.Errorf("%s acted %s after the line it is timed to (%s %s), past its %s", r.Stop, lag, line.Event, line.ID, probeStopBound))
		return false
	}
	return true
}

// controlCall makes one control call of a stop under its own bound.
func controlCall(ctx context.Context, do func(context.Context) (ProbeControlCall, error)) (ProbeControlCall, error) {
	ctx, cancel := context.WithTimeout(ctx, probeStopCallTimeout)
	defer cancel()
	return do(ctx)
}

// RolePath is P1: the role path stopped alone, by releasing the role's claim within 1 s of the
// phase's first role receipt line, and claiming it again 3 minutes later.
func (s ProbeStops) RolePath(ctx context.Context, process *ProbeProcess, from LineMark) ProbeStopRecord {
	return s.held(ctx, stopRolePath, alertProbeOverdue, process, from, "role receipt line",
		func(l ProbeLine) bool { return l.Event == probeEventReceipt && l.Path == probe.PathRole },
		func(ctx context.Context) (ProbeControlCall, error) { return process.Control.ClaimRole(ctx, false) },
		func(ctx context.Context) (ProbeControlCall, error) { return process.Control.ClaimRole(ctx, true) })
}

// BothPaths is P2: both paths stopped, by holding their receipts within 1 s of the phase's first
// receipt line, and releasing them 3 minutes later.
func (s ProbeStops) BothPaths(ctx context.Context, process *ProbeProcess, from LineMark) ProbeStopRecord {
	return s.held(ctx, stopBothPaths, alertProbeOverdue, process, from, "receipt line",
		func(l ProbeLine) bool { return l.Event == probeEventReceipt },
		func(ctx context.Context) (ProbeControlCall, error) {
			return process.Control.HoldPaths(ctx, probe.PathDirect, probe.PathRole)
		},
		func(ctx context.Context) (ProbeControlCall, error) {
			return process.Control.ReleasePaths(ctx, probe.PathDirect, probe.PathRole)
		})
}

// Sends is P3: the probe's sends paused within 1 s of the phase's first send line, and resumed 3
// minutes later. Its pacer keeps moving its clock.
func (s ProbeStops) Sends(ctx context.Context, process *ProbeProcess, from LineMark) ProbeStopRecord {
	return s.held(ctx, stopSends, alertProbeStopped, process, from, "send line",
		func(l ProbeLine) bool { return l.Event == probeEventSend },
		func(ctx context.Context) (ProbeControlCall, error) { return process.Control.PauseSends(ctx, true) },
		func(ctx context.Context) (ProbeControlCall, error) { return process.Control.PauseSends(ctx, false) })
}

// held is a stop that acts on the phase's first line trigger takes and undoes its act
// probeStopHold later. An act that came past probeStopBound fails the stop, which undoes it at
// once. The undo runs also once ctx has ended, so no run leaves its probe stopped.
func (s ProbeStops) held(ctx context.Context, stop, alert string, process *ProbeProcess, from LineMark, what string,
	trigger func(ProbeLine) bool, act, undo func(context.Context) (ProbeControlCall, error),
) ProbeStopRecord {
	record := newStopRecord(stop, alert, from)
	line, err := process.Lines.Await(ctx, from.Index, "first "+what+" of "+stop+"'s phase", trigger)
	if err != nil {
		record.fail(VerdictIncomplete, err)
		return record
	}
	record.timedTo(line)
	acted, err := controlCall(ctx, act)
	record.Calls = append(record.Calls, acted)
	if err != nil {
		record.fail(VerdictFail, err)
		return record
	}
	record.ActionAt = &acted.AnswerAt
	if record.within(line, acted.AnswerAt) {
		if err := s.Clock.Sleep(ctx, probeStopHold); err != nil {
			record.fail(VerdictIncomplete, fmt.Errorf("%s ended before its %s: %w", stop, probeStopHold, err))
		}
	}
	undone, err := controlCall(context.WithoutCancel(ctx), undo)
	record.Calls = append(record.Calls, undone)
	if err != nil {
		record.fail(VerdictFail, err)
		return record
	}
	record.EndedAt = &undone.AnswerAt
	return record
}

// ProcessEnd is P4: within 1 s of the phase's first send line the probe's pacer stops and joins
// and its process is killed; after probeStopHold a new process starts with its sends paused, is
// seeded, gets a new pacer generation and resumes its sends after its first clock read
// (PacedProbe.Restart). In a run the paced probe starts on the run's probe control
// (ProbeStarterOf), so the kill is its Kill and the new process the run file's next generation,
// which its StartNext starts. The stop fails where the pacer called the control while the probe
// was down, or the restarted probe's first send line came before its resume or from before its
// seed.
func (s ProbeStops) ProcessEnd(ctx context.Context, paced *PacedProbe, from LineMark) ProbeStopRecord {
	record := newStopRecord(stopProcess, alertProbeStopped, from)
	isSend := func(l ProbeLine) bool { return l.Event == probeEventSend }
	line, err := paced.Current().Lines.Await(ctx, from.Index, "first send line of P4's phase", isSend)
	if err != nil {
		record.fail(VerdictIncomplete, err)
		return record
	}
	record.timedTo(line)
	end, err := paced.End()
	record.End = &end
	if err != nil {
		record.fail(VerdictFail, fmt.Errorf("kill the probe: %w", err))
		return record
	}
	record.ActionAt = &end.KilledAt
	record.within(line, end.KilledAt)
	if err := s.Clock.Sleep(ctx, probeStopHold); err != nil {
		record.fail(VerdictIncomplete, fmt.Errorf("P4 ended before its %s: %w", probeStopHold, err))
		return record
	}
	started, err := paced.Restart(ctx, time.Time{})
	record.Restart = &started
	if err != nil {
		record.fail(VerdictFail, err)
		return record
	}
	record.Calls = append(record.Calls, started.Pause, started.Resume)
	record.EndedAt = &started.Resume.AnswerAt
	down := paced.callsBetween(end.KilledAt, started.Pause.RequestAt)
	record.ReadsWhileDown = &down
	if down > 0 {
		record.fail(VerdictFail, fmt.Errorf("the pacer called the probe's control %d times while the probe was down from %s to %s", down, end.KilledAt, started.Pause.RequestAt))
	}
	first, err := paced.Current().Lines.Await(ctx, 0, "first send line of the restarted probe", isSend)
	if err != nil {
		record.fail(VerdictIncomplete, err)
		return record
	}
	record.FirstSend = &first
	switch {
	case first.ReadAt.Before(started.Resume.AnswerAt):
		record.fail(VerdictFail, fmt.Errorf("the restarted probe sent %s at %s, before its sends resumed at %s", first.ID, first.ReadAt, started.Resume.AnswerAt))
	case first.SentAt == nil || !first.SentAt.After(started.SeededTo):
		record.fail(VerdictFail, fmt.Errorf("the restarted probe's first send %s was sent at %v, not after its seed to %s", first.ID, first.SentAt, started.SeededTo))
	}
	return record
}

// The phases of the probe's scrape P5 answers a message at: two on the process its first restart
// starts, and one on the process its second restart starts.
var (
	lateFirstPhases   = []string{ScrapePhaseJustAfter, ScrapePhaseBetween}
	lateRestartPhases = []string{ScrapePhaseJustBefore}
)

// StartProbe starts the paced probe on the run's probe as it runs (StartPacedProbe, at once). The
// run starts the probe's first process itself, at a moment the stops do not choose, so this start
// times no grid: P5 times the processes it starts (LateReceipts).
func (s ProbeStops) StartProbe(ctx context.Context, start ProbeStarter) (*PacedProbe, ProbeStart, error) {
	return StartPacedProbe(ctx, s.Clock, start, time.Time{})
}

// awaitScrapes waits for Prometheus to report a lastScrape of the target of the probe's process
// generation, reading again at each read of the evaluator's answers.
func (s ProbeStops) awaitScrapes(ctx context.Context, generation int) ([]time.Time, error) {
	for {
		if scrapes := s.Scrapes(generation); len(scrapes) > 0 {
			return scrapes, nil
		}
		if err := s.Clock.Sleep(ctx, alertReadInterval); err != nil {
			return nil, fmt.Errorf("prometheus reported no lastScrape of the target of the probe's process %d: %w", generation, err)
		}
	}
}

// LateReceipts is P5: three messages answered at probeLateAge, their receipts in three phases of
// the probe's scrape grid, each on a process P5 starts at a moment of its choosing, since a
// process's start sets its send grid and the run started the process P5 begins on. At the phase's
// first send line P5 ends that process and starts the next at the moment its target's lastScrape
// gives for the first two phases, just after a scrape and between two (restartTimed); after those
// two receipts, the first send line ends that process too, and the next starts at the moment its
// own target's lastScrape gives for the third phase, just before a scrape. On each process it
// starts, from its first direct send line, P5 plans the first later messages whose receipts fall
// in its phases, holds each one's receipt (POST /test/holds/next) once the message before it
// arrived and before it is sent, and reads each held receipt's line, with its offset from the
// scrape before it and the phase it reached. A phase a process's grid does not reach fails P5
// before it holds a receipt on that process.
func (s ProbeStops) LateReceipts(ctx context.Context, paced *PacedProbe, from LineMark) ProbeStopRecord {
	record := newStopRecord(stopLate, "", from)
	record.Receipts = []ProbeLateReceipt{}
	isSend := func(l ProbeLine) bool { return l.Event == probeEventSend }
	line, err := paced.Current().Lines.Await(ctx, from.Index, "first send line of P5's phase", isSend)
	if err != nil {
		record.fail(VerdictIncomplete, err)
		return record
	}
	record.timedTo(line)
	if !s.restartTimed(ctx, &record, &record.FirstRestartEvent, paced, line, lateFirstPhases) {
		return record
	}
	last, ok := s.lateOnGrid(ctx, &record, paced, 0, lateFirstPhases)
	if !ok {
		return record
	}
	if line, err = paced.Current().Lines.Await(ctx, last+1, "first send line after P5's held receipts", isSend); err != nil {
		record.fail(VerdictIncomplete, err)
		return record
	}
	if !s.restartTimed(ctx, &record, &record.RestartEvent, paced, line, lateRestartPhases) {
		return record
	}
	s.lateOnGrid(ctx, &record, paced, 0, lateRestartPhases)
	return record
}

// restartTimed is one of P5's restarts of the probe's process, a short P4, recorded in event:
// within 1 s of line, the current process's pacer stops and joins and the process is killed, and
// the next process starts at the moment its own target's lastScrape gives for phases
// (ProbeGridStart), its sends paused, its clock seeded and a new pacer generation started before
// its sends resume. The first restart's kill is P5's act. It answers false where P5 cannot go on.
func (s ProbeStops) restartTimed(ctx context.Context, record *ProbeStopRecord, event **ProbeRestart, paced *PacedProbe, line ProbeLine, phases []string) bool {
	end, err := paced.End()
	restart := &ProbeRestart{Line: line, End: end}
	*event = restart
	if err != nil {
		record.fail(VerdictFail, fmt.Errorf("kill the probe: %w", err))
		return false
	}
	if record.ActionAt == nil {
		record.ActionAt = new(end.KilledAt)
	}
	record.within(line, end.KilledAt)
	scrapes, err := s.awaitScrapes(ctx, paced.generation()+1)
	if err != nil {
		record.fail(VerdictIncomplete, err)
		return false
	}
	if restart.StartAt, err = ProbeGridStart(scrapes, s.Clock.Now(), phases); err != nil {
		record.fail(VerdictFail, err)
		return false
	}
	if restart.Start, err = paced.Restart(ctx, restart.StartAt); err != nil {
		record.fail(VerdictFail, err)
		return false
	}
	record.Calls = append(record.Calls, restart.Start.Pause, restart.Start.Resume)
	if restart.ReadsWhileDown = paced.callsBetween(end.KilledAt, restart.Start.Pause.RequestAt); restart.ReadsWhileDown > 0 {
		record.fail(VerdictFail, fmt.Errorf("the pacer called the probe's control %d times while P5's restart, timed to %s, had it down", restart.ReadsWhileDown, line.ID))
	}
	return true
}

// lateOnGrid answers one message at probeLateAge in each of phases on the probe's current
// process, from its first direct send line from its from-th line on, and judges each receipt. It
// answers the index of the last held receipt's line, and false where P5 cannot go on.
func (s ProbeStops) lateOnGrid(ctx context.Context, record *ProbeStopRecord, paced *PacedProbe, from int, phases []string) (int, bool) {
	process, generation := paced.Current(), paced.generation()
	first, err := process.Lines.Await(ctx, from, fmt.Sprintf("first direct send line of P5's phase on the probe's process %d", generation), func(l ProbeLine) bool {
		return l.Event == probeEventSend && l.Path == probe.PathDirect && l.Result == probe.ResultAccepted && l.SentAt != nil
	})
	if err != nil {
		record.fail(VerdictIncomplete, err)
		return 0, false
	}
	prefix, n0, ok := probeMessage(first.ID)
	if !ok {
		record.fail(VerdictFail, fmt.Errorf("the probe's send line names %q, no message id <run>-<path>-<n>", first.ID))
		return 0, false
	}
	scrape, ok := lastOf(s.Scrapes(generation))
	if !ok {
		record.fail(VerdictIncomplete, fmt.Errorf("prometheus has reported no lastScrape of the target of the probe's process %d", generation))
		return 0, false
	}
	plan, err := planLateReceipts(phases, n0, *first.SentAt, scrape)
	if err != nil {
		record.fail(VerdictFail, fmt.Errorf("the probe's process %d: %w", generation, err))
		return 0, false
	}
	idOf := func(n uint64) string { return prefix + "-" + strconv.FormatUint(n, 10) }
	held := len(record.Receipts)
	for _, p := range plan {
		// The hold takes the path's next frame, so it is armed once the message before arrived,
		// and before its own message is sent.
		before := idOf(p.n - 1)
		arrived, err := process.Lines.Await(ctx, 0, "frame of "+before, func(l ProbeLine) bool {
			return l.ID == before && (l.Event == probeEventReceipt || l.Event == probeEventHeld)
		})
		if err != nil {
			record.fail(VerdictIncomplete, err)
			return 0, false
		}
		if record.Line == nil {
			record.timedTo(arrived)
		}
		id := idOf(p.n)
		if slices.ContainsFunc(process.Lines.All(), func(l ProbeLine) bool { return l.ID == id }) {
			record.fail(VerdictFail, fmt.Errorf("P5 could hold no receipt of %s for %s: its message had left before the hold", id, p.phase))
			return 0, false
		}
		call, err := controlCall(ctx, func(ctx context.Context) (ProbeControlCall, error) {
			return process.Control.HoldNextReceipt(ctx, probe.PathDirect, probeLateAge)
		})
		record.Calls = append(record.Calls, call)
		record.Receipts = append(record.Receipts, ProbeLateReceipt{Phase: p.phase, Generation: generation, ID: id, Hold: &call})
		if record.ActionAt == nil {
			record.ActionAt = &call.AnswerAt
		}
		if err != nil {
			record.fail(VerdictFail, err)
			return 0, false
		}
		line, err := process.Lines.Await(ctx, 0, "hold of "+id, func(l ProbeLine) bool {
			return l.ID == id && (l.Event == probeEventHeld || l.Event == probeEventReceipt)
		})
		if err != nil {
			record.fail(VerdictIncomplete, err)
			return 0, false
		}
		if line.Event != probeEventHeld {
			record.fail(VerdictFail, fmt.Errorf("the probe recorded the receipt of %s unheld, after P5's hold for %s", id, p.phase))
			return 0, false
		}
	}
	last := 0
	for i := held; i < len(record.Receipts); i++ {
		late := &record.Receipts[i]
		receipt, index, err := process.Lines.await(ctx, 0, "held receipt of "+late.ID, func(l ProbeLine) bool {
			return l.Event == probeEventReceipt && l.ID == late.ID
		})
		if err != nil {
			record.fail(VerdictIncomplete, err)
			return 0, false
		}
		late.Receipt, last = &receipt, max(last, index)
		record.EndedAt = &receipt.ReadAt
		if err := late.judge(s.Scrapes(generation)); err != nil {
			text := err.Error()
			late.Failure = &text
			record.fail(VerdictFail, err)
		}
	}
	return last, true
}

// judge holds the late receipt to its phase: answered at probeLateAge, not overdue, in the phase
// of the scrape grid that the latest lastScrape reads. It keeps the scrape before the receipt,
// the receipt's offset from it and the phase it reached.
func (late *ProbeLateReceipt) judge(scrapes []time.Time) error {
	receipt := late.Receipt
	if receipt.At == nil || receipt.Seconds == nil || *receipt.Seconds != probeLateAge.Seconds() || receipt.Overdue {
		return fmt.Errorf("the receipt of %s came at %v s (overdue %t), want %s", late.ID, receipt.Seconds, receipt.Overdue, probeLateAge)
	}
	scrape, ok := lastOf(scrapes)
	if !ok {
		return errors.New("prometheus has reported no lastScrape of the probe's target")
	}
	offset := scrapeOffset(*receipt.At, scrape)
	before, seconds := receipt.At.Add(-offset), offset.Seconds()
	late.ScrapeAt, late.OffsetS, late.Reached = &before, &seconds, scrapePhase(offset)
	if late.Reached != late.Phase {
		return fmt.Errorf("the receipt of %s came %s after the scrape at %s, %s, not %s", late.ID, offset, before, late.Reached, late.Phase)
	}
	return nil
}

// lateMessage is one message P5 plans to answer late: its phase and its number on the direct path.
type lateMessage struct {
	phase string
	n     uint64
}

// planLateReceipts is, for each phase in turn, the first direct message after n0, and after the
// one planned for the phase before, whose receipt probeLateAge after its send falls in that phase
// of the scrape grid through scrape. Message n0 was sent at sent0, and each later one an interval
// after the one before. The receipts' offsets from the grid repeat after a scrape interval's worth
// of sends, so a phase no message of that many reaches is never reached, and the plan is refused
// naming the offsets the grid gives.
func planLateReceipts(phases []string, n0 uint64, sent0, scrape time.Time) ([]lateMessage, error) {
	interval, cycle := probe.DefaultInterval, lateCycle()
	receiptOf := func(n uint64) time.Time { return sent0.Add(time.Duration(n-n0)*interval + probeLateAge) }
	var plan []lateMessage
	var missing []string
	next := n0 + 1
	for _, phase := range phases {
		found := false
		for n := next; n < next+cycle; n++ {
			if scrapePhase(scrapeOffset(receiptOf(n), scrape)) == phase {
				plan, next, found = append(plan, lateMessage{phase: phase, n: n}), n+1, true
				break
			}
		}
		if !found {
			missing = append(missing, phase)
		}
	}
	if len(missing) > 0 {
		var offsets []time.Duration
		for n := n0 + 1; n <= n0+cycle; n++ {
			if offset := scrapeOffset(receiptOf(n), scrape); !slices.Contains(offsets, offset) {
				offsets = append(offsets, offset)
			}
		}
		slices.Sort(offsets)
		reached := make([]string, 0, len(offsets))
		for _, offset := range offsets {
			reached = append(reached, offset.String()+" ("+scrapePhase(offset)+")")
		}
		return nil, fmt.Errorf("P5 can answer no message at %s %s: the probe's sends every %s answer at %s after a scrape of every %s",
			probeLateAge, strings.Join(missing, " or "), interval, strings.Join(reached, " and "), probeScrapeInterval)
	}
	return plan, nil
}

// lateCycle is how many of the probe's sends it takes for their receipts' offsets from the scrape
// grid to repeat: two, for sends every 15 s and scrapes every 10 s.
func lateCycle() uint64 {
	return uint64(probeScrapeInterval / gcd(probe.DefaultInterval%probeScrapeInterval, probeScrapeInterval))
}

// ProbeGridStart is the moment, at or after earliest, to start a probe process so that its
// messages answered at probeLateAge fall in each of phases of the scrape grid through the latest
// of scrapes. The probe's clock starts at the whole second its process starts in, a start
// probeStartLead after that second, and it sends every interval from an interval on, so the
// receipts' offsets from the scrape grid move a second with each second of the start, and the
// start sets them. Of the whole seconds of a scrape interval from earliest on, it takes the one
// whose offsets lie farthest inside the phases they reach, the earliest of those that tie, and
// refuses phases no start reaches together.
func ProbeGridStart(scrapes []time.Time, earliest time.Time, phases []string) (time.Time, error) {
	scrape, ok := lastOf(scrapes)
	if !ok {
		return time.Time{}, errors.New("prometheus has reported no lastScrape of the probe's target")
	}
	first := earliest.Add(-probeStartLead).Truncate(time.Second)
	if first.Add(probeStartLead).Before(earliest) {
		first = first.Add(time.Second)
	}
	best, bestMargin := time.Time{}, time.Duration(-1)
	for start := first; start.Before(first.Add(probeScrapeInterval)); start = start.Add(time.Second) {
		if margin := gridMargin(start, scrape, phases); margin > bestMargin {
			best, bestMargin = start, margin
		}
	}
	if bestMargin < 0 {
		return time.Time{}, fmt.Errorf("no start of the probe answers a message at %s %s of a scrape every %s", probeLateAge, strings.Join(phases, " and "), probeScrapeInterval)
	}
	return best.Add(probeStartLead), nil
}

// gridMargin is, for a process whose clock starts at start, how far inside its phase lies the
// receipt offset that reaches the phase it reaches least far inside, of the grid through scrape;
// -1 where one of phases is not reached.
func gridMargin(start, scrape time.Time, phases []string) time.Duration {
	margin := time.Duration(math.MaxInt64)
	for _, phase := range phases {
		reached := time.Duration(-1)
		for k := uint64(1); k <= lateCycle(); k++ {
			offset := scrapeOffset(start.Add(time.Duration(k)*probe.DefaultInterval+probeLateAge), scrape)
			if scrapePhase(offset) == phase {
				low := time.Duration(slices.Index(scrapePhases, phase)) * probeScrapeInterval / 3
				reached = max(reached, min(offset-low, low+probeScrapeInterval/3-offset))
			}
		}
		margin = min(margin, reached)
	}
	return margin
}

// scrapeOffset is how long after a scrape of the grid through scrape, one every
// probeScrapeInterval, the moment at comes.
func scrapeOffset(at, scrape time.Time) time.Duration {
	offset := at.Sub(scrape) % probeScrapeInterval
	if offset < 0 {
		offset += probeScrapeInterval
	}
	return offset
}

// scrapePhase is the phase of the scrape interval's third offset falls in.
func scrapePhase(offset time.Duration) string {
	return scrapePhases[min(offset*3/probeScrapeInterval, 2)]
}

func gcd(a, b time.Duration) time.Duration {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// lastOf is the latest of times.
func lastOf(times []time.Time) (time.Time, bool) {
	if len(times) == 0 {
		return time.Time{}, false
	}
	return slices.MaxFunc(times, time.Time.Compare), true
}

// probeMessage splits a probe message's id, <run>-<path>-<n>, into <run>-<path> and n.
func probeMessage(id string) (string, uint64, bool) {
	cut := strings.LastIndexByte(id, '-')
	if cut < 0 {
		return "", 0, false
	}
	n, err := strconv.ParseUint(id[cut+1:], 10, 64)
	if err != nil || n == 0 {
		return "", 0, false
	}
	return id[:cut], n, true
}

// ProbeLastScrapes is each lastScrape Prometheus reported for the target of the probe generation
// instanceID, from the evaluator's record: the scrape grid P5 times its receipts to.
func ProbeLastScrapes(rec EvaluatorRecord, instanceID string) []time.Time {
	pool := scrapeJob(ScrapeTarget{Program: programProbe, InstanceID: instanceID})
	var scrapes []time.Time
	for _, target := range rec.Targets {
		if target.ScrapePool != pool {
			continue
		}
		for _, scrape := range target.Scrapes {
			scrapes = append(scrapes, scrape.At)
		}
	}
	return scrapes
}
