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
	historyUnreadFile      = "results-history-unread.json"
)

const (
	historyAnswerUnknown      = "unknown"
	historyAnswerNo           = "no"
	historyAnswerOtherCommit  = "other_commit"
	historyAnswerAtBasis      = "at_basis"
	historyCIUnread           = "unread"
	historyComparedReadFailed = "read_failed"
	historyComparedUnreadable = "repository_unreadable"
)

var historyRoutes = []string{historyRouteV1, historyRouteV2}

var historyDependencies = []string{
	githubfake.DependencyCI, githubfake.DependencyCommitPulls, githubfake.DependencyDefaultBranch,
	githubfake.DependencyMergeState, githubfake.DependencyCommitMessages, githubfake.DependencyOnBranch,
	githubfake.DependencyFixedComparison, githubfake.DependencyToken, githubfake.DependencyOther,
}

var historyUnreadTables = []string{"commit_holds_unread", "branch_commit_reads", "repository_default_branches", "commit_pull_coverage"}

// historyUnreadRecord is what results-history-capture -pg-file writes beside its answers
// (results-history-unread.json): each table of unread facts the copy holds with a failed_by
// column, and the distinct log ids its rows' failed_by name; a table the copy does not hold, or
// holds without that column, is listed absent.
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
		"-plan <plan> -url <dispatch url> -token-file <file> -label before|head|main [-fake <url>] [-concurrency 1] [-pg-file <file>] -out results-history-answers-<label>.json",
		"Reads GET /api/v1/issues/{key}/results and GET /api/v2/issues/{key}/checks once for each capture issue of\n"+
			"the plan, each with the User-Agent "+historyUserAgentPrefix+"capture-<label>/<read id>, which names the read's\n"+
			"access line, and writes each answer cut to its merge-hold, on-branch, commit-message and CI answers,\n"+
			"with each read's status, time and not-known items. With -fake and -concurrency 1 each read also records\n"+
			"the fake's requests by dependency while it was in flight. With -pg-file it writes, beside -out,\n"+
			historyUnreadFile+": the log ids each table of unread facts names in failed_by.")
	planPath := fs.String("plan", "", "loadgen results-history-plan's plan, whose capture issues are read (required)")
	dispatchURL := fs.String("url", "", "the copy's Dispatch (required)")
	tokenFile := fs.String("token-file", "", "file holding a personal token of the copy, the bearer of each read (required; never printed)")
	label := fs.String("label", "", "the capture: before (before the window's first move), head (after the window) or main (main's build against the same store and fake) (required)")
	fakeURL := fs.String("fake", "", "the GitHub fake, whose counts by dependency are read around each read when -concurrency is 1")
	concurrency := fs.Int("concurrency", 1, "reads in flight at once, 1 or more")
	pgFile := fs.String("pg-file", "", "file holding the copy's Postgres URL, whose unread facts' failed_by are written to "+historyUnreadFile)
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
	plan, _, err := readStepFile[resultsHistoryPlan](*planPath, "results history plan", "a results history plan", false)
	if err != nil {
		return err
	}
	ctx := context.Background()
	c := historyCapture{
		base: strings.TrimRight(*dispatchURL, "/"), token: token, label: *label, fake: strings.TrimRight(*fakeURL, "/"),
		concurrency: *concurrency, client: &http.Client{Timeout: historyReadTimeout}, lg: newLogger("results-history-capture"),
	}
	answers, err := c.capture(ctx, plan.Issues)
	if err != nil {
		return err
	}
	if err := writeIndentedJSON(*out, answers); err != nil {
		return err
	}
	c.lg.Printf("wrote %s: %d issues, %d reads, %d answered 200, %d not-known items", *out, len(answers.Issues), len(answers.Reads),
		historyCountReads(answers.Reads, func(r historyRead) bool { return r.Status == http.StatusOK }), historySumNotKnown(answers.Reads))
	if pg == "" {
		return nil
	}
	unread, err := readHistoryUnread(ctx, pg, *label)
	if err != nil {
		return err
	}
	dst := filepath.Join(filepath.Dir(*out), historyUnreadFile)
	if err := writeIndentedJSON(dst, unread); err != nil {
		return err
	}
	c.lg.Printf("wrote %s: %d tables read, %d absent", dst, len(unread.FailedBy), len(unread.Absent))
	return nil
}

type historyCapture struct {
	base, token, label, fake string
	concurrency              int
	client                   *http.Client
	lg                       *log.Logger
}

type historyCaptureJob struct {
	issue int
	route string
	read  historyRead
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
	var spanBefore *githubFakeTally
	if c.fake != "" {
		tally, err := c.fakeTally(ctx)
		if err != nil {
			return answers, err
		}
		spanBefore = &tally
	}
	byDependency := c.fake != "" && c.concurrency == 1
	answered := make([]historyRouteAnswer, len(jobs))
	next := make(chan int)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	for range c.concurrency {
		wg.Go(func() {
			for i := range next {
				answer, err := c.read(ctx, &jobs[i].read, byDependency)
				if err != nil {
					mu.Lock()
					if firstErr == nil {
						firstErr = err
					}
					mu.Unlock()
				}
				answered[i] = answer
			}
		})
	}
	for i := range jobs {
		next <- i
	}
	close(next)
	wg.Wait()
	if firstErr != nil {
		return answers, firstErr
	}
	for i, job := range jobs {
		answers.Issues[job.issue].Routes[job.route] = answered[i]
		answers.Reads = append(answers.Reads, job.read)
	}
	if spanBefore != nil {
		after, err := c.fakeTally(ctx)
		if err != nil {
			return answers, err
		}
		answers.Fake = after.requestsSince(*spanBefore)
	}
	return answers, nil
}

func (c historyCapture) read(ctx context.Context, r *historyRead, byDependency bool) (historyRouteAnswer, error) {
	var before githubFakeTally
	if byDependency {
		var err error
		if before, err = c.fakeTally(ctx); err != nil {
			return historyRouteAnswer{}, err
		}
	}
	r.At = time.Now().UTC()
	status, body, elapsed, err := getHistoryRoute(ctx, c.client, c.base, c.token, r.Route, r.Issue, historyUserAgent(historyCaptureClass(c.label), r.ID))
	r.ElapsedMS = float64(elapsed.Microseconds()) / 1000
	r.Status = status
	answer := historyRouteAnswer{Status: status, Checks: []historyCheck{}}
	switch {
	case err != nil:
		r.Reasons = []string{"the read did not answer: " + err.Error()}
	case status != http.StatusOK:
		r.Reasons = []string{fmt.Sprintf("the read answered %d: %s", status, trunc(body))}
	default:
		projected, perr := projectResultsAnswer(body)
		if perr != nil {
			r.Reasons = []string{perr.Error()}
			break
		}
		projected.Status = status
		answer = projected
		r.NotKnown, r.Reasons = notKnownOf(answer)
	}
	if byDependency {
		after, err := c.fakeTally(ctx)
		if err != nil {
			return answer, err
		}
		r.Fake = after.dependenciesSince(before)
	}
	return answer, nil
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

// githubFakeTally is what the capture reads of the fake's counts: its requests by route class
// and token class, and by dependency.
type githubFakeTally struct {
	requests     map[string]map[string]int
	dependencies map[string]int
}

func (c historyCapture) fakeTally(ctx context.Context) (githubFakeTally, error) {
	body, err := getOK(ctx, c.client, c.fake+githubfake.CountsPath)
	if err != nil {
		return githubFakeTally{}, fmt.Errorf("the GitHub fake's counts: %w", err)
	}
	defer func() { _ = body.Close() }()
	var counts struct {
		Requests     map[string]map[string]int `json:"requests"`
		Dependencies map[string]int            `json:"dependencies"`
	}
	if err := json.NewDecoder(body).Decode(&counts); err != nil {
		return githubFakeTally{}, fmt.Errorf("the GitHub fake's counts: %w", err)
	}
	if counts.Dependencies == nil {
		return githubFakeTally{}, fmt.Errorf("the GitHub fake at %s counts no request by dependency: it is a build before results histories", c.fake)
	}
	return githubFakeTally{requests: counts.Requests, dependencies: counts.Dependencies}, nil
}

func (t githubFakeTally) dependenciesSince(before githubFakeTally) map[string]int {
	out := make(map[string]int, len(historyDependencies))
	for _, d := range historyDependencies {
		out[d] = t.dependencies[d] - before.dependencies[d]
	}
	return out
}

func (t githubFakeTally) requestsSince(before githubFakeTally) map[string]map[string]int {
	out := map[string]map[string]int{}
	for class, byToken := range t.requests {
		for token, n := range byToken {
			if d := n - before.requests[class][token]; d != 0 {
				if out[class] == nil {
					out[class] = map[string]int{}
				}
				out[class][token] = d
			}
		}
	}
	return out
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

// projectResultsAnswer cuts the body of a 200 answer of either results route (v1's checks, v2's
// page of items) to its historyChecks; the caller sets Status.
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

// notKnownOf counts the items of an answer that are not known, and names each: a pass, subject
// or result standing answered unknown, a CI read unread, and a check that compared nothing
// because a read failed or the repository is unreadable.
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
