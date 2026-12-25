package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	historyReadTimeout     = 30 * time.Second
	historyChecksPageLimit = 200
	historyUnreadFmt       = "results-history-unread-%s.json"
	historySerialDefault   = 200
	historyBracketLeast    = 250 * time.Millisecond
)

const (
	historyAnswerUnknown      = "unknown"
	historyAnswerOtherCommit  = "other_commit"
	historyAnswerAtBasis      = "at_basis"
	historyCIUnread           = "unread"
	historyComparedReadFailed = "read_failed"
	historyComparedUnreadable = "repository_unreadable"
)

var historyRoutes = []string{historyRouteV1, historyRouteV2}

var historyUnreadTables = []string{"commit_holds_unread", "branch_commit_reads", "repository_default_branches", "commit_pull_coverage", "pull_request_merge_unread"}

type historyUnreadRecord struct {
	Label    string              `json:"label"`
	At       time.Time           `json:"at"`
	FailedBy map[string][]string `json:"failed_by"`
	Absent   []string            `json:"absent,omitempty"`
}

func historyRoutePath(route, key string) string {
	key = url.PathEscape(key)
	if route == historyRouteV1 {
		return "/api/v1/issues/" + key + "/results"
	}
	return "/api/v2/issues/" + key + "/checks?limit=" + strconv.Itoa(historyChecksPageLimit)
}

func historyUserAgent(class string, id int64) string {
	return historyUserAgentPrefix + class + "/" + strconv.FormatInt(id, 10)
}

func historyCaptureClass(label string) string { return historyReadCapture + "-" + label }

func runResultsHistoryCapture(args []string) error {
	fs := newCommandFlagSet("results-history-capture",
		"-plan <plan> -url <dispatch url> -token-file <file> -label before|head|main [-fake <url>] [-serial 200] [-concurrency 1] [-pg-file <file>] -out results-history-answers-<label>.json",
		"Reads GET /api/v1/issues/{key}/results and GET /api/v2/issues/{key}/checks once for each capture issue of\n"+
			"the plan, each with the User-Agent "+historyUserAgentPrefix+"capture-<label>/<read id>, which names the read's\n"+
			"access line, and writes each answer cut to its merge-hold, on-branch, commit-message and CI answers,\n"+
			"with each read's status, time and not-known items; an answer that is no results read is kept as its\n"+
			"parse_error. With -fake, the first -serial reads run one at a time, each bracketed by two quiet spans\n"+
			"of one length with no read in flight (the read before's length, at least 250 ms): the record holds\n"+
			"each read's span and brackets as sequence numbers of the fake's request log, and the log's requests\n"+
			"from the first bracket to the last; the other reads run -concurrency at a time. With -pg-file it\n"+
			"writes, beside -out, results-history-unread-<label>.json: the log ids each table of unread facts\n"+
			"names in failed_by, and each such table the copy does not hold.")
	planPath := fs.String("plan", "", "loadgen results-history-plan's plan, whose capture issues are read (required)")
	dispatchURL := fs.String("url", "", "the copy's Dispatch (required)")
	tokenFile := fs.String("token-file", "", "file holding a personal token of the copy, the bearer of each read (required; never printed)")
	label := fs.String("label", "", "the capture: before (before the window's first move), head (after the window) or main (main's build against the same store and fake) (required)")
	fakeURL := fs.String("fake", "", "the GitHub fake, whose request log brackets each of the first -serial reads")
	serial := fs.Int("serial", historySerialDefault, "with -fake, how many reads run one at a time between quiet brackets of the fake's request log, 0 or more")
	concurrency := fs.Int("concurrency", 1, "the other reads in flight at once, 1 or more")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL, whose unread facts' failed_by are written to results-history-unread-<label>.json")
	out := fs.String("out", "", "where the capture is written, results-history-answers-<label>.json in the step (required)")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *planPath == "" || *dispatchURL == "" || *tokenFile == "" || *out == "":
		return errors.New("-plan, -url, -token-file and -out are required")
	case !slices.Contains([]string{historyCaptureBefore, historyCaptureHead, historyCaptureMain}, *label):
		return fmt.Errorf("-label %q is none of %s, %s and %s", *label, historyCaptureBefore, historyCaptureHead, historyCaptureMain)
	case *concurrency < 1:
		return fmt.Errorf("-concurrency %d is under 1", *concurrency)
	case *serial < 0:
		return fmt.Errorf("-serial %d is under 0", *serial)
	}
	for _, u := range []struct{ flag, value string }{{"-url", *dispatchURL}, {"-fake", *fakeURL}} {
		if u.value == "" {
			continue
		}
		if parsed, err := url.Parse(u.value); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" {
			return fmt.Errorf("%s %q is no http(s) address", u.flag, u.value)
		}
	}
	var token, pg string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}, credentialFile{"-pg", "-pg-file", *pgFile, &pg}); err != nil {
		return err
	}
	plan, err := readResultsHistoryPlan(*planPath)
	if err != nil {
		return fmt.Errorf("-plan: %w", err)
	}
	ctx := context.Background()
	c := historyCapture{
		base: strings.TrimRight(*dispatchURL, "/"), token: token, label: *label, fake: strings.TrimRight(*fakeURL, "/"),
		serial: *serial, concurrency: *concurrency, client: &http.Client{Timeout: historyReadTimeout}, lg: newLogger("results-history-capture"),
	}
	answers, err := c.capture(ctx, plan.Issues)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, answers); err != nil {
		return err
	}
	c.lg.Printf("wrote %s: %d issues, %d reads, %d answered 200, %d serial with %d requests of the fake's log, %d not-known items", *out, len(answers.Issues), len(answers.Reads),
		historyCountReads(answers.Reads, func(r historyRead) bool { return r.Status == http.StatusOK }),
		historyCountReads(answers.Reads, func(r historyRead) bool { return r.Serial != nil }), len(answers.Requests), historySumNotKnown(answers.Reads))
	if pg == "" {
		return nil
	}
	unread, err := readHistoryUnread(ctx, pg, *label)
	if err != nil {
		return err
	}
	dst := filepath.Join(filepath.Dir(*out), historyUnreadFile(*label))
	if err := writeIndentedJSON(dst, unread); err != nil {
		return err
	}
	c.lg.Printf("wrote %s: %d tables read, %d absent", dst, len(unread.FailedBy), len(unread.Absent))
	return nil
}

type historyCapture struct {
	base, token, label, fake string
	serial, concurrency      int
	client                   *http.Client
	lg                       *log.Logger
}

type historyCaptureJob struct {
	issue int
	route string
	read  historyRead
}

type historySerial struct {
	Start      time.Time     `json:"start"`
	End        time.Time     `json:"end"`
	Bracket    time.Duration `json:"bracket"`
	BeforeFrom int64         `json:"before_from"`
	From       int64         `json:"from"`
	To         int64         `json:"to"`
	AfterTo    int64         `json:"after_to"`
}

func (c historyCapture) capture(ctx context.Context, issues []historyIssue) (historyAnswers, error) {
	answers := historyAnswers{Schema: resultsHistorySchema, Label: c.label, Build: c.build(ctx), At: time.Now().UTC()}
	var jobs []historyCaptureJob
	for _, issue := range issues {
		if !issue.Capture {
			continue
		}
		answers.Issues = append(answers.Issues, historyIssueAnswers{Key: issue.Key, Class: issue.Class, Routes: map[string]historyRouteAnswer{}})
		for _, route := range historyRoutes {
			jobs = append(jobs, historyCaptureJob{issue: len(answers.Issues) - 1, route: route,
				read: historyRead{ID: int64(len(jobs) + 1), Class: historyReadCapture, Route: route, Issue: issue.Key}})
		}
	}
	if len(jobs) == 0 {
		return answers, errors.New("the plan names no capture issue")
	}
	answered := make([]historyRouteAnswer, len(jobs))
	serial := 0
	if c.fake != "" && c.serial > 0 {
		requests := &historyRequestLog{base: c.fake, client: c.client}
		if err := requests.start(ctx); err != nil {
			return answers, err
		}
		answers.RequestsFrom = requests.last
		serial = min(c.serial, len(jobs))
		bracket := historyBracketLeast
		for i := range jobs[:serial] {
			var err error
			if answered[i], bracket, err = c.serialRead(ctx, requests, &jobs[i].read, bracket); err != nil {
				return answers, err
			}
		}
		answers.Requests, answers.RequestsDropped = requests.rows, requests.dropped
	}
	next := make(chan int)
	var wg sync.WaitGroup
	for range c.concurrency {
		wg.Go(func() {
			for i := range next {
				answered[i] = c.read(ctx, &jobs[i].read)
			}
		})
	}
	for i := serial; i < len(jobs); i++ {
		next <- i
	}
	close(next)
	wg.Wait()
	for i, job := range jobs {
		answers.Issues[job.issue].Routes[job.route] = answered[i]
		answers.Reads = append(answers.Reads, job.read)
	}
	return answers, nil
}

func (c historyCapture) serialRead(ctx context.Context, requests *historyRequestLog, r *historyRead, bracket time.Duration) (historyRouteAnswer, time.Duration, error) {
	s := historySerial{Bracket: bracket, BeforeFrom: requests.last}
	if err := historyQuiet(ctx, bracket); err != nil {
		return historyRouteAnswer{}, bracket, err
	}
	if err := requests.sync(ctx); err != nil {
		return historyRouteAnswer{}, bracket, err
	}
	s.From = requests.last
	answer := c.read(ctx, r)
	s.Start, s.End = r.At, time.Now().UTC()
	if err := requests.sync(ctx); err != nil {
		return answer, bracket, err
	}
	s.To = requests.last
	if err := historyQuiet(ctx, bracket); err != nil {
		return answer, bracket, err
	}
	if err := requests.sync(ctx); err != nil {
		return answer, bracket, err
	}
	s.AfterTo = requests.last
	r.Serial = &s
	return answer, max(s.End.Sub(s.Start), historyBracketLeast), nil
}

func historyQuiet(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func (c historyCapture) read(ctx context.Context, r *historyRead) historyRouteAnswer {
	r.At = time.Now().UTC()
	status, body, elapsed, err := getHistoryRoute(ctx, c.client, c.base, c.token, r.Route, r.Issue, historyUserAgent(historyCaptureClass(c.label), r.ID))
	r.ElapsedMS = float64(elapsed.Microseconds()) / 1000
	r.Status = status
	answer := historyRouteAnswer{Status: status, Checks: []historyCheck{}}
	switch {
	case err != nil && status == http.StatusOK:
		answer.ParseError = "the body did not arrive whole: " + err.Error()
		r.Reasons = []string{answer.ParseError}
	case err != nil:
		r.Reasons = []string{"the read did not answer: " + err.Error()}
	case status != http.StatusOK:
		r.Reasons = []string{fmt.Sprintf("the read answered %d: %s", status, trunc(body))}
	default:
		projected, perr := projectResultsAnswer(body)
		if perr != nil {
			answer.ParseError = perr.Error()
			r.Reasons = []string{perr.Error()}
			break
		}
		projected.Status = status
		answer = projected
		r.NotKnown, r.Reasons = notKnownOf(answer)
	}
	return answer
}

func (c historyCapture) build(ctx context.Context) string {
	ctx, cancel := context.WithTimeout(ctx, historyReadTimeout)
	defer cancel()
	body, err := getOK(ctx, c.client, c.base+"/healthz")
	if err != nil {
		c.lg.Printf("the build is not recorded: /healthz: %v", err)
		return ""
	}
	defer func() { _ = body.Close() }()
	var healthz struct {
		Commit string `json:"commit"`
	}
	if err := json.NewDecoder(body).Decode(&healthz); err != nil {
		c.lg.Printf("the build is not recorded: /healthz answered no JSON: %v", err)
	}
	return healthz.Commit
}

func getHistoryRoute(ctx context.Context, client *http.Client, base, token, route, key, userAgent string) (int, []byte, time.Duration, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+historyRoutePath(route, key), nil)
	if err != nil {
		return 0, nil, 0, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("User-Agent", userAgent)
	start := time.Now()
	resp, err := client.Do(req)
	if err != nil {
		return 0, nil, time.Since(start), err
	}
	body, err := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	return resp.StatusCode, body, time.Since(start), err
}

type historyRequestLog struct {
	base    string
	client  *http.Client
	rows    []githubfake.RequestRecord
	last    int64
	dropped int64
}

func (l *historyRequestLog) start(ctx context.Context) error {
	var counts struct {
		Last *int64 `json:"last_request"`
	}
	if err := l.get(ctx, githubfake.CountsPath, &counts); err != nil {
		return err
	}
	if counts.Last == nil {
		return fmt.Errorf("the GitHub fake at %s names no last request of its log: it is a build before the request log", l.base)
	}
	l.last = *counts.Last
	return nil
}

func (l *historyRequestLog) sync(ctx context.Context) error {
	for {
		var page githubfake.RequestsAnswer
		if err := l.get(ctx, githubfake.RequestsPath+"?after="+strconv.FormatInt(l.last, 10), &page); err != nil {
			return err
		}
		l.dropped = max(l.dropped, page.Dropped)
		if len(page.Requests) == 0 {
			return nil
		}
		l.rows = append(l.rows, page.Requests...)
		l.last = page.Requests[len(page.Requests)-1].Seq
	}
}

func (l *historyRequestLog) get(ctx context.Context, path string, v any) error {
	body, err := getOK(ctx, l.client, l.base+path)
	if err != nil {
		return fmt.Errorf("the GitHub fake's request log: %w", err)
	}
	defer func() { _ = body.Close() }()
	if err := json.NewDecoder(body).Decode(v); err != nil {
		return fmt.Errorf("the GitHub fake's request log: %w", err)
	}
	return nil
}

type historyAnswerCheck struct {
	BlockID         string         `json:"block_id"`
	ComparedWith    []historyBasis `json:"compared_with"`
	ComparedNothing string         `json:"compared_nothing"`
	PassStands      struct {
		Answer   string `json:"answer"`
		Reason   string `json:"reason"`
		Subjects []struct {
			Basis  historyBasis `json:"basis"`
			Answer string       `json:"answer"`
			Reason string       `json:"reason"`
			CI     *struct {
				State string `json:"state"`
			} `json:"ci"`
		} `json:"subjects"`
	} `json:"pass_stands"`
	Results []struct {
		ID           string `json:"id"`
		CommitSHA    string `json:"commit_sha"`
		CommitStands *struct {
			Answer string        `json:"answer"`
			Basis  *historyBasis `json:"basis"`
			Reason string        `json:"reason"`
			Repo   string        `json:"repo"`
		} `json:"commit_stands"`
	} `json:"results"`
}

func projectResultsAnswer(body []byte) (historyRouteAnswer, error) {
	var answer struct {
		Checks *[]historyAnswerCheck `json:"checks"`
		Items  *[]historyAnswerCheck `json:"items"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return historyRouteAnswer{}, fmt.Errorf("the answer is no results read: %w", err)
	}
	blocks := answer.Checks
	if blocks == nil {
		blocks = answer.Items
	}
	if blocks == nil {
		return historyRouteAnswer{}, errors.New("the answer holds neither checks nor items")
	}
	out := historyRouteAnswer{Checks: make([]historyCheck, 0, len(*blocks))}
	for _, b := range *blocks {
		c := historyCheck{BlockID: b.BlockID, ComparedWith: b.ComparedWith, ComparedNothing: b.ComparedNothing,
			PassAnswer: b.PassStands.Answer, PassReason: b.PassStands.Reason}
		if c.ComparedWith == nil {
			c.ComparedWith = []historyBasis{}
		}
		for _, s := range b.PassStands.Subjects {
			subject := historySubject{Basis: s.Basis, Answer: s.Answer, Reason: s.Reason}
			if s.CI != nil {
				subject.CIState = s.CI.State
			}
			c.Subjects = append(c.Subjects, subject)
		}
		for _, r := range b.Results {
			standing := historyStanding{ID: r.ID, Commit: r.CommitSHA}
			if r.CommitStands != nil {
				standing.Answer, standing.Basis, standing.Reason, standing.Repo = r.CommitStands.Answer, r.CommitStands.Basis, r.CommitStands.Reason, r.CommitStands.Repo
			}
			c.Results = append(c.Results, standing)
		}
		out.Checks = append(out.Checks, c)
	}
	return out, nil
}

func notKnownOf(a historyRouteAnswer) (int, []string) {
	var reasons []string
	for _, c := range a.Checks {
		if c.PassAnswer == historyAnswerUnknown {
			reasons = append(reasons, fmt.Sprintf("check %s: pass_stands unknown (%s)", c.BlockID, c.PassReason))
		}
		if c.ComparedNothing == historyComparedReadFailed || c.ComparedNothing == historyComparedUnreadable {
			reasons = append(reasons, fmt.Sprintf("check %s: compared_nothing %s", c.BlockID, c.ComparedNothing))
		}
		for _, s := range c.Subjects {
			if s.Answer == historyAnswerUnknown {
				reasons = append(reasons, fmt.Sprintf("check %s: subject %s unknown (%s)", c.BlockID, s.Basis.Commit, s.Reason))
			}
			if s.CIState == historyCIUnread {
				reasons = append(reasons, fmt.Sprintf("check %s: subject %s CI unread", c.BlockID, s.Basis.Commit))
			}
		}
		for _, r := range c.Results {
			if r.Answer == historyAnswerUnknown {
				reasons = append(reasons, fmt.Sprintf("check %s: result %s at %s unknown (%s)", c.BlockID, r.ID, r.Commit, r.Reason))
			}
		}
	}
	return len(reasons), reasons
}

func readHistoryUnread(ctx context.Context, pg, label string) (historyUnreadRecord, error) {
	conn, err := pgx.Connect(ctx, pg)
	if err != nil {
		return historyUnreadRecord{}, fmt.Errorf("connect to the copy's database: %w", err)
	}
	defer func() { _ = conn.Close(ctx) }()
	rec := historyUnreadRecord{Label: label, At: time.Now().UTC(), FailedBy: map[string][]string{}}
	rows, err := conn.Query(ctx, `select table_name from information_schema.columns
		where table_schema = current_schema() and column_name = 'failed_by' and table_name = any($1)`, historyUnreadTables)
	if err != nil {
		return rec, fmt.Errorf("find the unread facts' tables: %w", err)
	}
	held, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return rec, fmt.Errorf("find the unread facts' tables: %w", err)
	}
	for _, table := range historyUnreadTables {
		if !slices.Contains(held, table) {
			rec.Absent = append(rec.Absent, table)
			continue
		}
		rows, err := conn.Query(ctx, `select distinct failed_by::text from `+pgx.Identifier{table}.Sanitize()+` where failed_by is not null order by 1`)
		if err != nil {
			return rec, fmt.Errorf("read %s's failed_by: %w", table, err)
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return rec, fmt.Errorf("read %s's failed_by: %w", table, err)
		}
		rec.FailedBy[table] = append([]string{}, ids...)
	}
	return rec, nil
}

func historyCountReads(reads []historyRead, keep func(historyRead) bool) int {
	n := 0
	for _, r := range reads {
		if keep(r) {
			n++
		}
	}
	return n
}

func historySumNotKnown(reads []historyRead) int {
	n := 0
	for _, r := range reads {
		n += r.NotKnown
	}
	return n
}
