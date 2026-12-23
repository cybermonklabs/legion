package mergestate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"math/big"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/modelreplay"
)

// TestMergeStateAgreesWithTheModel replays traces of the stall-notice-envoy model's conformance
// instance against this package: each delivery the model hands the listener goes to
// Listener.Observe as the webhook route hands it, each scan to the listener's scan of one pull
// request, each read to Dispatch's reader (take, a GraphQL answer of the model's GitHub that
// ParseAnswer reads, then apply), each publish to the listener's publish, and each tick moves the
// clock 30 seconds. After every step it compares each pull request's record, whether its read is
// due, its claim, and the events published with the model's state; it fails at the first step where
// a subscribed session is owed an event Go did not publish, or where Go did anything the model
// does not.
func TestMergeStateAgreesWithTheModel(t *testing.T) {
	opts := modelreplay.RunOptions{
		Main:   "tests/models/stall-notice-envoy/stall_notice_envoy_checks.qnt",
		Module: "stall_notice_envoy_conformance",
		Seed:   "0x51a7", Traces: 100, Samples: 1000, Steps: 80,
	}
	if os.Getenv("MODELS_DEPTH") != "deep" {
		opts.Traces, opts.Samples = 4, 40
	}
	t.Logf("Quint replay seed=%s, traces=%d, samples=%d, steps=%d", opts.Seed, opts.Traces, opts.Samples, opts.Steps)
	runner := modelreplay.Quint(t)
	replayed, decided := 0, 0
	taken := map[string]int{}
	for _, fixture := range []struct {
		options modelreplay.RunOptions
		states  int
	}{
		{modelreplay.RunOptions{Main: opts.Main, Module: "stall_notice_envoy_delivery_replay", Seed: opts.Seed, Traces: 1, Samples: 1, Steps: 27}, 28},
		{modelreplay.RunOptions{Main: opts.Main, Module: "stall_notice_envoy_lifetime_replay", Seed: opts.Seed, Traces: 1, Samples: 1, Steps: 28}, 29},
		{modelreplay.RunOptions{Main: opts.Main, Module: "stall_notice_envoy_compacted_confirmation_replay", Seed: opts.Seed, Traces: 1, Samples: 1, Steps: 23}, 24},
		{modelreplay.RunOptions{Main: opts.Main, Module: "stall_notice_envoy_unread_expiry_replay", Seed: opts.Seed, Traces: 1, Samples: 1, Steps: 17}, 18},
		{opts, 0},
	} {
		traces := runner.Run(t, fixture.options)
		if len(traces) != fixture.options.Traces {
			t.Fatalf("%s returned %d traces, want %d", fixture.options.Module, len(traces), fixture.options.Traces)
		}
		for _, trace := range traces {
			if fixture.states != 0 && len(trace.States) != fixture.states {
				t.Fatalf("%s stopped early: states=%d, want %d", fixture.options.Module, len(trace.States), fixture.states)
			}
			for _, state := range trace.States {
				taken[state.Action]++
			}
			var w *world
			if !t.Run(trace.Name, func(t *testing.T) {
				w = newWorld(t)
				modelreplay.Replay(t, trace, w.step)
			}) {
				return
			}
			replayed++
			decided += w.published
		}
	}
	// A replay in which no event was ever published, or no late subscriber copied, compares nothing
	// the claims rest on.
	for _, action := range []string{"publish", "crashOnPublish", "copyToLateSubscriber", "applyBaseEvent", "scan", "tick", "readPass", "applyPass", "deliver", "merge", "closedRetentionPasses", "prune"} {
		if taken[action] == 0 {
			t.Errorf("no trace of %d took %s: the replay compared none of it", replayed, action)
		}
	}
	if decided == 0 {
		t.Fatalf("no trace of %d published an event: the replay compared no confirmed conflict", replayed)
	}
	t.Logf("%d traces replayed, %d events published or copied; actions taken: %v", replayed, decided, taken)
}

// The model's pull requests are A and B of o/r on base main; head k is the commit "head<k>".
const (
	replayOwner = "o"
	replayRepo  = "r"
	replayBase  = "main"
)

var replayNumbers = map[string]string{"A": "1", "B": "2"}

func pr(name string) PullRequest {
	return PullRequest{Owner: replayOwner, Repo: replayRepo, Number: replayNumbers[name]}
}

// number is the pull request's number as a decoded webhook body holds it.
func number(name string) float64 {
	n, _ := strconv.Atoi(replayNumbers[name])
	return float64(n)
}

func sha(h int) string { return "head" + strconv.Itoa(h) }

func headOf(s string) (int, bool) {
	n, err := strconv.Atoi(strings.TrimPrefix(s, "head"))
	return n, err == nil && strings.HasPrefix(s, "head")
}

// world is Envoy under replay: the bucket, the listener over it, the model's GitHub and
// subscribers, Dispatch's reads in flight, and what the listener published.
type world struct {
	clock       time.Time
	bucket      *memBucket
	listener    *Listener
	github      map[string]ghPull
	subs        map[string]bool
	session     map[string]int
	readStarted chan struct{}
	retirement  map[string]time.Time
	readRelease chan struct{}
	readDone    chan struct{}
	stream      *memStream
	prev        modelreplay.Record
	// published counts the events published, for the test's own check that it compared some.
	published int
}

type ghPull struct {
	state     string
	head      int
	conflicts bool
	computed  bool
}

func TestMain(m *testing.M) { os.Exit(testnats.Main(m)) }

func newWorld(t *testing.T) *world {
	conn := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(conn.Close)
	js, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddStream(&nats.StreamConfig{Name: "MERGE_MODEL", Subjects: []string{"notifications.>"}, Duplicates: 72 * time.Hour, MaxAge: 72 * time.Hour}); err != nil {
		t.Fatal(err)
	}
	w := &world{
		clock: time.Unix(100, 0), bucket: newMemBucket(), github: map[string]ghPull{}, subs: map[string]bool{}, session: map[string]int{},
		retirement: map[string]time.Time{},
		stream:     &memStream{stored: map[string]contracts.Envelope{}, js: js, consumers: map[int]*nats.Subscription{}, buffered: map[int][]contracts.Envelope{}, receipts: map[string]int{}},
	}
	w.listener = &Listener{Bucket: w.bucket, Subscribers: replaySubscribers{w}, Publisher: w.stream, Now: func() time.Time { return w.clock }, Log: slog.New(slog.DiscardHandler)}
	return w
}

// replaySubscribers answers from the model's subs.
type replaySubscribers struct{ w *world }

// sessionID is the model's session k as an Envoy session id.
func sessionID(k int) string { return "s" + strconv.Itoa(k) }

func (s replaySubscribers) Sessions(p PullRequest) []string {
	for name, n := range replayNumbers {
		if p.Owner == replayOwner && p.Repo == replayRepo && p.Number == n && s.w.subs[name] {
			return []string{sessionID(s.w.session[name])}
		}
	}
	return nil
}

func (s replaySubscribers) Subscriptions() ([]Subscription, error) {
	var out []Subscription
	for _, name := range slices.Sorted(maps.Keys(s.w.subs)) {
		if s.w.subs[name] {
			out = append(out, Subscription{PullRequest: pr(name), Sessions: []string{sessionID(s.w.session[name])}})
		}
	}
	return out, nil
}

// MergeStates answers as GitHub's GraphQL API would for the model's GitHub, through ParseAnswer.
func (w *world) MergeStates(ctx context.Context, owner, repo string, numbers []string) (map[string]Answer, error) {
	if err := CheckNumbers(numbers); err != nil {
		return nil, err
	}
	document := Query(numbers)
	pulls := map[string]any{}
	for _, n := range numbers {
		if !strings.Contains(document, "p"+n+": pullRequest(number: "+n+")") {
			return nil, fmt.Errorf("the query %q reads no alias of %s", document, n)
		}
		name := ""
		for k, v := range replayNumbers {
			if v == n {
				name = k
			}
		}
		g := w.github[name]
		mergeable := Unknown
		if g.computed && g.conflicts {
			mergeable = Conflicting
		} else if g.computed {
			mergeable = Mergeable
		}
		number, _ := strconv.Atoi(n)
		pulls["p"+n] = map[string]any{"number": number, "state": strings.ToUpper(g.state), "headRefOid": sha(g.head), "baseRefName": replayBase, "mergeable": mergeable}
	}
	body, err := json.Marshal(map[string]any{"data": map[string]any{"repository": pulls}})
	if err != nil {
		return nil, err
	}
	if w.readRelease != nil {
		close(w.readStarted)
		select {
		case <-w.readRelease:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	return ParseAnswer(owner, repo, numbers, body)
}

// step applies one model step to Go and compares the states.
func (w *world) step(state modelreplay.State) error {
	defer func() { w.prev = state.Vars }()
	name, _ := pick(state.NondetPicks, "i")
	ctx := context.Background()
	switch state.Action {
	case "init", "pushHead", "pushHeadWith", "returnHead", "pushBase", "compute", "sameHeadEvent", "close", "merge", "reopen",
		"offline", "online", "leave", "subscribe", "stutter":
		// GitHub, the deliveries and the session are the environment: Go reads them as they stand.
	case "applyHeadEvent":
		heads := list(mapGet(record(varOf(w.prev, "net"))["heads"], name))
		if len(heads) == 0 {
			return fmt.Errorf("the model applied a delivery of %s with none on its way", name)
		}
		action, state := "synchronize", "open"
		if w.github[name].state != "open" {
			action, state = "closed", "closed"
		}
		body := map[string]any{
			"action":       action,
			"repository":   map[string]any{"name": replayRepo, "owner": map[string]any{"login": replayOwner}},
			"pull_request": map[string]any{"number": number(name), "state": state, "merged": w.github[name].state == "merged", "head": map[string]any{"sha": sha(toInt(heads[0]))}, "base": map[string]any{"ref": replayBase}},
		}
		if err := w.listener.Observe(ctx, "", "pull_request", body); err != nil {
			return fmt.Errorf("Observe(pull_request %s): %w", name, err)
		}
	case "applyBaseEvent":
		body := map[string]any{"ref": "refs/heads/" + replayBase, "repository": map[string]any{"name": replayRepo, "owner": map[string]any{"login": replayOwner}}}
		if err := w.listener.Observe(ctx, "", "push", body); err != nil {
			return fmt.Errorf("Observe(push): %w", err)
		}
	case "scan":
		if err := w.listener.scanOne(pr(name)); err != nil {
			return fmt.Errorf("scan %s: %w", name, err)
		}
	case "copyToLateSubscriber":
		if err := w.listener.copyOne(pr(name), replaySubscribers{w}.Sessions(pr(name))); err != nil {
			return fmt.Errorf("copy %s: %w", name, err)
		}
	case "publish", "crashOnPublish":
		rec, ok, err := w.read(name)
		if err != nil || !ok || (rec.Pending == nil && len(rec.Queued) == 0) {
			return fmt.Errorf("the model published %s's event, but Go's record holds none (kept %t, error %v)", name, ok, err)
		}
		publish := func() error {
			if rec.Pending != nil {
				return w.listener.publishOne(rec)
			}
			return w.listener.publishQueued(rec)
		}
		if state.Action == "publish" {
			err = publish()
		} else if len((replaySubscribers{w}).Sessions(rec.PullRequest)) != 0 || len(rec.Queued) != 0 {
			b := &failMarkBucket{memBucket: w.bucket}
			w.listener.Bucket = b
			w.listener.Publisher = publishHook{Publisher: w.stream, after: func() { b.fail = true }}
			err = publish()
			w.listener.Bucket, w.listener.Publisher = w.bucket, w.stream
			if err == nil {
				return errors.New("the publication crash control did not interrupt its mark")
			}
			err = nil
		}
		if err != nil {
			return err
		}
	case "readPass":
		w.readStarted, w.readRelease, w.readDone = make(chan struct{}), make(chan struct{}), make(chan struct{})
		reader := Reader{Bucket: func() (Bucket, error) { return w.bucket, nil }, GitHub: w, Now: func() time.Time { return w.clock }, Log: slog.New(slog.DiscardHandler)}
		go func() { reader.Pass(ctx); close(w.readDone) }()
		select {
		case <-w.readStarted:
		case <-w.readDone:
			return errors.New("Reader.Pass returned without the modeled query")
		case <-time.After(5 * time.Second):
			return errors.New("Reader.Pass never reached GitHub")
		}
	case "applyPass":
		close(w.readRelease)
		select {
		case <-w.readDone:
		case <-time.After(5 * time.Second):
			return errors.New("Reader.Pass did not finish the modeled query")
		}
		w.readRelease = nil
	case "deliver", "deliverWith":
		h := 0
		if v, ok := state.NondetPicks["h"].(modelreplay.Variant); ok {
			h = toInt(v.Value)
		}
		if err := w.stream.receive(replayNumbers[name], w.session[name], sha(h)); err != nil {
			return err
		}
	case "closedRetentionPasses":
		r, kept, err := w.read(name)
		if err != nil || !kept || r.ClosedAt == 0 {
			return fmt.Errorf("%s: no observed close to age: kept=%t closed-at=%d err=%v", name, kept, r.ClosedAt, err)
		}
		// This is the retirement clock only. Query/claim time and NATS's real clock do not move.
		w.retirement[name] = time.UnixMilli(r.ClosedAt).Add(ClosedRetention)
	case "prune":
		r, kept, err := w.read(name)
		if err != nil || !kept {
			return fmt.Errorf("%s: no retained terminal generation to prune: kept=%t err=%v", name, kept, err)
		}
		now := w.clock
		if cutoff, ok := w.retirement[name]; ok {
			now = cutoff
		}
		if !r.prunable(now) {
			return fmt.Errorf("%s: Go's observed generation is not eligible for modeled retirement", name)
		}
		if err := w.listener.pruneOne(pr(name), now); err != nil {
			return err
		}
		if !r.Merged {
			if err := w.stream.expireRetiredTransport(replayNumbers[name]); err != nil {
				return err
			}
		}
		delete(w.retirement, name)
	case "tick":
		w.clock = w.clock.Add(LadderWait)
	default:
		return fmt.Errorf("unrecognized stall-notice-envoy action %q", state.Action)
	}
	w.environment(state.Vars)
	return w.compare(state)
}

// environment copies the model's GitHub and subscriptions.
func (w *world) environment(vars modelreplay.Record) {
	for _, e := range mapOf(varOf(vars, "gh")) {
		g := record(e.Value)
		w.github[e.Key.(string)] = ghPull{state: g["state"].(string), head: toInt(g["head"]), conflicts: g["conflicts"].(bool), computed: g["computed"].(bool)}
	}
	for _, e := range mapOf(varOf(vars, "subs")) {
		w.subs[e.Key.(string)] = e.Value.(bool)
	}
	for _, e := range mapOf(varOf(vars, "session")) {
		w.session[e.Key.(string)] = toInt(e.Value)
	}
	for name, subscribed := range w.subs {
		s := w.session[name]
		if !subscribed || w.stream.consumers[s] != nil {
			continue
		}
		sub, err := w.stream.js.PullSubscribe(contracts.LegacyAgentSubject(sessionID(s)), "session-"+strconv.Itoa(s), nats.BindStream("MERGE_MODEL"), nats.DeliverNew(), nats.ManualAck())
		if err != nil {
			panic(err)
		}
		w.stream.consumers[s] = sub
	}
}

func (w *world) read(name string) (Record, bool, error) {
	value, _, err := w.bucket.Get(Key(pr(name)))
	if errors.Is(err, nats.ErrKeyNotFound) {
		return Record{}, false, nil
	}
	if err != nil {
		return Record{}, false, err
	}
	r, err := decode(Key(pr(name)), value)
	return r, err == nil, err
}

// compare holds Go's state to the model's after the step.
func (w *world) compare(state modelreplay.State) error {
	vars := state.Vars
	streams := mapOf(varOf(vars, "stream"))
	inflight := mapOf(varOf(vars, "inflight"))
	for _, e := range mapOf(varOf(vars, "rec")) {
		name := e.Key.(string)
		m := record(e.Value)
		r, kept, err := w.read(name)
		if err != nil {
			return err
		}
		if kept != m["kept"].(bool) {
			return fmt.Errorf("%s: Go keeps a record %t, the model %t", name, kept, m["kept"])
		}
		reading := len(list(mapGet(inflight, name))) > 0
		if kept {
			if err := w.compareRecord(name, r, m, reading); err != nil {
				return err
			}
		}
		// The reader takes exactly the records the model reads.
		modelDue := kept && !reading && toInt(m["interest"]) != 0 && !m["closed"].(bool) && !m["ladder"].(bool) &&
			(m["owed"].(bool) || (toInt(record(m["first"])["head"]) >= 0 && toInt(record(m["first"])["age"]) >= 2))
		if got := kept && r.Due(w.clock); got != modelDue {
			return fmt.Errorf("%s: Go's read is due %t, the model's %t (record %+v)", name, got, modelDue, r)
		}
		var published []string
		for _, env := range w.stream.stored {
			var payload Payload
			if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
				return err
			}
			if payload.Number != replayNumbers[name] {
				continue
			}
			published = append(published, payload.HeadSHA+"/"+strings.TrimPrefix(env.Topic, "notifications.agent.s"))
		}
		var want []string
		for _, item := range setOf(mapGet(streams, name)) {
			pair := item.(modelreplay.Tuple)
			want = append(want, sha(toInt(pair[0]))+"/"+strconv.Itoa(toInt(pair[1])))
		}
		sort.Strings(published)
		sort.Strings(want)
		if !slices.Equal(published, want) {
			return fmt.Errorf("%s: stored per-session heads %v, model %v", name, published, want)
		}
	}
	receipts := setOf(record(varOf(vars, "watch"))["receipts"])
	for key, count := range w.stream.receipts {
		if count != 1 {
			return fmt.Errorf("consumer receipt %s count %d, want 1", key, count)
		}
	}
	if len(receipts) != len(w.stream.receipts) {
		return fmt.Errorf("consumer receipts %v, model %v", w.stream.receipts, receipts)
	}
	for _, item := range receipts {
		triple := item.(modelreplay.Tuple)
		key := w.stream.receiptKey(replayNumbers[triple[0].(string)], toInt(triple[1]), sha(toInt(triple[2])))
		if w.stream.receipts[key] != 1 {
			return fmt.Errorf("consumer receipt %s count %d, want 1", key, w.stream.receipts[key])
		}
	}
	w.published = w.stream.published
	return nil
}

func (w *world) compareRecord(name string, r Record, m modelreplay.Record, reading bool) error {
	if r.Owed != m["owed"].(bool) {
		return fmt.Errorf("%s: Go owes a read %t, the model %t", name, r.Owed, m["owed"])
	}
	if ladder := ms(w.clock) < r.NextReadAt; ladder != m["ladder"].(bool) {
		return fmt.Errorf("%s: Go waits after an unknown answer %t, the model %t", name, ladder, m["ladder"])
	}
	if r.Closed != m["closed"].(bool) {
		return fmt.Errorf("%s: Go's record is closed %t, the model's %t", name, r.Closed, m["closed"])
	}
	first := record(m["first"])
	switch h := toInt(first["head"]); {
	case h < 0 && r.First != nil:
		return fmt.Errorf("%s: Go holds a first read of %s, the model none", name, r.First.Head)
	case h >= 0 && (r.First == nil || r.First.Head != sha(h)):
		return fmt.Errorf("%s: Go's first read is %+v, the model's of head %d", name, r.First, h)
	case h >= 0:
		age := min(2, int((ms(w.clock)-r.First.At)/LadderWait.Milliseconds()))
		if age != toInt(first["age"]) {
			return fmt.Errorf("%s: Go's first read is %d ticks old, the model's %d", name, age, toInt(first["age"]))
		}
	}
	var told []int
	for _, s := range r.Told {
		h, _ := headOf(s)
		told = append(told, h)
	}
	sort.Ints(told)
	if want := ints(setOf(m["told"])); !slices.Equal(told, want) {
		return fmt.Errorf("%s: Go told heads %v, the model %v", name, told, want)
	}
	switch p := toInt(m["pending"]); {
	case p < 0 && r.Pending != nil:
		return fmt.Errorf("%s: Go holds a pending event of %s, the model none", name, r.Pending.Head)
	case p >= 0 && (r.Pending == nil || r.Pending.Head != sha(p)):
		return fmt.Errorf("%s: Go's pending event is %+v, the model's of head %d", name, r.Pending, p)
	}
	switch s := toInt(m["standing"]); {
	case s < 0 && r.Standing != nil:
		return fmt.Errorf("%s: Go holds a standing conflict of %s, the model none", name, r.Standing.Head)
	case s >= 0 && (r.Standing == nil || r.Standing.Head != sha(s)):
		return fmt.Errorf("%s: Go's standing conflict is %+v, the model's of head %d", name, r.Standing, s)
	}
	var reached []string
	for _, k := range ints(setOf(m["reached"])) {
		reached = append(reached, sessionID(k))
	}
	if got := slices.Sorted(slices.Values(r.Reached)); !slices.Equal(got, reached) {
		return fmt.Errorf("%s: Go's event reached sessions %v, the model's %v", name, got, reached)
	}
	var queued, delivered []string
	for _, d := range r.Queued {
		queued = append(queued, d.Event.Head+"/"+d.Session)
	}
	for head, sessions := range r.Delivered {
		for _, session := range sessions {
			delivered = append(delivered, head+"/"+session)
		}
	}
	for _, pairs := range []struct {
		name  string
		got   []string
		model any
	}{{"queued", queued, m["prepared"]}, {"delivered", delivered, m["history"]}} {
		var want []string
		for _, item := range setOf(pairs.model) {
			pair := item.(modelreplay.Tuple)
			want = append(want, sha(toInt(pair[0]))+"/"+sessionID(toInt(pair[1])))
		}
		sort.Strings(pairs.got)
		sort.Strings(want)
		if !slices.Equal(pairs.got, want) {
			return fmt.Errorf("%s: Go's %s identities %v, the model's %v", name, pairs.name, pairs.got, want)
		}
	}
	if claimed := r.Claim != nil && ms(w.clock) < r.Claim.Until; claimed != reading {
		return fmt.Errorf("%s: Go's record is claimed %t, the model reads it %t", name, claimed, reading)
	}
	return nil
}

// memStream is the notification stream's part the listener publishes to: one stored copy for each
// dedupe key that names its event, as JetStream's Nats-Msg-Id keeps.
type memStream struct {
	stored          map[string]contracts.Envelope
	js              nats.JetStreamContext
	consumers       map[int]*nats.Subscription
	buffered        map[int][]contracts.Envelope
	receipts        map[string]int
	pendingSnapshot func(*nats.ConsumerInfo)
	transportEpochs map[string]int
	sequences       map[string]uint64
	published       int
}

func (s *memStream) Publish(env contracts.Envelope) error {
	if err := env.Validate(); err != nil {
		return err
	}
	if !contracts.DedupeKeyNamesTheUpstreamEvent(env) {
		return fmt.Errorf("the event %s carries a dedupe key %q the stream does not deduplicate by", env.Topic, env.DedupeKey)
	}
	key := env.Topic + "|" + env.DedupeKey
	if s.js != nil {
		body, err := json.Marshal(env)
		if err != nil {
			return err
		}
		var payload Payload
		if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
			return err
		}
		transportKey := key
		if epoch := s.transportEpochs[payload.Number]; epoch != 0 {
			// Closed-state compaction outlasts the stream window. Model forgotten
			// transport IDs without forgetting any consumer receipt identity.
			transportKey = "transport." + strconv.Itoa(epoch) + "." + key
		}
		ack, err := s.js.Publish(env.Topic, body, nats.MsgId(transportKey))
		if err != nil {
			return err
		}
		if ack.Duplicate {
			return nil
		}
		if s.sequences == nil {
			s.sequences = map[string]uint64{}
		}
		s.sequences[key] = ack.Sequence
	}
	s.stored[key] = env
	s.published++
	return nil
}

func (s *memStream) receive(number string, session int, head string) error {
	take := func() bool {
		for i, env := range s.buffered[session] {
			var payload Payload
			if json.Unmarshal([]byte(env.Payload), &payload) != nil {
				continue
			}
			if payload.Number == number && payload.HeadSHA == head {
				s.buffered[session] = slices.Delete(s.buffered[session], i, i+1)
				s.receipts[s.receiptKey(number, session, head)]++
				return true
			}
		}
		return false
	}
	if take() {
		return nil
	}
	sub := s.consumers[session]
	if sub == nil {
		return fmt.Errorf("no actual consumer for session %d", session)
	}
	info, err := sub.ConsumerInfo()
	if err != nil {
		return err
	}
	if s.pendingSnapshot != nil {
		s.pendingSnapshot(info)
	}
	// NumPending is only a snapshot. A publish acknowledgement can precede its update.
	batch := max(1, int(info.NumPending))
	deadline := time.Now().Add(time.Second)
	for {
		remaining := time.Until(deadline)
		if remaining <= 0 {
			return fmt.Errorf("session %d received no matching copy for PR %s/%s before the receipt deadline", session, number, head)
		}
		messages, err := sub.Fetch(batch, nats.MaxWait(remaining))
		if err != nil {
			return fmt.Errorf("session %d waiting for PR %s/%s: %w", session, number, head, err)
		}
		for _, message := range messages {
			var env contracts.Envelope
			if err := json.Unmarshal(message.Data, &env); err != nil {
				return err
			}
			if err := message.AckSync(); err != nil {
				return err
			}
			s.buffered[session] = append(s.buffered[session], env)
		}
		if take() {
			return nil
		}
		batch = 1
	}
}

func (s *memStream) receiptKey(number string, session int, head string) string {
	return number + "/" + strconv.Itoa(session) + "/" + head
}

// expireRetiredTransport projects sixty days onto this PR's transport state. It expires stored
// messages and buffered copies and models forgotten transport IDs without shortening NATS's
// duplicate window. Consumer receipt identities and counts survive unchanged.
func (s *memStream) expireRetiredTransport(number string) error {
	for key, env := range s.stored {
		var payload Payload
		if err := json.Unmarshal([]byte(env.Payload), &payload); err != nil {
			return err
		}
		if payload.Number != number {
			continue
		}
		if err := s.js.DeleteMsg("MERGE_MODEL", s.sequences[key]); err != nil {
			return err
		}
		delete(s.stored, key)
		delete(s.sequences, key)
	}
	for session, copies := range s.buffered {
		s.buffered[session] = slices.DeleteFunc(copies, func(env contracts.Envelope) bool {
			var payload Payload
			return json.Unmarshal([]byte(env.Payload), &payload) == nil && payload.Number == number
		})
	}
	if s.transportEpochs == nil {
		s.transportEpochs = map[string]int{}
	}
	s.transportEpochs[number]++
	return nil
}

// memBucket is a KV bucket in memory with JetStream's revision rules. It removes no key that
// expires (PutExpiring) but keeps its lifetime in ttls, so a test reads the lifetime a write asked
// for and the listener's own age check stands in for the server's removal.
type memBucket struct {
	revision uint64
	values   map[string]memValue
	ttls     map[string]time.Duration
}

type memValue struct {
	value    []byte
	revision uint64
}

func newMemBucket() *memBucket {
	return &memBucket{values: map[string]memValue{}, ttls: map[string]time.Duration{}}
}

func (b *memBucket) Get(key string) ([]byte, uint64, error) {
	v, ok := b.values[key]
	if !ok {
		return nil, 0, nats.ErrKeyNotFound
	}
	return slices.Clone(v.value), v.revision, nil
}

// GetFromLeader is Get: the bucket in memory is one copy, always current.
func (b *memBucket) GetFromLeader(key string) ([]byte, uint64, error) { return b.Get(key) }

func (b *memBucket) Create(key string, value []byte) (uint64, error) {
	if _, ok := b.values[key]; ok {
		return 0, nats.ErrKeyExists
	}
	b.revision++
	b.values[key] = memValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *memBucket) Update(key string, value []byte, last uint64) (uint64, error) {
	if v, ok := b.values[key]; !ok || v.revision != last {
		return 0, nats.ErrKeyRevisionMismatch
	}
	b.revision++
	b.values[key] = memValue{slices.Clone(value), b.revision}
	return b.revision, nil
}

func (b *memBucket) PutExpiring(key string, value []byte, ttl time.Duration) error {
	b.revision++
	b.values[key] = memValue{slices.Clone(value), b.revision}
	b.ttls[key] = ttl
	return nil
}

// Delete purges key's generations through revision, as KV.Delete's stream purge does: a newer
// generation stays, and a key that holds none is no error.
func (b *memBucket) Delete(key string, revision uint64) error {
	if v, ok := b.values[key]; ok && v.revision <= revision {
		delete(b.values, key)
	}
	return nil
}

func (b *memBucket) Scan(_ context.Context, filter string, visit func(string, []byte) error) error {
	for _, key := range slices.Sorted(maps.Keys(b.values)) {
		if keyMatches(filter, key) {
			if err := visit(key, slices.Clone(b.values[key].value)); err != nil {
				return err
			}
		}
	}
	return nil
}

// keyMatches is NATS's subject match of a key against a filter of tokens, * and a final >.
func keyMatches(filter, key string) bool {
	f, k := strings.Split(filter, "."), strings.Split(key, ".")
	for i, t := range f {
		if t == ">" {
			return len(k) > i
		}
		if i >= len(k) || (t != "*" && t != k[i]) {
			return false
		}
	}
	return len(f) == len(k)
}

// ITF value helpers.

// varOf is the model's variable name: Quint names a variable of an instance by its module path,
// stall_notice_envoy_conformance::stall_notice_envoy::<name>.
func varOf(vars modelreplay.Record, name string) modelreplay.Value {
	if v, ok := vars[name]; ok {
		return v
	}
	for key, v := range vars {
		if strings.HasSuffix(key, "::"+name) {
			return v
		}
	}
	return nil
}

func record(v modelreplay.Value) modelreplay.Record { r, _ := v.(modelreplay.Record); return r }

func mapOf(v modelreplay.Value) modelreplay.Map { m, _ := v.(modelreplay.Map); return m }

func mapGet(v modelreplay.Value, key string) modelreplay.Value {
	for _, e := range mapOf(v) {
		if e.Key == key {
			return e.Value
		}
	}
	return nil
}

func list(v modelreplay.Value) modelreplay.List { l, _ := v.(modelreplay.List); return l }

func setOf(v modelreplay.Value) modelreplay.Set { s, _ := v.(modelreplay.Set); return s }

func toInt(v modelreplay.Value) int {
	if n, ok := v.(*big.Int); ok {
		return int(n.Int64())
	}
	return 0
}

func ints(s modelreplay.Set) []int {
	out := make([]int, 0, len(s))
	for _, v := range s {
		out = append(out, toInt(v))
	}
	sort.Ints(out)
	return out
}

func pick(picks modelreplay.Record, name string) (string, bool) {
	v, ok := picks[name].(modelreplay.Variant)
	if !ok || v.Tag != "Some" {
		return "", false
	}
	s, ok := v.Value.(string)
	return s, ok
}
