package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"

	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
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

	const read = http.MethodGet + " /api/v1/issues"
	timed, err := json.Marshal(minuteFailuresOf(ws, ws.Add(2*time.Minute), []reqRec{
		{route: read, at: at(time.Second), status: 200, latency: 10 * time.Millisecond},
		{route: read, at: at(2 * time.Second), status: 304, latency: 30 * time.Millisecond},
		{route: read, at: at(3 * time.Second), status: 503, latency: 400 * time.Millisecond},
		{route: read, at: at(4 * time.Second), transport: true, latency: 500 * time.Millisecond},
		{route: http.MethodPost + " /api/v1/issues", at: at(5 * time.Second), status: 200, latency: 600 * time.Millisecond},
		{route: http.MethodPost + " /api/v1/issues", at: at(65 * time.Second), status: 200, latency: 600 * time.Millisecond},
	}, nil))
	if err != nil {
		t.Fatal(err)
	}
	var minutes []struct {
		Reads *stat `json:"reads_ms"`
	}
	if err := json.Unmarshal(timed, &minutes); err != nil {
		t.Fatal(err)
	}
	if len(minutes) != 2 || minutes[0].Reads == nil || minutes[0].Reads.N != 2 || minutes[0].Reads.P50 != 10 || minutes[0].Reads.Max != 30 || minutes[1].Reads != nil {
		t.Errorf("the minutes give %s, want the times of the first one's two reads that got an answer, and none of a write or a failed read", timed)
	}
}

func TestTheWarmUpEndsAtItsFirstLookThatFindsTheEndFile(t *testing.T) {
	const minimum, every = 200 * time.Millisecond, 20 * time.Millisecond
	watch := func(t *testing.T, file string, bound time.Duration) (*spanEnd, time.Time) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), bound+10*time.Second)
		defer cancel()
		g := newWarmupGate(time.Now(), minimum, bound, file, every, false)
		go g.watch(ctx)
		end, ok := g.wait(ctx)
		if !ok {
			t.Fatal("the warm-up did not end")
		}
		return g, end
	}
	ended := func(t *testing.T, g *spanEnd, by string, bound time.Duration) warmupRecord {
		t.Helper()
		r := g.record()
		if r.EndedBy != by || !r.Start.Equal(g.start) || r.MinS != minimum.Seconds() || r.MaxS != bound.Seconds() {
			t.Errorf("the warm-up's record is %+v, want it ended by %s, from its start, %g s at least and %g s at most", r, by, minimum.Seconds(), bound.Seconds())
		}
		return r
	}

	t.Run("a file there from the start", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "warm")
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			g, end := watch(t, file, 5*time.Second)
			ended(t, g, endedByFile, 5*time.Second)
			if took := end.Sub(g.start); took != minimum {
				t.Errorf("the warm-up ended %s after its start, want at its minimum %s, the first look", took, minimum)
			}
		})
	})
	t.Run("a file that appears after the minimum", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			file := filepath.Join(t.TempDir(), "warm")
			appeared := make(chan time.Time, 1)
			time.AfterFunc(610*time.Millisecond, func() {
				if err := os.WriteFile(file, nil, 0o644); err != nil {
					t.Error(err)
				}
				appeared <- time.Now()
			})
			g, end := watch(t, file, 5*time.Second)
			ended(t, g, endedByFile, 5*time.Second)
			want := g.start.Add(620 * time.Millisecond)
			if at := <-appeared; !at.Equal(g.start.Add(610*time.Millisecond)) || !end.Equal(want) {
				t.Errorf("the warm-up ended at %s, the file appeared at %s; want the first look at %s after it", end, at, want)
			}
		})
	})
	t.Run("a file that never appears", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g, end := watch(t, filepath.Join(t.TempDir(), "warm"), 400*time.Millisecond)
			r := ended(t, g, warmupEndedByBound, 400*time.Millisecond)
			if !end.Equal(g.start.Add(400*time.Millisecond)) || !r.End.Equal(end) {
				t.Errorf("the warm-up ended at %s (recorded %s), want its bound %s", end, r.End, g.start.Add(400*time.Millisecond))
			}
		})
	})
	t.Run("two commands on full minutes", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			time.Sleep(7 * time.Second)
			start, file := time.Now(), filepath.Join(t.TempDir(), "warm")
			ctx, cancel := context.WithTimeout(context.Background(), time.Hour)
			defer cancel()
			replay := newWarmupGate(start, time.Minute, 30*time.Minute, file, 10*time.Second, true)
			neighbours := newWarmupGate(start.Add(3*time.Second), time.Minute, 30*time.Minute, file, 10*time.Second, true)
			go replay.watch(ctx)
			go neighbours.watch(ctx)
			at := start.Add(161 * time.Second)
			time.AfterFunc(161*time.Second, func() {
				if err := errors.Join(os.WriteFile(file, nil, 0o644), os.Chtimes(file, at, at)); err != nil {
					t.Error(err)
				}
			})
			first, _ := replay.wait(ctx)
			second, _ := neighbours.wait(ctx)
			if want := start.Truncate(time.Minute).Add(3 * time.Minute); !first.Equal(want) || !second.Equal(want) {
				t.Errorf("a file of %s opens the two windows at %s and %s, want both on the full minute %s", at, first, second, want)
			}
			bound, _ := newWarmupGate(start, time.Minute, 5*time.Minute, "", 10*time.Second, true).ended()
			if want := start.Truncate(time.Minute).Add(6 * time.Minute); !bound.Equal(want) {
				t.Errorf("a warm-up of 5 minutes from %s ends at %s, want the next full minute %s", start, bound, want)
			}
		})
	})
	t.Run("no end file", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) {
			g := newWarmupGate(time.Now(), minimum, 400*time.Millisecond, "", every, false)
			end, ok := g.ended()
			ended(t, g, warmupEndedByBound, 400*time.Millisecond)
			if !ok || !end.Equal(g.start.Add(400*time.Millisecond)) {
				t.Errorf("a warm-up without an end file ends at %s (%t), want its bound from the start", end, ok)
			}
		})
	})
}

func spanEndTestAPI() *api {
	return &api{base: "http://dispatch.example", token: "token", client: &http.Client{
		Timeout: apiRequestTimeout,
		Transport: apiTestTransport(func(r *http.Request) (*http.Response, error) {
			status := http.StatusOK
			if r.Method != http.MethodGet {
				status = http.StatusCreated
			}
			return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{}`))}, nil
		}),
	}}
}

func TestTheWindowOpensWhereTheWarmUpEnded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		a := spanEndTestAPI()
		mix, err := parseEventMix("comment=1")
		if err != nil {
			t.Fatal(err)
		}
		routes, err := loadRouteMix("")
		if err != nil {
			t.Fatal(err)
		}
		sched, err := parseSchedule("1x:500ms,3x:500ms")
		if err != nil {
			t.Fatal(err)
		}
		file := filepath.Join(t.TempDir(), "warm")
		cfg := runConfig{sessions: 8, events: 30, requests: 40, warmup: 6 * time.Second, warmupMin: 300 * time.Millisecond,
			warmupEndFile: file, endFilePoll: 50 * time.Millisecond, duration: sched.total(), schedule: sched,
			human: 0.1, mix: mix, routes: routes, rngSeed: 1, out: t.TempDir(),
			ep: endpoints{dispatch: a.base, pg: "postgres://127.0.0.1:1/none?connect_timeout=1"}}
		lg := log.New(io.Discard, "", 0)
		st := newStep(cfg, planFixtureSeed(8), lg, 1)
		p := st.pops[0]
		p.wr = newWriter(a, p.sf, p.loop, 1, lg)
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		st.openWindow(time.Now())
		if _, ok := st.warm.ended(); ok {
			t.Fatal("the window opened as the step started, before the warm-up's minimum")
		}
		go st.warm.watch(ctx)
		time.AfterFunc(710*time.Millisecond, func() {
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Error(err)
			}
		})
		eventsDone := st.runEvents(ctx, p)
		var requestsDone <-chan struct{}
		p.reqs, requestsDone = st.runRequests(ctx, a, p)
		ws, ok := st.warm.wait(ctx)
		if !ok {
			t.Fatal("the warm-up did not end")
		}
		st.setWindow(ws)
		<-eventsDone
		<-requestsDone
		done := time.Now()

		rec := st.warm.record()
		if took := ws.Sub(st.start); rec.EndedBy != endedByFile || !rec.End.Equal(ws) || took != 750*time.Millisecond {
			t.Fatalf("the warm-up ended %s after the start (%+v), want by the file, at the first look at 750ms after it appeared at 710ms", took, rec)
		}
		if !st.winEnd.Equal(ws.Add(cfg.duration)) || !done.Before(st.start.Add(cfg.warmup)) {
			t.Errorf("the window runs to %s and the generators ended at %s; want the window -duration after the warm-up's end at %s, well before -warmup", st.winEnd, done, ws)
		}

		type arrival struct {
			at int64
			in bool
		}
		var want []arrival
		var marker int64
		openLoopPlan(cfg.rngSeed, p.eventStream, ratePlan(cfg.events, st.start, ws, sched), ws, st.winEnd, func(r *rand.Rand, at time.Time, in bool) bool {
			marker++
			planEvent(r, p, cfg, marker)
			want = append(want, arrival{at.UnixNano(), in})
			return true
		})
		var got []arrival
		warm, window := 0, 0
		for _, w := range p.writes.snapshot() {
			got = append(got, arrival{w.Scheduled, w.InWindow})
			if w.InWindow {
				window++
			} else {
				warm++
			}
		}
		slices.SortFunc(got, func(x, y arrival) int { return cmp.Compare(x.at, y.at) })
		if warm == 0 || window == 0 || !slices.Equal(got, want) {
			t.Errorf("the event writes are %d of the warm-up and %d of the window, %d in all; want the %d the open loop plans with the window at the warm-up's end, at their times", warm, window, len(got), len(want))
		}

		f := st.arrivals()
		scheduled := func(rows []arrivalSecond, kind string) int {
			n := 0
			for _, s := range rows {
				n += s.of(kind).scheduled
			}
			return n
		}
		if len(f.Warmup) != wholeSeconds(ws.Sub(st.start)) || len(f.Window) != wholeSeconds(cfg.duration) ||
			scheduled(f.Warmup, paceEvents) != warm || scheduled(f.Window, paceEvents) != window {
			t.Errorf("arrivals.json holds %d warm-up seconds with %d writes and %d window seconds with %d; want the warm-up's %s with its %d and the window's %s with its %d",
				len(f.Warmup), scheduled(f.Warmup, paceEvents), len(f.Window), scheduled(f.Window, paceEvents), ws.Sub(st.start), warm, cfg.duration, window)
		}
		if in := len(p.reqs.recs.snapshot()); in == 0 || scheduled(f.Window, paceRequests) != in {
			t.Errorf("the window holds %d request records, its pacer %d", in, scheduled(f.Window, paceRequests))
		}
		if st.inWindow(ws.Add(-time.Millisecond)) || !st.inWindow(ws) || st.inWindow(st.winEnd) {
			t.Errorf("the window's rule does not hold the window to [%s, %s)", ws, st.winEnd)
		}

		ns := &natsSessions{receipts: newCollector[receipt](16), envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}}}
		live := &dashboard{sockets: &liveSockets{}, frames: newCollector[liveFrame](16)}
		pr := &probes{smp: newSampler(cfg.ep), lp: &lockProbe{}, ls: &lockSampler{}, acc: newAcceptSampler(""), xs: &xactSampler{tr: newXactTracker(0)}}
		if sum := st.buildSummary(ns, nil, &registrar{}, live, nil, pr, 0); sum.Warmup != rec {
			t.Errorf("summary.json's warmup is %+v, want %+v", sum.Warmup, rec)
		}
	})
}

func TestTheEndFileFlagsAreRefusedByName(t *testing.T) {
	isolatePG(t)
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	file := filepath.Join(t.TempDir(), "warm")
	base := []string{
		"-allow-foreign", "-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:1",
		"-nats", "nats://127.0.0.1:1", "-nats-mon", "http://127.0.0.1:1", "-pprof", "http://127.0.0.1:1",
		"-pg", "postgres://postgres@127.0.0.1:1/dispatch",
		"-token-file", credentialFileAt(t, "dispatch-token", "t\n"), "-listener-token-file", credentialFileAt(t, "listener-token", "l\n"),
		"-out", filepath.Join(t.TempDir(), "step"),
	}
	args := func(rest ...string) []string { return append(slices.Clone(base), rest...) }
	synthetic := []string{"-sessions", "4", "-events", "4", "-requests", "10"}
	for _, c := range []struct {
		name, want string
		args       []string
	}{
		{name: "a minimum past the bound", want: "-warmup-min 40m0s is more than -warmup 30m0s",
			args: args(append(synthetic, "-warmup", "30m", "-warmup-min", "40m", "-warmup-end-file", file)...)},
		{name: "a negative minimum", want: "-warmup-min must be 0 or more",
			args: args(append(synthetic, "-warmup-min", "-1s")...)},
		{name: "an end file with a replay", want: "-warmup-end-file cannot be used with -source replay",
			args: args("-source", "replay", "-events", "0", "-requests", "0", "-warmup-end-file", file)},
		{name: "an end file with editors", want: "-warmup-end-file cannot be used with -editors",
			args: args(append(synthetic, "-editors", "2", "-warmup-end-file", file)...)},
		{name: "an end file with unit sessions", want: "-warmup-end-file cannot be used with -unit-starts",
			args: args(append(synthetic, "-unit-starts", "1", "-warmup-end-file", file)...)},
		{name: "a window end file with a replay", want: "-window-end-file cannot be used with -source replay",
			args: args("-source", "replay", "-events", "0", "-requests", "0", "-window-end-file", file)},
		{name: "a window end file with editors", want: "-window-end-file cannot be used with -editors",
			args: args(append(synthetic, "-editors", "2", "-window-end-file", file)...)},
		{name: "a window end file with unit sessions", want: "-window-end-file cannot be used with -unit-starts",
			args: args(append(synthetic, "-unit-starts", "1", "-window-end-file", file)...)},
		{name: "no time between looks", want: "-end-file-poll must be more than 0, not 0s",
			args: args(append(synthetic, "-window-end-file", file, "-end-file-poll", "0s")...)},
		{name: "a negative time between looks", want: "-end-file-poll must be more than 0, not -1s",
			args: args(append(synthetic, "-window-end-file", file, "-end-file-poll", "-1s")...)},
	} {
		err := runLoad(c.args)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: runLoad returned %v, want a refusal naming %q", c.name, err, c.want)
		}
	}

	err := runLoad(args(append(synthetic, "-warmup", "30m", "-warmup-min", "20m", "-warmup-end-file", file, "-window-end-file", file)...))
	if err == nil || strings.Contains(err.Error(), "-warmup") || strings.Contains(err.Error(), "-window-end-file") {
		t.Errorf("a warm-up of 20 to 30 minutes and a window, each ending at a file, was refused by their flags: %v", err)
	}
}

func TestAWarmUpWithoutAnEndFileWaitsForEachTimeInIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := newWarmupGate(time.Now(), 0, time.Second, "", endFilePoll, false)
		at := time.Now().Add(200 * time.Millisecond)
		if !g.waitBefore(context.Background(), at) || !time.Now().Equal(at) {
			t.Errorf("waitBefore returned at %s, want at %s, the time it waited for", time.Now(), at)
		}
		if g.waitBefore(context.Background(), g.start.Add(time.Second)) {
			t.Error("the warm-up's end is inside it")
		}
	})
}

func TestMetaGivesTheLoadsStartOnceTheListsAreMade(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		var logged bytes.Buffer
		lg := log.New(&logged, "", 0)
		cfg := runConfig{out: t.TempDir(), warmup: 30 * time.Minute, duration: time.Hour, endFilePoll: time.Second,
			warmupEndFile: filepath.Join(t.TempDir(), "warm"), mixReplay: &mixSetup{}}
		st := &step{cfg: cfg, lg: lg}
		var meta metaFile
		launched := time.Now()
		writeJSONFile(filepath.Join(cfg.out, "meta.json"), meta, metaMode, lg)
		time.Sleep(25 * time.Minute)
		if m := readMetaFile(cfg.out); m == nil || !m.Start.IsZero() || m.ListsS != nil {
			t.Fatalf("meta.json while the lists are made is %+v, want a zero start and no lists_s", m)
		}
		began := time.Now()
		st.beginLoad(&meta, launched)
		m := readMetaFile(cfg.out)
		if m == nil || !m.Start.Equal(began) || !m.WindowStart.IsZero() || m.ListsS == nil || *m.ListsS != 1500 {
			t.Fatalf("meta.json as the load begins is %+v, want its start %s, its lists_s 1500 and no window yet", m, began)
		}
		if !strings.Contains(logged.String(), " 1500 s ") {
			t.Errorf("the log gives no time of the lists: %q", logged.String())
		}
		run := runIdentity(cfg.out, *m, summary{}, began, began.Add(time.Hour))
		if md := renderReportMarkdown(report{Run: run}); run.ListsS == nil || *run.ListsS != 1500 || !strings.Contains(md, "began 1500 s after") {
			t.Errorf("the report's run gives lists_s %v and REPORT.md reads:\n%s", shown(run.ListsS), md)
		}
	})
}

func TestTheLoadWaitsForTheFileThatGivesItsWarmUpsStart(t *testing.T) {
	newRun := func(t *testing.T) (*step, *metaFile) {
		cfg := runConfig{out: t.TempDir(), warmup: 30 * time.Minute, duration: time.Hour, endFilePoll: time.Second,
			warmupFromFile: filepath.Join(t.TempDir(), "warmup-from"), mixReplay: &mixSetup{}}
		return &step{cfg: cfg, lg: log.New(io.Discard, "", 0)}, &metaFile{}
	}
	noLoad := func(t *testing.T, st *step) {
		t.Helper()
		if m := readMetaFile(st.cfg.out); m == nil || !m.Start.IsZero() || m.ListsS == nil {
			t.Errorf("meta.json after a wait that ended with no file is %+v, want lists_s and a zero start", m)
		}
	}
	synctest.Test(t, func(t *testing.T) {
		st, meta := newRun(t)
		launched := time.Now()
		time.Sleep(40*time.Minute + 17*time.Second)
		from := time.Now().Add(2 * time.Second)
		written := make(chan struct{})
		go func() {
			defer close(written)
			time.Sleep(time.Second)
			if m := readMetaFile(st.cfg.out); m == nil || !m.Start.IsZero() || m.ListsS == nil || *m.ListsS != 2417 {
				t.Errorf("meta.json a second after the lists were made is %+v, want lists_s 2417 and a zero start", m)
			}
			time.Sleep(time.Until(from))
			if err := os.WriteFile(st.cfg.warmupFromFile, []byte(from.Format(time.RFC3339Nano)+"\n"), 0o644); err != nil {
				t.Error(err)
			}
		}()
		if err := st.awaitWarmupFrom(t.Context(), meta, launched); err != nil {
			t.Fatal(err)
		}
		st.beginLoad(meta, launched)
		<-written
		if late := st.start.Sub(from); late < 0 || late > time.Second {
			t.Errorf("the load began %s after the file came, want it after the file and within a second", late)
		}
		if warm := st.winStart.Sub(from); warm < 30*time.Minute || warm >= 31*time.Minute || !st.winStart.Equal(st.winStart.Truncate(time.Minute)) {
			t.Errorf("the window opens at %s, %s after the file's time, want the first full minute after 30 minutes", st.winStart, warm)
		}
		if *meta.ListsS != 2417 {
			t.Errorf("lists_s is %v after the load began, want the lists' own 2417", *meta.ListsS)
		}
	})
	synctest.Test(t, func(t *testing.T) {
		st, meta := newRun(t)
		began := time.Now()
		err := st.awaitWarmupFrom(t.Context(), meta, began)
		if took := time.Since(began); err == nil || !strings.Contains(err.Error(), st.cfg.warmupFromFile) || !strings.Contains(err.Error(), "15m0s") ||
			!strings.Contains(err.Error(), "no load was sent") || took != warmupFromWait {
			t.Errorf("a file that never comes gave %v after %s, want a refusal after %s that names the file and that time", err, took, warmupFromWait)
		}
		noLoad(t, st)
	})
	synctest.Test(t, func(t *testing.T) {
		st, meta := newRun(t)
		ctx, stop := context.WithCancel(t.Context())
		began := time.Now()
		time.AfterFunc(10*time.Second+300*time.Millisecond, stop)
		if err := st.awaitWarmupFrom(ctx, meta, began); !errors.Is(err, context.Canceled) || time.Since(began) != 10*time.Second+300*time.Millisecond {
			t.Errorf("a wait that was stopped after 10.3 s gave %v after %s, want it to end at once", err, time.Since(began))
		}
		noLoad(t, st)
	})
	synctest.Test(t, func(t *testing.T) {
		st, meta := newRun(t)
		if err := os.WriteFile(st.cfg.warmupFromFile, []byte(time.Now().Add(-31*time.Minute).Format(time.RFC3339)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := st.awaitWarmupFrom(t.Context(), meta, time.Now()); err == nil || !strings.Contains(err.Error(), "leave none of it") {
			t.Errorf("a file whose warm-up has ended gave %v, want it refused", err)
		}
		noLoad(t, st)
	})
}

type windowEndRun struct {
	st             *step
	done, appeared time.Time
	meta           metaFile
	sum            summary
}

func runWindowEndStep(t *testing.T, duration, appearAt time.Duration) windowEndRun {
	t.Helper()
	a := spanEndTestAPI()
	mix, err := parseEventMix("comment=1")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "window-end")
	cfg := runConfig{sessions: 8, events: 30, requests: 40, warmup: 200 * time.Millisecond, duration: duration,
		windowEndFile: file, endFilePoll: 50 * time.Millisecond, human: 0.1, mix: mix, routes: routes, rngSeed: 1, out: t.TempDir(),
		ep: endpoints{dispatch: a.base, pg: "postgres://127.0.0.1:1/none?connect_timeout=1"}}
	lg := log.New(io.Discard, "", 0)
	st := newStep(cfg, planFixtureSeed(8), lg, 1)
	p := st.pops[0]
	p.wr = newWriter(a, p.sf, p.loop, 1, lg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st.openWindow(time.Now())
	go st.windowEnd.watch(ctx)
	appeared := make(chan time.Time, 1)
	if appearAt >= 0 {
		time.AfterFunc(time.Until(st.winStart.Add(appearAt)), func() {
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Error(err)
			}
			appeared <- time.Now()
		})
	}
	eventsDone := st.runEvents(ctx, p)
	var requestsDone <-chan struct{}
	p.reqs, requestsDone = st.runRequests(ctx, a, p)
	<-eventsDone
	<-requestsDone
	run := windowEndRun{st: st, done: time.Now(), meta: metaFile{WindowStart: st.winStart, WindowEnd: st.winEnd}}
	if appearAt >= 0 {
		run.appeared = <-appeared
	}
	if _, ok := st.windowEnd.wait(ctx); !ok {
		t.Fatal("the window did not end")
	}
	st.windowEnded(&run.meta)
	ns := &natsSessions{receipts: newCollector[receipt](16), envelopes: envelopeSamples{data: map[string][]byte{}, marked: map[string]bool{}}}
	live := &dashboard{sockets: &liveSockets{}, frames: newCollector[liveFrame](16)}
	pr := &probes{smp: newSampler(cfg.ep), lp: &lockProbe{}, ls: &lockSampler{}, acc: newAcceptSampler(""), xs: &xactSampler{tr: newXactTracker(0)}}
	run.sum = st.buildSummary(ns, nil, &registrar{}, live, nil, pr, 0)
	return run
}

func TestTheWindowEndsAtTheLookThatFindsItsEndFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := runWindowEndStep(t, 6*time.Second, 710*time.Millisecond)
		st := run.st
		end, by := st.windowEnd.endedAs()
		want := st.winStart.Add(750 * time.Millisecond)
		if by != endedByFile || !run.appeared.Equal(st.winStart.Add(710*time.Millisecond)) || !end.Equal(want) {
			t.Fatalf("the window ended at %s by %q, the file appeared at %s; want it ended by the file at the first look at %s after it", end, by, run.appeared, want)
		}
		if !run.done.Before(st.winStart.Add(3 * time.Second)) {
			t.Errorf("the generators ended %s after the window opened, want at its end, %s after", run.done.Sub(st.winStart), end.Sub(st.winStart))
		}
		if !st.winEnd.Equal(end) || !run.meta.WindowEnd.Equal(end) || run.sum.Window != (windowRecord{EndedBy: endedByFile, End: end}) {
			t.Errorf("the window's end is %s, meta.json's %s and summary.json's %+v; want each the file's end %s", st.winEnd, run.meta.WindowEnd, run.sum.Window, end)
		}
		window := 0
		for _, w := range st.pops[0].writes.snapshot() {
			at := time.Unix(0, w.Scheduled)
			if !at.Before(end) || w.InWindow != !at.Before(st.winStart) {
				t.Errorf("a write scheduled %s after the window opened is in the window: %t; the window is [0, %s)", at.Sub(st.winStart), w.InWindow, end.Sub(st.winStart))
			}
			if w.InWindow {
				window++
			}
		}
		f := st.arrivals()
		scheduled := 0
		for _, s := range f.Window {
			scheduled += s.of(paceRequests).scheduled
		}
		length := end.Sub(st.winStart)
		if window == 0 || len(f.Window) != wholeSeconds(length) || scheduled != len(st.pops[0].reqs.recs.snapshot()) {
			t.Errorf("the window holds %d writes, arrivals.json %d window seconds with %d requests against %d records; want the %s window's",
				window, len(f.Window), scheduled, len(st.pops[0].reqs.recs.snapshot()), length)
		}
		if got, want := run.sum.Requests.SentPerS, float64(run.sum.Requests.Sent)/length.Seconds(); run.sum.Requests.Sent == 0 || got != want || len(run.sum.Minutes) != 1 {
			t.Errorf("summary.json sends %g requests a second over %d minutes, want %g, its %d over the %s window, in its one minute", got, len(run.sum.Minutes), want, run.sum.Requests.Sent, length)
		}
		if !st.inWindow(end.Add(-time.Millisecond)) || st.inWindow(end) {
			t.Errorf("the window's rule does not end the window at %s", end)
		}
	})
}

func TestTheWindowRunsItsDurationWithoutItsEndFile(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		run := runWindowEndStep(t, time.Second, -1)
		st := run.st
		end, by := st.windowEnd.endedAs()
		want := st.winStart.Add(time.Second)
		if by != windowEndedByDuration || !end.Equal(want) || !run.meta.WindowEnd.Equal(want) || run.sum.Window != (windowRecord{EndedBy: windowEndedByDuration, End: want}) {
			t.Errorf("the window ended at %s by %q, meta.json's at %s and summary.json's %+v; want each at -duration, %s", end, by, run.meta.WindowEnd, run.sum.Window, want)
		}
		if f := st.arrivals(); len(f.Window) != 1 {
			t.Errorf("arrivals.json holds %d window seconds, want the 1 of -duration", len(f.Window))
		}
	})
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

func TestRunMetadataKeepsTheLoadtestImagesOwnBuildStamp(t *testing.T) {
	image := "example.invalid/loadtest@sha256:" + strings.Repeat("b", 64)
	commit := strings.Repeat("c", 40)
	t.Setenv("LOADTEST_IMAGE_REF", image)
	t.Setenv("LOADTEST_CLUSTER_COMMIT", commit)
	cfg := runConfig{buildCommit: strings.Repeat("a", 40), boxBusyBefore: 0, ep: endpoints{pg: "postgres://127.0.0.1:1/none?connect_timeout=1"}}
	meta := collectMeta(t.Context(), cfg, log.New(io.Discard, "", 0))
	b, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(b, &fields); err != nil {
		t.Fatal(err)
	}
	if string(fields["harness_image_ref"]) != fmt.Sprintf("%q", image) || string(fields["harness_commit"]) != fmt.Sprintf("%q", commit) {
		t.Fatalf("run metadata omitted the image's build stamp: %s", b)
	}
	t.Setenv("LOADTEST_CLUSTER_COMMIT", "")
	meta = collectMeta(t.Context(), cfg, log.New(io.Discard, "", 0))
	b, _ = json.Marshal(meta)
	_ = json.Unmarshal(b, &fields)
	if string(fields["harness_commit"]) == fmt.Sprintf("%q", cfg.buildCommit) {
		t.Fatalf("missing harness commit guessed from server: %s", b)
	}
}

func TestRunRefusesAnImageReferenceWithoutItsDigest(t *testing.T) {
	for _, image := range []string{"example.invalid/loadtest:latest", "not-an-image"} {
		err := runLoad([]string{"-harness-image-ref", image})
		if err == nil || !strings.Contains(err.Error(), "-harness-image-ref") {
			t.Fatalf("image %q: %v, want refusal naming the missing digest", image, err)
		}
	}
}

func TestRunLoadChecksStepNameBeforeLoadingInputs(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	tokenFile := credentialFileAt(t, "token", "fixture-token\n")
	for _, source := range []string{sourceRequests, sourceReplay} {
		for _, explicit := range []bool{false, true} {
			for _, tc := range []struct {
				name, step, sequence string
				accepted             bool
			}{
				{"boundary", strings.Repeat("s", 184), "", true},
				{"one byte over", strings.Repeat("s", 185), "", false},
				{"reference seq7 clipped at 259 bytes", strings.Repeat("s", 214), "", false},
				{"conditional seq10000 clipped at 257 bytes", strings.Repeat("s", 200), "", false},
				{"conditional seq10 becomes validated", strings.Repeat("s", 214), "10", false},
				{"conditional seq1000 becomes validated", strings.Repeat("s", 212), "1000", false},
				{"space", "two words", "", false},
				{"non-ASCII", "café", "", false},
			} {
				t.Run(fmt.Sprintf("%s/explicit=%t/%s", source, explicit, tc.name), func(t *testing.T) {
					if tc.sequence != "" {
						agent := "loadgen/1 " + tc.step + " " + tc.sequence + " " + conditionalUnvalidatedAgent
						clipped := accesslog.Clip(agent)
						_, _, tag, ok := requestAgentParts(clipped)
						if len(agent) != 268 || len(clipped) != 256 || !ok || tag != conditionalAgent {
							t.Fatalf("collision fixture: %d-byte agent clipped to %q, parsed tag %q valid %t", len(agent), clipped, tag, ok)
						}
					}
					dir := t.TempDir()
					out := filepath.Join(dir, tc.step)
					args := []string{"-allow-foreign", "-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:1",
						"-nats", "nats://127.0.0.1:1", "-nats-mon", "http://127.0.0.1:1", "-pprof", "http://127.0.0.1:1",
						"-pg", "postgres://postgres@127.0.0.1:1/dispatch", "-token-file", tokenFile, "-listener-token-file", tokenFile,
						"-events", "0", "-requests", "0", "-source", source, "-out", out}
					if explicit {
						out = filepath.Join(dir, "step")
						args = append(args, "-name", tc.step, "-out", out)
					}
					missing := filepath.Join(dir, "absent-copy.json")
					if source == sourceRequests {
						args = append(args, "-sessions", "1")
					}
					args = append(args, "-copy-meta", missing)
					err := runLoad(args)
					if tc.accepted {
						if err == nil || !strings.Contains(err.Error(), missing) {
							t.Fatalf("boundary name did not reach input loading: %v", err)
						}
					} else if err == nil || !strings.Contains(err.Error(), "-name") || !strings.Contains(err.Error(), "184") {
						t.Fatalf("invalid step name: %v, want a -name refusal with the size bound", err)
					}
					if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
						t.Errorf("launch created its output before refusing: %v", err)
					}
				})
			}
		}
	}
}
