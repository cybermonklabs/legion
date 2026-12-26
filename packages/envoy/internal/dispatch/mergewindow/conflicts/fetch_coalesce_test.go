package conflicts

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

type fetchFixture struct {
	git       *standInGit
	origin    *argvOrigin
	h         *handler
	r         *repository
	base      string
	protected string
	heads     []string
}

func newFetchFixture(t *testing.T, parallel int) *fetchFixture {
	t.Helper()
	git := newStandInGit(t)
	o := newArgvOrigin(t, git.real)
	base := o.commit(t, "base", map[string]string{"base.txt": "base\n"}, nil)
	protected := o.commit(t, "protected", map[string]string{"base.txt": "base\n", "shared.txt": "protected\n"}, []string{base})
	f := &fetchFixture{git: git, origin: o, base: base, protected: protected}
	for i := range 8 {
		files := map[string]string{"base.txt": "base\n", fmt.Sprintf("head-%d.txt", i): "head\n"}
		if i%2 == 0 {
			files["shared.txt"] = "head\n"
		}
		f.heads = append(f.heads, o.commit(t, fmt.Sprintf("head %d", i), files, []string{base}))
	}
	f.h = newHandler(t.TempDir(), o.url(), parallel, false)
	var err error
	f.r, err = f.h.repository("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.r.prepare(t.Context(), remote{}, []string{base, protected}); err != nil {
		t.Fatal(err)
	}
	f.r.enterBase(t.Context(), base)
	git.plant(t)
	return f
}

func (f *fetchFixture) request(i int) Request {
	return Request{Repo: "o/r", Base: f.base, FetchToken: "fetch-fixture-token", Questions: []Question{
		{Head: f.heads[i], Protected: f.protected},
		{Head: f.heads[i], Protected: f.base},
	}}
}

type fetchHTTPResult struct {
	response Response
	err      error
}

func fetchHTTP(ctx context.Context, h http.Handler, req Request) <-chan fetchHTTPResult {
	done := make(chan fetchHTTPResult, 1)
	go func() {
		body, err := json.Marshal(req)
		if err != nil {
			done <- fetchHTTPResult{err: err}
			return
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequestWithContext(ctx, http.MethodPost, "/v1/conflicts", bytes.NewReader(body)))
		var response Response
		if rec.Code != http.StatusOK {
			err = fmt.Errorf("status %d: %s", rec.Code, rec.Body)
		} else {
			err = json.Unmarshal(rec.Body.Bytes(), &response)
		}
		done <- fetchHTTPResult{response: response, err: err}
	}()
	return done
}

func requireFetchAnswers(t *testing.T, req Request, got fetchHTTPResult, want Response) {
	t.Helper()
	if got.err != nil || len(got.response.Answers) != len(req.Questions) || len(want.Answers) != len(req.Questions) {
		t.Fatalf("answers: got %+v, want %+v", got, want)
	}
	for i, a := range got.response.Answers {
		b := want.Answers[i]
		if a.Question != req.Questions[i] || a.Error != "" || b.Error != "" || a.Verdict == VerdictError || a.Verdict != b.Verdict ||
			a.Method != b.Method || a.FileCount != b.FileCount || !slices.Equal(a.Files, b.Files) {
			t.Fatalf("answer %d: got %+v, oracle %+v", i, a, b)
		}
	}
}

func fetchOracle(t *testing.T, f *fetchFixture, count int) []Response {
	t.Helper()
	h := newHandler(t.TempDir(), f.origin.url(), 1, true)
	out := make([]Response, count)
	for i := range out {
		answered(t, h, "/v1/conflicts", f.request(i), &out[i])
	}
	f.git.plant(t)
	return out
}

func fetchQueueRecords(t *testing.T, r *repository, count int) []*fetchDemand {
	t.Helper()
	return testwait.Until(t, "all intended fetch demands to register behind the held fetch mutex", func() ([]*fetchDemand, bool) {
		r.fetchQueueMu.Lock()
		defer r.fetchQueueMu.Unlock()
		var records []*fetchDemand
		if r.fetchOwner != nil {
			records = append(records, r.fetchOwner)
		}
		for d := r.fetchHead; d != nil; d = d.next {
			records = append(records, d)
		}
		return records, len(records) == count
	})
}

func requireFetchQueueEmpty(t *testing.T, r *repository, records ...*fetchDemand) {
	t.Helper()
	r.fetchQueueMu.Lock()
	defer r.fetchQueueMu.Unlock()
	if r.fetchOwner != nil || r.fetchHead != nil || r.fetchTail != nil {
		t.Fatal("completed fetches retained an owner or queued demand")
	}
	for _, d := range records {
		if d.key != (fetchCompatKey{}) || d.ctx != nil || d.shas != nil || d.prev != nil || d.next != nil || d.queued {
			t.Fatal("completed or canceled demand retained credentials, context, IDs, or queue links")
		}
	}
}

func fetchCalls(t *testing.T, git *standInGit) [][]string {
	t.Helper()
	var calls [][]string
	for _, args := range git.calls(t) {
		args = withoutConfig(args)
		if len(args) > 0 && args[0] == "fetch" {
			calls = append(calls, args)
		}
	}
	return calls
}

func requireFetchWants(t *testing.T, call []string, shas ...string) {
	t.Helper()
	if len(call) < 8 || !slices.Equal(call[:4], []string{"fetch", "--no-tags", "--no-write-fetch-head", "--filter=blob:none"}) ||
		!strings.HasPrefix(call[4], "--refmap=*:refs/fetched/") || !strings.HasSuffix(call[4], "/*") ||
		!slices.Equal(call[5:7], []string{"--", "origin"}) {
		t.Fatalf("fetch changed the exact-commit protocol: %q", call)
	}
	got, want := slices.Clone(call[7:]), slices.Clone(shas)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("fetch wants %q, want exactly %q", got, want)
	}
}

type fetchGitGate struct {
	reader *bufio.Reader
	gate   *os.File
	hold   string
}

func holdFetchGit(t *testing.T, git *standInGit) *fetchGitGate {
	t.Helper()
	dir := t.TempDir()
	signal, gate, hold := filepath.Join(dir, "signal"), filepath.Join(dir, "gate"), filepath.Join(dir, "hold")
	for _, path := range []string{signal, gate} {
		if err := syscall.Mkfifo(path, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	events, err := os.OpenFile(signal, os.O_RDWR|syscall.O_NONBLOCK, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = events.Close() })
	if deadline, ok := testwait.GiveUpAt(t); ok {
		if err := events.SetReadDeadline(deadline); err != nil {
			t.Fatal(err)
		}
	}
	release, err := os.OpenFile(gate, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = release.Close() })
	if err := os.WriteFile(hold, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	script := fmt.Sprintf(`#!/bin/sh
line=$(printf '%%s\037' "$@")
printf '%%s\n' "$line" >> %s
sub=
for arg do
 [ "$arg" = fetch ] && sub=fetch
done
if [ "$sub" = fetch ] && [ -f %s ]; then
 printf '%%s\n' "$$" > %s
 read -r line < %s || exit 1
fi
exec %s "$@"
`, shellword.Word(git.log), shellword.Word(hold), shellword.Word(signal), shellword.Word(gate), shellword.Word(git.real))
	if err := testexec.WriteFile(git.script, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	g := &fetchGitGate{reader: bufio.NewReader(events), gate: release, hold: hold}
	t.Cleanup(func() {
		_ = os.Remove(hold)
		_, _ = io.WriteString(release, strings.Repeat("continue\n", 32))
	})
	return g
}

func (g *fetchGitGate) next(t *testing.T) int {
	t.Helper()
	line, err := g.reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatal(err)
	}
	return pid
}

func (g *fetchGitGate) release(t *testing.T) {
	t.Helper()
	if _, err := io.WriteString(g.gate, "continue\n"); err != nil {
		t.Fatal(err)
	}
}

func (g *fetchGitGate) open(t *testing.T) {
	t.Helper()
	if err := os.Remove(g.hold); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	g.release(t)
}

func fetchBlockedIn(t *testing.T, symbol string, count int) {
	t.Helper()
	testwait.Eventually(t, "the intended callers to block in "+symbol+" before releasing Git", func() bool {
		buf := make([]byte, 1<<20)
		n := runtime.Stack(buf, true)
		found := 0
		for _, stack := range strings.Split(string(buf[:n]), "\n\n") {
			if strings.Contains(stack, symbol) && (strings.Contains(stack, "sync.(*Mutex).Lock") || strings.Contains(stack, "internal/sync.(*Mutex).lockSlow")) {
				found++
			}
		}
		return found >= count
	})
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceQueuedSameRouteMatchesOracleAndBeatsOldAdmission(t *testing.T) {
	for _, parallel := range []int{4, 1} {
		t.Run(fmt.Sprintf("parallel-%d", parallel), func(t *testing.T) {
			f := newFetchFixture(t, parallel)
			oracle := fetchOracle(t, f, 4)
			release := HoldFetch(t, f.h, "o/r")
			calls := make([]<-chan fetchHTTPResult, 4)
			for i := range calls {
				calls[i] = fetchHTTP(t.Context(), f.h, f.request(i))
			}
			var records []*fetchDemand
			if parallel > 1 {
				records = fetchQueueRecords(t, f.r, 4)
			} else {
				fetchBlockedIn(t, "(*repository).fetchMissingSingle", 4)
			}
			release()
			for i, call := range calls {
				requireFetchAnswers(t, f.request(i), testwait.Receive(t, "the original ordered HTTP answers", call), oracle[i])
			}
			got := fetchCalls(t, f.git)
			if parallel > 1 {
				if len(got) != 1 {
					t.Fatalf("four queued cold demands started %d fetches, want one", len(got))
				}
				requireFetchWants(t, got[0], f.heads[:4]...)
			} else {
				if len(got) != 4 {
					t.Fatalf("old-admission negative control started %d fetches, want four", len(got))
				}
				for _, call := range got {
					if len(call) != 8 || !slices.Contains(f.heads[:4], call[7]) {
						t.Fatalf("old admission did not fetch one original cold demand: %q", call)
					}
					requireFetchWants(t, call, call[7])
				}
			}
			for _, sha := range f.heads[:4] {
				if _, err := (&gitRunner{repo: f.r, dir: f.r.dir}).local(t.Context(), "cat-file", "-e", "--", sha+"^{commit}"); err != nil {
					t.Fatal(err)
				}
			}
			requireFetchQueueEmpty(t, f.r, records...)
			if len(f.h.slots) != 0 {
				t.Fatal("HTTP answers leaked a handler slot")
			}
		})
	}
}

type fetchResult struct {
	fetched bool
	err     error
}

func startFetch(ctx context.Context, r *repository, via remote, shas ...string) <-chan fetchResult {
	result := make(chan fetchResult, 1)
	go func() {
		fetched, err := r.fetchMissing(ctx, via, shas)
		result <- fetchResult{fetched: fetched, err: err}
	}()
	return result
}

func requireFetched(t *testing.T, call <-chan fetchResult, want bool) fetchResult {
	t.Helper()
	got := testwait.Receive(t, "the exact fetch result", call)
	if got.err != nil || got.fetched != want {
		t.Fatalf("fetch result = %+v, want fetched=%t and no error", got, want)
	}
	return got
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceStartsImmediatelyAndNeverExpandsActiveSnapshot(t *testing.T) {
	f := newFetchFixture(t, 2)
	gate := holdFetchGit(t, f.git)
	first := startFetch(t.Context(), f.r, remote{}, f.heads[0])
	gate.next(t)
	records := fetchQueueRecords(t, f.r, 1)
	second := startFetch(t.Context(), f.r, remote{}, f.heads[1])
	records = append(records, fetchQueueRecords(t, f.r, 2)[1])
	calls := fetchCalls(t, f.git)
	if len(calls) != 1 {
		t.Fatalf("an uncontended caller did not start immediately: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0])
	gate.release(t)
	gate.next(t)
	requireFetched(t, first, true)
	calls = fetchCalls(t, f.git)
	if len(calls) != 2 {
		t.Fatalf("late caller started %d fetches, want a separate second selection", len(calls))
	}
	requireFetchWants(t, calls[1], f.heads[1])
	gate.open(t)
	requireFetched(t, second, true)
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceReleasesFetchBetweenCapacitySizedSelections(t *testing.T) {
	for _, operation := range []string{"move-base", "maintenance", "hold-fetch"} {
		t.Run(operation, func(t *testing.T) {
			f := newFetchFixture(t, 2)
			gate := holdFetchGit(t, f.git)
			release := HoldFetch(t, f.h, "o/r")
			var calls []<-chan fetchResult
			for i := range 8 {
				calls = append(calls, startFetch(t.Context(), f.r, remote{}, f.heads[i]))
			}
			records := fetchQueueRecords(t, f.r, 8)
			release()
			gate.next(t)
			finished := make(chan struct{})
			switch operation {
			case "move-base":
				go func() {
					defer close(finished)
					if !f.r.moveBase(f.base, f.protected) {
						t.Error("the base did not move")
					}
				}()
				fetchBlockedIn(t, "(*repository).moveBase", 1)
			case "maintenance":
				f.r.startMaintenance(t.Context())
				go func() {
					WaitMaintenance(f.h)
					close(finished)
				}()
				fetchBlockedIn(t, "(*repository).pruneFetchedRefs", 1)
			case "hold-fetch":
				go func() {
					f.r.fetch.Lock()
					f.r.fetch.Unlock()
					close(finished)
				}()
				fetchBlockedIn(t, "TestFetchCoalesceReleasesFetchBetweenCapacitySizedSelections", 1)
			}
			func() {
				f.r.fetchQueueMu.Lock()
				defer f.r.fetchQueueMu.Unlock()
				gate.release(t)
				testwait.Receive(t, "the independent fetch-mutex user while owner handoff is held", finished)
			}()
			gate.next(t)
			for range 2 {
				gate.release(t)
				gate.next(t)
			}
			gate.open(t)
			for _, call := range calls {
				requireFetched(t, call, true)
			}
			if got := fetchCalls(t, f.git); len(got) != 4 || len(got[0]) != 9 || len(got[1]) != 9 || len(got[2]) != 9 || len(got[3]) != 9 {
				t.Fatalf("capacity two admitted other than four finite pairs: %q", got)
			}
			requireFetchQueueEmpty(t, f.r, records...)
		})
	}
}

// TestFetchCoalesceRunsOwedDeletionAfterTheFetch: a deletion left owed while a
// joined fetch holds the fetch mutex runs as that fetch ends, with no later request.
//
//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceRunsOwedDeletionAfterTheFetch(t *testing.T) {
	f := newFetchFixture(t, 4)
	f.r.startMaintenance(t.Context())
	WaitMaintenance(f.h)
	gate := holdFetchGit(t, f.git)
	release := HoldFetch(t, f.h, "o/r")
	var calls []<-chan fetchResult
	for i := range 3 {
		calls = append(calls, startFetch(t.Context(), f.r, remote{}, f.heads[i]))
	}
	fetchQueueRecords(t, f.r, 3)
	release()
	gate.next(t)
	left := filepath.Join(f.r.dir, "objects", "pack", "tmp_pack_left")
	if err := os.WriteFile(left, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f.r.packsOwed.Store(true)
	f.r.reclaim()
	if _, err := os.Stat(left); err != nil {
		t.Fatalf("stat of the owed file while the fetch runs = %v, want it kept", err)
	}
	gate.open(t)
	for _, call := range calls {
		requireFetched(t, call, true)
	}
	if got := fetchCalls(t, f.git); len(got) != 1 {
		t.Fatalf("%d fetches for three queued requests, want one", len(got))
	}
	if _, err := os.Stat(left); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("stat of the owed file once the fetch ended = %v, want it gone", err)
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceQueuedCancellationUnlinksAndClearsCredentials(t *testing.T) {
	f := newFetchFixture(t, 2)
	release := HoldFetch(t, f.h, "o/r")
	owner := startFetch(t.Context(), f.r, remote{token: "queued-secret", proxy: proxyAt("proxy.test:3128", "user", "queued-proxy-secret", "queued-ca")}, f.heads[0])
	fetchQueueRecords(t, f.r, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiter := startFetch(ctx, f.r, remote{token: "queued-secret", proxy: proxyAt("proxy.test:3128", "user", "queued-proxy-secret", "queued-ca")}, f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	cancel()
	got := testwait.Receive(t, "queued cancellation while the fetch mutex remains held", waiter)
	if got.fetched || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("queued cancellation: %+v", got)
	}
	f.r.fetchQueueMu.Lock()
	cleared := records[1].key == (fetchCompatKey{}) && records[1].ctx == nil && records[1].shas == nil && !records[1].queued
	f.r.fetchQueueMu.Unlock()
	if !cleared {
		t.Fatal("queued cancellation retained credentials or its demand")
	}
	release()
	requireFetched(t, owner, true)
	calls := fetchCalls(t, f.git)
	if len(calls) != 1 {
		t.Fatalf("queued cancellation fetches: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0])
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceJoinedCancellationReturnsWhileOwnerContinues(t *testing.T) {
	f := newFetchFixture(t, 2)
	gate := holdFetchGit(t, f.git)
	release := HoldFetch(t, f.h, "o/r")
	owner := startFetch(t.Context(), f.r, remote{token: "joined-secret"}, f.heads[0])
	fetchQueueRecords(t, f.r, 1)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	waiter := startFetch(ctx, f.r, remote{token: "joined-secret"}, f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	release()
	pid := gate.next(t)
	cancel()
	got := testwait.Receive(t, "joined cancellation before the live owner's Git child is released", waiter)
	if got.fetched || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("joined cancellation: %+v", got)
	}
	if err := syscall.Kill(pid, 0); err != nil {
		t.Fatalf("joined cancellation stopped the live owner's child: %v", err)
	}
	gate.open(t)
	requireFetched(t, owner, true)
	calls := fetchCalls(t, f.git)
	if len(calls) != 1 {
		t.Fatalf("joined cancellation retried or expanded its accepted fetch: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0], f.heads[1])
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceCanceledElectedOwnerSkipsGitAndHandsOff(t *testing.T) {
	f := newFetchFixture(t, 2)
	release := HoldFetch(t, f.h, "o/r")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	owner := startFetch(ctx, f.r, remote{token: "owner-secret"}, f.heads[0])
	fetchQueueRecords(t, f.r, 1)
	fetchBlockedIn(t, "(*repository).runFetchOwner", 1)
	waiter := startFetch(t.Context(), f.r, remote{token: "owner-secret"}, f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	cancel()
	release()
	got := testwait.Receive(t, "the canceled elected owner", owner)
	if got.fetched || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("canceled elected owner: %+v", got)
	}
	requireFetched(t, waiter, true)
	calls := fetchCalls(t, f.git)
	if len(calls) != 1 {
		t.Fatalf("canceled owner ran Git or stranded its healthy waiter: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[1])
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceOwnerCancellationReapsChildBeforeFallback(t *testing.T) {
	f := newFetchFixture(t, 2)
	origin := serveFetchOrigin(t, f, false)
	hold := &fetchOriginHold{started: make(chan struct{}), canceled: make(chan struct{}), release: make(chan struct{})}
	origin.hold = hold
	var releaseOrigin sync.Once
	t.Cleanup(func() { releaseOrigin.Do(func() { close(hold.release) }) })
	gate := holdFetchGit(t, f.git)
	release := HoldFetch(t, f.h, "o/r")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	owner := startFetch(ctx, f.r, remote{token: "owner-mid-fetch-secret"}, f.heads[0])
	fetchQueueRecords(t, f.r, 1)
	waiter := startFetch(t.Context(), f.r, remote{token: "owner-mid-fetch-secret"}, f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	release()
	pid := gate.next(t)
	gate.release(t)
	testwait.Receive(t, "the combined upload-pack request at the real origin", hold.started)
	cancel()
	fallbackPID := gate.next(t)
	if fallbackPID == pid {
		t.Fatal("fallback reused the canceled child")
	}
	if err := syscall.Kill(pid, 0); !errors.Is(err, syscall.ESRCH) {
		t.Fatalf("the canceled owner child was not reaped before fallback acquired the fetch lock: %v", err)
	}
	releaseOrigin.Do(func() { close(hold.release) })
	got := testwait.Receive(t, "the canceled owner after child reaping", owner)
	if !got.fetched || !errors.Is(got.err, context.Canceled) {
		t.Fatalf("mid-fetch owner cancellation: %+v", got)
	}
	f.r.fetchQueueMu.Lock()
	retained := records[0].key != (fetchCompatKey{}) || records[1].key != (fetchCompatKey{})
	f.r.fetchQueueMu.Unlock()
	if retained {
		t.Fatal("a selected record retained route credentials during fallback")
	}
	gate.open(t)
	requireFetched(t, waiter, true)
	calls := fetchCalls(t, f.git)
	if len(calls) != 2 {
		t.Fatalf("owner cancellation fetches: %q, want one union and one exact fallback", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0], f.heads[1])
	requireFetchWants(t, calls[1], f.heads[1])
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceInvalidSiblingCannotPoisonSingleGroupCaller(t *testing.T) {
	f := newFetchFixture(t, 2)
	oracle := newHandler(t.TempDir(), f.origin.url(), 1, true)
	validReq := f.request(0)
	validReq.Questions = validReq.Questions[:1]
	var want Response
	answered(t, oracle, "/v1/conflicts", validReq, &want)
	f.git.plant(t)
	invalid := strings.Repeat("1", 40)
	badReq := validReq
	badReq.Questions = []Question{{Head: invalid, Protected: f.protected}}
	release := HoldFetch(t, f.h, "o/r")
	good := fetchHTTP(t.Context(), f.h, validReq)
	fetchQueueRecords(t, f.r, 1)
	bad := fetchHTTP(t.Context(), f.h, badReq)
	records := fetchQueueRecords(t, f.r, 2)
	release()
	requireFetchAnswers(t, validReq, testwait.Receive(t, "the valid single-group caller after exact fallback", good), want)
	got := testwait.Receive(t, "the unserved SHA's own result", bad)
	if got.err != nil || len(got.response.Answers) != 1 {
		t.Fatalf("invalid caller: %+v", got)
	}
	a := got.response.Answers[0]
	if a.Verdict != VerdictError || !strings.Contains(a.Error, invalid) || strings.Contains(a.Error, f.heads[0]) || strings.Contains(a.Error, validReq.FetchToken) {
		t.Fatalf("invalid caller inherited another caller's error or credential: %+v", a)
	}
	calls := fetchCalls(t, f.git)
	if len(calls) < 2 || len(calls) > 3 {
		t.Fatalf("failed union did not terminate with exact fallbacks: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0], invalid)
	var invalidAttempts int
	for _, call := range calls[1:] {
		if len(call) != 8 || (call[7] != f.heads[0] && call[7] != invalid) {
			t.Fatalf("fallback was re-coalesced or widened: %q", call)
		}
		if call[7] == invalid {
			invalidAttempts++
		}
	}
	if invalidAttempts != 1 {
		t.Fatalf("unserved demand made %d exact retries, want one", invalidAttempts)
	}
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceSingleDemandFailureHasNoExtraRetry(t *testing.T) {
	f := newFetchFixture(t, 4)
	invalid := strings.Repeat("2", 40)
	got := testwait.Receive(t, "the exact single-demand failure", startFetch(t.Context(), f.r, remote{}, invalid))
	if !got.fetched || got.err == nil || !strings.Contains(got.err.Error(), invalid) {
		t.Fatalf("single-demand result: %+v", got)
	}
	calls := fetchCalls(t, f.git)
	if len(calls) != 1 {
		t.Fatalf("one failed demand made %d fetches, want one", len(calls))
	}
	requireFetchWants(t, calls[0], invalid)
	requireFetchQueueEmpty(t, f.r)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceRecreationChecksActualCloneAtSelection(t *testing.T) {
	f := newFetchFixture(t, 2)
	if err := f.r.prepare(t.Context(), remote{}, []string{f.heads[0]}); err != nil {
		t.Fatal(err)
	}
	f.git.plant(t)
	release := HoldFetch(t, f.h, "o/r")
	first := startFetch(t.Context(), f.r, remote{}, f.heads[0])
	second := startFetch(t.Context(), f.r, remote{}, f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	if err := os.RemoveAll(f.r.dir); err != nil {
		t.Fatal(err)
	}
	release()
	requireFetched(t, first, true)
	requireFetched(t, second, true)
	calls := fetchCalls(t, f.git)
	if len(calls) != 1 {
		t.Fatalf("clone recreation fetches: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0], f.heads[1])
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceDiskPressureHasNoFetchOrRetryAndReleasesQueue(t *testing.T) {
	f := newFetchFixture(t, 2)
	var checks atomic.Int64
	f.r.gitSpace = func() error {
		checks.Add(1)
		return errGitDiskPressure
	}
	release := HoldFetch(t, f.h, "o/r")
	first := startFetch(t.Context(), f.r, remote{}, f.heads[0])
	second := startFetch(t.Context(), f.r, remote{}, f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	release()
	for _, call := range []<-chan fetchResult{first, second} {
		got := testwait.Receive(t, "the shared repository disk-pressure result", call)
		if got.fetched || !errors.Is(got.err, errGitDiskPressure) {
			t.Fatalf("disk-pressure result: %+v", got)
		}
	}
	if checks.Load() != 1 || len(fetchCalls(t, f.git)) != 0 {
		t.Fatalf("disk pressure retried: guards=%d fetches=%q", checks.Load(), fetchCalls(t, f.git))
	}
	requireFetchQueueEmpty(t, f.r, records...)
	f.r.gitSpace = nil
	requireFetched(t, startFetch(t.Context(), f.r, remote{}, f.heads[2]), true)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceWorkedCountsOnlyMissingParticipants(t *testing.T) {
	f := newFetchFixture(t, 2)
	before := f.r.work.Load()
	delete(f.r.haveCommits, f.base)
	release := HoldFetch(t, f.h, "o/r")
	ready := make(chan error, 1)
	missing := make(chan error, 1)
	go func() { ready <- f.r.prepare(t.Context(), remote{}, []string{f.base, "", f.base}) }()
	fetchQueueRecords(t, f.r, 1)
	go func() { missing <- f.r.prepare(t.Context(), remote{}, []string{f.heads[0], f.heads[0]}) }()
	records := fetchQueueRecords(t, f.r, 2)
	release()
	for _, call := range []<-chan error{ready, missing} {
		if err := testwait.Receive(t, "each logical prepare result", call); err != nil {
			t.Fatal(err)
		}
	}
	if delta := f.r.work.Load() - before; delta != 1 {
		t.Fatalf("ready plus missing demands counted %d worked units, want one", delta)
	}
	calls := fetchCalls(t, f.git)
	if len(calls) != 1 {
		t.Fatalf("worked witness fetches: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0])
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceCapacityOneStagingDoesNotAcquireAnotherSlot(t *testing.T) {
	f := newFetchFixture(t, 1)
	server := httptest.NewServer(f.h)
	t.Cleanup(server.Close)
	client := NewClient(server.URL, server.Client())
	answer, err := client.Stage(t.Context(), StageRequest{Repo: "o/r", Base: f.base, Members: []StageMember{{Number: 1, Head: f.heads[1]}}})
	if err != nil || answer.SHA == "" || len(answer.Commits) != 1 || answer.Conflict != nil {
		t.Fatalf("slot-one staging: %+v, %v", answer, err)
	}
	if len(f.h.slots) != 0 {
		t.Fatal("staging retained its only handler slot")
	}
	requireFetchQueueEmpty(t, f.r)
}

type fetchUpload struct {
	auth  string
	wants []string
}

type fetchHTTPOrigin struct {
	mu      sync.Mutex
	uploads []fetchUpload
	server  *httptest.Server
	ca      string
	hold    *fetchOriginHold
}

type fetchOriginHold struct {
	started  chan struct{}
	canceled chan struct{}
	release  chan struct{}
	once     sync.Once
}

func serveFetchOrigin(t *testing.T, f *fetchFixture, tls bool) *fetchHTTPOrigin {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), f.git.real, "--exec-path").Output()
	if err != nil {
		t.Fatal(err)
	}
	backend := &cgi.Handler{Path: filepath.Join(strings.TrimSpace(string(out)), "git-http-backend"), Env: []string{
		"GIT_PROJECT_ROOT=" + f.origin.root, "GIT_HTTP_EXPORT_ALL=1", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null",
	}}
	origin := &fetchHTTPOrigin{}
	handler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/git-upload-pack") {
			var input io.Reader = r.Body
			if r.Header.Get("Content-Encoding") == "gzip" {
				reader, err := gzip.NewReader(r.Body)
				if err != nil {
					http.Error(w, err.Error(), http.StatusBadRequest)
					return
				}
				defer reader.Close()
				input = reader
			}
			body, err := io.ReadAll(input)
			if err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			var wants []string
			for _, line := range strings.Split(string(body), "\n") {
				if at := strings.Index(line, "want "); at >= 0 {
					fields := strings.Fields(line[at+5:])
					if len(fields) > 0 && objectFormatOf(fields[0]) != "" {
						wants = append(wants, fields[0])
					}
				}
			}
			if len(wants) > 0 {
				origin.mu.Lock()
				origin.uploads = append(origin.uploads, fetchUpload{auth: r.Header.Get("Authorization"), wants: wants})
				origin.mu.Unlock()
				if !bytes.Contains(body, []byte("filter blob:none")) {
					t.Error("origin observed a fetch without blob:none")
				}
				if origin.hold != nil {
					held := false
					origin.hold.once.Do(func() {
						held = true
						close(origin.hold.started)
					})
					if held {
						select {
						case <-r.Context().Done():
							close(origin.hold.canceled)
						case <-origin.hold.release:
						}
						return
					}
				}
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			r.ContentLength = int64(len(body))
			r.Header.Del("Content-Encoding")
		}
		backend.ServeHTTP(w, r)
	})
	if tls {
		origin.server = httptest.NewTLSServer(handler)
		origin.ca = string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.server.Certificate().Raw}))
	} else {
		origin.server = httptest.NewServer(handler)
	}
	t.Cleanup(origin.server.Close)
	f.r.url = origin.server.URL + "/o/r.git"
	f.r.fileOrigin, f.r.httpOrigin = false, !tls
	return origin
}

func (o *fetchHTTPOrigin) observed() []fetchUpload {
	o.mu.Lock()
	defer o.mu.Unlock()
	return slices.Clone(o.uploads)
}

type fetchConnectProxy struct {
	server *httptest.Server
	mu     sync.Mutex
	auth   []string
}

func newFetchConnectProxy(t *testing.T, target string) *fetchConnectProxy {
	t.Helper()
	p := &fetchConnectProxy{}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != target {
			http.Error(w, "unexpected proxy destination", http.StatusBadGateway)
			return
		}
		auth := r.Header.Get("Proxy-Authorization")
		if auth == "" {
			w.Header().Set("Proxy-Authenticate", `Basic realm="fetch-fixture"`)
			w.WriteHeader(http.StatusProxyAuthRequired)
			return
		}
		p.mu.Lock()
		p.auth = append(p.auth, auth)
		p.mu.Unlock()
		upstream, err := net.Dial("tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		client, buffered, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer client.Close()
		if _, err := io.WriteString(client, "HTTP/1.1 200 Connection Established\r\n\r\n"); err != nil {
			return
		}
		copied := make(chan struct{})
		go func() {
			_, _ = io.Copy(upstream, buffered)
			_ = upstream.Close()
			close(copied)
		}()
		_, _ = io.Copy(client, upstream)
		_ = client.Close()
		_ = upstream.Close()
		<-copied
	}))
	t.Cleanup(p.server.Close)
	return p
}

func proxyAt(host, user, password, ca string) *Proxy {
	address := url.URL{Scheme: "http", User: url.UserPassword(user, password), Host: host}
	return &Proxy{URL: address.String(), CA: ca}
}

func (p *fetchConnectProxy) route(password, ca string) *Proxy {
	return proxyAt(strings.TrimPrefix(p.server.URL, "http://"), "fetch-user", password, ca)
}

func (p *fetchConnectProxy) authorizations() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.auth)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceExactCompatibilitySeparatesCredentialsRoutesAndFormats(t *testing.T) {
	for _, variant := range []string{"token", "proxy-url", "proxy-ca", "nil-proxy", "object-format", "mixed-format", "non-sha"} {
		t.Run(variant, func(t *testing.T) {
			f := newFetchFixture(t, 2)
			tls := variant == "proxy-url" || variant == "proxy-ca"
			origin := serveFetchOrigin(t, f, tls)
			via := []remote{{token: "fetch-token-one"}, {token: "fetch-token-one"}}
			var proxies []*fetchConnectProxy
			if tls {
				proxy := newFetchConnectProxy(t, strings.TrimPrefix(origin.server.URL, "https://"))
				proxies = append(proxies, proxy)
				via[0].proxy = proxy.route("proxy-password-one", origin.ca)
				via[1].proxy = proxy.route("proxy-password-one", origin.ca)
			}
			secondSHAs := []string{f.heads[1]}
			switch variant {
			case "token":
				via[1].token = "fetch-token-two"
			case "proxy-url":
				via[1].proxy = proxies[0].route("proxy-password-two", origin.ca)
			case "proxy-ca":
				via[1].proxy.CA += "\n"
			case "nil-proxy":
				via[1].proxy = proxyAt("127.0.0.1:1", "fetch-user", "unused-proxy-password", "unused-fixture-ca")
			case "object-format":
				secondSHAs = []string{strings.Repeat("a", 64)}
			case "mixed-format":
				secondSHAs = []string{f.heads[1], strings.Repeat("a", 64)}
			case "non-sha":
				secondSHAs = []string{f.heads[1], "not-a-commit"}
			}
			release := HoldFetch(t, f.h, "o/r")
			first := startFetch(t.Context(), f.r, via[0], f.heads[0])
			fetchQueueRecords(t, f.r, 1)
			second := startFetch(t.Context(), f.r, via[1], secondSHAs...)
			var records []*fetchDemand
			if variant == "mixed-format" || variant == "non-sha" {
				fetchBlockedIn(t, "(*repository).fetchMissingSingle", 1)
			} else {
				records = fetchQueueRecords(t, f.r, 2)
			}
			release()
			requireFetched(t, first, true)
			got := testwait.Receive(t, "the incompatible demand's independent result", second)
			if !got.fetched || ((variant == "object-format" || variant == "mixed-format" || variant == "non-sha") != (got.err != nil)) {
				t.Fatalf("incompatible demand: %+v", got)
			}
			calls := fetchCalls(t, f.git)
			if len(calls) != 2 {
				t.Fatalf("incompatible demands shared or retried fetches: %q", calls)
			}
			var firstCall, secondCall []string
			for _, call := range calls {
				if slices.Contains(call[7:], f.heads[0]) {
					firstCall = call
				} else {
					secondCall = call
				}
			}
			requireFetchWants(t, firstCall, f.heads[0])
			requireFetchWants(t, secondCall, secondSHAs...)
			observed := origin.observed()
			firstSeen, secondSeen := false, false
			for _, upload := range observed {
				if slices.Contains(upload.wants, f.heads[0]) {
					firstSeen = true
					if len(upload.wants) != 1 || upload.auth != "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+via[0].token)) {
						t.Fatal("origin received a combined or incorrectly authorized first demand")
					}
				}
				if slices.Contains(upload.wants, f.heads[1]) {
					secondSeen = true
					if slices.Contains(upload.wants, f.heads[0]) || upload.auth != "Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+via[1].token)) {
						t.Fatal("origin received another demand's IDs or authorization")
					}
				}
			}
			if !firstSeen || ((variant == "token" || variant == "proxy-url" || variant == "proxy-ca" || variant == "nil-proxy") && !secondSeen) {
				t.Fatalf("origin did not observe both independent valid demands: %+v", observed)
			}
			for _, proxy := range proxies {
				auths := proxy.authorizations()
				firstAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte("fetch-user:proxy-password-one"))
				secondAuth := firstAuth
				if variant == "proxy-url" {
					secondAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte("fetch-user:proxy-password-two"))
				}
				if !slices.Contains(auths, firstAuth) || !slices.Contains(auths, secondAuth) {
					t.Fatal("the proxy did not observe each demand's exact credential")
				}
				for _, auth := range auths {
					if auth != firstAuth && auth != secondAuth {
						t.Fatal("a fetch used an unexpected proxy credential")
					}
				}
			}
			requireFetchQueueEmpty(t, f.r, records...)
		})
	}
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceIncompatibleGroupsHandOffWithoutLostWakeups(t *testing.T) {
	f := newFetchFixture(t, 2)
	release := HoldFetch(t, f.h, "o/r")
	var calls []<-chan fetchResult
	for i := range 6 {
		via := remote{token: fmt.Sprintf("route-%d", i%3)}
		calls = append(calls, startFetch(t.Context(), f.r, via, f.heads[i]))
		fetchQueueRecords(t, f.r, i+1)
	}
	records := fetchQueueRecords(t, f.r, 6)
	release()
	for _, call := range calls {
		requireFetched(t, call, true)
	}
	got := fetchCalls(t, f.git)
	if len(got) != 3 {
		t.Fatalf("three incompatible groups started %d fetches, want three", len(got))
	}
	for i, call := range got {
		requireFetchWants(t, call, f.heads[i], f.heads[i+3])
	}
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceFailuresRedactEachCallersOwnCredentials(t *testing.T) {
	f := newFetchFixture(t, 2)
	script := fmt.Sprintf(`#!/bin/sh
line=$(printf '%%s\037' "$@")
printf '%%s\n' "$line" >> %s
for arg do
 if [ "$arg" = fetch ]; then
  printf 'fetch-fault %%s %%s %%s\n' "$line" "$GIT_CONFIG_VALUE_0" "$HTTPS_PROXY" >&2
  exit 1
 fi
done
exec %s "$@"
`, shellword.Word(f.git.log), shellword.Word(f.git.real))
	if err := testexec.WriteFile(f.git.script, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	via := []remote{
		{token: "redaction-token-one", proxy: proxyAt("proxy.test:3128", "user", "redaction-password-one", "redaction-ca-one")},
		{token: "redaction-token-two", proxy: proxyAt("proxy.test:3128", "user", "redaction-password-two", "redaction-ca-two")},
	}
	release := HoldFetch(t, f.h, "o/r")
	first := startFetch(t.Context(), f.r, via[0], f.heads[0])
	fetchQueueRecords(t, f.r, 1)
	second := startFetch(t.Context(), f.r, via[1], f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	release()
	for i, call := range []<-chan fetchResult{first, second} {
		got := testwait.Receive(t, "the caller's own redacted Git failure", call)
		if !got.fetched || got.err == nil || !strings.Contains(got.err.Error(), "fetch-fault") ||
			!strings.Contains(got.err.Error(), "[redacted]") || !strings.Contains(got.err.Error(), f.heads[i]) ||
			strings.Contains(got.err.Error(), f.heads[1-i]) {
			t.Fatalf("caller %d inherited the wrong failure: %+v", i, got)
		}
		for _, route := range via {
			for _, secret := range []string{route.token, route.proxy.password(), base64.StdEncoding.EncodeToString([]byte("x-access-token:" + route.token))} {
				if strings.Contains(got.err.Error(), secret) {
					t.Fatal("fetch error exposed a credential")
				}
			}
		}
	}
	raw, err := os.ReadFile(f.git.log)
	if err != nil {
		t.Fatal(err)
	}
	for _, route := range via {
		if bytes.Contains(raw, []byte(route.token)) || bytes.Contains(raw, []byte(route.proxy.URL)) || bytes.Contains(raw, []byte(route.proxy.password())) {
			t.Fatal("Git argv exposed a fetch or proxy credential")
		}
	}
	if calls := fetchCalls(t, f.git); len(calls) != 2 {
		t.Fatalf("independent single-demand failures retried: %q", calls)
	}
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceFailedUnionAndExactFallbackKeepWorkedUnits(t *testing.T) {
	f := newFetchFixture(t, 2)
	script := fmt.Sprintf(`#!/bin/sh
line=$(printf '%%s\037' "$@")
printf '%%s\n' "$line" >> %s
fetch= after= count=0
for arg do
 [ "$arg" = fetch ] && fetch=yes
 if [ "$after" = yes ]; then count=$((count + 1)); fi
 [ "$arg" = origin ] && after=yes
done
if [ "$fetch" = yes ] && [ "$count" -gt 1 ]; then
 printf 'combined-only-fault\n' >&2
 exit 1
fi
exec %s "$@"
`, shellword.Word(f.git.log), shellword.Word(f.git.real))
	if err := testexec.WriteFile(f.git.script, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	before := f.r.work.Load()
	release := HoldFetch(t, f.h, "o/r")
	valid, invalid := make(chan error, 1), make(chan error, 1)
	go func() { valid <- f.r.prepare(t.Context(), remote{}, []string{f.heads[0]}) }()
	fetchQueueRecords(t, f.r, 1)
	go func() { invalid <- f.r.prepare(t.Context(), remote{}, []string{strings.Repeat("3", 40)}) }()
	records := fetchQueueRecords(t, f.r, 2)
	release()
	if err := testwait.Receive(t, "the valid caller's fallback", valid); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the invalid caller's fallback", invalid); err == nil {
		t.Fatal("unserved SHA unexpectedly succeeded")
	}
	if delta := f.r.work.Load() - before; delta != 4 {
		t.Fatalf("failed union and two exact fetches counted %d worked units, want four", delta)
	}
	if calls := fetchCalls(t, f.git); len(calls) != 3 {
		t.Fatalf("failed union did not make two exact fallbacks: %q", calls)
	}
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceEmptyInitializationBypassesTheQueue(t *testing.T) {
	f := newFetchFixture(t, 2)
	gate := holdFetchGit(t, f.git)
	owner := startFetch(t.Context(), f.r, remote{}, f.heads[0])
	gate.next(t)
	empty := startFetch(t.Context(), f.r, remote{})
	fetchBlockedIn(t, "(*repository).fetchMissingSingle", 1)
	records := fetchQueueRecords(t, f.r, 1)
	gate.open(t)
	requireFetched(t, owner, true)
	requireFetched(t, empty, false)
	requireFetched(t, startFetch(t.Context(), f.r, remote{}, "", ""), false)
	if calls := fetchCalls(t, f.git); len(calls) != 1 {
		t.Fatalf("empty initialization started a fetch: %q", calls)
	}
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceCanceledNextWaiterPassesTheTurn(t *testing.T) {
	f := newFetchFixture(t, 2)
	gate := holdFetchGit(t, f.git)
	owner := startFetch(t.Context(), f.r, remote{token: "active-route"}, f.heads[0])
	gate.next(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	departing := startFetch(ctx, f.r, remote{token: "next-route"}, f.heads[1])
	fetchQueueRecords(t, f.r, 2)
	survivor := startFetch(t.Context(), f.r, remote{token: "next-route"}, f.heads[2])
	records := fetchQueueRecords(t, f.r, 3)
	f.r.fetchQueueMu.Lock()
	cancel()
	gate.release(t)
	f.r.fetchQueueMu.Unlock()
	requireFetched(t, owner, true)
	gate.next(t)
	canceled := testwait.Receive(t, "the canceled next waiter without stranding its successor", departing)
	if canceled.fetched || !errors.Is(canceled.err, context.Canceled) {
		t.Fatalf("departing waiter: %+v", canceled)
	}
	gate.open(t)
	requireFetched(t, survivor, true)
	calls := fetchCalls(t, f.git)
	if len(calls) != 2 {
		t.Fatalf("canceled handoff started unexpected fetches: %q", calls)
	}
	requireFetchWants(t, calls[0], f.heads[0])
	requireFetchWants(t, calls[1], f.heads[2])
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceDiskPressureStartsOnlyExistingMaintenance(t *testing.T) {
	f := newFetchFixture(t, 2)
	budget := storeBudget
	storeBudget = 1
	t.Cleanup(func() { storeBudget = budget })
	planted := filepath.Join(f.r.store(), "pressure-fixture")
	if err := os.WriteFile(planted, []byte("over budget"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.r.gitSpace = func() error { return errGitDiskPressure }
	release := HoldFetch(t, f.h, "o/r")
	first := startFetch(t.Context(), f.r, remote{}, f.heads[0])
	second := startFetch(t.Context(), f.r, remote{}, f.heads[1])
	records := fetchQueueRecords(t, f.r, 2)
	release()
	for _, call := range []<-chan fetchResult{first, second} {
		got := testwait.Receive(t, "the repository disk-pressure refusal", call)
		if got.fetched || !errors.Is(got.err, errGitDiskPressure) {
			t.Fatalf("pressure result: %+v", got)
		}
	}
	WaitMaintenance(f.h)
	if _, err := os.Stat(planted); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("existing pressure maintenance did not remove the over-budget store: %v", err)
	}
	stats, _ := Stats(f.h, "o/r")
	if len(stats.Maintenance) != 1 || !stats.Maintenance[0].DroppedStore || stats.Maintenance[0].Error != "" {
		t.Fatalf("pressure maintenance: %+v", stats.Maintenance)
	}
	if calls := fetchCalls(t, f.git); len(calls) != 0 {
		t.Fatalf("pressure maintenance retried a demand: %q", calls)
	}
	requireFetchQueueEmpty(t, f.r, records...)
}

//nolint:paralleltest // t.Setenv changes the process-wide Git executable lookup.
func TestFetchCoalesceSHA256UsesTheActualCloneFormat(t *testing.T) {
	git := newStandInGit(t)
	o := newArgvOrigin(t, git.real)
	if err := os.RemoveAll(o.dir()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(o.dir(), 0o700); err != nil {
		t.Fatal(err)
	}
	o.git(t, "", "init", "--bare", "--quiet", "--object-format=sha256")
	o.git(t, "", "config", "uploadpack.allowFilter", "true")
	o.git(t, "", "config", "uploadpack.allowAnySHA1InWant", "true")
	base := o.commit(t, "base", map[string]string{"base.txt": "base\n"}, nil)
	firstSHA := o.commit(t, "first", map[string]string{"first.txt": "first\n"}, []string{base})
	secondSHA := o.commit(t, "second", map[string]string{"second.txt": "second\n"}, []string{base})
	h := newHandler(t.TempDir(), o.url(), 2, false)
	r, err := h.repository("o/r")
	if err != nil {
		t.Fatal(err)
	}
	if err := r.prepare(t.Context(), remote{}, []string{base}); err != nil {
		t.Fatal(err)
	}
	git.plant(t)
	release := HoldFetch(t, h, "o/r")
	first := startFetch(t.Context(), r, remote{}, firstSHA)
	second := startFetch(t.Context(), r, remote{}, secondSHA)
	records := fetchQueueRecords(t, r, 2)
	release()
	requireFetched(t, first, true)
	requireFetched(t, second, true)
	if r.objectFormat() != "sha256" {
		t.Fatalf("selected clone has object format %q, want sha256", r.objectFormat())
	}
	calls := fetchCalls(t, git)
	if len(calls) != 1 {
		t.Fatalf("SHA-256 demands did not share one finite fetch: %q", calls)
	}
	requireFetchWants(t, calls[0], firstSHA, secondSHA)
	requireFetchQueueEmpty(t, r, records...)
}
