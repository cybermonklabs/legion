package budget_test

import (
	"bufio"
	"bytes"
	"encoding/json"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/sjawhar/envoy/githubwire/gatewaywire"
	"github.com/sjawhar/legion/github/gateway/budget"
)

// Two resets GitHub sent one installation within one minute: 29 and 22 minutes past their hours.
const (
	resetA int64 = 1797395397 // compare, pulls and commits
	resetB int64 = 1797398548 // Actions and repository reads
)

type rig struct {
	budget *budget.Budget
	reg    *prometheus.Registry
	log    *lockedBuffer
	mu     sync.Mutex
	now    time.Time
}

func newRig(t *testing.T, now time.Time) *rig {
	t.Helper()
	r := &rig{reg: prometheus.NewRegistry(), log: &lockedBuffer{}, now: now}
	r.budget = budget.New(r.reg, slog.New(slog.NewJSONHandler(r.log, nil)), r.clock)
	return r
}

func (r *rig) clock() time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.now
}

func (r *rig) set(now time.Time) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = now
}

// sample answers the value of the series of name whose labels are exactly labels, and whether the
// registry holds that series.
func (r *rig) sample(t *testing.T, name string, labels map[string]string) (float64, bool) {
	t.Helper()
	families, err := r.reg.Gather()
	if err != nil {
		t.Fatalf("gather: %v", err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			got := map[string]string{}
			for _, label := range metric.GetLabel() {
				got[label.GetName()] = label.GetValue()
			}
			if !maps.Equal(got, labels) {
				continue
			}
			if metric.Counter != nil {
				return metric.Counter.GetValue(), true
			}
			return metric.Gauge.GetValue(), true
		}
	}
	return 0, false
}

func (r *rig) want(t *testing.T, name string, labels map[string]string, want float64) {
	t.Helper()
	got, ok := r.sample(t, name, labels)
	if !ok {
		t.Fatalf("%s%v is not exported", name, labels)
	}
	if got != want {
		t.Fatalf("%s%v = %v, want %v", name, labels, got, want)
	}
}

func (r *rig) lines(t *testing.T) []map[string]any {
	t.Helper()
	var lines []map[string]any
	scanner := bufio.NewScanner(bytes.NewReader(r.log.bytes()))
	for scanner.Scan() {
		var line map[string]any
		if err := json.Unmarshal(scanner.Bytes(), &line); err != nil {
			t.Fatalf("log line %q: %v", scanner.Text(), err)
		}
		lines = append(lines, line)
	}
	return lines
}

type lockedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *lockedBuffer) bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.buf.Bytes())
}

func compareRead(reset int64, used int) budget.Receipt {
	return budget.Receipt{
		Installation: 171, Resource: "core", Reset: reset, Used: used, Remaining: 15000 - used, Limit: 15000,
		Status: http.StatusOK, Source: gatewaywire.SourceGitHub,
		CallerKind: "delegated", Caller: "broker:GITHUB_READ", Profile: "GITHUB_READ", Grant: "grant-1", Claim: "claim-1",
		Route: "/repos/{owner}/{repo}/compare/{basehead}", Method: http.MethodGet,
		Followers: 2, Duration: 120 * time.Millisecond,
	}
}

func counter(installation int64, resource string, reset int64) map[string]string {
	minute := "unknown"
	if reset != 0 {
		minute = strconv.Itoa(time.Unix(reset, 0).UTC().Minute())
	}
	return map[string]string{"installation": strconv.FormatInt(installation, 10), "resource": resource, "reset_minute": minute}
}

func upstream(r budget.Receipt, resource string, charged bool) map[string]string {
	labels := counter(r.Installation, resource, r.Reset)
	labels["route"], labels["caller_kind"], labels["profile"], labels["charged"] = r.Route, r.CallerKind, r.Profile, strconv.FormatBool(charged)
	return labels
}

func TestTwoCoreCountersAreTwoWindows(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	r.budget.Upstream(compareRead(resetA, 100))
	actions := compareRead(resetB, 40)
	actions.Route = "/repos/{owner}/{repo}/actions/runs"
	r.budget.Upstream(actions)

	want := []budget.Window{
		{Installation: 171, Resource: "core", Reset: resetA, Used: 100, Limit: 15000},
		{Installation: 171, Resource: "core", Reset: resetB, Used: 40, Limit: 15000},
	}
	if got := r.budget.Windows(); !slices.Equal(got, want) {
		t.Fatalf("windows = %+v, want %+v", got, want)
	}
	if a, b := counter(171, "core", resetA)["reset_minute"], counter(171, "core", resetB)["reset_minute"]; a != "29" || b != "22" {
		t.Fatalf("the resets' minutes are %s and %s, want 29 and 22", a, b)
	}
	r.want(t, "github_gateway_budget_used", counter(171, "core", resetA), 100)
	r.want(t, "github_gateway_budget_used", counter(171, "core", resetB), 40)
	r.want(t, "github_gateway_budget_limit", counter(171, "core", resetA), 15000)
	r.want(t, "github_gateway_budget_limit", counter(171, "core", resetB), 15000)
}

func TestA304IsNotCharged(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	revalidated := compareRead(resetA, 100)
	revalidated.Status = http.StatusNotModified
	r.budget.Upstream(revalidated)
	r.budget.Upstream(compareRead(resetA, 101))

	r.want(t, "github_gateway_upstream_total", upstream(revalidated, "core", false), 1)
	r.want(t, "github_gateway_upstream_total", upstream(revalidated, "core", true), 1)
	lines := r.lines(t)
	if len(lines) != 2 || lines[0]["charged"] != false || lines[1]["charged"] != true {
		t.Fatalf("lines = %v, want the 304's charged false and the 200's charged true", lines)
	}
}

// A call on the App's JWT (an installation listing, a token mint) moves the App's own counter,
// which no agent's call moves, so it is neither charged nor any installation's window.
func TestAJWTCallIsNotCharged(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	mint := compareRead(resetA, 7)
	mint.JWT, mint.Status, mint.Method = true, http.StatusCreated, http.MethodPost
	mint.Route, mint.CallerKind, mint.Caller, mint.Profile = "/app/installations/{installation_id}/access_tokens", "gateway", "gateway", ""
	r.budget.Upstream(mint)

	r.want(t, "github_gateway_upstream_total", upstream(mint, "core", false), 1)
	if got := r.budget.Windows(); len(got) != 0 {
		t.Fatalf("windows = %+v, want none", got)
	}
	if lines := r.lines(t); len(lines) != 1 || lines[0]["charged"] != false || lines[0]["jwt"] != true {
		t.Fatalf("lines = %v, want one line, charged false and jwt true", lines)
	}
}

func TestEachUpstreamRequestWritesOneLine(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	first, second := compareRead(resetA, 100), compareRead(resetB, 40)
	second.Status, second.Source, second.Followers = http.StatusNotModified, gatewaywire.SourceRevalidated, 0
	r.budget.Upstream(first)
	r.budget.Upstream(second)

	lines := r.lines(t)
	if len(lines) != 2 {
		t.Fatalf("%d lines, want one per upstream request: %v", len(lines), lines)
	}
	for i, receipt := range []budget.Receipt{first, second} {
		want := map[string]any{
			"level": "INFO", "msg": "github gateway: a call to GitHub",
			"installation": float64(receipt.Installation), "resource": receipt.Resource, "reset": float64(receipt.Reset),
			"used": float64(receipt.Used), "remaining": float64(receipt.Remaining), "limit": float64(receipt.Limit),
			"status": float64(receipt.Status), "charged": receipt.Status != http.StatusNotModified, "jwt": false,
			"source": string(receipt.Source), "caller_kind": receipt.CallerKind, "caller": receipt.Caller,
			"profile": receipt.Profile, "grant": receipt.Grant, "claim": receipt.Claim, "route": receipt.Route,
			"method": receipt.Method, "followers": float64(receipt.Followers), "duration": float64(receipt.Duration),
		}
		got := maps.Clone(lines[i])
		delete(got, "time")
		if !maps.Equal(got, want) {
			t.Errorf("line %d = %v, want %v", i, got, want)
		}
	}
}

func TestAPassedWindowIsDroppedAtTheNextUpdate(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	r.budget.Upstream(compareRead(resetA, 10))

	r.set(time.Unix(resetA+60, 0))
	r.budget.Upstream(compareRead(resetB, 5))
	if got := r.budget.Windows(); len(got) != 2 {
		t.Fatalf("a minute after its reset, windows = %+v, want both", got)
	}
	r.want(t, "github_gateway_budget_used", counter(171, "core", resetA), 10)

	r.set(time.Unix(resetA+61, 0))
	r.budget.Upstream(compareRead(resetB, 6))
	want := []budget.Window{{Installation: 171, Resource: "core", Reset: resetB, Used: 6, Limit: 15000}}
	if got := r.budget.Windows(); !slices.Equal(got, want) {
		t.Fatalf("past a minute after its reset, windows = %+v, want %+v", got, want)
	}
	if _, ok := r.sample(t, "github_gateway_budget_used", counter(171, "core", resetA)); ok {
		t.Fatal("the passed window's github_gateway_budget_used is still exported")
	}
	if _, ok := r.sample(t, "github_gateway_budget_limit", counter(171, "core", resetA)); ok {
		t.Fatal("the passed window's github_gateway_budget_limit is still exported")
	}
}

// A counter's next window resets an hour after the last, in the same minute, and opens before the
// last is dropped: the minute's series follows the new window and outlives the old one's drop.
func TestACountersNextWindowTakesItsMinute(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	r.budget.Upstream(compareRead(resetA, 14000))
	next := resetA + 3600
	r.set(time.Unix(resetA+5, 0))
	r.budget.Upstream(compareRead(next, 3))
	r.want(t, "github_gateway_budget_used", counter(171, "core", next), 3)
	r.budget.Upstream(compareRead(resetA, 14001))
	r.want(t, "github_gateway_budget_used", counter(171, "core", next), 3)

	r.set(time.Unix(resetA+61, 0))
	r.budget.Upstream(compareRead(next, 4))
	r.want(t, "github_gateway_budget_used", counter(171, "core", next), 4)
	want := []budget.Window{{Installation: 171, Resource: "core", Reset: next, Used: 4, Limit: 15000}}
	if got := r.budget.Windows(); !slices.Equal(got, want) {
		t.Fatalf("windows = %+v, want %+v", got, want)
	}
}

// Answers can return out of order; the later one sent carries the higher count.
func TestAnEarlierAnswerDoesNotLowerItsWindow(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	r.budget.Upstream(compareRead(resetA, 50))
	r.budget.Upstream(compareRead(resetA, 40))
	want := []budget.Window{{Installation: 171, Resource: "core", Reset: resetA, Used: 50, Limit: 15000}}
	if got := r.budget.Windows(); !slices.Equal(got, want) {
		t.Fatalf("windows = %+v, want %+v", got, want)
	}
	r.want(t, "github_gateway_budget_used", counter(171, "core", resetA), 50)
}

func TestAMissingHeaderLeavesTheWindowAlone(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	r.budget.Upstream(compareRead(resetA, 10))
	bare := compareRead(0, 0)
	bare.Resource, bare.Remaining, bare.Limit = "", 0, 0
	r.budget.Upstream(bare)

	want := []budget.Window{{Installation: 171, Resource: "core", Reset: resetA, Used: 10, Limit: 15000}}
	if got := r.budget.Windows(); !slices.Equal(got, want) {
		t.Fatalf("windows = %+v, want %+v", got, want)
	}
	r.want(t, "github_gateway_upstream_total", upstream(bare, "unknown", true), 1)
	r.want(t, "github_gateway_budget_used", counter(171, "core", resetA), 10)
}

func TestReceiptOfReadsTheRateLimitHeaders(t *testing.T) {
	t.Parallel()
	full := http.Header{}
	full.Set("X-RateLimit-Resource", "core")
	full.Set("X-RateLimit-Reset", strconv.FormatInt(resetA, 10))
	full.Set("X-RateLimit-Used", "120")
	full.Set("X-RateLimit-Remaining", "14880")
	full.Set("X-RateLimit-Limit", "15000")
	resource, reset, used, remaining, limit, ok := budget.ReceiptOf(full)
	if !ok || resource != "core" || reset != resetA || used != 120 || remaining != 14880 || limit != 15000 {
		t.Fatalf("ReceiptOf = %q %d %d %d %d %v, want core %d 120 14880 15000 true", resource, reset, used, remaining, limit, ok, resetA)
	}
	for _, name := range []string{"X-RateLimit-Resource", "X-RateLimit-Reset", "X-RateLimit-Used", "X-RateLimit-Remaining", "X-RateLimit-Limit"} {
		missing := full.Clone()
		missing.Del(name)
		if _, _, _, _, _, ok := budget.ReceiptOf(missing); ok {
			t.Errorf("without %s, ReceiptOf answered ok", name)
		}
		if name == "X-RateLimit-Resource" {
			continue
		}
		malformed := full.Clone()
		malformed.Set(name, "soon")
		if _, _, _, _, _, ok := budget.ReceiptOf(malformed); ok {
			t.Errorf("with %s: soon, ReceiptOf answered ok", name)
		}
	}
}

func TestEachCountIsExported(t *testing.T) {
	t.Parallel()
	r := newRig(t, time.Unix(resetA-600, 0))
	r.budget.Answered("/repos/{owner}/{repo}/compare/{basehead}", string(gatewaywire.SourceImmutable), "delegated", "GITHUB_READ", "2xx", 171)
	r.budget.Merged("/repos/{owner}/{repo}/pulls")
	r.budget.Merged("/repos/{owner}/{repo}/pulls")
	r.budget.Refused(gatewaywire.RefusalRepositoryOutOfScope)
	r.budget.Minted("installation")
	r.budget.Degraded("database", true)

	r.want(t, "github_gateway_answers_total", map[string]string{
		"installation": "171", "route": "/repos/{owner}/{repo}/compare/{basehead}", "source": "immutable",
		"caller_kind": "delegated", "profile": "GITHUB_READ", "status_class": "2xx",
	}, 1)
	r.want(t, "github_gateway_merged_total", map[string]string{"route": "/repos/{owner}/{repo}/pulls"}, 2)
	r.want(t, "github_gateway_refusals_total", map[string]string{"code": gatewaywire.RefusalRepositoryOutOfScope}, 1)
	r.want(t, "github_gateway_token_mints_total", map[string]string{"kind": "installation"}, 1)
	r.want(t, "github_gateway_degraded", map[string]string{"part": "database"}, 1)
	r.budget.Degraded("database", false)
	r.want(t, "github_gateway_degraded", map[string]string{"part": "database"}, 0)
}
