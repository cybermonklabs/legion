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
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/githubbody"
	"github.com/sjawhar/envoy/webhooksig"
)

const lateTolerance = 100 * time.Millisecond

const maxLateness = time.Second

const requestTimeout = 30 * time.Second

const defaultConcurrency = 512

type sentLine struct {
	GUID         string    `json:"guid"`
	SHA256       string    `json:"sha256"`
	CopySHA256   string    `json:"copy_sha256,omitempty"`
	Event        string    `json:"event"`
	Action       string    `json:"action,omitempty"`
	Class        string    `json:"class"`
	Status       int       `json:"status"`
	Due          time.Time `json:"due"`
	Time         time.Time `json:"time"`
	MS           float64   `json:"ms"`
	BadSignature bool      `json:"bad_signature,omitempty"`
	Error        string    `json:"error,omitempty"`
	Repo         string    `json:"repo,omitempty"`
	HeadSHA      string    `json:"head_sha,omitempty"`
}

type ratesFile struct {
	Concurrency int     `json:"concurrency"`
	HeadsEvery  int64   `json:"heads_every"`
	Phases      []phase `json:"phases"`
}

type phase struct {
	Name       string      `json:"name"`
	Duration   string      `json:"duration"`
	CorpusRate float64     `json:"corpus_rate"`
	Classes    []rateClass `json:"classes"`
}

type rateClass struct {
	Name    string         `json:"name"`
	Event   string         `json:"event"`
	Dir     string         `json:"dir"`
	Glob    string         `json:"glob"`
	Rate    float64        `json:"rate"`
	Weights map[string]int `json:"weights,omitempty"`
}

type delivery struct {
	Event   string
	Action  string
	Body    []byte
	Headers map[string]string
	Repo    string
	HeadSHA string
}

type stream struct {
	name string
	rate float64
	pick func(n int) delivery
}

type classCount struct {
	name                      string
	rate                      float64
	scheduled, issued, missed int
	answered2xx, otherStatus  int
	failed                    int
	maxMS                     float64
	late                      int
	maxLate                   time.Duration
}

func replay(ctx context.Context, args []string) error {
	return replayThrough(ctx, args, func(concurrency int) http.RoundTripper {
		return &http.Transport{MaxIdleConns: concurrency, MaxIdleConnsPerHost: concurrency, IdleConnTimeout: 90 * time.Second}
	})
}

func replayThrough(ctx context.Context, args []string, transport func(concurrency int) http.RoundTripper) error {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	url := fs.String("url", "", "the listener's GitHub webhook URL")
	secretPath := fs.String("secret-file", "", "file holding the webhook secret")
	corpus := fs.String("corpus", "", "a webhook-corpus directory, or a JSONL of bodies sent in order")
	ratesPath := fs.String("rates", "", "rates file")
	phaseName := fs.String("phase", "", "the rates file's phase to send")
	sentPath := fs.String("sent", "", "the sent.jsonl to write")
	badAt := fs.Int64("bad-signature-at", 0, "sign this request (counted from 1) with a wrong signature; 0 signs every request correctly")
	firstHead := fs.Int64("first-head", 0, "the number of the first head to send; the ids of the objects follow from it")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 || *url == "" || *secretPath == "" || *ratesPath == "" || *phaseName == "" || *sentPath == "" {
		return errors.New("replay needs -url, -secret-file, -rates, -phase and -sent")
	}
	if *badAt < 0 {
		return errors.New("-bad-signature-at must not be negative")
	}
	if *firstHead < 0 {
		return errors.New("-first-head must not be negative")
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
	client := &http.Client{Transport: transport(concurrency), Timeout: requestTimeout}
	defer client.CloseIdleConnections()
	r := &replayer{
		url:    *url,
		secret: string(secret),
		client: client,
		heads:  headsFrom(rates.HeadsEvery, *firstHead),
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

type heads struct {
	every     int64
	checkRuns atomic.Int64
	jobs      atomic.Int64
}

func headsFrom(every, first int64) *heads {
	h := &heads{every: every}
	h.checkRuns.Store(first * every)
	h.jobs.Store(2 * first * every)
	return h
}

var variedEvents = map[string]bool{"check_run": true, "check_suite": true, "workflow_job": true}

func headSHA(head int64) string {
	sum := sha1.Sum([]byte("ci-webhook-replay-head-" + strconv.FormatInt(head, 10)))
	return hex.EncodeToString(sum[:])
}

func (h *heads) vary(d delivery) (delivery, error) {
	if h.every <= 0 || !variedEvents[d.Event] {
		return d, nil
	}
	var n int64
	if d.Event == "check_run" {
		n = h.checkRuns.Add(1) - 1
	} else {
		n = h.checkRuns.Load()
	}
	head := n / h.every
	sha := headSHA(head)
	suiteID := json.Number(strconv.FormatInt(80_000_000_000+head, 10))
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
	object["head_sha"] = sha
	d.HeadSHA = sha
	if repository, ok := body["repository"].(map[string]any); ok {
		name, _ := repository["full_name"].(string)
		d.Repo = strings.ToLower(name)
	}
	switch d.Event {
	case "check_run":
		object["id"] = json.Number(strconv.FormatInt(90_000_000_000+n/2, 10))
		if suite, ok := object["check_suite"].(map[string]any); ok {
			suite["head_sha"] = sha
			suite["id"] = suiteID
		}
	case "workflow_job":
		object["id"] = json.Number(strconv.FormatInt(70_000_000_000+(h.jobs.Add(1)-1)/2, 10))
		object["run_id"] = json.Number(strconv.FormatInt(75_000_000_000+head, 10))
	default:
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
	varied, err := json.Marshal(body)
	if err != nil {
		return d, fmt.Errorf("vary a %s body: %w", d.Event, err)
	}
	d.Body = varied
	return d, nil
}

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

func (r *replayer) lateBy(count *classCount, late time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if late > lateTolerance {
		count.late++
	}
	count.maxLate = max(count.maxLate, late)
}

func (r *replayer) miss(count *classCount, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	count.missed++
	if err != nil && r.failure == nil {
		r.failure = err
	}
}

func (r *replayer) post(ctx context.Context, class string, d delivery, due time.Time) sentLine {
	id := uuid.NewString()
	sum := sha256.Sum256(d.Body)
	line := sentLine{GUID: id, SHA256: hex.EncodeToString(sum[:]), Event: d.Event, Action: d.Action, Class: class, Due: due.UTC(), Repo: d.Repo, HeadSHA: d.HeadSHA}
	// The listener stores the fields of a CI body that Dispatch reads, not the body.
	if copied, err := githubbody.ProjectCICopy(d.Event, d.Body); err == nil {
		sum = sha256.Sum256([]byte(copied))
		line.CopySHA256 = hex.EncodeToString(sum[:])
	}
	signature := webhooksig.GithubSignature(r.secret, d.Body)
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

func breakSignature(signature string) string {
	last := byte('0')
	if signature[len(signature)-1] == '0' {
		last = '1'
	}
	return signature[:len(signature)-1] + string(last)
}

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
