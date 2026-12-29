//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/githubrate"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// passInstallations is the installation of each account's repositories on the pass rig's GitHub.
var passInstallations = map[string]int64{"x": 101, "y": 202}

// passGitHub is a fake GitHub of the accounts in passInstallations: it answers each repository's
// installation lookup, each installation's token mint and each check run read as GitHub does,
// unless answer answers first, and keeps the check runs read, in order, and the arrivals by
// method and path.
type passGitHub struct {
	mu       sync.Mutex
	read     []int64
	readBy   map[string][]int64
	arrivals map[string]int
	answer   func(w http.ResponseWriter, r *http.Request, arrival int) bool
}

func (g *passGitHub) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	key := r.Method + " " + r.URL.Path
	g.mu.Lock()
	g.arrivals[key]++
	arrival := g.arrivals[key]
	var run int64
	if r.Method == http.MethodGet && len(parts) == 5 && parts[0] == "repos" && parts[3] == "check-runs" {
		run, _ = strconv.ParseInt(parts[4], 10, 64)
		g.read = append(g.read, run)
		g.readBy[parts[1]] = append(g.readBy[parts[1]], run)
	}
	answer := g.answer
	g.mu.Unlock()
	if answer != nil && answer(w, r, arrival) {
		return
	}
	switch {
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		fmt.Fprintf(w, `{"id":%d,"app_slug":"cievents","permissions":{"checks":"read","statuses":"read","metadata":"read"}}`, passInstallations[parts[1]])
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[3] == "access_tokens":
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_pass_%s","expires_at":%q,"permissions":{"checks":"read","statuses":"read","metadata":"read"}}`,
			parts[2], time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case run != 0:
		fmt.Fprintf(w, `{"id":%d,"head_sha":%q,"status":"completed"}`, run, readerSHA)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (g *passGitHub) reads() []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.read)
}

func (g *passGitHub) readsBy(account string) []int64 {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.readBy[account])
}

func (g *passGitHub) count(key string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.arrivals[key]
}

// passHolds is the shared ledger in memory: a scope is held until the wait last recorded under it
// ends, or for an hour where held names it. Record fails where unrecorded is set.
type passHolds struct {
	mu         sync.Mutex
	until      map[string]time.Time
	unrecorded bool
}

func (h *passHolds) hold(scope string, d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.until == nil {
		h.until = map[string]time.Time{}
	}
	h.until[scope] = time.Now().Add(d)
}

func (h *passHolds) clear() {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.until = nil
}

func (h *passHolds) Wait(_ context.Context, scope string) (time.Duration, time.Time, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if left := time.Until(h.until[scope]); left > 0 {
		return left, time.Now(), nil
	}
	return 0, time.Time{}, nil
}

func (h *passHolds) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return h.Wait(ctx, scope)
}

func (h *passHolds) Record(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	if h.unrecorded {
		return ratelimit.Limit{}, fmt.Errorf("the holds table is unreachable")
	}
	h.hold(scope, wait)
	return ratelimit.Limit{Scope: scope, Wait: wait}, nil
}

func (h *passHolds) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return h.Record(ctx, scope, wait, cause)
}

func (h *passHolds) Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return h.Record(ctx, scope, wait, cause)
}

type passSetup struct {
	// owners is the account of each receipt's repository, in raw order; a receipt i+1 names check
	// run 70000+i+1 of the account's app repository, or its status context ci/<id> where statuses
	// names i.
	owners   []string
	statuses map[int]bool
	// meter, where set, counts the client's requests through a meter of this rig's process, whose
	// fence opened 70 minutes ago with its build the one metered build.
	meter  []githubapp.RepairMeterOption
	meters bool
	limits githubapp.Limits
	shape  PassShape
	reads  int
}

type passRig struct {
	t      *testing.T
	pool   *store.Pool
	bus    *bus.Client
	epoch  int64
	github *passGitHub
	client *githubapp.Client
	meter  *githubapp.RepairMeter
	step   *RepairStep
	logs   *logtest.Buffer
	reg    *metrics.Registry
}

// newPassRig is a repair step over a proved loss of copies 1 to len(setup.owners) on the
// dedicated copy stream, with each copy's receipt owed.
func newPassRig(t *testing.T, setup passSetup) *passRig {
	t.Helper()
	ctx := t.Context()
	database := storetest.Open(t)
	rig := &passRig{t: t, pool: database.Pool, logs: &logtest.Buffer{}, reg: metrics.New()}
	_, url := testnats.Start(t)
	rig.bus = bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := rig.bus.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatal(err)
	}
	cfg := bus.StreamConfig()
	cfg.Replicas, cfg.MaxBytes = 1, 256<<20
	if _, err := js.AddStream(&cfg); err != nil {
		t.Fatal(err)
	}
	if _, err := js.AddConsumer(cievidence.ReceiptsStream, &natsgo.ConsumerConfig{
		Durable: cievidence.ReceiptsDurable, FilterSubject: cievidence.ReceiptsSubjects, AckPolicy: natsgo.AckExplicitPolicy,
	}); err != nil {
		t.Fatal(err)
	}
	// The receipt durable has taken and acknowledged one receipt, so the receipt coverage reads its
	// window as complete (readReceiptCoverage).
	if _, err := js.Publish(cievidence.ReceiptsSubjectPrefix+"acme.app.check_run.completed", []byte("receipt")); err != nil {
		t.Fatal(err)
	}
	sub, err := js.PullSubscribe(cievidence.ReceiptsSubjects, cievidence.ReceiptsDurable, natsgo.Bind(cievidence.ReceiptsStream, cievidence.ReceiptsDurable))
	if err != nil {
		t.Fatal(err)
	}
	taken, err := sub.Fetch(1, natsgo.Context(ctx))
	if err != nil || len(taken) != 1 {
		t.Fatalf("take the rig's first receipt: %d, %v", len(taken), err)
	}
	if err := taken[0].AckSync(); err != nil {
		t.Fatal(err)
	}
	receipts, err := rig.bus.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	total := len(setup.owners)
	copyTopic := cievidence.CopiesSubjectPrefix + "acme.app.check_run.completed"
	for range total + 1 {
		if _, err := js.PublishAsync(copyTopic, []byte("copy")); err != nil {
			t.Fatal(err)
		}
	}
	select {
	case <-js.PublishAsyncComplete():
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: uint64(total + 1)}); err != nil {
		t.Fatal(err)
	}
	copies, err := rig.bus.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != uint64(total+1) {
		t.Fatalf("the copy stream after the purge: %+v, %v; want sequence %d first", copies, err, total+1)
	}
	rig.epoch = copies.Epoch
	consumer, err := rig.bus.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	var repos, kinds, contexts []string
	var ids, seqs []int64
	for i, owner := range setup.owners {
		id := int64(70000 + i + 1)
		kind, name := contracts.GithubCheckRun, ""
		if setup.statuses[i] {
			kind, name = contracts.GithubStatusKind, "ci/"+strconv.FormatInt(id, 10)
		}
		repos, kinds, contexts = append(repos, owner+"/app"), append(kinds, kind), append(contexts, name)
		ids, seqs = append(ids, id), append(seqs, int64(i+1))
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
		select t.repo, 1, $1, t.kind, t.id, t.context, 0, 'pass-' || t.seq, $2, t.seq, now(), t.seq, $3
		from unnest($4::text[], $5::text[], $6::bigint[], $7::bigint[], $8::text[]) as t(repo, kind, id, seq, context)`,
		readerSHA, copies.Epoch, cievidence.CopiesStream, repos, kinds, ids, seqs, contexts); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,
			last_applied_published_at,last_commit_at,consumer_created,ledger_from)
		values ($1,0,$2,0,now(),now(),0,null), ($3,0,$4,$5,now(),now(),$6,0)`,
		bus.DispatchCICopiesPosition, copies.Epoch, cievidence.ReceiptsDurable, receipts.Epoch, int64(receipts.LastSeq), consumer.Created); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		_, err := CaptureCILoss(ctx, tx, bus.DispatchCIDurable, copies.Epoch, 0, receipts.Now, copies)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	// The copy at the range's watermark leaves the stream too, so the range's copies are applied.
	if _, err := js.Publish(copyTopic, []byte("copy")); err != nil {
		t.Fatal(err)
	}
	if err := js.PurgeStream(cievidence.CopiesStream, &natsgo.StreamPurgeRequest{Sequence: uint64(total + 2)}); err != nil {
		t.Fatal(err)
	}
	rig.github = &passGitHub{readBy: map[string][]int64{}, arrivals: map[string]int{}}
	base := githubtest.Server(t, githubtest.Spec{Handle: rig.github.serve})
	_, key := githubtest.Key(t)
	options := []githubapp.Option{githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))}
	if setup.limits != nil {
		options = append(options, githubapp.WithLimits(setup.limits))
	}
	if setup.meters {
		var instance string
		if err := rig.pool.QueryRow(ctx, `insert into server_processes (instance, commit, signing_keys, heartbeat_at, owner_lock_protocol)
			values (gen_random_uuid(), 'build-a', '{fingerprint}', now() + interval '1 hour', $1) returning instance::text`,
			store.OwnerLockProtocol).Scan(&instance); err != nil {
			t.Fatal(err)
		}
		// The process repairs receipts by their key's claims, so the repair has drained.
		if _, err := rig.pool.Exec(ctx, `insert into server_process_ci_receipt_repair (instance, ci_receipt_repair)
			values ($1::uuid, 1)`, instance); err != nil {
			t.Fatal(err)
		}
		if _, err := rig.pool.Exec(ctx, `update ci_repair_open set opened_at = clock_timestamp() - interval '70 minutes',
			opened_by = 'test', builds = '{build-a}'`); err != nil {
			t.Fatal(err)
		}
		meterOptions := append([]githubapp.RepairMeterOption{githubapp.WithRegistration(instance, func() error { return nil })}, setup.meter...)
		rig.meter = githubapp.NewRepairMeter(rig.pool, "pass-rig", "build-a", meterOptions...)
		options = append(options, githubapp.WithRepairMeter(rig.meter))
	}
	rig.client, err = githubapp.New(&auth.AppConfig{ClientID: "Iv1.cievents", PEM: key}, base, options...)
	if err != nil {
		t.Fatal(err)
	}
	rig.step = rig.newStep(cievidence.CopiesStream)
	rig.step.Shape, rig.step.ReadsPerPass = setup.shape, setup.reads
	return rig
}

func (rig *passRig) newStep(stream string) *RepairStep {
	step := NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: rig.bus, GitHub: rig.client, Readers: Readers(), RawStream: stream},
		slog.New(slog.NewJSONHandler(rig.logs, nil)))
	step.Meter, step.Metrics = rig.meter, rig.reg
	return step
}

func (rig *passRig) pass() {
	rig.t.Helper()
	rig.step.Run(rig.t.Context(), time.Now().Add(30*time.Second))
}

// warm mints account's token before a pass, so the pass's requests are object reads alone.
func (rig *passRig) warm(account string) {
	rig.t.Helper()
	if _, err := rig.client.RepositoryToken(githubrate.WithCaller(rig.t.Context(), "test"), account, "app"); err != nil {
		rig.t.Fatalf("mint %s's token: %v", account, err)
	}
}

// cursor is the proved range's position: the raw sequence of the last receipt the repair passed.
func (rig *passRig) cursor() lossPosition {
	rig.t.Helper()
	var at lossPosition
	if err := rig.pool.QueryRow(rig.t.Context(), `select after_raw, after_receipt, after_guid from ci_loss_recovery
		order by first_seq limit 1`).Scan(&at.raw, &at.receipt, &at.guid); err != nil {
		rig.t.Fatal(err)
	}
	return at
}

// claimed is the boundary of the live claim of the object receipt seq names, 0 where none lives.
func (rig *passRig) claimed(seq int64) int64 {
	rig.t.Helper()
	var through int64
	if err := rig.pool.QueryRow(rig.t.Context(), `select coalesce(max(r.claim_through), 0)
		from ci_receipt_debts d join ci_receipt_repairs r
			on (r.raw_stream, r.stream_epoch, r.repo, r.kind, r.object_id, r.context, r.attempt) =
				(d.raw_stream, d.stream_epoch, lower(d.repo), d.kind, d.object_id, d.context, d.attempt)
			and r.head_key = case when d.kind = $2 then d.head_sha else '' end
		where d.raw_seq = $1 and r.claim_until > clock_timestamp()`, seq, contracts.GithubStatusKind).Scan(&through); err != nil {
		rig.t.Fatal(err)
	}
	return through
}

func (rig *passRig) exec(sql string, args ...any) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(rig.t.Context(), sql, args...); err != nil {
		rig.t.Fatalf("%s: %v", sql, err)
	}
}

func (rig *passRig) calls() map[int64]int {
	rig.t.Helper()
	rows, err := rig.pool.Query(rig.t.Context(), `select installation_id, sum(calls)::int from ci_repair_calls group by 1`)
	if err != nil {
		rig.t.Fatal(err)
	}
	defer rows.Close()
	calls := map[int64]int{}
	for rows.Next() {
		var key int64
		var n int
		if err := rows.Scan(&key, &n); err != nil {
			rig.t.Fatal(err)
		}
		calls[key] = n
	}
	if err := rows.Err(); err != nil {
		rig.t.Fatal(err)
	}
	return calls
}

// logged is the step's log lines with message msg, oldest first.
func (rig *passRig) logged(msg string) []map[string]any {
	rig.t.Helper()
	var lines []map[string]any
	for _, line := range logtest.JSONLines(rig.t, rig.logs.String()) {
		if line["msg"] == msg {
			lines = append(lines, line)
		}
	}
	return lines
}

func repeatOwners(owner string, n int) []string {
	owners := make([]string, n)
	for i := range owners {
		owners[i] = owner
	}
	return owners
}

func run(seq int) int64 { return int64(70000 + seq) }

// A request the meter refuses before it is sent leaves its receipt unclaimed and unread, and a
// later pass with room reads it; a read whose first hop was sent keeps its claim when the meter
// refuses the redirect after it.
func TestARefusedFirstRequestLeavesTheReceiptUnclaimed(t *testing.T) {
	t.Run("allowance full", func(t *testing.T) {
		rig := newPassRig(t, passSetup{owners: []string{"x"}, meters: true})
		rig.exec(`insert into ci_repair_allowances (installation_id, calls, set_at, reason) values (101, 1, now(), 'test')`)
		rig.exec(`insert into ci_repair_calls (installation_id, minute, calls) values (101, date_trunc('minute', clock_timestamp()), 1)`)
		rig.pass()
		if got := rig.github.reads(); len(got) != 0 {
			t.Fatalf("with the installation's allowance full the pass read %v, want nothing", got)
		}
		if claimed := rig.claimed(1); claimed != 0 {
			t.Fatalf("the refused receipt is claimed through %d, want unclaimed", claimed)
		}
		rig.exec(`delete from ci_repair_calls where installation_id = 101`)
		rig.pass()
		if got := rig.github.reads(); !slices.Equal(got, []int64{run(1)}) {
			t.Fatalf("the next pass with room read %v, want [%d]", got, run(1))
		}
	})
	t.Run("redirect refused after its first hop", func(t *testing.T) {
		rig := newPassRig(t, passSetup{owners: []string{"x"}, meters: true})
		rig.exec(`insert into ci_repair_allowances (installation_id, calls, set_at, reason) values (101, 1, now(), 'test')`)
		moved := fmt.Sprintf("/repos/x/app/check-runs/%d/moved", run(1))
		rig.github.answer = func(w http.ResponseWriter, r *http.Request, _ int) bool {
			if r.URL.Path != fmt.Sprintf("/repos/x/app/check-runs/%d", run(1)) {
				return false
			}
			w.Header().Set("Location", githubtest.URL(r, moved))
			w.WriteHeader(http.StatusMovedPermanently)
			return true
		}
		rig.pass()
		if n := rig.github.count("GET " + moved); n != 0 {
			t.Fatalf("the redirect past the allowance reached GitHub %d times, want none", n)
		}
		if claimed := rig.claimed(1); claimed == 0 {
			t.Fatal("a read whose first hop was sent left its receipt unclaimed")
		}
	})
}

// The reads under a key's claim go through the metered client, so an installation's allowance
// bounds them while GitHub names thousands of requests left (x-ratelimit-remaining 6000 of
// 15000): every object request that reached GitHub is one the count admitted, and every App
// request too; the read after the allowance is refused allowance before it is sent, which stops
// the installation alone, records no hold and releases the receipt's claim; the next pass sends
// nothing more under the installation. Mutants: the allowance check dropped (the fourth read
// reaches GitHub; fails); the server's repair client built without its meter (cmd/dispatch,
// TestEveryGitHubCallerCountsUnderItsOwnKind; fails).
func TestTheAllowanceBoundsTheReadsUnderAKeysClaim(t *testing.T) {
	holds := &passHolds{}
	rig := newPassRig(t, passSetup{owners: []string{"x", "x", "x", "x", "x", "y"}, meters: true, limits: holds})
	rig.github.answer = func(w http.ResponseWriter, _ *http.Request, _ int) bool {
		w.Header().Set("X-RateLimit-Limit", "15000")
		w.Header().Set("X-RateLimit-Remaining", "6000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
		return false
	}
	rig.exec(`insert into ci_repair_allowances (installation_id, calls, set_at, reason) values (101, 3, now(), 'test')`)
	appRequests := func() int {
		n := 0
		for _, account := range []string{"x", "y"} {
			n += rig.github.count("GET /repos/"+account+"/app/installation") +
				rig.github.count(fmt.Sprintf("POST /app/installations/%d/access_tokens", passInstallations[account]))
		}
		return n
	}
	for pass := 1; pass <= 2; pass++ {
		rig.pass()
		if got := rig.github.readsBy("x"); !slices.Equal(got, []int64{run(1), run(2), run(3)}) {
			t.Fatalf("after pass %d the installation's object reads were %v, want the 3 its allowance admits", pass, got)
		}
		if got := rig.github.readsBy("y"); !slices.Equal(got, []int64{run(6)}) {
			t.Fatalf("after pass %d the other installation's object reads were %v, want [%d]", pass, got, run(6))
		}
		calls := rig.calls()
		if calls[101] != 3 || calls[202] != 1 || calls[0] != appRequests() {
			t.Fatalf("after pass %d the count holds %v; want {101: 3, 202: 1} and key 0 at the %d App requests GitHub received",
				pass, calls, appRequests())
		}
		stopped := rig.logged("dispatch ci loss recovery: stopped")
		if len(stopped) != pass {
			t.Fatalf("after pass %d the stop lines are %v, want one a pass", pass, stopped)
		}
		if s := stopped[pass-1]; s["scope"] != "installation" || s["installation"] != "101" || s["owner"] != "x" ||
			s["reason"] != "allowance" || s["claim"] != "released" {
			t.Fatalf("pass %d's stop line is %v; want installation 101, owner x, allowance, claim released", pass, s)
		}
		if claimed := rig.claimed(4); claimed != 0 {
			t.Fatalf("after pass %d the refused receipt is claimed through %d, want its claim released", pass, claimed)
		}
		if wait, _, _ := holds.Wait(t.Context(), githubapp.InstallationScope(101)); wait != 0 {
			t.Fatalf("after pass %d installation 101 is held %s; want no hold, since GitHub refused nothing", pass, wait)
		}
	}
}

// A rate limit GitHub answers for one installation stops that installation alone for the pass,
// whether or not the hold was written: its later receipts are not read, the other installation's
// are, and the cursor is pinned before its first unread receipt.
func TestARateLimitedInstallationStopsAloneAndPinsItsCursor(t *testing.T) {
	t.Run("REST 429", func(t *testing.T) {
		rig := newPassRig(t, passSetup{owners: []string{"x", "y", "x", "y"}, limits: &passHolds{unrecorded: true}})
		rig.github.answer = func(w http.ResponseWriter, r *http.Request, _ int) bool {
			if r.URL.Path != fmt.Sprintf("/repos/x/app/check-runs/%d", run(1)) {
				return false
			}
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		rig.pass()
		if got := rig.github.readsBy("x"); !slices.Equal(got, []int64{run(1)}) {
			t.Fatalf("the rate-limited installation's object reads were %v, want its first alone", got)
		}
		if got := rig.github.readsBy("y"); !slices.Equal(got, []int64{run(2), run(4)}) {
			t.Fatalf("the other installation's object reads were %v, want both", got)
		}
		if at := rig.cursor(); at.raw != 0 {
			t.Fatalf("the cursor is after raw %d, want pinned before the rate-limited receipt", at.raw)
		}
		stopped := rig.logged("dispatch ci loss recovery: stopped")
		if len(stopped) != 1 || stopped[0]["installation"] != "101" || stopped[0]["owner"] != "x" ||
			stopped[0]["reason"] != "rate_limited" || stopped[0]["scope"] != "installation" {
			t.Fatalf("the stop lines are %v, want one naming installation 101, owner x, rate_limited", stopped)
		}
		budgets := rig.logged("dispatch ci loss recovery: budget")
		if i := slices.IndexFunc(budgets, func(l map[string]any) bool { return l["installation"] == "101" }); i < 0 ||
			budgets[i]["hold_record_failed"] != float64(1) {
			t.Fatalf("the budget lines are %v, want installation 101's with hold_record_failed 1", budgets)
		}
		// The next pass from the pin reads the stopped installation's unread receipt alone: the
		// rate-limited read and both reads of the other installation keep their claims.
		rig.pass()
		if got := rig.github.readsBy("x"); !slices.Equal(got, []int64{run(1), run(3)}) {
			t.Fatalf("after the next pass the stopped installation's object reads were %v, want [%d %d]", got, run(1), run(3))
		}
		if got := rig.github.readsBy("y"); !slices.Equal(got, []int64{run(2), run(4)}) {
			t.Fatalf("after the next pass the other installation's object reads were %v, want [%d %d]", got, run(2), run(4))
		}
	})
	t.Run("GraphQL 200 RATE_LIMITED", func(t *testing.T) {
		rig := newPassRig(t, passSetup{owners: []string{"x", "y", "x"}, statuses: map[int]bool{0: true}, limits: &passHolds{}})
		rig.github.answer = func(w http.ResponseWriter, r *http.Request, _ int) bool {
			if r.URL.Path != "/graphql" {
				return false
			}
			fmt.Fprint(w, `{"data":null,"errors":[{"type":"RATE_LIMITED","message":"API rate limit exceeded for installation ID 101."}]}`)
			return true
		}
		rig.pass()
		if got := rig.github.readsBy("x"); len(got) != 0 {
			t.Fatalf("after a GraphQL RATE_LIMITED answer the installation's check runs %v were read, want none", got)
		}
		if got := rig.github.readsBy("y"); !slices.Equal(got, []int64{run(2)}) {
			t.Fatalf("the other installation's object reads were %v, want [%d]", got, run(2))
		}
	})
}

// A cold receipt's App requests, the installation lookup and the mint, are counted under key 0
// against the lookup allowance, and the object read under its installation; an App request the
// lookup allowance refuses ends the pass, and so does a mint GitHub refuses.
func TestAColdReceiptCountsItsAppRequestsUnderKeyZero(t *testing.T) {
	t.Run("lookup allowance", func(t *testing.T) {
		rig := newPassRig(t, passSetup{owners: []string{"x", "y"}, meters: true, meter: []githubapp.RepairMeterOption{githubapp.WithLookupAllowance(2)}})
		rig.pass()
		if calls := rig.calls(); len(calls) != 2 || calls[0] != 2 || calls[101] != 1 {
			t.Fatalf("the pass counted %v, want {0: 2, 101: 1}", calls)
		}
		if got := rig.github.reads(); !slices.Equal(got, []int64{run(1)}) {
			t.Fatalf("the pass read %v, want [%d]: the next App request is past the lookup allowance", got, run(1))
		}
		if at := rig.cursor(); at.raw != 1 {
			t.Fatalf("the cursor is after raw %d, want 1, the last receipt read", at.raw)
		}
		passes := rig.logged("dispatch ci loss recovery: pass")
		if len(passes) != 1 || passes[0]["pass_stop"] != "allowance" {
			t.Fatalf("the pass lines are %v, want one with pass_stop allowance", passes)
		}
	})
	t.Run("mint refused", func(t *testing.T) {
		rig := newPassRig(t, passSetup{owners: []string{"x", "y"}})
		rig.github.answer = func(w http.ResponseWriter, r *http.Request, _ int) bool {
			if r.URL.Path != "/app/installations/101/access_tokens" {
				return false
			}
			w.Header().Set("Retry-After", "60")
			w.WriteHeader(http.StatusTooManyRequests)
			return true
		}
		rig.pass()
		if got := rig.github.reads(); len(got) != 0 {
			t.Fatalf("after a refused mint the pass read %v, want nothing", got)
		}
		if at := rig.cursor(); at.raw != 0 {
			t.Fatalf("the cursor is after raw %d, want 0", at.raw)
		}
	})
}

// Shape B reads 350 objects from one page of 1,400 receipts, and a larger backlog changes neither;
// the pass line counts the page's 1,400 receipts as scanned.
func TestShapeBReadsThreeHundredFiftyObjectsFromOnePage(t *testing.T) {
	for _, receipts := range []int{1400, 2800} {
		t.Run(strconv.Itoa(receipts), func(t *testing.T) {
			rig := newPassRig(t, passSetup{owners: repeatOwners("x", receipts), shape: PassShape{Reads: 350, Scan: 1400}})
			rig.warm("x")
			rig.pass()
			if n := len(rig.github.reads()); n != 350 {
				t.Fatalf("a pass of shape 350/1,400 over %d receipts read %d objects, want 350", receipts, n)
			}
			passes := rig.logged("dispatch ci loss recovery: pass")
			if len(passes) != 1 || passes[0]["scanned"] != float64(1400) {
				t.Fatalf("the pass lines are %v, want one with scanned 1400", passes)
			}
		})
	}
}

// An installation held for three passes keeps its pin, and the other installation's receipts
// behind it are read each pass to the scan bound: neither the held installation's receipts the
// page skipped nor the prefetched rows are charged to it.
func TestAHeldInstallationLeavesItsTurnToOthersAndKeepsItsPin(t *testing.T) {
	var owners []string
	for range 12 {
		owners = append(owners, "x", "y", "y")
	}
	holds := &passHolds{}
	holds.hold(githubapp.InstallationScope(101), time.Hour)
	rig := newPassRig(t, passSetup{owners: owners, limits: holds, shape: PassShape{Scan: 9}})
	var perPass []int
	before := 0
	for range 3 {
		rig.pass()
		read := len(rig.github.readsBy("y"))
		perPass = append(perPass, read-before)
		before = read
		if at := rig.cursor(); at.raw != 0 {
			t.Fatalf("after pass %d the cursor is after raw %d, want pinned before the held receipt", len(perPass), at.raw)
		}
	}
	if !slices.Equal(perPass, []int{8, 8, 8}) {
		t.Fatalf("the unheld installation read %v a pass, want [8 8 8]", perPass)
	}
	if got := rig.github.readsBy("x"); len(got) != 0 {
		t.Fatalf("the held installation's objects %v were read", got)
	}
	holds.clear()
	rig.pass()
	if got := rig.github.reads(); len(got) <= 24 || got[24] != run(1) {
		t.Fatalf("once released, the reads were %v; want the held receipt %d read first after the 24", got, run(1))
	}
}

// A request the pass budget refuses ends the pass with the cursor at the last receipt read, so
// the next pass reads the refused receipt first.
func TestAPassBudgetRefusalSavesTheCursorAtTheFirstUnreadReceipt(t *testing.T) {
	cases := []struct {
		name      string
		reads     int
		wantReads []int64
		cursor    int64
	}{
		{name: "four requests", reads: 4, wantReads: []int64{run(1), run(2)}, cursor: 2},
		{name: "control: ten requests", reads: 10, wantReads: []int64{run(1), run(2), run(3), run(4)}, cursor: 4},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			rig := newPassRig(t, passSetup{owners: repeatOwners("x", 8), reads: c.reads, shape: PassShape{Scan: 4}})
			rig.pass()
			if got := rig.github.reads(); !slices.Equal(got, c.wantReads) {
				t.Fatalf("the first pass read %v, want %v", got, c.wantReads)
			}
			if at := rig.cursor(); at.raw != c.cursor {
				t.Fatalf("the cursor is after raw %d, want %d", at.raw, c.cursor)
			}
			rig.pass()
			if got := rig.github.reads(); len(got) <= len(c.wantReads) || got[len(c.wantReads)] != run(int(c.cursor)+1) {
				t.Fatalf("the reads after the second pass are %v, want its first read %d", got, run(int(c.cursor)+1))
			}
		})
	}
}

// Every pass logs the scan path it ran: the step on the dedicated copy stream logs prefix and
// reads no interior receipt, even one owed on the notification stream, and a step on the
// notification stream logs legacy.
func TestThePassLogNamesTheScanPath(t *testing.T) {
	rig := newPassRig(t, passSetup{owners: []string{"x"}})
	notifications, err := rig.bus.CIStreamInfo(t.Context(), bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	rig.exec(`insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at)
		values ($1,0,$2,0,now(),now())`, bus.DispatchCIDurable, notifications.Epoch)
	rig.exec(`insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
		values ('y/app', 1, $1, 'check_run', 79999, '', 0, 'interior', $2, 1, now(), 2, $3)`,
		readerSHA, notifications.Epoch, bus.Stream)
	rig.pass()
	passes := rig.logged("dispatch ci loss recovery: pass")
	if len(passes) != 1 || passes[0]["scan_path"] != "prefix" {
		t.Fatalf("the copy-stream step's pass lines are %v, want one with scan_path prefix", passes)
	}
	if got := rig.github.readsBy("y"); len(got) != 0 {
		t.Fatalf("the copy-stream step read the interior receipt's object: %v", got)
	}
	rig.step = rig.newStep(bus.Stream)
	rig.pass()
	passes = rig.logged("dispatch ci loss recovery: pass")
	if len(passes) != 2 || passes[1]["scan_path"] != "legacy" {
		t.Fatalf("the notification-stream step's pass lines are %v, want a second with scan_path legacy", passes)
	}
}
