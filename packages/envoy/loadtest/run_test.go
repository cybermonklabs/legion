package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/accesslog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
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
						clipped := accesslog.ClipShown(agent)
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

const (
	ungroupedReads    = "1 cli agent GET /api/v2/projects"
	equalGroupReads   = "1 loop agent GET /api/v2/projects group=1\n1 loop agent GET /api/v2/issues/{key} group=2"
	unequalGroupReads = "2 loop agent GET /api/v2/issues/{key}/comments\n2 loop agent GET /api/v2/projects group=1\n6 loop agent GET /api/v2/issues/{key} group=2"
	sharedGroupReads  = "2 loop agent GET /api/v2/issues/{key}/comments\n4 loop agent GET /api/v2/projects group=1\n4 loop agent GET /api/v2/issues/{key} group=2"
)

func tenMinuteReadStep(t *testing.T, baselinePerS float64, factors, loopReads string) *step {
	t.Helper()
	sched, err := parseSchedule(factors)
	if err != nil {
		t.Fatal(err)
	}
	baseline, err := parseRouteMix("baseline", ungroupedReads)
	if err != nil {
		t.Fatal(err)
	}
	loop, err := parseRouteMix("loop", loopReads)
	if err != nil {
		t.Fatal(err)
	}
	st := newStep(runConfig{bothSeeds: true, sessions: 1, requests: baselinePerS + 50, baselineRequests: baselinePerS,
		warmup: 2 * time.Minute, groupWarmup: 2 * time.Minute, duration: 10 * time.Minute, schedule: sched,
		baselineRoutes: baseline, routes: loop, loop: eventTestSeed(t)}, planFixtureSeed(1), log.New(io.Discard, "", 0), 0)
	st.openWindow(time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC))
	for _, p := range st.pops {
		p.reqs = &requestLoad{}
	}
	return st
}

func TestRequestTargetCountsOnlyTheRateOfJudgedSpans(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                  string
		baselinePerS          float64
		factors, loopReads    string
		baseline, loop, total float64
	}{
		{"no group, constant rate", 100, "", ungroupedReads, 100, 50, 150},
		{"no group, changing rate", 100, "1x:4m,0.1x:2m,1x:4m", ungroupedReads, 82, 41, 123},
		{"groups, constant rate", 100, "", sharedGroupReads, 80, 24, 104},
		{"groups, idle baseline", 0, "", sharedGroupReads, 0, 24, 24},
		{"groups, low rate inside the excluded warm-up", 100, "1x:4m,0.1x:2m,1x:4m", equalGroupReads, 80, 20, 100},
		{"groups, high rate inside the excluded warm-up", 100, "1x:4m,3x:2m,1x:4m", equalGroupReads, 80, 20, 100},
		{"groups, low rate in the judged spans", 100, "0.1x:4m,1x:2m,0.1x:4m", equalGroupReads, 8, 2, 10},
		{"groups, rate change inside a judged span", 100, "1x:2m,2x:8m", unequalGroupReads, 140, 44, 184},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := tenMinuteReadStep(t, tc.baselinePerS, tc.factors, tc.loopReads)
			if got := st.requestTarget(); math.Abs(got-tc.total) > 1e-9 {
				t.Errorf("the step's target is %g requests/s, want %g", got, tc.total)
			}
			want := map[string]float64{populationBaseline: tc.baseline, populationLoop: tc.loop}
			for _, p := range st.populationSummaries(nil, nil, nil, nil, 600) {
				if got := p.Requests.TargetPerS; math.Abs(got-want[p.Name]) > 1e-9 {
					t.Errorf("the %s population's target is %g requests/s, want %g", p.Name, got, want[p.Name])
				}
			}
		})
	}
}

func TestAStepShortOfItsJudgedTargetIsBelowTarget(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name           string
		baseline, loop int
		below          bool
	}{
		{"90 of 100 requests/s", 72, 18, true},
		{"100 of 100 requests/s", 80, 20, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := tenMinuteReadStep(t, 100, "1x:4m,0.1x:2m,1x:4m", equalGroupReads)
			for i, perS := range []int{tc.baseline, tc.loop} {
				st.pops[i].rs = slices.Repeat([]reqRec{{route: "GET /api/v2/projects", status: 200}}, perS*600)
			}
			step := summarizeRequests(slices.Concat(st.pops[0].rs, st.pops[1].rs), 0, nil, st.requestTarget(), 600)
			if step.BelowTarget != tc.below {
				t.Errorf("the step sent %g of %g requests/s and reports below_target %t, want %t", step.SentPerS, step.TargetPerS, step.BelowTarget, tc.below)
			}
			for _, p := range st.populationSummaries(nil, nil, nil, nil, 600) {
				if q := p.Requests; q.BelowTarget != tc.below {
					t.Errorf("the %s population sent %g of %g requests/s and reports below_target %t, want %t", p.Name, q.SentPerS, q.TargetPerS, q.BelowTarget, tc.below)
				}
			}
		})
	}
}
