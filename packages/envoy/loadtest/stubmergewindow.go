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
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
)

// What the conflict worker takes and answers: its two question routes, the method version every
// answer carries and the verdict of a clean question, which the server's conflicts package
// exports; and, held here because that package does not export them, the most questions or pairs
// one request carries (maxQuestions) and its rules for a repository and a commit (repoRule,
// shaRule), which TestStubMergeWindowAnswersTheServersOwnClient holds the stand-in's to.
const (
	stubMergeWindowConflictsRoute     = conflicts.ConflictsPath
	stubMergeWindowForwardMergesRoute = conflicts.ForwardMergesPath
	stubMergeWindowMaxQuestions       = 64
	stubMergeWindowMethod             = conflicts.MethodVersion
	stubMergeWindowClean              = string(conflicts.VerdictClean)
)

var (
	stubMergeWindowRepoRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	stubMergeWindowSHARule  = regexp.MustCompile(`^[0-9a-f]{40}$`)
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
	delays  *stubDraws[time.Duration]
	lg      *log.Logger
}

func (s *stubMergeWindow) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, body, questions := s.answer(r)
	wait := s.latency
	if s.delays != nil {
		wait = s.delays.draw(r.URL.Path)
	}
	if status == http.StatusOK && !standInWait(r, wait) {
		return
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

// stubMergeWindowLine is the part of the worker's line of an answered request the stand-in reads:
// the logging package's JSON handler names the message "message" and writes a duration as Go
// writes one, such as "1.5s".
type stubMergeWindowLine struct {
	Time     time.Time `json:"time"`
	Message  string    `json:"message"`
	Duration string    `json:"duration"`
}

// stubMergeWindowSampleFields are the fields of stubMergeWindowLine, all a sample's line holds: the
// worker's line names the repository it answered for, which the stand-in does not read.
var stubMergeWindowSampleFields = []string{"time", "message", "duration"}

// stubMergeWindowSample reads the worker's answer times from sample: every line must be one of
// the worker's two lines of an answered request, of the sample's day, with its duration, holding
// only stubMergeWindowSampleFields.
func stubMergeWindowSample(sample stubSample) (*stubDraws[time.Duration], standIn, error) {
	delays := newStubDraws[time.Duration]()
	for i, raw := range sample.Lines {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(raw, &fields); err != nil {
			return nil, standIn{}, fmt.Errorf("line %d is no worker line: %w", i+1, err)
		}
		if err := sample.keeps(i, slices.Sorted(maps.Keys(fields)), stubMergeWindowSampleFields); err != nil {
			return nil, standIn{}, err
		}
		var line stubMergeWindowLine
		if err := json.Unmarshal(raw, &line); err != nil {
			return nil, standIn{}, fmt.Errorf("line %d is no worker line: %w", i+1, err)
		}
		route, ok := stubMergeWindowMessages[line.Message]
		if !ok {
			return nil, standIn{}, fmt.Errorf("line %d says %q, which is neither of the worker's lines of an answered request", i+1, line.Message)
		}
		if err := sample.onDay(i, line.Time); err != nil {
			return nil, standIn{}, err
		}
		took, err := time.ParseDuration(line.Duration)
		if err != nil || took < 0 {
			return nil, standIn{}, fmt.Errorf("line %d: duration %q is no time a request took", i+1, line.Duration)
		}
		delays.add(route, took)
	}
	answerTime, err := standInSampled(sample, delays.all)
	return delays, answerTime, err
}

// stubMergeWindowOptions is what `loadgen stub-merge-window` was given.
type stubMergeWindowOptions struct {
	listen     string
	latency    time.Duration
	delays     *stubDraws[time.Duration]
	answerTime standIn
	describe   bool
}

// stubMergeWindowArgs is what `loadgen stub-merge-window` was given: the address to serve on and
// the answer time, its sample read. It is a function of its own so a test reads what a command
// line resolves to.
func stubMergeWindowArgs(args []string) (stubMergeWindowOptions, error) {
	fs := newCommandFlagSet("stub-merge-window", "", "")
	listen := fs.String("listen", "127.0.0.1:8780", "address to serve http on, the address DISPATCH_MERGE_WINDOW_WORKER_URL names")
	answer := addStandInAnswerFlags(fs, "", "each line the jsonPayload of the worker's \"merge window: answered conflict questions\" or \"merge window: answered forward-merge questions\" line, holding only "+strings.Join(stubMergeWindowSampleFields, ", "),
		stubMergeWindowLatencyDefault, "the default is chosen, about one blobless fetch of a batch's commits from GitHub and its tree merges")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-merge-window [-listen <addr>] [-sample <file> | [-no-record <why>] [-latency <duration>]] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves the merge window's conflict worker's two question routes over http, answering each conflict")
		_, _ = fmt.Fprintln(fs.Output(), "question clean and each forward-merge pair a merge of the base alone, after a time drawn from")
		_, _ = fmt.Fprintln(fs.Output(), "-sample, or after -latency with none: point Dispatch's DISPATCH_MERGE_WINDOW_WORKER_URL at it where")
		_, _ = fmt.Fprintln(fs.Output(), "no worker can fetch the repositories' commits.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return stubMergeWindowOptions{}, err
	}
	switch {
	case fs.NArg() > 0:
		return stubMergeWindowOptions{}, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *listen == "":
		return stubMergeWindowOptions{}, errors.New("-listen is required")
	}
	opts := stubMergeWindowOptions{listen: *listen, latency: *answer.latency, describe: *describe}
	var err error
	opts.answerTime, err = answer.resolve(fs, "no sample of production's merge window worker's answers was given (-sample), so each request waits the stated -latency",
		func(sample stubSample) (standIn, error) {
			var in standIn
			var err error
			opts.delays, in, err = stubMergeWindowSample(sample)
			return in, err
		})
	if err != nil {
		return stubMergeWindowOptions{}, err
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
	handler := countStandIn(&stubMergeWindow{latency: opts.latency, delays: opts.delays, lg: lg}, lg, func(*http.Request) string { return stubMergeWindowKey }, stubMergeWindowKey)
	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	standInServing(lg, "http", ln.Addr(), fmt.Sprintf("%s and %s, answering each question clean; %s", stubMergeWindowConflictsRoute, stubMergeWindowForwardMergesRoute, opts.answerTime.says()))
	if err := server.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
