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
	"crypto/rand"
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
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/verify"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr, http.DefaultClient)
	stop()
	os.Exit(code)
}

// delivery is one body the replay sends under an event, with the headers it is sent with but the
// delivery id and the signature, which each send sets.
type delivery struct {
	event   string
	body    []byte
	headers map[string]string
}

// answer is one send's outcome: the event, the status (0 when the send got no answer), the time to
// the answer, and the send's error.
type answer struct {
	event  string
	status int
	took   time.Duration
	err    error
}

type options struct {
	url, secretFile, corpus, jobs string
	corpusRate, jobRate           float64
	duration                      time.Duration
	redeliverEvery, concurrency   int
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
	}
	r := replay{url: o.url, secret: strings.TrimSpace(string(secret)), client: client, slots: make(chan struct{}, o.concurrency)}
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
		out = append(out, delivery{event: line.Event, body: body, headers: headers})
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
		out = append(out, delivery{event: "workflow_job", body: body.Bytes(), headers: map[string]string{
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
			id := newDeliveryID()
			r.keep(r.post(d, id))
			if again {
				r.keep(r.post(d, id))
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

func (r *replay) keep(a answer) {
	r.mu.Lock()
	r.answers = append(r.answers, a)
	r.mu.Unlock()
}

// post sends d under the delivery id id, signed again, and returns its answer. It is bounded by
// GitHub's own 10-second wait for a webhook's answer, not by the replay's duration, so a send made
// before the end is answered.
func (r *replay) post(d delivery, id string) answer {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(d.body))
	if err != nil {
		return answer{event: d.event, err: err}
	}
	for name, value := range d.headers {
		req.Header.Set(name, value)
	}
	req.Header.Set("X-GitHub-Delivery", id)
	req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(r.secret, d.body))
	start := time.Now()
	resp, err := r.client.Do(req)
	took := time.Since(start)
	if err != nil {
		return answer{event: d.event, took: took, err: err}
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	return answer{event: d.event, status: resp.StatusCode, took: took}
}

// newDeliveryID is a random UUID, the form of GitHub's X-GitHub-Delivery.
func newDeliveryID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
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
