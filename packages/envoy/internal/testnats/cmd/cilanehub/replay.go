package main

import (
	"bufio"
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
)

// replay sends signed GitHub webhook deliveries to a listener's /webhook/github at fixed rates, the
// load half of the rig (load.sh):
//
//	cilanehub replay -url <listener>/webhook/github -secret-file <file> -duration <d>
//	    [-corpus <dir> -corpus-rate <n/s>]
//	    [-class name=<n>,event=<e>,dir=<d>,glob=<g>,rate=<n/s>[,weights=<action>=<n>:...][,redeliver-every=<k>]]...
//	    [-heads-every <n>] [-concurrency <n>] [-sent <file>]
//
// -corpus is a webhook-corpus directory: its GitHub deliveries (deliveries.jsonl, the large ones
// left out) are the measured mix of every other GitHub event, sent in turn at -corpus-rate. Each
// -class is one more stream of deliveries, sent beside the corpus and every other class: the
// bodies of dir whose file names match glob, compacted as GitHub sends a body, sent in name order
// as event at rate a second. weights=<action>=<n>:... sends the class's bodies by the action each
// names in those proportions, evenly spread, in place of each body in turn; redeliver-every=k sends
// every k-th delivery of the class a second time right after its first answer, under the same
// delivery id, as GitHub redelivers. Each send is a new delivery: a fresh X-GitHub-Delivery and
// the body signed again with the secret in -secret-file, the target listener's webhook secret,
// which the command never prints. -heads-every n gives each check_run and check_suite body, of the
// corpus or of a class, a new head commit every n check runs, as a busy repository's pushes do.
// -sent writes one sentLine per answer.
//
// It prints, for each event and answer status, the count and the p50, p99 and largest answer time,
// then one line per send that failed, then for each class (corpus first, then each -class in turn)
// its requested rate, the sends its schedule asked for over -duration, those it issued, those it
// issued within its window (-duration and lateAfter from the start), those it issued more than
// lateAfter past their due time, the largest lateness of any in milliseconds, and the rate its
// window achieved. A send due while the sender was stopped, or while every slot of -concurrency
// was taken, goes out late, never dropped, up to the schedule's issueDeadline (the window and
// issueGrace), after which the replay sends nothing more. It exits 0 when every class issued every
// scheduled send, keepUpFloor of them within its window and its last within issueGrace after it,
// scheduled within rateTolerance of the requested rate, and every delivery was answered 2xx; 1
// when a class sent nothing or fell behind (early cancellation included), when its run is too
// short for its rate, when one was not answered 2xx or a send failed; and 2 on a usage error or an
// input it cannot read.
func replay(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	idle, err := peekConcurrency(args)
	if err != nil || idle < 1 {
		idle = defaultConcurrency
	}
	client := &http.Client{Transport: &http.Transport{MaxIdleConns: idle, MaxIdleConnsPerHost: idle, IdleConnTimeout: 90 * time.Second}}
	if code := runReplay(ctx, args, os.Stdout, os.Stderr, client); code != 0 {
		return exitCode(code)
	}
	return nil
}

const defaultConcurrency = 256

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
	return defaultConcurrency, nil
}

// class is one -class flag: name, the event its bodies are sent as, the directory and glob they are
// read from, the rate a second, the action weights ("" for each body in turn) and redeliverEvery.
type class struct {
	name, event, dir, glob string
	rate                   float64
	weights                string
	redeliverEvery         int
}

// classFlags is the repeated -class flag.
type classFlags []class

func (c *classFlags) String() string { return fmt.Sprint(len(*c), " classes") }

// Set parses one -class value: comma-separated key=value fields, each key once, with name, event,
// dir, glob and rate required.
func (c *classFlags) Set(value string) error {
	var out class
	seen := map[string]bool{}
	for field := range strings.SplitSeq(value, ",") {
		key, v, ok := strings.Cut(field, "=")
		if !ok || v == "" {
			return fmt.Errorf("-class field %q is no key=value", field)
		}
		if seen[key] {
			return fmt.Errorf("-class names %s twice", key)
		}
		seen[key] = true
		switch key {
		case "name":
			out.name = v
		case "event":
			out.event = v
		case "dir":
			out.dir = v
		case "glob":
			out.glob = v
		case "rate":
			rate, err := strconv.ParseFloat(v, 64)
			if err != nil || rate <= 0 {
				return fmt.Errorf("-class rate %q is no rate above 0", v)
			}
			out.rate = rate
		case "weights":
			out.weights = v
		case "redeliver-every":
			k, err := strconv.Atoi(v)
			if err != nil || k < 0 {
				return fmt.Errorf("-class redeliver-every %q is no whole number of 0 or more", v)
			}
			out.redeliverEvery = k
		default:
			return fmt.Errorf("-class field %q is none of name, event, dir, glob, rate, weights, redeliver-every", key)
		}
	}
	for _, required := range []string{"name", "event", "dir", "glob", "rate"} {
		if !seen[required] {
			return fmt.Errorf("-class %q names no %s", value, required)
		}
	}
	if out.name == corpusClass {
		return fmt.Errorf("-class name %q is the corpus's", corpusClass)
	}
	for _, earlier := range *c {
		if earlier.name == out.name {
			return fmt.Errorf("two -class flags are named %q", out.name)
		}
	}
	*c = append(*c, out)
	return nil
}

// corpusClass is the class name of the corpus's deliveries in the report and in -sent.
const corpusClass = "corpus"

type replayOptions struct {
	url, secretFile, corpus, sentFile string
	corpusRate                        float64
	duration                          time.Duration
	concurrency, headsEvery           int
	classes                           classFlags
}

func runReplay(ctx context.Context, args []string, stdout, stderr io.Writer, client *http.Client) int {
	o, err := parseReplay(args, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "cilanehub replay: %v\n", err)
		return 2
	}
	secret, err := os.ReadFile(o.secretFile)
	if err != nil {
		fmt.Fprintf(stderr, "cilanehub replay: read -secret-file: %v\n", err)
		return 2
	}
	type stream struct {
		name           string
		deliveries     []delivery
		rate           float64
		redeliverEvery int
	}
	var streams []stream
	if o.corpus != "" {
		corpus, err := readCorpus(o.corpus)
		if err != nil {
			fmt.Fprintf(stderr, "cilanehub replay: -corpus: %v\n", err)
			return 2
		}
		streams = append(streams, stream{name: corpusClass, deliveries: corpus, rate: o.corpusRate})
	}
	for _, c := range o.classes {
		bodies, err := readBodyFiles(c.dir, c.glob, c.event)
		if err == nil && len(bodies) == 0 {
			err = fmt.Errorf("no file matches %s in %s", c.glob, c.dir)
		}
		if err == nil && c.weights != "" {
			bodies, err = weighted(bodies, c.weights)
		}
		if err != nil {
			fmt.Fprintf(stderr, "cilanehub replay: -class %s: %v\n", c.name, err)
			return 2
		}
		streams = append(streams, stream{name: c.name, deliveries: bodies, rate: c.rate, redeliverEvery: c.redeliverEvery})
	}
	r := replayer{sender: sender{url: o.url, secret: strings.TrimSpace(string(secret)), client: client}, slots: make(chan struct{}, o.concurrency), headsEvery: o.headsEvery}
	if o.sentFile != "" {
		f, err := os.Create(o.sentFile)
		if err != nil {
			fmt.Fprintf(stderr, "cilanehub replay: -sent: %v\n", err)
			return 2
		}
		r.sent = bufio.NewWriterSize(f, 1<<20)
		defer func() { _ = r.sent.Flush(); _ = f.Close() }()
	}
	// Every class's schedule starts now and ends on its last arrival's timer; ctx (the signal) stops
	// them early.
	start := time.Now()
	counts := make([]classCount, len(streams))
	var wg sync.WaitGroup
	for i, s := range streams {
		wg.Go(func() { counts[i] = r.send(ctx, start, s.name, s.deliveries, s.rate, s.redeliverEvery, o.duration) })
	}
	wg.Wait()
	r.inflight.Wait()
	return replayReport(stdout, r.answers, counts)
}

// weighted returns the schedule of bodies that spec ("completed=40901:queued=40415:...") gives:
// one cycle of smooth weighted round robin over the actions, each slot naming the first body (in
// name order) of that action, so each action comes at its share and evenly spread.
func weighted(bodies []delivery, spec string) ([]delivery, error) {
	byAction := map[string]delivery{}
	for _, d := range bodies {
		if _, ok := byAction[d.action]; !ok {
			byAction[d.action] = d
		}
	}
	type entry struct {
		d               delivery
		weight, current int
	}
	var entries []*entry
	total := 0
	for part := range strings.SplitSeq(spec, ":") {
		name, value, ok := strings.Cut(strings.TrimSpace(part), "=")
		w, err := strconv.Atoi(value)
		if !ok || err != nil || w <= 0 {
			return nil, fmt.Errorf("weight %q is no action=n with n above 0", part)
		}
		d, ok := byAction[name]
		if !ok {
			return nil, fmt.Errorf("weight %q names an action no body has", part)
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

func parseReplay(args []string, stderr io.Writer) (replayOptions, error) {
	var o replayOptions
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.url, "url", "", "the listener's GitHub webhook URL, ending /webhook/github")
	fs.StringVar(&o.secretFile, "secret-file", "", "a file holding the listener's GitHub webhook secret")
	fs.StringVar(&o.corpus, "corpus", "", "a webhook-corpus directory, whose GitHub deliveries are the mix of other events")
	fs.Float64Var(&o.corpusRate, "corpus-rate", 0, "corpus deliveries a second")
	fs.Var(&o.classes, "class", "name=<n>,event=<e>,dir=<d>,glob=<g>,rate=<n/s>[,weights=<action>=<n>:...][,redeliver-every=<k>]; repeat for more classes")
	fs.DurationVar(&o.duration, "duration", 0, "how long to send")
	fs.IntVar(&o.concurrency, "concurrency", defaultConcurrency, "sends in flight at most")
	fs.StringVar(&o.sentFile, "sent", "", "a file to write one JSON line per answer to")
	fs.IntVar(&o.headsEvery, "heads-every", 0, "give check_run/check_suite bodies a new head SHA every n check runs; 0 sends them as they are")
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
	case o.corpus == "" && len(o.classes) == 0:
		return o, errors.New("name -corpus, a -class or more")
	case o.corpus != "" && o.corpusRate <= 0:
		return o, errors.New("-corpus needs -corpus-rate above 0")
	case o.concurrency < 1 || o.headsEvery < 0:
		return o, errors.New("-concurrency must be 1 or more and -heads-every 0 or more")
	}
	return o, nil
}

// corpusLine is the part of a deliveries.jsonl line replay reads (webhook-corpus's deliveryLine).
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
		name := strings.TrimSuffix(filepath.Base(line.Body), ".json")
		out = append(out, delivery{event: line.Event, action: line.Action, name: name, body: body, headers: headers})
	}
	if err := lines.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, errors.New("no GitHub delivery in deliveries.jsonl")
	}
	return out, nil
}

// replayer sends deliveries and keeps their answers.
type replayer struct {
	sender
	slots      chan struct{}
	inflight   sync.WaitGroup
	mu         sync.Mutex
	answers    []sentLine
	sent       *bufio.Writer
	headsEvery int
	checkRuns  atomic.Int64
}

// classCount is one class's requested rate and what its schedule did.
type classCount struct {
	name string
	rate float64
	scheduleResult
}

// rateTolerance is how far below the requested rate a class's schedule, its scheduled sends over
// the run's duration, may fall: a run too short to hold a whole number of arrivals near the rate
// fails rather than passing on a rounded-down schedule.
const rateTolerance = 0.01

// send sends deliveries in turn from start at rate a second over duration on schedule, each under a
// new delivery id, and with redeliverEvery above 0 every redeliverEvery-th one again under its id
// once it is answered. An arrival that finds every slot of -concurrency taken waits for one and
// goes out late; the signal or the schedule's issueDeadline ends the wait, and the arrival is never
// sent.
func (r *replayer) send(ctx context.Context, start time.Time, name string, deliveries []delivery, rate float64, redeliverEvery int, duration time.Duration) classCount {
	wait, cancel := context.WithDeadline(ctx, start.Add(issueDeadline(duration)))
	defer cancel()
	return classCount{name: name, rate: rate, scheduleResult: schedule(ctx, start, rate, duration, func(n int) bool {
		select {
		case r.slots <- struct{}{}:
		default:
			select {
			case r.slots <- struct{}{}:
			case <-wait.Done():
				return false
			}
		}
		d := deliveries[n%len(deliveries)]
		again := redeliverEvery > 0 && (n+1)%redeliverEvery == 0
		r.inflight.Go(func() {
			defer func() { <-r.slots }()
			id := uuid.NewString()
			d := r.vary(d)
			r.keep(r.post(name, d, id, false))
			if again {
				r.keep(r.post(name, d, id, true))
			}
		})
		return true
	})}
}

func (r *replayer) keep(line sentLine) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.answers = append(r.answers, line)
	if r.sent == nil {
		return
	}
	b, _ := json.Marshal(line)
	_, _ = r.sent.Write(append(b, '\n'))
}

// vary gives a check_run or check_suite body the head SHA of the current head, a new one every
// headsEvery check runs, and a check run the id of its pair (created, completed), and returns d with
// that body; any other delivery, or headsEvery 0, it returns as it is.
func (r *replayer) vary(d delivery) delivery {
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
	sum := sha1.Sum([]byte("replay-head-" + strconv.FormatInt(head, 10)))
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

// replayReport prints the answers by event and status with their answer times, then each failed
// send, then each class's schedule against what it sent, and returns the exit code: 0 when every
// class kept up with its schedule (scheduleResult.behind), scheduled within rateTolerance of its
// rate, and every answer was 2xx, 1 otherwise. Each class's row reports its sends later than
// lateAfter and the largest lateness, which judge nothing.
func replayReport(w io.Writer, answers []sentLine, classes []classCount) int {
	type key struct {
		event  string
		status int
	}
	groups := map[key][]float64{}
	code := 0
	for _, a := range answers {
		groups[key{a.Event, a.Status}] = append(groups[key{a.Event, a.Status}], a.MS)
		if !a.ok() {
			code = 1
		}
	}
	keys := slices.SortedFunc(maps.Keys(groups), func(a, b key) int {
		if c := strings.Compare(a.event, b.event); c != 0 {
			return c
		}
		return a.status - b.status
	})
	ms := func(v float64) time.Duration {
		return time.Duration(v * float64(time.Millisecond)).Round(time.Millisecond)
	}
	fmt.Fprintln(w, "event\tstatus\tcount\tp50\tp99\tmax")
	for _, k := range keys {
		took := groups[k]
		slices.Sort(took)
		fmt.Fprintf(w, "%s\t%d\t%d\t%s\t%s\t%s\n", k.event, k.status, len(took), ms(nearestRank(took, 0.50)), ms(nearestRank(took, 0.99)), ms(took[len(took)-1]))
	}
	for _, a := range answers {
		if a.Err != "" {
			fmt.Fprintf(w, "failed %s: %s\n", a.Event, a.Err)
		}
	}
	fmt.Fprintln(w, "class\trequested/s\tscheduled\tissued\tin_window\tlate\tmax_late_ms\tachieved/s")
	for _, c := range classes {
		achieved := float64(c.inWindow) / c.duration.Seconds()
		fmt.Fprintf(w, "%s\t%.2f\t%d\t%d\t%d\t%d\t%d\t%.2f\n", c.name, c.rate, c.scheduled, c.issued, c.inWindow, c.late, c.maxLate.Milliseconds(), achieved)
	}
	for _, c := range classes {
		scheduledRate := float64(c.scheduled) / c.duration.Seconds()
		switch behind := c.behind(); {
		case c.issued == 0:
			fmt.Fprintf(w, "incomplete: %s sent nothing (%d scheduled)\n", c.name, c.scheduled)
			code = 1
		case behind != "":
			fmt.Fprintf(w, "incomplete: %s %s\n", c.name, behind)
			code = 1
		case scheduledRate < c.rate*(1-rateTolerance):
			fmt.Fprintf(w, "incomplete: %s schedules %.2f/s, below %.2f/s less %.0f%%: the run is too short for its rate\n", c.name, scheduledRate, c.rate, rateTolerance*100)
			code = 1
		}
	}
	fmt.Fprintf(w, "sent %d\n", len(answers))
	return code
}
