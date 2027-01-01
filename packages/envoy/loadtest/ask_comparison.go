package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math/rand/v2"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	askComparisonHead    = "head"
	askComparisonBase    = "base"
	askComparisonControl = "control"
)

var askComparisonSides = []string{askComparisonHead, askComparisonBase, askComparisonControl}

const askComparisonSession = "loadgen-ask-comparison-"

const (
	askComparisonReadEvery = 500 * time.Millisecond
	askComparisonLimit     = 15 * time.Second
	askComparisonSettle    = 30 * time.Second
	askComparisonQuietWait = 15 * time.Minute
	askComparisonBusyReads = 6
)

const askComparisonSynopsis = "(ready | block | report <block.json>...) [flags]"

const askComparisonHelp = `ready waits until a database is quiet, checks that a comparison can find its answered questions and
that a server would find no vector to make, and writes how many questions and open issues it holds.
block asks questions of one Dispatch at a steady rate and writes what they cost to a file. At the
head it compares each question with the answered ones first, as dispatch ask does. To the merge base
and to the negative control it sends the same creates alone.
A block begins once at most 6 of the last 30 reads, one a second, and none of the last 5, see a
statement active: a backlog holds it, and a server's periodic work does not. ready wants 30 reads in
a row that see none, since it says whether a database may be kept.
report puts the blocks of each side together, prints them, and judges them.
Each of the three describes its flags with -h.

Exit 1: the measurement failed. Exit 2: the arguments are wrong. Exit 3: -judge found a time or a
share outside its bound.`

const askComparisonUsage = "usage: loadgen ask-comparison " + askComparisonSynopsis + "\n\n" + askComparisonHelp + "\n"

func runAskComparisonCommand(args []string) error {
	if err := flaglessHelp("ask-comparison", args); err != nil {
		return err
	}
	return commandExit(runAskComparison(args, os.Stdout, os.Stderr))
}

func runAskComparison(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
		defer stop()
		clocks := askComparisonClocks{run: clock.Real(), question: clock.Real}
		switch args[0] {
		case "ready":
			opts, code := askComparisonReadyArgs(args[1:], stdout, stderr)
			if code >= 0 {
				return code
			}
			return runAskComparisonReady(ctx, opts, clocks, stdout, stderr)
		case "block":
			opts, code := askComparisonBlockArgs(args[1:], stdout, stderr)
			if code >= 0 {
				return code
			}
			return runAskComparisonBlock(ctx, opts, clocks, stdout, stderr)
		case "report":
			return runAskComparisonReport(args[1:], stdout, stderr)
		}
	}
	_, _ = fmt.Fprint(stderr, askComparisonUsage)
	return 2
}

func askComparisonFlagsUsage(fs *flag.FlagSet) func() {
	return func() {
		_, _ = fmt.Fprint(fs.Output(), askComparisonUsage, "\nflags of ", fs.Name(), ":\n")
		fs.PrintDefaults()
	}
}

func showAskComparisonHelp(fs *flag.FlagSet, stdout io.Writer) int {
	fs.SetOutput(stdout)
	fs.Usage()
	return 0
}

type askComparisonOptions struct {
	side, build         string
	creates, ofSide     int
	rate                float64
	pair                int
	url, pg, token, log string
	embedder            string
	modelURL            string
	quietWait           time.Duration
	out                 string
}

func (opts *askComparisonOptions) databaseFlags(fs *flag.FlagSet, stderr io.Writer) (pgFile *string) {
	fs.SetOutput(stderr)
	fs.Usage = askComparisonFlagsUsage(fs)
	fs.StringVar(&opts.embedder, "embedder", "", "the identity of the embedder that Dispatch runs with, azure:<endpoint host>/<deployment>")
	fs.DurationVar(&opts.quietWait, "quiet-wait", askComparisonQuietWait, "the most the command waits for the database to be quiet")
	fs.StringVar(&opts.out, "out", "", "the file that the result is written to as JSON")
	return fs.String("pg-file", "", "file holding the direct Postgres URL of the database Dispatch serves")
}

func (opts *askComparisonOptions) checkDatabaseFlags(fs *flag.FlagSet) error {
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case opts.embedder == "" || opts.out == "":
		return errors.New("-embedder and -out are required")
	case opts.quietWait < quietFirstReads*quietEvery:
		return fmt.Errorf("-quiet-wait %s is shorter than the %d reads %s apart that find the database quiet", opts.quietWait, quietFirstReads, quietEvery)
	}
	return nil
}

func askComparisonReadyArgs(args []string, stdout, stderr io.Writer) (opts askComparisonOptions, code int) {
	fs := flag.NewFlagSet("ask-comparison ready", flag.ContinueOnError)
	pgFile := opts.databaseFlags(fs, stderr)
	err := parseArgs(fs, args)
	if errors.Is(err, flag.ErrHelp) {
		return opts, showAskComparisonHelp(fs, stdout)
	}
	if err == nil {
		err = opts.checkDatabaseFlags(fs)
	}
	if err == nil {
		err = readRequiredCredentials(credentialFile{"-pg", "-pg-file", *pgFile, &opts.pg})
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "loadgen ask-comparison ready: %v\n", err)
		return opts, 2
	}
	return opts, -1
}

func askComparisonBlockArgs(args []string, stdout, stderr io.Writer) (opts askComparisonOptions, code int) {
	fs := flag.NewFlagSet("ask-comparison block", flag.ContinueOnError)
	pgFile := opts.databaseFlags(fs, stderr)
	fs.StringVar(&opts.side, "side", "", "whose creates these are: "+strings.Join(askComparisonSides, ", ")+"; only the head compares each question first")
	fs.StringVar(&opts.build, "build", "", "the commit that the Dispatch was built from, for the report")
	fs.IntVar(&opts.creates, "creates", 0, "how many questions the block asks, at most one for each open issue of the largest project")
	fs.IntVar(&opts.ofSide, "of", 0, "how many questions all blocks of the side ask together; the shares of late questions and of missing rows are judged against it (default -creates)")
	fs.Float64Var(&opts.rate, "rate", 0, "questions a minute")
	fs.IntVar(&opts.pair, "pair", 1, "the block's number on its side; blocks of the same number ask on the same issues")
	fs.StringVar(&opts.url, "url", "", "Dispatch's base URL on this machine's loopback")
	tokenFile := fs.String("token-file", "", "file holding the agent bearer the questions are asked with")
	fs.StringVar(&opts.log, "log", "", "the log of the Dispatch that serves this block and no other")
	fs.StringVar(&opts.modelURL, "model-url", "", "the base URL of loadgen stub-model, which counts the verdicts that name a question; the head needs it")
	refuse := func(err error) (askComparisonOptions, int) {
		_, _ = fmt.Fprintf(stderr, "loadgen ask-comparison block: %v\n", err)
		return opts, 2
	}
	if err := parseArgs(fs, args); errors.Is(err, flag.ErrHelp) {
		return opts, showAskComparisonHelp(fs, stdout)
	} else if err != nil {
		return refuse(err)
	}
	if opts.ofSide == 0 {
		opts.ofSide = opts.creates
	}
	if err := opts.checkDatabaseFlags(fs); err != nil {
		return refuse(err)
	}
	switch {
	case !slices.Contains(askComparisonSides, opts.side):
		return refuse(fmt.Errorf("-side must be one of %s, not %q", strings.Join(askComparisonSides, ", "), opts.side))
	case opts.creates <= 0 || opts.ofSide < opts.creates:
		return refuse(fmt.Errorf("-creates must be more than 0 and -of no less than it, not %d and %d", opts.creates, opts.ofSide))
	case !finite(opts.rate) || opts.rate <= 0:
		return refuse(fmt.Errorf("-rate must be more than 0 questions a minute, not %v", opts.rate))
	case opts.log == "":
		return refuse(errors.New("-log is required"))
	case opts.side == askComparisonHead && opts.modelURL == "":
		return refuse(errors.New("-model-url is required at the head: without the stand-in's count the share of refusals that came in time is not known"))
	}
	base, err := loopbackBase(opts.url)
	if err != nil {
		return refuse(err)
	}
	opts.url = base
	if err := readRequiredCredentials(
		credentialFile{"-pg", "-pg-file", *pgFile, &opts.pg},
		credentialFile{"-token", "-token-file", *tokenFile, &opts.token},
	); err != nil {
		return refuse(err)
	}
	return opts, -1
}

type askComparisonClocks struct {
	run      clock.Clock
	question func() clock.Clock
}

type askComparisonBlock struct {
	Side             string    `json:"side"`
	Build            string    `json:"build,omitempty"`
	Pair             int       `json:"pair"`
	RatePerMinute    float64   `json:"rate_per_minute"`
	Embedder         string    `json:"embedder"`
	Started          time.Time `json:"started"`
	ReachedPerMinute float64   `json:"reached_per_minute"`
	askComparisonSite
	askComparisonCosts
}

type askComparisonCosts struct {
	Asked          int            `json:"asked"`
	Created        int            `json:"created"`
	Late           int            `json:"late"`
	LatestMs       int64          `json:"latest_ms"`
	StartMs        []int64        `json:"start_ms,omitempty"`
	ReadMs         []int64        `json:"read_ms,omitempty"`
	CreateMs       []int64        `json:"create_ms"`
	CreateAloneMs  []int64        `json:"create_without_search_ms"`
	PoolWaits      int            `json:"creates_that_waited_for_a_connection"`
	NoRelatedCheck int            `json:"creates_without_a_related_check"`
	Compared       int            `json:"compared,omitempty"`
	NotMade        map[string]int `json:"not_made,omitempty"`
	Named          int            `json:"verdicts_that_named_a_question"`
	Refusals       int            `json:"refusals"`
	FailedRequests int            `json:"failed_requests"`
	Failures       []string       `json:"failures,omitempty"`
}

const askComparisonFailuresKept = 10

func (c *askComparisonCosts) fail(format string, args ...any) {
	if len(c.Failures) < askComparisonFailuresKept {
		c.Failures = append(c.Failures, fmt.Sprintf(format, args...))
	}
}

func (c *askComparisonCosts) failed(ofSide int) []string {
	why := slices.Clone(c.Failures)
	if c.FailedRequests > 0 {
		why = append(why, plural(c.FailedRequests, "request")+" failed")
	}
	if c.Created < c.Asked {
		why = append(why, fmt.Sprintf("%d of the %d questions asked for were created", c.Created, c.Asked))
	}
	if c.Late > 1 && c.Late*100 > ofSide {
		why = append(why, fmt.Sprintf("the driver did not keep its rate: %d questions started more than %s late, the latest by %d ms, and a side of %d may have %d",
			c.Late, lateTolerance, c.LatestMs, ofSide, max(1, ofSide/100)))
	}
	if c.NoRelatedCheck*1000 > ofSide {
		why = append(why, fmt.Sprintf("%s no row in related_checks, so only their whole time is known, and a side of %d may have %d",
			counted(c.NoRelatedCheck, "create has", "creates have"), ofSide, ofSide/1000))
	}
	return why
}

type askComparisonRun struct {
	askComparisonOptions
	clocks askComparisonClocks
	api    *api
	db     askComparisonDB
	out    io.Writer
}

func runAskComparisonBlock(ctx context.Context, opts askComparisonOptions, clocks askComparisonClocks, stdout, stderr io.Writer) int {
	block := askComparisonBlock{Side: opts.side, Build: opts.build, Pair: opts.pair, RatePerMinute: opts.rate, Embedder: opts.embedder}
	err := onAskComparisonDB(ctx, opts, clocks, stdout, func(run *askComparisonRun) error { return run.measure(ctx, &block) })
	if err == nil {
		err = writeAskComparisonFile(opts.out, block)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "loadgen ask-comparison block: %v\n", err)
		return 1
	}
	printAskComparisonSides(stdout, []askComparisonSide{sideOfAskComparison([]askComparisonBlock{block})})
	why := block.failed(opts.ofSide)
	for _, reason := range why {
		_, _ = fmt.Fprintf(stderr, "loadgen ask-comparison block: %s\n", reason)
	}
	if len(why) > 0 {
		return 1
	}
	return 0
}

func writeAskComparisonFile(path string, value any) error {
	encoded, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(encoded, '\n'), 0o644)
}

func runAskComparisonReady(ctx context.Context, opts askComparisonOptions, clocks askComparisonClocks, stdout, stderr io.Writer) int {
	var site askComparisonSite
	err := onAskComparisonDB(ctx, opts, clocks, stdout, func(run *askComparisonRun) (err error) {
		site, err = run.ready(ctx, 0, 0, "the check of the database")
		return err
	})
	if err == nil {
		err = writeAskComparisonFile(opts.out, site)
	}
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "loadgen ask-comparison ready: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(stdout, "%s has %d open issues, and %d of the %d answered questions; each of those has a vector of %s\n",
		site.Project, site.OpenIssues, site.AnsweredInProject, site.Answered, opts.embedder)
	return 0
}

func onAskComparisonDB(ctx context.Context, opts askComparisonOptions, clocks askComparisonClocks, out io.Writer, use func(*askComparisonRun) error) error {
	db, err := openAskComparisonDB(ctx, opts.pg)
	if err != nil {
		return err
	}
	defer closeContinuationConnection(db.conn)
	return use(&askComparisonRun{askComparisonOptions: opts, clocks: clocks, api: newAPI(opts.url, opts.token, 256), db: db, out: out})
}

func (r *askComparisonRun) ready(ctx context.Context, creates, busyReads int, phase string) (askComparisonSite, error) {
	site, err := r.db.site(ctx)
	if err != nil {
		return site, err
	}
	if creates > len(site.open) {
		return site, fmt.Errorf("a block of %d questions is larger than the %d open issues of %s, and each question of a block goes to an issue of its own",
			creates, len(site.open), site.Project)
	}
	gate := &quietGate{
		command: "ask-comparison", read: continuationDB{conn: r.db.conn}.active, now: r.clocks.run.Now, out: r.out, bound: r.quietWait, busyReads: busyReads,
		sleep: func(ctx context.Context, d time.Duration) bool { return r.clocks.run.Sleep(ctx, d) == nil },
	}
	if _, err := gate.wait(ctx, phase); err != nil {
		return site, err
	}
	return site, r.db.ready(ctx, r.embedder)
}

func (r *askComparisonRun) measure(ctx context.Context, block *askComparisonBlock) error {
	site, err := r.ready(ctx, r.creates, askComparisonBusyReads, "a block at the "+r.side)
	if err != nil {
		return err
	}
	block.askComparisonSite = site
	before, err := r.verdicts(ctx)
	if err != nil {
		return err
	}
	questions, err := r.askAll(ctx, site.open)
	if err != nil {
		return err
	}
	block.Started = questions[0].began.UTC()
	if span := questions[len(questions)-1].began.Sub(questions[0].began); span > 0 {
		block.ReachedPerMinute = float64(len(questions)-1) / span.Minutes()
	}
	if err := r.clocks.run.Sleep(ctx, askComparisonSettle); err != nil {
		return err
	}
	after, err := r.verdicts(ctx)
	if err != nil {
		return err
	}
	block.Named = int(after.Named - before.Named)
	return r.costs(ctx, questions, &block.askComparisonCosts)
}

func (r *askComparisonRun) verdicts(ctx context.Context) (stubModelTally, error) {
	if r.modelURL == "" {
		return stubModelTally{}, nil
	}
	return readStubModelTally(ctx, r.api.client, r.modelURL)
}

type askComparisonQuestion struct {
	issue, session string
	began          time.Time
	late           time.Duration
	comparison     string
	started        bool
	reads          int
	refused        bool
	notMade        string
	ask            string
	failures       []string
}

func (r *askComparisonRun) askAll(ctx context.Context, open []string) ([]askComparisonQuestion, error) {
	order := rand.New(rand.NewPCG(uint64(r.pair), 0)).Perm(len(open))
	questions := make([]askComparisonQuestion, r.creates)
	interval := time.Duration(float64(time.Minute) / r.rate)
	start := r.clocks.run.Now()
	var asking sync.WaitGroup
	defer asking.Wait()
	for at := range questions {
		due := start.Add(time.Duration(at) * interval)
		if err := r.clocks.run.Sleep(ctx, due.Sub(r.clocks.run.Now())); err != nil {
			return nil, err
		}
		q := &questions[at]
		q.issue, q.session = open[order[at]], fmt.Sprintf("%s%s-%d-%d", askComparisonSession, r.side, r.pair, at)
		q.began = r.clocks.run.Now()
		q.late = q.began.Sub(due)
		body := askComparisonBody(r.side, r.pair, at)
		body["actor"] = sessionActor(q.session)
		reads := r.clocks.question()
		asking.Go(func() { r.ask(ctx, reads, q, body) })
	}
	asking.Wait()
	return questions, ctx.Err()
}

func (r *askComparisonRun) ask(ctx context.Context, reads clock.Clock, q *askComparisonQuestion, body map[string]any) {
	if r.side == askComparisonHead {
		maps.Copy(body, r.compare(ctx, reads, q, body))
	}
	path := "/api/v2/issues/" + url.PathEscape(q.issue) + "/asks"
	answer := r.api.call(ctx, http.MethodPost, path, who{}, body)
	var created struct {
		ID         string `json:"id"`
		Comparison *struct {
			Outcome string `json:"outcome"`
			Reason  string `json:"reason"`
		} `json:"comparison"`
	}
	if err := decodeAskComparison(answer, &created); err != nil {
		q.failures = append(q.failures, fmt.Sprintf("POST %s: %v", path, err))
		return
	}
	switch {
	case created.ID == "":
		q.failures = append(q.failures, fmt.Sprintf("POST %s: the answer names no ask", path))
		return
	case r.side == askComparisonHead && created.Comparison == nil:
		q.failures = append(q.failures, fmt.Sprintf("POST %s: the answer says nothing of the comparison it was sent", path))
	case r.side == askComparisonHead && !q.refused && created.Comparison.Outcome == "not_made":
		q.notMade = created.Comparison.Reason
	}
	q.ask = created.ID
}

type askComparisonState struct {
	State  string `json:"state"`
	Reason string `json:"reason"`
}

const askComparisonRunning = "running"

func (r *askComparisonRun) compare(ctx context.Context, reads clock.Clock, q *askComparisonQuestion, body map[string]any) map[string]any {
	q.comparison = uuid.NewString()
	limit := reads.Now().Add(askComparisonLimit)
	errCut := errors.New("no answer within " + askComparisonLimit.String() + " of the start")
	call := func(method, path string, payload any) (askComparisonState, error) {
		callCtx, cancel := context.WithTimeout(ctx, limit.Sub(reads.Now()))
		defer cancel()
		var state askComparisonState
		err := decodeAskComparison(r.api.call(callCtx, method, path, who{}, payload), &state)
		switch {
		case errors.Is(callCtx.Err(), context.DeadlineExceeded):
			return state, errCut
		case err != nil:
			return state, fmt.Errorf("%s %s: %w", method, path, err)
		case !slices.Contains([]string{askComparisonRunning, "clear", "not_made", "repeat"}, state.State):
			return state, fmt.Errorf("%s %s: the answer's state is %q", method, path, state.State)
		}
		return state, nil
	}
	start := maps.Clone(body)
	start["id"] = q.comparison
	fields := map[string]any{"comparison": q.comparison}
	state, err := call(http.MethodPost, "/api/v2/issues/"+url.PathEscape(q.issue)+"/ask-comparisons", start)
	if err != nil {
		q.failures = append(q.failures, "the start of a comparison: "+err.Error())
		return fields
	}
	q.started = true
	for state.State == askComparisonRunning {
		if reads.Sleep(ctx, min(askComparisonReadEvery, limit.Sub(reads.Now()))) != nil || !reads.Now().Before(limit) {
			return fields
		}
		state, err = call(http.MethodGet, "/api/v2/ask-comparisons/"+q.comparison+"?session="+url.QueryEscape(q.session), nil)
		if errors.Is(err, errCut) {
			q.reads++
			return fields
		}
		if err != nil {
			q.failures = append(q.failures, "the read of a comparison: "+err.Error())
			fields["unread"] = true
			return fields
		}
		q.reads++
	}
	if state.State == "repeat" {
		q.refused = true
		fields["force"] = true
	}
	return fields
}

func decodeAskComparison(answer callResult, into any) error {
	switch {
	case answer.err != nil:
		return answer.err
	case !answer.ok():
		return fmt.Errorf("HTTP %d %s", answer.status, answer.code)
	}
	return json.Unmarshal(answer.body, into)
}

func (r *askComparisonRun) costs(ctx context.Context, questions []askComparisonQuestion, costs *askComparisonCosts) error {
	costs.Asked = r.creates
	costs.NotMade = map[string]int{}
	var asks []string
	starts, reads := 0, 0
	for _, q := range questions {
		if q.late > lateTolerance {
			costs.Late++
		}
		costs.LatestMs = max(costs.LatestMs, q.late.Milliseconds())
		costs.FailedRequests += len(q.failures)
		for _, failure := range q.failures {
			costs.fail("%s", failure)
		}
		reads += q.reads
		if q.started {
			starts++
		}
		if q.refused {
			costs.Refusals++
		}
		if q.notMade != "" {
			costs.NotMade[q.notMade]++
		}
		if q.ask != "" {
			asks = append(asks, q.ask)
		}
	}
	costs.Created = len(asks)
	if r.side == askComparisonHead {
		costs.Compared = len(asks)
	}
	searched, err := r.db.relatedChecks(ctx, asks)
	if err != nil {
		return err
	}
	lines, err := readAskComparisonLog(r.log, questions)
	if err != nil {
		return err
	}
	unlogged := 0
	for _, q := range questions {
		if q.ask == "" {
			continue
		}
		line, logged := lines.creates[q.issue]
		if !logged {
			unlogged++
			continue
		}
		costs.CreateMs = append(costs.CreateMs, line.elapsedMs)
		if line.dbWaitMs >= poolWaitMs {
			costs.PoolWaits++
		}
		if took, held := searched[q.ask]; held {
			costs.CreateAloneMs = append(costs.CreateAloneMs, max(line.elapsedMs-took, 0))
		} else {
			costs.CreateAloneMs = append(costs.CreateAloneMs, line.elapsedMs)
			costs.NoRelatedCheck++
		}
	}
	costs.StartMs, costs.ReadMs = lines.starts, lines.reads
	for _, sent := range []struct {
		what         string
		sent, logged int
	}{{"create", len(asks), len(asks) - unlogged}, {"start", starts, len(lines.starts)}, {"read", reads, len(lines.reads)}} {
		if sent.logged < sent.sent {
			costs.fail("%s holds the lines of %d %ss, and %d were sent", r.log, sent.logged, sent.what, sent.sent)
		}
	}
	return nil
}

type askComparisonLog struct {
	creates       map[string]requestLine
	starts, reads []int64
}

func readAskComparisonLog(path string, questions []askComparisonQuestion) (askComparisonLog, error) {
	lines := askComparisonLog{creates: map[string]requestLine{}}
	creates, starts, reads := map[string]string{}, map[string]bool{}, map[string]bool{}
	for _, q := range questions {
		issue := "/api/v2/issues/" + url.PathEscape(q.issue)
		creates[issue+"/asks"] = q.issue
		if q.comparison != "" {
			starts[issue+"/ask-comparisons"] = true
			reads["/api/v2/ask-comparisons/"+q.comparison] = true
		}
	}
	file, err := os.Open(path)
	if err != nil {
		return lines, err
	}
	defer func() { _ = file.Close() }()
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 1<<16), 1<<22)
	for scanner.Scan() {
		if !isRequestLine(scanner.Text()) {
			continue
		}
		line, err := parseRequestLine(scanner.Text())
		if err != nil {
			continue
		}
		answered := line.status/100 == 2
		if line.method == http.MethodGet && reads[line.path] && (answered || line.status == accesslog.StatusClientClosed) {
			lines.reads = append(lines.reads, line.elapsedMs)
			continue
		}
		if !answered || line.aborted {
			continue
		}
		issue, create := creates[line.path]
		switch {
		case line.method == http.MethodPost && create:
			if _, held := lines.creates[issue]; held {
				return lines, fmt.Errorf("%s holds two creates on %s: give each block a Dispatch, and a log, of its own", path, issue)
			}
			lines.creates[issue] = line
		case line.method == http.MethodPost && starts[line.path]:
			lines.starts = append(lines.starts, line.elapsedMs)
		}
	}
	return lines, scanner.Err()
}

var askComparisonWords = struct{ things, acts, times, places []string }{
	things: []string{"the nightly export", "the billing report", "the staging cluster", "the search index", "the release notes", "the upload queue", "the audit log", "the sample archive"},
	acts:   []string{"move to the new format", "keep its old name", "run once more", "wait for the next release", "drop the oldest rows", "send a mail at each failure", "read from the replica", "lose its second copy"},
	times:  []string{"before the freeze", "in the first week", "after the migration", "while the queue is short", "at the end of the quarter", "as soon as the tests pass"},
	places: []string{"in the north region", "on the shared runners", "for the small projects", "in the public documents", "on the test account", "for every reader"},
}

func askComparisonBody(side string, pair, at int) map[string]any {
	random := rand.New(rand.NewPCG(uint64(pair)<<8|uint64(slices.Index(askComparisonSides, side)), uint64(at)))
	pick := func(words []string) string { return words[random.IntN(len(words))] }
	w := askComparisonWords
	question := fmt.Sprintf("Should %s %s %s, %s? Batch %d of %d has both forms today, and %s would have to %s. If nobody decides, %s stays as it is %s.",
		pick(w.things), pick(w.acts), pick(w.times), pick(w.places), at+1, pair, pick(w.things), pick(w.acts), pick(w.things), pick(w.times))
	options := []model.AskOption{{Label: "Yes, " + pick(w.times), Description: "Then we " + pick(w.acts) + "."}, {Label: "No, leave it"}}
	return map[string]any{"question": question, "options": options, "urgency": "med"}
}
