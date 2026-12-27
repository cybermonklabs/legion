package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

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

func planFixtureSeed(n int) seedFile {
	sf := seedFile{Projects: []string{"LGA"}}
	for i := range n {
		sf.Issues = append(sf.Issues, seedIssue{
			Key:                fmt.Sprintf("LGA-%03d", i+1),
			Project:            "LGA",
			ArtifactID:         fmt.Sprintf("20000000-0000-4000-8000-%012d", i+1),
			SpecName:           specName,
			SpecBytes:          4000,
			Quotes:             []string{fmt.Sprintf("Requirement LGA-%03d-R1 holds", i+1)},
			AnchoredCommentIDs: []string{fmt.Sprintf("30000000-0000-4000-8000-%012d", i+1)},
			PlainCommentIDs:    []string{fmt.Sprintf("40000000-0000-4000-8000-%012d", i+1)},
			Route:              "session:" + sessionID(i),
		})
	}
	return sf
}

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
	synctest.Test(t, func(t *testing.T) {
		t0 := time.Now().UTC()
		mr := newMixRun(&mixSetup{}, newLogger("test", io.Discard))
		entry := &mixEntry{Name: "POST /api/v1/issues", Method: http.MethodPost, Route: "/api/v1/issues", Kind: kindWrite}
		sendWith := func(recs *collector[reqRec], rt apiTestTransport) {
			a := &api{base: "http://dispatch.example", token: "tok", client: &http.Client{Transport: rt}}
			mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodPost, path: "/api/v1/issues"}, true, recs)
		}
		lastSentOf := func(t *testing.T, recs []reqRec) (*time.Time, string) {
			t.Helper()
			b, err := json.Marshal(summarizeRequests(recs, 0, nil, 1, 120))
			if err != nil {
				t.Fatal(err)
			}
			var got struct {
				LastSent *time.Time `json:"last_sent"`
			}
			if err := json.Unmarshal(b, &got); err != nil {
				t.Fatal(err)
			}
			return got.LastSent, string(b)
		}

		recs := newCollector[reqRec](8)
		sendWith(recs, func(r *http.Request) (*http.Response, error) {
			time.Sleep(2 * time.Second)
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{})
			}
			return &http.Response{StatusCode: http.StatusCreated, Body: http.NoBody}, nil
		})
		first := recs.snapshot()
		if len(first) != 1 || first[0].at != t0.UnixNano() {
			t.Fatalf("first record start = %v, want %d", first, t0.UnixNano())
		}
		if got, _ := lastSentOf(t, first); got == nil || !got.Equal(t0.Add(2*time.Second)) {
			t.Errorf("after answered write at +2s (started at +0s), requests.last_sent = %v, want %s", got, t0.Add(2*time.Second).Format(time.RFC3339Nano))
		}

		time.Sleep(3 * time.Second)
		sendWith(recs, func(r *http.Request) (*http.Response, error) {
			time.Sleep(time.Second)
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{})
			}
			return nil, io.ErrUnexpectedEOF
		})
		time.Sleep(4 * time.Second)
		sendWith(recs, func(r *http.Request) (*http.Response, error) {
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{Err: errors.New("broken pipe")})
			}
			return nil, errors.New("broken pipe")
		})
		time.Sleep(time.Second)
		mr.send(t.Context(), refusedTestDial(), mixRequest{entry: entry, method: http.MethodPost, path: "/api/v1/issues"}, true, recs)

		recs.add(reqRec{route: "GET /ws/live", status: http.StatusSwitchingProtocols, at: t0.Add(20 * time.Second).UnixNano()})
		want := t0.Add(6 * time.Second)
		if got, _ := lastSentOf(t, recs.snapshot()); got == nil || !got.Equal(want) {
			t.Errorf("after written-but-unanswered at +6s, unsent at +10s/+11s, and websocket open at +20s, requests.last_sent = %v, want %s", got, want.Format(time.RFC3339Nano))
		}

		unsent := newCollector[reqRec](4)
		sendWith(unsent, func(r *http.Request) (*http.Response, error) {
			if tr := httptrace.ContextClientTrace(r.Context()); tr != nil && tr.WroteRequest != nil {
				tr.WroteRequest(httptrace.WroteRequestInfo{Err: errors.New("broken pipe")})
			}
			return nil, errors.New("broken pipe")
		})
		mr.send(t.Context(), refusedTestDial(), mixRequest{entry: entry, method: http.MethodPost, path: "/api/v1/issues"}, true, unsent)
		if _, raw := lastSentOf(t, unsent.snapshot()); strings.Contains(raw, `"last_sent"`) {
			t.Errorf("a run that wrote no request gives a last send: %s", raw)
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
	recs := newCollector[reqRec](4)
	mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodPost, path: "/ok"}, true, recs)
	beforeReset := time.Unix(0, time.Now().UnixNano()).UTC()
	mr.send(t.Context(), a, mixRequest{entry: entry, method: http.MethodPost, path: "/reset"}, true, recs)
	afterReset := time.Unix(0, time.Now().UnixNano()).UTC()
	mr.send(t.Context(), refusedTestDial(), mixRequest{entry: entry, method: http.MethodPost, path: "/refused"}, true, recs)
	snap := recs.snapshot()
	if len(snap) != 3 || snap[1].status != 0 || snap[1].wrote == 0 || snap[2].wrote != 0 {
		t.Fatalf("real transport records = %+v, want answered, written-but-reset (status 0, wrote > 0), and refused (wrote 0)", snap)
	}
	sum := summarizeRequests(snap, 0, nil, 1, 120)
	wantReset := time.Unix(0, snap[1].wrote).UTC()
	if sum.LastSent == nil || !sum.LastSent.Equal(wantReset) || sum.LastSent.Before(beforeReset) || sum.LastSent.After(afterReset) {
		t.Errorf("real transport requests.last_sent = %v, want %s in [%s, %s]", sum.LastSent, wantReset.Format(time.RFC3339Nano), beforeReset.Format(time.RFC3339Nano), afterReset.Format(time.RFC3339Nano))
	}
}
