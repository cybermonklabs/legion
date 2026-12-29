package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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

func TestJudgedShareScalesUngroupedBaselineByGroupJudgedSpans(t *testing.T) {
	t.Parallel()
	winStart := time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)
	winEnd := winStart.Add(10 * time.Minute)
	baseline := &population{name: "baseline", requests: 100, routes: routeMix{total: 10}}
	emptyBaseline := &population{name: "empty", requests: 0, routes: routeMix{}}
	grouped := &population{name: "loop", requests: 50, routes: routeMix{total: 10, groups: []float64{2, 4, 4}}}
	st := &step{
		winStart: winStart,
		winEnd:   winEnd,
		groups:   groupSpans(2, winStart, winEnd, 2*time.Minute),
		pops:     []*population{baseline, grouped},
	}
	if got := st.judgedShare(baseline); math.Abs(got-0.8) > 1e-9 {
		t.Fatalf("ungrouped baseline judgedShare = %g, want 0.8 (8m judged of 10m window)", got)
	}
	if got := st.judgedShare(emptyBaseline); math.Abs(got-0.8) > 1e-9 {
		t.Fatalf("empty ungrouped baseline judgedShare = %g, want 0.8", got)
	}
	if got := st.judgedShare(grouped); math.Abs(got-0.48) > 1e-9 {
		t.Fatalf("grouped loop judgedShare = %g, want 0.48", got)
	}
	if got := st.requestTarget(); math.Abs(got-104) > 1e-9 {
		t.Fatalf("requestTarget = %g, want 104 (100*0.8 + 50*0.48)", got)
	}
}
