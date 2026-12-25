package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/envoy/loadtest/githubfake"
)

const (
	historyResultTries     = 5
	historyRetryLongest    = 30 * time.Second
	historyRetryDefault    = time.Second
	historyDocumentWriters = 8
	historyNegativeControl = "Revert the change and watch the check fail."
)

type historyFakeClient struct {
	base   string
	client *http.Client
}

func newHistoryFakeClient(base string) historyFakeClient {
	return historyFakeClient{base: strings.TrimRight(base, "/"), client: &http.Client{Timeout: 5 * time.Minute}}
}

func (f historyFakeClient) post(ctx context.Context, path string, v any) error {
	body, err := json.Marshal(v)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.base+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("POST %s: %w", path, err)
	}
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
	_ = resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s answered %d: %s", path, resp.StatusCode, strings.TrimSpace(string(answer)))
	}
	return nil
}

func (f historyFakeClient) get(ctx context.Context, path string, v any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.base+path, nil)
	if err != nil {
		return err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	if err != nil {
		return fmt.Errorf("GET %s: %w", path, err)
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("GET %s answered %d: %s", path, resp.StatusCode, strings.TrimSpace(string(answer[:min(len(answer), 4096)])))
	}
	if err := json.Unmarshal(answer, v); err != nil {
		return fmt.Errorf("GET %s answered what is not its JSON: %w", path, err)
	}
	return nil
}

func (f historyFakeClient) header(ctx context.Context, path string) (http.Header, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, f.base+path, nil)
	if err != nil {
		return nil, err
	}
	resp, err := f.client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", path, err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return resp.Header, nil
}

func (f historyFakeClient) mergeGroup(ctx context.Context, told githubfake.MergeGroup) (githubfake.MergeGroupCommit, error) {
	body, err := json.Marshal(told)
	if err != nil {
		return githubfake.MergeGroupCommit{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.base+githubfake.MergeGroupsPath, bytes.NewReader(body))
	if err != nil {
		return githubfake.MergeGroupCommit{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := f.client.Do(req)
	if err != nil {
		return githubfake.MergeGroupCommit{}, fmt.Errorf("POST %s: %w", githubfake.MergeGroupsPath, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if err != nil {
		return githubfake.MergeGroupCommit{}, fmt.Errorf("POST %s: %w", githubfake.MergeGroupsPath, err)
	}
	if resp.StatusCode != http.StatusOK {
		return githubfake.MergeGroupCommit{}, fmt.Errorf("POST %s of %s#%d answered %d: %s", githubfake.MergeGroupsPath, told.Repository, told.Number,
			resp.StatusCode, strings.TrimSpace(string(answer)))
	}
	var commit githubfake.MergeGroupCommit
	if err := json.Unmarshal(answer, &commit); err != nil {
		return commit, fmt.Errorf("POST %s answered what is not a merge group's commit: %w", githubfake.MergeGroupsPath, err)
	}
	return commit, nil
}

func (f historyFakeClient) ciMadeAt(ctx context.Context) (time.Time, error) {
	var made struct {
		MadeAt time.Time `json:"made_at"`
	}
	if err := f.get(ctx, githubfake.CIMadePath, &made); err != nil {
		return time.Time{}, err
	}
	if made.MadeAt.IsZero() {
		return time.Time{}, fmt.Errorf("GET %s answered no made_at", githubfake.CIMadePath)
	}
	return made.MadeAt, nil
}

type historyDispatch struct {
	base, token string
	client      *http.Client
}

func newHistoryDispatch(base, token string) *historyDispatch {
	a := newAPI(base, token, 64)
	return &historyDispatch{base: a.base, token: token, client: a.client}
}

func (d *historyDispatch) do(ctx context.Context, method, path, userAgent string, body any) (int, http.Header, []byte, error) {
	var reader io.Reader
	if body != nil {
		payload, err := json.Marshal(body)
		if err != nil {
			return 0, nil, nil, err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, d.base+path, reader)
	if err != nil {
		return 0, nil, nil, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if userAgent != "" {
		req.Header.Set("User-Agent", userAgent)
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return 0, nil, nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, answer, err
}

func (d *historyDispatch) writeVerification(ctx context.Context, key, content string) string {
	status, _, _, err := d.do(ctx, http.MethodPost, "/api/v1/issues/"+url.PathEscape(key)+"/artifacts", "",
		map[string]any{"name": "verification.md", "content": content, "summary": "loadgen results-history: the checks the run writes results to"})
	if err != nil {
		return "error"
	}
	return strconv.Itoa(status)
}

func historyResultBody(r historyResult, checks historyChecks) map[string]any {
	body := map[string]any{"check": r.Check, "verdict": r.Verdict, "commit": r.Commit, "observed": "loadgen results-history: " + r.Kind}
	if r.Verdict == "fail" {
		body["failed"] = 1
	}
	if r.Check != checks.AfterMerge {
		body["negative_control"] = historyNegativeControl
	}
	return body
}

func historyRetryAfter(header http.Header) (time.Duration, string) {
	value := strings.TrimSpace(header.Get("Retry-After"))
	if seconds, err := strconv.Atoi(value); err == nil && seconds >= 0 {
		return min(time.Duration(seconds)*time.Second, historyRetryLongest), value
	}
	return historyRetryDefault, value
}

func historyRetries(status int, code string) bool {
	switch {
	case status == 0, status >= 500, status == http.StatusTooManyRequests:
		return true
	case status == http.StatusConflict:
		return code == "CHECK_CONTENDED" || code == "BLOCK_INDEX_OWED"
	}
	return false
}

func (d *historyDispatch) writeResult(ctx context.Context, r historyResult, checks historyChecks, now func() time.Time, sleep func(context.Context, time.Time) bool) historyWrite {
	w := historyWrite{Result: r, Tries: []historyTry{}}
	path := "/api/v1/issues/" + url.PathEscape(r.Issue) + "/results"
	body := historyResultBody(r, checks)
	for range historyResultTries {
		try := historyTry{At: now().UTC()}
		status, header, answer, err := d.do(ctx, http.MethodPost, path, "", body)
		try.Status = status
		wait := historyRetryDefault
		if err == nil && status/100 != 2 {
			try.Code = errorCode(answer)
			wait, try.RetryAfter = historyRetryAfter(header)
		}
		w.Tries = append(w.Tries, try)
		if err == nil && status/100 == 2 {
			w.Recorded = true
			break
		}
		if !historyRetries(status, try.Code) || !sleep(ctx, now().Add(wait)) {
			break
		}
	}
	return w
}

type historyPacer struct {
	mu    sync.Mutex
	next  time.Time
	every time.Duration
}

func newHistoryPacer(rate float64) *historyPacer {
	return &historyPacer{every: time.Duration(float64(time.Second) / rate)}
}

func (p *historyPacer) wait(ctx context.Context, sleep func(context.Context, time.Time) bool) bool {
	p.mu.Lock()
	now := time.Now()
	if p.next.Before(now) {
		p.next = now
	}
	at := p.next
	p.next = p.next.Add(p.every)
	p.mu.Unlock()
	return sleep(ctx, at)
}

type historyLane struct {
	count int
	build func(i int, sent time.Time) (historyDelivery, error)
}

type historyTally struct {
	mu         sync.Mutex
	deliveries map[string]historySent
	failures   []string
}

func (t *historyTally) add(event, answer string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	sent := t.deliveries[event]
	if sent.Answered == nil {
		sent.Answered = map[string]int{}
	}
	sent.Sent++
	sent.Answered[answer]++
	t.deliveries[event] = sent
}

func (t *historyTally) fail(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.failures) < 20 {
		t.failures = append(t.failures, err.Error())
	}
}

func historySendLanes(ctx context.Context, lanes []historyLane, poster webhookPoster, pacer *historyPacer, inflight int,
	sleep func(context.Context, time.Time) bool, tally *historyTally) {
	queue := make(chan historyLane)
	var wg sync.WaitGroup
	for range min(inflight, len(lanes)) {
		wg.Go(func() {
			for lane := range queue {
				for i := range lane.count {
					if !pacer.wait(ctx, sleep) {
						break
					}
					d, err := lane.build(i, time.Now().UTC())
					if err != nil {
						tally.add("unbuilt", "error")
						tally.fail(err)
						continue
					}
					answer, _ := poster.postBody(ctx, d.event, d.guid, d.body)
					tally.add(d.event, answer)
				}
			}
		})
	}
	for _, lane := range lanes {
		select {
		case queue <- lane:
		case <-ctx.Done():
		}
	}
	close(queue)
	wg.Wait()
}

type historyFeed struct {
	plan     resultsHistoryPlan
	idx      *historyIndex
	fake     historyFakeClient
	dispatch *historyDispatch
	poster   webhookPoster
	rate     float64
	inflight int
	sample   *githubfake.Sample
	now      func() time.Time
	sleep    func(context.Context, time.Time) bool
	lg       *log.Logger
}

func (f *historyFeed) ciLanes(made time.Time) ([]historyLane, error) {
	var lanes []historyLane
	for _, head := range f.plan.Prewindow.CIHeads {
		runs := f.sample.CheckRunCount(head.SHA)
		if runs == 0 {
			continue
		}
		pull, err := f.idx.pull(head.Repo, head.Number)
		if err != nil {
			return nil, err
		}
		defaultBranch := f.idx.defaults[head.Repo]
		var built []historyDelivery
		lanes = append(lanes, historyLane{count: runs + 2, build: func(i int, _ time.Time) (historyDelivery, error) {
			if built == nil {
				var err error
				if built, err = historyCIDeliveries(githubfake.HeadCIOf(f.sample, head.Repo, head.SHA, made), pull, defaultBranch); err != nil {
					return historyDelivery{}, err
				}
			}
			if i >= len(built) {
				return historyDelivery{}, fmt.Errorf("the CI of %s at %s holds %d deliveries, not %d", head.Repo, head.SHA, len(built), i+1)
			}
			return built[i], nil
		}})
	}
	return lanes, nil
}

func (f *historyFeed) eventLanes(events []historyEvent, phase string) []historyLane {
	byLane := map[string][]int{}
	var order []string
	for i, e := range events {
		key := e.lane()
		if _, ok := byLane[key]; !ok {
			order = append(order, key)
		}
		byLane[key] = append(byLane[key], i)
	}
	lanes := make([]historyLane, 0, len(order))
	for _, key := range order {
		indexes := byLane[key]
		lanes = append(lanes, historyLane{count: len(indexes), build: func(i int, sent time.Time) (historyDelivery, error) {
			return historyEventDelivery(f.idx, events[indexes[i]], phase, indexes[i], sent)
		}})
	}
	return lanes
}

func (f *historyFeed) writeDocuments(ctx context.Context) historySent {
	sent := historySent{Answered: map[string]int{}}
	var mu sync.Mutex
	queue := make(chan historyIssue)
	var wg sync.WaitGroup
	for range historyDocumentWriters {
		wg.Go(func() {
			for issue := range queue {
				answer := f.dispatch.writeVerification(ctx, issue.Key, historyVerificationOf(f.plan.Checks, issue.CI))
				mu.Lock()
				sent.Sent++
				sent.Answered[answer]++
				mu.Unlock()
				if answer != "201" && answer != "200" {
					f.lg.Printf("the Verification document of %s answered %s", issue.Key, answer)
				}
			}
		})
	}
	for _, issue := range f.plan.Issues {
		if issue.Document {
			queue <- issue
		}
	}
	close(queue)
	wg.Wait()
	return sent
}

func (f *historyFeed) written() ([]string, string) {
	if f.plan.Written == nil {
		return []string{}, cmp.Or(f.plan.WrittenWhy, "the plan holds no written left-out issue")
	}
	return []string{f.plan.Written.Key}, ""
}

func (f *historyFeed) prewindow(ctx context.Context, settle time.Duration) (historyFeedRecord, error) {
	rec := historyFeedRecord{Schema: resultsHistorySchema, Started: f.now().UTC(), Results: []historyWrite{}}
	rec.Written, rec.WrittenError = f.written()
	if err := f.fake.post(ctx, githubfake.HistoryPath, f.plan.History); err != nil {
		return rec, fmt.Errorf("tell the fake the history: %w", err)
	}
	rec.HistoryTold = len(f.plan.History.Repositories)
	for _, rule := range f.plan.Watches {
		if err := f.fake.post(ctx, githubfake.RulesPath, rule); err != nil {
			return rec, fmt.Errorf("arm the watch %s: %w", rule.ID, err)
		}
		rec.WatchesArmed++
	}
	made, err := f.fake.ciMadeAt(ctx)
	if err != nil {
		return rec, err
	}
	rec.CIMadeAt = made
	f.lg.Printf("told the fake the history of %d repositories, armed %d watches; every head's CI was made at %s", rec.HistoryTold, rec.WatchesArmed, made.Format(time.RFC3339))
	rec.Verifications = f.writeDocuments(ctx)
	f.lg.Printf("wrote the Verification document of %d issues: %v", rec.Verifications.Sent, rec.Verifications.Answered)
	tally := &historyTally{deliveries: map[string]historySent{}}
	pacer := newHistoryPacer(f.rate)
	ci, err := f.ciLanes(made)
	if err != nil {
		return rec, err
	}
	historySendLanes(ctx, ci, f.poster, pacer, f.inflight, f.sleep, tally)
	historySendLanes(ctx, f.eventLanes(f.plan.Prewindow.Events, "prewindow"), f.poster, pacer, f.inflight, f.sleep, tally)
	rec.Deliveries = tally.deliveries
	f.lg.Printf("posted the deliveries %v; settling %s", historySentSummary(rec.Deliveries), settle)
	if f.sleep(ctx, f.now().Add(settle)) {
		rec.Settled = settle
	}
	rec.Ended = f.now().UTC()
	if len(tally.failures) > 0 {
		return rec, fmt.Errorf("built no body for some deliveries the plan names: %s", strings.Join(tally.failures, "; "))
	}
	return rec, nil
}

func historySentSummary(sent map[string]historySent) string {
	var parts []string
	for _, event := range slices.Sorted(maps.Keys(sent)) {
		parts = append(parts, fmt.Sprintf("%s %d %v", event, sent[event].Sent, sent[event].Answered))
	}
	return strings.Join(parts, ", ")
}

func (f *historyFeed) results(ctx context.Context, rec *historyFeedRecord) {
	for _, r := range f.plan.Prewindow.Results {
		w := f.dispatch.writeResult(ctx, r, f.plan.Checks, f.now, f.sleep)
		rec.Results = append(rec.Results, w)
		if last := w.Tries[len(w.Tries)-1]; last.Status/100 != 2 {
			f.lg.Printf("the %s result on %s at %s answered %d %s after %d tries", r.Kind, r.Issue, r.Commit, last.Status, last.Code, len(w.Tries))
		}
	}
}

func readHistoryFeedRecord(path string) (historyFeedRecord, bool, error) {
	return readStepFile[historyFeedRecord](path, "results-history-feed record at -out", "loadgen results-history-feed's record", true)
}

func runResultsHistoryFeed(args []string) error {
	fs := newCommandFlagSet("results-history-feed", "-plan <plan> -fake <url> -listener <url> -secret-file <path> -url <dispatch> -token-file <path> [-rate 200] [-settle 60s] -out <record> | -results -plan <plan> -url <dispatch> -token-file <path> -out <record>",
		"Feeds Dispatch the history of loadgen results-history-plan's plan before the window: tells the GitHub fake the history and\n"+
			"arms its watches on the left-out heads, writes the Verification document of each chosen issue (a new version where the issue\n"+
			"holds one), posts each whole head's CI as the fake answers it (a completed check_run per run, the suite's check_suite and its\n"+
			"workflow_run of attempt 1; a head left to the fill gets none) and the fed heads' pull_request, merge_group and push events to\n"+
			"the listener, signed, at -rate with each branch's and each pull request's deliveries in order, and waits -settle. The record\n"+
			"keeps the key of the issue loadgen results-history-written wrote for the run, or why the plan holds none. With -results it\n"+
			"instead writes the results the plan records before the window, each retried after a refusal's Retry-After, and adds them to\n"+
			"the record at -out.")
	planPath := fs.String("plan", "", "loadgen results-history-plan's plan (required)")
	fakeURL := fs.String("fake", "", "the GitHub fake's base URL (required without -results)")
	listener := fs.String("listener", "", "the listener's GitHub route, http://<listener>/webhook/github (required without -results)")
	secretFile := fs.String("secret-file", "", "file holding the listener's GitHub webhook secret, with which each delivery is signed (required without -results)")
	dispatchURL := fs.String("url", "", "Dispatch's base URL (required)")
	tokenFile := fs.String("token-file", "", "file holding a Dispatch token that writes documents and results (required)")
	rate := fs.Float64("rate", 200, "deliveries a second")
	settle := fs.Duration("settle", time.Minute, "how long to wait after the last delivery")
	out := fs.String("out", "", "where the record is written; with -results, the record the first invocation wrote (required)")
	results := fs.Bool("results", false, "write the plan's results before the window, after the history fill, and add them to the record")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *planPath == "" || *dispatchURL == "" || *tokenFile == "" || *out == "":
		return errors.New("-plan, -url, -token-file and -out are required: the plan, Dispatch, its token and where the record is written")
	case !*results && (*fakeURL == "" || *listener == "" || *secretFile == ""):
		return errors.New("-fake, -listener and -secret-file are required without -results: the fake told the history, and the listener posted to")
	case *rate <= 0 || *rate != *rate:
		return fmt.Errorf("-rate must be above 0, not %g", *rate)
	case *settle < 0:
		return fmt.Errorf("-settle must be at least 0, not %s", *settle)
	}
	var token, secret string
	if err := readCredentials(credentialFile{"-token", "-token-file", *tokenFile, &token}, credentialFile{"-secret", "-secret-file", *secretFile, &secret}); err != nil {
		return err
	}
	plan, err := readResultsHistoryPlan(*planPath)
	if err != nil {
		return fmt.Errorf("-plan: %w", err)
	}
	sample, err := githubfake.DefaultSample()
	if err != nil {
		return err
	}
	f := &historyFeed{plan: plan, idx: newHistoryIndex(plan.History), fake: newHistoryFakeClient(*fakeURL), dispatch: newHistoryDispatch(*dispatchURL, token),
		poster: webhookPoster{client: &http.Client{Timeout: 30 * time.Second}, listener: *listener, secret: secret},
		rate:   *rate, inflight: webhookInflight, sample: sample, now: time.Now, sleep: sleepUntil, lg: newLogger("results-history-feed")}
	ctx := context.Background()
	if *results {
		rec, held, err := readHistoryFeedRecord(*out)
		if err != nil {
			return err
		}
		if !held {
			rec = historyFeedRecord{Schema: resultsHistorySchema, Started: time.Now().UTC()}
			rec.Written, rec.WrittenError = f.written()
		}
		f.results(ctx, &rec)
		if err := writeIndentedJSON(*out, rec); err != nil {
			return err
		}
		f.lg.Printf("wrote %d results before the window; %s holds them", len(plan.Prewindow.Results), *out)
		return nil
	}
	rec, err := f.prewindow(ctx, *settle)
	if werr := writeIndentedJSON(*out, rec); werr != nil {
		return errors.Join(err, werr)
	}
	if err != nil {
		return err
	}
	answered := 0
	for _, sent := range rec.Deliveries {
		for answer, n := range sent.Answered {
			if strings.HasPrefix(answer, "2") {
				answered += n
			}
		}
	}
	if len(rec.Deliveries) > 0 && answered == 0 {
		return fmt.Errorf("the listener answered none of the deliveries 2xx (%s): see its log", historySentSummary(rec.Deliveries))
	}
	return nil
}
