package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/logtest"
)

// TestAForeignRunsMetaHoldsNoTokenOrPassword: under -allow-foreign the URLs are flags and the
// tokens come from files, and meta.json records them as the normalized flag list: each token file
// as its path alone, each URL without its userinfo, the user too, since nats.go takes a user with
// no password as the auth token; a comma-separated -nats server list loses every element's, and
// -pg is recorded from pgx's own parse as its hosts, ports and database alone. A -pg that sets a
// password is refused before a run records anything (readCredentials), and the cases below that
// give one hold the redactor itself to every spelling of it, since a URL read from -pg-file is
// recorded through the same redactEndpoint. Neither meta.json nor the log holds a token, a
// password or a NATS token user.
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
		// Fragments of a case's own credentials, found in no output. meta.json and the log
		// also hold text this machine supplies: the temporary root's path, the CPU model, the
		// kernel release, and the login name and the resolver's address in pgx's connect
		// error. Only the root's path changes between runs, in one run of decimal digits -
		// os.MkdirTemp writes a uint32, so at most ten of them, between the test's name and a
		// "/" - so every fragment here holds a character that is not a digit, or more than
		// ten digits. A shorter run of digits, "123", matched that path by chance and failed
		// the test at random on any pull request.
		secrets []string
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
			// A -nats URL whose user is the NATS token.
			args: []string{"-allow-foreign", "-token-file", agentFile, "-listener-token-file", listenerFile, "-nats", "nats://" + natsToken + "@127.0.0.1:3"},
			want: []string{"-allow-foreign=true", "-listener-token-file=" + listenerFile, "-nats=nats://127.0.0.1:3", "-token-file=" + agentFile},
		},
		{
			// A -nats server list and a -pg host list, credentials in more than the first element.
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
			// A -pg password or password parameter with a comma, which pgx reads whole: the
			// value is one URL, not a list, and no fragment of the password is recorded. The
			// password starts with digits, which net/url reads as a port, so a redactor built
			// on net/url parses this value and records the fragment instead of refusing it.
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
			// pgx ends the userinfo at the first @ before any /, so a # or ? in the password
			// stays in it, where net/url would read a fragment or a query.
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
			// pgx splits the query at & alone and reads no fragment, so ; and # stay in the
			// password parameter; sslpassword is a secret too.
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
		// The endpoints hold the tokens as readCredentials reads them out of the two files.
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

// TestMetaRecordsTheLoopListenersWithoutCredentials: -loop-listeners is a list of listener URLs,
// and meta.json records every element of it without its userinfo, as it records the endpoint
// flags (TestAForeignRunsMetaHoldsNoTokenOrPassword).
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

// specLoopRouteMixName is the committed route mix of the Verified Linux spec loop, which a step
// runs with -route-mix; the step gives it by path, as run-step.sh gives any route mix of its own.
const specLoopRouteMixName = "routes-spec-loop-2026-11-03.txt"

// planFixtureSeed is a small seed: n issues in key order, each with the quotes and the root
// comment ids every event kind needs, and its own spec document.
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

// loopTestSeedProposals are three proposals of the shape the loop holds: one the driver is live on,
// with part documents, spare quote rows, review pages, a review index and threads of both kinds;
// one with a part document and threads but no review; and one with no requirement id at all, which
// 336 of the loop's 891 rows have. The requirement ids are the weights a read or a write lands by.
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

// loopTestSeed is that seed, prepared: the weighted draws are built and the proposals with no
// issue key are gone, as a step's own seed is when it starts.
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

// twoPopulationStep is a step driven at both seeds: production's own load from seed.json with
// the production mix and the production routes loadgen holds embedded, and the spec loop's from
// the loop seed with the loop mix and the loop's own route mix. It is the step vm.sh runs at a
// factor: -events and -requests are the totals, -baseline-events and -baseline-requests the
// portion production's own population sends.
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
	// runLoad's config for -loop-seed with -loop-event-mix, -event-mix left at its default.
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
	// Each config is runLoad's: the loop seed alone with -loop-event-mix and -event-mix left at
	// its default, and seed.json alone, where loopMix is mix.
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
		// summary.json's config is this object as it is marshalled.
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
	cancel() // the probe does no real work; only its client is under test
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

// TestTheWarmUpEndsAtItsFirstLookThatFindsTheEndFile: a warm-up with an end file ends at its first
// look from its minimum on that finds the file, at the minimum for a file there from the start and
// at the look after it appeared for a later one, and at its bound, ended by it, for a file that
// never appears; without an end file it is its bound exactly.
func TestTheWarmUpEndsAtItsFirstLookThatFindsTheEndFile(t *testing.T) {
	const minimum, every, late = 200 * time.Millisecond, 20 * time.Millisecond, 500 * time.Millisecond
	watch := func(t *testing.T, file string, bound time.Duration) (*spanEnd, time.Time) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), bound+10*time.Second)
		t.Cleanup(cancel)
		g := newWarmupGate(time.Now(), minimum, bound, file, every)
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
		file := filepath.Join(t.TempDir(), "warm")
		if err := os.WriteFile(file, nil, 0o644); err != nil {
			t.Fatal(err)
		}
		g, end := watch(t, file, 5*time.Second)
		ended(t, g, endedByFile, 5*time.Second)
		if took := end.Sub(g.start); took < minimum || took > minimum+late {
			t.Errorf("the warm-up ended %s after its start, want at its minimum %s, the first look", took, minimum)
		}
	})
	t.Run("a file that appears after the minimum", func(t *testing.T) {
		file := filepath.Join(t.TempDir(), "warm")
		appeared := make(chan time.Time, 1)
		time.AfterFunc(600*time.Millisecond, func() {
			at := time.Now()
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Error(err)
			}
			appeared <- at
		})
		g, end := watch(t, file, 5*time.Second)
		ended(t, g, endedByFile, 5*time.Second)
		if at := <-appeared; end.Before(at) || end.Sub(at) > late {
			t.Errorf("the warm-up ended at %s, the file appeared at %s; want the first look after it", end, at)
		}
	})
	t.Run("a file that never appears", func(t *testing.T) {
		g, end := watch(t, filepath.Join(t.TempDir(), "warm"), 400*time.Millisecond)
		r := ended(t, g, warmupEndedByBound, 400*time.Millisecond)
		if !end.Equal(g.start.Add(400*time.Millisecond)) || !r.End.Equal(end) {
			t.Errorf("the warm-up ended at %s (recorded %s), want its bound %s", end, r.End, g.start.Add(400*time.Millisecond))
		}
	})
	t.Run("no end file", func(t *testing.T) {
		g := newWarmupGate(time.Now(), minimum, 400*time.Millisecond, "", every)
		end, ok := g.ended()
		ended(t, g, warmupEndedByBound, 400*time.Millisecond)
		if !ok || !end.Equal(g.start.Add(400*time.Millisecond)) {
			t.Errorf("a warm-up without an end file ends at %s (%t), want its bound from the start", end, ok)
		}
	})
}

// TestTheWindowOpensWhereTheWarmUpEnded: under -warmup-end-file the step's window opens at the look
// that found the file, not at -warmup. The event writes before it are the warm-up's and those from
// it the window's, time for time the schedule the open loop draws with the window there, its
// -schedule factors from that start too, and none is -duration past it; the pacers count the
// warm-up to it and the window from it, the window's rule holds the dashboard's frames and the
// samples to it, and summary.json records the warm-up.
func TestTheWindowOpensWhereTheWarmUpEnded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusCreated)
		}
		fmt.Fprint(w, `{}`)
	}))
	defer srv.Close()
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
		ep: endpoints{dispatch: srv.URL, pg: "postgres://127.0.0.1:1/none?connect_timeout=1"}}
	lg := log.New(io.Discard, "", 0)
	st := newStep(cfg, planFixtureSeed(8), lg, 1)
	p := st.pops[0]
	a := newAPI(srv.URL, "token", 64)
	p.wr = newWriter(a, p.sf, p.loop, 1, lg)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st.openWindow(time.Now())
	if _, ok := st.warm.ended(); ok {
		t.Fatal("the window opened as the step started, before the warm-up's minimum")
	}
	go st.warm.watch(ctx)
	time.AfterFunc(700*time.Millisecond, func() {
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
	if took := ws.Sub(st.start); rec.EndedBy != endedByFile || !rec.End.Equal(ws) || took < 700*time.Millisecond || took > 3*time.Second {
		t.Fatalf("the warm-up ended %s after the start (%+v), want by the file, at the first look after it appeared at 700ms", took, rec)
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
}

// TestTheEndFileFlagsAreRefusedByName: a -warmup-min past -warmup, and -warmup-end-file or
// -window-end-file with a workload whose schedule is fixed at the step's start (-source replay,
// -editors, -unit-starts), are each refused before the first connection, naming the flag; a step
// with both end files and a minimum within its bound is refused by none of them.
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

// TestAWarmUpWithoutAnEndFileWaitsForEachTimeInIt: a warm-up whose end is set from its start still
// waits for each time inside it, and a time at its end is not in it.
func TestAWarmUpWithoutAnEndFileWaitsForEachTimeInIt(t *testing.T) {
	g := newWarmupGate(time.Now(), 0, time.Second, "", endFilePoll)
	at := time.Now().Add(200 * time.Millisecond)
	if !g.waitBefore(context.Background(), at) || time.Now().Before(at) {
		t.Errorf("waitBefore returned at %s, want at %s, the time it waited for", time.Now(), at)
	}
	if g.waitBefore(context.Background(), g.start.Add(time.Second)) {
		t.Error("the warm-up's end is inside it")
	}
}

// windowEndRun is a synthetic step of a 200 ms warm-up and a window under -window-end-file: the
// step, when its generators ended, when the file appeared, its meta.json window and summary.json.
type windowEndRun struct {
	st             *step
	done, appeared time.Time
	meta           metaFile
	sum            summary
}

// runWindowEndStep runs a windowEndRun with a window of duration whose end file appears appearAt
// after the window opens, or never for a negative appearAt.
func runWindowEndStep(t *testing.T, duration, appearAt time.Duration) windowEndRun {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			w.WriteHeader(http.StatusCreated)
		}
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(srv.Close)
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
		ep: endpoints{dispatch: srv.URL, pg: "postgres://127.0.0.1:1/none?connect_timeout=1"}}
	lg := log.New(io.Discard, "", 0)
	st := newStep(cfg, planFixtureSeed(8), lg, 1)
	p := st.pops[0]
	a := newAPI(srv.URL, "token", 64)
	p.wr = newWriter(a, p.sf, p.loop, 1, lg)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	st.openWindow(time.Now())
	go st.windowEnd.watch(ctx)
	appeared := make(chan time.Time, 1)
	if appearAt >= 0 {
		time.AfterFunc(time.Until(st.winStart.Add(appearAt)), func() {
			at := time.Now()
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Error(err)
			}
			appeared <- at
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

// TestTheWindowEndsAtTheLookThatFindsItsEndFile: under -window-end-file the window ends at the
// first look from its opening on that finds the file, not at -duration. The generators stop there:
// no write is scheduled past it and every one from the window's start is the window's; the pacers'
// window, the window's rule, the minutes and the request rate end there; and meta.json's
// window_end and summary.json's window hold that end, by the file.
func TestTheWindowEndsAtTheLookThatFindsItsEndFile(t *testing.T) {
	run := runWindowEndStep(t, 6*time.Second, 700*time.Millisecond)
	st := run.st
	end, by := st.windowEnd.endedAs()
	if by != endedByFile || end.Before(run.appeared) || end.Sub(run.appeared) > 500*time.Millisecond {
		t.Fatalf("the window ended at %s by %q, the file appeared at %s; want it ended by the file at the first look after it", end, by, run.appeared)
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
}

// TestTheWindowRunsItsDurationWithoutItsEndFile: a window whose end file never appears runs
// -duration, and meta.json and summary.json say it ended by its duration.
func TestTheWindowRunsItsDurationWithoutItsEndFile(t *testing.T) {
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
}
