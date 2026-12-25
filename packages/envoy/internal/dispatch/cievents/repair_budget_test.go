//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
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
	"github.com/sjawhar/envoy/internal/dispatch/lanerepair"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

const reconcileInterval = 5 * time.Minute

const gitHubLimit = 15000

const removedRepo = "aaa-removed"

const flakyRepo = "flaky"

const lateRepo = "late"

const movedAccount = "acme"

// The allowance of one installation for one pass, from its REST core window: what the window
// leaves over the 30% kept and over the other callers' pace until the reset, spread over the passes
// left, between 100 and 1,000, at a pass every 5 minutes, and never more than the window leaves over
// the 30% kept. Each row's want is worked by hand: with 3,000 used, 1,000 of them the repair's, 30
// minutes to the reset, 12,000 left less 4,500 kept less the others' 2,000 again over 6 passes is
// 916; with 500 used in a window 2 minutes old, which counts as a pass old, 14,500 left less 4,500
// less 500 × 58 / 5 over 12 passes is 350; with 10,490 used, 4,510 left less the 4,500 kept is 10,
// under the floor, and with 10 left the kept share is gone and the allowance is 0. The controls:
// the near-line row would read 1,000 if the kept share were left out, the row 10 over the kept share
// would read 100 and the rows under it 100 if the floor overrode the kept share, and the row with the
// repair's own reads would read 750 if they counted as the other callers'.
func TestTheRepairAllowanceFollowsTheInstallationsWindow(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 12, 18, 12, 30, 0, 0, time.UTC)
	window := func(used int, untilReset time.Duration) githubrate.Window {
		return githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: used, Remaining: gitHubLimit - used, Reset: now.Add(untilReset)}
	}
	for _, row := range []struct {
		name   string
		window githubrate.Window
		own    int
		want   int
	}{
		{name: "no window seen", want: 100},
		{name: "a window with no used count", window: window(0, 10*time.Minute), want: 100},
		{name: "a window past its reset", window: window(1000, -time.Minute), want: 100},
		{name: "a full budget two passes before the reset", window: window(1000, 10*time.Minute), want: 1000},
		{name: "the repair's own reads are not the others' pace", window: window(3000, 30*time.Minute), own: 1000, want: 916},
		{name: "the others' pace with no reads of the repair", window: window(3000, 30*time.Minute), want: 750},
		{name: "a window younger than a pass", window: window(500, 58*time.Minute), want: 350},
		{name: "near the kept share", window: window(10400, 5*time.Minute), want: 100},
		{name: "10 over the kept share", window: window(10490, 5*time.Minute), want: 10},
		{name: "below the kept share", window: window(12000, 20*time.Minute), want: 0},
		{name: "10 remaining", window: window(14990, 20*time.Minute), want: 0},
	} {
		if got := repairAllowance(row.window, row.own, now, reconcileInterval); got != row.want {
			t.Errorf("%s: allowance %d, want %d", row.name, got, row.want)
		}
	}
}

// The drain of a 12 h + 1 h outage at the 18 December peak, under the deployed limits, with each
// input measured. Objects: about 110,000 missed (INFRA-3663), split as the event store's busiest
// 13 hours of that day split the CI objects it holds, 58,580 of 66,930 workflow jobs and run attempts
// theorem-labs', so 96,275 owed to the installation with the lighter load and 13,725 to the other.
// Requests: each object is one read, plus GitHub's redirects at the rate the event store counted
// them, 21 of 390,055 installation and App calls on 24 and 25 December (events.github_use_hourly),
// plus for each installation a token mint an hour and an installation lookup for each active
// repository every 10 minutes, the cache's life: 22 repositories of theorem-labs and 4 of
// cybermonklabs had CI deliveries in the 13 hours. Receipts: 3.08 an object, 67,242 workflow-run
// deliveries for 21,834 run attempts in those hours, so the scan's 4 rows a request hold a pass's
// reads. Background: every other caller spends each installation's busiest charged hour, 5,391 and
// 8,342 of 15,000, evenly; the event store's busiest windows on 24 and 25 December were 5,349 and
// 8,338 (events.github_quota). Caps: the allowance a pass gives each installation
// (repairAllowance), the floor of 100 yielding to the 30% kept, at most 1,000, a pace of 100 ms a
// request after the first 6, and the delivery reconcile's 5 minutes, the pass's deadline, waited
// after each pass that takes 60 s for the reconcile's other steps plus its paced requests; the
// allowance spreads the budget at a pass every 5 minutes. Dispatch resumes at each quarter of the
// hour of each window. A receipt's 72 hours count from its storage, so the earliest missed object
// has 72 - 13 = 59 hours left when Dispatch resumes, and the drain must end inside them, with no
// pass spending into the 30% kept. The control runs the old fixed 100 requests a pass, shared by
// both installations, through the same check, which must fail it.
func TestAPeakOutageDrainsInsideTheReceiptsLifeAndTheOldCapDoesNot(t *testing.T) {
	t.Parallel()
	const life = 72*time.Hour - 13*time.Hour
	installations := []drainInstallation{
		{name: "theorem-labs", objects: 96275, othersPerHour: 5391, repositories: 22},
		{name: "cybermonklabs", objects: 13725, othersPerHour: 8342, repositories: 4},
	}
	budgeted := func(windows []githubrate.Window, own []int, _ []int, now time.Time) []int {
		allowed := make([]int, len(windows))
		for i := range windows {
			allowed[i] = repairAllowance(windows[i], own[i], now, reconcileInterval)
		}
		return allowed
	}
	fixed := func(_ []githubrate.Window, _ []int, owed []int, _ time.Time) []int {
		return shareByOwed(CIRepairReadsPerPass, owed)
	}
	inside := func(name string, allowance drainAllowance) bool {
		ok := true
		for _, into := range []time.Duration{0, 15 * time.Minute, 30 * time.Minute, 45 * time.Minute} {
			got := drainOutage(installations, allowance, into)
			t.Logf("%s, resumed %s into each window: drained %t in %s over %d passes (%s left to a receipt), %.4f requests an object; "+
				"peak hour: the repair %.1f%% and every caller %.1f%% of %s's limit, the repair %.1f%% and every caller %.1f%% of %s's; "+
				"a pass spent into the 30%% kept: %t",
				name, into, got.done, got.took, got.passes, life, got.requestsPerObject(),
				100*got.peakOwn[0], 100*got.peakTotal[0], installations[0].name, 100*got.peakOwn[1], 100*got.peakTotal[1],
				installations[1].name, got.intoKept)
			ok = ok && got.done && got.took <= life && !got.intoKept
		}
		return ok
	}
	if !inside("the budgeted allowance", budgeted) {
		t.Errorf("the budgeted allowance did not drain the outage inside the %s a receipt has left without spending into the 30%% kept", life)
	}
	if inside("control: the fixed 100 a pass", fixed) {
		t.Errorf("control: the fixed 100 requests a pass drained the outage inside %s, so the check cannot tell the limits apart", life)
	}
}

type drainInstallation struct {
	name          string
	objects       int
	othersPerHour int
	repositories  int
}

type drainAllowance func(windows []githubrate.Window, own, owed []int, now time.Time) []int

type drainResult struct {
	took              time.Duration
	passes            int
	done              bool
	objects, requests int
	peakOwn           []float64
	peakTotal         []float64
	intoKept          bool
}

func (r drainResult) requestsPerObject() float64 {
	if r.objects == 0 {
		return 0
	}
	return float64(r.requests) / float64(r.objects)
}

const (
	redirectsPerRequest = 21.0 / 390055
	receiptsPerObject   = 67242.0 / 21834
	tokenLife           = time.Hour
	lookupLife          = 10 * time.Minute
)

func shareByOwed(budget int, owed []int) []int {
	total := 0
	for _, n := range owed {
		total += n
	}
	shares := make([]int, len(owed))
	if total == 0 {
		return shares
	}
	given := 0
	for i, n := range owed {
		shares[i] = budget * n / total
		given += shares[i]
	}
	for i := range shares {
		if given < budget && shares[i] < owed[i] {
			shares[i]++
			given++
		}
	}
	return shares
}

func drainOutage(installations []drainInstallation, allowance drainAllowance, into time.Duration) drainResult {
	const horizon = 200 * time.Hour
	const otherSteps = time.Minute
	start := time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)
	n := len(installations)
	owed, own := make([]int, n), make([]int, n)
	others, reset := make([]float64, n), make([]time.Time, n)
	minted, looked := make([]time.Time, n), make([]time.Time, n)
	result := drainResult{peakOwn: make([]float64, n), peakTotal: make([]float64, n)}
	kept := keptShare(gitHubLimit)
	for i, inst := range installations {
		owed[i] = inst.objects
		reset[i] = start.Add(gitHubRateWindow - into)
		others[i] = float64(inst.othersPerHour) * into.Hours()
	}
	for at := start; at.Sub(start) <= horizon; {
		windows := make([]githubrate.Window, n)
		for i := range installations {
			used := min(int(others[i])+own[i], gitHubLimit)
			windows[i] = githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: used, Remaining: gitHubLimit - used, Reset: reset[i]}
		}
		allowed := allowance(windows, own, owed, at)
		most, left := 0, 0
		for i, inst := range installations {
			overhead := 0
			if owed[i] > 0 && allowed[i] > 0 {
				if minted[i].IsZero() || at.Sub(minted[i]) >= tokenLife {
					overhead, minted[i] = overhead+1, at
				}
				if looked[i].IsZero() || at.Sub(looked[i]) >= lookupLife {
					overhead, looked[i] = overhead+inst.repositories, at
				}
			}
			budget := max(allowed[i]-overhead, 0)
			read := min(owed[i], budget-int(math.Ceil(float64(budget)*redirectsPerRequest)),
				int(lossReceiptRowsPerRead*float64(allowed[i])/receiptsPerObject))
			read = max(read, 0)
			sent := min(allowed[i], overhead) + read + int(math.Ceil(float64(read)*redirectsPerRequest))
			owed[i] -= read
			own[i] += sent
			result.objects += read
			result.requests += sent
			if others[i]+float64(own[i]) > float64(gitHubLimit)-kept {
				result.intoKept = true
			}
			most, left = max(most, sent), left+owed[i]
		}
		result.passes++
		took := otherSteps + time.Duration(max(most-CIRepairReadWorkers, 0))*CIRepairReadPace
		if left == 0 {
			result.took, result.done = at.Add(took).Sub(start), true
			return result
		}
		next := at.Add(took + reconcileInterval)
		for i, inst := range installations {
			if !next.Before(reset[i]) {
				atReset := others[i] + float64(inst.othersPerHour)*reset[i].Sub(at).Hours()
				result.peakOwn[i] = max(result.peakOwn[i], float64(own[i])/gitHubLimit)
				result.peakTotal[i] = max(result.peakTotal[i], (atReset+float64(own[i]))/gitHubLimit)
				others[i] = float64(inst.othersPerHour) * next.Sub(reset[i]).Hours()
				own[i] = 0
				reset[i] = reset[i].Add(gitHubRateWindow * time.Duration(1+int(next.Sub(reset[i])/gitHubRateWindow)))
			} else {
				others[i] += float64(inst.othersPerHour) * next.Sub(at).Hours()
			}
		}
		at = next
	}
	result.took = horizon
	return result
}

type budgetAccount struct {
	name       string
	id         int64
	objects    int
	removed    int
	flaky      int
	late       int
	used       int
	reset      time.Time
	burstAfter int
	burstTo    int
}

type budgetCounts struct {
	reads, mints, lookups, redirects, drops, limits, mostInFlight int
}

type budgetGitHub struct {
	t          *testing.T
	latency    time.Duration
	mu         sync.Mutex
	accounts   map[string]*budgetAccount
	byID       map[int64]*budgetAccount
	counts     map[string]*budgetCounts
	inFlight   map[string]int
	objects    map[string]int
	arrivals   map[string][]time.Time
	failing    bool
	moved      map[string]bool
	hops       map[string]int
	dropped    map[string]bool
	stalled    string
	onRedirect func()
	arrivedAt  map[string]chan struct{}
	limited    map[string]bool
}

func (g *budgetGitHub) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && len(parts) == 4 && parts[0] == "repos" && parts[3] == "installation":
		g.mu.Lock()
		a, ok := g.accounts[parts[1]]
		if ok {
			g.counts[a.name].lookups++
		}
		g.mu.Unlock()
		if !ok || parts[2] == removedRepo {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		g.mu.Lock()
		stalled := parts[1] == g.stalled || parts[1]+"/"+parts[2] == g.stalled
		g.mu.Unlock()
		if stalled {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
			http.Error(w, `{"message":"Service Unavailable"}`, http.StatusServiceUnavailable)
			return
		}
		g.mu.Lock()
		failing := g.failing
		g.mu.Unlock()
		if parts[2] == flakyRepo && failing {
			http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
			return
		}
		fmt.Fprintf(w, `{"id":%d,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`, a.id)
	case r.Method == http.MethodPost && len(parts) == 4 && parts[0] == "app" && parts[3] == "access_tokens":
		id, _ := strconv.ParseInt(parts[2], 10, 64)
		g.mu.Lock()
		a, ok := g.byID[id]
		if ok {
			g.counts[a.name].mints++
		}
		g.mu.Unlock()
		if !ok {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_%d","expires_at":%q,"permissions":{"checks":"read","metadata":"read"}}`,
			id, time.Now().Add(time.Hour).UTC().Format(time.RFC3339))
	case r.Method == http.MethodGet && (len(parts) == 5 && parts[0] == "repos" && parts[3] == "check-runs" ||
		len(parts) == 4 && parts[0] == "repositories" && parts[2] == "check-runs"):
		arrived := time.Now()
		account, repo, id := movedAccount, "app", parts[len(parts)-1]
		g.mu.Lock()
		hops, hop := g.hops[id], 0
		if parts[0] == "repos" {
			account, repo = parts[1], parts[2]
			if g.moved[id] {
				hops = max(hops, 1)
			}
		} else {
			hop, _ = strconv.Atoi(r.URL.Query().Get("hop"))
		}
		if hop < hops {
			g.counts[account].redirects++
		}
		hook := g.onRedirect
		g.mu.Unlock()
		if hop < hops {
			if hook != nil {
				hook()
			}
			http.Redirect(w, r, githubtest.URL(r, fmt.Sprintf("/repositories/1/check-runs/%s?hop=%d", id, hop+1)), http.StatusMovedPermanently)
			return
		}
		g.mu.Lock()
		dropped := g.dropped[id]
		if dropped {
			g.counts[account].drops++
		}
		limited := g.limited[id]
		if limited {
			delete(g.limited, id)
			g.counts[account].limits++
		}
		g.mu.Unlock()
		if dropped {
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":`))
			return
		}
		if limited {
			githubtest.WriteSecondaryLimit(w, "1")
			return
		}
		g.mu.Lock()
		a, ok := g.accounts[account]
		if ok {
			g.inFlight[account]++
			g.counts[account].mostInFlight = max(g.counts[account].mostInFlight, g.inFlight[account])
			g.arrivals[account] = append(g.arrivals[account], arrived)
			if signal, waited := g.arrivedAt[id]; waited {
				close(signal)
				delete(g.arrivedAt, id)
			}
		}
		g.mu.Unlock()
		if !ok || repo == removedRepo {
			g.t.Errorf("a read of %s, whose repository the App cannot read", r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		time.Sleep(g.latency)
		g.mu.Lock()
		g.inFlight[account]--
		g.counts[account].reads++
		g.objects[id]++
		a.used++
		if a.burstAfter > 0 && g.counts[account].reads == a.burstAfter {
			a.used = max(a.used, a.burstTo)
		}
		used := a.used
		g.mu.Unlock()
		h := w.Header()
		h.Set("X-RateLimit-Resource", githubrate.Core)
		h.Set("X-RateLimit-Limit", strconv.Itoa(gitHubLimit))
		h.Set("X-RateLimit-Used", strconv.Itoa(used))
		h.Set("X-RateLimit-Remaining", strconv.Itoa(max(gitHubLimit-used, 0)))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(a.reset.Unix(), 10))
		fmt.Fprintf(w, `{"id":%s,"head_sha":%q,"status":"completed"}`, id, readerSHA)
	default:
		g.t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

func (g *budgetGitHub) taken() map[string]budgetCounts {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]budgetCounts{}
	for name, c := range g.counts {
		out[name] = *c
	}
	return out
}

func (g *budgetGitHub) reads() map[string]int {
	g.mu.Lock()
	defer g.mu.Unlock()
	out := map[string]int{}
	for id, n := range g.objects {
		out[id] = n
	}
	return out
}

func (g *budgetGitHub) arrived(account string) []time.Time {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.SortedFunc(slices.Values(g.arrivals[account]), time.Time.Compare)
}

type budgetSetup struct {
	latency time.Duration
	cut     int
}

type budgetRig struct {
	t         *testing.T
	epoch     int64
	pool      *store.Pool
	github    *budgetGitHub
	client    *githubapp.Client
	step      *RepairStep
	logs      *logtest.Buffer
	owedLines int
	metrics   *metrics.Registry
}

func newBudgetRig(t *testing.T, setup budgetSetup, accounts ...*budgetAccount) *budgetRig {
	t.Helper()
	ctx := t.Context()
	rig := &budgetRig{t: t, pool: storetest.Open(t).Pool, logs: &logtest.Buffer{}, metrics: metrics.New()}
	_, url := testnats.Start(t)
	busClient := bustest.Client(t, url, bustest.Answered(t, bus.WithEnvironment(testnats.SeedOnly("")))...)
	js, err := busClient.Connection().JetStream()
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
	receipts, err := busClient.CIStreamInfo(ctx, cievidence.ReceiptsStream)
	if err != nil {
		t.Fatal(err)
	}
	var repos, kinds []string
	var ids, seqs []int64
	left := map[string]int{}
	total := 0
	for _, a := range accounts {
		left[a.name] = a.removed + a.flaky + a.objects + a.late
		total += a.removed + a.flaky + a.objects + a.late
	}
	for len(seqs) < total {
		for _, a := range accounts {
			if left[a.name] == 0 {
				continue
			}
			repo := a.name + "/app"
			switch n := left[a.name]; {
			case n > a.objects+a.flaky+a.late:
				repo = a.name + "/" + removedRepo
			case n > a.objects+a.late:
				repo = a.name + "/" + flakyRepo
			case n <= a.late:
				repo = a.name + "/" + lateRepo
			}
			left[a.name]--
			repos, kinds = append(repos, repo), append(kinds, "check_run")
			ids, seqs = append(ids, int64(70000+len(seqs))), append(seqs, int64(len(seqs)+1))
		}
	}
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
	copies, err := busClient.CIStreamInfo(ctx, cievidence.CopiesStream)
	if err != nil || copies.FirstSeq != uint64(total+1) || copies.LastSeq != uint64(total+1) {
		t.Fatalf("the copy stream after the purge: %+v, %v; want sequence %d alone", copies, err, total+1)
	}
	rig.epoch = copies.Epoch
	consumer, err := busClient.CIConsumerInfoOn(ctx, cievidence.ReceiptsStream, cievidence.ReceiptsDurable)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context,
		attempt, delivery_guid, stream_epoch, raw_seq, received_at, receipt_seq, raw_stream)
		select t.repo, 1, $1, t.kind, t.id, '', 0, 'budget-' || t.seq, $2, t.seq, now(), t.seq, $3
		from unnest($4::text[], $5::text[], $6::bigint[], $7::bigint[]) as t(repo, kind, id, seq)`,
		readerSHA, copies.Epoch, cievidence.CopiesStream, repos, kinds, ids, seqs); err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(ctx, `insert into ci_event_positions (durable,worker,stream_epoch,last_applied_seq,last_applied_published_at,last_commit_at,consumer_created)
		values ($1,0,$2,0,now(),now(),0), ($3,0,$4,0,now(),now(),$5)`,
		bus.DispatchCICopiesPosition, copies.Epoch, cievidence.ReceiptsDurable, receipts.Epoch, consumer.Created); err != nil {
		t.Fatal(err)
	}
	var unknown string
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		unknown, err = CaptureCILoss(ctx, tx, bus.DispatchCIDurable, copies.Epoch, 0, receipts.Now, copies)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var waiting int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_loss_recovery where phase = 'waiting' and first_seq = 1 and last_seq = $1`,
		total).Scan(&waiting); err != nil || unknown != "" || waiting != 1 {
		t.Fatalf("the rig's loss of copies 1 to %d: %d waiting ranges, unknown %q, %v; want one proved range", total, waiting, unknown, err)
	}
	if setup.cut > 0 {
		if _, err := rig.pool.Exec(ctx, `with first as (update ci_loss_recovery set last_seq = $1 returning *)
			insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
			select stream_epoch, $1 + 1, $2, retained_through, earliest_at, observed_at, phase from first`, setup.cut, total); err != nil {
			t.Fatal(err)
		}
	}
	rig.github = &budgetGitHub{t: t, latency: setup.latency, accounts: map[string]*budgetAccount{}, byID: map[int64]*budgetAccount{},
		counts: map[string]*budgetCounts{}, inFlight: map[string]int{}, objects: map[string]int{}, arrivals: map[string][]time.Time{},
		moved: map[string]bool{}, hops: map[string]int{}, dropped: map[string]bool{}, arrivedAt: map[string]chan struct{}{},
		limited: map[string]bool{}}
	for _, a := range accounts {
		rig.github.accounts[a.name], rig.github.byID[a.id], rig.github.counts[a.name] = a, a, &budgetCounts{}
	}
	base := githubtest.Server(t, githubtest.Spec{Handle: rig.github.serve})
	_, key := githubtest.Key(t)
	rig.client, err = githubapp.New(&auth.AppConfig{ClientID: "Iv1.cievents", PEM: key}, base,
		githubapp.WithRateCounter(githubrate.NewCounter()), githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t)))
	if err != nil {
		t.Fatal(err)
	}
	rig.step = NewRepairStep(rig.pool, &lanerepair.Publisher{Bus: busClient, GitHub: rig.client, Readers: Readers(),
		RawStream: cievidence.CopiesStream}, nil)
	rig.step.Logger = slog.New(slog.NewJSONHandler(rig.logs, nil))
	rig.step.RegisterMetrics(rig.metrics)
	return rig
}

func (rig *budgetRig) seen(a *budgetAccount) {
	rig.t.Helper()
	if _, err := rig.client.RepositoryToken(githubrate.WithCaller(rig.t.Context(), "test"), a.name, "app"); err != nil {
		rig.t.Fatalf("mint %s's token: %v", a.name, err)
	}
	rig.github.mu.Lock()
	used := a.used
	*rig.github.counts[a.name] = budgetCounts{}
	rig.github.mu.Unlock()
	if _, err := rig.client.RateBucket(a.id, githubrate.Core, githubrate.Bucket{Used: used, Limit: gitHubLimit, Reset: a.reset}); err != nil {
		rig.t.Fatalf("seed %s's window: %v", a.name, err)
	}
}

func (rig *budgetRig) owed(account string, after int) int {
	rig.t.Helper()
	var n int
	if err := rig.pool.QueryRow(rig.t.Context(), `select count(*) from ci_receipt_debts
		where split_part(repo, '/', 1) = $1 and raw_seq > claimed_through and raw_seq > $2`, account, after).Scan(&n); err != nil {
		rig.t.Fatal(err)
	}
	return n
}

func (rig *budgetRig) newOwedLines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	for line := range strings.Lines(rig.logs.Lines(`"msg":"dispatch ci loss recovery: owed"`)) {
		var entry map[string]any
		if err := json.Unmarshal([]byte(line), &entry); err != nil {
			t.Fatalf("an owed line is no JSON: %q: %v", line, err)
		}
		lines = append(lines, entry)
	}
	fresh := lines[rig.owedLines:]
	rig.owedLines = len(lines)
	return fresh
}

func (rig *budgetRig) gauge(name, account string, id int64) (string, bool) {
	series := fmt.Sprintf(`%s{account=%q,installation="%d"} `, name, account, id)
	for _, line := range strings.Split(string(rig.metrics.Text(name)), "\n") {
		if value, ok := strings.CutPrefix(line, series); ok {
			return value, true
		}
	}
	return "", false
}

func requests(c budgetCounts) int { return c.reads + c.mints + c.lookups + c.redirects + c.limits }

// Two installations' reads in two passes, against a fake GitHub that answers every read with the
// installation's X-RateLimit-Limit, -Remaining, -Used and -Reset. The first pass has seen no answer
// of either, so each sends the floor, 100 requests, its installation lookup and the token mint the
// scan makes before its first read among them. The second pass reads each installation's window
// from those answers: acme, with about 13,900 left and two passes to its reset, sends the most,
// 1,000; widgets, whose 98 reads left its window 2 requests over the share kept, sends those 2, the
// floor yielding to the kept share. Each installation's requests are its own allowance whatever the
// other's. The control: the old step sends 100 requests a pass for both installations together.
func TestEachInstallationsRepairReadsFollowItsOwnRateWindow(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(10 * time.Minute).Truncate(time.Second)
	acme := &budgetAccount{name: "acme", id: 101, objects: 1200, used: 1000, reset: reset}
	widgets := &budgetAccount{name: "widgets", id: 202, objects: 300, used: 10400, reset: reset}
	rig := newBudgetRig(t, budgetSetup{}, acme, widgets)
	rig.step.ReadPace = time.Millisecond

	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	first := rig.github.taken()
	for _, a := range []string{"acme", "widgets"} {
		if got := requests(first[a]); got != CIRepairReadsPerPass || first[a].mints != 1 {
			t.Errorf("%s's first pass, with no window seen, sent %d requests (%+v), want the floor %d with one mint", a, got, first[a],
				CIRepairReadsPerPass)
		}
	}

	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	second := rig.github.taken()
	if got := requests(second["acme"]) - requests(first["acme"]); got != CIRepairMostReadsPerPass {
		t.Errorf("acme's second pass, with about 13,900 left two passes before its reset, sent %d requests, want the most, %d",
			got, CIRepairMostReadsPerPass)
	}
	rig.github.mu.Lock()
	left := gitHubLimit - (widgets.used - second["widgets"].reads + first["widgets"].reads) - int(keptShare(gitHubLimit))
	rig.github.mu.Unlock()
	if got := requests(second["widgets"]) - requests(first["widgets"]); left != 2 || got != left {
		t.Errorf("widgets' second pass, with its window %d requests over the kept share, sent %d requests, want those %d", left, got, left)
	}
	if got, want := rig.owed("acme", 0), acme.objects-second["acme"].reads; got != want {
		t.Errorf("acme owes %d receipts after its reads, want %d: its objects less the ones GitHub answered", got, want)
	}
	if got, want := rig.owed("widgets", 0), widgets.objects-second["widgets"].reads; got != want {
		t.Errorf("widgets owes %d receipts after its reads, want %d", got, want)
	}
}

// A pass at its bound reports, for each installation, what waits: one log line and the two gauges,
// the distinct objects still owed and the seconds they take at the pass's allowance, a pass spacing
// for each allowance's worth, where the spacing is at least the 5-minute interval. widgets' window
// leaves 500 requests over the kept share, and the other callers' pace takes the rest of what it
// gives, so each pass sends the floor of 100 reads (its token already minted) of its 250 objects:
// 150 owed and two spacings after the first pass, 50 and one after the second, and after the third
// nothing owed and no series. Every unread receipt stays owed: the count the line names is the
// database's unclaimed receipts. The control: the old step logs no such line.
func TestAPassAtItsBoundReportsWhatEachInstallationStillOwes(t *testing.T) {
	t.Parallel()
	widgets := &budgetAccount{name: "widgets", id: 202, objects: 250, used: 10000, reset: time.Now().Add(20 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, widgets)
	rig.step.ReadPace = time.Millisecond
	rig.seen(widgets)
	for _, want := range []struct{ owed, passes int }{{150, 2}, {50, 1}, {0, 0}} {
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		if got := rig.owed("widgets", 0); got != want.owed {
			t.Fatalf("widgets owes %d unclaimed receipts after the pass, want %d", got, want.owed)
		}
		lines := rig.newOwedLines(t)
		objects, objectsShown := rig.gauge("envoy_dispatch_ci_repair_owed_objects", "widgets", widgets.id)
		drain, drainShown := rig.gauge("envoy_dispatch_ci_repair_drain_seconds_estimate", "widgets", widgets.id)
		if want.owed == 0 {
			if len(lines) != 0 || objectsShown || drainShown {
				t.Errorf("with nothing owed the pass logged %v and the gauges read %q, %q; want no line and no series", lines, objects, drain)
			}
			continue
		}
		if len(lines) != 1 {
			t.Fatalf("the pass logged %d owed lines, want 1 for widgets: %v", len(lines), lines)
		}
		line := lines[0]
		seconds, _ := line["drain_seconds_estimate"].(float64)
		spacing, _ := line["pass_spacing_seconds"].(float64)
		if line["account"] != "widgets" || line["installation"] != float64(widgets.id) || line["owed_objects"] != float64(want.owed) ||
			line["allowance"] != float64(CIRepairReadsPerPass) || line["read"] != float64(CIRepairReadsPerPass) ||
			spacing < reconcileInterval.Seconds() || seconds < float64(want.passes)*reconcileInterval.Seconds() || seconds > float64(want.passes)*spacing {
			t.Errorf("the owed line %v, want widgets, installation %d, %d owed, allowance and reads %d, and %d spacings of at least %s",
				line, widgets.id, want.owed, CIRepairReadsPerPass, want.passes, reconcileInterval)
		}
		if objects != strconv.Itoa(want.owed) || drain != strconv.Itoa(int(seconds)) {
			t.Errorf("the gauges read %q owed objects and %q drain seconds, want %d and the line's %v", objects, drain, want.owed, seconds)
		}
	}
}

// A pass of 1,000 reads for each of two installations ends inside the reconcile's deadline, against
// a fake GitHub that holds each read for its latency. Time runs at a fifth: 50 ms for GitHub's 250,
// a 20 ms pace for CIRepairReadPace's 100 and a 60 s deadline for the 5-minute pass; each read's
// own Postgres claim and NATS publish run at full time, so the scaled pass is the slower of the two
// against its deadline. Both windows are seen with the full budget four scaled passes before the
// reset, so each allowance is 1,000, and both tokens are minted before the pass, so each request is
// a read. The pace control: the transport admits an installation's requests after its first 6 at
// least a pace apart, so any 10 of its reads after the first 6, 9 paces apart at admission, span at
// least 8 paces from the first to the last to arrive, which leaves 1 pace for the time from
// admission to arrival to vary by; the pool control: reads overlap, at most CIRepairReadWorkers of
// one installation at once. The old step reads 100 a pass, one at a time.
func TestAThousandReadPassEndsInsideTheReconcileDeadline(t *testing.T) {
	t.Parallel()
	const scale = 5
	reset := time.Now().Add(4 * time.Minute).Truncate(time.Second)
	acme := &budgetAccount{name: "acme", id: 101, objects: 1050, used: 1, reset: reset}
	widgets := &budgetAccount{name: "widgets", id: 202, objects: 1050, used: 1, reset: reset}
	rig := newBudgetRig(t, budgetSetup{latency: 250 * time.Millisecond / scale}, acme, widgets)
	rig.step.ReadPace = CIRepairReadPace / scale
	rig.seen(acme)
	rig.seen(widgets)
	deadline := reconcileInterval / scale
	began := time.Now()
	rig.step.Run(t.Context(), began.Add(deadline))
	took := time.Since(began)
	t.Logf("the pass read %+v in %s of its %s deadline, %s at full time", rig.github.taken(), took, deadline, took*scale)
	if took >= deadline {
		t.Errorf("the pass took %s, past its %s deadline", took, deadline)
	}
	for _, a := range []*budgetAccount{acme, widgets} {
		got := rig.github.taken()[a.name]
		if got.reads != CIRepairMostReadsPerPass || got.mints != 0 || got.lookups != 0 {
			t.Errorf("%s: the pass sent %d reads, %d mints and %d lookups, want %d reads and nothing else", a.name, got.reads, got.mints,
				got.lookups, CIRepairMostReadsPerPass)
		}
		if got.mostInFlight < 2 || got.mostInFlight > CIRepairReadWorkers {
			t.Errorf("pool control: %s had at most %d reads in flight, want between 2 and %d", a.name, got.mostInFlight, CIRepairReadWorkers)
		}
		arrived := rig.github.arrived(a.name)
		const window = 10
		for i := CIRepairReadWorkers + window - 1; i < len(arrived); i++ {
			if span, least := arrived[i].Sub(arrived[i-(window-1)]), (window-2)*rig.step.ReadPace; span < least {
				t.Errorf("pace control: %s's reads %d to %d arrived within %s, under the %s their pace allows", a.name, i-window+2,
					i+1, span, least)
				break
			}
		}
		if owed := rig.owed(a.name, 0); owed != a.objects-CIRepairMostReadsPerPass {
			t.Errorf("%s owes %d receipts after the pass, want %d", a.name, owed, a.objects-CIRepairMostReadsPerPass)
		}
	}
}

// A read whose start the pass's deadline would pass is not started, and its receipt waits for the
// next pass. acme may read 20 objects a pass at one read a second after its first 6, and the pass
// ends 2.5 s after it starts, so it reads 6 at once, one at 1 s and one at 2 s, and leaves the rest
// owed. The next pass, paced at a millisecond, reads every object the first left, and no object is
// read twice. The control: a pass that started its reads past the deadline would read more than 9.
func TestAReadWhoseStartWouldPassTheDeadlineWaitsForTheNextPass(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 20, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadsPerPass, rig.step.ReadPace = acme.objects, time.Second
	rig.step.Run(t.Context(), time.Now().Add(2500*time.Millisecond))
	first := rig.github.taken()["acme"].reads
	if first < CIRepairReadWorkers || first > CIRepairReadWorkers+3 {
		t.Errorf("the deadline-bound pass read %d objects, want the first %d and the ones its pace starts in 2.5 s", first, CIRepairReadWorkers)
	}
	if owed := rig.owed("acme", 0); owed != acme.objects-first {
		t.Errorf("acme owes %d receipts after the first pass, want %d: the objects it did not read", owed, acme.objects-first)
	}
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	reads := rig.github.reads()
	if len(reads) != acme.objects || rig.owed("acme", 0) != 0 {
		t.Errorf("after the second pass %d objects were read and %d receipts are owed, want all %d read", len(reads), rig.owed("acme", 0), acme.objects)
	}
	for id, n := range reads {
		if n != 1 {
			t.Errorf("object %s was read %d times, want once", id, n)
		}
	}
}

// A range that a pass reaches with its installation's allowance spent is left as it was, so the
// next pass, which takes ranges in the order they were last scanned, reaches it first. acme may read
// 10 objects a pass; its loss is two ranges, the first of 30 objects and the second of 10. The first
// pass reads 10 of the first range; the second pass reads the 10 of the second. The control: a pass
// that marked the second range scanned would take the first range first again, and the second's
// objects would wait behind all of the first's.
func TestARangeLeftWithoutAllowanceGoesFirstNextPass(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 40, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{cut: 30}, acme)
	rig.seen(acme)
	rig.step.ReadsPerPass, rig.step.ReadPace = 10, time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if owed := rig.owed("acme", 30); owed != 10 {
		t.Fatalf("the first pass left %d of the second range's 10 objects owed, want all 10: the first range comes first", owed)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if owed := rig.owed("acme", 30); owed != 0 {
		t.Errorf("the second pass left %d of the second range's objects owed, want none: the range the first pass could not read goes first", owed)
	}
}

// A repository the App is not installed on does not name its installation's window and costs it
// one lookup and no reads. acme's 5 receipts of a removed repository, alphabetically first of its
// repositories, come before 1,100 of a live one; its window, seen through the live repository, has
// the full budget two passes before the reset. The pass looks the removed repository up once,
// sends it no read, and reads 999 live objects: its allowance of 1,000 less that lookup. The
// control: an installation named by the alphabetically first repository falls to the floor of 100.
func TestARepositoryTheAppIsNotOnCostsOneLookupAndNoReads(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1100, removed: 5, used: 1, reset: time.Now().Add(10 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	got := rig.github.taken()["acme"]
	if want := CIRepairMostReadsPerPass - 1; got.lookups != 1 || got.reads != want || requests(got) != want+1 {
		t.Errorf("the pass sent %d lookups, %d reads and %d mints, want one lookup of the removed repository and %d reads of the live one",
			got.lookups, got.reads, got.mints, want)
	}
	if owed := rig.owed("acme", acme.removed); owed != acme.objects-got.reads {
		t.Errorf("acme owes %d live receipts after the pass, want %d", owed, acme.objects-got.reads)
	}
	if owed := rig.owed("acme", 0) - rig.owed("acme", acme.removed); owed != acme.removed {
		t.Errorf("acme owes %d receipts of the removed repository, want all %d: nothing read them", owed, acme.removed)
	}
}

// A repository whose installation lookup fails for another reason than an absent installation
// costs one lookup a pass, and its receipts stay owed for the range's next round, as any receipt
// whose read failed does, while the installation's other repositories read. acme may read 10
// objects a pass, so a pass scans at most 40 rows; its 50 receipts of a repository whose lookup
// GitHub answers 500 come ahead of 30 of a live one. The first pass scans 40
// failing receipts; the second, with the lookup still failing, passes the last 10 and reads live
// objects. Once the lookup answers, later passes read every object once. The control: a pass that
// held the cursor at the first failing receipt would read no live object while the lookup fails.
func TestARepositoryWhoseLookupFailsLeavesItsReceiptsOwedWhileTheRestRead(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 30, flaky: 50, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadsPerPass, rig.step.ReadPace = 10, time.Millisecond
	rig.github.mu.Lock()
	rig.github.failing = true
	rig.github.mu.Unlock()
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	failing := rig.github.taken()["acme"]
	if failing.reads == 0 || failing.lookups == 0 {
		t.Fatalf("two passes with the lookup failing sent %d reads and %d lookups, want the live repository's reads past the failing receipts",
			failing.reads, failing.lookups)
	}
	if owed := rig.owed("acme", 0) - rig.owed("acme", acme.flaky); owed != acme.flaky {
		t.Fatalf("after two passes %d of the failing repository's %d receipts are owed, want all", owed, acme.flaky)
	}
	rig.github.mu.Lock()
	rig.github.failing = false
	rig.github.mu.Unlock()
	for pass := 0; pass < 15 && rig.owed("acme", 0) > 0; pass++ {
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	}
	reads := rig.github.reads()
	if owed := rig.owed("acme", 0); owed != 0 || len(reads) != acme.objects+acme.flaky {
		t.Errorf("after the lookup answered, %d receipts are owed and %d objects read, want none owed and all %d read", owed, len(reads),
			acme.objects+acme.flaky)
	}
	for id, n := range reads {
		if n != 1 {
			t.Errorf("object %s was read %d times, want once", id, n)
		}
	}
}

// A redirect's follow-up waits its turn like every other request, so GitHub's secondary limit sees
// no burst of follow-ups, and one whose turn would pass the deadline is not sent: its read's object
// stays unrequested, its claim is released, and the next pass reads it. acme may send 200 requests a
// pass at one a second after its first 6, and the pass ends 6.6 s after it starts; GitHub redirects
// the read of the last of its twelve objects. That read's first request takes its turn at 6 s, and
// its follow-up's turn, 7 s, comes after the deadline, so the first pass reads the other 11 and the
// next pass reads the twelfth, once. The control: a follow-up that went without waiting its turn
// would read the twelfth in the first pass.
func TestARedirectFollowUpWaitsItsTurn(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: movedAccount, id: 101, objects: 12, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.moved["70011"] = true
	rig.github.mu.Unlock()
	rig.step.ReadsPerPass, rig.step.ReadPace = 200, time.Second
	began := time.Now()
	rig.step.Run(t.Context(), began.Add(6600*time.Millisecond))
	got := rig.github.taken()[acme.name]
	if reads := rig.github.reads(); got.redirects != 1 || reads["70011"] != 0 || len(reads) != acme.objects-1 {
		t.Fatalf("the first pass sent %d redirected requests and read %v, want the redirect alone for the twelfth and the other 11 read",
			got.redirects, reads)
	}
	if owed := rig.owed(acme.name, 0); owed != 1 {
		t.Fatalf("acme owes %d receipts after the first pass, want the twelfth", owed)
	}
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads, owed := rig.github.reads(), rig.owed(acme.name, 0); reads["70011"] != 1 || owed != 0 {
		t.Errorf("after the second pass the twelfth was read %d times and %d receipts are owed, want one read and none owed",
			reads["70011"], owed)
	}
}

// An installation with 10 requests left of its window sends GitHub nothing: 10 is under the 30%
// kept, so the pass's allowance is 0, and the check before each request finds the window at the
// kept share. acme's window, seen through its warm token, has 14,990 of 15,000 used; the pass sends
// no read, no mint and no lookup, its 5 receipts stay owed, and its owed line names the allowance of
// 0 and a drain counted from the window's reset. The control: the old step, whose floor of 100
// overrode the window, reads all 5.
func TestAnInstallationWithTenRequestsLeftSendsNothing(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 5, used: 14990, reset: time.Now().Add(20 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; requests(got) != 0 {
		t.Errorf("with 10 requests left the pass sent %d requests (%+v), want none", requests(got), got)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects {
		t.Errorf("acme owes %d receipts after the pass, want all %d", owed, acme.objects)
	}
	lines := rig.newOwedLines(t)
	if len(lines) != 1 {
		t.Fatalf("the pass logged %d owed lines, want 1 for acme: %v", len(lines), lines)
	}
	seconds, _ := lines[0]["drain_seconds_estimate"].(float64)
	if lines[0]["allowance"] != float64(0) || seconds < time.Until(acme.reset).Seconds() {
		t.Errorf("the owed line %v, want an allowance of 0 and a drain of at least the %s to the window's reset", lines[0],
			time.Until(acme.reset).Round(time.Second))
	}
}

// Another caller's burst during a pass stops the repair at the 30% kept, though the pass began with
// budget to spare: before each request the repair reads its installation's window again, from the
// newest GitHub answer any caller of the process got, and sends nothing once the window is down to
// the kept share. acme's window has nearly all of 15,000 left two passes before its reset, so the
// pass may send 1,000 requests; GitHub answers its tenth read with 10,500 used, the share another
// caller's burst took, and every answer after says the same. The pass reads at most the 6 reads in
// flight then beyond the tenth, and every receipt it did not read stays owed. The control: a repair
// that read the window once a pass reads all 100 objects.
func TestAnotherCallersBurstStopsTheRepairAtTheKeptShare(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 100, used: 1, reset: time.Now().Add(10 * time.Minute).Truncate(time.Second),
		burstAfter: 10, burstTo: gitHubLimit - int(keptShare(gitHubLimit))}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = 20 * time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	got := rig.github.taken()[acme.name]
	if got.reads < 10 || got.reads > 10+CIRepairReadWorkers {
		t.Errorf("after the burst at the tenth read the pass read %d objects, want 10 and at most the %d in flight", got.reads, CIRepairReadWorkers)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects-got.reads {
		t.Errorf("acme owes %d receipts after the pass, want %d: every object it did not read", owed, acme.objects-got.reads)
	}
}

// A read GitHub refuses with its secondary limit stops its installation's reads for the pass and
// releases its claim, so its receipt stays owed and visible: GitHub asks a client that meets the
// limit to send nothing until it passes. acme's first read is refused; the 5 reads sent with it
// finish, the other 3 wait their turn, 2 s apart, and are refused, and every unread receipt, the
// refused one's included, stays owed. The next pass reads each object once. The controls: a repair
// that kept the refused read's claim would leave that receipt claimed and unread, and one that went
// on after the refusal would read the other 3 in the first pass.
func TestASecondaryLimitStopsTheInstallationAndLeavesTheReceiptOwed(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 9, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.limited["70000"] = true
	rig.github.mu.Unlock()
	rig.step.ReadPace = 2 * time.Second
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	first := rig.github.reads()
	if got := rig.github.taken()[acme.name]; got.limits != 1 || len(first) > CIRepairReadWorkers-1 || first["70006"]+first["70007"]+first["70008"] != 0 {
		t.Fatalf("the first pass met %d limits and read %v, want one limit and only the reads sent with it", got.limits, first)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects-len(first) {
		t.Fatalf("after the limit acme owes %d receipts, want %d: every object not read, the refused one's included", owed,
			acme.objects-len(first))
	}
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	reads := rig.github.reads()
	if owed := rig.owed(acme.name, 0); len(reads) != acme.objects || owed != 0 {
		t.Errorf("after the second pass %d objects were read and %d receipts are owed, want all %d read", len(reads), owed, acme.objects)
	}
	for id, n := range reads {
		if n != 1 {
			t.Errorf("object %s was read %d times, want once", id, n)
		}
	}
}

// A redirect's follow-up that the allowance refuses leaves the object it would read unrequested, so
// the read's claim is released and its receipt stays owed for the next pass, every request counted.
// acme may send 1 request a pass and GitHub redirects the read of its one object, so the pass sends
// the first request and the allowance refuses the follow-up. The receipt stays owed; the next pass,
// allowed 2, reads the object at its new place, once. The control: a read whose first request went
// out counted as sent though GitHub answered only a redirect would keep the claim, and the object
// would never be read.
func TestARefusedRedirectFollowUpLeavesItsReceiptOwed(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: movedAccount, id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.moved["70000"] = true
	rig.github.mu.Unlock()
	rig.step.ReadsPerPass, rig.step.ReadPace = 1, time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.redirects != 1 || got.reads != 0 {
		t.Fatalf("the 1-request pass sent %d redirected requests and %d reads, want the redirect alone", got.redirects, got.reads)
	}
	if owed := rig.owed(acme.name, 0); owed != 1 {
		t.Fatalf("after the refused follow-up %d receipts are owed, want the unread one", owed)
	}
	rig.step.ReadsPerPass = 2
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads, owed := rig.github.reads(), rig.owed(acme.name, 0); reads["70000"] != 1 || owed != 0 {
		t.Errorf("after the second pass object 70000 was read %d times and %d receipts are owed, want one read and none owed",
			reads["70000"], owed)
	}
}

// Two objects whose reads GitHub always redirects drain under an allowance that one read and its
// follow-up fit: a read reserves the requests its redirects can take, so a later read cannot spend
// them. acme may send 2 requests a pass, and GitHub answers each redirect a second late, so any
// first requests sent together are all out before any follow-up. The first object is read in the
// first pass and the second in the next. The control: reads that each reserved only their first
// request would send both first requests, have both follow-ups refused, and read neither object.
func TestRedirectedReadsDrainUnderAnAllowanceOneReadFits(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: movedAccount, id: 101, objects: 2, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.moved["70000"], rig.github.moved["70001"] = true, true
	rig.github.onRedirect = func() { time.Sleep(time.Second) }
	rig.github.mu.Unlock()
	rig.step.ReadsPerPass, rig.step.ReadPace = 2, time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads := rig.github.reads(); len(reads) != 1 || rig.owed(acme.name, 0) != 1 {
		t.Fatalf("the first pass read %v and left %d receipts owed, want one object read and one owed", reads, rig.owed(acme.name, 0))
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads := rig.github.reads(); reads["70000"] != 1 || reads["70001"] != 1 || rig.owed(acme.name, 0) != 0 {
		t.Errorf("after two passes the objects were read %v and %d receipts are owed, want each once and none owed", reads,
			rig.owed(acme.name, 0))
	}
}

// Two objects whose reads GitHub redirects twice drain under an allowance that one complete read
// fits: each read reserves 11 requests, more than the GitHub client's redirect limit lets one read
// send, or all that is left, so a later read cannot split the allowance under it. acme may send 3
// requests a pass and GitHub answers each redirect a second late. The first object is read in the
// first pass, in 3 requests, and the second in the next. The control: reads that reserved 2 each
// would leave the third request to the second read's first, and neither read would reach its
// object in any pass.
func TestRedirectChainsDrainUnderAnAllowanceOneReadFits(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: movedAccount, id: 101, objects: 2, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.hops["70000"], rig.github.hops["70001"] = 2, 2
	rig.github.onRedirect = func() { time.Sleep(time.Second) }
	rig.github.mu.Unlock()
	rig.step.ReadsPerPass, rig.step.ReadPace = 3, time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads := rig.github.reads(); len(reads) != 1 || rig.owed(acme.name, 0) != 1 {
		t.Fatalf("the first pass read %v and left %d receipts owed, want one object read and one owed", reads, rig.owed(acme.name, 0))
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads := rig.github.reads(); reads["70000"] != 1 || reads["70001"] != 1 || rig.owed(acme.name, 0) != 0 {
		t.Errorf("after two passes the objects were read %v and %d receipts are owed, want each once and none owed", reads,
			rig.owed(acme.name, 0))
	}
}

// A pass of reads that GitHub redirects twice reads as many objects as the old one-at-a-time loop:
// one for each 3 requests of the allowance. acme may send 30 requests a pass for its 20 objects,
// each read a redirect, a second redirect and the read, and GitHub answers each redirect 300 ms
// late. Each read reserves the requests its redirects can take and gives back what it leaves, so
// the pass reads 10 objects in 30 requests and leaves 10 owed. The control: reads that reserved 2
// each would spend the allowance on first requests and redirects and read almost none.
func TestARedirectHeavyPassReadsOneObjectForEachCompleteRead(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: movedAccount, id: 101, objects: 20, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	for i := range acme.objects {
		rig.github.hops[strconv.Itoa(70000+i)] = 2
	}
	rig.github.onRedirect = func() { time.Sleep(300 * time.Millisecond) }
	rig.github.mu.Unlock()
	rig.step.ReadsPerPass, rig.step.ReadPace = 30, time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	got := rig.github.taken()[acme.name]
	if reads := rig.github.reads(); len(reads) != 10 || requests(got) != 30 || rig.owed(acme.name, 0) != 10 {
		t.Errorf("the pass read %d objects in %d requests and left %d owed, want 10 in 30 and 10 owed", len(reads), requests(got),
			rig.owed(acme.name, 0))
	}
}

// A receipt that arrives while a refused read's claim is released does not keep the claim: a
// receipt that inherits an object's claim takes the object's lock, which the release takes too, and
// copies the claim again under it. GitHub holds acme's redirect while a second receipt of the same
// object, of the copy after the lost one, is applied in a transaction that inherits the claim and
// commits half a second later; the follow-up is refused, as the pass may send 1 request. The release
// waits for that commit and clears both receipts, so the next pass reads the object once. The
// control: a receipt that inherited the claim without the lock would commit holding it after the
// release cleared only the first receipt, and the object would never be read.
func TestAReleasedClaimIsNotKeptByAReceiptArrivingAcrossTheRelease(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: movedAccount, id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	committed := make(chan error, 1)
	rig.github.mu.Lock()
	rig.github.moved["70000"] = true
	rig.github.onRedirect = func() {
		tx, err := rig.pool.Begin(t.Context())
		if err != nil {
			committed <- err
			return
		}
		late := Message{PublishedAt: time.Now(), StreamSeq: 1000, Receipt: &contracts.GitHubCIReceipt{
			Repository: contracts.GitHubCIReceiptRepository{FullName: movedAccount + "/app", ID: 1}, HeadSHA: readerSHA,
			Kind: contracts.GithubCheckRun, ObjectID: 70000, DeliveryGUID: "late-1", RawStream: cievidence.CopiesStream,
			RawSequence: 2, RawEpoch: rig.epoch,
		}}
		if _, err := applyReceipt(t.Context(), tx, late); err != nil {
			_ = tx.Rollback(t.Context())
			committed <- err
			return
		}
		go func() {
			time.Sleep(500 * time.Millisecond)
			committed <- tx.Commit(context.WithoutCancel(t.Context()))
		}()
	}
	rig.github.mu.Unlock()
	rig.step.ReadsPerPass, rig.step.ReadPace = 1, time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if err := <-committed; err != nil {
		t.Fatalf("apply the late receipt: %v", err)
	}
	if owed := rig.owed(acme.name, 0); owed != 2 {
		t.Fatalf("after the release %d receipts of the object are owed, want both, the late one included", owed)
	}
	rig.github.mu.Lock()
	rig.github.onRedirect = nil
	rig.github.mu.Unlock()
	rig.step.ReadsPerPass = 2
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if reads := rig.github.reads(); reads["70000"] != 1 {
		t.Errorf("the next pass read object 70000 %d times, want once", reads["70000"])
	}
}

// An installation's reads that are ready go while a later lookup of the same installation waits.
// acme's 5 receipts of a repository whose installation Dispatch knows come before 5 of a repository
// whose lookup GitHub holds past the 3 s pass. The pass reads the 5 known objects while the lookup
// waits, and the other 5 receipts stay owed. The control: a pass that looked up every repository of
// the installation before its first read would spend its 3 s on the lookup and read nothing.
func TestReadyReadsDoNotWaitForALaterLookup(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 5, late: 5, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.stalled = acme.name + "/" + lateRepo
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(3*time.Second))
	if got := rig.github.taken()[acme.name].reads; got != acme.objects {
		t.Errorf("with the later lookup stalled the pass read %d of the %d ready objects, want all", got, acme.objects)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.late {
		t.Errorf("acme owes %d receipts after the pass, want the %d behind the stalled lookup", owed, acme.late)
	}
}

// A read GitHub may have served keeps its claim when its answer is lost, so a later pass does not
// read the object again. GitHub starts answering acme's one object and drops the connection before
// the body ends; the pass's read fails after its request went out. The receipt stays claimed, and
// the next pass sends no request for it. The control: a pass that released the claim of every read
// that failed would leave the receipt owed and read it again.
func TestAReadWhoseAnswerIsLostKeepsItsClaim(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.dropped["70000"] = true
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	first := rig.github.taken()[acme.name].drops
	if first == 0 {
		t.Fatal("the pass sent no read of the object whose answer GitHub drops")
	}
	if owed := rig.owed(acme.name, 0); owed != 0 {
		t.Fatalf("after a read whose answer was lost %d receipts are owed, want none: the read may have reached GitHub", owed)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if again := rig.github.taken()[acme.name].drops; again != first {
		t.Errorf("the next pass sent %d more reads of the object, want none", again-first)
	}
}

// One installation whose lookup stalls does not hold up another's reads in the same proven range.
// aardvark's repository is not in the installation cache and GitHub holds its lookup past the
// pass; widgets' window is seen. The pass, 3 s long, reads widgets' objects while aardvark's
// lookup waits, and aardvark's receipts stay owed. The control: a pass that named every
// installation before any read would spend its 3 s on aardvark's lookup and read nothing.
func TestAStalledLookupDoesNotHoldUpAnotherInstallationsReads(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
	aardvark := &budgetAccount{name: "aardvark", id: 303, objects: 20, used: 1, reset: reset}
	widgets := &budgetAccount{name: "widgets", id: 202, objects: 20, used: 1, reset: reset}
	rig := newBudgetRig(t, budgetSetup{}, aardvark, widgets)
	rig.seen(widgets)
	rig.github.mu.Lock()
	rig.github.stalled = aardvark.name
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(3*time.Second))
	if got := rig.github.taken()[widgets.name].reads; got != widgets.objects {
		t.Errorf("with aardvark's lookup stalled, widgets read %d of its %d objects, want all", got, widgets.objects)
	}
	if owed := rig.owed(aardvark.name, 0); owed != aardvark.objects {
		t.Errorf("aardvark owes %d receipts after its stalled pass, want all %d", owed, aardvark.objects)
	}
}
