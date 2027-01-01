package main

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

const (
	stubMergeWindowConflictsRoute     = conflicts.ConflictsPath
	stubMergeWindowForwardMergesRoute = conflicts.ForwardMergesPath
	stubMergeWindowFileListBasesRoute = "/v1/file-list-bases"
	stubMergeWindowMaxQuestions       = 64
	stubMergeWindowMethod             = conflicts.MethodVersion
	stubMergeWindowClean              = string(conflicts.VerdictClean)
)

var (
	stubMergeWindowRepoRule = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_-]{0,38}/[A-Za-z0-9_][A-Za-z0-9_.-]{0,99}$`)
	stubMergeWindowSHARule  = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

var stubMergeWindowMessages = map[string]string{
	"merge window: answered conflict questions":      stubMergeWindowConflictsRoute,
	"merge window: answered forward-merge questions": stubMergeWindowForwardMergesRoute,
}

const stubMergeWindowLatencyDefault = time.Second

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

type stubMergeWindowFileListRequest struct {
	Repo     string                       `json:"repo"`
	LiveBase string                       `json:"live_base"`
	Pulls    []conflicts.FileListBasePair `json:"pulls"`
}

type stubMergeWindowFileListAnswer struct {
	Pull   conflicts.FileListBasePair   `json:"pull"`
	Status conflicts.FileListBaseStatus `json:"status"`
}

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
	case stubMergeWindowFileListBasesRoute:
		var req stubMergeWindowFileListRequest
		if err := stubMergeWindowDecode(r, &req); err != nil {
			return http.StatusBadRequest, err.Error(), 0
		}
		if len(req.Pulls) == 0 {
			return http.StatusBadRequest, "a file-list base request names at least one pull", 0
		}
		commits := []string{req.LiveBase}
		for _, p := range req.Pulls {
			commits = append(commits, p.Base, p.Head)
		}
		if err := stubMergeWindowCheck(req.Repo, len(req.Pulls), commits); err != nil {
			return http.StatusBadRequest, err.Error(), len(req.Pulls)
		}
		answers := make([]stubMergeWindowFileListAnswer, len(req.Pulls))
		for i, p := range req.Pulls {
			answers[i] = stubMergeWindowFileListAnswer{Pull: p, Status: conflicts.FileListBaseSame}
		}
		return http.StatusOK, map[string]any{"repo": req.Repo, "live_base": req.LiveBase, "answers": answers}, len(req.Pulls)
	default:
		return http.StatusNotImplemented, "the stand-in answers only the conflict, forward-merge and file-list base questions; the merge bot's staging is no mode the copy runs", 0
	}
}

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

func stubMergeWindowCheck(repo string, n int, commits []string) error {
	if n > stubMergeWindowMaxQuestions {
		return fmt.Errorf("a request carries at most %d questions, and this one carries %d", stubMergeWindowMaxQuestions, n)
	}
	if !stubMergeWindowRepoRule.MatchString(repo) {
		return errors.New("the request's repository is not a GitHub owner/name")
	}
	for i, commit := range commits {
		if !stubMergeWindowSHARule.MatchString(commit) {
			return fmt.Errorf("commit %d of the request is not a full commit SHA (40 lowercase hex digits)", i+1)
		}
	}
	return nil
}

type stubMergeWindowLine struct {
	Time     time.Time `json:"time"`
	Message  string    `json:"message"`
	Duration string    `json:"duration"`
}

var stubMergeWindowSampleFields = []string{"time", "message", "duration"}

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

type stubMergeWindowOptions struct {
	listen     string
	latency    time.Duration
	delays     *stubDraws[time.Duration]
	answerTime standIn
	describe   bool
}

func stubMergeWindowArgs(args []string) (stubMergeWindowOptions, error) {
	fs := newCommandFlagSet("stub-merge-window", "", "")
	listen := fs.String("listen", "127.0.0.1:8780", "address to serve http on, the address DISPATCH_MERGE_WINDOW_WORKER_URL names")
	answer := addStandInAnswerFlags(fs, "", "each line the jsonPayload of the worker's \"merge window: answered conflict questions\" or \"merge window: answered forward-merge questions\" line, holding only "+strings.Join(stubMergeWindowSampleFields, ", "),
		stubMergeWindowLatencyDefault, "the default is chosen, about one blobless fetch of a batch's commits from GitHub and its tree merges")
	describe := fs.Bool("describe", false, "print the answer time the stand-in applies, as stand-ins.json names it, and exit")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen stub-merge-window [-listen <addr>] [-sample <file> | [-no-record <why>] [-latency <duration>]] [-describe]")
		_, _ = fmt.Fprintln(fs.Output(), "Serves the merge window's conflict worker's three question routes over http, answering each conflict")
		_, _ = fmt.Fprintln(fs.Output(), "question clean, each forward-merge pair a merge of the base alone and each pull's file list still")
		_, _ = fmt.Fprintln(fs.Output(), "good on the live base, after a time drawn from")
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
