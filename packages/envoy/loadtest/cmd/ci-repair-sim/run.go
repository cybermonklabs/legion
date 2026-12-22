package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/githubappjwt"
)

// runOptions are run's flags.
type runOptions struct {
	listener, secretFile, keyFile, addr, database, natsURL, dispatchURL, out, startFile string
	fixtures, repairSource, phases                                                      string
	seed                                                                                uint64
	tail, lead, refuseLimit                                                             time.Duration
	concurrency                                                                         int
}

// runCmd serves the stand-in, waits for -start-file, generates the world and sends its deliveries,
// writes the pull requests' heads, and observes the repair until every withheld object it owes is
// applied or -tail passes after the last delivery; then writes what it saw to -out.
func runCmd(ctx context.Context, args []string) error {
	var o runOptions
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.StringVar(&o.listener, "listener", "", "the listener's GitHub webhook URL")
	fs.StringVar(&o.secretFile, "secret-file", "", "file holding the webhook secret")
	fs.StringVar(&o.keyFile, "key", "", "the App's private key (keygen), whose JWTs the stand-in accepts")
	fs.StringVar(&o.addr, "addr", "127.0.0.1:19040", "the stand-in's listen address")
	fs.StringVar(&o.database, "database", "", "Dispatch's database URL")
	fs.StringVar(&o.natsURL, "nats", "", "the hub's NATS URL")
	fs.StringVar(&o.dispatchURL, "dispatch", "", "Dispatch's base URL, for /metrics")
	fs.StringVar(&o.out, "out", "", "the directory to write the run's files to")
	fs.StringVar(&o.startFile, "start-file", "", "the traffic starts once this file exists, and no earlier than the time (RFC 3339) it holds")
	fs.StringVar(&o.fixtures, "fixtures", filepath.Join("scripts", "fixtures", "github", "recorded"), "the recorded bodies, relative to packages/envoy")
	fs.StringVar(&o.repairSource, "repair-source", "", "internal/dispatch/cievents/repair.go, whose dueNeeds query the backlog sampler runs")
	fs.StringVar(&o.phases, "phases", "1x=1h,10x=3h,1x-after=2h", "the phases: name=duration, scale from the name's NNx")
	fs.Uint64Var(&o.seed, "seed", 1, "the world's random seed")
	fs.DurationVar(&o.tail, "tail", 90*time.Minute, "the longest the run observes after its last delivery")
	fs.DurationVar(&o.lead, "lead", 3*time.Minute, "from the world's generation to its traffic's start")
	fs.IntVar(&o.concurrency, "concurrency", 512, "sends in flight at once")
	fs.DurationVar(&o.refuseLimit, "refuse-limit", 10*time.Minute, "stop the run once the listener has refused every send this long")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if o.listener == "" || o.secretFile == "" || o.keyFile == "" || o.database == "" || o.natsURL == "" || o.dispatchURL == "" || o.out == "" || o.startFile == "" {
		return errors.New("run needs -listener, -secret-file, -key, -database, -nats, -dispatch, -out and -start-file")
	}
	secret, err := os.ReadFile(o.secretFile)
	if err != nil {
		return err
	}
	keyText, err := os.ReadFile(o.keyFile)
	if err != nil {
		return err
	}
	key, err := githubappjwt.ParseKey(string(keyText))
	if err != nil {
		return fmt.Errorf("%s: %w", o.keyFile, err)
	}
	phases, err := parsePhases(o.phases)
	if err != nil {
		return err
	}
	shapes, err := loadShapes()
	if err != nil {
		return err
	}
	cfg := DefaultConfig(o.seed, time.Time{})
	cfg.Phases, cfg.Fixtures = phases, o.fixtures
	if err := os.MkdirAll(o.out, 0o755); err != nil {
		return err
	}
	requests, err := newJSONL(filepath.Join(o.out, "requests.jsonl"))
	if err != nil {
		return err
	}
	defer requests.Close()
	standIn := NewStandIn(NewWorld(cfg), &key.PublicKey, time.Now)
	standIn.Sink(func(line RequestLine) { requests.Write(line) })
	listener, err := net.Listen("tcp", o.addr)
	if err != nil {
		return err
	}
	server := &http.Server{Handler: standIn, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = server.Serve(listener) }()
	defer server.Close()
	fmt.Println("stand-in ready on", o.addr)

	for {
		if _, err := os.Stat(o.startFile); err == nil {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	notBefore, err := startNotBefore(o.startFile)
	if err != nil {
		return err
	}
	generated := time.Now()
	cfg.Start = trafficStart(generated.Add(o.lead), notBefore)
	world := Generate(shapes, cfg)
	bodies, err := BodiesOf(world)
	if err != nil {
		return err
	}
	standIn.SetWorld(world)
	fmt.Printf("world generated in %s: %d heads, %d runs, %d deliveries; traffic starts at %s (the start file's earliest: %s)\n",
		time.Since(generated).Round(time.Millisecond), len(world.Heads), len(world.Runs), len(world.Deliveries), cfg.Start.Format(time.RFC3339),
		earliestText(notBefore))
	if time.Now().After(cfg.Start) {
		fmt.Printf("WARNING: the world took past its start (%s) to generate; its first deliveries go out late\n", cfg.Start.Format(time.RFC3339))
	}
	if err := writeJSON(filepath.Join(o.out, "world.json"), summarize(world)); err != nil {
		return err
	}

	pool, err := pgxpool.New(ctx, o.database)
	if err != nil {
		return err
	}
	defer pool.Close()
	nc, err := nats.Connect(o.natsURL, nats.Name("ci-repair-sim"))
	if err != nil {
		return err
	}
	defer nc.Close()
	obs := &observers{o: o, world: world, pool: pool, nc: nc}
	if o.repairSource != "" {
		if obs.query, err = stepQuery(o.repairSource); err != nil {
			return err
		}
	}
	if err := obs.start(ctx); err != nil {
		return err
	}
	sender := NewSender(world, bodies, o.listener, strings.TrimSpace(string(secret)), o.concurrency)
	obs.sender = sender
	sending, stopSending := context.WithCancel(ctx)
	var stopped atomic.Pointer[string]
	go heartbeat(sending, "sending", time.Now(), sender, obs, len(world.Deliveries))
	go watchRefusals(sending, sender.Refusing, o.refuseLimit, 15*time.Second, func(reason string) {
		stopped.Store(&reason)
		stopSending()
	})
	sender.Run(sending)
	stopSending()
	if reason := stopped.Load(); reason != nil {
		// A run whose every send is refused measures nothing more: it writes what it saw and
		// stops, so its files outlive the pod, and its report reads UNKNOWN, never a pass.
		fmt.Printf("STOPPED: %s; %s\n", *reason, obs.streamState())
		obs.stop()
		return errors.Join(fmt.Errorf("the run stopped: %s", *reason), obs.write(standIn.Requests()), writeEnded(o.out, *reason))
	}
	last := time.Now()
	fmt.Println("every delivery sent at", last.UTC().Format(time.RFC3339))

	// The tail: the heads still running finish in the world already; observe until every owed
	// object is applied and 20 minutes have passed, or -tail does.
	waiting, stopWaiting := context.WithCancel(ctx)
	go heartbeat(waiting, "waiting for the owed objects", last, sender, obs, len(world.Deliveries))
	defer stopWaiting()
	for time.Since(last) < o.tail {
		if time.Since(last) > 20*time.Minute && obs.allApplied() {
			break
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
	obs.stop()
	return errors.Join(obs.write(standIn.Requests()), writeEnded(o.out, ""))
}

// writeEnded writes ended.json: whether the run sent every delivery and observed its tail
// (complete), or the reason it stopped before that. The report reads the run's end from it.
func writeEnded(out, stopped string) error {
	return writeJSON(filepath.Join(out, "ended.json"), struct {
		Complete bool   `json:"complete"`
		Stopped  string `json:"stopped,omitempty"`
	}{stopped == "", stopped})
}

// startNotBefore is the time the start file holds (RFC 3339), zero where it holds none. The harness
// writes the time 6 minutes after the CI lane's activation returned, so every GitHub time of the
// traffic is more than 5 minutes after the activation's database time: the margin past which
// INFRA-7179's rule (spec v26) counts a fact as made after the activation.
func startNotBefore(path string) (time.Time, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return time.Time{}, err
	}
	text := strings.TrimSpace(string(b))
	if text == "" {
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}, fmt.Errorf("the start file %s: %w", path, err)
	}
	return t, nil
}

// trafficStart is the traffic's start: earliest, or notBefore where that is later, rounded up to a
// whole second, as GitHub's times are.
func trafficStart(earliest, notBefore time.Time) time.Time {
	start := earliest
	if notBefore.After(start) {
		start = notBefore
	}
	if whole := start.Truncate(time.Second); whole.Before(start) {
		return whole.Add(time.Second)
	}
	return start
}

// earliestText is the start file's time in RFC 3339, or "none" where the file holds no time.
func earliestText(t time.Time) string {
	if t.IsZero() {
		return "none"
	}
	return t.UTC().Format(time.RFC3339Nano)
}

// parsePhases reads "name=duration,…", each name's scale its leading NNx ("10x" is 10).
func parsePhases(s string) ([]Phase, error) {
	var phases []Phase
	for _, part := range strings.Split(s, ",") {
		name, raw, ok := strings.Cut(part, "=")
		d, err := time.ParseDuration(raw)
		if !ok || err != nil || d <= 0 {
			return nil, fmt.Errorf("-phases: %q is not name=duration", part)
		}
		var scale float64
		if _, err := fmt.Sscanf(name, "%gx", &scale); err != nil || scale <= 0 {
			return nil, fmt.Errorf("-phases: %q names no scale such as 10x", name)
		}
		phases = append(phases, Phase{Name: name, Duration: d, Scale: scale})
	}
	return phases, nil
}

// jsonl writes one JSON line at a time, each flushed, under a lock.
type jsonl struct {
	mu sync.Mutex
	f  *os.File
	w  *bufio.Writer
}

func newJSONL(path string) (*jsonl, error) {
	f, err := os.Create(path)
	if err != nil {
		return nil, err
	}
	return &jsonl{f: f, w: bufio.NewWriter(f)}, nil
}

func (j *jsonl) Write(v any) {
	b, err := json.Marshal(v)
	if err != nil {
		b, _ = json.Marshal(map[string]string{"error": err.Error()})
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	_, _ = j.w.Write(append(b, '\n'))
	_ = j.w.Flush()
}

func (j *jsonl) Close() error {
	j.mu.Lock()
	defer j.mu.Unlock()
	_ = j.w.Flush()
	return j.f.Close()
}

func writeJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(b, '\n'), 0o644)
}

// WorldSummary is what world.json holds: the run's phases, start and end, its counts, and the skew
// it drew between related deliveries.
type WorldSummary struct {
	Start, End   time.Time
	Phases       []Phase
	Seed         uint64
	Heads        map[string]int
	Runs, ReRuns int
	CheckRuns    int
	Deliveries   map[string]int
	Withheld     map[string]int
	QuietHeads   map[string]int
	PullRequests int
	Merged       int
	Skew         SkewSummary
}

func summarize(w *World) WorldSummary {
	s := WorldSummary{Start: w.Config.Start, End: w.Config.End(), Phases: w.Config.Phases, Seed: w.Config.Seed,
		Heads: map[string]int{}, Deliveries: map[string]int{}, Withheld: map[string]int{}, QuietHeads: map[string]int{},
		PullRequests: len(w.PRs), Skew: w.skewSummary()}
	for _, h := range w.Heads {
		s.Heads[h.Kind]++
		if h.Quiet != "" {
			s.QuietHeads[h.Quiet+" "+h.Kind]++
		}
	}
	for _, r := range w.Runs {
		s.Runs++
		if r.ReRun != nil {
			s.ReRuns++
		}
		for _, a := range r.Attempts {
			s.CheckRuns += len(a.Jobs)
		}
	}
	for _, d := range w.Deliveries {
		s.Deliveries[d.Kind+" "+d.Action]++
		if d.Withheld != "" {
			s.Withheld[d.Withheld+" "+d.Kind+" "+d.Action]++
		}
	}
	for _, pr := range w.PRs {
		if !pr.MergedAt.IsZero() {
			s.Merged++
		}
	}
	return s
}

// observers watch the run: the pull requests' heads they write into pull_request_heads, the repair
// messages on the lane, Dispatch's metrics and dispatch-ci every 10 s, the step's due backlog every
// minute, and every 30 s whether each withheld object is applied in the record.
type observers struct {
	o      runOptions
	world  *World
	pool   *pgxpool.Pool
	nc     *nats.Conn
	query  string
	sender *Sender

	cancel context.CancelFunc
	wg     sync.WaitGroup

	mu      sync.Mutex
	repairs []RepairLine
	items   []*Item
	files   []*jsonl
}

// RepairLine is one repair message the step published on the lane.
type RepairLine struct {
	Received      time.Time `json:"received"`
	Kind          string    `json:"kind"`
	Repo          string    `json:"repo"`
	ObjectID      int64     `json:"object_id"`
	Attempt       int       `json:"attempt"`
	Need          string    `json:"need"`
	HeadSHA       string    `json:"head_sha"`
	Reason        string    `json:"reason"`
	ReadAt        time.Time `json:"read_at"`
	Status        int       `json:"status"`
	Phase         string    `json:"phase"`
	ListingLast   bool      `json:"listing_last,omitempty"`
	ListingResult string    `json:"listing_result,omitempty"`
}

func (ob *observers) start(ctx context.Context) error {
	ctx, ob.cancel = context.WithCancel(ctx)
	repairs, err := ob.file("repair.jsonl")
	if err != nil {
		return err
	}
	samples, err := ob.file("samples.jsonl")
	if err != nil {
		return err
	}
	backlog, err := ob.file("backlog.jsonl")
	if err != nil {
		return err
	}
	heads, err := ob.file("heads.jsonl")
	if err != nil {
		return err
	}
	sub, err := ob.nc.Subscribe("notifications.github.*.*.ci.repair", func(m *nats.Msg) {
		var envelope struct {
			Payload string `json:"payload"`
		}
		line := RepairLine{Received: time.Now().UTC()}
		if json.Unmarshal(m.Data, &envelope) == nil {
			if r, err := contracts.DecodeCIRepair([]byte(envelope.Payload)); err == nil {
				line.Kind, line.Repo, line.ObjectID, line.Attempt, line.Need, line.HeadSHA = r.Kind, r.Repo, r.ObjectID, r.Attempt, r.Need, r.HeadSHA
				line.Reason, line.ReadAt, line.Status, line.Phase = r.Reason, r.ReadAt, r.Status, r.Phase
				line.ListingLast, line.ListingResult = r.ListingLast, r.ListingResult
			}
		}
		repairs.Write(line)
		ob.mu.Lock()
		ob.repairs = append(ob.repairs, line)
		ob.mu.Unlock()
	})
	if err != nil {
		return err
	}
	go func() {
		<-ctx.Done()
		_ = sub.Unsubscribe()
	}()
	ob.items = ob.world.recallItems()
	ob.every(ctx, 10*time.Second, func() { samples.Write(ob.sample(ctx)) })
	if ob.query != "" {
		ob.every(ctx, time.Minute, func() { backlog.Write(readBacklog(ctx, ob.pool, ob.query, time.Now().UTC())) })
	}
	ob.every(ctx, 30*time.Second, func() { ob.watch(ctx) })
	ob.wg.Go(func() { ob.writeHeads(ctx, heads) })
	return nil
}

func (ob *observers) file(name string) (*jsonl, error) {
	f, err := newJSONL(filepath.Join(ob.o.out, name))
	if err == nil {
		ob.files = append(ob.files, f)
	}
	return f, err
}

func (ob *observers) every(ctx context.Context, period time.Duration, do func()) {
	ob.wg.Go(func() {
		ticker := time.NewTicker(period)
		defer ticker.Stop()
		for {
			do()
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
		}
	})
}

func (ob *observers) stop() {
	ob.cancel()
	ob.wg.Wait()
	for _, f := range ob.files {
		_ = f.Close()
	}
}

// Sample is one reading of Dispatch's metrics the report reads and of dispatch-ci.
type Sample struct {
	At         time.Time         `json:"at"`
	Metrics    map[string]string `json:"metrics,omitempty"`
	NumPending *uint64           `json:"num_pending,omitempty"`
	AckPending *int              `json:"num_ack_pending,omitempty"`
	Error      string            `json:"error,omitempty"`
}

// sampledMetrics are the metric names whose series a sample keeps.
var sampledMetrics = []string{"envoy_dispatch_ci_intake_lag_messages", "envoy_dispatch_ci_intake_oldest_pending_seconds",
	"envoy_dispatch_ci_repair_answers_total", "envoy_dispatch_ci_repair_gave_up_objects", "envoy_dispatch_github_requests_total"}

func (ob *observers) sample(ctx context.Context) Sample {
	s := Sample{At: time.Now().UTC(), Metrics: map[string]string{}}
	var problems []string
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(ob.o.dispatchURL, "/")+"/metrics", nil)
	if resp, err := http.DefaultClient.Do(req); err != nil {
		problems = append(problems, "metrics: "+err.Error())
	} else {
		b, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		for _, line := range strings.Split(string(b), "\n") {
			if strings.HasPrefix(line, "#") {
				continue
			}
			for _, name := range sampledMetrics {
				if strings.HasPrefix(line, name) {
					series, value, ok := strings.Cut(line, " ")
					if ok {
						s.Metrics[series] = value
					}
				}
			}
		}
	}
	if js, err := ob.nc.JetStream(); err != nil {
		problems = append(problems, "jetstream: "+err.Error())
	} else if info, err := js.ConsumerInfo("ENVOY_NOTIFICATIONS", "dispatch-ci", nats.Context(ctx)); err != nil {
		problems = append(problems, "dispatch-ci: "+err.Error())
	} else {
		s.NumPending, s.AckPending = &info.NumPending, &info.NumAckPending
	}
	s.Error = strings.Join(problems, "; ")
	return s
}

// headWrite is one write of a pull request's row: its opening, a push that makes its earlier head a
// former head, or its merge.
type headWrite struct {
	At   time.Time
	PR   *PullRequest
	Head *Head
	Kind string
}

// writeHeads writes each pull request's head into pull_request_heads at its time, as the delivery
// intake would from GitHub's pull_request deliveries, which the run does not send: the row with
// checked_at set and the build's attribution rule, so the delivery reconcile's head pass reads none
// of them from the stand-in, and ci_read_sha at the head, so the CI reconcile polls none of them.
func (ob *observers) writeHeads(ctx context.Context, log *jsonl) {
	var writes []headWrite
	for _, pr := range ob.world.PRs {
		for i, h := range pr.Heads {
			kind := "push"
			if i == 0 {
				kind = "open"
			}
			writes = append(writes, headWrite{At: h.At, PR: pr, Head: h, Kind: kind})
		}
		if !pr.MergedAt.IsZero() {
			writes = append(writes, headWrite{At: pr.MergedAt, PR: pr, Head: pr.Heads[len(pr.Heads)-1], Kind: "merge"})
		}
	}
	slices.SortStableFunc(writes, func(a, b headWrite) int { return a.At.Compare(b.At) })
	for _, w := range writes {
		if wait := time.Until(w.At); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		var err error
		switch w.Kind {
		case "open":
			_, err = ob.pool.Exec(ctx, `insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, event_at,
				checked_at, attribution_rule, ci_read_sha) values ($1, $2, $3, $4, 'main', 'open', $5, now(), $6, $3)`,
				w.PR.Repo, w.PR.Number, w.Head.SHA, fmt.Sprintf("pr-%d", w.PR.Number), w.At, delivery.AttributionRuleVersion)
		case "push":
			_, err = ob.pool.Exec(ctx, `with old as (
					select head_sha, event_at from pull_request_heads where repo = $1 and number = $2
				), former as (
					insert into pull_request_former_heads (repo, number, head_sha, event_at, left_at)
					select $1, $2, head_sha, event_at, $4 from old on conflict do nothing
				)
				update pull_request_heads set head_sha = $3, event_at = $4, checked_at = now(), ci_read_sha = $3
				where repo = $1 and number = $2`, w.PR.Repo, w.PR.Number, w.Head.SHA, w.At)
		case "merge":
			_, err = ob.pool.Exec(ctx, `update pull_request_heads set state = 'merged', merged_at = $3, event_at = $3, checked_at = now()
				where repo = $1 and number = $2`, w.PR.Repo, w.PR.Number, w.At)
		}
		line := map[string]any{"at": w.At, "kind": w.Kind, "repo": w.PR.Repo, "number": w.PR.Number, "head_sha": w.Head.SHA}
		if err != nil {
			line["error"] = err.Error()
		}
		log.Write(line)
	}
}
