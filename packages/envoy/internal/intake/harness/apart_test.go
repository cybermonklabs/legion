//go:build intake_harness && unix

package harness

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/envoyload"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
)

// Native commands, from packages/envoy in an external_test builds Job:
//
//	go build -p=1 -o "$RUN/envoy-intake-processor" ./cmd/intake-processor
//	go test -p=1 -count=1 -tags=intake_harness -run '^TestIntakeApartNative$' -timeout 150m -v ./internal/intake/harness
//
// Required runtime inputs: RUN, CORPUS_DIR and CORPUS_MANIFEST_SHA256. The parent
// stages the complete provisional corpus, not its reduction. No corpus payload or
// credential is copied into a result. The external executor supplies Postgres.
//
// Normal expected_artifacts:
// verdict-apart.json, apart-dependencies.json, apart-provenance.json,
// apart-profile.json, apart-processor-restart.json, apart-processor-rollout.json,
// apart-listener-restart.json, apart-listener-rollout.json, apart-logs.json,
// apart-stack-logs.tar.gz, apart-cluster-samples.jsonl.
//
// Import control: apply controls/apart-listener-import.patch to an application
// copy, then run the normal command unchanged. listener-dependencies fails and
// exits nonzero (external_test.mode=native_control) after writing
// verdict-apart.json, apart-dependencies.json and apart-provenance.json.
//
// Pre-change control: run the test below with APART_BASELINE_COMMIT supplied at
// runtime as 24c187a8f3eab582f6855fa58e1ee995647621e4. The proof source remains the
// application/proof commit. The shared GitBuild builds that main commit's
// listener, which owns the CI fold and session delivery together. No application
// self-SHA or run descriptor belongs in this source.
//
//	go test -p=1 -count=1 -tags=intake_harness -run '^TestIntakeApartNativeBaselineControl$' -timeout 120m -v ./internal/intake/harness
//
// The baseline's expected artifacts omit the two apart-listener-*.json files.
// It must fail processor-restart-no-session-loss with actual session delivery
// loss. baseline-control-observed-session-loss refuses to call a latency-only
// or setup failure the required loss control. Neither test inverts exits.
func TestIntakeApartNative(t *testing.T) {
	// Not parallel: this is the complete one-times real-process load proof.
	apartNative(t, false)
}

func TestIntakeApartNativeBaselineControl(t *testing.T) {
	// Not parallel: this runs the identical profile against the pre-change fold.
	apartNative(t, true)
}

const (
	apartProfileVersion       = "provisional-measure-2026-12-01"
	apartSeed           int64 = 20261201
	apartRamp                 = 2 * time.Minute
	apartSteady               = 30 * time.Minute
	apartSettle               = 2 * time.Minute
	apartListenerReplay       = 6 * time.Minute
	apartDrainBound           = 3 * time.Minute
	apartBaselineSHA          = "24c187a8f3eab582f6855fa58e1ee995647621e4"
	// apartLoadSubjects holds the subjects the profile publishes its other family on and the
	// topics its sessions follow.
	apartLoadSubjects = "notifications.load.>"
	// apartListenerShutdownLine is the line envoy-listener logs once its ordered shutdown is
	// complete, right before it exits 1 (cmd/listener shutdownListener).
	apartListenerShutdownLine = "envoy-listener shutdown complete"
)

type apartRun struct {
	out, dir, module      string
	verdict               *Verdict
	stack                 *Stack
	profile               envoyload.ResolvedProfile
	schedule              envoyload.Schedule
	corpusDir, corpusHash string
	machine, token        string
	listenerBinary        string
	baseline              bool
	listeners             []*listenertest.Listener
	logs                  map[string]string
}

func apartNative(t *testing.T, baseline bool) {
	t.Helper()
	r := &apartRun{verdict: NewVerdict("ip-v-apart"), baseline: baseline, logs: map[string]string{}}
	r.out = os.Getenv("RUN")
	if r.out == "" {
		t.Fatal("RUN is required: run the native proof through external_test in a builds Job")
	}
	if err := os.MkdirAll(r.out, 0o700); err != nil {
		t.Fatal(err)
	}
	// This cleanup precedes Start and all prerequisite reads. A setup or cleanup
	// failure must leave a failing verdict, including for a negative control.
	t.Cleanup(func() { r.verdict.Write(t, filepath.Join(r.out, "verdict-apart.json")) })
	var err error
	r.dir, err = os.MkdirTemp(r.out, "apart-private-")
	if err != nil {
		t.Fatal(err)
	}
	r.module = filepath.Clean(filepath.Join(testcheckout.Dir(t), "..", "..", ".."))
	r.corpusDir = os.Getenv("CORPUS_DIR")
	r.corpusHash = os.Getenv("CORPUS_MANIFEST_SHA256")
	if r.corpusDir == "" || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(r.corpusHash) {
		t.Fatal("CORPUS_DIR and the staged corpus's CORPUS_MANIFEST_SHA256 are required")
	}
	manifest, files, err := envoyload.LoadAndVerifyCorpus(r.corpusDir)
	if err != nil {
		t.Fatalf("verify complete corpus: %v", err)
	}
	hash := sha256.Sum256(files["manifest.json"])
	if hex.EncodeToString(hash[:]) != r.corpusHash {
		t.Fatal("corpus manifest differs from the required runtime digest")
	}
	var source struct {
		Generator  string `json:"generator"`
		Reduced    any    `json:"reduced"`
		Deliveries int    `json:"deliveries"`
	}
	if err := json.Unmarshal(files["manifest.json"], &source); err != nil {
		t.Fatal(err)
	}
	if source.Generator == "" || source.Reduced != nil || source.Deliveries != 10000 {
		t.Fatal("apart requires the full 10,000-delivery provisional generator corpus, not a fixture or reduction")
	}
	profiles, err := envoyload.CommittedProfiles()
	if err != nil {
		t.Fatal(err)
	}
	r.profile, err = envoyload.ResolveProfile(profiles, apartProfileVersion, "1", nil)
	if err != nil {
		t.Fatal(err)
	}
	r.schedule, err = envoyload.BuildSchedule(r.profile, apartSeed, apartRamp+apartSteady)
	if err != nil {
		t.Fatal(err)
	}
	apartWrite(t, r.out, "apart-provenance.json", map[string]any{
		"profile":                r.profile,
		"seed":                   apartSeed,
		"ramp":                   apartRamp.String(),
		"steady":                 apartSteady.String(),
		"schedule_offered":       r.schedule.MeasureOffered(),
		"webhook_replay_rate_s":  apartWebhookRate(r.profile),
		"corpus_name":            manifest.Name,
		"corpus_source":          manifest.Source,
		"corpus_manifest_sha256": r.corpusHash,
		"ordinary_deliveries":    len(manifest.Deliveries),
		"verified_files":         len(files),
		"baseline_control":       baseline,
	})
	files = nil
	if !apartDependencies(t, r) {
		return
	}
	if baseline {
		r.listenerBinary = apartBaselineBinary(t, r)
	} else {
		r.listenerBinary = listenertest.Binary(t, listenertest.Build{})
	}
	r.machine, r.token = "apart-listener-"+apartRandom(t), apartRandom(t)
	listenerGrant := natsgrant.Listener(r.machine)
	if baseline {
		listenerGrant = natsgrant.WebhookListener(r.machine)
	}
	users := map[string]natsgrant.Permissions{
		"apart-listener": listenerGrant,
		"apart-driver":   {Publish: []string{">"}, Subscribe: []string{">"}},
	}
	// These names match the shared scheduler's session identity contract
	// (events.go scheduleSessionID), not a second session transport.
	for _, session := range r.schedule.Sessions {
		id := fmt.Sprintf("load-session-%08d", session.ID)
		grant, err := natsgrant.Session(id)
		if err != nil {
			t.Fatal(err)
		}
		users["apart-"+id] = grant
	}
	// The archive runs after stack drain, including when Start fails. Its per-log omissions and
	// errors go into the diagnostic JSONL, never the existing apart-logs.json or the verdict.
	samples := apartOpenClusterSampler(t, filepath.Join(r.out, "apart-cluster-samples.jsonl"))
	defer samples.Phase("cleanup")
	t.Cleanup(func() {
		samples.ArchiveAndClose(t, filepath.Join(r.out, "apart-stack-logs.tar.gz"), r.stack)
	})
	r.stack = Start(t, Options{
		Dir:        filepath.Join(r.dir, "stack"),
		Dispatch:   true,
		ExtraUsers: users,
		DispatchEnv: map[string]string{
			"DISPATCH_SIGNING_KEY":            apartRandom(t),
			"DISPATCH_PROJECT_OWNER_FALLBACK": "load-person@example.invalid",
		},
		onInitialized: func(s *Stack) {
			r.stack = s
			// Registered after Start's drain: cancel and join even a partially initialized
			// collector before the stack's first stop. No HTTP work starts until Start returns.
			t.Cleanup(samples.Stop)
		},
	})
	samples.Start(context.Background(), r.stack)
	r.stack.Binaries["apart-session-listener"] = r.listenerBinary
	r.stack.RecordBinaries(t, r.verdict)
	for _, marker := range []struct{ bucket, key, id string }{
		{bus.WebhookRedeliveryBucket, "stopped", "dispatch-stopped-marker"},
		{bus.IntakeStateBucket, "handover.taken", "processor-handover-taken"},
	} {
		entry := r.stack.AwaitKey(t, marker.bucket, marker.key)
		r.verdict.Assert(t, marker.id, entry.Revision() > 0, map[string]any{"revision": entry.Revision(), "bucket": marker.bucket, "key": marker.key})
	}
	if baseline {
		samples.Phase("baseline-processor-stop")
		code := r.stack.Processor().Stop(t)
		r.logs["processor-stopped-for-baseline"] = r.stack.Processor().LogTail(1000000)
		r.verdict.Assert(t, "head-processor-stopped-for-baseline", code == 0, map[string]any{"exit_code": code, "reason": "only the baseline listener runs the measured fold"})
	}
	// Cleanup exports only explicit sanitized observations. Stack.Dir also
	// contains private seeds and broker keys and must never be archived.
	t.Cleanup(func() {
		for i, l := range r.listeners {
			select {
			case <-l.Exited:
			default:
				l.Terminate(t)
				l.WaitExit(t, "apart cleanup")
			}
			r.logs[fmt.Sprintf("listener-%d", i+1)] = apartClean(r, l.Output.String())
		}
		for _, p := range []*Program{r.stack.Processor(), r.stack.Receiver(), r.stack.Dispatch()} {
			if p != nil && p.LogPath != "" {
				r.logs[p.Name+"-final"] = p.LogTail(1000000)
			}
		}
		apartWrite(t, r.out, "apart-logs.json", r.logs)
	})
	samples.Phase("session-listener-start")
	listener := r.startListener(t)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	observations := apartObserveIntake(t, ctx, r)
	samples.Phase("profile-prepare-sessions-and-roles")
	work := apartStartProfile(t, ctx, r, listener)
	t.Cleanup(func() {
		work.cancel()
		<-work.finished
		work.sessions.Abandon()
	})
	started := testwait.Receive(t, "one-times schedule to start after all sessions and roles are prepared", work.started)
	if started.IsZero() {
		<-work.finished
		t.Fatalf("one-times schedule failed before start: %v", work.err)
	}
	samples.Schedule(started)
	var windows []apartTransition
	for i, name := range []string{"processor-restart", "processor-rollout"} {
		if err := apartUntil(ctx, started.Add(time.Duration((i+1)*10)*time.Minute)); err != nil {
			t.Fatal(err)
		}
		samples.Phase(name)
		transition := apartTransition{Name: name, StartedAt: time.Now().UTC()}
		transition.Before = work.snapshot(t, transition.StartedAt.Add(-30*time.Second), transition.StartedAt)
		if baseline {
			old := work.listener()
			transition.PreviousPID = old.Cmd.Process.Pid
			if i == 0 {
				old.Terminate(t)
				old.WaitExit(t, "fold restart")
				transition.ExitCode, _ = old.ExitCode()
			}
			next := r.startListener(t)
			migration := work.move(t, next)
			transition.Migration = &migration
			if i != 0 {
				old.Terminate(t)
				old.WaitExit(t, "fold rollout")
				transition.ExitCode, _ = old.ExitCode()
			}
			shutdownComplete := strings.Contains(old.Output.String(), apartListenerShutdownLine)
			transition.ShutdownComplete = &shutdownComplete
			transition.CurrentPID = next.Cmd.Process.Pid
		} else {
			p := r.stack.Processor()
			transition.PreviousPID = p.PID()
			if i == 0 {
				transition.ExitCode = p.Stop(t)
				r.logs[name+"-old"] = p.LogTail(1000000)
				p.Start(t)
			} else {
				old := *p
				p.Rollout(t)
				r.logs[name+"-old"] = old.LogTail(1000000)
				// old shares the drained instance: Rollout returns only after
				// that instance's exit was joined, so this reads its real code.
				<-old.current.done
				transition.ExitCode = old.current.exit
			}
			transition.CurrentPID = p.PID()
		}
		transition.ReadyAt = time.Now().UTC()
		transition.AtReady = work.snapshot(t, transition.StartedAt, transition.ReadyAt)
		transition.WindowStart = transition.StartedAt.Add(-30 * time.Second)
		transition.WindowEnd = transition.ReadyAt.Add(apartSettle)
		windows = append(windows, transition)
		observed := map[string]any{
			"previous_pid": transition.PreviousPID,
			"current_pid":  transition.CurrentPID,
			"exit_code":    transition.ExitCode,
			"started_at":   transition.StartedAt,
			"ready_at":     transition.ReadyAt,
		}
		// envoy-intake-processor exits 0 at SIGTERM. envoy-listener, the baseline's fold, exits 1
		// once its ordered shutdown completes, so its stop is that exit with the completion line.
		changed := transition.PreviousPID != transition.CurrentPID && transition.ExitCode == 0
		if baseline {
			changed = transition.PreviousPID != transition.CurrentPID && transition.ExitCode == 1 && *transition.ShutdownComplete
			observed["shutdown_complete"] = *transition.ShutdownComplete
		}
		r.verdict.Assert(t, name+"-changed-process", changed, observed)
		samples.Phase("schedule")
	}
	<-work.finished
	samples.Phase("schedule-settle")
	r.verdict.Assert(t, "one-times-schedule-complete", work.err == nil, map[string]any{"error": fmt.Sprint(work.err), "started_at": started, "ended_at": work.ended})
	work.settle(t)
	restartTotalLost := 0
	for i := range windows {
		transition := &windows[i]
		transition.Settled = work.snapshot(t, transition.WindowStart, transition.WindowEnd)
		failed := work.failedSendsIn(transition.WindowStart, transition.WindowEnd)
		transition.FailedSessionSends = len(failed)
		transition.TotalLost = transition.Settled.Lost + transition.FailedSessionSends
		if len(failed) > 20 {
			transition.SampleFailedSends = failed[:20]
		} else {
			transition.SampleFailedSends = failed
		}
		if transition.Name == "processor-restart" {
			restartTotalLost = transition.TotalLost
		}
		apartWrite(t, r.out, "apart-"+transition.Name+".json", transition)
		r.verdict.Assert(t, transition.Name+"-no-session-loss",
			transition.Settled.Eligible+transition.FailedSessionSends > 0 && transition.TotalLost == 0,
			map[string]any{
				"stored":               transition.Settled.Stored,
				"eligible":             transition.Settled.Eligible,
				"delivered":            transition.Settled.Delivered,
				"delivered_twice":      transition.Settled.DeliveredTwice,
				"stored_lost":          transition.Settled.Lost,
				"failed_session_sends": transition.FailedSessionSends,
				"total_lost":           transition.TotalLost,
				"gaps":                 transition.Settled.Gaps,
			})
		latency := transition.Settled.StorageToReceipt
		r.verdict.Assert(t, transition.Name+"-session-p99", latency.Count > 0 && latency.P99MS != nil && *latency.P99MS <= 2000, latency)
	}
	work.write(t)
	if baseline {
		r.verdict.Assert(t, "baseline-control-observed-session-loss", restartTotalLost > 0, map[string]any{
			"restart_total_lost":         restartTotalLost,
			"restart_stored_lost":        windows[0].Settled.Lost,
			"restart_failed_sends":       windows[0].FailedSessionSends,
			"source_commit":              os.Getenv("APART_BASELINE_COMMIT"),
			"required_failing_assertion": "processor-restart-no-session-loss",
		})
		return
	}
	samples.Phase("listener-restart-and-rollout-replay")
	apartListenerTransitions(t, ctx, r, work, observations)
	// Stop the active session listener cleanly before cmdtest's kill cleanup.
	samples.Phase("session-listener-stop")
	work.sessions.Abandon()
	if active := work.listener(); active != nil {
		select {
		case <-active.Exited:
		default:
			active.Terminate(t)
			active.WaitExit(t, "apart normal end")
		}
	}
}

type apartTransition struct {
	Name               string                            `json:"name"`
	StartedAt          time.Time                         `json:"started_at"`
	ReadyAt            time.Time                         `json:"ready_at"`
	WindowStart        time.Time                         `json:"window_start"`
	WindowEnd          time.Time                         `json:"window_end"`
	PreviousPID        int                               `json:"previous_pid"`
	CurrentPID         int                               `json:"current_pid"`
	ExitCode           int                               `json:"exit_code"`
	ShutdownComplete   *bool                             `json:"shutdown_complete,omitempty"`
	Migration          *apartMigration                   `json:"migration,omitempty"`
	Before             envoyload.StorageToReceiptSummary `json:"before"`
	AtReady            envoyload.StorageToReceiptSummary `json:"at_ready"`
	Settled            envoyload.StorageToReceiptSummary `json:"settled"`
	FailedSessionSends int                               `json:"failed_session_sends"`
	TotalLost          int                               `json:"total_lost"`
	SampleFailedSends  []apartFailedSessionSend          `json:"sample_failed_sends,omitempty"`
}

func apartDependencies(t *testing.T, r *apartRun) bool {
	t.Helper()
	all := map[string][]string{}
	ok := true
	for _, program := range []string{"intake-processor", "listener"} {
		cmd := exec.Command("go", "list", "-deps", "./cmd/"+program)
		cmd.Dir = r.module
		cmd.Env = append(os.Environ(), "GOFLAGS="+strings.TrimSpace(os.Getenv("GOFLAGS")+" -mod=readonly"))
		out, err := cmd.Output()
		if err != nil {
			t.Fatalf("go list -deps ./cmd/%s: %v", program, err)
		}
		deps := strings.Fields(string(out))
		if len(deps) == 0 {
			t.Fatalf("go list -deps ./cmd/%s printed no dependencies", program)
		}
		all[program] = deps
		var forbidden []string
		for _, dep := range deps {
			if program == "listener" && (dep == "github.com/sjawhar/envoy/internal/intake" || strings.HasPrefix(dep, "github.com/sjawhar/envoy/internal/intake/")) {
				forbidden = append(forbidden, dep)
			}
			if program == "intake-processor" && dep == "github.com/sjawhar/envoy/cmd/listener" {
				forbidden = append(forbidden, dep)
			}
		}
		passed := len(forbidden) == 0
		ok = ok && passed
		r.verdict.Assert(t, program+"-dependencies", passed, map[string]any{
			"dependencies": len(deps),
			"forbidden":    forbidden,
			"argv":         cmd.Args,
		})
	}
	apartWrite(t, r.out, "apart-dependencies.json", all)
	return ok
}

func apartBaselineBinary(t *testing.T, r *apartRun) string {
	t.Helper()
	commit := os.Getenv("APART_BASELINE_COMMIT")
	if commit != apartBaselineSHA {
		t.Fatalf("APART_BASELINE_COMMIT must be %s, got %q", apartBaselineSHA, commit)
	}
	buildDir := filepath.Join(r.dir, "baseline-build")
	if err := os.MkdirAll(buildDir, 0o700); err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(r.dir, "baseline-listener")
	repoRoot := filepath.Clean(filepath.Join(r.module, "..", ".."))
	// The existing commit builder owns checkout, generation and build. Isolate
	// its child environment; no pod credential or live workspace reaches git.
	run := func(ctx context.Context, dir string, args ...string) error {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + buildDir,
			"TMPDIR=" + buildDir,
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GOMAXPROCS=2",
			"GOFLAGS=-p=1 -mod=readonly",
		}
		for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GOSUMDB", "BUN_INSTALL"} {
			if value := os.Getenv(name); value != "" {
				cmd.Env = append(cmd.Env, name+"="+value)
			}
		}
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("baseline %s: %w: %s", args[0], err, out)
		}
		return nil
	}
	result, err := envoyload.BuildProgram(
		context.Background(),
		envoyload.BuildSpec{Program: "listener", Commit: commit, BeforeCounters: true},
		binary,
		nil,
		envoyload.GitBuild{Repo: repoRoot, WorkDir: buildDir, Run: run}.Build,
	)
	if err != nil || result.Error != nil {
		t.Fatalf("build specified pre-change listener: %v; %v", err, result.Error)
	}
	if result.BinarySHA256 == nil {
		t.Fatal("baseline build has no binary digest")
	}
	r.verdict.BinarySHA256["apart-baseline-listener"] = *result.BinarySHA256
	r.verdict.Assert(t, "baseline-source", result.Commit != nil && *result.Commit == commit, result)
	return binary
}

func (r *apartRun) startListener(t *testing.T) *listenertest.Listener {
	t.Helper()
	instance := fmt.Sprintf("apart-listener-%d", len(r.listeners)+1)
	env := []string{
		"NATS_NKEY_SEED_FILE=" + r.stack.SeedFiles["apart-listener"],
		"ENVOY_NATS_REPLICAS=3",
		"ENVOY_INSTANCE_ID=" + instance,
		"HOME=" + r.dir,
		"TMPDIR=" + r.dir,
		"ENVOY_PROFILE_PORT=0",
	}
	if r.baseline {
		env = append(env,
			"ENVOY_WEBHOOKS=github,slack",
			"ENVOY_GITHUB_WEBHOOK_SECRET="+r.stack.Receiver().Env["ENVOY_GITHUB_WEBHOOK_SECRET"],
			"ENVOY_SLACK_SIGNING_SECRET="+r.stack.Receiver().Env["ENVOY_SLACK_SIGNING_SECRET"],
			"ENVOY_VERDICT_APP_ID="+GitHubAppID,
		)
	}
	listener := listenertest.StartAsIs(t, listenertest.Options{
		Binary:    r.listenerBinary,
		NATSURL:   r.stack.URLs(),
		MachineID: r.machine,
		Token:     r.token,
		Env:       env,
	})
	r.listeners = append(r.listeners, listener)
	ready := testwait.Holds(2*time.Minute, 100*time.Millisecond, func() bool {
		select {
		case <-listener.Exited:
			return true
		default:
		}
		req, _ := http.NewRequest(http.MethodGet, listener.URL+"/readyz", nil)
		req.Header.Set("Authorization", "Bearer "+r.token)
		response, err := (&http.Client{Timeout: 2 * time.Second}).Do(req)
		if err != nil {
			return false
		}
		defer response.Body.Close()
		_, _ = io.Copy(io.Discard, response.Body)
		return response.StatusCode == http.StatusOK
	})
	_, exited := listener.ExitCode()
	if !ready || exited {
		t.Fatalf("session listener did not become ready:\n%s", apartClean(r, listener.Output.String()))
	}
	return listener
}

func apartConnect(t *testing.T, r *apartRun, user string) *nats.Conn {
	t.Helper()
	option, err := nats.NkeyOptionFromSeed(r.stack.SeedFiles[user])
	if err != nil {
		t.Fatal(err)
	}
	conn, err := nats.Connect(r.stack.URLs(), option, nats.Name(user), nats.Timeout(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	return conn
}

func apartRandom(t *testing.T) string {
	t.Helper()
	var b [24]byte
	if _, err := rand.Read(b[:]); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(b[:])
}

func apartWrite(t testing.TB, dir, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), append(data, '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
}

func apartUntil(ctx context.Context, at time.Time) error {
	if delay := time.Until(at); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return ctx.Err()
}

func apartClean(r *apartRun, text string) string {
	var secrets []string
	if r != nil {
		secrets = append(secrets, r.token)
		if r.stack != nil && r.stack.Receiver() != nil {
			secrets = append(secrets,
				r.stack.Receiver().Env["ENVOY_GITHUB_WEBHOOK_SECRET"],
				r.stack.Receiver().Env["ENVOY_SLACK_SIGNING_SECRET"],
			)
		}
	}
	for _, secret := range secrets {
		if secret != "" {
			text = strings.ReplaceAll(text, secret, "[redacted]")
		}
	}
	text = regexp.MustCompile(`postgres(?:ql)?://[^\s"']+`).ReplaceAllString(text, "[redacted-postgres-url]")
	return regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`).ReplaceAllString(text, "[redacted-token]")
}
