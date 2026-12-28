//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package cievents

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	"github.com/sjawhar/envoy/internal/testwait"
)

const reconcileInterval = 5 * time.Minute

const gitHubLimit = 15000

const ceilingUsed = 9000

const gitHubGraphQLLimit = 12500

const removedRepo = "aaa-removed"

const flakyRepo = "flaky"

const lateRepo = "late"

const movedAccount = "acme"

// The allowance of one installation for one pass, from its REST core window: what the window
// leaves under 9,000 used, 60% of 15,000, and over the other callers' pace until the reset, spread
// over the passes left, between 100 and 1,000, at a pass every 5 minutes, and never more than the
// window leaves under 9,000. Each row's want is worked by hand: with 3,000 used, 1,000 of them the
// repair's, 30 minutes to the reset, 6,000 under 9,000 less the others' 2,000 again over 6 passes is
// 666; with 500 used in a window 2 minutes old, which counts as a pass old, 8,500 less 500 × 58 / 5
// over 12 passes is 225; with 8,990 used, 10 are left under 9,000, under the floor, and at or past
// 9,000 the allowance is 0. The controls: the near-ceiling row would read 1,000 if the ceiling were
// left out, the row 10 under it would read 100 and the rows at and past it 100 if the floor
// overrode the ceiling, the row at 9,000 would read 100 with a ceiling of 70%, and the row with the
// repair's own reads would read 500 if they counted as the other callers'.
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
		{name: "the repair's own reads are not the others' pace", window: window(3000, 30*time.Minute), own: 1000, want: 666},
		{name: "the others' pace with no reads of the repair", window: window(3000, 30*time.Minute), want: 500},
		{name: "a window younger than a pass", window: window(500, 58*time.Minute), want: 225},
		{name: "near the ceiling", window: window(8800, 5*time.Minute), want: 100},
		{name: "10 under the ceiling", window: window(8990, 5*time.Minute), want: 10},
		{name: "at the ceiling", window: window(9000, 20*time.Minute), want: 0},
		{name: "past the ceiling", window: window(12000, 20*time.Minute), want: 0},
		{name: "10 remaining", window: window(14990, 20*time.Minute), want: 0},
	} {
		if got := repairAllowance(row.window, row.own, now, reconcileInterval); got != row.want {
			t.Errorf("%s: allowance %d, want %d", row.name, got, row.want)
		}
	}
}

// The drain of the worst outage Dispatch repairs, at the 18 December peak, under the deployed
// limits, as a model whose inputs Dispatch's own records measured. Dispatch repairs after an outage
// of up to 24 hours; with the reader 1 hour behind when it starts, 13 hours of copies expire, and a
// receipt's 72 hours count from its storage, so the oldest missed object has 72 - 25 = 47 hours
// left when Dispatch resumes and the newest 60. Objects: about 110,000 missed (INFRA-3663), split as
// the busiest 13 hours of that day split the CI objects Dispatch recorded, 58,580 of 66,930 workflow
// jobs and run attempts installation A's, so 96,275 owed to A, with the lighter load, and 13,725 to
// B. Requests: each object is one read, plus GitHub's redirects at the rate Dispatch counted them,
// 21 of 390,055 installation and App calls on 24 and 25 December, plus for each installation a
// token mint an hour and an installation lookup for each active repository every 10 minutes, the
// cache's life: 22 repositories of A and 4 of B had CI deliveries in the 13 hours. Receipts: 3.08 an
// object, 67,242 workflow-run deliveries for 21,834 run attempts in those hours, so the scan's 4 rows
// a request hold a pass's reads. Background: every other caller spends each installation's busiest
// charged hour, 5,391 and 8,342 of 15,000, evenly, each request counted when it is sent; the busiest
// windows Dispatch recorded on 24 and 25 December were 5,349 and 8,338. Caps: the allowance a pass
// gives each installation (repairAllowance), the floor of 100 yielding to the ceiling, at most
// 1,000; each request admitted by the check before it (atCeiling) against the window as GitHub's
// answer to the request before it names it, every caller's requests sent before it counted; a pace
// of 100 ms a request after the first 6; and the delivery reconcile's 5 minutes, the pass's
// deadline, waited after each pass that takes 60 s for the reconcile's other steps plus its paced
// requests; the allowance spreads the budget at a pass every 5 minutes. Dispatch resumes at each
// quarter of the hour of each window. Each installation's objects were stored evenly over the 13
// hours and are read in receipt order, so each has its own deadline, 47 hours after the resume plus
// its storage's offset, and a pass's reads count as applied when the pass ends; every object must be
// applied before its deadline. The budget, in numbers of its own: each request of the repair goes
// while its window has fewer than 9,000 used, 60% of 15,000, and every window's total at its reset,
// every caller's requests of the window and the repair's sent in it, is under 10,500, 70%. The 1,500
// between are for the requests of other callers that no answer has shown the repair when it checks,
// which this model, counting each request as it is sent, does not have. The requests per object are
// the model's output. The control runs the old fixed 100 requests a pass, shared by both
// installations, through the same model, which must leave an object owed past its deadline, and the
// test names that object.
func TestAPeakOutageDrainsInsideTheReceiptsLifeAndTheOldCapDoesNot(t *testing.T) {
	t.Parallel()
	const oldest, lost = 72*time.Hour - 24*time.Hour - time.Hour, 13 * time.Hour
	installations := []drainInstallation{
		{name: "A", objects: 96275, othersPerHour: 5391, repositories: 22},
		{name: "B", objects: 13725, othersPerHour: 8342, repositories: 4},
	}
	budgeted := func(windows []githubrate.Window, own []int, _ []int, now time.Time) []int {
		allowed := make([]int, len(windows))
		for i := range windows {
			allowed[i] = repairAllowance(windows[i], own[i], now, reconcileInterval)
		}
		return allowed
	}
	fixed := func(_ []githubrate.Window, _ []int, owed []int, _ time.Time) []int {
		return shareByOwed(100, owed)
	}
	inside := func(name string, allowance drainAllowance) (drained, underCeiling, underLine bool, late []string) {
		drained, underCeiling, underLine = true, true, true
		for _, into := range []time.Duration{0, 15 * time.Minute, 30 * time.Minute, 45 * time.Minute} {
			got := drainOutage(installations, allowance, into, oldest, lost)
			t.Logf("%s, resumed %s into each window: drained %t in %s over %d passes, the least time a receipt had left when its"+
				" object was applied %s, %.4f requests an object; the most used at a request of the repair: %d of %s's 15,000"+
				" and %d of %s's; busiest window at its reset: the repair %d and every caller %d of %s's 15,000, the repair %d"+
				" and every caller %d of %s's; a request at or past 9,000 used: %t; a window at or past 10,500 at its reset: %t",
				name, into, got.done, got.took, got.passes, got.leastLeft, got.requestsPerObject(),
				got.mostAtSend[0], installations[0].name, got.mostAtSend[1], installations[1].name,
				got.peakOwn[0], got.peakTotal[0], installations[0].name, got.peakOwn[1], got.peakTotal[1], installations[1].name,
				got.pastCeiling, got.pastLine)
			if got.late != "" {
				t.Logf("%s, resumed %s into each window: %s", name, into, got.late)
				late = append(late, got.late)
			}
			drained = drained && got.done && got.late == ""
			underCeiling = underCeiling && !got.pastCeiling
			underLine = underLine && !got.pastLine
		}
		return drained, underCeiling, underLine, late
	}
	if drained, underCeiling, underLine, late := inside("the budgeted allowance", budgeted); !drained || !underCeiling || !underLine {
		t.Errorf("the budgeted allowance applied every object before its receipt expired: %t (%v); sent every request under"+
			" 9,000 used: %t; left every window under 10,500 at its reset: %t", drained, late, underCeiling, underLine)
	}
	if drained, _, _, late := inside("control: the fixed 100 a pass", fixed); drained || len(late) == 0 {
		t.Errorf("control: the fixed 100 requests a pass applied every object before its receipt expired, so the check cannot tell the limits apart")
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
	mostAtSend        []int
	peakOwn           []int
	peakTotal         []int
	pastCeiling       bool
	pastLine          bool
	leastLeft         time.Duration
	late              string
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

func drainOutage(installations []drainInstallation, allowance drainAllowance, into, oldest, lost time.Duration) drainResult {
	const horizon = 200 * time.Hour
	const otherSteps = time.Minute
	start := time.Date(2026, 12, 18, 13, 0, 0, 0, time.UTC)
	n := len(installations)
	owed, own, carried := make([]int, n), make([]int, n), make([]int, n)
	others, reset := make([]float64, n), make([]time.Time, n)
	minted, looked := make([]time.Time, n), make([]time.Time, n)
	result := drainResult{mostAtSend: make([]int, n), peakOwn: make([]int, n), peakTotal: make([]int, n), leastLeft: horizon}
	stored := func(i, k int) time.Duration {
		return time.Duration(int64(lost) * int64(k) / int64(installations[i].objects))
	}
	firstRead, reads := make([]int, n), make([]int, n)
	charge := func(i, total int) {
		result.peakTotal[i] = max(result.peakTotal[i], total)
		result.pastLine = result.pastLine || total >= 10500
	}
	atReset := func(i int, at time.Time) {
		result.peakOwn[i] = max(result.peakOwn[i], own[i])
		charge(i, int(math.Ceil(others[i]+float64(installations[i].othersPerHour)*reset[i].Sub(at).Hours()))+own[i])
	}
	for i, inst := range installations {
		owed[i] = inst.objects
		reset[i] = start.Add(gitHubRateWindow - into)
		others[i] = float64(inst.othersPerHour) * into.Hours()
	}
	for at := start; at.Sub(start) <= horizon; {
		windows := make([]githubrate.Window, n)
		for i := range installations {
			used := min(int(math.Ceil(others[i]))+own[i], gitHubLimit)
			windows[i] = githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: used, Remaining: gitHubLimit - used, Reset: reset[i]}
		}
		allowed := allowance(windows, own, owed, at)
		most, left := 0, 0
		for i, inst := range installations {
			firstRead[i] = inst.objects - owed[i]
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
			planned := min(allowed[i], overhead) + read + int(math.Ceil(float64(read)*redirectsPerRequest))
			before, after := 0, 0
			for j := range planned {
				sentAt := at.Add(time.Duration(max(j-CIRepairReadWorkers+1, 0)) * CIRepairReadPace)
				w := githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Reset: reset[i]}
				if sentAt.Before(reset[i]) {
					w.Used = int(math.Ceil(others[i]+float64(inst.othersPerHour)*sentAt.Sub(at).Hours())) + own[i] + before
				} else {
					w.Reset = reset[i].Add(gitHubRateWindow)
					w.Used = int(math.Ceil(float64(inst.othersPerHour)*sentAt.Sub(reset[i]).Hours())) + carried[i] + after
				}
				w.Remaining = gitHubLimit - w.Used
				if atCeiling(w, 0, sentAt) {
					break
				}
				result.mostAtSend[i] = max(result.mostAtSend[i], w.Used)
				result.pastCeiling = result.pastCeiling || w.Used >= ceilingUsed
				if sentAt.Before(reset[i]) {
					before++
				} else {
					after++
				}
			}
			sent := before + after
			rest := sent - min(sent, allowed[i], overhead)
			read = min(read, max(rest-int(math.Ceil(float64(rest)*redirectsPerRequest)), 0))
			owed[i] -= read
			reads[i] = read
			own[i] += before
			carried[i] += after
			result.objects += read
			result.requests += sent
			most, left = max(most, sent), left+owed[i]
		}
		result.passes++
		took := otherSteps + time.Duration(max(most-CIRepairReadWorkers, 0))*CIRepairReadPace
		end := at.Add(took)
		for i, inst := range installations {
			if reads[i] == 0 && owed[i] == 0 {
				continue
			}
			k := firstRead[i]
			deadline := start.Add(oldest + stored(i, k))
			if reads[i] > 0 {
				result.leastLeft = min(result.leastLeft, deadline.Sub(end))
			}
			if result.late == "" && end.After(deadline) {
				result.late = fmt.Sprintf("%s's object %d of %d, stored %s into the %s of lost copies, was still owed when its receipt"+
					" expired %s after the resume", inst.name, k+1, inst.objects, stored(i, k), lost, deadline.Sub(start))
			}
		}
		if left == 0 {
			for i, inst := range installations {
				atReset(i, at)
				if carried[i] > 0 {
					charge(i, inst.othersPerHour+carried[i])
				}
			}
			result.took, result.done = at.Add(took).Sub(start), true
			return result
		}
		next := at.Add(took + reconcileInterval)
		for i, inst := range installations {
			if !next.Before(reset[i]) {
				atReset(i, at)
				others[i] = float64(inst.othersPerHour) * next.Sub(reset[i]).Hours()
				own[i], carried[i] = carried[i], 0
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
	name        string
	id          int64
	objects     int
	removed     int
	flaky       int
	late        int
	statuses    int
	used        int
	graphQLUsed int
	reset       time.Time
	burstAfter  int
	burstTo     int
	holdFirst   int
	held        chan struct{}
	// graphQLBurstTo, where set, is the GraphQL count GitHub's answer to a status query reports at
	// least: other callers spent up to it while the query was on its way.
	graphQLBurstTo int
}

type budgetCounts struct {
	reads, queries, mints, lookups, redirects, drops, limits, mostInFlight, rateLimits int
}

type budgetGitHub struct {
	t             *testing.T
	latency       time.Duration
	mu            sync.Mutex
	accounts      map[string]*budgetAccount
	byID          map[int64]*budgetAccount
	counts        map[string]*budgetCounts
	inFlight      map[string]int
	objects       map[string]int
	arrivals      map[string][]time.Time
	failing       bool
	limitedLookup string
	moved         map[string]bool
	hops          map[string]int
	dropped       map[string]bool
	// mismatched names objects whose read GitHub answers with 200 and the body of another object.
	mismatched map[string]bool
	// serverError names objects whose read GitHub answers with 502.
	serverError   map[string]bool
	stalled       string
	onRedirect    func()
	redirectDelay time.Duration
	limited       map[string]bool
	altRepo       string
	altID         int64
	holdForLimit  bool
	limitAnswered chan struct{}
	answeredLimit sync.Once
	limitHeld     int
	limitReady    chan struct{}
	heldForLimit  sync.Once
	refuse        func(http.ResponseWriter)
	rateLimitFail bool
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
		failing, limitedLookup := g.failing, g.limitedLookup == parts[1]+"/"+parts[2]
		named := a.id
		if g.altRepo == parts[1]+"/"+parts[2] {
			named = g.altID
		}
		g.mu.Unlock()
		if parts[2] == flakyRepo && failing {
			http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
			return
		}
		if limitedLookup {
			githubtest.WriteSecondaryLimit(w, "1")
			return
		}
		fmt.Fprintf(w, `{"id":%d,"app_slug":"cievents","permissions":{"checks":"read","metadata":"read"}}`, named)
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
		hook, delay := g.onRedirect, g.redirectDelay
		g.mu.Unlock()
		if hop < hops {
			answerLate(r, delay)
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
			if a, ok := g.accounts[account]; ok {
				a.used++
			}
		}
		limited := g.limited[id]
		if limited {
			delete(g.limited, id)
			g.counts[account].limits++
		}
		answered, holdForLimit, ready, refuse := g.limitAnswered, g.holdForLimit, g.limitReady, g.refuse
		g.mu.Unlock()
		if dropped {
			w.Header().Set("Content-Length", "1000")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(`{"id":`))
			return
		}
		if limited {
			// The refused read is answered once the reads sent beside it have reached GitHub, so the
			// pass meets the limit with the same requests in flight every run.
			if holdForLimit {
				select {
				case <-ready:
				case <-r.Context().Done():
				case <-time.After(5 * time.Second):
				}
			}
			if refuse != nil {
				refuse(w)
			} else {
				githubtest.WriteSecondaryLimit(w, "1")
			}
			g.answeredLimit.Do(func() { close(answered) })
			return
		}
		if holdForLimit {
			g.mu.Lock()
			g.limitHeld++
			held := g.limitHeld
			g.mu.Unlock()
			if held >= CIRepairReadWorkers-1 {
				g.heldForLimit.Do(func() { close(ready) })
			}
			select {
			case <-answered:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
		g.mu.Lock()
		a, ok := g.accounts[account]
		mine := 0
		if ok {
			g.inFlight[account]++
			g.counts[account].mostInFlight = max(g.counts[account].mostInFlight, g.inFlight[account])
			g.arrivals[account] = append(g.arrivals[account], arrived)
			a.used++
			if a.burstAfter > 0 && len(g.arrivals[account]) == a.burstAfter {
				a.used = max(a.used, a.burstTo)
			}
			// GitHub's count in an answer includes the request it answers and no request it does not,
			// so each answer carries the count it took, not the one the account reached later.
			mine = a.used
			if a.holdFirst > 0 && len(g.arrivals[account]) == a.holdFirst {
				close(a.held)
			}
		}
		g.mu.Unlock()
		if !ok || repo == removedRepo {
			g.t.Errorf("a read of %s, whose repository the App cannot read", r.URL.Path)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		if a.holdFirst > 0 {
			select {
			case <-a.held:
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
			}
		}
		answerLate(r, g.latency)
		g.mu.Lock()
		g.inFlight[account]--
		g.counts[account].reads++
		g.objects[id]++
		used := mine
		answerID := id
		if g.mismatched[id] {
			answerID = "1" + id
		}
		failed := g.serverError[id]
		g.mu.Unlock()
		h := w.Header()
		h.Set("X-RateLimit-Resource", githubrate.Core)
		h.Set("X-RateLimit-Limit", strconv.Itoa(gitHubLimit))
		h.Set("X-RateLimit-Used", strconv.Itoa(used))
		h.Set("X-RateLimit-Remaining", strconv.Itoa(max(gitHubLimit-used, 0)))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(a.reset.Unix(), 10))
		if failed {
			http.Error(w, `{"message":"Server Error"}`, http.StatusBadGateway)
			return
		}
		fmt.Fprintf(w, `{"id":%s,"head_sha":%q,"status":"completed"}`, answerID, readerSHA)
	case r.Method == http.MethodPost && len(parts) == 1 && parts[0] == "graphql":
		var query struct {
			Variables struct {
				Owner   string `json:"owner"`
				Context string `json:"context"`
			} `json:"variables"`
		}
		if err := json.NewDecoder(r.Body).Decode(&query); err != nil {
			g.t.Errorf("decode a GraphQL query: %v", err)
		}
		g.mu.Lock()
		a, ok := g.accounts[query.Variables.Owner]
		if ok {
			g.counts[a.name].queries++
			g.objects[strings.TrimPrefix(query.Variables.Context, "ci/")]++
			a.graphQLUsed++
			a.graphQLUsed = max(a.graphQLUsed, a.graphQLBurstTo)
		}
		g.mu.Unlock()
		if !ok {
			g.t.Errorf("a status query of %q, whose account the App is not on", query.Variables.Owner)
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		g.mu.Lock()
		used := a.graphQLUsed
		g.mu.Unlock()
		h := w.Header()
		h.Set("X-RateLimit-Resource", githubrate.GraphQL)
		h.Set("X-RateLimit-Limit", strconv.Itoa(gitHubGraphQLLimit))
		h.Set("X-RateLimit-Used", strconv.Itoa(used))
		h.Set("X-RateLimit-Remaining", strconv.Itoa(max(gitHubGraphQLLimit-used, 0)))
		h.Set("X-RateLimit-Reset", strconv.FormatInt(a.reset.Unix(), 10))
		fmt.Fprint(w, statusContextAnswer(query.Variables.Context))
	case r.Method == http.MethodGet && len(parts) == 1 && parts[0] == "rate_limit":
		// GitHub's counts of the installation whose token asks, as GitHub answers them: the true
		// counts, which no answer the client has taken need have named, at no cost to either.
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ghs_")
		id, _ := strconv.ParseInt(token, 10, 64)
		g.mu.Lock()
		a, ok := g.byID[id]
		var core, graphQL int
		if ok {
			g.counts[a.name].rateLimits++
			core, graphQL = a.used, a.graphQLUsed
		}
		fail := g.rateLimitFail
		g.mu.Unlock()
		if !ok {
			g.t.Errorf("GET /rate_limit with a token of no installation: %q", r.Header.Get("Authorization"))
			http.Error(w, `{"message":"Bad credentials"}`, http.StatusUnauthorized)
			return
		}
		if fail {
			http.Error(w, `{"message":"Server Error"}`, http.StatusInternalServerError)
			return
		}
		reset := a.reset.Unix()
		fmt.Fprintf(w, `{"resources":{"core":{"limit":%d,"used":%d,"remaining":%d,"reset":%d},"graphql":{"limit":%d,"used":%d,"remaining":%d,"reset":%d}}}`,
			gitHubLimit, core, max(gitHubLimit-core, 0), reset, gitHubGraphQLLimit, graphQL, max(gitHubGraphQLLimit-graphQL, 0), reset)
	default:
		g.t.Errorf("unexpected GitHub request: %s %s", r.Method, r.URL.Path)
		http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
	}
}

// answerLate holds an answer for d, as a slow GitHub holds it, or until the client gives up the
// request. The delay is the fake's behaviour under test, not a wait for the code to do something.
func answerLate(r *http.Request, d time.Duration) {
	if d <= 0 {
		return
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-timer.C:
	case <-r.Context().Done():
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
	cuts    []int
	order   []string
	limits  githubapp.Limits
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
	var repos, kinds, contexts []string
	var ids, seqs []int64
	left := map[string]int{}
	total := 0
	for _, a := range accounts {
		left[a.name] = a.removed + a.flaky + a.objects + a.late + a.statuses
		total += a.removed + a.flaky + a.objects + a.late + a.statuses
		if a.holdFirst > 0 {
			a.held = make(chan struct{})
		}
	}
	add := func(a *budgetAccount) {
		repo, kind, id := a.name+"/app", "check_run", int64(70000+len(seqs))
		statusName := ""
		switch n := left[a.name]; {
		case n > a.objects+a.flaky+a.late+a.statuses:
			repo = a.name + "/" + removedRepo
		case n > a.objects+a.late+a.statuses:
			repo = a.name + "/" + flakyRepo
		case n <= a.statuses:
			kind, statusName = contracts.GithubStatusKind, "ci/"+strconv.FormatInt(id, 10)
		case n <= a.late+a.statuses:
			repo = a.name + "/" + lateRepo
		}
		left[a.name]--
		repos, kinds, contexts = append(repos, repo), append(kinds, kind), append(contexts, statusName)
		ids, seqs = append(ids, id), append(seqs, int64(len(seqs)+1))
	}
	if setup.order != nil {
		byName := map[string]*budgetAccount{}
		for _, a := range accounts {
			byName[a.name] = a
		}
		for _, name := range setup.order {
			add(byName[name])
		}
		if len(seqs) != total {
			t.Fatalf("the rig's order lays out %d receipts, want the accounts' %d", len(seqs), total)
		}
	}
	for len(seqs) < total {
		for _, a := range accounts {
			if left[a.name] > 0 {
				add(a)
			}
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
		select t.repo, 1, $1, t.kind, t.id, t.context, 0, 'budget-' || t.seq, $2, t.seq, now(), t.seq, $3
		from unnest($4::text[], $5::text[], $6::bigint[], $7::bigint[], $8::text[]) as t(repo, kind, id, seq, context)`,
		readerSHA, copies.Epoch, cievidence.CopiesStream, repos, kinds, ids, seqs, contexts); err != nil {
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
	for _, cut := range setup.cuts {
		if _, err := rig.pool.Exec(ctx, `with last as (update ci_loss_recovery set last_seq = $1 where last_seq = $2 returning *)
			insert into ci_loss_recovery (stream_epoch, first_seq, last_seq, retained_through, earliest_at, observed_at, phase)
			select stream_epoch, $1 + 1, $2, retained_through, earliest_at, observed_at, phase from last`, cut, total); err != nil {
			t.Fatal(err)
		}
	}
	rig.github = &budgetGitHub{t: t, latency: setup.latency, accounts: map[string]*budgetAccount{}, byID: map[int64]*budgetAccount{},
		counts: map[string]*budgetCounts{}, inFlight: map[string]int{}, objects: map[string]int{}, arrivals: map[string][]time.Time{},
		moved: map[string]bool{}, hops: map[string]int{}, dropped: map[string]bool{}, mismatched: map[string]bool{},
		limited: map[string]bool{}, limitAnswered: make(chan struct{}), limitReady: make(chan struct{})}
	for _, a := range accounts {
		rig.github.accounts[a.name], rig.github.byID[a.id], rig.github.counts[a.name] = a, a, &budgetCounts{}
	}
	base := githubtest.Server(t, githubtest.Spec{Handle: rig.github.serve})
	_, key := githubtest.Key(t)
	// The counter reads the clock the holds read, so a test that moves the holds past a refusal's
	// wait (budgetHolds.pass) moves past the reset the refusal named to the counter too.
	counter := githubrate.NewCounter()
	if holds, ok := setup.limits.(*budgetHolds); ok {
		counter = githubrate.NewCounterWithClock(func() time.Time {
			holds.mu.Lock()
			defer holds.mu.Unlock()
			return holds.now()
		})
	}
	options := []githubapp.Option{githubapp.WithRateCounter(counter),
		githubapp.WithRequestDeadline(githubtest.RequestDeadlineAtTheGiveUp(t))}
	if setup.limits != nil {
		options = append(options, githubapp.WithLimits(setup.limits))
	}
	rig.client, err = githubapp.New(&auth.AppConfig{ClientID: "Iv1.cievents", PEM: key}, base, options...)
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
	*rig.github.counts[a.name] = budgetCounts{}
	rig.github.mu.Unlock()
	rig.window(a)
}

// window seeds the counter with the account's window, as an answer to another caller would, and
// mints no token: a cold repository of the account still costs its lookup and its mint.
func (rig *budgetRig) window(a *budgetAccount) {
	rig.t.Helper()
	rig.github.mu.Lock()
	used := a.used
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

func requests(c budgetCounts) int {
	return c.reads + c.queries + c.mints + c.lookups + c.redirects + c.limits
}

// Two installations' reads, against a fake GitHub that answers every read with the installation's
// X-RateLimit-Limit, -Remaining, -Used and -Reset. A pass that has seen no answer of either sends
// each the floor, 100 requests, its installation lookup and the token mint the scan makes before
// its first read among them. A pass whose process has seen each window reads each installation's
// allowance from it: acme, with 8,000 under the 9,000 ceiling and two passes to its reset, sends
// the most, 1,000; widgets, whose window is 2 requests under the ceiling, sends those 2, the floor
// yielding to the ceiling. Each installation's requests are its own allowance whatever the
// other's. The control: the old step sends 100 requests a pass for both installations together.
func TestEachInstallationsRepairReadsFollowItsOwnRateWindow(t *testing.T) {
	t.Parallel()
	reset := time.Now().Add(10 * time.Minute).Truncate(time.Second)
	rigOf := func(t *testing.T, widgetsUsed int) (*budgetRig, *budgetAccount, *budgetAccount) {
		acme := &budgetAccount{name: "acme", id: 101, objects: 1200, used: 1000, reset: reset}
		widgets := &budgetAccount{name: "widgets", id: 202, objects: 300, used: widgetsUsed, reset: reset}
		return newBudgetRig(t, budgetSetup{}, acme, widgets), acme, widgets
	}

	t.Run("no window seen", func(t *testing.T) {
		rig, _, _ := rigOf(t, ceilingUsed-CIRepairReadsPerPass)
		rig.step.ReadPace = time.Millisecond
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		sent := rig.github.taken()
		for _, a := range []string{"acme", "widgets"} {
			if got := requests(sent[a]); got != CIRepairReadsPerPass || sent[a].mints != 1 {
				t.Errorf("%s's pass, with no window seen, sent %d requests (%+v), want the floor %d with one mint", a, got,
					sent[a], CIRepairReadsPerPass)
			}
		}
	})

	t.Run("each window seen", func(t *testing.T) {
		rig, acme, widgets := rigOf(t, ceilingUsed-2)
		rig.seen(acme)
		rig.seen(widgets)
		rig.step.ReadPace = time.Millisecond
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
		sent := rig.github.taken()
		if got := requests(sent["acme"]); got != CIRepairMostReadsPerPass {
			t.Errorf("acme's pass, with 8,000 under the ceiling two passes before its reset, sent %d requests, want the most, %d",
				got, CIRepairMostReadsPerPass)
		}
		if got := requests(sent["widgets"]); got != 2 {
			t.Errorf("widgets' pass, with its window 2 requests under the ceiling, sent %d requests (%+v), want those 2",
				got, sent["widgets"])
		}
		if got, want := rig.owed("acme", 0), acme.objects-sent["acme"].reads; got != want {
			t.Errorf("acme owes %d receipts after its reads, want %d: its objects less the ones GitHub answered", got, want)
		}
		if got, want := rig.owed("widgets", 0), widgets.objects-sent["widgets"].reads; got != want {
			t.Errorf("widgets owes %d receipts after its reads, want %d", got, want)
		}
	})
}

// A pass at its bound reports, for each installation, what waits: one log line and the two gauges,
// the distinct objects still owed and the seconds they take at the pass's allowance, a pass spacing
// for each allowance's worth, where the spacing is at least the 5-minute interval. widgets' window
// is 500 requests under the 9,000 ceiling, and the other callers' pace takes the rest of what it
// gives, so each pass sends the floor of 100 reads (its token already minted) of its 250 objects:
// 150 owed and two spacings after the first pass, 50 and one after the second, and after the third
// nothing owed and no series. Every unread receipt stays owed: the count the line names is the
// database's unclaimed receipts. The control: the old step logs no such line.
func TestAPassAtItsBoundReportsWhatEachInstallationStillOwes(t *testing.T) {
	t.Parallel()
	widgets := &budgetAccount{name: "widgets", id: 202, objects: 250, used: ceilingUsed - 500, reset: time.Now().Add(20 * time.Minute).Truncate(time.Second)}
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
	rig := newBudgetRig(t, budgetSetup{cuts: []int{30}}, acme)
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

// An installation with 10 requests left of its window sends GitHub nothing: 14,990 used is past
// the 9,000 ceiling, so the pass's allowance is 0, and the check before each request finds the
// window past it. acme's window, seen through its warm token, has 14,990 of 15,000 used; the pass
// sends no read, no mint and no lookup, its 5 receipts stay owed, and its owed line names the
// allowance of 0 and a drain counted from the window's reset. The control: the old step, whose
// floor of 100 overrode the window, reads all 5.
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

// Another caller's burst during a pass stops the repair at the 9,000 ceiling with reads still in
// flight: before each request the repair reads its installation's window again, from the newest
// GitHub answer any caller of the process got, and counts its own requests whose answers are not
// yet in that window against what the window leaves. acme's window has nearly all of 15,000 left,
// so the pass may send 1,000 requests; GitHub holds the answers of its first 6 reads until all 6
// have arrived and answers each 300 ms late, and another caller's burst at the first takes the
// window to 8,999 used with the 6, one request under the 9,000 ceiling. The pass sends at most
// that one more, so GitHub's count of the window ends at or under 9,000, and every receipt it did
// not read stays owed. The control: a repair that did not count its requests in flight sends a
// request at each 20 ms turn until the first later answer arrives, and takes the window past 9,000.
func TestAnotherCallersBurstStopsTheRepairAtTheCeiling(t *testing.T) {
	t.Parallel()
	line := ceilingUsed
	acme := &budgetAccount{name: "acme", id: 101, objects: 30, used: 1, reset: time.Now().Add(10 * time.Minute).Truncate(time.Second),
		burstAfter: 1, burstTo: line - CIRepairReadWorkers, holdFirst: CIRepairReadWorkers}
	rig := newBudgetRig(t, budgetSetup{latency: 300 * time.Millisecond}, acme)
	rig.seen(acme)
	rig.step.ReadPace = 20 * time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	got := rig.github.taken()[acme.name]
	rig.github.mu.Lock()
	used := acme.used
	rig.github.mu.Unlock()
	if used > line || got.reads < CIRepairReadWorkers {
		t.Errorf("the pass read %d objects and took acme's window to %d used, want the %d sent before the burst and at most %d used",
			got.reads, used, CIRepairReadWorkers, line)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects-got.reads {
		t.Errorf("acme owes %d receipts after the pass, want %d: every object it did not read", owed, acme.objects-got.reads)
	}
}

// Two requests GitHub charged whose answers report the same used count are one rise between them,
// so only the first of them is settled by it and the second stays counted: with 8,998 of 15,000
// used, two requests go out and both answers report 8,999 used, as GitHub's count of the second
// may reach the answer of the first. The window and the counted request reach the 9,000 ceiling,
// so the third request is refused. The control: a repair that settled each request against the
// count its own check saw settles both and admits the third.
func TestTwoRequestsDoNotSettleOnOneAnswersCount(t *testing.T) {
	t.Parallel()
	line := ceilingUsed
	used := line - 2
	r := &installationReads{installation: 101, deadline: time.Now().Add(time.Minute), unsettled: &unsettledRequests{},
		rateWindow: func(int64, string) (githubrate.Window, bool) {
			return githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: used,
				Remaining: gitHubLimit - used, Reset: time.Now().Add(30 * time.Minute)}, true
		}}
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	none := func() error { return nil }
	var ends []func(bool, githubrate.WindowSample)
	for i := range 2 {
		done, err := r.permit(t.Context(), attempt, none)
		if err != nil {
			t.Fatalf("request %d with 8,998 used was refused: %v", i+1, err)
		}
		ends = append(ends, done)
	}
	used = line - 1
	for _, done := range ends {
		done(true, githubrate.WindowSample{Installation: "101", Resource: githubrate.Core, Used: used, Taken: true})
	}
	if _, err := r.permit(t.Context(), attempt, none); !errors.Is(err, errAtCeiling) {
		t.Errorf("the request after two answers of one count returned %v, want the ceiling's refusal", err)
	}
}

// A window the repair holds requests against owes nothing once GitHub answers for a later window:
// with 8,999 used, one request goes out and its answer is lost, so the repair counts it and the
// next request of the pass is refused. GitHub's next answer is of the window after the reset, 1
// used of 15,000, which the lost request cannot have spent, so the next pass sends again. The
// control: a repair that held the request against a copy of the old window's reset, which the
// counter can move later, counts it against the new window and sends nothing.
func TestAWindowThatResetOwesNothingForTheRequestsBeforeIt(t *testing.T) {
	t.Parallel()
	line := ceilingUsed
	used, reset := line-1, time.Now().Add(30*time.Minute)
	ledger := &unsettledRequests{}
	pass := func() *installationReads {
		return &installationReads{installation: 101, deadline: time.Now().Add(time.Minute), unsettled: ledger,
			rateWindow: func(int64, string) (githubrate.Window, bool) {
				return githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: used,
					Remaining: gitHubLimit - used, Reset: reset}, true
			}}
	}
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	none := func() error { return nil }
	first := pass()
	done, err := first.permit(t.Context(), attempt, none)
	if err != nil {
		t.Fatalf("the first request with 8,999 used was refused: %v", err)
	}
	done(true, githubrate.WindowSample{})
	if _, err := first.permit(t.Context(), attempt, none); !errors.Is(err, errAtCeiling) {
		t.Fatalf("the request after a lost answer returned %v, want the ceiling's refusal", err)
	}
	used, reset = 1, reset.Add(gitHubRateWindow)
	if _, err := pass().permit(t.Context(), attempt, none); err != nil {
		t.Errorf("the request of the pass after the reset returned %v, want it admitted", err)
	}
	if owed := ledger.count(unsettledKey{101, githubrate.Core}); owed != 0 {
		t.Errorf("after the reset the ledger holds %d requests of the window before it, want none: they cannot have spent this one",
			owed)
	}
	stale, key := &unsettledRequests{}, unsettledKey{101, githubrate.Core}
	window := time.Now().Add(30 * time.Minute)
	stale.seen(key, line-1, window)
	stale.add(key)
	if owed := stale.seen(key, line-200, window); owed != 1 {
		t.Errorf("an older answer of the one window left %d requests unsettled, want the 1 it owes: a count below the"+
			" highest read, at the same reset, is no reset", owed)
	}
	pre, other := &unsettledRequests{}, unsettledKey{202, githubrate.Core}
	pre.seen(other, line-3, window)
	if owed := pre.reconcile(other, line-2, window); owed != 0 {
		t.Errorf("the repository check read %d requests owed of a window that owes none", owed)
	}
	if !pre.claim(other, line-2) {
		t.Errorf("the answer reporting %d could not claim its rise after the repository check read the window:"+
			" the check must not take a rise the repair's own answer can claim", line-2)
	}
}

// The ledger forgets the windows of installations the repair no longer uses, and only those. GitHub
// replaces acme's installation 50 times, an hour and a half apart, and each window holds one lost
// request at 12,000 used; after each replacement the ledger holds the window of the installation in
// use alone. One installation read across 50 resets holds one window. A window stays while its
// request is in flight, though another reading shows the window reset meanwhile; while its reset
// is to come; and for a whole window after the repair last sent or read for it, though its reset
// has passed, as a request it counts may be of the window after; and repeated readings of one reset
// keep what it owes. The controls: a ledger that retires nothing holds all 50 replaced windows; one
// that retires a window with a request in flight, before its reset, or within a window of its last
// use, drops what that window owes.
func TestTheLedgerForgetsTheWindowsOfAReplacedInstallation(t *testing.T) {
	t.Parallel()
	start := time.Now()
	ledger := &unsettledRequests{}
	for i := range 50 {
		now := start.Add(time.Duration(i) * 90 * time.Minute)
		ledger.retire(now)
		key := unsettledKey{int64(1000 + i), githubrate.Core}
		ledger.seen(key, 12000, now.Add(30*time.Minute))
		ledger.add(key)
		if n := len(ledger.open); n != 1 {
			t.Fatalf("after replacement %d the ledger holds %d windows, want the one in use", i+1, n)
		}
	}
	same, key := &unsettledRequests{}, unsettledKey{101, githubrate.Core}
	for i := range 50 {
		reset := start.Add(time.Duration(i) * gitHubRateWindow)
		same.seen(key, 12000, reset)
		same.reconcile(key, 11000, reset.Add(gitHubRateWindow))
	}
	if n := len(same.open); n != 1 {
		t.Errorf("one installation read across 50 resets holds %d windows, want 1", n)
	}

	line := ceilingUsed
	flying := &unsettledRequests{}
	reset := start.Add(30 * time.Minute)
	r := &installationReads{installation: 101, deadline: start.Add(time.Minute), unsettled: flying,
		rateWindow: func(int64, string) (githubrate.Window, bool) {
			return githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: line - 10,
				Remaining: gitHubLimit - line + 10, Reset: reset}, true
		}}
	done, err := r.permit(t.Context(), githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}, func() error { return nil })
	if err != nil {
		t.Fatalf("the request with 8,990 used was refused: %v", err)
	}
	flying.seen(key, 1, reset.Add(gitHubRateWindow))
	flying.retire(start.Add(3 * time.Hour))
	if flying.open[key] == nil {
		t.Errorf("the ledger forgot a window whose request is in flight")
	}
	done(true, githubrate.WindowSample{})
	if owed := flying.count(key); owed != 1 {
		t.Errorf("the request whose answer was lost left %d requests unsettled, want 1", owed)
	}
	flying.retire(start.Add(3 * time.Hour))
	if flying.open[key] != nil {
		t.Errorf("the ledger kept a window two hours past its reset and its last use, with no request in flight")
	}

	held := &unsettledRequests{}
	held.seen(key, line-1, reset)
	held.add(key)
	held.retire(start.Add(20 * time.Minute))
	if owed := held.seen(key, line-200, reset); owed != 1 {
		t.Errorf("a repeated reading of the reset to come leaves %d requests unsettled, want the 1 it owes", owed)
	}
	held.retire(start.Add(45 * time.Minute))
	if owed := held.count(key); owed != 1 {
		t.Errorf("a window past its reset, used minutes ago, holds %d requests, want the 1 it may owe the window after", owed)
	}
	held.retire(start.Add(90 * time.Minute))
	if held.open[key] != nil {
		t.Errorf("the ledger kept a window past its reset and unused for a whole window")
	}

	late, other := &unsettledRequests{}, unsettledKey{202, githubrate.Core}
	late.seen(other, line-1, start.Add(3*time.Hour))
	late.add(other)
	late.retire(start.Add(2 * time.Hour))
	if owed := late.seen(other, line-200, start.Add(3*time.Hour)); owed != 1 {
		t.Errorf("a window whose reset is to come, unused for two hours, holds %d requests after a repeated reading, want 1", owed)
	}
}

// A pass forgets, before its reads, a window of an installation the repair no longer uses: the
// ledger holds a window of installation 999, reset two hours ago and unused since, with one lost
// request, and after acme's pass it holds no window of 999. The control: a pass that does not
// retire windows keeps it.
func TestAPassForgetsTheWindowOfAnInstallationItNoLongerUses(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 2, used: 1000, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	gone := unsettledKey{999, githubrate.Core}
	ago := time.Now().Add(-2 * time.Hour)
	rig.step.unsettled.open = map[unsettledKey]*unsettledEntry{gone: {count: 1, taken: 12000, reset: ago, touched: ago}}
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name].reads; got != acme.objects {
		t.Errorf("the pass read %d of acme's %d objects, want all", got, acme.objects)
	}
	if rig.step.unsettled.open[gone] != nil {
		t.Errorf("after the pass the ledger holds the window of installation 999, reset two hours ago and unused since")
	}
}

// A repository whose installation the pass learns is at the ceiling costs its lookup and no token:
// another caller's answer put the installation's window at the 9,000 ceiling, the lookup names
// that installation, the pass takes its allowance, and the ceiling leaves it none, so the pass
// mints no token, reads nothing and every receipt stays owed. The control: a repair that minted
// the token before it took the allowance sends the mint.
func TestAColdTokenIsNotMintedAtTheCeiling(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 4, used: ceilingUsed,
		reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.window(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.lookups != 1 || got.mints != 0 || got.reads != 0 {
		t.Errorf("the pass sent %d lookups, %d mints and %d reads, want the lookup alone", got.lookups, got.mints, got.reads)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects {
		t.Errorf("acme owes %d receipts after the pass, want all %d", owed, acme.objects)
	}
}

// A repository whose installation is not the pass's stops the account for the pass: the pass takes
// its allowance from the installation of the first repository its receipts name, so a receipt of a
// repository the App was reinstalled on, under another installation with a budget of its own, waits
// for the next pass, which names that installation first. acme's first 6 receipts are of a
// repository of installation 101, and its last 4 of one GitHub names installation 999; the pass
// reads the 6 and leaves the 4 owed. The control: a repair that read on past the second
// installation reads all 10 under the first installation's allowance.
func TestARepositoryOfAnotherInstallationStopsTheAccountForThePass(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 6, late: 4, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.altRepo, rig.github.altID = acme.name+"/"+lateRepo, 999
	// Installation 999 mints and reads as the account does, so nothing but the pass's own check
	// keeps the repair from reading the repository under the installation it did not name.
	rig.github.byID[999] = acme
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.reads != acme.objects {
		t.Errorf("the pass read %d objects, want the %d of the installation it named", got.reads, acme.objects)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.late {
		t.Errorf("acme owes %d receipts after the pass, want the %d of the other installation", owed, acme.late)
	}
}

// A pass names the installation of the earliest receipt it reads, not of the repository whose name
// sorts first: acme's first 4 receipts are of a repository GitHub names installation 999, and its
// last 6 of one of installation 101, whose name sorts first and whose installation the process
// already holds. The pass reads the 4 under 999 and leaves the 6, and the next pass, naming 101
// from its earliest receipt, reads those. The control: a pass that named the installation of the
// repository sorting first meets a mismatch at its earliest receipt, reads nothing, and leaves
// every later pass to meet it again.
func TestAPassNamesTheInstallationOfItsEarliestReceipt(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 6, late: 4, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts
		set repo = case when raw_seq <= $1 then $2 else $3 end where split_part(repo, '/', 1) = $4`,
		acme.late, acme.name+"/"+lateRepo, acme.name+"/app", acme.name); err != nil {
		t.Fatal(err)
	}
	rig.github.mu.Lock()
	rig.github.altRepo, rig.github.altID = acme.name+"/"+lateRepo, 999
	rig.github.byID[999] = acme
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.reads != acme.late {
		t.Fatalf("the pass read %d objects, want the %d its earliest receipt's installation holds", got.reads, acme.late)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects {
		t.Fatalf("acme owes %d receipts after the first pass, want the %d of the other installation", owed, acme.objects)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.reads != acme.late+acme.objects {
		t.Errorf("after the second pass %d objects were read, want all %d", got.reads, acme.late+acme.objects)
	}
	if owed := rig.owed(acme.name, 0); owed != 0 {
		t.Errorf("acme owes %d receipts after the second pass, want none", owed)
	}
}

// The check before a request reads the count of the installation's requests in flight before it
// reads the window, so a request that ends between the two reads is counted at least once, in the
// window or in flight. The window has 8,999 of 15,000 used, one under the 9,000 ceiling, with one
// request in flight; while the next request's check reads the window, the request in flight is
// answered and ends. The check refuses the next request, as 8,999 and the 1 in flight reach the
// ceiling. A request that went out stays counted until its window resets unless the
// process took from its answer a used count of the same installation and window above the one the
// check saw, since GitHub may have counted it with no answer to say so: with 8,998 used, such a
// request and one in flight leave room for no third, whether its answer had no rate headers, a
// stale used count or another installation's. And each request is checked against the window of
// the installation whose token signs it. The controls: a check that read the window before the
// count admits the request after the one that ended between the reads; one that stopped counting
// an unsettled request, or settled it on a stale count or another installation's sample, admits
// the third; and one that checked the pass's first installation's window admits the request of
// the other.
func TestTheCheckCountsARequestThatEndsBetweenItsReads(t *testing.T) {
	t.Parallel()
	line := ceilingUsed
	reset := time.Now().Add(30 * time.Minute)
	none := func() error { return nil }
	core := func(id int64) githubapp.RequestAttempt {
		return githubapp.RequestAttempt{Installation: id, Resource: githubrate.Core}
	}
	reads := func(used map[int64]int, between func()) *installationReads {
		r := &installationReads{installation: 101, deadline: time.Now().Add(time.Minute), unsettled: &unsettledRequests{}}
		r.rateWindow = func(id int64, _ string) (githubrate.Window, bool) {
			w := githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: used[id], Remaining: gitHubLimit - used[id], Reset: reset}
			between()
			return w, true
		}
		return r
	}
	t.Run("a request answered between the reads", func(t *testing.T) {
		used := map[int64]int{101: line - 1}
		var ending func(bool, githubrate.WindowSample)
		r := reads(used, func() {
			if end := ending; end != nil {
				ending = nil
				used[101]++
				end(true, githubrate.WindowSample{Installation: "101", Resource: githubrate.Core, Used: used[101], Taken: true})
			}
		})
		done, err := r.permit(t.Context(), core(101), none)
		if err != nil {
			t.Fatalf("the first request with 8,999 used was refused: %v", err)
		}
		ending = done
		if _, err := r.permit(t.Context(), core(101), none); !errors.Is(err, errAtCeiling) {
			t.Errorf("the request after one answered between the reads returned %v, want the ceiling's refusal", err)
		}
	})
	for _, row := range []struct {
		name   string
		sample githubrate.WindowSample
	}{
		{"no rate headers", githubrate.WindowSample{}},
		{"a stale used count", githubrate.WindowSample{Installation: "101", Resource: githubrate.Core, Used: line - 2, Taken: true}},
		{"another installation's count", githubrate.WindowSample{Installation: "202", Resource: githubrate.Core, Used: line + 5, Taken: true}},
	} {
		t.Run("a request answered with "+row.name, func(t *testing.T) {
			r := reads(map[int64]int{101: line - 2}, func() {})
			first, err := r.permit(t.Context(), core(101), none)
			if err != nil {
				t.Fatalf("the first request with 8,998 used was refused: %v", err)
			}
			first(true, row.sample)
			if _, err := r.permit(t.Context(), core(101), none); err != nil {
				t.Fatalf("the second request with 8,998 used and one unsettled was refused: %v", err)
			}
			if _, err := r.permit(t.Context(), core(101), none); !errors.Is(err, errAtCeiling) {
				t.Errorf("the third request returned %v, want the ceiling's refusal", err)
			}
		})
	}
	t.Run("a request of another installation", func(t *testing.T) {
		r := reads(map[int64]int{101: 1, 202: line}, func() {})
		if _, err := r.permit(t.Context(), core(202), none); !errors.Is(err, errAtCeiling) {
			t.Errorf("a request signed by installation 202, at its ceiling, returned %v, want the ceiling's refusal", err)
		}
	})
}

// A request that ended leaves the count of those in flight only after the ledger holds its charge,
// so a check that runs between the two counts it once. The window has 8,999 of 15,000 used, one
// under the 9,000 ceiling, and one request is in flight; while its answer is settled, the next
// request's check runs, and the check refuses it. The control: a repair that dropped the request
// from the count in flight before the ledger took its charge admits a request neither count holds.
func TestARequestStaysCountedWhileItsAnswerIsSettled(t *testing.T) {
	t.Parallel()
	line := ceilingUsed
	reset := time.Now().Add(30 * time.Minute)
	none := func() error { return nil }
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	settling, release := make(chan struct{}), make(chan struct{})
	var settlingNow atomic.Bool
	r := &installationReads{installation: 101, deadline: time.Now().Add(time.Minute), unsettled: &unsettledRequests{}}
	r.rateWindow = func(int64, string) (githubrate.Window, bool) {
		if settlingNow.CompareAndSwap(true, false) {
			close(settling)
			<-release
		}
		return githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: line - 1,
			Remaining: gitHubLimit - line + 1, Reset: reset}, true
	}
	done, err := r.permit(t.Context(), attempt, none)
	if err != nil {
		t.Fatalf("the first request with 8,999 used was refused: %v", err)
	}
	settlingNow.Store(true)
	ended := make(chan struct{})
	go func() {
		defer close(ended)
		done(true, githubrate.WindowSample{Installation: "101", Resource: githubrate.Core, Used: line - 1, Taken: true})
	}()
	<-settling
	_, err = r.permit(t.Context(), attempt, none)
	close(release)
	<-ended
	if !errors.Is(err, errAtCeiling) {
		t.Errorf("the request whose check ran while the one before it settled returned %v, want the ceiling's refusal", err)
	}
	if got := r.unsettled.inFlight(unsettledKey{101, githubrate.Core}); got != 0 {
		t.Errorf("after the answer settled, %d requests are in flight, want none", got)
	}
	if got := r.unsettled.count(unsettledKey{101, githubrate.Core}); got != 1 {
		t.Errorf("after an answer that covered no rise, the ledger holds %d requests, want 1", got)
	}
}

// A read whose answer is lost at the ceiling stays counted in the next pass, with no other caller:
// acme's window has 8,999 of 15,000 used, so each pass may send 1 request. GitHub counts the first
// pass's read and cuts its answer off, so the process never sees the window's count move. The next
// pass, reading the same window, counts that read too and sends nothing, so GitHub's count ends at
// the 9,000 ceiling. The control: a repair that forgot an unsettled request when its pass ended
// sends a second read and takes the window to 9,001.
func TestALostAnswerAtTheCeilingStaysCountedInTheNextPass(t *testing.T) {
	t.Parallel()
	line := ceilingUsed
	acme := &budgetAccount{name: "acme", id: 101, objects: 3, used: line - 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.dropped["70000"] = true
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	for range 2 {
		rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	}
	got := rig.github.taken()[acme.name]
	rig.github.mu.Lock()
	used := acme.used
	rig.github.mu.Unlock()
	if got.drops != 1 || used > line {
		t.Errorf("after two passes GitHub lost %d answers, read %d objects and counted %d used, want the 1 lost and at most %d used",
			got.drops, got.reads, used, line)
	}
}

// Ranges whose cursors a pass cannot move do not take its turns from a range it can: a pass scans
// at most 8 ranges that move. acme's receipts fill the 8 oldest ranges, 2 to a range, and widgets'
// 2 receipts are in a ninth, newer range. In each case one pass reads both of widgets' objects and
// none of acme's, and acme's receipts stay owed with their ranges' turns kept: where acme's window
// has 10 of 15,000 left, so it has no allowance; where each range also holds a receipt of bravo,
// whose repository the App is not on, so the range is scanned and still does not move; and where
// acme's receipts are status reads and its GraphQL window is past its 7,500 ceiling, so the first
// stops acme's reads for the pass. The controls: a pass that counted every range it scanned
// against the 8, or that took only the 8 oldest ranges, never reaches widgets' range.
func TestBlockedRangesLeaveTheirTurnsToARangeThatCanMove(t *testing.T) {
	t.Parallel()
	cuts := []int{2, 4, 6, 8, 10, 12, 14, 16}
	repeat := func(names ...string) []string {
		var order []string
		for range 8 {
			order = append(order, names...)
		}
		return order
	}
	for _, row := range []struct {
		name    string
		acme    budgetAccount
		bravo   bool
		order   []string
		prepare func(*budgetRig, *budgetAccount)
	}{
		{name: "no allowance", acme: budgetAccount{objects: 16, used: gitHubLimit - 10}, order: repeat("acme", "acme")},
		{name: "a cursor held by no allowance", acme: budgetAccount{objects: 8, used: gitHubLimit - 10}, bravo: true, order: repeat("acme", "bravo")},
		{name: "stopped at the GraphQL window", acme: budgetAccount{statuses: 16, used: 1, graphQLUsed: 9000}, order: repeat("acme", "acme"),
			prepare: func(rig *budgetRig, acme *budgetAccount) {
				if _, err := rig.client.RateBucket(acme.id, githubrate.GraphQL,
					githubrate.Bucket{Used: acme.graphQLUsed, Limit: gitHubGraphQLLimit, Reset: acme.reset}); err != nil {
					t.Fatalf("seed acme's GraphQL window: %v", err)
				}
			}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			reset := time.Now().Add(30 * time.Minute).Truncate(time.Second)
			acme := row.acme
			acme.name, acme.id, acme.reset = "acme", 101, reset
			widgets := &budgetAccount{name: "widgets", id: 202, objects: 2, used: 1, reset: reset}
			accounts := []*budgetAccount{&acme, widgets}
			if row.bravo {
				accounts = append(accounts, &budgetAccount{name: "bravo", id: 303, removed: 8, used: 1, reset: reset})
			}
			rig := newBudgetRig(t, budgetSetup{cuts: cuts, order: append(row.order, "widgets", "widgets")}, accounts...)
			rig.seen(&acme)
			rig.seen(widgets)
			if row.prepare != nil {
				row.prepare(rig, &acme)
			}
			rig.step.ReadPace = time.Millisecond
			rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
			taken := rig.github.taken()
			if taken[widgets.name].reads != widgets.objects || taken[acme.name].reads+taken[acme.name].queries != 0 {
				t.Errorf("the pass read %d of widgets' %d objects and %d of acme's, want all of widgets' and none of acme's",
					taken[widgets.name].reads, widgets.objects, taken[acme.name].reads+taken[acme.name].queries)
			}
			if owed, want := rig.owed(acme.name, 0), acme.objects+acme.statuses; owed != want {
				t.Errorf("acme owes %d receipts after the pass, want all %d", owed, want)
			}
		})
	}
}

// budgetHolds is a store of recorded rate-limit holds for the rig's client: a scope is held for
// the wait it was last recorded with, on the store's own clock, which runs ahead of the wall clock
// by what the test moved it (pass). A nonzero tick makes every read of the holds answer on the next
// tick of the wall clock, as a slow store would.
type budgetHolds struct {
	tick  time.Duration
	mu    sync.Mutex
	until map[string]time.Time
	ahead time.Duration
}

// now is the store's clock; the caller holds h.mu.
func (h *budgetHolds) now() time.Time { return time.Now().Add(h.ahead) }

func (h *budgetHolds) Wait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	if h.tick > 0 {
		timer := time.NewTimer(time.Until(time.Now().Truncate(h.tick).Add(h.tick)))
		select {
		case <-timer.C:
		case <-ctx.Done():
			timer.Stop()
			return 0, time.Time{}, ctx.Err()
		}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	return max(h.until[scope].Sub(h.now()), 0), time.Time{}, nil
}

func (h *budgetHolds) SharedWait(ctx context.Context, scope string) (time.Duration, time.Time, error) {
	return h.Wait(ctx, scope)
}

func (h *budgetHolds) Record(_ context.Context, scope string, wait time.Duration, _ ratelimit.Cause) (ratelimit.Limit, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.until == nil {
		h.until = map[string]time.Time{}
	}
	h.until[scope] = h.now().Add(wait)
	return ratelimit.Limit{Scope: scope, Wait: wait}, nil
}

// left is how long the latest recorded hold still runs on the store's clock.
func (h *budgetHolds) left() time.Duration {
	last := h.latest()
	h.mu.Lock()
	defer h.mu.Unlock()
	return last.Sub(h.now())
}

// pass moves the store's clock past every recorded hold.
func (h *budgetHolds) pass() {
	left := h.left()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.ahead += max(left, 0) + time.Millisecond
}

func (h *budgetHolds) RecordRESTPrimary(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return h.Record(ctx, scope, wait, cause)
}

func (h *budgetHolds) Strike(ctx context.Context, scope string, wait time.Duration, cause ratelimit.Cause) (ratelimit.Limit, error) {
	return h.Record(ctx, scope, wait, cause)
}

func (h *budgetHolds) recorded() int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.until)
}

func (h *budgetHolds) latest() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	var last time.Time
	for _, until := range h.until {
		if until.After(last) {
			last = until
		}
	}
	return last
}

// A slow check of the recorded holds keeps the pace between an installation's requests: the repair
// checks the holds inside the request's turn and paces the next turn from when the check returned,
// so after its first 6 no two of acme's reads reach GitHub less than half a pace apart, however
// long each check takes. The holds store answers each check on a 200 ms tick of the clock, 2 paces
// of 100 ms. The control: a repair that checked the holds once the turn was given lets two turns
// 100 ms apart finish their checks on the same tick and reach GitHub together.
func TestASlowHoldCheckKeepsThePaceBetweenRequests(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 20, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{limits: &budgetHolds{tick: 200 * time.Millisecond}}, acme)
	rig.seen(acme)
	rig.step.ReadPace = 100 * time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	arrived := rig.github.arrived(acme.name)
	if len(arrived) != acme.objects {
		t.Fatalf("the pass read %d of acme's %d objects, want all", len(arrived), acme.objects)
	}
	for i := CIRepairReadWorkers + 1; i < len(arrived); i++ {
		if gap := arrived[i].Sub(arrived[i-1]); gap < rig.step.ReadPace/2 {
			t.Errorf("reads %d and %d reached GitHub %s apart, want at least half the %s pace", i, i+1, gap, rig.step.ReadPace)
		}
	}
}

// A status read is a GraphQL query, so it draws on the installation's GraphQL window, and the check
// before each request reads the window of the budget that request draws on. acme's REST core window
// has nearly all of 15,000 left, but its GraphQL window has 8,000 of 12,500 used, past the 7,500
// ceiling, 60% of 12,500, so the pass sends none of its 5 status queries and their receipts stay
// owed. The control: a check that read the REST core window for every request sends the queries.
func TestAStatusReadStopsAtTheGraphQLWindowsCeiling(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, statuses: 5, used: 1, graphQLUsed: 8000, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	if _, err := rig.client.RateBucket(acme.id, githubrate.GraphQL,
		githubrate.Bucket{Used: acme.graphQLUsed, Limit: gitHubGraphQLLimit, Reset: acme.reset}); err != nil {
		t.Fatalf("seed acme's GraphQL window: %v", err)
	}
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.queries != 0 {
		t.Errorf("with the GraphQL window past its ceiling the pass sent %d status queries, want none", got.queries)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.statuses {
		t.Errorf("acme owes %d receipts after the pass, want all %d", owed, acme.statuses)
	}
}

// A status query GitHub answers with its data and no GraphQL points left is read: the pass reads
// acme's GraphQL count at 1 before the query, other callers spend the rest while the query is on
// its way, and GitHub answers it 200 with the status and X-RateLimit-Remaining 0, which the client
// records as a wait for the next query. The repair publishes the answer, so the receipt's read ends
// with no error and its object is read once. The control: a reader that took that answer for
// GitHub's refusal of the query fails the read and leaves its receipt unread.
func TestAStatusQueryThatSpendsTheLastPointIsRead(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, statuses: 1, used: 1, graphQLUsed: 1, graphQLBurstTo: gitHubGraphQLLimit,
		reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	holds := &budgetHolds{}
	rig := newBudgetRig(t, budgetSetup{limits: holds}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.queries != 1 {
		t.Fatalf("the pass sent %d status queries, want 1", got.queries)
	}
	if unread := rig.logs.Lines("receipt remains unread"); unread != "" {
		t.Errorf("the read of the answered status failed: %s", unread)
	}
	if owed := rig.owed(acme.name, 0); owed != 0 {
		t.Errorf("acme owes %d receipts after the pass, want none", owed)
	}
	if holds.recorded() == 0 {
		t.Error("the client recorded no wait for the next query")
	}
}

// A lookup GitHub refuses with a rate limit stops the installation's reads for the pass and holds
// the range's cursor at the receipt that needed it, so the receipts behind it wait their turn:
// acme's first 5 receipts are of a repository whose installation Dispatch does not know, and GitHub
// refuses its lookup with a secondary limit. The pass reads nothing and every receipt stays owed.
// With the limit passed, the next pass looks the repository up and reads each of the 35 objects
// once. The control: a repair that marked the repository unreadable reads the 30 objects behind it
// in the first pass and leaves the 5 behind the cursor.
func TestARateLimitedLookupHoldsTheCursorAtItsReceipt(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 30, flaky: 5, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.limitedLookup = acme.name + "/" + flakyRepo
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := rig.github.taken()[acme.name]; got.reads != 0 || got.lookups != 1 {
		t.Fatalf("after the limited lookup the pass sent %d lookups and %d reads, want the lookup alone", got.lookups, got.reads)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.flaky+acme.objects {
		t.Fatalf("after the limited lookup acme owes %d receipts, want all %d", owed, acme.flaky+acme.objects)
	}
	rig.github.mu.Lock()
	rig.github.limitedLookup = ""
	rig.github.mu.Unlock()
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	reads := rig.github.reads()
	if owed := rig.owed(acme.name, 0); len(reads) != acme.flaky+acme.objects || owed != 0 {
		t.Errorf("after the second pass %d objects were read and %d receipts are owed, want all %d read", len(reads), owed, acme.flaky+acme.objects)
	}
	for id, n := range reads {
		if n != 1 {
			t.Errorf("object %s was read %d times, want once", id, n)
		}
	}
}

// A read GitHub refuses with its secondary limit stops its installation's reads for the pass and
// releases its claim, so its receipt stays owed and visible: GitHub asks a client that meets the
// limit to send nothing until it passes. acme's first read is refused, and GitHub holds every other
// read of the pass until it has answered that one, so the 5 reads sent with the refused one finish
// and no later read is admitted. Every unread receipt, the refused one's included, stays owed, and
// the next pass reads each of the 12 objects once. The controls: a repair that kept the refused
// read's claim would leave that receipt claimed and unread, and one that went on after the refusal
// would read the 6 objects whose reads it had not started.
func TestASecondaryLimitStopsTheInstallationAndLeavesTheReceiptOwed(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 12, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.limited["70000"] = true
	rig.github.holdForLimit = true
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	first := rig.github.reads()
	if got := rig.github.taken()[acme.name]; got.limits != 1 || len(first) != CIRepairReadWorkers-1 || first["70000"] != 0 {
		t.Fatalf("the first pass met %d limits and read %v, want one limit and only the %d reads sent with it",
			got.limits, first, CIRepairReadWorkers-1)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects-len(first) {
		t.Fatalf("after the limit acme owes %d receipts, want %d: every object not read, the refused one's included", owed,
			acme.objects-len(first))
	}
	rig.github.mu.Lock()
	rig.github.holdForLimit = false
	rig.github.mu.Unlock()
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
	rig.github.redirectDelay = time.Second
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
	rig.github.redirectDelay = time.Second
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
	rig.github.redirectDelay = 300 * time.Millisecond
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
// commits once the release waits on that lock; the follow-up is refused, as the pass may send 1
// request. The release waits for that commit and clears both receipts, so the next pass reads the
// object once. The control: a receipt that inherited the claim without the lock would commit holding
// it after the release cleared only the first receipt, and the object would never be read.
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
			// The commit waits for the release to wait on the object's lock, or 5 s, past which a
			// release that took no lock has ended without the late receipt.
			lockWaitIn(context.WithoutCancel(t.Context()), rig.pool, 5*time.Second)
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

// A read GitHub may have served keeps its claim when its answer is lost, so a later pass inside the
// claim's lease does not read the object again. GitHub starts answering acme's one object and drops
// the connection before the body ends; the pass's read fails after its request went out. The
// receipt stays claimed, and the next pass sends no request for it. The control: a pass that
// released the claim of every read that failed would leave the receipt owed and read it again.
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

// A claim whose read did not end is released once CIRepairClaimLease has passed, so its receipt is
// owed again and its object read: a process that stops after its claim commits, before the request
// goes out or before the answer is published, leaves its claim as a read whose answer is lost
// leaves it. GitHub cuts off the answer to acme's read of its one object, so the read keeps its
// claim. A pass with the claim 29 minutes old leaves it; a pass with the claim 31 minutes old
// releases it and reads the object again, publishes the answer and ends the claim's lease, so the
// claim stays and no later pass reads the object. The control: a repair that kept every claim it
// did not release reads the object once.
func TestALapsedClaimIsReleasedAndItsObjectReadAgain(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.github.mu.Lock()
	rig.github.dropped["70000"] = true
	rig.github.mu.Unlock()
	rig.step.ReadPace = time.Millisecond
	age := func(by time.Duration) {
		t.Helper()
		if _, err := rig.pool.Exec(t.Context(), `update ci_receipt_debts
			set claimed_at = claimed_at - $1::bigint * interval '1 microsecond' where claimed_at is not null`,
			by.Microseconds()); err != nil {
			t.Fatalf("age the claim: %v", err)
		}
	}
	sent := func() int {
		got := rig.github.taken()[acme.name]
		return got.reads + got.drops
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	first := sent()
	if first == 0 || rig.owed(acme.name, 0) != 0 {
		t.Fatalf("the first pass sent %d reads and left %d receipts owed, want the read whose answer GitHub cut off and its claim kept",
			first, rig.owed(acme.name, 0))
	}
	rig.github.mu.Lock()
	delete(rig.github.dropped, "70000")
	rig.github.mu.Unlock()
	age(29 * time.Minute)
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := sent(); got != first || rig.owed(acme.name, 0) != 0 {
		t.Fatalf("with the claim 29 minutes old the pass sent %d more reads and left %d receipts owed, want none: the lease holds",
			got-first, rig.owed(acme.name, 0))
	}
	age(2 * time.Minute)
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := sent(); got != first+1 || rig.github.reads()["70000"] != 1 || rig.owed(acme.name, 0) != 0 {
		t.Fatalf("with the claim 31 minutes old the pass sent %d more reads, read the object %d times and left %d receipts"+
			" owed, want the one read that answers and none owed", got-first, rig.github.reads()["70000"], rig.owed(acme.name, 0))
	}
	var leased int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from ci_receipt_debts where claimed_at < 'infinity'`).Scan(&leased); err != nil {
		t.Fatal(err)
	}
	if leased != 0 {
		t.Errorf("after the published read %d receipts hold a claim on a lease, want none: the read ended", leased)
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	if got := sent(); got != first+1 {
		t.Errorf("the pass after the published read sent %d more reads, want none", got-first-1)
	}
}

// A process that stops after the broker stored a read's answer costs no second read of the object,
// however long the answer waits to be applied: the fourth crash run of proof 2 in the CI lane's
// runbook (docs/site/src/content/docs/dispatch/ci-lane.md) asks one GitHub read in all. acme's one
// object is read, its answer stored, and the process stops there. The answer is not applied before
// a pass runs with the claim 31 minutes old; then the CI intake applies it, and a last pass runs.
// Neither pass sends GitHub anything, the answer settles the receipt, and the object was read once.
// The control: a step that clears the claim's time only after the publish releases the claim once
// the lease lapses and reads the object again.
func TestAStoredAnswerWhoseProcessStoppedIsNotReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	stopped := 0
	rig.step.stopAfterStore = func() bool {
		stopped++
		return stopped == 1
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	first := requests(rig.github.taken()[acme.name])
	if reads := rig.github.reads()["70000"]; reads != 1 || stopped != 1 || rig.owed(acme.name, 0) != 0 {
		t.Fatalf("the first pass read the object %d times, stopped %d reads after the store and left %d receipts owed;"+
			" want one read, stopped after its answer was stored, and none owed", reads, stopped, rig.owed(acme.name, 0))
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts
		set claimed_at = claimed_at - $1::bigint * interval '1 microsecond' where claimed_at is not null`,
		(CIRepairClaimLease + time.Minute).Microseconds()); err != nil {
		t.Fatalf("age the claim: %v", err)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 {
		t.Fatalf("with the stored answer not yet applied and the claim 31 minutes old the pass sent %d more requests"+
			" and the object was read %d times in all, want none more and one read", got-first, reads)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the stored answer, applied, settled %d receipts, want acme's one", settled)
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 {
		t.Errorf("after the stored answer was applied the pass sent %d more requests and the object was read %d times"+
			" in all, want none more and one read", got-first, reads)
	}
}

// A read whose process stopped after GitHub answered and before the broker stored the answer costs
// no second GitHub read. acme's one object is read and the process stops before the publish, so the
// broker holds no answer. The claim then ages past its lease (CIRepairClaimLease) and the next pass
// runs: it sends GitHub nothing, the broker then holds the answer, and the CI intake applies it,
// which settles the receipt. The control: a read that keeps its answer only by publishing it leaves
// its claim on the lease, so the next pass releases the claim and reads the object a second time.
func TestAnAnswerWhoseProcessStoppedBeforeItsPublishIsNotReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	stopped := 0
	rig.step.stopBeforePublish = func() bool {
		stopped++
		return stopped == 1
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	first := requests(rig.github.taken()[acme.name])
	if reads := rig.github.reads()["70000"]; reads != 1 || stopped != 1 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("the first pass read the object %d times, stopped %d reads before the publish and left %d answers in the"+
			" broker; want one read stopped before its publish and none in the broker", reads, stopped, rig.storedAnswers(acme.name))
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 ||
		rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("with the claim 31 minutes old the next pass sent %d more requests, the object was read %d times in all"+
			" and the broker holds %d answers; want none sent, one read and the answer in the broker",
			got-first, reads, rig.storedAnswers(acme.name))
	}
	var rows int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_repair_outbox where state = 'pending'`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 0 {
		t.Errorf("after the publish %d answers stay in ci_repair_outbox to publish, want none", rows)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the published answer, applied, settled %d receipts, want acme's one", settled)
	}
}

// A stored answer keeps its claim while the broker refuses its publish. acme's one object is read
// and the process stops before the publish. The claim then ages past its lease (CIRepairClaimLease),
// and the next pass's publish of the stored answer is refused: that pass sends GitHub nothing and the
// answer stays stored. Once the broker takes it and the answer's retry wait has passed, the next pass
// publishes it and the CI intake applies it, which settles the receipt. The control: a store that
// leaves the claim on its lease lets the refused pass release the claim, since the broker holds no
// answer, and read the object again.
func TestAStoredAnswerKeepsItsClaimWhileTheBrokerRefusesItsPublish(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	stopped := 0
	rig.step.stopBeforePublish = func() bool {
		stopped++
		return stopped == 1
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	first := requests(rig.github.taken()[acme.name])
	if reads := rig.github.reads()["70000"]; reads != 1 || stopped != 1 {
		t.Fatalf("the first pass read the object %d times and stopped %d reads before the publish, want one of each",
			reads, stopped)
	}
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	refused := 0
	rig.step.publishRefused = func(string) error {
		refused++
		return errors.New("the broker refuses the publish")
	}
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 ||
		refused == 0 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("with the claim 31 minutes old and %d publishes refused, the next pass sent %d more requests, the object"+
			" was read %d times in all and the broker holds %d answers; want a refused publish, none sent, one read and"+
			" none in the broker", refused, got-first, reads, rig.storedAnswers(acme.name))
	}
	rig.step.publishRefused = nil
	rig.exec(`update ci_repair_outbox set retry_at = now()`)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if got, reads := requests(rig.github.taken()[acme.name]), rig.github.reads()["70000"]; got != first || reads != 1 ||
		rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("once the broker takes the publish the next pass sent %d more requests, the object was read %d times in"+
			" all and the broker holds %d answers; want none sent, one read and the answer in the broker",
			got-first, reads, rig.storedAnswers(acme.name))
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the published answer, applied, settled %d receipts, want acme's one", settled)
	}
}

// A stored answer settles its receipt after the claim it answered was released, as when a release
// did not see the answer: the answer's boundary covers the receipt's copy whatever the claim says
// now. acme's one object is read, its answer stored, and the process stops there; the claim is then
// released as a pass that missed the answer would. The CI intake applies the stored answer, and it
// settles the receipt. The control: an intake that settles a dedicated receipt only while the claim
// it answered stands settles nothing.
func TestAStoredAnswerSettlesItsReceiptAfterItsClaimWasReleased(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.stopAfterStore = func() bool { return true }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers(acme.name) != 1 {
		t.Fatalf("the first pass read the object %d times and stored %d answers, want one of each",
			reads, rig.storedAnswers(acme.name))
	}
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_through = 0, claimed_at = null`); err != nil {
		t.Fatalf("release the claim: %v", err)
	}
	if settled := rig.applyStoredAnswer(acme.name); settled != 1 {
		t.Errorf("the stored answer, applied after its claim was released, settled %d receipts, want acme's one", settled)
	}
}

// A claim an older release took carries no time, and the first pass of this release gives it one,
// so it lapses 30 minutes later and its object is read once more, as a claim this release took
// would. GitHub cuts off the answer to acme's read, so the read keeps its claim; the claim's time is
// then cleared, as an older release writes it. A pass leaves it; a pass 29 minutes later leaves it;
// a pass 31 minutes after the first reads the object once more. The control: a repair that releases
// only claims with a time never reads the object again.
func TestAClaimAnOlderReleaseTookLapsesAndItsObjectIsReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.github.mu.Lock()
	rig.github.dropped["70000"] = true
	rig.github.mu.Unlock()
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if _, err := rig.pool.Exec(ctx, `update ci_receipt_debts set claimed_at = null where claimed_through > 0`); err != nil {
		t.Fatalf("clear the claim's time: %v", err)
	}
	rig.github.mu.Lock()
	delete(rig.github.dropped, "70000")
	rig.github.mu.Unlock()
	reads := func() int { return rig.github.reads()["70000"] }
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads() != 0 || rig.owed(acme.name, 0) != 0 {
		t.Fatalf("the pass that found the claim with no time answered the object %d times and left %d receipts owed,"+
			" want none: the claim's lease starts there", reads(), rig.owed(acme.name, 0))
	}
	rig.ageClaims(29 * time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads() != 0 {
		t.Fatalf("with the claim's lease 29 minutes old the pass read the object %d times, want none", reads())
	}
	rig.ageClaims(2 * time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads() != 1 || rig.owed(acme.name, 0) != 0 {
		t.Errorf("with the claim's lease 31 minutes old the pass answered the object %d times and left %d receipts"+
			" owed, want one read and none owed", reads(), rig.owed(acme.name, 0))
	}
}

// A read GitHub answers with 200 and another object's body keeps its claim's lease, so the claim
// lapses and the object is read again: no answer of the object was stored. acme's object is
// answered with another object's body; a pass 31 minutes later reads it again, GitHub answers it,
// and the answer is stored. The control: a read that ends its lease on the mismatch never reads the
// object again.
func TestAMismatchingAnswerKeepsItsLeaseAndTheObjectIsReadAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.github.mu.Lock()
	rig.github.mismatched["70000"] = true
	rig.github.mu.Unlock()
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 1 || rig.storedAnswers(acme.name) != 0 {
		t.Fatalf("the first pass read the object %d times and stored %d answers, want one read and none stored",
			reads, rig.storedAnswers(acme.name))
	}
	rig.github.mu.Lock()
	delete(rig.github.mismatched, "70000")
	rig.github.mu.Unlock()
	rig.ageClaims(CIRepairClaimLease + time.Minute)
	rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	if reads := rig.github.reads()["70000"]; reads != 2 || rig.storedAnswers(acme.name) != 1 {
		t.Errorf("31 minutes after the mismatching answer the pass had read the object %d times in all and stored %d"+
			" answers, want the second read and its answer", reads, rig.storedAnswers(acme.name))
	}
}

// A claim's time is when its write ran, not when its transaction began: a claim that waited on the
// object's lock starts its lease when it took the lock. Another transaction holds acme's object's
// lock while the pass's claim waits on it; the database's clock is read while the claim waits, and
// the lock is then let go. GitHub cuts off the read's answer, so the claim keeps its time. The
// claim's time is at or after that reading. The control: a claim that takes its transaction's start
// time is before it.
func TestAClaimsTimeIsWhenItsWriteRan(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	acme := &budgetAccount{name: "acme", id: 101, objects: 1, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.github.mu.Lock()
	rig.github.dropped["70000"] = true
	rig.github.mu.Unlock()
	var o lanerepair.Object
	if err := rig.pool.QueryRow(ctx, `select repo, head_sha, kind, object_id, context, attempt from ci_receipt_debts`).
		Scan(&o.Repo, &o.HeadSHA, &o.Kind, &o.ID, &o.Name, &o.Attempt); err != nil {
		t.Fatal(err)
	}
	holder, err := rig.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.WithoutCancel(ctx))
	if err := lockReceiptObject(ctx, holder, receiptLockKey(cievidence.CopiesStream, rig.epoch, o)); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.step.Run(ctx, time.Now().Add(reconcileInterval))
	}()
	lockWaitIn(ctx, rig.pool, 30*time.Second)
	var waited time.Time
	if err := rig.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&waited); err != nil {
		t.Fatal(err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the pass that waited on the object's lock", done)
	var claimed time.Time
	if err := rig.pool.QueryRow(ctx, `select claimed_at from ci_receipt_debts where claimed_through > 0`).Scan(&claimed); err != nil {
		t.Fatalf("read the claim's time: %v", err)
	}
	if claimed.Before(waited) {
		t.Errorf("the claim's time is %s, before %s, when the claim was still waiting on the object's lock",
			claimed.Format(time.RFC3339Nano), waited.Format(time.RFC3339Nano))
	}
}

// ageClaims moves every claim's time back by d, as d passing would.
func (rig *budgetRig) ageClaims(d time.Duration) {
	rig.t.Helper()
	if _, err := rig.pool.Exec(rig.t.Context(), `update ci_receipt_debts
		set claimed_at = claimed_at - $1::bigint * interval '1 microsecond'
		where claimed_at is not null and claimed_at < 'infinity'`, d.Microseconds()); err != nil {
		rig.t.Fatalf("age the claims: %v", err)
	}
}

// storedAnswers is how many repair answers the notification stream holds on account's app repository.
func (rig *budgetRig) storedAnswers(account string) int {
	rig.t.Helper()
	js, err := rig.step.Publisher.Bus.Connection().JetStream()
	if err != nil {
		rig.t.Fatal(err)
	}
	info, err := js.StreamInfo(bus.Stream, &natsgo.StreamInfoRequest{SubjectsFilter: contracts.GithubCIRepairSubject(account, "app")})
	if err != nil {
		rig.t.Fatal(err)
	}
	n := 0
	for _, count := range info.State.Subjects {
		n += int(count)
	}
	return n
}

// applyStoredAnswer applies the last repair answer the notification stream holds on account's app
// repository, as the CI intake does (finishReceipt), and answers how many receipts are settled.
func (rig *budgetRig) applyStoredAnswer(account string) int {
	t, ctx := rig.t, rig.t.Context()
	t.Helper()
	js, err := rig.step.Publisher.Bus.Connection().JetStream()
	if err != nil {
		t.Fatal(err)
	}
	stored, err := js.GetLastMsg(bus.Stream, contracts.GithubCIRepairSubject(account, "app"))
	if err != nil {
		t.Fatalf("read the stored answer: %v", err)
	}
	var envelope contracts.Envelope
	if err := json.Unmarshal(stored.Data, &envelope); err != nil {
		t.Fatalf("the stored answer is no envelope: %s: %v", stored.Data, err)
	}
	msg, err := Decode(envelopeRaw(t, envelope, rig.epoch+100, stored.Sequence))
	if err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, rig.pool, func(tx pgx.Tx) error {
		return finishReceipt(ctx, tx, msg, []Applied{{Repo: account + "/app", SHA: readerSHA}})
	}); err != nil {
		t.Fatalf("apply the stored answer: %v", err)
	}
	var settled int
	if err := rig.pool.QueryRow(ctx, `select count(*) from ci_receipt_debts where answered_through >= raw_seq`).Scan(&settled); err != nil {
		t.Fatal(err)
	}
	return settled
}

// A read GitHub refuses with a rate limit is not sent again before the moment the refusal names:
// the client records the refusal's wait, its Retry-After or, with no request left, the time to its
// X-RateLimit-Reset, as a hold of the installation, which each later request of the repair checks
// before it goes. GitHub refuses acme's first read with a wait of about 5 s. The pass after the
// refusal's, inside the wait, sends GitHub nothing and leaves every unread receipt owed; the first
// pass after the wait reads each object the first pass left, once. The control: a client that
// checked no recorded hold sends the second pass's reads into the wait of the secondary limit,
// whose answer names no rate window.
func TestARefusedReadIsNotSentAgainBeforeTheWaitItNames(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		refuse func(w http.ResponseWriter, until time.Time)
	}{
		{"a secondary limit's Retry-After", func(w http.ResponseWriter, until time.Time) {
			githubtest.WriteSecondaryLimit(w, strconv.Itoa(int(math.Ceil(time.Until(until).Seconds()))))
		}},
		{"a primary limit's reset", func(w http.ResponseWriter, until time.Time) {
			h := w.Header()
			h.Set("Content-Type", "application/json")
			h.Set("X-RateLimit-Resource", githubrate.Core)
			h.Set("X-RateLimit-Limit", strconv.Itoa(gitHubLimit))
			h.Set("X-RateLimit-Used", strconv.Itoa(gitHubLimit))
			h.Set("X-RateLimit-Remaining", "0")
			h.Set("X-RateLimit-Reset", strconv.FormatInt(until.Unix(), 10))
			w.WriteHeader(http.StatusForbidden)
			_, _ = io.WriteString(w, `{"message":"API rate limit exceeded for installation ID 101."}`)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			acme := &budgetAccount{name: "acme", id: 101, objects: 12, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
			holds := &budgetHolds{}
			rig := newBudgetRig(t, budgetSetup{limits: holds}, acme)
			rig.seen(acme)
			until := time.Now().Add(6 * time.Second).Truncate(time.Second)
			rig.github.mu.Lock()
			rig.github.limited["70000"] = true
			rig.github.refuse = func(w http.ResponseWriter) { row.refuse(w, until) }
			rig.github.mu.Unlock()
			rig.step.ReadPace = time.Millisecond
			rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
			first, owed := rig.github.taken()[acme.name], rig.owed(acme.name, 0)
			if first.limits != 1 || owed == 0 || holds.latest().IsZero() {
				t.Fatalf("the first pass met %d limits, left %d receipts owed and recorded a hold until %s, want the one limit,"+
					" the refused read's receipt owed and a hold", first.limits, owed, holds.latest())
			}
			rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
			if left := holds.left(); left <= 0 {
				t.Fatalf("the second pass ended %s past the hold's end, so it says nothing of the wait", -left)
			}
			if second := rig.github.taken()[acme.name]; requests(second) != requests(first) || rig.owed(acme.name, 0) != owed {
				t.Errorf("the pass inside the wait sent %d requests (%+v) and left %d receipts owed, want none sent and %d owed",
					requests(second)-requests(first), second, rig.owed(acme.name, 0), owed)
			}
			holds.pass()
			rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
			reads := rig.github.reads()
			if owed := rig.owed(acme.name, 0); len(reads) != acme.objects || owed != 0 {
				t.Errorf("after the wait %d objects were read and %d receipts are owed, want all %d read", len(reads), owed, acme.objects)
			}
			for id, n := range reads {
				if n != 1 {
					t.Errorf("object %s was read %d times, want once", id, n)
				}
			}
		})
	}
}

// A hold another caller records while a read of the repair waits its turn refuses that read: the
// read checks the recorded holds again once its turn comes, after the pace, so a request that passed
// the client's check before the hold existed does not go out into it. acme's first 6 reads go at
// once; the 7th passes the client's check, then waits its turn in the repair's permit, and there,
// after its turn came and before the permit's own check, a hold of acme's installation is recorded,
// as another caller's refusal would record it (turnTaken). No read after the first 6 reaches GitHub
// and their receipts stay owed. The control: a permit that does not check the holds after the turn
// sends the 7th read and every one after it into the hold.
func TestAHoldRecordedWhileAReadWaitsItsTurnRefusesIt(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 12, used: 1, reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	holds := &budgetHolds{}
	rig := newBudgetRig(t, budgetSetup{limits: holds}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	var record sync.Once
	rig.step.turnTaken = func() {
		record.Do(func() {
			if _, err := holds.Record(t.Context(), githubapp.InstallationScope(acme.id), time.Minute, githubrate.CauseSecondaryLimit); err != nil {
				t.Error(err)
			}
		})
	}
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	sent := rig.github.taken()[acme.name]
	if requests(sent) != CIRepairReadWorkers || rig.owed(acme.name, 0) != acme.objects-CIRepairReadWorkers {
		t.Errorf("with a hold recorded while a read waited its turn the pass sent %d requests (%+v) and left %d receipts owed,"+
			" want the %d sent before the hold and %d owed", requests(sent), sent, rig.owed(acme.name, 0), CIRepairReadWorkers,
			acme.objects-CIRepairReadWorkers)
	}
}

// lockWaitIn returns once a session of pool's database waits on a lock, or once bound has passed.
func lockWaitIn(ctx context.Context, pool *store.Pool, bound time.Duration) {
	end := time.NewTimer(bound)
	defer end.Stop()
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	for {
		var waiting bool
		err := pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity
			where datname = current_database() and wait_event_type = 'Lock')`).Scan(&waiting)
		if err == nil && waiting {
			return
		}
		select {
		case <-end.C:
			return
		case <-tick.C:
		}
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

// A status query goes out only under a GraphQL window the pass has read: with GitHub's GraphQL
// count at 12,499 of 12,500 and no answer naming it, the pass asks GitHub the installation's counts
// (GET /rate_limit, which costs no point) once, before its first query, finds the window past the
// ceiling the repair stops at, and sends no query. The control: a permit that checks only a window
// an earlier answer named sends the query.
func TestAStatusQueryWaitsForAGraphQLWindowThePassRead(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, statuses: 1, used: 1, graphQLUsed: gitHubGraphQLLimit - 1,
		reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.seen(acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	got := rig.github.taken()[acme.name]
	if got.queries != 0 || got.rateLimits != 1 {
		t.Errorf("with GitHub's GraphQL count at %d of %d and none seen, the pass sent %d status queries and asked GET /rate_limit %d times, want none and once",
			gitHubGraphQLLimit-1, gitHubGraphQLLimit, got.queries, got.rateLimits)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.statuses {
		t.Errorf("acme owes %d receipts after the pass, want all %d", owed, acme.statuses)
	}
}

// An object read goes out only under a REST window the pass has read: with GitHub's REST count at
// 9,000 of 15,000, the ceiling the repair stops at, and no answer naming it, the pass reads the
// installation's counts once and sends no read. The control: a permit that sends while it knows no
// window sends the first read, and learns the count only from its answer.
func TestAnObjectReadWaitsForARESTWindowThePassRead(t *testing.T) {
	t.Parallel()
	acme := &budgetAccount{name: "acme", id: 101, objects: 3, used: usedCeiling(gitHubLimit),
		reset: time.Now().Add(30 * time.Minute).Truncate(time.Second)}
	rig := newBudgetRig(t, budgetSetup{}, acme)
	rig.step.ReadPace = time.Millisecond
	rig.step.Run(t.Context(), time.Now().Add(reconcileInterval))
	got := rig.github.taken()[acme.name]
	if got.reads != 0 || got.rateLimits != 1 {
		t.Errorf("with GitHub's REST count at %d of %d and none seen, the pass sent %d object reads and asked GET /rate_limit %d times, want none and once",
			usedCeiling(gitHubLimit), gitHubLimit, got.reads, got.rateLimits)
	}
	if owed := rig.owed(acme.name, 0); owed != acme.objects {
		t.Errorf("acme owes %d receipts after the pass, want all %d", owed, acme.objects)
	}
}

// Owner groups whose repositories one installation signs share that installation's requests in
// flight. "acme" and "ACME" are two owner groups of the pass, both signed by installation 101,
// whose REST count is 8,999, one under the 9,000 the repair stops at. acme's permit admits one
// read, which is still in flight (its answer not in), when ACME's permit asks for another: ACME's
// is refused at the ceiling. The control: an in-flight count kept per owner group admits ACME's
// read too, the second into the full ceiling.
func TestOwnerGroupsOfOneInstallationShareItsRequestsInFlight(t *testing.T) {
	t.Parallel()
	now := time.Now()
	window := githubrate.Window{Resource: githubrate.Core, Limit: gitHubLimit, Used: usedCeiling(gitHubLimit) - 1,
		Remaining: gitHubLimit - usedCeiling(gitHubLimit) + 1, Reset: now.Add(30 * time.Minute)}
	ledger := &unsettledRequests{}
	group := func(account string) *installationReads {
		return &installationReads{account: account, allowance: CIRepairReadsPerPass, deadline: now.Add(time.Minute),
			pace: time.Millisecond, unsettled: ledger, seen: map[lanerepair.Object]bool{}, repos: map[string]repoState{},
			rateWindow: func(id int64, resource string) (githubrate.Window, bool) {
				return window, id == 101 && resource == githubrate.Core
			}}
	}
	attempt := githubapp.RequestAttempt{Installation: 101, Resource: githubrate.Core}
	held := func() error { return nil }
	done, err := group("acme").permit(t.Context(), attempt, held)
	if err != nil {
		t.Fatalf("acme's first read at %d of %d was refused: %v", window.Used, gitHubLimit, err)
	}
	defer done(false, githubrate.WindowSample{})
	if _, err := group("ACME").permit(t.Context(), attempt, held); !errors.Is(err, errAtCeiling) {
		t.Errorf("with acme's read of installation 101 in flight at %d of %d, ACME's permit answered %v, want the ceiling",
			window.Used, gitHubLimit, err)
	}
}
