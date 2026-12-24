package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"flag"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"
)

func TestCIRequestedAWithheldHeadsCompletionWaitHoldsNoWebhookSlot(t *testing.T) {
	t.Parallel()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(http.StatusOK) }))
	t.Cleanup(listener.Close)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	logs := map[string]*crJSONL{}
	for _, name := range []string{"requests", "history", "arrivals", "webhooks"} {
		if logs[name], err = crCreateJSONL(filepath.Join(dir, name+".jsonl")); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = logs[name].close() })
	}
	fake := newCrFake(&key.PublicKey, 0, logs["requests"], logs["history"])
	in := crInputs{CheckRuns: 1, CheckSuites: 1, WithheldCompleteAfter: 5 * time.Second}
	start := time.Now().Add(50 * time.Millisecond)
	var plan []crPlannedHead
	for k := range 3 {
		plan = append(plan, crPlannedHead{at: start.Add(time.Duration(k) * 100 * time.Millisecond), kind: crKindPrepared, number: 900 + k})
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := crDrive(ctx, fake, listener.URL, "secret", in, plan, 1, time.Second, logs["arrivals"], logs["webhooks"]); err != nil {
		t.Fatalf("one webhook slot, three withheld heads 100 ms apart, each completing 5 s after its webhook: %v", err)
	}
	if got := logs["arrivals"].count(); got != 3 {
		t.Fatalf("the driver recorded %d arrivals, want 3", got)
	}
}

func TestCIRequestedTheFakesPagingRefusalNamesItsHead(t *testing.T) {
	t.Parallel()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	requests, err := crCreateJSONL(filepath.Join(dir, "github-requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	history, err := crCreateJSONL(filepath.Join(dir, "github-heads.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	fake := newCrFake(&key.PublicKey, 0, requests, history)
	const n = 42
	sha, now := crHeadSHA(n), time.Now().UTC()
	fake.register(crNewHead(crKindSettled, n, sha, crShape{Runs: 1, Suites: 1}, now), now)
	fake.tokens["ghs_fixture"] = crToken{expires: now.Add(time.Hour), perms: map[string]string{"checks": "read"}}
	req := httptest.NewRequest(http.MethodGet, "/repos/"+crOwner+"/"+crRepo+"/commits/"+sha+"/check-runs?page=0", nil)
	req.Header.Set("Authorization", "token ghs_fixture")
	fake.ServeHTTP(httptest.NewRecorder(), req)
	for _, f := range []*crJSONL{requests, history} {
		if err := f.close(); err != nil {
			t.Fatal(err)
		}
	}
	calls, err := crReadJSONL[crGitHubRequest](filepath.Join(dir, "github-requests.jsonl"))
	if err != nil {
		t.Fatal(err)
	}
	if len(calls) != 1 || calls[0].Status != http.StatusUnprocessableEntity || calls[0].SHA != sha {
		t.Fatalf("the fake logged %+v; want one 422 that names head %s", calls, sha)
	}
	if why := crFaults(nil, nil, true, nil, calls, now.Add(time.Hour)).exclusions(crFixtureKey(n), time.Time{}); len(why) == 0 {
		t.Errorf("the paging 422 of head %s excludes none of its requests from the census", sha)
	}
}

func TestCIRequestedCohortSizesNearTheIntLimitAreRefusedNotWrapped(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name           string
		empty, failing int
		refused        bool
	}{
		{"v28's cohorts", 32, 32, false},
		{"an empty cohort at the int limit", math.MaxInt, 1, true},
		{"a failing cohort at the int limit", 1, math.MaxInt, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var in crInputs
			fs := flag.NewFlagSet("ci-requested", flag.ContinueOnError)
			in.register(fs)
			if err := fs.Parse(nil); err != nil {
				t.Fatal(err)
			}
			in.EmptySeededHeads, in.FailingSeededHeads = row.empty, row.failing
			if err := in.check(); (err != nil) != row.refused {
				t.Errorf("check() with %d empty and %d failing seeded heads of %d unread = %v; refused %t", row.empty, row.failing, in.UnreadHeads, err, row.refused)
			}
		})
	}
	in := crInputs{UnreadHeads: 10, StampedHeads: 5, PreparedHeads: 1, EmptySeededHeads: 1, FailingSeededHeads: math.MaxInt}
	if got := in.seededKind(5); got != crKindFailing {
		t.Errorf("seeded row 5 with 1 empty and %d failing seeded heads is %s, want %s", in.FailingSeededHeads, got, crKindFailing)
	}
}

func TestCIRequestedATinyPushedRateArrivesOnceInItsWorkload(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		rate   float64
		length time.Duration
		want   time.Duration
	}{
		{"v28's verify rate", 3780, 2 * time.Hour, 952_380_952 * time.Nanosecond},
		{"a rate whose interval is past time.Duration's range", 1e-7, 30 * time.Minute, 30 * time.Minute},
		{"a rate whose interval is longer than the workload", 1, 30 * time.Minute, 30 * time.Minute},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			if got := crArrivalInterval(row.rate, row.length); got != row.want {
				t.Errorf("crArrivalInterval(%v an hour, %s workload) = %s, want %s", row.rate, row.length, got, row.want)
			}
		})
	}
}
