// Command webhook-replay sends signed GitHub webhook deliveries to a listener's /webhook/github at
// fixed rates, the replay half of the CI lane's combined load proof (README.md beside this file):
//
//	webhook-replay -url <listener>/webhook/github -secret-file <file> -duration <d>
//	    [-corpus <dir> -corpus-rate <n/s>] [-jobs <dir> -job-rate <n/s>] [-redeliver-every <n>]
//	    [-concurrency <n>]
//
// -corpus is a webhook-corpus directory: its GitHub deliveries (deliveries.jsonl, the large ones
// left out) are the measured mix of every other GitHub event, sent in turn at -corpus-rate. -jobs is
// a directory of recorded workflow_job bodies (workflow_job-*.json, compacted as GitHub sends them),
// sent in turn at -job-rate. Each send is a new delivery: a fresh X-GitHub-Delivery and the body
// signed again with the secret in -secret-file, the target listener's webhook secret, which the
// command never prints. With -redeliver-every n, every n-th workflow_job is sent a second time
// right after its first answer, under the same delivery id, as a redelivery is.
//
// It prints, for each event and answer status, the count and the p50, p99 and largest answer time,
// then one line per send that failed, then for each class (corpus, workflow_job) its requested
// rate, the sends its schedule asked for over -duration, those it issued, those it missed (every
// slot of -concurrency taken, or reached more than lateTolerance after it came due) and the rate
// it achieved. It exits 0 when every class issued every scheduled send at an achieved rate within
// rateTolerance of the requested one and every delivery was answered 2xx; 1 when a class sent
// nothing or fell short of its schedule (early cancellation included) or of its rate, when one was
// not answered 2xx or a send failed; and 2 on a usage error or an input it cannot read.
package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/verify"
)

// acc10001: this copy of legion/LINUX-2194.f's webhook-replay adds, for INFRA-3663 W1-A's load
// acceptance (cybermonklabs/legion#10001): -job-weights (the recorded workflow_job bodies sent at
// the modelled share of each action, in smooth weighted round robin, not one file in turn),
// -sent (one JSON line per answer: class, event, action, delivery id, status, answer time),
// -heads-every (each check_run/check_suite corpus body carries a new head SHA every n check
// runs and a check id per pair of check runs, so the CI record is written for many heads as in
// production rather than for the one head the recorded example names), and an HTTP transport
// that keeps up to -concurrency idle connections.

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	o, _ := peekConcurrency(os.Args[1:])
	client := &http.Client{Transport: &http.Transport{MaxIdleConns: o, MaxIdleConnsPerHost: o, IdleConnTimeout: 90 * time.Second}}
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, client)
	stop()
	os.Exit(code)
}

// peekConcurrency reads -concurrency ahead of the parse, for the transport's idle pool.
func peekConcurrency(args []string) (int, error) {
	for i, a := range args {
		if a == "-concurrency" && i+1 < len(args) {
			return strconv.Atoi(args[i+1])
		}
		if v, ok := strings.CutPrefix(a, "-concurrency="); ok {
			return strconv.Atoi(v)
		}
	}
	return 256, nil
}

// delivery is one body the replay sends under an event, with the headers it is sent with but the
// delivery id and the signature, which each send sets.
type delivery struct {
	event   string
	action  string
	body    []byte
	headers map[string]string
}

// answer is one send's outcome: the event, the status (0 when the send got no answer), the time to
// the answer, and the send's error.
type answer struct {
	class  string
	event  string
	action string
	id     string
	start  time.Time
	status int
	took   time.Duration
	err    error
}

type options struct {
	url, secretFile, corpus, jobs string
	corpusRate, jobRate           float64
	duration                      time.Duration
	redeliverEvery, concurrency   int
	jobWeights, sentFile          string
	headsEvery                    int
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, client *http.Client) int {
	o, err := parse(args, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "webhook-replay: %v\n", err)
		return 2
	}
	secret, err := os.ReadFile(o.secretFile)
	if err != nil {
		fmt.Fprintf(stderr, "webhook-replay: read -secret-file: %v\n", err)
		return 2
	}
	var corpus, jobs []delivery
	if o.corpus != "" {
		if corpus, err = readCorpus(o.corpus); err != nil {
			fmt.Fprintf(stderr, "webhook-replay: -corpus: %v\n", err)
			return 2
		}
	}
	if o.jobs != "" {
		if jobs, err = readJobs(o.jobs); err != nil {
			fmt.Fprintf(stderr, "webhook-replay: -jobs: %v\n", err)
			return 2
		}
		if o.jobWeights != "" {
			if jobs, err = weighted(jobs, o.jobWeights); err != nil {
				fmt.Fprintf(stderr, "webhook-replay: -job-weights: %v\n", err)
				return 2
			}
		}
	}
	r := replay{url: o.url, secret: strings.TrimSpace(string(secret)), client: client, slots: make(chan struct{}, o.concurrency), headsEvery: o.headsEvery}
	if o.sentFile != "" {
		f, err := os.Create(o.sentFile)
		if err != nil {
			fmt.Fprintf(stderr, "webhook-replay: -sent: %v\n", err)
			return 2
		}
		r.sent = bufio.NewWriterSize(f, 1<<20)
		defer func() { _ = r.sent.Flush(); _ = f.Close() }()
	}
	ctx, cancel := context.WithTimeout(ctx, o.duration)
	defer cancel()
	var wg sync.WaitGroup
	var corpusCount, jobCount classCount
	if len(corpus) > 0 {
		wg.Go(func() { corpusCount = r.send(ctx, "corpus", corpus, o.corpusRate, 0, o.duration) })
	}
	if len(jobs) > 0 {
		wg.Go(func() { jobCount = r.send(ctx, "workflow_job", jobs, o.jobRate, o.redeliverEvery, o.duration) })
	}
	wg.Wait()
	r.inflight.Wait()
	var classes []classCount
	for _, count := range []classCount{corpusCount, jobCount} {
		if count.name != "" {
			classes = append(classes, count)
		}
	}
	return report(stdout, r.answers, classes, o.duration)
}

// weighted returns the schedule of jobs that spec ("completed=40901,queued=40415,...") gives:
// one cycle of smooth weighted round robin over the actions, each slot naming that action's body,
// so each action comes at its share and evenly spread.
func weighted(jobs []delivery, spec string) ([]delivery, error) {
	byAction := map[string]delivery{}
	for _, d := range jobs {
		byAction[d.action] = d
	}
	type entry struct {
		d              delivery
		weight, current int
	}
	var entries []*entry
	total := 0
	for _, part := range strings.Split(spec, ",") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		w, err := strconv.Atoi(value)
		if !ok || err != nil || w <= 0 {
			return nil, fmt.Errorf("%q is no action=weight", part)
		}
		d, ok := byAction[name]
		if !ok {
			return nil, fmt.Errorf("no workflow_job-%s.json", name)
		}
		entries = append(entries, &entry{d: d, weight: w})
		total += w
	}
	out := make([]delivery, 0, total)
	for range total {
		var best *entry
		for _, e := range entries {
			e.current += e.weight
			if best == nil || e.current > best.current {
				best = e
			}
		}
		best.current -= total
		out = append(out, best.d)
	}
	return out, nil
}

func parse(args []string, stderr io.Writer) (options, error) {
	var o options
	fs := flag.NewFlagSet("webhook-replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.url, "url", "", "the listener's GitHub webhook URL, ending /webhook/github")
	fs.StringVar(&o.secretFile, "secret-file", "", "a file holding the listener's GitHub webhook secret")
	fs.StringVar(&o.corpus, "corpus", "", "a webhook-corpus directory, whose GitHub deliveries are the mix of other events")
	fs.Float64Var(&o.corpusRate, "corpus-rate", 0, "corpus deliveries a second")
	fs.StringVar(&o.jobs, "jobs", "", "a directory of recorded workflow_job-*.json bodies")
	fs.Float64Var(&o.jobRate, "job-rate", 0, "workflow_job deliveries a second")
	fs.DurationVar(&o.duration, "duration", 0, "how long to send")
	fs.IntVar(&o.redeliverEvery, "redeliver-every", 0, "send every n-th workflow_job again under the same delivery id; 0 for none")
	fs.IntVar(&o.concurrency, "concurrency", 256, "sends in flight at most")
	fs.StringVar(&o.jobWeights, "job-weights", "", "action=weight,... for the workflow_job bodies; empty sends each body in turn")
	fs.StringVar(&o.sentFile, "sent", "", "a file to write one JSON line per answer to")
	fs.IntVar(&o.headsEvery, "heads-every", 0, "give corpus check_run/check_suite bodies a new head SHA every n check runs; 0 sends them as they are")
	if err := fs.Parse(args); err != nil {
		return o, err
	}
	switch {
	case fs.NArg() > 0:
		return o, fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case o.url == "" || o.secretFile == "":
		return o, errors.New("-url and -secret-file are required")
	case o.duration <= 0:
		return o, errors.New("-duration must be above 0")
	case o.corpus == "" && o.jobs == "":
		return o, errors.New("name -corpus, -jobs or both")
	case o.corpus != "" && o.corpusRate <= 0, o.jobs != "" && o.jobRate <= 0:
		return o, errors.New("each of -corpus and -jobs needs its rate above 0")
	case o.redeliverEvery < 0 || o.concurrency < 1:
		return o, errors.New("-redeliver-every must be 0 or more and -concurrency 1 or more")
	}
	return o, nil
}

// corpusLine is the part of a deliveries.jsonl line the replay reads (webhook-corpus's
// deliveryLine).
type corpusLine struct {
	Route   string            `json:"route"`
	Event   string            `json:"event"`
	Action  string            `json:"action"`
	Large   bool              `json:"large"`
	Body    string            `json:"body"`
	Headers map[string]string `json:"headers"`
}

// readCorpus reads dir's GitHub deliveries, the large ones left out, each with its headers but
// the delivery id and the signatures.
func readCorpus(dir string) ([]delivery, error) {
	file, err := os.Open(filepath.Join(dir, "deliveries.jsonl"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	var out []delivery
	lines := bufio.NewScanner(file)
	lines.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for lines.Scan() {
		var line corpusLine
		if err := json.Unmarshal(lines.Bytes(), &line); err != nil {
			return nil, fmt.Errorf("deliveries.jsonl: %w", err)
		}
		if line.Route != "github" || line.Large {
			continue
		}
		body, err := os.ReadFile(filepath.Join(dir, line.Body))
		if err != nil {
			return nil, err
		}
		headers := map[string]string{}
		for name, value := range line.Headers {
			switch http.CanonicalHeaderKey(name) {
			case "X-Github-Delivery", "X-Hub-Signature-256", "X-Hub-Signature":
			default:
				headers[name] = value
			}
		}
		out = append(out, delivery{event: line.Event, action: line.Action, body: body, headers: headers})
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("no GitHub delivery in deliveries.jsonl")
	}
	return out, nil
}

// readJobs reads dir's workflow_job-*.json bodies, each compacted as GitHub sends a body.
func readJobs(dir string) ([]delivery, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "workflow_job-*.json"))
	if err != nil {
		return nil, err
	}
	slices.Sort(paths)
	var out []delivery
	for _, path := range paths {
		raw, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var body bytes.Buffer
		if err := json.Compact(&body, raw); err != nil {
			return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
		}
		action := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), "workflow_job-"), ".json")
		out = append(out, delivery{event: "workflow_job", action: action, body: body.Bytes(), headers: map[string]string{
			"X-GitHub-Event": "workflow_job", "Content-Type": "application/json", "User-Agent": "GitHub-Hookshot/webhook-replay",
		}})
	}
	if len(out) == 0 {
		return nil, errors.New("no workflow_job-*.json")
	}
	return out, nil
}

// replay sends deliveries and keeps their answers.
type replay struct {
	url, secret string
	client      *http.Client
	slots       chan struct{}
	inflight    sync.WaitGroup
	mu          sync.Mutex
	answers     []answer
	sent        *bufio.Writer
	headsEvery  int
	checkRuns   atomic.Int64
}

// classCount is what one class's schedule asked for and what it sent: scheduled is the arrivals
// its rate makes over the run's duration, issued those sent on time, and missed those that found
// every send slot taken, came due more than lateTolerance before the replay could send them, or
// that the run did not reach because it ended early.
type classCount struct {
	name                      string
	rate                      float64
	scheduled, issued, missed int
}

// lateTolerance is how far past its due time an arrival may be sent and still count as sent on
// time: a replay that falls further behind would send a burst that is no load at the requested
// rate.
const lateTolerance = 100 * time.Millisecond

// rateTolerance is how far below the requested rate a class's achieved rate, its issued sends over
// the run's duration, may fall: a run too short to hold a whole number of arrivals near the rate
// fails rather than passing on a rounded-down schedule.
const rateTolerance = 0.01

// send sends deliveries in turn at rate a second over duration, each under a new delivery id, and
// with redeliverEvery above 0 every redeliverEvery-th one again under its id once it is answered.
// Counting from 1, the k-th arrival is due k/rate seconds after the run's start, ctx's deadline
// less duration. An arrival that finds every slot taken, or that the replay reaches more than
// lateTolerance after it came due, is missed, not waited for or sent late, so a slow listener or a
// stalled replay shows as missed load rather than a lower rate or a burst that looks like success.
// The arrivals an early end of ctx left unreached are missed.
func (r *replay) send(ctx context.Context, name string, deliveries []delivery, rate float64, redeliverEvery int, duration time.Duration) classCount {
	count := classCount{name: name, rate: rate, scheduled: int(rate * duration.Seconds())}
	deadline, _ := ctx.Deadline()
	start := deadline.Add(-duration)
	dueAt := func(n int) time.Time { return start.Add(time.Duration(float64(n+1) / rate * float64(time.Second))) }
	issue := func(n int) {
		if time.Since(dueAt(n)) > lateTolerance {
			count.missed++
			return
		}
		select {
		case r.slots <- struct{}{}:
		default:
			count.missed++
			return
		}
		count.issued++
		d := deliveries[n%len(deliveries)]
		again := redeliverEvery > 0 && (n+1)%redeliverEvery == 0
		r.inflight.Go(func() {
			defer func() { <-r.slots }()
			id := uuid.NewString()
			d := r.vary(d)
			r.keep(name, r.post(d, id))
			if again {
				r.keep(name, r.post(d, id))
			}
		})
	}
	due := func() int { return min(count.scheduled, int(rate*time.Since(start).Seconds())) }
	timer := time.NewTimer(time.Until(dueAt(0)))
	defer timer.Stop()
	for n := 0; n < count.scheduled; {
		select {
		case <-ctx.Done():
			for ; n < due(); n++ {
				issue(n)
			}
			count.missed += count.scheduled - n
			return count
		case <-timer.C:
		}
		for ; n < due(); n++ {
			issue(n)
		}
		timer.Reset(time.Until(dueAt(n)))
	}
	return count
}

func (r *replay) keep(class string, a answer) {
	a.class = class
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers = append(r.answers, a)
	if r.sent != nil {
		line := struct {
			C   string  `json:"c"`
			E   string  `json:"e"`
			A   string  `json:"a"`
			ID  string  `json:"id"`
			T   int64   `json:"t"`
			S   int     `json:"s"`
			MS  float64 `json:"ms"`
			Err string  `json:"err,omitempty"`
		}{class, a.event, a.action, a.id, a.start.UnixMilli(), a.status, float64(a.took.Microseconds()) / 1000, ""}
		if a.err != nil {
			line.Err = a.err.Error()
		}
		b, _ := json.Marshal(line)
		_, _ = r.sent.Write(append(b, '\n'))
	}
}

// vary gives a corpus check_run or check_suite body the head SHA of the current head, a new one
// every headsEvery check runs, and a check run the id of its pair (created, completed), and
// returns d with that body; any other delivery, or headsEvery 0, it returns as it is.
func (r *replay) vary(d delivery) delivery {
	if r.headsEvery <= 0 || (d.event != "check_run" && d.event != "check_suite") {
		return d
	}
	var n int64
	if d.event == "check_run" {
		n = r.checkRuns.Add(1) - 1
	} else {
		n = r.checkRuns.Load()
	}
	head := n / int64(r.headsEvery)
	sum := sha1.Sum([]byte("acc10001-head-" + strconv.FormatInt(head, 10)))
	sha := hex.EncodeToString(sum[:])
	var body map[string]any
	if err := json.Unmarshal(d.body, &body); err != nil {
		return d
	}
	object, _ := body[d.event].(map[string]any)
	if object == nil {
		return d
	}
	object["head_sha"] = sha
	if d.event == "check_run" {
		object["id"] = 90_000_000_000 + n/2
		if suite, ok := object["check_suite"].(map[string]any); ok {
			suite["head_sha"] = sha
			suite["id"] = 80_000_000_000 + head
		}
	} else {
		object["id"] = 80_000_000_000 + head
	}
	prs, _ := object["pull_requests"].([]any)
	for _, pr := range prs {
		if m, ok := pr.(map[string]any); ok {
			if h, ok := m["head"].(map[string]any); ok {
				h["sha"] = sha
			}
		}
	}
	out, err := json.Marshal(body)
	if err != nil {
		return d
	}
	d.body = out
	return d
}

// post sends d under the delivery id id, signed again, and returns its answer. It is bounded by
// GitHub's own 10-second wait for a webhook's answer, not by the replay's duration, so a send made
// before the end is answered.
func (r *replay) post(d delivery, id string) answer {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	base := answer{event: d.event, action: d.action, id: id, start: time.Now()}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(d.body))
	if err != nil {
		base.err = err
		return base
	}
	for name, value := range d.headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("X-GitHub-Delivery", id)
	req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(r.secret, d.body))
	start := time.Now()
	base.start = start
	resp, err := r.client.Do(req)
	took := time.Since(start)
	base.took = took
	if err != nil {
		base.err = err
		return base
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	base.status = resp.StatusCode
	return base
}

// report prints the answers by event and status with their answer times, then each failed send,
// then each class's schedule against what it sent, and returns the exit code: 0 when every class
// issued its whole schedule within rateTolerance of its rate and every answer was 2xx, 1 otherwise.
func report(w io.Writer, answers []answer, classes []classCount, duration time.Duration) int {
	type key struct {
		event  string
		status int
	}
	groups := map[key][]time.Duration{}
	code := 0
	for _, a := range answers {
		groups[key{a.event, a.status}] = append(groups[key{a.event, a.status}], a.took)
		if a.err != nil || a.status < 200 || a.status > 299 {
			code = 1
		}
	}
	keys := slices.SortedFunc(maps.Keys(groups), func(a, b key) int {
		if c := strings.Compare(a.event, b.event); c != 0 {
			return c
		}
		return a.status - b.status
	})
	fmt.Fprintln(w, "event\tstatus\tcount\tp50\tp99\tmax")
	for _, k := range keys {
		took := groups[k]
		slices.Sort(took)
		fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\t%s\n", k.event, k.status, len(took),
			quantile(took, 0.50), quantile(took, 0.99), took[len(took)-1].Round(time.Millisecond))
	}
	for _, a := range answers {
		if a.err != nil {
			fmt.Fprintf(w, "failed %s: %v\n", a.event, a.err)
		}
	}
	fmt.Fprintln(w, "class\trequested/s\tscheduled\tissued\tmissed\tachieved/s")
	for _, c := range classes {
		achieved := float64(c.issued) / duration.Seconds()
		fmt.Fprintf(w, "%s\t%.2f\t%d\t%d\t%d\t%.2f\n", c.name, c.rate, c.scheduled, c.issued, c.missed, achieved)
	}
	for _, c := range classes {
		achieved := float64(c.issued) / duration.Seconds()
		switch {
		case c.issued == 0:
			fmt.Fprintf(w, "incomplete: %s sent nothing (%d scheduled)\n", c.name, c.scheduled)
			code = 1
		case c.issued < c.scheduled:
			fmt.Fprintf(w, "incomplete: %s issued %d of %d scheduled (%.2f/s of %.2f/s)\n", c.name, c.issued, c.scheduled, achieved, c.rate)
			code = 1
		case achieved < c.rate*(1-rateTolerance):
			fmt.Fprintf(w, "incomplete: %s achieved %.2f/s, below %.2f/s less %.0f%%: the run is too short for its rate\n", c.name, achieved, c.rate, rateTolerance*100)
			code = 1
		}
	}
	fmt.Fprintf(w, "sent %d\n", len(answers))
	return code
}

// quantile is the nearest-rank q quantile of sorted, rounded to the millisecond.
func quantile(sorted []time.Duration, q float64) time.Duration {
	rank := int(q*float64(len(sorted)) + 0.999999)
	return sorted[max(rank, 1)-1].Round(time.Millisecond)
}
