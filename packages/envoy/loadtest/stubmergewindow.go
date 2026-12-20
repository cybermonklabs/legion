package main

// loadgen stub-merge-window: the merge window's conflict worker (cmd/merge-window), stood in for a
// copy of production. Production's worker answers from blobless git clones it fetches from GitHub;
// the copy reaches no GitHub, and the GitHub fake serves no git. With the stand-in, each evaluation
// of the copy's merge window asks its conflict and forward-merge questions and waits for their
// answers as production's evaluations do, rather than skipping the step on a refused call.
//
// The server's client is the contract (internal/dispatch/mergewindow/conflicts: Client, and the
// worker's handler, worker.go): the stand-in serves the two routes the evaluator posts to, refuses
// what the worker refuses before it reads git (a body that is not one JSON request, more than 64
// questions or pairs, a repository that is not owner/name, a commit that is not a full SHA), and
// answers each question in the request's order, echoing it, at the worker's method version, which
// the evaluator requires of an answer it keeps. Each conflict question is answered clean (landing
// its head adds no conflict), and each forward-merge pair a merge of the base alone with no
// conflict merge: the answers of a repository whose changes do not collide. The staging routes
// serve the merge bot's stage, drain and land modes, so the stand-in refuses them.
//
// Each answer waits a time drawn from a sample of production's worker's answers on one named day
// (-sample): the lines the worker logs as it answers a request, "merge window: answered conflict
// questions" and "merge window: answered forward-merge questions" (worker.go), each with its
// duration. A request draws from its own route's durations, or from every duration where its route
// has none, with a fixed seed, as the GitHub fake draws from its sample. With no sample each
// answer waits -latency, the fallback, and the stand-in says so.

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"math/rand/v2"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"sync"
	"time"
)

// What the conflict worker takes and answers, held here because the load test does not import the
// server: its two question routes (worker.go's mux), the most questions or pairs one request carries
// (maxQuestions), the method version every answer carries (MethodVersion), the verdict of a clean
// question (VerdictClean), and its rules for a repository and a commit (repoRule, shaRule), which
// TestStubMergeWindowAnswersTheServersOwnClient holds the stand-in's to.
const (
	stubMergeWindowConflictsRoute     = "/v1/conflicts"
	stubMergeWindowForwardMergesRoute = "/v1/forward-merges"
	stubMergeWindowMaxQuestions       = 64
	stubMergeWindowMethod             = 1
	stubMergeWindowClean              = "clean"
)

var (
	stubMergeWindowRepoRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	stubMergeWindowSHARule  = regexp.MustCompile(`^[0-9a-f]{40}$`)
	stubSampleDayRule       = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
)

// stubMergeWindowMessages are the worker's two lines of an answered request (worker.go), by the
// route each answers, as the sample holds them.
var stubMergeWindowMessages = map[string]string{
	"merge window: answered conflict questions":      stubMergeWindowConflictsRoute,
	"merge window: answered forward-merge questions": stubMergeWindowForwardMergesRoute,
}

// stubMergeWindowLatencyDefault is the fallback answer time, for a stand-in given no sample. It is
// chosen: one second, about one blobless fetch of a batch's commits from GitHub and the tree merges
// of its questions, which is what a question neither the evaluator nor the worker has answered
// before costs.
const stubMergeWindowLatencyDefault = time.Second

// stubMergeWindowRequestLimit is the worker's bound on a request body (decode, worker.go).
const stubMergeWindowRequestLimit = 1 << 20

// stubSampleDraws is the fixed seed of a stand-in's draws from its sample, so two runs of one
// sample draw the same answer times, as the GitHub fake's do (drawSeed).
const stubSampleDraws = 1

type stubMergeWindowQuestion struct {
	Below     string `json:"below"`
	Head      string `json:"head"`
	Protected string `json:"protected"`
}

type stubMergeWindowConflictsRequest struct {
	Repo      string                    `json:"repo"`
	Base      string                    `json:"base"`
	Questions []stubMergeWindowQuestion `json:"questions"`
}

type stubMergeWindowAnswer struct {
	Question  stubMergeWindowQuestion `json:"question"`
	Verdict   string                  `json:"verdict"`
	Files     []string                `json:"files"`
	FileCount int                     `json:"file_count"`
	Method    int                     `json:"method"`
}

type stubMergeWindowPair struct {
	From string `json:"from"`
	To   string `json:"to"`
}

type stubMergeWindowForwardRequest struct {
	Repo  string                `json:"repo"`
	Base  string                `json:"base"`
	Pairs []stubMergeWindowPair `json:"pairs"`
}

type stubMergeWindowForwardAnswer struct {
	Pair             stubMergeWindowPair `json:"pair"`
	ForwardMergeOnly bool                `json:"forward_merge_only"`
	BaseMergesOnly   bool                `json:"base_merges_only"`
	ConflictMerges   []string            `json:"conflict_merges"`
}

// stubMergeWindow answers the worker's question routes, each after a time drawn from delays, or
// after latency where no sample was given.
type stubMergeWindow struct {
	latency time.Duration
	delays  *stubMergeWindowDelays
	lg      *log.Logger
}

func (s *stubMergeWindow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, body, questions := s.answer(r)
	wait := s.latency
	if s.delays != nil {
		wait = s.delays.draw(r.URL.Path)
	}
	if status == http.StatusOK && wait > 0 {
		timer := time.NewTimer(wait)
		select {
		case <-timer.C:
		case <-r.Context().Done():
			timer.Stop()
			return
		}
	}
	s.lg.Printf("%s %s: %d questions, HTTP %d after %s", r.Method, r.URL.Path, questions, status, wait)
	if status != http.StatusOK {
		http.Error(w, body.(string), status)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(body); err != nil {
		s.lg.Printf("write the answer: %v", err)
	}
}

// answer is the status, the body (the answer, or the refusal's text) and the count of questions or
// pairs of one request.
func (s *stubMergeWindow) answer(r *http.Request) (int, any, int) {
	if r.Method != http.MethodPost {
		return http.StatusMethodNotAllowed, "the worker's routes are POST", 0
	}
	switch r.URL.Path {
	case stubMergeWindowConflictsRoute:
		var req stubMergeWindowConflictsRequest
		if err := stubMergeWindowDecode(r, &req); err != nil {
			return http.StatusBadRequest, err.Error(), 0
		}
		commits := []string{req.Base}
		for _, q := range req.Questions {
			commits = append(commits, q.Head, q.Protected)
			if q.Below != "" {
				commits = append(commits, q.Below)
			}
		}
		if err := stubMergeWindowCheck(req.Repo, len(req.Questions), commits); err != nil {
			return http.StatusBadRequest, err.Error(), len(req.Questions)
		}
		answers := make([]stubMergeWindowAnswer, len(req.Questions))
		for i, q := range req.Questions {
			answers[i] = stubMergeWindowAnswer{Question: q, Verdict: stubMergeWindowClean, Files: []string{}, Method: stubMergeWindowMethod}
		}
		return http.StatusOK, map[string]any{"answers": answers}, len(req.Questions)
	case stubMergeWindowForwardMergesRoute:
		var req stubMergeWindowForwardRequest
		if err := stubMergeWindowDecode(r, &req); err != nil {
			return http.StatusBadRequest, err.Error(), 0
		}
		commits := []string{req.Base}
		for _, p := range req.Pairs {
			commits = append(commits, p.From, p.To)
		}
		if err := stubMergeWindowCheck(req.Repo, len(req.Pairs), commits); err != nil {
			return http.StatusBadRequest, err.Error(), len(req.Pairs)
		}
		answers := make([]stubMergeWindowForwardAnswer, len(req.Pairs))
		for i, p := range req.Pairs {
			answers[i] = stubMergeWindowForwardAnswer{Pair: p, ForwardMergeOnly: true, BaseMergesOnly: true, ConflictMerges: []string{}}
		}
		return http.StatusOK, map[string]any{"answers": answers}, len(req.Pairs)
	default:
		return http.StatusNotImplemented, "the stand-in answers only the conflict and forward-merge questions; the merge bot's staging is no mode production runs", 0
	}
}

// stubMergeWindowDecode reads one JSON request, as the worker does: a body past its bound, a body
// that is not JSON and one that holds a second value are each refused.
func stubMergeWindowDecode(r *http.Request, value any) error {
	decoder := json.NewDecoder(io.LimitReader(r.Body, stubMergeWindowRequestLimit+1))
	if err := decoder.Decode(value); err != nil {
		return errors.New("invalid request JSON")
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return errors.New("expected one JSON request")
	}
	return nil
}

// stubMergeWindowCheck refuses what the worker's parse refuses: more than its questions or pairs,
// a repository that is not owner/name, and a commit that is not a full lowercase SHA.
func stubMergeWindowCheck(repo string, n int, commits []string) error {
	if n > stubMergeWindowMaxQuestions {
		return fmt.Errorf("a request carries at most %d questions, and this one carries %d", stubMergeWindowMaxQuestions, n)
	}
	if !stubMergeWindowRepoRule.MatchString(repo) {
		return fmt.Errorf("repo %q is not a GitHub owner/name", repo)
	}
	for _, commit := range commits {
		if !stubMergeWindowSHARule.MatchString(commit) {
			return fmt.Errorf("%q is not a full commit SHA (40 lowercase hex digits)", commit)
		}
	}
	return nil
}

// stubSample is a stand-in's sample file: production's lines of one named day, as its process
// logged them, and what they were read from. stub-merge-window and stub-chat each read their own
// kind of line from it.
type stubSample struct {
	// Day is the day the lines were logged on, YYYY-MM-DD in UTC.
	Day string `json:"day"`
	// Source says where the lines were read: the log, the process and how they were taken.
	Source string `json:"source"`
	// Lines are the lines as the process logged them: Cloud Logging's jsonPayload of each for a
	// process that logs JSON, its textPayload for one that logs text.
	Lines []json.RawMessage `json:"lines"`
}

// readStubSample reads the sample file at path: its day, its source and at least one line.
func readStubSample(path string) (stubSample, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return stubSample{}, err
	}
	var sample stubSample
	if err := json.Unmarshal(raw, &sample); err != nil {
		return stubSample{}, fmt.Errorf("%s is no sample: %w", path, err)
	}
	switch {
	case !stubSampleDayRule.MatchString(sample.Day):
		return stubSample{}, fmt.Errorf("%s: day %q is not YYYY-MM-DD, the day its lines were logged on", path, sample.Day)
	case sample.Source == "":
		return stubSample{}, fmt.Errorf("%s names no source: where its lines were read", path)
	case len(sample.Lines) == 0:
		return stubSample{}, fmt.Errorf("%s holds no line", path)
	}
	if _, err := time.Parse(time.DateOnly, sample.Day); err != nil {
		return stubSample{}, fmt.Errorf("%s: day %q is no date", path, sample.Day)
	}
	return sample, nil
}

// onDay refuses a line logged at at, its index i, that is not of the sample's day.
func (s stubSample) onDay(i int, at time.Time) error {
	if at.IsZero() {
		return fmt.Errorf("line %d holds no time", i+1)
	}
	if day := at.UTC().Format(time.DateOnly); day != s.Day {
		return fmt.Errorf("line %d was logged on %s, not on the sample's day %s", i+1, day, s.Day)
	}
	return nil
}

// stubAnswerTime is the answer time a stand-in applies, as stand-ins.json names it for the run's
// report: a sample's, its day, its source, its count of answers and their p50 and p95 in seconds,
// or the fallback's, its latency and why. `loadgen stub-<name> -describe` prints it, and
// cluster.sh writes it.
type stubAnswerTime struct {
	AnswerTime string   `json:"answer_time"`
	Day        string   `json:"day,omitempty"`
	Source     string   `json:"source,omitempty"`
	Answers    int      `json:"answers,omitempty"`
	P50Seconds *float64 `json:"p50_seconds,omitempty"`
	P95Seconds *float64 `json:"p95_seconds,omitempty"`
	Latency    string   `json:"latency,omitempty"`
	Why        string   `json:"why,omitempty"`
}

// stubSampleAnswerTime is the answer time of a sample's answers, which must be at least one.
func stubSampleAnswerTime(sample stubSample, delays []time.Duration) stubAnswerTime {
	sorted := slices.Clone(delays)
	slices.Sort(sorted)
	seconds := func(p float64) *float64 {
		rank := max(int(math.Ceil(p*float64(len(sorted))))-1, 0)
		v := math.Round(sorted[rank].Seconds()*1000) / 1000
		return &v
	}
	return stubAnswerTime{AnswerTime: "sample", Day: sample.Day, Source: sample.Source, Answers: len(sorted), P50Seconds: seconds(0.50), P95Seconds: seconds(0.95)}
}

// stubFallbackAnswerTime is the answer time of a stand-in given no sample.
func stubFallbackAnswerTime(latency time.Duration, why string) stubAnswerTime {
	return stubAnswerTime{AnswerTime: "fallback", Latency: latency.String(), Why: why}
}

// says is the answer time in one line of the stand-in's log.
func (a stubAnswerTime) says() string {
	if a.AnswerTime == "sample" {
		return fmt.Sprintf("answer time: drawn from a sample of %d answers of production's on %s (%s), p50 %gs, p95 %gs",
			a.Answers, a.Day, a.Source, *a.P50Seconds, *a.P95Seconds)
	}
	return fmt.Sprintf("answer time: the fallback %s, since %s", a.Latency, a.Why)
}

// stubMergeWindowDelays are a sample's answer times by route, which a request draws from.
type stubMergeWindowDelays struct {
	byRoute map[string][]time.Duration
	all     []time.Duration

	mu    sync.Mutex
	draws *rand.Rand
}

// stubMergeWindowLine is the part of the worker's line of an answered request the stand-in reads:
// the logging package's JSON handler names the message "message" and writes a duration as Go
// writes one, such as "1.5s".
type stubMergeWindowLine struct {
	Time     time.Time `json:"time"`
	Message  string    `json:"message"`
	Duration string    `json:"duration"`
}

// stubMergeWindowSample reads the worker's answer times from sample: every line must be one of
// the worker's two lines of an answered request, of the sample's day, with its duration.
func stubMergeWindowSample(sample stubSample) (*stubMergeWindowDelays, stubAnswerTime, error) {
	delays := &stubMergeWindowDelays{byRoute: map[string][]time.Duration{}, draws: rand.New(rand.NewPCG(stubSampleDraws, stubSampleDraws))}
	for i, raw := range sample.Lines {
		var line stubMergeWindowLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d is no worker line: %w", i+1, err)
		}
		route, ok := stubMergeWindowMessages[line.Message]
		if !ok {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d says %q, which is neither of the worker's lines of an answered request", i+1, line.Message)
		}
		if err := sample.onDay(i, line.Time); err != nil {
			return nil, stubAnswerTime{}, err
		}
		took, err := time.ParseDuration(line.Duration)
		if err != nil || took < 0 {
			return nil, stubAnswerTime{}, fmt.Errorf("line %d: duration %q is no time a request took", i+1, line.Duration)
		}
		delays.byRoute[route] = append(delays.byRoute[route], took)
		delays.all = append(delays.all, took)
	}
	return delays, stubSampleAnswerTime(sample, delays.all), nil
}

// draw is the answer time of one request of route: one of the route's durations, or of every
// duration where the route has none.
func (d *stubMergeWindowDelays) draw(route string) time.Duration {
	from := d.byRoute[route]
	if len(from) == 0 {
		from = d.all
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	return from[d.draws.IntN(len(from))]
}

// stubMergeWindowOptions is what `loadgen stub-merge-window` was given.
type stubMergeWindowOptions struct {
	listen     string
	latency    time.Duration
	delays     *stubMergeWindowDelays
	answerTime stubAnswerTime
	describe   bool
}

// stubMergeWindowArgs is what `loadgen stub-merge-window` was given: the address to serve on and
// the answer time, its sample read. It is a function of its own so a test reads what a command
// line resolves to.
func stubMergeWindowArgs(args []string) (stubMergeWindowOptions, error) {
	fs := newCommandFlagSet("stub-merge-window", "", "")
	listen := fs.String("listen", "127.0.0.1:8780", "address to serve http on, the address DISPATCH_MERGE_WINDOW_WORKER_URL names")
	sampleFile := fs.String("sample", "", "a sample of production's worker's answers on one day, which each answer's time is drawn from: JSON {day, source, lines}, each line the jsonPayload of the worker's \"merge window: answered conflict questions\" or \"merge window: answered forward-merge questions\" line")
	latency := fs.Duration("latency", stubMergeWindowLatencyDefault,
		"the fallback: how long each answer waits where no -sample is given; the default is chosen, about one blobless fetch of a batch's commits from GitHub and its tree merges")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-merge-window [-listen <addr>] [-sample <file> | -latency <duration>] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves the merge window's conflict worker's two question routes over http, answering each conflict")
		_, _ = fmt.Fprintln(fs.Output(), "question clean and each forward-merge pair a merge of the base alone, after a time drawn from")
		_, _ = fmt.Fprintln(fs.Output(), "-sample, or after -latency with none: point Dispatch's DISPATCH_MERGE_WINDOW_WORKER_URL at it where")
		_, _ = fmt.Fprintln(fs.Output(), "no worker can fetch the repositories' commits.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubMergeWindowOptions{}, err
	}
	latencySet := false
	fs.Visit(func(f *flag.Flag) { latencySet = latencySet || f.Name == "latency" })
	switch {
	case fs.NArg() > 0:
		return stubMergeWindowOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listen == "":
		return stubMergeWindowOptions{}, errors.New("-listen is required")
	case *latency < 0:
		return stubMergeWindowOptions{}, fmt.Errorf("-latency must be 0 or more, not %s", *latency)
	case *sampleFile != "" && latencySet:
		return stubMergeWindowOptions{}, errors.New("-latency is the fallback for a stand-in given no -sample, and both were given")
	}
	opts := stubMergeWindowOptions{listen: *listen, latency: *latency, describe: *describe}
	if *sampleFile == "" {
		opts.answerTime = stubFallbackAnswerTime(*latency, "no sample of production's merge window worker's answers was given (-sample), so each request waits the stated -latency")
		return opts, nil
	}
	sample, err := readStubSample(*sampleFile)
	if err != nil {
		return stubMergeWindowOptions{}, fmt.Errorf("-sample: %w", err)
	}
	if opts.delays, opts.answerTime, err = stubMergeWindowSample(sample); err != nil {
		return stubMergeWindowOptions{}, fmt.Errorf("-sample %s: %w", *sampleFile, err)
	}
	return opts, nil
}

func runStubMergeWindow(args []string) error {
	opts, err := stubMergeWindowArgs(args)
	if err != nil {
		return err
	}
	if opts.describe {
		return json.NewEncoder(os.Stdout).Encode(opts.answerTime)
	}
	lg := newLogger("stub-merge-window")
	ln, err := net.Listen("tcp", opts.listen)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: &stubMergeWindow{latency: opts.latency, delays: opts.delays, lg: lg}, ReadHeaderTimeout: 10 * time.Second}
	lg.Printf("serving http://%s%s and %s, answering each question clean; %s", ln.Addr(), stubMergeWindowConflictsRoute, stubMergeWindowForwardMergesRoute, opts.answerTime.says())
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
