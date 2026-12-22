package main

import (
	"cmp"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"maps"
	"math"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// arrivals runs openLoop over times in the past, so it never sleeps, and records each arrival:
// whether it is in the window, and the plan that fire draws from the stream after it.
func arrivals(seed uint64, rate float64, start, winStart, winEnd time.Time) (in []bool, plans []uint64) {
	openLoop(context.Background(), seed, 1, ratePlan(rate, start, winStart, nil), winStart, winEnd, func(r *rand.Rand, _ time.Time, inWindow bool) {
		in = append(in, inWindow)
		plans = append(plans, r.Uint64())
	})
	return in, plans
}

func TestOpenLoopSchedule(t *testing.T) {
	start := time.Now().Add(-2 * time.Hour)
	winStart, winEnd := start.Add(40*time.Second), start.Add(100*time.Second)
	const rate = 100.0

	in, plans := arrivals(7, rate, start, winStart, winEnd)
	againIn, againPlans := arrivals(7, rate, start, winStart, winEnd)
	if !slices.Equal(in, againIn) || !slices.Equal(plans, againPlans) {
		t.Fatal("one seed gave two schedules")
	}
	if _, otherPlans := arrivals(8, rate, start, winStart, winEnd); slices.Equal(plans, otherPlans) {
		t.Fatal("another seed gave the same schedule")
	}

	// A Poisson schedule: about rate arrivals per second from start to the window end, and the
	// window's share of them about its share of that time.
	span := winEnd.Sub(start).Seconds()
	if want := rate * span; math.Abs(float64(len(in))-want) > 0.05*want {
		t.Fatalf("%d arrivals over %.0f s at %g/s, want about %.0f", len(in), span, rate, want)
	}
	inWindow := 0
	for _, x := range in {
		if x {
			inWindow++
		}
	}
	share, want := float64(inWindow)/float64(len(in)), winEnd.Sub(winStart).Seconds()/span
	if math.Abs(share-want) > 0.03 {
		t.Fatalf("%.3f of the arrivals are in the window, want about %.3f", share, want)
	}

	if in, _ := arrivals(7, 0, start, winStart, winEnd); len(in) != 0 {
		t.Fatalf("a rate of 0 fired %d arrivals", len(in))
	}
}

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

// TestStepFailsWhenItsCommitRowsWereNotRead: the committed, receipt and delivery columns depend on
// the commit rows, so a step whose read of them failed fails, naming it; a failed read of the other
// probes marks its own table and does not fail the step.
func TestStepFailsWhenItsCommitRowsWereNotRead(t *testing.T) {
	const commitsErr = `read public.loadtest_event_commits (is commit-trigger.sql installed?): ERROR: relation "public.loadtest_event_commits" does not exist (SQLSTATE 42P01)`
	err := stepFailure(summary{Events: eventsSummary{CommitsError: commitsErr}})
	if err == nil {
		t.Fatal("a step whose commit rows were not read does not fail")
	}
	if !strings.Contains(err.Error(), commitsErr) || !strings.Contains(err.Error(), "events.commits_error") {
		t.Fatalf("error %q does not name the commit-row read and its summary.json key", err)
	}

	gone := stackExit{Name: "dispatch", PID: 4242, FirstSeenGone: time.Date(2026, 10, 27, 9, 0, 15, 0, time.UTC)}
	both := stepFailure(summary{Events: eventsSummary{CommitsError: commitsErr}, StackExits: []stackExit{gone}})
	if both == nil || !strings.Contains(both.Error(), "pid 4242") || !strings.Contains(both.Error(), commitsErr) {
		t.Fatalf("error %v does not name both the stack exit and the commit-row read", both)
	}

	otherReads := summary{
		Resources:       &resourcesSummary{PGReadErrors: 5, PprofReadErrors: 2, XIDReadError: "xid probe: failed to connect"},
		CommitOrderLock: lockSummary{Errors: 1},
		UngrantedLocks:  ungrantedSummary{Errors: 160},
	}
	if err := stepFailure(otherReads); err != nil {
		t.Fatalf("failed reads that feed no committed, receipt or delivery column fail the step: %v", err)
	}
}

// TestTheReportCarriesTheStreamsConsumersAndRefusesAStepThatGrewAboveTwiceItsSessions: the step's
// report holds ENVOY_NOTIFICATIONS's own consumer_count at the step's start and at its end,
// beside the sessions the step registered; a step whose end count stands more than twice those
// sessions above its start count fails and names the difference, the bound and the sessions, one
// at the bound passes, a step whose start or end read failed is neither judged on a difference
// the run cannot take nor read as a stream that held none, and the standing consumers a step
// inherits never refuse it, however few sessions it registered.
func TestTheReportCarriesTheStreamsConsumersAndRefusesAStepThatGrewAboveTwiceItsSessions(t *testing.T) {
	count := func(n int) *int { return &n }
	report := func(name string, registered int, c streamConsumers) summary {
		return summary{Config: summaryConfig{Step: name, Sessions: registered},
			Sessions: sessionsSummary{Registered: registered, StreamConsumers: c}}
	}
	churn := report("churn", 1000, streamConsumers{Start: count(2), End: count(2003)})
	err := stepFailure(churn)
	if err == nil {
		t.Fatal("a step that gained 2,001 consumers against the 1,000 sessions it registered does not fail")
	}
	for _, want := range []string{bus.Stream, "2001", "2000", "1000", "sessions.stream_consumers"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the failure %q does not name %q: the difference, the bound it passed, the sessions and the key that holds the counts", err, want)
		}
	}
	if err := stepFailure(report("fleet", 1000, streamConsumers{Start: count(2), End: count(2002)})); err != nil {
		t.Errorf("a step that gained twice the sessions it registered fails: %v", err)
	}
	// The listener's durable and Dispatch's consumer stand through every step: the old rule,
	// which judged the end count alone, refused this healthy one-session step at 3 against 2.
	if err := stepFailure(report("one", 1, streamConsumers{Start: count(2), End: count(3)})); err != nil {
		t.Errorf("a step of one session fails on the consumers that stood before it: %v", err)
	}

	unread := report("unread", 1000, streamConsumers{Start: count(2), EndError: "stream info ENVOY_NOTIFICATIONS: nats: timeout"})
	if err := stepFailure(unread); err != nil {
		t.Errorf("a step whose end read failed fails on a count the run does not have: %v", err)
	}
	unstarted := report("unstarted", 1000, streamConsumers{StartError: "stream info ENVOY_NOTIFICATIONS: nats: timeout", End: count(9000)})
	if err := stepFailure(unstarted); err != nil {
		t.Errorf("a step whose start read failed is judged on a difference the run cannot take: %v", err)
	}
	none := summary{Config: summaryConfig{Step: "none"}, Sessions: sessionsSummary{StreamConsumers: streamConsumers{Start: count(2), End: count(3)}}}
	if err := stepFailure(none); err != nil {
		t.Errorf("a step that registered no session, and so gives the rule no denominator, fails: %v", err)
	}

	text := section(renderTables([]stepData{{name: "churn", sum: churn}, {name: "unread", sum: unread}}), "Session delivery, listener and NATS")
	// The stream's own consumers, before the server-wide /jsz count in the next column.
	const streamConsumersCol = 10
	if cells := rowCells(text, "churn"); cells == nil || cells[streamConsumersCol] != "2 / 2,003 (1,000)" {
		t.Errorf("the churning step's row holds no start and end count beside its sessions: %q\n%s", cells, text)
	}
	if cells := rowCells(text, "unread"); cells == nil || cells[streamConsumersCol] != "2 / ? (1,000)" {
		t.Errorf("the step whose end read failed shows a count it never read: %q\n%s", cells, text)
	}
}

// TestMetaRecordsAFailedPostgresVersionRead: meta.json's postgres_version is empty when it could not
// be read, and postgres_version_error says why, so an empty version is never a silent gap.
func TestMetaRecordsAFailedPostgresVersionRead(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	var logged logtest.Buffer
	cfg := runConfig{boxBusyBefore: 0, ep: endpoints{pg: "postgres://postgres@127.0.0.1:1/dispatch?sslmode=disable", pids: map[string]int{}}}
	meta := collectMeta(context.Background(), cfg, log.New(&logged, "", 0))
	if meta.PostgresVersion != "" || meta.PostgresVersionError == "" {
		t.Fatalf("postgres_version %q, postgres_version_error %q: want empty and the error", meta.PostgresVersion, meta.PostgresVersionError)
	}
	b, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"postgres_version_error":`) {
		t.Fatalf("meta.json lacks postgres_version_error:\n%s", b)
	}
}

// TestMetaKeepsTheQuietGatesReadingsBesideBoxBusyBefore: run-step.sh's quiet-box gate passes
// loadgen run every reading it took and its bar, and meta.json keeps the reading the step started
// on (the last), every reading and the bar beside box_busy_before, which stays the reading
// run-step.sh took after the gate. A step run without the gate records null for all three. Flags
// that describe no gate that started a step are refused.
func TestMetaKeepsTheQuietGatesReadingsBesideBoxBusyBefore(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	gate, err := parseBusyGate("0.4200,0.0400", 0.10, true)
	if err != nil {
		t.Fatal(err)
	}
	meta := func(g busyGate) string {
		cfg := runConfig{boxBusyBefore: 0.01, busyGate: g, ep: endpoints{pg: unreachablePG, pids: map[string]int{}}}
		b, err := json.Marshal(collectMeta(context.Background(), cfg, log.New(io.Discard, "", 0)))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	gated := meta(gate)
	if want := `"box_busy_before":0.01,"box_busy_before_window_s":5,"box_busy_gate":0.04,"box_busy_gate_readings":[0.42,0.04],"box_busy_gate_max":0.1,`; !strings.Contains(gated, want) {
		t.Errorf("meta.json lacks %s:\n%s", want, gated)
	}
	ungated := meta(busyGate{})
	if want := `"box_busy_before":0.01,"box_busy_before_window_s":5,"box_busy_gate":null,"box_busy_gate_readings":null,"box_busy_gate_max":null,`; !strings.Contains(ungated, want) {
		t.Errorf("meta.json of a step run without the gate lacks %s:\n%s", want, ungated)
	}

	if g, err := parseBusyGate("", -1, false); err != nil || len(g.readings) != 0 {
		t.Errorf("no gate flags parsed to %+v, %v; want no gate", g, err)
	}
	if g, err := parseBusyGate("0.1000", 0.10, true); err != nil || !slices.Equal(g.readings, []float64{0.1}) {
		t.Errorf("a reading at the bar parsed to %+v, %v; want the gate that started on it", g, err)
	}
	for _, c := range []struct {
		readings string
		bar      float64
		barGiven bool
		want     string
	}{
		{"0.4200", -1, false, "-box-busy-gate needs -box-busy-gate-max"},
		{"", 0.10, true, "-box-busy-gate-max needs -box-busy-gate"},
		{"0.0400", 1.5, true, "-box-busy-gate needs -box-busy-gate-max, a fraction between 0 and 1"},
		{"0.4200,1.5", 0.10, true, `"1.5" is not a fraction between 0 and 1`},
		{"0.4200,", 0.10, true, `"" is not a fraction between 0 and 1`},
		{"0.0400,0.4200", 0.10, true, "ends on 0.42, above -box-busy-gate-max 0.1: the quiet-box gate starts a step only on a reading at or under its bar"},
	} {
		if _, err := parseBusyGate(c.readings, c.bar, c.barGiven); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("-box-busy-gate %q -box-busy-gate-max %g (given %t): refusal %v, want one with %q", c.readings, c.bar, c.barGiven, err, c.want)
		}
	}
}

// cgroupFiles is a cgroup root of the test's own: each file of files, its name a path under the
// root, holding its text.
func cgroupFiles(t *testing.T, files map[string]string) string {
	t.Helper()
	root := t.TempDir()
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

// TestMetaRecordsThePodsCPUQuotaBesideTheTwoLists: meta.json records the CPU quota the pod's
// processes share as its cgroup gives it (cgroup v2's cpu.max text, else cgroup v1's quota and
// period), that quota in whole CPUs, rounded down, as common.sh's quota_cpus counts them, and the
// generator's list beside the server's: a pinned server is throttled with the rest of the pod once
// they together pass the quota. No quota is null CPUs; a pod whose cgroup files cannot be read
// records null for both.
func TestMetaRecordsThePodsCPUQuotaBesideTheTwoLists(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"cgroup v2, a quota of 8", map[string]string{"cpu.max": "800000 100000\n"}, `"cpu_quota":"800000 100000","quota_cpus":8`},
		{"cgroup v2, 2.5 CPUs", map[string]string{"cpu.max": "250000 100000\n"}, `"cpu_quota":"250000 100000","quota_cpus":2`},
		{"cgroup v2, no quota", map[string]string{"cpu.max": "max 100000\n"}, `"cpu_quota":"max 100000","quota_cpus":null`},
		{"cgroup v1, a quota of 3", map[string]string{"cpu/cpu.cfs_quota_us": "300000\n", "cpu/cpu.cfs_period_us": "100000\n"},
			`"cpu_quota":"300000 100000","quota_cpus":3`},
		{"cgroup v1, no quota", map[string]string{"cpu/cpu.cfs_quota_us": "-1\n", "cpu/cpu.cfs_period_us": "100000\n"},
			`"cpu_quota":"-1 100000","quota_cpus":null`},
		{"no cgroup file", nil, `"cpu_quota":null,"quota_cpus":null`},
	} {
		cfg := runConfig{boxBusyBefore: 0, serverCPUs: "0,1", serverCPUCount: 2, generatorCPUs: "2,3,4,5,6,7",
			cgroupRoot: cgroupFiles(t, c.files), ep: endpoints{pg: unreachablePG, pids: map[string]int{}}}
		b, err := json.Marshal(collectMeta(context.Background(), cfg, log.New(io.Discard, "", 0)))
		if err != nil {
			t.Fatal(err)
		}
		if want := `"server_cpus":"0,1","server_cpu_count":2,"generator_cpus":"2,3,4,5,6,7",` + c.want; !strings.Contains(string(b), want) {
			t.Errorf("%s: meta.json lacks %s:\n%s", c.name, want, b)
		}
	}
}

// TestSummaryCarriesThePodsThrottlingOverTheWindow: the pod's cgroup cpu.stat, read at the
// window's start and at its end, gives summary.json how often and how long CFS stopped the pod's
// processes over the window: cgroup v2's nr_throttled and throttled_usec, cgroup v1's nr_throttled
// and throttled_time in nanoseconds. A cpu.stat not read at either end, or one without those
// counters (the cpu controller off), leaves both null, never 0.
func TestSummaryCarriesThePodsThrottlingOverTheWindow(t *testing.T) {
	v2 := func(periods, usec int64) string {
		return cgroupFiles(t, map[string]string{"cpu.stat": fmt.Sprintf(
			"usage_usec 9000000\nuser_usec 6000000\nsystem_usec 3000000\nnr_periods 900\nnr_throttled %d\nthrottled_usec %d\nnr_bursts 0\nburst_usec 0\n", periods, usec)})
	}
	v1 := func(periods, ns int64) string {
		return cgroupFiles(t, map[string]string{"cpu/cpu.stat": fmt.Sprintf("nr_periods 900\nnr_throttled %d\nthrottled_time %d\n", periods, ns)})
	}
	const unread = `"cpu_throttled_periods":null,"cpu_throttled_ms":null`
	for _, c := range []struct {
		name, start, end, want string
	}{
		{"cgroup v2", v2(40, 1_250_000), v2(52, 1_590_500), `"cpu_throttled_periods":12,"cpu_throttled_ms":340.5`},
		{"cgroup v1", v1(7, 2_000_000_000), v1(9, 2_150_000_000), `"cpu_throttled_periods":2,"cpu_throttled_ms":150`},
		{"never throttled", v2(0, 0), v2(0, 0), `"cpu_throttled_periods":0,"cpu_throttled_ms":0`},
		{"no cpu.stat at the start", cgroupFiles(t, nil), v2(52, 1_590_500), unread},
		{"no cpu.stat at the end", v2(40, 1_250_000), cgroupFiles(t, nil), unread},
		{"the cpu controller off", cgroupFiles(t, map[string]string{"cpu.stat": "usage_usec 9000000\n"}), v2(52, 1_590_500), unread},
	} {
		var r resourcesSummary
		r.CPUThrottledPeriods, r.CPUThrottledMs = throttledOver(readCPUThrottle(c.start), readCPUThrottle(c.end))
		b, err := json.Marshal(r)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(b), c.want) {
			t.Errorf("%s: summary.json's resources lack %s:\n%s", c.name, c.want, b)
		}
	}
}

// TestMetaRecordsTheDispatchBuildOfEveryStep: a step's meta.json names the Dispatch binary it ran
// (bin/envoy-dispatch.json), not only the checkout's commit, so a step run with
// LOADTEST_DISPATCH_COMMIT names the Dispatch it measured. A synthetic step records it too.
func TestMetaRecordsTheDispatchBuildOfEveryStep(t *testing.T) {
	root := t.TempDir()
	t.Setenv("LOADTEST_ROOT", root)
	if err := os.MkdirAll(filepath.Join(root, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	const build = `{"dispatch_commit":"35efd326","dispatch_binary_sha256":"ab12","go_version":"go1.27.1","newest_migration":134}`
	if err := os.WriteFile(filepath.Join(root, "bin", "envoy-dispatch.json"), []byte(build), 0o644); err != nil {
		t.Fatal(err)
	}
	var logged markedLog
	cfg := runConfig{buildCommit: "checkout99", boxBusyBefore: 0, ep: endpoints{pg: unreachablePG, pids: map[string]int{}}}
	meta := collectMeta(context.Background(), cfg, log.New(&logged, "", 0))
	if meta.BuildCommit != "checkout99" {
		t.Fatalf("build_commit %q: want the checkout's commit", meta.BuildCommit)
	}
	if meta.DispatchCommit != "35efd326" || meta.DispatchBinarySHA256 != "ab12" {
		t.Fatalf("dispatch_commit %q, dispatch_binary_sha256 %q: want the build record's", meta.DispatchCommit, meta.DispatchBinarySHA256)
	}
	b, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"dispatch_build":`) || !strings.Contains(string(b), `"go_version":"go1.27.1"`) {
		t.Fatalf("meta.json lacks the whole build record:\n%s", b)
	}
	// No build record: the fields are empty and the log says so, and the step is not stopped.
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	logged.Reset()
	meta = collectMeta(context.Background(), cfg, log.New(&logged, "", 0))
	if meta.DispatchCommit != "" || meta.DispatchBuild != nil || !strings.Contains(logged.String(), "no Dispatch build record") {
		t.Fatalf("without the record: dispatch_commit %q, log %q", meta.DispatchCommit, logged.String())
	}
}

// TestMetaRecordsTheGOMAXPROCSDispatchRunsWith: meta.json's gomaxprocs is read back from the
// running Dispatch's /proc/<pid>/environ, not from a variable of loadgen's own, beside the server
// CPU list and its count. A step pinned to a list whose count Dispatch's GOMAXPROCS is not, or
// whose GOMAXPROCS could not be read, is refused before its window, naming both numbers; one on
// the list's count, or unpinned, is not.
func TestMetaRecordsTheGOMAXPROCSDispatchRunsWith(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	t.Setenv("GOMAXPROCS", "7") // loadgen's own, which is not Dispatch's
	// dispatch starts a process with env, standing in for a running Dispatch.
	dispatch := func(env ...string) int {
		cmd := exec.Command("sleep", "60")
		cmd.Env = append([]string{"PATH=/usr/bin:/bin"}, env...)
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		// Start returns once the exec closes the child's close-on-exec pipe (syscall.forkExec,
		// src/syscall/exec_unix.go). Linux closes that pipe in begin_new_exec (fs/exec.c), before
		// create_elf_tables (fs/binfmt_elf.c) records where the new process's environment lies.
		// Until it does, environ_read (fs/proc/base.c) reads /proc/<pid>/environ as empty. So the
		// helper waits until the process holds the environment it was given, and collectMeta
		// reads that environment only then.
		pid := cmd.Process.Pid
		want := strings.Join(cmd.Environ(), "\x00") + "\x00"
		testwait.Until(t, fmt.Sprintf("/proc/%d/environ to hold %q, the environment the process was given", pid, want), func() (string, bool) {
			b, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
			if err != nil {
				return err.Error(), false
			}
			return fmt.Sprintf("%q", b), string(b) == want
		})
		return pid
	}
	meta := func(serverCPUs string, count, pid int) metaFile {
		cfg := runConfig{boxBusyBefore: 0, serverCPUs: serverCPUs, serverCPUCount: count,
			ep: endpoints{pg: unreachablePG, pids: map[string]int{"dispatch": pid}}}
		return collectMeta(context.Background(), cfg, log.New(io.Discard, "", 0))
	}
	two, thirtyTwo, unset := dispatch("GOMAXPROCS=2"), dispatch("GOMAXPROCS=32"), dispatch()

	onList := meta("0-1", 2, two)
	if onList.GOMAXPROCS != "2" || onList.GOMAXPROCSError != "" || onList.ServerCPUs != "0-1" || onList.ServerCPUCount == nil || *onList.ServerCPUCount != 2 {
		t.Fatalf("meta.json gomaxprocs %q (%q) on server CPUs %q (%v); want 2, Dispatch's own, on 0-1, 2 CPUs",
			onList.GOMAXPROCS, onList.GOMAXPROCSError, onList.ServerCPUs, onList.ServerCPUCount)
	}
	if err := gomaxprocsRefusal(onList); err != nil {
		t.Errorf("a Dispatch on GOMAXPROCS 2 pinned to 2 CPUs is refused: %v", err)
	}
	b, err := json.Marshal(onList)
	if err != nil {
		t.Fatal(err)
	}
	for _, w := range []string{`"gomaxprocs":"2"`, `"server_cpus":"0-1"`, `"server_cpu_count":2`} {
		if !strings.Contains(string(b), w) {
			t.Errorf("meta.json lacks %s:\n%s", w, b)
		}
	}

	for _, c := range []struct {
		name string
		m    metaFile
		want []string
	}{
		{"GOMAXPROCS 32", meta("0-1", 2, thirtyTwo), []string{"refused before the window", "Dispatch runs with GOMAXPROCS 32", "LOADTEST_SERVER_CPUS='0-1', 2 CPUs", "pinned to 2 CPUs with GOMAXPROCS 32 is not the bed any reading names"}},
		{"no GOMAXPROCS", meta("3", 1, unset), []string{"GOMAXPROCS unset", "LOADTEST_SERVER_CPUS='3', 1 CPU:"}},
		{"no Dispatch pid", meta("0-1", 2, 0), []string{"GOMAXPROCS unread (no Dispatch pid"}},
	} {
		err := gomaxprocsRefusal(c.m)
		if err == nil {
			t.Errorf("%s: a Dispatch pinned to %s CPUs is not refused (meta.json gomaxprocs %q)", c.name, c.m.ServerCPUs, c.m.GOMAXPROCS)
			continue
		}
		for _, w := range c.want {
			if !strings.Contains(err.Error(), w) {
				t.Errorf("%s: the refusal %q lacks %q", c.name, err, w)
			}
		}
	}

	unpinned := meta("", 0, thirtyTwo)
	if unpinned.GOMAXPROCS != "32" || unpinned.ServerCPUCount != nil || gomaxprocsRefusal(unpinned) != nil {
		t.Errorf("unpinned: gomaxprocs %q, server_cpu_count %v, refusal %v; want 32, null and none", unpinned.GOMAXPROCS, unpinned.ServerCPUCount, gomaxprocsRefusal(unpinned))
	}
	if b, err := json.Marshal(unpinned); err != nil || !strings.Contains(string(b), `"server_cpus":"","server_cpu_count":null`) {
		t.Errorf("unpinned meta.json %s (%v) lacks an empty server list and a null count", b, err)
	}
}

// TestServerCPUCountComesWithTheList: loadgen run takes the server list's CPU count from
// LOADTEST_SERVER_CPU_COUNT, which stack.sh loadgen sets beside the list; a list without a
// positive count is refused, naming both, and no list needs none.
func TestServerCPUCountComesWithTheList(t *testing.T) {
	if n, err := serverCPUCountOf("", ""); n != 0 || err != nil {
		t.Errorf("no list: %d, %v; want 0 and no error", n, err)
	}
	if n, err := serverCPUCountOf("0-1", "2"); n != 2 || err != nil {
		t.Errorf("0-1 with count 2: %d, %v", n, err)
	}
	for _, count := range []string{"", "0", "two"} {
		if _, err := serverCPUCountOf("0-1", count); err == nil || !strings.Contains(err.Error(), "LOADTEST_SERVER_CPUS='0-1' is set without its CPU count (LOADTEST_SERVER_CPU_COUNT='"+count+"')") {
			t.Errorf("0-1 with count %q: %v; want it refused naming both", count, err)
		}
	}
}

// TestSummarizeRequestsCodesAndTolerated: a non-2xx answer is counted by status and error code,
// and one its action expected (the CLI's own 404) is tolerated, not a failure.
func TestSummarizeRequestsCodesAndTolerated(t *testing.T) {
	read, edit := "GET /api/v1/projects/{project}/architecture-sources [issue-create]", "POST /api/v1/artifacts/{id}/edits [edit]"
	s := summarizeRequests([]reqRec{
		{route: read, status: 404, code: "NOT_FOUND", tolerated: true},
		{route: edit, status: 200},
		{route: edit, status: 400, code: "TARGET_SPANS_BLOCKS"},
		{route: edit, status: 404, code: "TARGET_NOT_FOUND"},
		{route: edit, status: 502},
		{route: edit, transport: true},
	}, 0, nil, 0, 1)
	r, e := s.Routes[read], s.Routes[edit]
	if r.Failures != 0 || r.Tolerated != 1 || r.Codes["404 NOT_FOUND"] != 1 {
		t.Fatalf("tolerated read: %+v", r)
	}
	want := map[string]int{"400 TARGET_SPANS_BLOCKS": 1, "404 TARGET_NOT_FOUND": 1, "502": 1}
	if e.Failures != 4 || e.Tolerated != 0 || !maps.Equal(e.Codes, want) || s.OK2xx != 1 {
		t.Fatalf("edit: %+v, ok_2xx %d", e, s.OK2xx)
	}
	if code := (callResult{status: 400, body: []byte(`{"error":"x","code":"INVALID_OP"}`)}).errorCode(); code != "INVALID_OP" {
		t.Fatalf("errorCode %q", code)
	}
}

// TestLoopStepPlansTheSameWritesAndReadsTwice: a loop step's writes and reads are a pure function
// of its flags and -rng-seed, as a seed.json step's are (TestOpenLoopSchedule): one seed gives one
// plan of writes and one of reads, and another seed gives another.
func TestLoopStepPlansTheSameWritesAndReadsTwice(t *testing.T) {
	ls := loopTestSeed(t)
	mix, err := parseEventMix("spec-loop-2026-11-03")
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix(specLoopRouteMixName)
	if err != nil {
		t.Fatal(err)
	}
	// The step names its mix with -event-mix, as a loop step always has, so runLoad gives the
	// loop population that same mix (loopMix).
	cfg := runConfig{
		sessions: 3, events: 60, requests: 90, warmup: 10 * time.Second, duration: 30 * time.Second,
		mix: mix, loopMix: mix, routes: routes, human: 0.1, rngSeed: 5, loop: ls, loopSeedPath: "loopseed.seed.json",
	}
	plan := func(c runConfig) ([]eventPlan, []string) {
		st := newStep(c, ls.seedFile(), log.New(io.Discard, "", 0), 0)
		// Any start gives the same plan, as plan-docs relies on (planVersionDocs).
		st.openWindow(time.Time{})
		var writes []eventPlan
		st.planWrites(st.pops[0], func(p eventPlan, in bool) {
			if in {
				writes = append(writes, p)
			}
		})
		var reads []string
		openLoopPlan(c.rngSeed, requestStream, st.ratePlan(c.requests), st.winStart, st.winEnd, func(r *rand.Rand, _ time.Time, in bool) bool {
			_, path := st.requestPath(st.pops[0], r)
			if in {
				reads = append(reads, path)
			}
			return true
		})
		return writes, reads
	}
	writes, reads := plan(cfg)
	if len(writes) == 0 || len(reads) == 0 {
		t.Fatalf("the step plans %d writes and %d reads", len(writes), len(reads))
	}
	again, againReads := plan(cfg)
	if !reflect.DeepEqual(writes, again) || !slices.Equal(reads, againReads) {
		t.Fatal("one -rng-seed gave two plans")
	}
	other := cfg
	other.rngSeed = 6
	otherWrites, otherReads := plan(other)
	if reflect.DeepEqual(writes, otherWrites) || slices.Equal(reads, otherReads) {
		t.Fatal("another -rng-seed gave the same plan")
	}
	// What it planned is the loop's: the three kinds, on proposals the kind can be sent to, and
	// reads of the loop's own records with no placeholder left in them.
	for _, p := range writes {
		if p.kind != kindVerdict && p.kind != kindRequirement && p.kind != kindStatus {
			t.Fatalf("the loop mix planned a %s write", p.kind)
		}
		if p.issue < 0 || p.issue >= len(ls.Proposals) {
			t.Fatalf("a write landed on proposal %d of %d", p.issue, len(ls.Proposals))
		}
	}
	for _, path := range reads {
		if strings.ContainsAny(path, "{}") || !strings.HasPrefix(path, "/api/v1/") {
			t.Fatalf("the step planned the read %q", path)
		}
	}
}

// TestLoopSummaryConfigNamesItsSeed: a loop step's summary.json says which seed it ran against and
// which plan that seed was exported from; a step without one carries neither key.
func TestLoopSummaryConfigNamesItsSeed(t *testing.T) {
	ls := loopTestSeed(t)
	cfg := runConfig{loop: ls, loopSeedPath: "/loadtest/loopseed.seed.json"}
	if cfg.loopPlanID() != ls.PlanID {
		t.Fatalf("the step names plan %q, want %q", cfg.loopPlanID(), ls.PlanID)
	}
	if id := (runConfig{}).loopPlanID(); id != "" {
		t.Fatalf("a step without a loop seed names plan %q", id)
	}
	b, err := json.Marshal(summaryConfig{LoopSeed: cfg.loopSeedPath, LoopPlanID: cfg.loopPlanID()})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"loop_seed":"/loadtest/loopseed.seed.json"`) ||
		!strings.Contains(string(b), `"loop_plan_id":"`+ls.PlanID+`"`) {
		t.Fatalf("summary.json's config does not name the seed it ran against:\n%s", b)
	}
	plain, err := json.Marshal(summaryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "loop_seed") || strings.Contains(string(plain), "loop_plan_id") {
		t.Fatalf("a step without a loop seed records one:\n%s", plain)
	}
}

// TestLoopSummaryConfigRecordsItsFactorAndItsGenerator: a step given -loop-factor and
// -generator-role records both, so loadgen curves draws the step at the factor of its grid it
// stood at and can tell whether its own generator was starved; a step given neither carries
// neither key, and the curves read it by its rates as they always have.
func TestLoopSummaryConfigRecordsItsFactorAndItsGenerator(t *testing.T) {
	b, err := json.Marshal(summaryConfig{LoopFactor: 6, GeneratorRole: "vm-gen1"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"loop_factor":6`) || !strings.Contains(string(b), `"generator_role":"vm-gen1"`) {
		t.Fatalf("summary.json's config does not say which factor the step stood at, or which machine sent its load:\n%s", b)
	}
	plain, err := json.Marshal(summaryConfig{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(plain), "loop_factor") || strings.Contains(string(plain), "generator_role") {
		t.Fatalf("a step given neither flag records one:\n%s", plain)
	}
	if got := configFactor(summaryConfig{LoopFactor: 6, RequestsPerS: 60}); got != 6 {
		t.Fatalf("the curves read the recorded step at factor %v, want 6", got)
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

// productionKinds are the five write kinds of a seed.json population, which the loop's seed
// serves none of but the plain comment.
var productionKinds = []string{kindComment, kindAnchored, kindReply, kindEdit, kindUpload}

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

// stepPlan is what one population of a step plans in its window: its in-window writes and the
// paths of its in-window reads.
func stepPlan(st *step, p *population) ([]eventPlan, []string) {
	var writes []eventPlan
	st.planWrites(p, func(plan eventPlan, in bool) {
		if in {
			writes = append(writes, plan)
		}
	})
	var reads []string
	openLoopPlan(st.cfg.rngSeed, p.requestStream, st.ratePlan(p.requests), st.winStart, st.winEnd,
		func(r *rand.Rand, _ time.Time, in bool) bool {
			_, path := st.requestPath(p, r)
			if in {
				reads = append(reads, path)
			}
			return true
		})
	return writes, reads
}

// TestBothSeedsPlanEachPopulationFromItsOwnSeed: a step given -seed with -loop-seed drives two
// populations. Production's own draws its writes from seed.json's issues with -event-mix and its
// reads over the embedded production routes; the loop's draws its writes from the loop seed's
// proposals with -loop-event-mix and its reads over -route-mix. Neither kind nor issue of one
// population is ever drawn for the other, and -events and -requests are the totals the portion
// splits.
func TestBothSeedsPlanEachPopulationFromItsOwnSeed(t *testing.T) {
	sf, ls := planFixtureSeed(8), loopTestSeed(t)
	st, cfg := twoPopulationStep(t, sf, ls)
	if len(st.pops) != 2 || st.pops[0].name != populationBaseline || st.pops[1].name != populationLoop {
		t.Fatalf("the step drives %d populations, want the baseline then the loop", len(st.pops))
	}
	base, loop := st.pops[0], st.pops[1]
	if base.events != 4 || base.requests != 60 || loop.events != 36 || loop.requests != 40 {
		t.Fatalf("baseline %g events/s and %g req/s, loop %g and %g: want the portion and the remainder of %g and %g",
			base.events, base.requests, loop.events, loop.requests, cfg.events, cfg.requests)
	}
	if base.mix.Name != defaultEventMix || loop.mix.Name != loopEventMix {
		t.Fatalf("baseline mix %q, loop mix %q", base.mix.Name, loop.mix.Name)
	}
	if !strings.HasPrefix(base.routes.Source, defaultRouteMixName) || loop.routes.Source != specLoopRouteMixName {
		t.Fatalf("baseline routes %q, want the embedded %s; loop routes %q", base.routes.Source, defaultRouteMixName, loop.routes.Source)
	}
	if base.seedPath != cfg.seedPath || loop.seedPath != cfg.loopSeedPath {
		t.Fatalf("baseline seed %q, loop seed %q", base.seedPath, loop.seedPath)
	}

	baseWrites, baseReads := stepPlan(st, base)
	loopWrites, loopReads := stepPlan(st, loop)
	if len(baseWrites) == 0 || len(loopWrites) == 0 || len(baseReads) == 0 || len(loopReads) == 0 {
		t.Fatalf("the step plans %d and %d writes, %d and %d reads", len(baseWrites), len(loopWrites), len(baseReads), len(loopReads))
	}
	for _, p := range baseWrites {
		if !slices.Contains(productionKinds, p.kind) {
			t.Fatalf("the baseline population planned a %s write, which only the loop seed serves", p.kind)
		}
		if key := base.sf.Issues[p.issue].Key; !strings.HasPrefix(key, "LGA-") {
			t.Fatalf("a baseline write landed on issue %q, which is not seed.json's", key)
		}
	}
	for _, p := range loopWrites {
		if p.kind != kindVerdict && p.kind != kindRequirement && p.kind != kindStatus {
			t.Fatalf("the loop population planned a %s write, which seed.json's mix sends", p.kind)
		}
		if key := loop.sf.Issues[p.issue].Key; !strings.HasPrefix(key, "LOOP-") {
			t.Fatalf("a loop write landed on issue %q, which is not a proposal of the loop seed", key)
		}
	}
	for _, path := range baseReads {
		if strings.Contains(path, "LOOP") || strings.ContainsAny(path, "{}") {
			t.Fatalf("the baseline population planned the read %q", path)
		}
	}
	for _, path := range loopReads {
		if strings.Contains(path, "LGA") || strings.ContainsAny(path, "{}") {
			t.Fatalf("the loop population planned the read %q", path)
		}
	}

	// The negative control: production's own population draws exactly what a step of seed.json
	// alone draws at those rates, on streams 1 and 2, so adding the loop beside it changes
	// neither its schedule nor its draws.
	alone := runConfig{sessions: cfg.sessions, events: cfg.baselineEvents, requests: cfg.baselineRequests,
		warmup: cfg.warmup, duration: cfg.duration, mix: cfg.mix, routes: cfg.baselineRoutes,
		human: cfg.human, rngSeed: cfg.rngSeed, seedPath: cfg.seedPath}
	one := newStep(alone, sf, log.New(io.Discard, "", 0), 0)
	one.openWindow(time.Time{})
	if len(one.pops) != 1 || one.pops[0].eventStream != eventStream || one.pops[0].requestStream != requestStream {
		t.Fatalf("a step given one seed drives %d populations", len(one.pops))
	}
	aloneWrites, aloneReads := stepPlan(one, one.pops[0])
	if !reflect.DeepEqual(baseWrites, aloneWrites) || !slices.Equal(baseReads, aloneReads) {
		t.Fatalf("the baseline population of a two-population step planned %d writes and %d reads, and a step of seed.json alone at its rates planned %d and %d",
			len(baseWrites), len(baseReads), len(aloneWrites), len(aloneReads))
	}
}

// TestOneSeedDrivesOnePopulation: a step given one seed drives one population at the whole of
// -events and -requests, on streams 1 and 2, whichever seed it is, with the mix runLoad checked
// against that seed: -event-mix for seed.json, and for the loop seed the -loop-event-mix the step
// names (loopMix). Its summary carries no populations key: the two-population split changes
// nothing for it.
func TestOneSeedDrivesOnePopulation(t *testing.T) {
	sf, ls := planFixtureSeed(8), loopTestSeed(t)
	mix, err := parseEventMix(defaultEventMix)
	if err != nil {
		t.Fatal(err)
	}
	loopMix, err := parseEventMix(loopEventMix)
	if err != nil {
		t.Fatal(err)
	}
	routes, err := loadRouteMix("")
	if err != nil {
		t.Fatal(err)
	}
	// Each config is runLoad's: a step of seed.json alone has loopMix equal to mix, and a step of
	// the loop seed alone that names -loop-event-mix, with -event-mix at its default, has loopMix
	// from that flag.
	for _, c := range []struct {
		name    string
		cfg     runConfig
		sf      seedFile
		want    string
		wantMix string
	}{
		{name: "seed.json alone", sf: sf, want: populationBaseline, wantMix: mix.Name,
			cfg: runConfig{sessions: 4, events: 40, requests: 100, warmup: time.Second, duration: 10 * time.Second,
				mix: mix, loopMix: mix, routes: routes, rngSeed: 1, seedPath: "/loadtest/seed.json"}},
		{name: "the loop seed alone", sf: ls.seedFile(), want: populationLoop, wantMix: loopMix.Name,
			cfg: runConfig{sessions: 4, events: 40, requests: 100, warmup: time.Second, duration: 10 * time.Second,
				mix: mix, loopMix: loopMix, routes: routes, rngSeed: 1, loop: ls, loopSeedPath: "/loadtest/loopseed.seed.json"}},
	} {
		st := newStep(c.cfg, c.sf, log.New(io.Discard, "", 0), 0)
		if len(st.pops) != 1 {
			t.Fatalf("%s: the step drives %d populations", c.name, len(st.pops))
		}
		p := st.pops[0]
		if p.name != c.want || p.events != c.cfg.events || p.requests != c.cfg.requests {
			t.Fatalf("%s: population %q at %g events/s and %g req/s, want %q at the step's whole rates",
				c.name, p.name, p.events, p.requests, c.want)
		}
		if p.eventStream != eventStream || p.requestStream != requestStream {
			t.Fatalf("%s: the population draws on streams %d and %d, want 1 and 2", c.name, p.eventStream, p.requestStream)
		}
		if p.mix.Name != c.wantMix || p.routes.Source != c.cfg.routes.Source {
			t.Fatalf("%s: the population draws with mix %q and routes %q, want mix %q", c.name, p.mix.Name, p.routes.Source, c.wantMix)
		}
	}
	b, err := json.Marshal(summary{})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "populations") {
		t.Fatalf("a step that drove one population records populations:\n%s", b)
	}
}

// TestLoopOnlyStepDrawsLoopEventMix: a step whose only population is the loop's, and which names
// -loop-event-mix, sends the writes of that mix, the one runLoad checked against the loop seed,
// and none of -event-mix's: every write it plans is a kind -loop-event-mix draws, and it plans
// each of them.
func TestLoopOnlyStepDrawsLoopEventMix(t *testing.T) {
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

// twoSeedFiles writes production's own seed and the loop's in a temporary directory, as a step
// reads them from the machine it runs on, and answers their paths.
func twoSeedFiles(t *testing.T) (seedPath, loopPath string) {
	t.Helper()
	dir := t.TempDir()
	seedPath = filepath.Join(dir, "seed.json")
	loopPath = filepath.Join(dir, loopSeedFileName)
	write := func(path string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write(seedPath, planFixtureSeed(8))
	write(loopPath, &loopSeed{
		Plan: "loopseed.plan.json", PlanID: strings.Repeat("ab", 32) + ".7", Project: "LOOP",
		ThreadsPerProposal: loopThreadSample, SearchTerms: []string{"alpha", "beta", "gamma"},
		StatusTerms: loopStatusNames[:], Proposals: loopTestSeedProposals(),
	})
	return seedPath, loopPath
}

// TestTwoPopulationFlagsAreRefusedByName: every input a two-population step cannot be run with
// is refused before the first connection, naming the flag - a baseline portion above the step's
// total, a -baseline-* without both seeds, a -loop-event-mix without the loop seed, and a mix
// one population's seed cannot serve - and the step the driver runs is refused by none of them.
func TestTwoPopulationFlagsAreRefusedByName(t *testing.T) {
	isolatePG(t)
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	seedPath, loopPath := twoSeedFiles(t)
	out := filepath.Join(t.TempDir(), "step")
	base := []string{
		"-allow-foreign", "-url", "http://127.0.0.1:1", "-listener", "http://127.0.0.1:1",
		"-nats", "nats://127.0.0.1:1", "-nats-mon", "http://127.0.0.1:1", "-pprof", "http://127.0.0.1:1",
		"-pg", "postgres://postgres@127.0.0.1:1/dispatch",
		"-token-file", credentialFileAt(t, "dispatch-token", "t\n"), "-listener-token-file", credentialFileAt(t, "listener-token", "l\n"),
		"-sessions", "4", "-out", out,
	}
	both := []string{"-seed", seedPath, "-loop-seed", loopPath, "-route-mix", specLoopRouteMixName}
	args := func(rest ...string) []string { return append(append(slices.Clone(base), both...), rest...) }
	for _, c := range []struct {
		name string
		args []string
		want string
	}{
		{name: "a baseline portion above the step's events", want: "-baseline-events 40 is more than -events 4",
			args: args("-events", "4", "-requests", "100", "-baseline-events", "40", "-baseline-requests", "60")},
		{name: "a baseline portion above the step's requests", want: "-baseline-requests 100 is more than -requests 60",
			args: args("-events", "40", "-requests", "60", "-baseline-events", "4", "-baseline-requests", "100")},
		{name: "a two-population step with no portion", want: "-baseline-events and -baseline-requests are required",
			args: args("-events", "40", "-requests", "100")},
		{name: "a portion without -seed", want: "-baseline-events applies only with -seed and -loop-seed together",
			args: append(append(slices.Clone(base), "-loop-seed", loopPath, "-event-mix", loopEventMix),
				"-events", "40", "-requests", "100", "-baseline-events", "4")},
		{name: "both portions without a loop seed", want: "-baseline-events and -baseline-requests apply only with -seed and -loop-seed together",
			args: append(append(slices.Clone(base), "-seed", seedPath),
				"-events", "40", "-requests", "100", "-baseline-events", "4", "-baseline-requests", "60")},
		{name: "a loop mix without a loop seed", want: "-loop-event-mix applies only with -loop-seed",
			args: append(append(slices.Clone(base), "-seed", seedPath, "-loop-event-mix", loopEventMix),
				"-events", "40", "-requests", "100")},
		{name: "the loop's mix on production's seed", want: "seed.json holds no review page to write a verdict on",
			args: args("-events", "40", "-requests", "100", "-baseline-events", "4", "-baseline-requests", "60",
				"-event-mix", loopEventMix)},
		{name: "production's mix on the loop seed", want: "a loop seed holds nothing a anchored write reads",
			args: args("-events", "40", "-requests", "100", "-baseline-events", "4", "-baseline-requests", "60",
				"-loop-event-mix", defaultEventMix)},
	} {
		err := runLoad(c.args)
		if err == nil {
			t.Errorf("%s was accepted", c.name)
			continue
		}
		if !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s was refused with %q, which does not name %q", c.name, err, c.want)
		}
	}

	// The negative control: the step vm.sh runs at a factor is refused by none of these. It
	// reads both seeds, checks each mix against its own, and gets as far as the stack guard,
	// which no endpoint of this test answers.
	err := runLoad(args("-events", "40", "-requests", "100", "-baseline-events", "4", "-baseline-requests", "60"))
	if err == nil {
		t.Fatal("a two-population step reached a stack no endpoint of this test serves")
	}
	for _, refusal := range []string{"-baseline-events", "-baseline-requests", "-loop-event-mix", "-seed applies only", "event mix"} {
		if strings.Contains(err.Error(), refusal) {
			t.Fatalf("the step the driver runs was refused: %v", err)
		}
	}
}

func TestRunLoadRefusesScheduleWithReplay(t *testing.T) {
	t.Setenv("LOADTEST_ROOT", t.TempDir())
	err := runLoad([]string{"-source", "replay", "-schedule", "2x:60s,1x:60s"})
	want := "-schedule cannot be used with -source replay: a replay does not follow schedule factors"
	if err == nil || err.Error() != want {
		t.Fatalf("runLoad returned %v, want %q", err, want)
	}
}

// TestSummaryCountsEachPopulationAndBoth: a step that drove both populations counts each one's
// writes, receipts and requests on its own, under populations, and the two together in the
// step's own events and requests, which is what the pass rule reads (curves.go). Each
// population's join reads its own writes alone, so neither counts the other's.
func TestSummaryCountsEachPopulationAndBoth(t *testing.T) {
	sf, ls := planFixtureSeed(8), loopTestSeed(t)
	st, _ := twoPopulationStep(t, sf, ls)
	basePop, loopPop := st.pops[0], st.pops[1]
	const durS = 10.0
	record := func(p *population, ws []writeRec, reqs []reqRec, dropped int64) {
		p.writes = newCollector[writeRec](len(ws))
		for _, w := range ws {
			p.writes.add(w)
		}
		p.reqs = &requestLoad{recs: newCollector[reqRec](len(reqs))}
		for _, r := range reqs {
			p.reqs.recs.add(r)
		}
		p.reqs.dropped.Add(dropped)
	}
	const browse, review = "browser GET /api/v1/issues/{key}", "loop GET /api/v1/artifacts/{review_page_artifact_id}/text"
	record(basePop, []writeRec{
		{Marker: 1, Kind: kindAnchored, Issue: "LGA-001", InWindow: true, Sent: 990 * msNs, Arrival: 1000 * msNs, Response: 1100 * msNs, Status: 201},
		{Marker: 2, Kind: kindEdit, Issue: "LGA-002", InWindow: true, Sent: 1990 * msNs, Arrival: 2000 * msNs, Response: 2100 * msNs, Status: 500},
	}, []reqRec{
		{route: browse, status: 200, latency: 5 * time.Millisecond},
		{route: browse, status: 200, latency: 7 * time.Millisecond},
	}, 1)
	record(loopPop, []writeRec{
		{Marker: 3, Kind: kindVerdict, Issue: "LOOP-1", InWindow: true, Sent: 2990 * msNs, Arrival: 3000 * msNs, Response: 3100 * msNs, Status: 200},
	}, []reqRec{
		{route: review, status: 200, latency: 9 * time.Millisecond},
	}, 2)
	commits := []commitRow{
		{EventID: 10, Type: evCommentCreated, Marker: 1, CommitNs: 1050 * msNs},
		{EventID: 30, Type: evArtifactVersion, Marker: 3, CommitNs: 3050 * msNs},
	}
	receipts := []receipt{
		{EventID: 10, Recv: 1200 * msNs}, {EventID: 10, Recv: 1300 * msNs},
		{EventID: 30, Recv: 3200 * msNs}, {EventID: 30, Recv: 3300 * msNs}, {EventID: 30, Recv: 3400 * msNs},
	}
	watchers := map[string]int{"LGA-001": 2, "LGA-002": 2, "LOOP-1": 3}

	ws, reqs, dropped := st.sent()
	if len(ws) != 3 || len(reqs) != 3 || dropped != 3 {
		t.Fatalf("the step sent %d writes and %d requests, %d dropped: want both populations' together", len(ws), len(reqs), dropped)
	}
	both := joinDelivery(ws, commits, receipts, watchers, durS)
	bothReqs := summarizeRequests(reqs, dropped, nil, st.cfg.requests, durS)
	pops := st.populationSummaries(commits, receipts, watchers, nil, durS)
	if len(pops) != 2 || pops[0].Name != populationBaseline || pops[1].Name != populationLoop {
		t.Fatalf("the step recorded %d populations", len(pops))
	}
	base, loop := pops[0], pops[1]
	if base.EventsPerS != basePop.events || base.RequestsPerS != basePop.requests || base.Seed != basePop.seedPath ||
		base.EventMix.Name != defaultEventMix || loop.EventMix.Name != loopEventMix || loop.Seed != loopPop.seedPath {
		t.Fatalf("the populations are recorded as %+v and %+v", base, loop)
	}
	for _, c := range []struct {
		what             string
		base, loop, both int
	}{
		{"offered", base.Events.Offered, loop.Events.Offered, both.Offered},
		{"committed", base.Events.Committed, loop.Events.Committed, both.Committed},
		{"receipts", base.Events.IssueTopicReceipts, loop.Events.IssueTopicReceipts, both.IssueTopicReceipts},
		{"expected receipts", base.Events.ExpectedIssueTopicReceipts, loop.Events.ExpectedIssueTopicReceipts, both.ExpectedIssueTopicReceipts},
		{"write errors", base.Events.WriteErrors.Non2xx, loop.Events.WriteErrors.Non2xx, both.WriteErrors.Non2xx},
		{"requests sent", base.Requests.Sent, loop.Requests.Sent, bothReqs.Sent},
		{"requests 2xx", base.Requests.OK2xx, loop.Requests.OK2xx, bothReqs.OK2xx},
		{"requests dropped", base.Requests.DroppedInflightCap, loop.Requests.DroppedInflightCap, bothReqs.DroppedInflightCap},
	} {
		if c.base+c.loop != c.both {
			t.Errorf("%s: the baseline's %d and the loop's %d do not add up to the step's %d", c.what, c.base, c.loop, c.both)
		}
	}
	if base.Events.Offered != 2 || loop.Events.Offered != 1 || base.Events.Committed != 1 || loop.Events.Committed != 1 {
		t.Fatalf("the baseline offered %d and committed %d, the loop %d and %d", base.Events.Offered, base.Events.Committed, loop.Events.Offered, loop.Events.Committed)
	}
	if base.Events.IssueTopicReceipts != 2 || loop.Events.IssueTopicReceipts != 3 {
		t.Fatalf("the baseline took %d receipts and the loop %d: neither takes the other's", base.Events.IssueTopicReceipts, loop.Events.IssueTopicReceipts)
	}
	if _, ok := base.Events.ByKind[kindVerdict]; ok {
		t.Errorf("production's own population counted a verdict: %+v", base.Events.ByKind)
	}
	if _, ok := loop.Events.ByKind[kindAnchored]; ok {
		t.Errorf("the loop population counted an anchored write: %+v", loop.Events.ByKind)
	}
	if _, ok := base.Requests.Routes[review]; ok {
		t.Errorf("production's own population counted a review read: %+v", base.Requests.Routes)
	}
	if _, ok := loop.Requests.Routes[browse]; ok {
		t.Errorf("the loop population counted a dashboard read: %+v", loop.Requests.Routes)
	}
	b, err := json.Marshal(summary{Populations: pops})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"populations":[{"name":"baseline"`) || !strings.Contains(string(b), `"name":"loop"`) {
		t.Fatalf("summary.json does not carry each population:\n%s", b)
	}
}

// TestStartAccessProbeGivesTheProbeATimeout: the access probe is built with a nil client, so it has
// newProbe's own timeout rather than a client that never times out and could hold the step open on
// one unanswered read. Seen failing first: the hook passed &http.Client{}, with no timeout.
func TestStartAccessProbeGivesTheProbeATimeout(t *testing.T) {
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

// TestAnArrivalTheCapDropsStaysInItsRoutesSchedule: with the in-flight count held at the cap for
// the first half of a short window and let go for the second, each route's scheduled count in the
// summary equals every arrival drawn for it in the window, its dropped_inflight_cap equals the
// drops of the first half, and its sent plus its dropped equals its scheduled. A route whose every
// arrival was dropped still appears in summary.Requests.Routes with its scheduled and dropped
// counts.
func TestAnArrivalTheCapDropsStaysInItsRoutesSchedule(t *testing.T) {
	routes, err := parseRouteMix("cap-test", strings.Join([]string{
		"1 browser person GET /api/v1/issues/{key}",
		"3 pod agent GET /api/v1/artifacts/{artifact_id}/text",
	}, "\n"))
	if err != nil {
		t.Fatal(err)
	}

	type routeJSON struct {
		Count              int `json:"count"`
		Scheduled          int `json:"scheduled"`
		DroppedInflightCap int `json:"dropped_inflight_cap"`
	}
	type requestsJSON struct {
		Sent               int                  `json:"sent"`
		DroppedInflightCap int                  `json:"dropped_inflight_cap"`
		Routes             map[string]routeJSON `json:"routes"`
	}

	runCase := func(t *testing.T, holdWholeWindow bool, dur time.Duration) (planned []string, hits int64, got requestsJSON) {
		t.Helper()
		var srvHits atomic.Int64
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			srvHits.Add(1)
			_, _ = fmt.Fprint(w, `{}`)
		}))
		defer srv.Close()

		cfg := runConfig{
			sessions: 8,
			requests: 200,
			duration: dur,
			routes:   routes,
			rngSeed:  7,
		}
		lg := log.New(io.Discard, "", 0)
		st := newStep(cfg, planFixtureSeed(8), lg, 1)
		p := st.pops[0]
		p.writes = newCollector[writeRec](1)
		a := newAPI(srv.URL, "token", 64)

		st.inflight.Store(maxRequestsInFlight)
		st.openWindow(time.Now())

		// Recompute the exact ordered in-window route draws from the same RNG stream.
		openLoopPlan(cfg.rngSeed, p.requestStream, st.ratePlan(p.requests), st.winStart, st.winEnd, func(r *rand.Rand, _ time.Time, in bool) bool {
			rt, _ := st.requestPath(p, r)
			if rt.Person {
				_ = r.IntN(7)
			}
			if in {
				planned = append(planned, rt.Name)
			}
			return true
		})

		ctx := context.Background()
		var done <-chan struct{}
		p.reqs, done = st.runRequests(ctx, a, p)
		if !holdWholeWindow {
			go func() {
				if sleepUntil(ctx, st.winStart.Add(dur/2)) {
					st.inflight.Add(-maxRequestsInFlight)
				}
			}()
		}
		<-done

		st.sent()
		popReq := st.populationSummaries(nil, nil, nil, nil, dur.Seconds())[0].Requests
		raw, err := json.Marshal(popReq)
		if err != nil {
			t.Fatalf("marshal requests summary: %v", err)
		}
		if err := json.Unmarshal(raw, &got); err != nil {
			t.Fatalf("unmarshal requests summary: %v", err)
		}
		return planned, srvHits.Load(), got
	}

	t.Run("held for first half then released", func(t *testing.T) {
		planned, hits, got := runCase(t, false, 600*time.Millisecond)
		if len(planned) < 40 {
			t.Fatalf("planned only %d arrivals, want enough to exercise both halves", len(planned))
		}
		if got.DroppedInflightCap == 0 || got.Sent == 0 {
			t.Fatalf("expected both drops in the first half and sends in the second: sent=%d dropped=%d hits=%d", got.Sent, got.DroppedInflightCap, hits)
		}
		if int64(got.Sent) != hits {
			t.Fatalf("summary sent=%d, test server received %d", got.Sent, hits)
		}
		if got.Sent+got.DroppedInflightCap != len(planned) {
			t.Fatalf("sent (%d) + dropped (%d) != planned (%d)", got.Sent, got.DroppedInflightCap, len(planned))
		}

		wantScheduled := map[string]int{}
		wantDropped := map[string]int{}
		wantSent := map[string]int{}
		for i, name := range planned {
			wantScheduled[name]++
			if i < got.DroppedInflightCap {
				wantDropped[name]++
			} else {
				wantSent[name]++
			}
		}

		for _, rt := range routes.Routes {
			rs, ok := got.Routes[rt.Name]
			if !ok {
				t.Fatalf("route %q missing from summary.requests.routes", rt.Name)
			}
			if rs.Scheduled != wantScheduled[rt.Name] {
				t.Errorf("%s: scheduled = %d, want %d", rt.Name, rs.Scheduled, wantScheduled[rt.Name])
			}
			if rs.DroppedInflightCap != wantDropped[rt.Name] {
				t.Errorf("%s: dropped_inflight_cap = %d, want %d", rt.Name, rs.DroppedInflightCap, wantDropped[rt.Name])
			}
			if rs.Count != wantSent[rt.Name] {
				t.Errorf("%s: count = %d, want %d", rt.Name, rs.Count, wantSent[rt.Name])
			}
			if rs.Count+rs.DroppedInflightCap != rs.Scheduled {
				t.Errorf("%s: sent (%d) + dropped (%d) != scheduled (%d)", rt.Name, rs.Count, rs.DroppedInflightCap, rs.Scheduled)
			}
		}
	})

	t.Run("all arrivals dropped still recorded per route", func(t *testing.T) {
		planned, hits, got := runCase(t, true, 250*time.Millisecond)
		if len(planned) == 0 || hits != 0 || got.Sent != 0 || got.DroppedInflightCap != len(planned) {
			t.Fatalf("unexpected all-dropped run: planned=%d hits=%d sent=%d dropped=%d", len(planned), hits, got.Sent, got.DroppedInflightCap)
		}
		wantScheduled := map[string]int{}
		for _, name := range planned {
			wantScheduled[name]++
		}
		for name, want := range wantScheduled {
			rs, ok := got.Routes[name]
			if !ok {
				t.Fatalf("route %q with %d dropped arrivals missing from summary.requests.routes", name, want)
			}
			if rs.Count != 0 || rs.Scheduled != want || rs.DroppedInflightCap != want {
				t.Errorf("%s: got %+v, want count=0 scheduled=%d dropped_inflight_cap=%d", name, rs, want, want)
			}
		}
	})
}

// TestMinuteFailuresCountsEachRequestInTheMinuteItBegan: over a window of two and a half minutes,
// each request and in-window event write counts in the minute it began in, a 5xx answer as a 5xx, a
// reset connection as a reset, a refused connect as aborted, and an answer of any other status as
// neither; a write outside the window counts nowhere, and a request begun a moment after the
// window's end counts in its last, shorter minute.
func TestMinuteFailuresCountsEachRequestInTheMinuteItBegan(t *testing.T) {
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
