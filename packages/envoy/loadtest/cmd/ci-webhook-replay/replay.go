package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/verify"
)

// lateTolerance is how long after it came due a send may go out and still count as on time; a
// later one is counted late (the report's late and max_late_ms). Every send goes out, however
// late: a stall of the replay process holds up the sends that come due during it, and dropping
// them would send a lighter load than the rates file names.
const lateTolerance = 100 * time.Millisecond

// maxLateness is the most a send may go out after it came due before the replay fails as unable
// to hold its rates. A stall of a loaded node is a fraction of a second; a replay that cannot keep
// up falls further behind with each second.
const maxLateness = time.Second

// requestTimeout bounds one request and its answer.
const requestTimeout = 30 * time.Second

// defaultConcurrency is the number of requests in flight at once when the rates file sets none.
const defaultConcurrency = 512

// sentLine is one line of the -sent file: one request the replay made and its answer. Status is 0
// when no answer came (Error says why). Due is when the schedule asked for the send and Time when
// it went out. BadSignature marks the one request -bad-signature-at signed wrongly.
type sentLine struct {
	GUID         string    `json:"guid"`
	SHA256       string    `json:"sha256"`
	Event        string    `json:"event"`
	Action       string    `json:"action,omitempty"`
	Class        string    `json:"class"`
	Status       int       `json:"status"`
	Due          time.Time `json:"due"`
	Time         time.Time `json:"time"`
	MS           float64   `json:"ms"`
	BadSignature bool      `json:"bad_signature,omitempty"`
	Error        string    `json:"error,omitempty"`
}

// ratesFile is the part of a rates file the replay reads (loadtest/cievents/README.md).
// JobsOnHeads puts workflow_job bodies on the check runs' heads (heads.vary).
type ratesFile struct {
	Concurrency int     `json:"concurrency"`
	HeadsEvery  int64   `json:"heads_every"`
	JobsOnHeads bool    `json:"jobs_on_heads"`
	Phases      []phase `json:"phases"`
}

// phase is one stretch of a run: the corpus at CorpusRate a second, and each class at its own rate,
// for Duration.
type phase struct {
	Name       string      `json:"name"`
	Duration   string      `json:"duration"`
	CorpusRate float64     `json:"corpus_rate"`
	Classes    []rateClass `json:"classes"`
}

// rateClass is one stream of a phase: the bodies in Dir whose names match Glob, sent as Event at
// Rate a second. Weights, when set, sends the bodies by the action each names in those proportions
// (picker); without it the bodies go in name order.
type rateClass struct {
	Name    string         `json:"name"`
	Event   string         `json:"event"`
	Dir     string         `json:"dir"`
	Glob    string         `json:"glob"`
	Rate    float64        `json:"rate"`
	Weights map[string]int `json:"weights,omitempty"`
}

// delivery is one body to send, with the event it is sent as and the headers a corpus line gives.
type delivery struct {
	Event   string
	Action  string
	Body    []byte
	Headers map[string]string
}

// stream is what one goroutine of the replay schedules: rate sends a second, each taking the body
// pick gives for its number, so each send starts in the order of its number.
type stream struct {
	name string
	rate float64
	pick func(n int) delivery
}

// classCount is one stream's schedule against what it sent.
type classCount struct {
	name                      string
	rate                      float64
	scheduled, issued, missed int
	answered2xx, otherStatus  int
	failed                    int
	maxMS                     float64
	late                      int           // sends that went out more than lateTolerance after they came due
	maxLate                   time.Duration // the most a send went out after it came due
}

// replay sends one phase of a rates file to a listener's GitHub webhook and writes each request's
// sentLine to -sent:
//
//	ci-webhook-replay replay -url <listener>/webhook/github -secret-file <file> -rates <rates.json>
//	    -phase <name> -sent <sent.jsonl> [-corpus <corpus dir or JSONL>] [-bad-signature-at <n>]
//
// Each send is a new delivery: a new X-GitHub-Delivery GUID, and an X-Hub-Signature-256 computed
// over the body with the secret in -secret-file. -corpus is a webhook-corpus directory, whose
// deliveries.jsonl names each body, or a JSONL of bodies sent in its order (readCorpus); it is
// sent at the phase's corpus_rate. With the rates file's heads_every, check_run and check_suite
// bodies take ids and heads of their own (heads.vary). -bad-signature-at n signs the n-th request
// (from 1) with a wrong signature and marks its sentLine, a control of the listener's check.
//
// It prints each class's schedule and answers, and fails when a class missed a send or a request
// was not answered 2xx.
func replay(ctx context.Context, args []string) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	url := fs.String("url", "", "the listener's GitHub webhook URL")
	secretPath := fs.String("secret-file", "", "file holding the webhook secret")
	corpus := fs.String("corpus", "", "a webhook-corpus directory, or a JSONL of bodies sent in order")
	ratesPath := fs.String("rates", "", "rates file")
	phaseName := fs.String("phase", "", "the rates file's phase to send")
	sentPath := fs.String("sent", "", "the sent.jsonl to write")
	badAt := fs.Int64("bad-signature-at", 0, "sign this request (counted from 1) with a wrong signature; 0 signs every request correctly")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *url == "" || *secretPath == "" || *ratesPath == "" || *phaseName == "" || *sentPath == "" {
		return errors.New("replay needs -url, -secret-file, -rates, -phase and -sent")
	}
	if *badAt < 0 {
		return errors.New("-bad-signature-at must not be negative")
	}
	secret, err := os.ReadFile(*secretPath)
	if err != nil {
		return err
	}
	secret = bytes.TrimSpace(secret)
	if len(secret) == 0 {
		return fmt.Errorf("%s holds no secret", *secretPath)
	}
	rates, selected, err := readPhase(*ratesPath, *phaseName)
	if err != nil {
		return err
	}
	duration, err := time.ParseDuration(selected.Duration)
	if err != nil || duration <= 0 {
		return fmt.Errorf("phase %s: duration %q is not a positive duration", selected.Name, selected.Duration)
	}
	streams, err := phaseStreams(selected, *corpus)
	if err != nil {
		return err
	}
	concurrency := rates.Concurrency
	if concurrency == 0 {
		concurrency = defaultConcurrency
	}
	if concurrency < 0 {
		return fmt.Errorf("concurrency %d is below 0", concurrency)
	}
	f, err := os.Create(*sentPath)
	if err != nil {
		return err
	}
	defer f.Close()
	transport := &http.Transport{MaxIdleConns: concurrency, MaxIdleConnsPerHost: concurrency, IdleConnTimeout: 90 * time.Second}
	defer transport.CloseIdleConnections()
	r := &replayer{
		url:    *url,
		secret: string(secret),
		client: &http.Client{Transport: transport, Timeout: requestTimeout},
		heads:  &heads{every: rates.HeadsEvery, jobs: rates.JobsOnHeads, space: phaseSpace(rates, selected)},
		badAt:  *badAt,
		slots:  make(chan struct{}, concurrency),
		out:    bufio.NewWriterSize(f, 1<<20),
		counts: map[string]*classCount{},
	}
	r.enc = json.NewEncoder(r.out)
	for _, s := range streams {
		r.counts[s.name] = &classCount{name: s.name, rate: s.rate, scheduled: int(s.rate * duration.Seconds())}
	}
	start := time.Now()
	var scheduling sync.WaitGroup
	for _, s := range streams {
		scheduling.Go(func() { r.schedule(ctx, start, s) })
	}
	scheduling.Wait()
	r.inflight.Wait()
	if err := r.out.Flush(); err != nil && r.failure == nil {
		r.failure = err
	}
	if err := f.Close(); err != nil && r.failure == nil {
		r.failure = err
	}
	return r.report(os.Stdout, streams)
}

// readPhase reads the rates file at path and its phase named name.
func readPhase(path, name string) (ratesFile, phase, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return ratesFile{}, phase{}, err
	}
	var rates ratesFile
	if err := json.Unmarshal(b, &rates); err != nil {
		return ratesFile{}, phase{}, fmt.Errorf("%s: %w", path, err)
	}
	if rates.HeadsEvery < 0 {
		return ratesFile{}, phase{}, fmt.Errorf("%s: heads_every %d is below 0", path, rates.HeadsEvery)
	}
	found := -1
	for i, p := range rates.Phases {
		if p.Name != name {
			continue
		}
		if found >= 0 {
			return ratesFile{}, phase{}, fmt.Errorf("%s: phase %q twice", path, name)
		}
		found = i
	}
	if found < 0 {
		return ratesFile{}, phase{}, fmt.Errorf("%s: no phase %q", path, name)
	}
	return rates, rates.Phases[found], nil
}

// phaseStreams is the corpus stream and one stream for each class of p.
func phaseStreams(p phase, corpus string) ([]stream, error) {
	validRate := func(rate float64) bool { return rate > 0 && !math.IsInf(rate, 0) && !math.IsNaN(rate) }
	var streams []stream
	if p.CorpusRate != 0 {
		if !validRate(p.CorpusRate) || corpus == "" {
			return nil, fmt.Errorf("phase %s: corpus_rate %v needs a positive rate and -corpus", p.Name, p.CorpusRate)
		}
		deliveries, err := readCorpus(corpus)
		if err != nil {
			return nil, err
		}
		streams = append(streams, stream{name: "corpus", rate: p.CorpusRate, pick: func(n int) delivery { return deliveries[n%len(deliveries)] }})
	}
	names := map[string]bool{"corpus": true}
	for _, c := range p.Classes {
		if c.Name == "" || names[c.Name] || c.Event == "" || c.Dir == "" || c.Glob == "" || !validRate(c.Rate) {
			return nil, fmt.Errorf("phase %s: class %q needs a name of its own, an event, a dir, a glob and a positive rate", p.Name, c.Name)
		}
		names[c.Name] = true
		bodies, err := readClass(c)
		if err != nil {
			return nil, err
		}
		pick, err := newPicker(c.Name, bodies, c.Weights)
		if err != nil {
			return nil, err
		}
		streams = append(streams, stream{name: c.Name, rate: c.Rate, pick: pick})
	}
	if len(streams) == 0 {
		return nil, fmt.Errorf("phase %s sends nothing", p.Name)
	}
	return streams, nil
}

// readJSONL calls each with every line of path, and fails on an empty line or on each's error,
// naming the line, so no line of evidence is skipped unread.
func readJSONL(path string, each func([]byte) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := bufio.NewScanner(f)
	s.Buffer(make([]byte, 64<<10), 64<<20)
	line := 0
	for s.Scan() {
		line++
		if err := each(s.Bytes()); err != nil {
			return fmt.Errorf("%s:%d: %w", path, line, err)
		}
	}
	if err := s.Err(); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// readCorpus reads the GitHub deliveries of path in its order: a webhook-corpus directory, whose
// deliveries.jsonl is read with its large deliveries and other routes left out, or a JSONL file of
// the same lines, whose deliveries the replay starts in the file's order. A line's body is a path
// relative to the file's directory, as the corpus writes it, or the body itself as a JSON object.
func readCorpus(path string) ([]delivery, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	index, base := path, filepath.Dir(path)
	if info.IsDir() {
		index, base = filepath.Join(path, "deliveries.jsonl"), path
	}
	var deliveries []delivery
	err = readJSONL(index, func(b []byte) error {
		var row struct {
			Route   string            `json:"route"`
			Event   string            `json:"event"`
			Action  string            `json:"action"`
			Large   bool              `json:"large"`
			Body    json.RawMessage   `json:"body"`
			Headers map[string]string `json:"headers"`
		}
		if err := json.Unmarshal(b, &row); err != nil {
			return err
		}
		if row.Route != "" && row.Route != "github" || row.Large {
			return nil
		}
		if row.Event == "" {
			return errors.New("the line names no event")
		}
		var body []byte
		switch {
		case len(row.Body) == 0:
			return errors.New("the line has no body")
		case row.Body[0] == '"':
			var name string
			if err := json.Unmarshal(row.Body, &name); err != nil {
				return err
			}
			if body, err = os.ReadFile(filepath.Join(base, name)); err != nil {
				return err
			}
		case row.Body[0] == '{':
			body = slices.Clone([]byte(row.Body))
		default:
			return errors.New("the body is neither a path nor a JSON object")
		}
		if !json.Valid(body) {
			return errors.New("the body is not JSON")
		}
		deliveries = append(deliveries, delivery{Event: row.Event, Action: row.Action, Body: body, Headers: row.Headers})
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(deliveries) == 0 {
		return nil, fmt.Errorf("%s holds no GitHub delivery", index)
	}
	return deliveries, nil
}

// readClass reads c's bodies, in name order, each compacted as GitHub sends a body, with the action
// it names.
func readClass(c rateClass) ([]delivery, error) {
	paths, err := filepath.Glob(filepath.Join(c.Dir, c.Glob))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("class %s: no file matches %s", c.Name, filepath.Join(c.Dir, c.Glob))
	}
	var bodies []delivery
	for _, path := range paths {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, b); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		var named struct {
			Action string `json:"action"`
		}
		if err := json.Unmarshal(b, &named); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		bodies = append(bodies, delivery{Event: c.Event, Action: named.Action, Body: compact.Bytes()})
	}
	return bodies, nil
}

// newPicker is the order a class sends its bodies in. Without weights it is the bodies in turn.
// With weights, each pick goes to an action by smooth weighted round robin, so each action's share
// of any run of picks is its weight's share within one pick, evenly spread, and an action's bodies
// go in turn. Every weighted action needs a body, and a body whose action has no weight is never
// sent. A pick is called from one goroutine at a time.
func newPicker(class string, bodies []delivery, weights map[string]int) (func(int) delivery, error) {
	if len(weights) == 0 {
		return func(n int) delivery { return bodies[n%len(bodies)] }, nil
	}
	type share struct {
		weight, current, next int
		bodies                []delivery
	}
	byAction := map[string][]delivery{}
	for _, d := range bodies {
		byAction[d.Action] = append(byAction[d.Action], d)
	}
	var shares []*share
	total := 0
	for _, action := range slices.Sorted(maps.Keys(weights)) {
		weight := weights[action]
		if weight <= 0 {
			return nil, fmt.Errorf("class %s: action %s has weight %d, not above 0", class, action, weight)
		}
		if len(byAction[action]) == 0 {
			return nil, fmt.Errorf("class %s: no body names the weighted action %s", class, action)
		}
		shares = append(shares, &share{weight: weight, bodies: byAction[action]})
		total += weight
	}
	return func(int) delivery {
		var chosen *share
		for _, s := range shares {
			s.current += s.weight
			if chosen == nil || s.current > chosen.current {
				chosen = s
			}
		}
		chosen.current -= total
		d := chosen.bodies[chosen.next%len(chosen.bodies)]
		chosen.next++
		return d
	}, nil
}

// heads gives check_run and check_suite bodies ids and head commits of their own (vary), and, with
// jobs set (the rates file's jobs_on_heads), workflow_job bodies the current head and an id per job.
// space is the phase's place in the rates file where jobs is set, and 0 otherwise: each process
// sends one phase and starts its counts at 0, so without it a later phase would send the heads and
// ids an earlier one sent, whose job attempts the listener already holds and writes again as no
// change.
type heads struct {
	every         int64
	jobs          bool
	space         int64
	checkRuns     atomic.Int64
	completedJobs atomic.Int64
}

// vary gives the n-th check_run body sent the id of its pair of check runs, 90,000,000,000 + n/2,
// so a created and the completed after it are one run; and every check_run and check_suite body
// the head commit and suite id of the current head, a new one every `every` check runs, as a busy
// repository's pushes give, with each pull request the body names on that head too. Without it
// every check run the replay sends would be one run on one head, which no repository sends. With
// jobs set, a workflow_job body takes the head of the last check run sent, the id 95,000,000,000 +
// the jobs completed before it, so a job's queued and in-progress bodies share the id of the
// completed body that ends it, and the attempt 2: the listener holds a record of the head each job
// names, and notes the attempt of a re-run's job alone, so every job is sent as a re-run's, the most
// notes a delivery rate can give. Any other delivery, or every 0, is returned as it is.
func (h *heads) vary(d delivery) (delivery, error) {
	if h.every <= 0 {
		return d, nil
	}
	if d.Event == "workflow_job" && h.jobs {
		return h.varyJob(d)
	}
	if d.Event != "check_run" && d.Event != "check_suite" {
		return d, nil
	}
	var n int64
	if d.Event == "check_run" {
		n = h.checkRuns.Add(1) - 1
	} else {
		n = h.checkRuns.Load()
	}
	head := n / h.every
	sha := headSHA(h.space, head)
	suiteID := json.Number(strconv.FormatInt(80_000_000_000+h.space*spaceOffset+head, 10))
	return rewriteObject(d, func(_, object map[string]any) {
		object["head_sha"] = sha
		if d.Event == "check_run" {
			object["id"] = json.Number(strconv.FormatInt(90_000_000_000+h.space*spaceOffset+n/2, 10))
			if suite, ok := object["check_suite"].(map[string]any); ok {
				suite["head_sha"] = sha
				suite["id"] = suiteID
			}
		} else {
			object["id"] = suiteID
		}
		if pulls, ok := object["pull_requests"].([]any); ok {
			for _, pull := range pulls {
				fields, ok := pull.(map[string]any)
				if !ok {
					continue
				}
				if pullHead, ok := fields["head"].(map[string]any); ok {
					pullHead["sha"] = sha
				}
			}
		}
	})
}

// headSHA is the head commit of the head-th group of check runs of the space-th phase (vary): the
// first phase's heads are named as before spaces were, and each later phase's are its own.
func headSHA(space, head int64) string {
	seed := "ci-webhook-replay-head-" + strconv.FormatInt(head, 10)
	if space > 0 {
		seed = "ci-webhook-replay-head-" + strconv.FormatInt(space, 10) + "-" + strconv.FormatInt(head, 10)
	}
	sum := sha1.Sum([]byte(seed))
	return hex.EncodeToString(sum[:])
}

// spaceOffset is the amount every id of the space-th phase is moved by (heads.space), past any id
// an earlier phase could give.
const spaceOffset = 1_000_000_000_000

// phaseSpace is selected's place among rates' phases where rates puts jobs on the heads
// (heads.space), and 0 otherwise, so a rates file without jobs_on_heads sends what it sent before.
func phaseSpace(rates ratesFile, selected phase) int64 {
	if !rates.JobsOnHeads {
		return 0
	}
	return int64(max(slices.IndexFunc(rates.Phases, func(p phase) bool { return p.Name == selected.Name }), 0))
}

// varyJob gives a workflow_job body the head of the last check run sent, the id of its job, and the
// attempt 2 (vary).
func (h *heads) varyJob(d delivery) (delivery, error) {
	return rewriteObject(d, func(body, object map[string]any) {
		job := h.completedJobs.Load()
		if body["action"] == "completed" {
			job = h.completedJobs.Add(1) - 1
		}
		object["head_sha"] = headSHA(h.space, max(h.checkRuns.Load()-1, 0)/h.every)
		object["id"] = json.Number(strconv.FormatInt(95_000_000_000+h.space*spaceOffset+job, 10))
		object["run_attempt"] = json.Number("2")
	})
}

// rewriteObject decodes d's body, hands edit the body and the object under d.Event (check_run,
// check_suite, workflow_job), and encodes the body back into d. Numbers stay as GitHub wrote them.
func rewriteObject(d delivery, edit func(body, object map[string]any)) (delivery, error) {
	dec := json.NewDecoder(bytes.NewReader(d.Body))
	dec.UseNumber()
	var body map[string]any
	if err := dec.Decode(&body); err != nil {
		return d, fmt.Errorf("vary a %s body: %w", d.Event, err)
	}
	object, ok := body[d.Event].(map[string]any)
	if !ok {
		return d, fmt.Errorf("vary a %s body: it holds no %s object", d.Event, d.Event)
	}
	edit(body, object)
	varied, err := json.Marshal(body)
	if err != nil {
		return d, fmt.Errorf("vary a %s body: %w", d.Event, err)
	}
	d.Body = varied
	return d, nil
}

// replayer sends a phase's streams to one listener and keeps each answer.
type replayer struct {
	url      string
	secret   string
	client   *http.Client
	heads    *heads
	badAt    int64
	sends    atomic.Int64
	slots    chan struct{}
	inflight sync.WaitGroup

	mu      sync.Mutex
	out     *bufio.Writer
	enc     *json.Encoder
	failure error
	counts  map[string]*classCount
}

// schedule sends s's scheduled deliveries from start, the n-th (from 0) due at (n+1)/rate seconds,
// each as soon as it comes due or, after a stall, at once. A send that finds every slot taken, or
// whose body cannot be varied, is missed.
func (r *replayer) schedule(ctx context.Context, start time.Time, s stream) {
	count := r.counts[s.name]
	for n := range count.scheduled {
		due := start.Add(time.Duration(float64(n+1) / s.rate * float64(time.Second)))
		timer := time.NewTimer(time.Until(due))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
		d, err := r.heads.vary(s.pick(n))
		if err != nil {
			r.miss(count, err)
			continue
		}
		r.lateBy(count, time.Since(due))
		select {
		case r.slots <- struct{}{}:
		default:
			r.miss(count, nil)
			continue
		}
		r.inflight.Go(func() {
			defer func() { <-r.slots }()
			r.keep(count, r.post(ctx, s.name, d, due))
		})
	}
}

// lateBy counts a send of count that goes out late after it came due.
func (r *replayer) lateBy(count *classCount, late time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if late > lateTolerance {
		count.late++
	}
	count.maxLate = max(count.maxLate, late)
}

// miss counts one send of count that never went out.
func (r *replayer) miss(count *classCount, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count.missed++
	if err != nil && r.failure == nil {
		r.failure = err
	}
}

// post sends d to the listener as a new delivery and answers its sentLine.
func (r *replayer) post(ctx context.Context, class string, d delivery, due time.Time) sentLine {
	id := uuid.NewString()
	sum := sha256.Sum256(d.Body)
	line := sentLine{GUID: id, SHA256: hex.EncodeToString(sum[:]), Event: d.Event, Action: d.Action, Class: class, Due: due.UTC()}
	signature := verify.GithubSignature(r.secret, d.Body)
	if r.sends.Add(1) == r.badAt {
		signature = breakSignature(signature)
		line.BadSignature = true
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.url, bytes.NewReader(d.Body))
	if err != nil {
		line.Time, line.Error = time.Now().UTC(), err.Error()
		return line
	}
	for name, value := range d.Headers {
		switch http.CanonicalHeaderKey(name) {
		case "X-Github-Delivery", "X-Hub-Signature", "X-Hub-Signature-256", "Content-Length":
		default:
			req.Header.Set(name, value)
		}
	}
	req.Header.Set("Content-Type", "application/json")
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", "GitHub-Hookshot/ci-webhook-replay")
	}
	req.Header.Set("X-GitHub-Event", d.Event)
	req.Header.Set("X-GitHub-Delivery", id)
	req.Header.Set("X-Hub-Signature-256", signature)
	line.Time = time.Now().UTC()
	resp, err := r.client.Do(req)
	if err == nil {
		line.Status = resp.StatusCode
		_, err = io.Copy(io.Discard, resp.Body)
		if closeErr := resp.Body.Close(); err == nil {
			err = closeErr
		}
	}
	line.MS = float64(time.Since(line.Time)) / float64(time.Millisecond)
	if err != nil {
		line.Error = err.Error()
	}
	return line
}

// breakSignature is signature with its last hex digit changed, so it no longer matches the body.
func breakSignature(signature string) string {
	last := byte('0')
	if signature[len(signature)-1] == '0' {
		last = '1'
	}
	return signature[:len(signature)-1] + string(last)
}

// keep writes line to the -sent file, flushed so a reader of the file sees it at once, and counts
// its answer under count.
func (r *replayer) keep(count *classCount, line sentLine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count.issued++
	switch {
	case line.Error != "" || line.Status == 0:
		count.failed++
	case line.Status >= 200 && line.Status < 300:
		count.answered2xx++
	default:
		count.otherStatus++
	}
	count.maxMS = max(count.maxMS, line.MS)
	if err := r.enc.Encode(line); err != nil && r.failure == nil {
		r.failure = err
	}
	if err := r.out.Flush(); err != nil && r.failure == nil {
		r.failure = err
	}
}

// report prints each stream's schedule and answers to w, and answers an error naming what fell
// short: a missed send, a send more than maxLateness late, an answer that was not 2xx, a request
// with no answer, or a failed write.
func (r *replayer) report(w io.Writer, streams []stream) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	fmt.Fprintln(w, "class\trate\tscheduled\tissued\tmissed\tlate\tmax_late_ms\t2xx\tother_status\tno_answer\tmax_ms")
	var problems []error
	for _, s := range streams {
		c := r.counts[s.name]
		fmt.Fprintf(w, "%s\t%g\t%d\t%d\t%d\t%d\t%.1f\t%d\t%d\t%d\t%.1f\n", c.name, c.rate, c.scheduled, c.issued, c.missed, c.late,
			float64(c.maxLate)/float64(time.Millisecond), c.answered2xx, c.otherStatus, c.failed, c.maxMS)
		if c.missed > 0 || c.issued != c.scheduled {
			problems = append(problems, fmt.Errorf("class %s sent %d of %d scheduled deliveries (%d missed)", c.name, c.issued, c.scheduled, c.missed))
		}
		if c.maxLate > maxLateness {
			problems = append(problems, fmt.Errorf("class %s sent a delivery %s after it came due: the replay could not hold its rates", c.name, c.maxLate.Round(time.Millisecond)))
		}
		if c.otherStatus > 0 || c.failed > 0 {
			problems = append(problems, fmt.Errorf("class %s: %d answers were not 2xx and %d requests had no answer", c.name, c.otherStatus, c.failed))
		}
	}
	if r.badAt > 0 && r.sends.Load() < r.badAt {
		problems = append(problems, fmt.Errorf("-bad-signature-at %d: only %d requests were sent", r.badAt, r.sends.Load()))
	}
	if r.failure != nil {
		problems = append(problems, r.failure)
	}
	return errors.Join(problems...)
}
