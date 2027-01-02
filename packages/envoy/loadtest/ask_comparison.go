package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	askComparisonHead    = "head"
	askComparisonBase    = "base"
	askComparisonControl = "control"
)

var askComparisonSides = []string{askComparisonHead, askComparisonBase, askComparisonControl}

const askComparisonSession = "loadgen-ask-comparison-"

const (
	askComparisonLimit     = 15500 * time.Millisecond
	askComparisonSettle    = 30 * time.Second
	askComparisonQuietWait = 15 * time.Minute
	askComparisonBusyReads = 6
)

const askComparisonSynopsis = "(ready | block | report <block.json>...) [flags]"

const askComparisonHelp = `ready waits until a database is quiet, checks that a comparison can find its answered questions and
that a server would find no vector to make, and writes how many questions and open issues it holds.
block asks questions of one Dispatch at random moments with the rate as their mean, the same moments
for the same block of each side, and writes what they cost to a file. At the head it first tries
each question with dry_run=true, which compares it with the answered ones and creates nothing, as
dispatch ask does. To the merge base and to the negative control it sends the same creates alone,
unless -try says that this build compares too.
A block begins once at most 6 of the last 30 reads, one a second, and none of the last 5, see a
statement active: a backlog holds it, and a server's periodic work does not. ready wants 30 reads in
a row that see none, and no graph of a project still to build, since it says whether a database may
be kept.
report puts the blocks of each side together, prints them, and judges them.
Each of the three describes its flags with -h.

Exit 1: the measurement failed. Exit 2: the arguments are wrong. Exit 3: -judge found a time or a
share outside its bound. Exit 5: the create lies within -margin of its bound over the merge base, so
more blocks must decide.`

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
	tries               bool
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
	fs.StringVar(&opts.side, "side", "", "whose creates these are: "+strings.Join(askComparisonSides, ", ")+"; the head tries each question first")
	fs.BoolVar(&opts.tries, "try", false, "try each question first at a side that is not the head too, for a build that compares questions itself")
	fs.StringVar(&opts.build, "build", "", "the commit that the Dispatch was built from, for the report")
	fs.IntVar(&opts.creates, "creates", 0, "how many questions the block asks, at most one for each open issue of the largest project")
	fs.IntVar(&opts.ofSide, "of", 0, "how many questions all blocks of the side ask together; the shares of late questions and of missing rows are judged against it (default -creates)")
	fs.Float64Var(&opts.rate, "rate", 0, "questions a minute, on average")
	fs.IntVar(&opts.pair, "pair", 1, "the block's number on its side; blocks of the same number ask on the same issues, at the same moments")
	fs.StringVar(&opts.url, "url", "", "Dispatch's base URL on this machine's loopback")
	tokenFile := fs.String("token-file", "", "file holding the agent bearer the questions are asked with")
	fs.StringVar(&opts.log, "log", "", "the log of the Dispatch that serves this block and no other")
	fs.StringVar(&opts.modelURL, "model-url", "", "the base URL of loadgen stub-model, which counts the verdicts that name a question; a side that tries its questions needs it")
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
	opts.tries = opts.tries || opts.side == askComparisonHead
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
	case opts.tries && opts.modelURL == "":
		return refuse(errors.New("-model-url is required where questions are tried: without the stand-in's count the share of refusals that came in time is not known"))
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
	TryMs          []int64        `json:"try_ms,omitempty"`
	TryEmbedMs     []int64        `json:"try_embed_ms,omitempty"`
	TrySearchMs    []int64        `json:"try_search_ms,omitempty"`
	TryModelMs     []int64        `json:"try_model_ms,omitempty"`
	TryOwnMs       []int64        `json:"try_own_ms,omitempty"`
	TrySearchRead  map[string]int `json:"try_search_read,omitempty"`
	Unanswered     int            `json:"tries_without_an_answer,omitempty"`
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
	busy := continuationDB{conn: r.db.conn}.active
	if creates == 0 {
		busy = r.db.busy
	}
	gate := &quietGate{
		command: "ask-comparison", read: busy, now: r.clocks.run.Now, out: r.out, bound: r.quietWait, busyReads: busyReads,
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
	tried          bool
	unanswered     bool
	refused        bool
	notMade        string
	ask            string
	failures       []string
}

func askComparisonStarts(pair, creates int, mean time.Duration) []time.Duration {
	random := rand.New(rand.NewPCG(uint64(pair), 1))
	gaps := make([]float64, creates)
	total := 0.0
	for at := 1; at < creates; at++ {
		gaps[at] = random.ExpFloat64()
		total += gaps[at]
	}
	starts := make([]time.Duration, creates)
	passed := 0.0
	for at := 1; at < creates; at++ {
		passed += gaps[at]
		starts[at] = time.Duration(passed / total * float64(creates-1) * float64(mean))
	}
	return starts
}

func (r *askComparisonRun) askAll(ctx context.Context, open []string) ([]askComparisonQuestion, error) {
	order := rand.New(rand.NewPCG(uint64(r.pair), 0)).Perm(len(open))
	questions := make([]askComparisonQuestion, r.creates)
	starts := askComparisonStarts(r.pair, r.creates, time.Duration(float64(time.Minute)/r.rate))
	began := r.clocks.run.Now()
	var asking sync.WaitGroup
	defer asking.Wait()
	for at := range questions {
		due := began.Add(starts[at])
		if err := r.clocks.run.Sleep(ctx, due.Sub(r.clocks.run.Now())); err != nil {
			return nil, err
		}
		q := &questions[at]
		q.issue, q.session = open[order[at]], fmt.Sprintf("%s%s-%d-%d", askComparisonSession, r.side, r.pair, at)
		q.began = r.clocks.run.Now()
		q.late = q.began.Sub(due)
		body := askComparisonBody(r.side, r.pair, at)
		body["actor"] = sessionActor(q.session)
		limit := r.clocks.question()
		asking.Go(func() { r.ask(ctx, limit, q, body) })
	}
	asking.Wait()
	return questions, ctx.Err()
}

func (r *askComparisonRun) ask(ctx context.Context, limit clock.Clock, q *askComparisonQuestion, body map[string]any) {
	path := "/api/v2/issues/" + url.PathEscape(q.issue) + "/asks"
	if r.tries {
		r.try(ctx, limit, q, path, body)
	}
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
	case r.tries && created.Comparison == nil:
		q.failures = append(q.failures, fmt.Sprintf("POST %s: the answer says nothing of the comparison it was sent", path))
	case r.tries && q.refused != (created.Comparison.Outcome == "forced"):
		q.failures = append(q.failures, fmt.Sprintf("POST %s: the outcome of its comparison is %q, and the try was refused: %t", path, created.Comparison.Outcome, q.refused))
	case r.tries && created.Comparison.Outcome == "not_made":
		q.notMade = created.Comparison.Reason
	}
	q.ask = created.ID
}

func (r *askComparisonRun) try(ctx context.Context, limit clock.Clock, q *askComparisonQuestion, path string, body map[string]any) {
	body["comparison"] = uuid.NewString()
	path += "?dry_run=true"
	ctx, cancel := limit.WithTimeout(ctx, askComparisonLimit)
	defer cancel()
	var answer struct {
		Outcome string `json:"outcome"`
	}
	err := decodeAskComparison(r.api.call(ctx, http.MethodPost, path, who{}, body), &answer)
	q.tried = true
	switch {
	case err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded):
		q.unanswered, body["unread"] = true, true
	case err != nil:
		body["unread"] = true
		q.failures = append(q.failures, fmt.Sprintf("POST %s: %v", path, err))
	case answer.Outcome == "refused":
		q.refused, body["force"] = true, true
	case answer.Outcome != "passed" && answer.Outcome != "not_made":
		q.failures = append(q.failures, fmt.Sprintf("POST %s: the answer's outcome is %q", path, answer.Outcome))
	}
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
	costs.NotMade, costs.TrySearchRead = map[string]int{}, map[string]int{}
	var asks []string
	tries := 0
	for _, q := range questions {
		if q.late > lateTolerance {
			costs.Late++
		}
		costs.LatestMs = max(costs.LatestMs, q.late.Milliseconds())
		costs.FailedRequests += len(q.failures)
		for _, failure := range q.failures {
			costs.fail("%s", failure)
		}
		if q.tried {
			tries++
		}
		if q.unanswered {
			costs.Unanswered++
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
	if r.tries {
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
	for _, line := range lines.tries {
		own := line.elapsedMs
		for _, step := range []struct {
			took  *int64
			times *[]int64
		}{{line.embedMs, &costs.TryEmbedMs}, {line.searchMs, &costs.TrySearchMs}, {line.modelMs, &costs.TryModelMs}} {
			if step.took != nil {
				*step.times = append(*step.times, *step.took)
				own -= *step.took
			}
		}
		if line.search != "" {
			costs.TrySearchRead[line.search]++
		}
		costs.TryMs = append(costs.TryMs, line.elapsedMs)
		costs.TryOwnMs = append(costs.TryOwnMs, max(own, 0))
	}
	for _, sent := range []struct {
		what         string
		sent, logged int
	}{{"creates", len(asks), len(asks) - unlogged}, {"tries", tries, len(lines.tries)}} {
		if sent.logged < sent.sent {
			costs.fail("%s holds the lines of %d %s, and %d were sent", r.log, sent.logged, sent.what, sent.sent)
		}
	}
	return nil
}

type askComparisonLog struct {
	creates map[string]requestLine
	tries   []requestLine
}

func readAskComparisonLog(path string, questions []askComparisonQuestion) (askComparisonLog, error) {
	lines := askComparisonLog{creates: map[string]requestLine{}}
	asked := map[string]string{}
	for _, q := range questions {
		asked["/api/v2/issues/"+url.PathEscape(q.issue)+"/asks"] = q.issue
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
		issue, ours := asked[line.path]
		answered := line.status/100 == 2
		switch {
		case !ours || line.method != http.MethodPost:
		case line.dryRun && (answered || line.status == accesslog.StatusClientClosed):
			lines.tries = append(lines.tries, line)
		case answered && !line.aborted && !line.dryRun:
			if _, held := lines.creates[issue]; held {
				return lines, fmt.Errorf("%s holds two creates on %s: give each block a Dispatch, and a log, of its own", path, issue)
			}
			lines.creates[issue] = line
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

var askComparisonPieces = slices.Concat(slices.Repeat([]int{1}, 11), slices.Repeat([]int{2}, 5), slices.Repeat([]int{3}, 7), []int{5})

const askComparisonLongPart = 700

func askComparisonBody(side string, pair, at int) map[string]any {
	random := rand.New(rand.NewPCG(uint64(pair)<<8|uint64(slices.Index(askComparisonSides, side)), uint64(at)))
	pick := func(words []string) string { return words[random.IntN(len(words))] }
	w := askComparisonWords
	question := fmt.Sprintf("Should %s %s %s, %s? Batch %d of %d has both forms today, and %s would have to %s. If nobody decides, %s stays as it is %s.",
		pick(w.things), pick(w.acts), pick(w.times), pick(w.places), at+1, pair, pick(w.things), pick(w.acts), pick(w.things), pick(w.times))
	long := func(text string) string {
		for len(text) < askComparisonLongPart {
			text += fmt.Sprintf(" It came up with %s %s: %s had to %s %s.", pick(w.things), pick(w.places), pick(w.things), pick(w.acts), pick(w.times))
		}
		return text
	}
	options := []model.AskOption{{Label: "Yes, " + pick(w.times), Description: "Then we " + pick(w.acts) + "."}}
	if pieces := askComparisonPieces[random.IntN(len(askComparisonPieces))]; pieces > 1 {
		question, options[0].Description = long(question), long(options[0].Description)
		for range pieces - 2 {
			options = append(options, model.AskOption{Label: fmt.Sprintf("Yes, as way %d", len(options)+1), Description: long("Then we " + pick(w.acts) + " " + pick(w.times) + ".")})
		}
	}
	options = append(options, model.AskOption{Label: "No, leave it"})
	return map[string]any{"question": question, "options": options, "urgency": "med"}
}
