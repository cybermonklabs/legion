package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"reflect"
	"runtime/debug"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/pprof/profile"
	"github.com/gorilla/websocket"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestAForeignRunsMetaHoldsNoTokenOrPassword(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	isolatePG(t)
	const agent, listener, password, natsToken = "agent-token-7f3a", "listener-token-9c1e", "url-password-51d2", "nats-token-4b2e"
	agentFile, listenerFile := credentialFileAt(t, "dispatch-token", agent+"\n"), credentialFileAt(t, "listener-token", listener+"\n")
	pg, pgRecorded := "postgres://127.0.0.1:1/dispatch?sslmode=disable", "postgres://127.0.0.1:1/dispatch"
	foreignPG := func(pg string) []string {
		return []string{"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile, "-pg", pg}
	}
	recordedPG := func(pg string) []string {
		return []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-pg=" + pg, "-token-file=" + agentFile}
	}
	for _, c := range []struct {
		args, want []string
		secrets    []string
	}{
		{
			args: []string{"-allow-foreign", "-token-file", agentFile, "--listener-token-file=" + listenerFile, "-name", "-token", "-pg", pg},
			want: []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-name=-token", "-pg=" + pgRecorded, "-token-file=" + agentFile},
		},
		{
			args: []string{
				"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile,
				"-url", "http://agent:" + password + "@127.0.0.1:1", "-listener", "http://agent:" + password + "@127.0.0.1:2",
				"-nats", "nats://loadgen:" + password + "@127.0.0.1:3", "-nats-mon", "http://monitor:" + password + "@127.0.0.1:4",
				"-pprof", "http://pprof:" + password + "@127.0.0.1:5",
				"-pg", "postgres://postgres:" + password + "@127.0.0.1:1/dispatch?sslmode=disable&password=" + password,
			},
			want: []string{
				"-allow-foreign=true", "-listener=http://127.0.0.1:2", "-listener-token-file=" + listenerFile,
				"-nats=nats://127.0.0.1:3", "-nats-mon=http://127.0.0.1:4", "-pg=" + pgRecorded,
				"-pprof=http://127.0.0.1:5", "-token-file=" + agentFile, "-url=http://127.0.0.1:1",
			},
		},
		{
			args: []string{"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile, "-nats", "nats://" + natsToken + "@127.0.0.1:3"},
			want: []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-nats=nats://127.0.0.1:3", "-token-file=" + agentFile},
		},
		{
			args: []string{
				"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile,
				"-nats", "nats://" + natsToken + "@127.0.0.1:3,nats://loadgen:" + password + "@127.0.0.1:6",
				"-pg", "postgres://postgres:" + password + "@127.0.0.1:1,127.0.0.1:2/dispatch?sslmode=disable",
			},
			want: []string{
				"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-nats=nats://127.0.0.1:3,nats://127.0.0.1:6",
				"-pg=postgres://127.0.0.1:1,127.0.0.1:2/dispatch", "-token-file=" + agentFile,
			},
		},
		{
			args:    foreignPG("postgres://u:58302917406,zx-9k@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"58302917406", "zx-9k"},
		},
		{
			args:    foreignPG("postgres://h/db?password=Qx7-vv,wk3-tt"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"Qx7-vv", "wk3-tt"},
		},
		{
			args:    foreignPG("postgres://u:zq7-vk3:63019458277,mn5-jd@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"zq7-vk3", "63019458277", "mn5-jd"},
		},
		{
			args:    foreignPG("postgres://u:#hush-6rw3@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"hush-6rw3"},
		},
		{
			args:    foreignPG("postgres://postgres:?Hunter2-vq8z@h:5432/dispatch"),
			want:    recordedPG("postgres://h:5432/dispatch"),
			secrets: []string{"Hunter2-vq8z"},
		},
		{
			args:    foreignPG("postgres://u:74120596338#vr4-mq7@h/db"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"74120596338", "vr4-mq7"},
		},
		{
			args:    foreignPG("postgres://h/db?sslmode=disable&password=ws4-kd9;jt6-pb"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"ws4-kd9", "jt6-pb"},
		},
		{
			args:    foreignPG("postgres://h/db?password=rn2-hq5#tb8-xw"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"rn2-hq5", "tb8-xw"},
		},
		{
			args:    foreignPG("postgres://h/db?sslpassword=keypass-m4vq"),
			want:    recordedPG("postgres://h:5432/db"),
			secrets: []string{"keypass-m4vq"},
		},
	} {
		fs := flag.NewFlagSet("run", flag.ContinueOnError)
		var ef endpointFlags
		ef.register(fs)
		name := fs.String("name", "", "")
		if err := fs.Parse(c.args); err != nil {
			t.Fatal(err)
		}
		if ef.tokenFile != agentFile || ef.listenerTokenFile != listenerFile || !ef.allowForeign {
			t.Fatalf("%q parsed to token file %q, listener token file %q: the test does not pass the tokens", c.args, ef.tokenFile, ef.listenerTokenFile)
		}
		var logged logtest.Buffer
		cfg := runConfig{
			name: *name, allowForeign: true, boxBusyBefore: 0, args: recordedArgs(fs),
			ep: endpoints{pg: ef.pg, token: agent, listenerToken: listener, pids: map[string]int{}},
		}
		meta, err := json.Marshal(collectMeta(context.Background(), cfg, log.New(&logged, "", 0)))
		if err != nil {
			t.Fatal(err)
		}
		for _, secret := range append([]string{agent, listener, password, natsToken}, c.secrets...) {
			if strings.Contains(string(meta), secret) || strings.Contains(logged.String(), secret) {
				t.Errorf("%q: meta.json or the log holds %q, a token or a password:\n%s\n%s", c.args, secret, meta, logged.String())
				break
			}
		}
		if !slices.Equal(cfg.args, c.want) {
			t.Errorf("%q recorded as %q, want %q", c.args, cfg.args, c.want)
		}
	}
}

func TestMetaRecordsTheLoopListenersWithoutCredentials(t *testing.T) {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.String("loop-listeners", "", "")
	if err := fs.Parse([]string{"-loop-listeners", "http://agent:listener-password-4f1c@127.0.0.1:1, http://127.0.0.1:2"}); err != nil {
		t.Fatal(err)
	}
	got := recordedArgs(fs)
	want := []string{"-loop-listeners=http://127.0.0.1:1,http://127.0.0.1:2"}
	if !slices.Equal(got, want) {
		t.Fatalf("recorded %q, want %q", got, want)
	}
}

const specLoopRouteMixName = "routes-spec-loop-2026-11-03.txt"

func loopTestSeedProposals() []loopSeedProposal {
	return []loopSeedProposal{
		{
			Index: 0, Name: "alpha", Key: "LOOP-1", LiveInDriver: true, IDs: 300,
			Parts: []loopSeedPart{
				{Index: 0, ArtifactID: "part-a0", Slug: "part-001.md"},
				{Index: 1, ArtifactID: "part-a1", Slug: "part-002.md"},
			},
			LastPart:    1,
			SpareQuotes: []string{loopSpareRow(0, 0), loopSpareRow(0, 1), loopSpareRow(0, 2)},
			ReviewPages: []loopSeedPage{
				{Index: 0, ArtifactID: "page-a0", Bytes: loopPageMedian},
				{Index: 1, ArtifactID: "page-a1", Bytes: loopPageMean},
			},
			ReviewIndex:     "index-a",
			OpenThreads:     []string{"open-a0", "open-a1"},
			ResolvedThreads: []string{"done-a0", "done-a1"},
		},
		{
			Index: 1, Name: "beta", Key: "LOOP-2", IDs: 100,
			Parts:           []loopSeedPart{{Index: 0, ArtifactID: "part-b0", Slug: "part-001.md"}},
			LastPart:        0,
			SpareQuotes:     []string{loopSpareRow(1, 0)},
			OpenThreads:     []string{"open-b0"},
			ResolvedThreads: []string{"done-b0"},
		},
		{Index: 2, Name: "gamma", Key: "LOOP-3", LastPart: -1},
	}
}

func loopTestSeed(t *testing.T) *loopSeed {
	t.Helper()
	ls := &loopSeed{
		Plan: "loopseed.plan.json", PlanID: strings.Repeat("ab", 32) + ".7", Project: "LOOP",
		ThreadsPerProposal: loopThreadSample,
		SearchTerms:        []string{"alpha", "beta", "gamma"},
		StatusTerms:        loopStatusNames[:],
		Proposals:          loopTestSeedProposals(),
	}
	if dropped := ls.prepare(); dropped != 0 {
		t.Fatalf("prepare dropped %d proposals of a seed whose proposals all have a key", dropped)
	}
	return ls
}

func twoPopulationStep(t *testing.T, sf seedFile, ls *loopSeed) (*step, runConfig) {
	t.Helper()
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopMix, err := parseEventMix(loopEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopRoutes, err := loadRouteMix(specLoopRouteMixName)
	if err != nil {
		t.Fatal(err)
	}
	baselineRoutes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{
		bothSeeds: true, seedPath: "/loadtest/seed.json", loopSeedPath: "/loadtest/loopseed.seed.json", loop: ls,
		sessions: 4, events: 40, requests: 100, baselineEvents: 4, baselineRequests: 60,
		warmup: 10 * time.Second, duration: 30 * time.Second,
		mix: mix, loopMix: loopMix, routes: loopRoutes, baselineRoutes: baselineRoutes,
		human: 0.1, rngSeed: 5,
	}
	st := newStep(cfg, sf, log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Time{})
	return st, cfg
}

// TestLoopOnlyStepDrawsLoopEventMix: a step whose only population is the loop's, and which names
// -loop-event-mix, sends the writes of that mix, the one runLoad checked against the loop seed,
// and none of -event-mix's: every write it plans is a kind -loop-event-mix draws, and it plans
// each of them.
func TestLoopOnlyStepDrawsLoopEventMix(t *testing.T) {
	t.Parallel()
	ls := loopTestSeed(t)
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopMix, err := parseEventMix(loopEventMix)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix(specLoopRouteMixName)
	if err != nil {
		t.Fatal(err)
	}
	cfg := runConfig{sessions: 4, events: 40, requests: 100, warmup: time.Second, duration: 30 * time.Second,
		mix: mix, loopMix: loopMix, routes: routes, human: 0.1, rngSeed: 1, loop: ls, loopSeedPath: "/loadtest/loopseed.seed.json"}
	st := newStep(cfg, ls.seedFile(), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Time{})
	if len(st.pops) != 1 || st.pops[0].loop == nil {
		t.Fatalf("the step drives %d populations, want the loop's alone", len(st.pops))
	}
	kinds := map[string]int{}
	st.planWrites(st.pops[0], func(p eventPlan, in bool) {
		if in {
			kinds[p.kind]++
		}
	})
	for kind, n := range kinds {
		if loopMix.Weights[kind] <= 0 {
			t.Fatalf("the loop-only step planned %d %s writes: it drew -event-mix %s, not -loop-event-mix %s (planned %v)",
				n, kind, mix.Name, loopMix.Name, kinds)
		}
	}
	for kind, w := range loopMix.Weights {
		if w > 0 && kinds[kind] == 0 {
			t.Fatalf("the loop-only step planned no %s write of -loop-event-mix %s (planned %v)", kind, loopMix.Name, kinds)
		}
	}
}

// TestSummaryConfigRecordsTheMixTheStepDrew: summary.json's config.event_mix is the mix the step's
// writes were drawn with. A step whose only population is the loop's, and which names
// -loop-event-mix, records that mix, not -event-mix; a step of seed.json alone records
// -event-mix; and a step that drives both records the baseline's, -event-mix, each population's
// own being under populations.
func TestSummaryConfigRecordsTheMixTheStepDrew(t *testing.T) {
	t.Parallel()
	sf, ls := planFixtureSeed(8), loopTestSeed(t)
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopMix, err := parseEventMix(loopEventMix)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix(specLoopRouteMixName)
	if err != nil {
		t.Fatal(err)
	}
	both, _ := twoPopulationStep(t, sf, ls)
	for _, c := range []struct {
		name string
		st   *step
		want string
	}{
		{name: "the loop seed alone, naming -loop-event-mix", want: loopEventMix,
			st: newStep(runConfig{sessions: 4, events: 40, requests: 100, warmup: time.Second, duration: 10 * time.Second,
				mix: mix, loopMix: loopMix, routes: routes, human: 0.1, rngSeed: 1, loop: ls, loopSeedPath: "/loadtest/loopseed.seed.json"},
				ls.seedFile(), log.New(io.Discard, "", 0), 0)},
		{name: "seed.json alone", want: defaultEventMix,
			st: newStep(runConfig{sessions: 4, events: 40, requests: 100, warmup: time.Second, duration: 10 * time.Second,
				mix: mix, loopMix: mix, routes: routes, human: 0.1, rngSeed: 1, seedPath: "/loadtest/seed.json"},
				sf, log.New(io.Discard, "", 0), 0)},
		{name: "both seeds", want: defaultEventMix, st: both},
	} {
		b, err := json.Marshal(c.st.summaryConfig())
		if err != nil {
			t.Fatal(err)
		}
		recorded := `"event_mix":{"name":"` + c.want + `"`
		if drew := c.st.pops[0].mix.Name; drew != c.want || !strings.Contains(string(b), recorded) {
			t.Errorf("%s: the step's first population drew %q and its config is %s; want both to name %q", c.name, drew, b, c.want)
		}
	}
}

// TestStartAccessProbeGivesTheProbeATimeout: the access probe is built with a nil client, so it has
// newProbe's own timeout rather than a client that never times out and could hold the step open on
// one unanswered read. Seen failing first: the hook passed &http.Client{}, with no timeout.
func TestStartAccessProbeGivesTheProbeATimeout(t *testing.T) {
	t.Parallel()
	st := &step{
		cfg: runConfig{probe: string(probeModeOne), ep: endpoints{dispatch: "http://127.0.0.1:0"}, out: t.TempDir()},
		lg:  newLogger("test"),
		mix: &mixRun{setup: &mixSetup{}},
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	p := st.startAccessProbe(ctx)
	if p == nil {
		t.Fatal("startAccessProbe returned no probe for a -probe run")
	}
	if p.client.Timeout != 30*time.Second {
		t.Errorf("the probe's client timeout is %s, want newProbe's 30s default (a nil client)", p.client.Timeout)
	}
}

// TestMinuteFailuresCountsEachRequestInTheMinuteItBegan: over a window of two and a half minutes,
// each request and in-window event write counts in the minute it began in, a 5xx answer as a 5xx, a
// reset connection as a reset, a refused connect as aborted, and an answer of any other status as
// neither; a write outside the window counts nowhere, and a request begun a moment after the
// window's end counts in its last, shorter minute.
func TestMinuteFailuresCountsEachRequestInTheMinuteItBegan(t *testing.T) {
	t.Parallel()
	ws := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	we := ws.Add(150 * time.Second)
	at := func(d time.Duration) int64 { return ws.Add(d).UnixNano() }
	reqs := []reqRec{
		{at: at(5 * time.Second), status: 200},
		{at: at(10 * time.Second), status: 429},
		{at: at(70 * time.Second), status: 503},
		{at: at(71 * time.Second), transport: true, connFailure: connReset},
		{at: at(130 * time.Second), transport: true, connFailure: connectRefused},
		{at: at(151 * time.Second), status: 500},
	}
	writes := []writeRec{
		{Sent: at(20 * time.Second), Status: 502, InWindow: true},
		{Sent: at(80 * time.Second), TransportErr: "EOF", ConnFailure: connReset, InWindow: true},
		{Sent: at(90 * time.Second), Status: 500},
	}
	got := minuteFailuresOf(ws, we, reqs, writes)
	want := []minuteFailures{
		{Minute: ws, Requests: 3, FiveXX: 1},
		{Minute: ws.Add(time.Minute), Requests: 3, FiveXX: 1, Resets: 2},
		{Minute: ws.Add(2 * time.Minute), Requests: 2, FiveXX: 1, Aborted: 1},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("minutes:\n got %+v\nwant %+v", got, want)
	}
}

func TestTheSummaryGivesTheLastRequestTheServerAnswered(t *testing.T) {
	t.Parallel()
	type requestCounts struct{ sent, answered, recorded, latencies, reset, refused int }
	countsOf := func(sum requestsSummary) requestCounts {
		return requestCounts{
			sent: sum.Sent, answered: sum.Answered, recorded: sum.Routes["POST /api/v1/issues"].Count, latencies: sum.LatencyMs.N,
			reset: sum.Refusals.ConnectionFailures[connReset], refused: sum.Refusals.ConnectionFailures[connectRefused],
		}
	}
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now().UTC()
		mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
		entry := &mixEntry{Name: "POST /api/v1/issues", Method: http.MethodPost, Route: "/api/v1/issues", Kind: kindWrite}
		sendWith := func(load *requestLoad, rt apiTestTransport) {
			a := &api{base: "http://dispatch.example", token: "tok", client: &http.Client{Transport: rt}}
			mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodPost, path: "/api/v1/issues"}, true, load)
		}
		summarized := func(t *testing.T, load *requestLoad) (requestsSummary, *time.Time, string) {
			t.Helper()
			sum := summarizeRequests(load.recs.snapshot(), load.sends.snapshot(), 0, nil, 1, 120)
			b, err := json.Marshal(sum)
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				LastSent *time.Time `json:"last_sent"`
			}
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			return sum, got.LastSent, string(b)
		}

		load := &requestLoad{recs: newCollector[reqRec](8)}
		sendWith(load, func(r *http.Request) (*http.Response, error) {
			time.Sleep(2 * time.Second)
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{})
			}
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
		})
		first := load.recs.snapshot()
		if len(first) != 1 || first[0].at != t0.UnixNano() {
			t.Fatalf("first record start = %v, want %d", first, t0.UnixNano())
		}
		if _, got, _ := summarized(t, load); got == nil || !got.Equal(t0.Add(2*time.Second)) {
			t.Errorf("after answered write at +2s (started at +0s), requests.last_sent = %v, want %s", got, t0.Add(2*time.Second).Format(time.RFC3339Nano))
		}

		time.Sleep(3 * time.Second)
		sendWith(load, func(r *http.Request) (*http.Response, error) {
			time.Sleep(time.Second)
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{})
			}
			return nil, io.ErrUnexpectedEOF
		})
		time.Sleep(4 * time.Second)
		sendWith(load, func(r *http.Request) (*http.Response, error) {
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{Err: errors.New("broken pipe")})
			}
			return nil, errors.New("broken pipe")
		})
		time.Sleep(time.Second)
		mr.send(t.Context(), refusedTestDial(), mixRequest{entry: entry, method: http.MethodPost, path: "/api/v1/issues"}, true, load)
		sum, _, _ := summarized(t, load)
		if got, want := countsOf(sum), (requestCounts{sent: 2, answered: 1, recorded: 4, latencies: 4, reset: 2, refused: 1}); got != want {
			t.Errorf("an answered write, a written-but-reset write, a failed write and a refused dial summarize as %+v, want %+v", got, want)
		}

		load.recs.add(reqRec{route: "GET /ws/live", status: http.StatusSwitchingProtocols, at: t0.Add(20 * time.Second).UnixNano()})
		want := t0.Add(6 * time.Second)
		if _, got, _ := summarized(t, load); got == nil || !got.Equal(want) {
			t.Errorf("after written-but-unanswered at +6s, unsent at +10s/+11s, and websocket open at +20s, requests.last_sent = %v, want %s", got, want.Format(time.RFC3339Nano))
		}

		unsent := &requestLoad{recs: newCollector[reqRec](4)}
		sendWith(unsent, func(r *http.Request) (*http.Response, error) {
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{Err: errors.New("broken pipe")})
			}
			return nil, errors.New("broken pipe")
		})
		mr.send(t.Context(), refusedTestDial(), mixRequest{entry: entry, method: http.MethodPost, path: "/api/v1/issues"}, true, unsent)
		sum, _, raw := summarized(t, unsent)
		if strings.Contains(raw, `"last_sent"`) {
			t.Errorf("a run that wrote no request gives a last send: %s", raw)
		}
		if got, want := countsOf(sum), (requestCounts{recorded: 2, latencies: 2, reset: 1, refused: 1}); got != want {
			t.Errorf("a failed write and a refused dial summarize as %+v, want no send and both outcomes kept, %+v", got, want)
		}

		retried := &requestLoad{recs: newCollector[reqRec](1)}
		sendWith(retried, func(r *http.Request) (*http.Response, error) {
			tr := httptrace.ContextClientTrace(r.Context())
			tr.WroteRequest(httptrace.WroteRequestInfo{})
			time.Sleep(time.Second)
			tr.WroteRequest(httptrace.WroteRequestInfo{})
			time.Sleep(time.Second)
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
		})
		sum, last, _ := summarized(t, retried)
		if sum.Sent != 1 || last == nil || !last.Equal(t0.Add(12*time.Second)) {
			t.Errorf("two successful writes of one logical call summarize %+v with last send %v, want one send at +12s", sum, last)
		}
	})

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		if r.URL.Path == "/reset" {
			if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
				_ = conn.Close()
			}
			return
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()
	mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
	entry := &mixEntry{Name: "POST /api/v1/issues", Method: http.MethodPost, Route: "/api/v1/issues", Kind: kindWrite}
	a := newAPI(srv.URL, "tok", 4)
	load := &requestLoad{recs: newCollector[reqRec](4)}
	mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodPost, path: "/ok"}, true, load)
	beforeReset := time.Unix(0, time.Now().UnixNano()).UTC()
	mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodPost, path: "/reset"}, true, load)
	afterReset := time.Unix(0, time.Now().UnixNano()).UTC()
	mr.send(t.Context(), refusedTestDial(), mixRequest{entry: entry, method: http.MethodPost, path: "/refused"}, true, load)
	snap := load.recs.snapshot()
	if len(snap) != 3 || snap[0].status != http.StatusCreated || snap[1].status != 0 || snap[1].connFailure != connReset ||
		snap[2].connFailure != connectRefused {
		t.Fatalf("real transport records = %+v, want answered, written-but-reset and refused", snap)
	}
	sent := load.sends.snapshot()
	sum := summarizeRequests(snap, sent, 0, nil, 1, 120)
	if sum.LastSent == nil || sum.LastSent.UnixNano() != sent.latest || sum.LastSent.Before(beforeReset) || sum.LastSent.After(afterReset) {
		t.Errorf("real transport requests.last_sent = %v, want the reset request's write in [%s, %s]", sum.LastSent, beforeReset.Format(time.RFC3339Nano), afterReset.Format(time.RFC3339Nano))
	}
	if got, want := countsOf(sum), (requestCounts{sent: 2, answered: 1, recorded: 3, latencies: 3, reset: 1, refused: 1}); got != want {
		t.Errorf("real transport answered, written-but-reset and refused requests summarize as %+v, want %+v", got, want)
	}
}

func TestRunRecordsTheHarnessCommitApartFromDispatch(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOADTEST_ROOT", root)
	t.Setenv("LOADTEST_SERVER_CPUS", "0")
	t.Setenv("LOADTEST_SERVER_CPU_COUNT", "1")
	isolatePG(t)
	const token = "fixture-token"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if websocket.IsWebSocketUpgrade(r) {
			conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		if r.URL.Path == "/api/v1/dashboard/builds" {
			http.NotFound(w, r)
			return
		}
		if r.URL.Path != "/api/v1/projects" && r.Header.Get("Authorization") != "Bearer "+token {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		_, _ = io.WriteString(w, `[]`)
	}))
	defer srv.Close()
	seed, err := json.Marshal(planFixtureSeed(1))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "seed.json"), seed, 0o600); err != nil {
		t.Fatal(err)
	}
	tokenFile := credentialFileAt(t, "token", token)
	out := filepath.Join(root, "step")
	err = runLoad([]string{
		"-allow-foreign", "-url", srv.URL, "-listener", srv.URL,
		"-nats", "nats://127.0.0.1:1", "-nats-mon", srv.URL, "-pprof", srv.URL,
		"-pg", "postgres://127.0.0.1:1/none?sslmode=disable&connect_timeout=1",
		"-token-file", tokenFile, "-listener-token-file", tokenFile,
		"-events", "0", "-sessions", "1", "-requests", "0", "-out", out,
		"-build-commit", "dispatch-revision", "-harness-commit", "loadgen-revision",
		"-box-busy-before", "0",
	})
	if err == nil || !strings.Contains(err.Error(), "GOMAXPROCS") {
		t.Fatalf("run stopped with %v, want the deliberate missing-process refusal after writing meta.json", err)
	}
	b, err := os.ReadFile(filepath.Join(out, "meta.json"))
	if err != nil {
		t.Fatal(err)
	}
	var meta map[string]any
	if err := json.Unmarshal(b, &meta); err != nil {
		t.Fatal(err)
	}
	if meta["harness_commit"] != "loadgen-revision" || meta["build_commit"] != "dispatch-revision" {
		t.Errorf("recorded commits %+v, want the flag's distinct harness and Dispatch revisions", meta)
	}
	if _, ok := meta["harness_dirty"]; ok {
		t.Errorf("explicit harness revision inherited an unrelated dirty flag: %s", b)
	}
	cfg := runConfig{buildCommit: "not-the-harness", buildDirty: true, boxBusyBefore: 0,
		ep: endpoints{pg: "postgres://127.0.0.1:1/none?sslmode=disable&connect_timeout=1"}}
	direct := collectMeta(context.Background(), cfg, newLogger("test", io.Discard))
	var want string
	if info, ok := debug.ReadBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				want = setting.Value
			}
		}
	}
	if direct.HarnessCommit != want || direct.HarnessCommit == cfg.buildCommit {
		t.Errorf("direct harness revision %q, want the running binary's %q, never Dispatch's %q", direct.HarnessCommit, want, cfg.buildCommit)
	}
	for _, tc := range []struct {
		name, input, revision, modified, want string
		dirty                                 *bool
	}{
		{name: "clean running binary", revision: "running", modified: "false", want: "running", dirty: new(false)},
		{name: "dirty running binary", revision: "running", modified: "true", want: "running", dirty: new(true)},
		{name: "explicit revision", input: "explicit", revision: "running", modified: "true", want: "explicit"},
		{name: "matching explicit revision", input: "running", revision: "running", modified: "true", want: "running", dirty: new(true)},
		{name: "unknown revision", modified: "false"},
		{name: "unknown dirty state", revision: "running", modified: "unknown", want: "running"},
	} {
		info := &debug.BuildInfo{Settings: []debug.BuildSetting{{Key: "vcs.revision", Value: tc.revision}, {Key: "vcs.modified", Value: tc.modified}}}
		commit, dirty := harnessBuild(tc.input, info)
		if commit != tc.want || !reflect.DeepEqual(dirty, tc.dirty) {
			t.Errorf("%s: commit %q dirty %v, want %q dirty %v", tc.name, commit, dirty, tc.want, tc.dirty)
		}
	}
	if commit, dirty := harnessBuild("", nil); commit != "" || dirty != nil {
		t.Errorf("unavailable build info produced commit %q dirty %v", commit, dirty)
	}
}

func TestRequestPopulationSummariesUseTheirSettledSends(t *testing.T) {
	t.Parallel()
	routes, err := parseRouteMix("fixture", "1 cli agent GET /api/v1/projects\n")
	if err != nil {
		t.Fatal(err)
	}
	st := &step{cfg: runConfig{rngSeed: 1, warmup: 500 * time.Millisecond, duration: time.Second,
		requests: 80, routes: routes, out: t.TempDir()}, lg: newLogger("test", io.Discard)}
	sf := planFixtureSeed(1)
	for i, name := range []string{populationBaseline, populationLoop} {
		p := newPopulation(name, "", sf, nil, eventMix{}, routes, 0, 40, uint64(i+1), uint64(i+10), 1)
		p.writes = newCollector[writeRec](1)
		st.pops = append(st.pops, p)
	}
	st.openWindow(time.Now())
	var served atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served.Add(1)
		sleepUntil(r.Context(), st.winEnd)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	a := newAPI(srv.URL, "", 64)
	defer a.client.CloseIdleConnections()
	var done []<-chan struct{}
	for i, p := range st.pops {
		p.eventPace = newPacer(st.start, st.winStart, st.winEnd)
		client := a
		if i == 1 {
			client = refusedTestDial()
			defer client.client.CloseIdleConnections()
		}
		load, closed := st.runRequests(t.Context(), client, p)
		p.reqs = load
		done = append(done, closed)
	}
	for _, closed := range done {
		<-closed
	}
	written, refused := len(st.pops[0].reqs.recs.snapshot()), len(st.pops[1].reqs.recs.snapshot())
	totalServed := int(served.Load())
	if written == 0 || refused == 0 || totalServed <= written {
		t.Fatalf("fixture wrote %d in-window requests, refused %d and served %d including warm-up; need all three populations", written, refused, totalServed)
	}
	ns := &natsSessions{receipts: newCollector[receipt](1)}
	live := &dashboard{sockets: &liveSockets{}, frames: newCollector[liveFrame](1)}
	pr := &probes{smp: newSampler(st.cfg.ep), lp: &lockProbe{}, ls: &lockSampler{}, acc: newAcceptSampler(""), xs: &xactSampler{tr: newXactTracker(0)}}
	pr.smp.samples = []sample{
		{At: st.winStart, InWindow: true, CPUTicks: map[string]float64{"dispatch": 0}},
		{At: st.winEnd, InWindow: true, CPUTicks: map[string]float64{"dispatch": clkTck}},
	}
	sum := st.buildSummary(ns, nil, &registrar{}, live, nil, pr, 0)
	if sum.Requests.Sent != written || sum.Requests.Answered != written || sum.Requests.LatencyMs.N != written+refused ||
		sum.Requests.SentPerS != float64(written) || sum.Requests.LastSent == nil {
		t.Errorf("aggregate requests %+v, want %d written/answered and all %d outcomes", sum.Requests, written, written+refused)
	}
	if len(sum.Populations) != 2 {
		t.Fatalf("summary populations %+v, want both producers", sum.Populations)
	}
	base, loop := sum.Populations[0].Requests, sum.Populations[1].Requests
	if base.Sent != written || loop.Sent != 0 || loop.LastSent != nil || loop.LatencyMs.N != refused ||
		base.Sent+loop.Sent != sum.Requests.Sent || !reflect.DeepEqual(base.LastSent, sum.Requests.LastSent) {
		t.Errorf("population sends baseline %+v, loop %+v, aggregate %+v", base, loop, sum.Requests)
	}
	if sum.Resources == nil || sum.Resources.DispatchCPUSPerOp == nil || *sum.Resources.DispatchCPUSPerOp != 1/float64(written) {
		t.Errorf("resources %+v, want one Dispatch CPU-second divided by %d written requests, not all %d outcomes", sum.Resources, written, written+refused)
	}
}

type fakeDispatchPod struct {
	address, name  string
	goroutines     int
	heapBytes      int64
	appendBatches  uint64
	failHeap       bool
	failGoroutines bool
}

func podProfile(t *testing.T, inUse int64) []byte {
	t.Helper()
	f := &profile.Function{ID: 1, Name: "work"}
	loc := &profile.Location{ID: 1, Line: []profile.Line{{Function: f}}}
	p := &profile.Profile{SampleType: []*profile.ValueType{{Type: "inuse_objects", Unit: "count"}, {Type: "inuse_space", Unit: "bytes"}},
		PeriodType: &profile.ValueType{Type: "space", Unit: "bytes"}, Period: 1, Function: []*profile.Function{f}, Location: []*profile.Location{loc},
		Sample: []*profile.Sample{{Location: []*profile.Location{loc}, Value: []int64{1, inUse}}}}
	var b bytes.Buffer
	if err := p.Write(&b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func serveDispatchPods(t *testing.T, pods []fakeDispatchPod) (*dispatchPods, endpoints) {
	t.Helper()
	servePort := func(port string, handler func(fakeDispatchPod) http.Handler) string {
		for _, p := range pods {
			ln, err := net.Listen("tcp", net.JoinHostPort(p.address, port))
			if err != nil {
				t.Fatal(err)
			}
			_, port, _ = net.SplitHostPort(ln.Addr().String())
			srv := &httptest.Server{Listener: ln, Config: &http.Server{Handler: handler(p)}}
			srv.Start()
			t.Cleanup(srv.Close)
		}
		return port
	}
	api := servePort("0", func(p fakeDispatchPod) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-Dispatch-Process", p.name)
			w.WriteHeader(http.StatusNoContent)
		})
	})
	pprof := servePort("0", func(p fakeDispatchPod) http.Handler {
		mux := http.NewServeMux()
		mux.HandleFunc("/debug/pprof/profile", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(podProfile(t, p.heapBytes)) })
		mux.HandleFunc("/debug/pprof/heap", func(w http.ResponseWriter, r *http.Request) {
			switch {
			case p.failHeap:
				http.Error(w, "heap refused", http.StatusInternalServerError)
			case r.URL.Query().Get("debug") == "1":
				_, _ = io.WriteString(w, "heap of "+p.name)
			default:
				_, _ = w.Write(podProfile(t, p.heapBytes))
			}
		})
		mux.HandleFunc("/debug/pprof/goroutine", func(w http.ResponseWriter, r *http.Request) {
			if p.failGoroutines {
				http.Error(w, "goroutines refused", http.StatusInternalServerError)
				return
			}
			if r.URL.Query().Get("debug") == "2" {
				_, _ = io.WriteString(w, "goroutines of "+p.name)
				return
			}
			_, _ = fmt.Fprintf(w, "goroutine profile: total %d\n%d @ 0x1\n#\tgithub.com/jackc/puddle/v2.(*Pool[...]).Acquire+0x1\n\n", p.goroutines, p.goroutines/10)
		})
		mux.HandleFunc("/debug/vars", func(w http.ResponseWriter, _ *http.Request) {
			_, _ = fmt.Fprintf(w, `{"dispatch_rooms":{"append_batches":%d,"batch_sizes":{"1":%d},"hold_ms":{"released":{"5":%d}}}}`, p.appendBatches, p.appendBatches, p.appendBatches)
		})
		return mux
	})
	var addresses []string
	for _, p := range pods {
		addresses = append(addresses, p.address)
	}
	ep := endpoints{pprof: "http://" + net.JoinHostPort(pods[0].address, pprof), dispatchPods: "http://dispatch-pods.test:" + api,
		pg: "postgres://127.0.0.1:1/none?sslmode=disable&connect_timeout=1"}
	found := newDispatchPods(ep)
	found.lookup = func(_ context.Context, host string) ([]string, error) {
		if host != "dispatch-pods.test" {
			return nil, fmt.Errorf("looked up %q", host)
		}
		return addresses, nil
	}
	return found, ep
}

func fourDispatchPods() []fakeDispatchPod {
	return []fakeDispatchPod{
		{address: "127.0.0.2", name: "dispatch-a", goroutines: 100, heapBytes: 1 << 20, appendBatches: 5},
		{address: "127.0.0.3", name: "dispatch-b", goroutines: 200, heapBytes: 2 << 20, appendBatches: 7},
		{address: "127.0.0.4", name: "worker-a", goroutines: 4000, heapBytes: 40 << 20},
		{address: "127.0.0.5", name: "worker-b", goroutines: 30, heapBytes: 3 << 20},
	}
}

func inuseBytes(t *testing.T, path string) int64 {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Error(err)
		return 0
	}
	p, err := profile.ParseData(b)
	if err != nil {
		t.Errorf("%s: %v", path, err)
		return 0
	}
	var total int64
	for _, s := range p.Sample {
		total += s.Value[1]
	}
	return total
}

// TestProfilesAreOfEachDispatchPodByName: two API pods and two workers each leave a CPU profile, a
// heap and a goroutine dump under their own names. The unnamed .pprof files hold all four, and no
// text file holds one pod's reading without its name.
func TestProfilesAreOfEachDispatchPodByName(t *testing.T) {
	pods, ep := serveDispatchPods(t, fourDispatchPods())
	out := t.TempDir()
	now := time.Now()
	st := &step{cfg: runConfig{ep: ep, out: out}, lg: log.New(io.Discard, "", 0), pods: pods, winStart: now, winEnd: now.Add(time.Second)}
	st.profile(t.Context())
	for _, p := range fourDispatchPods() {
		for _, kind := range []string{"cpu", "heap"} {
			if got := inuseBytes(t, filepath.Join(out, kind+"-"+p.name+".pprof")); got != p.heapBytes {
				t.Errorf("%s-%s.pprof holds %d, want %d", kind, p.name, got, p.heapBytes)
			}
		}
		for file, want := range map[string]string{"goroutines-" + p.name + ".txt": "goroutines of " + p.name, "heap-" + p.name + ".txt": "heap of " + p.name} {
			if b, err := os.ReadFile(filepath.Join(out, file)); err != nil || string(b) != want {
				t.Errorf("%s holds %q (%v), want %q", file, b, err, want)
			}
		}
	}
	for _, file := range []string{"cpu.pprof", "heap.pprof"} {
		if got := inuseBytes(t, filepath.Join(out, file)); got != 46<<20 {
			t.Errorf("%s holds %d, want the four pods' %d", file, got, 46<<20)
		}
	}
	for _, file := range []string{"goroutines.txt", "heap.txt"} {
		if b, err := os.ReadFile(filepath.Join(out, file)); err == nil {
			t.Errorf("%s says %q for four pods, with no pod's name", file, b)
		}
	}
}

// TestALookupThatFindsOnePodOfFourKeepsTheFour: a Service that names one ready pod, or none, as the
// profiles are taken does not make that pod's files stand for the run's four.
func TestALookupThatFindsOnePodOfFourKeepsTheFour(t *testing.T) {
	pods, _ := serveDispatchPods(t, fourDispatchPods())
	four, err := pods.find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var lines bytes.Buffer
	st := &step{lg: log.New(&lines, "", 0), pods: pods, podsAtStart: four}
	for _, found := range []func(context.Context, string) ([]string, error){
		func(context.Context, string) ([]string, error) { return []string{"127.0.0.2"}, nil },
		func(context.Context, string) ([]string, error) { return nil, errors.New("no such host") },
	} {
		pods.lookup = found
		if got := st.podsNow(t.Context()); !slices.Equal(got, four) {
			t.Errorf("the run reads %+v, want the four pods it began with", got)
		}
	}
	wantLines(t, lines.String(), "found 1 of the 4 Dispatch pods", "no such host")
}

// TestAMergedProfileIsNeverShortOfAPod: a worker that refuses its heap leaves no heap.pprof, and
// run.log names it; the other pods' own files stay.
func TestAMergedProfileIsNeverShortOfAPod(t *testing.T) {
	four := fourDispatchPods()
	four[2].failHeap = true
	pods, ep := serveDispatchPods(t, four)
	found, err := pods.find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var lines bytes.Buffer
	path := filepath.Join(t.TempDir(), "heap.pprof")
	fetchProfiles(found, ep.pprof, "/debug/pprof/heap", path, time.Second, log.New(&lines, "", 0))
	if _, err := os.Stat(path); err == nil {
		t.Error("heap.pprof is written without worker-a's heap")
	}
	wantLines(t, lines.String(), "heap.pprof: not written, since it would lack a pod", "heap-worker-a.pprof")
	if got := inuseBytes(t, podFile(path, "worker-b")); got != 3<<20 {
		t.Errorf("worker-b's own heap holds %d, want %d", got, 3<<20)
	}
}

// TestSamplesReadEachDispatchPodByName: a sample's goroutines and heap are the four pods' sum, with
// each pod's own beside it, and the busy worker is the one named.
func TestSamplesReadEachDispatchPodByName(t *testing.T) {
	pods, ep := serveDispatchPods(t, fourDispatchPods())
	s := newSampler(ep)
	s.pods = pods
	var ss []sample
	for i := range 2 {
		sm := sample{At: winStart.Add(time.Duration(i) * sampleInterval), InWindow: true, HeapInWindow: true}
		if err := s.readGoroutines(t.Context(), &sm); err != nil {
			t.Fatal(err)
		}
		h := s.readHeap(t.Context())
		if h.err != nil {
			t.Fatal(h.err)
		}
		sm.HeapLiveBytes, sm.HeapPods = h.LiveBytes, h.pods
		ss = append(ss, sm)
	}
	res := summarizeResources(ss, 1, 5)
	if res.Goroutines.Max != 4330 || res.PoolAcquireGoroutines.Max != 433 || res.HeapLiveMiB.Max != 46 {
		t.Errorf("goroutines %v, waiting for a connection %v, heap %v MiB; want the four pods' 4330, 433 and 46",
			res.Goroutines.Max, res.PoolAcquireGoroutines.Max, res.HeapLiveMiB.Max)
	}
	if w := res.Pods["worker-a"]; len(res.Pods) != 4 || w.Goroutines.Max != 4000 || w.HeapLiveMiB.Max != 40 {
		t.Errorf("pods %+v; want four, worker-a with 4000 goroutines and 40 MiB", res.Pods)
	}

	thin := newSampler(ep)
	thin.pods, thin.goroutines.every = pods, time.Minute
	var minutes []sample
	for i := range 25 {
		sm := sample{At: winStart.Add(time.Duration(i)*sampleInterval - time.Duration(i%2)*time.Second), InWindow: true}
		if err := thin.readGoroutines(t.Context(), &sm); err != nil {
			t.Fatal(err)
		}
		minutes = append(minutes, sm)
	}
	if res := summarizeResources(minutes, 1, 5); res.Goroutines.N != 3 || res.Goroutines.P50 != 4330 || res.Pods["worker-a"].Goroutines.N != 3 || res.PprofReadErrors != 0 {
		t.Errorf("two minutes read each minute hold %d goroutine reads, %d of worker-a, p50 %v, %d read errors; want 3, 3, 4330 and none",
			res.Goroutines.N, res.Pods["worker-a"].Goroutines.N, res.Goroutines.P50, res.PprofReadErrors)
	}

	refused := fourDispatchPods()
	refused[2].failGoroutines = true
	s.pods, ep = serveDispatchPods(t, refused)
	s.pprof = ep.pprof
	partial := sample{}
	if err := s.readGoroutines(t.Context(), &partial); err == nil || !strings.Contains(err.Error(), "worker-a") || partial.Goroutines != 0 || partial.Pods != nil {
		t.Errorf("a sample worker-a refused holds %d goroutines of %d pods (%v); want none and its name", partial.Goroutines, len(partial.Pods), err)
	}

	short := ss[1]
	short.Pods = map[string]podSample{"dispatch-a": {Goroutines: 100}}
	short.Goroutines = 100
	if res := summarizeResources([]sample{ss[0], short, ss[1]}, 1, 5); res.Goroutines.N != 2 || res.PprofReadErrors != 1 {
		t.Errorf("a sample of one pod of four entered the sum: %d samples, %d read errors; want 2 and 1", res.Goroutines.N, res.PprofReadErrors)
	}
}

// TestRoomCountsAreOfEveryDispatchPod: the rooms' counters are the pods' sum, and a pod that was
// replaced in the window leaves them unread, since the new one counts from 0.
func TestRoomCountsAreOfEveryDispatchPod(t *testing.T) {
	pods, ep := serveDispatchPods(t, fourDispatchPods())
	found, err := pods.find(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	start, end := windowReading{}, readWindow(t.Context(), ep, found)
	if end.rooms == nil || end.rooms.AppendBatches != 12 || end.rooms.BatchSizes["1"] != 12 || end.rooms.HoldMs["released"]["5"] != 12 {
		t.Fatalf("rooms %+v (%s), want the four pods' 12 append batches", end.rooms, end.roomsErr)
	}
	start.rooms, start.roomPods = &docs.RoomFigures{AppendBatches: 2}, end.roomPods
	if got := summarizeRooms(start, end, nil, 0); got.Batches == nil || got.Batches.AppendBatches != 10 {
		t.Errorf("batches %+v (%s), want 10", got.Batches, got.BatchesNote)
	}
	start.roomPods = []string{"dispatch-a", "dispatch-old", "worker-a", "worker-b"}
	if got := summarizeRooms(start, end, nil, 0); got.Batches != nil || !strings.Contains(got.BatchesNote, "dispatch-old") {
		t.Errorf("batches %+v (%q) across a replaced pod, want none and its name", got.Batches, got.BatchesNote)
	}
}

// TestOneDispatchPodKeepsItsFiles: a run whose Service names one pod writes the files it always did.
func TestOneDispatchPodKeepsItsFiles(t *testing.T) {
	pods, ep := serveDispatchPods(t, fourDispatchPods()[:1])
	out := t.TempDir()
	now := time.Now()
	st := &step{cfg: runConfig{ep: ep, out: out}, lg: log.New(io.Discard, "", 0), pods: pods, winStart: now, winEnd: now.Add(time.Second)}
	st.profile(t.Context())
	entries, err := os.ReadDir(out)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"cpu.pprof", "goroutines.txt", "heap.pprof", "heap.txt"}; !slices.Equal(names, want) {
		t.Errorf("files %q, want %q", names, want)
	}
}
