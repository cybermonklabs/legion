//go:build intake_harness && envoy_role_redelivery_diagnostic && unix

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/loadtest/envoyload"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
)

type rolePulseConfig struct {
	Sessions     int           `json:"sessions_per_cohort"`
	Frames       int           `json:"frames_per_session"`
	PayloadBytes int           `json:"payload_bytes"`
	Age          time.Duration `json:"minimum_backlog_age_ns"`
	Baseline     time.Duration `json:"baseline_ns"`
	Pulse        time.Duration `json:"pulse_ns"`
	Recovery     time.Duration `json:"recovery_ns"`
	Pace         time.Duration `json:"sentinel_interval_ns"`
	Control      string        `json:"measurement_control"`
	Scale        string        `json:"scale"`
}

type rolePulseWindow struct {
	Name  string    `json:"name"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
}

type rolePulseSummary struct {
	Schema               string                             `json:"schema"`
	Cohort               string                             `json:"cohort"`
	Status               string                             `json:"status"`
	Interpretation       string                             `json:"interpretation"`
	Config               rolePulseConfig                    `json:"config"`
	Identity             map[string]any                     `json:"identity"`
	Windows              []rolePulseWindow                  `json:"windows"`
	Populations          []rolePulsePopulation              `json:"populations"`
	Sentinels            []rolePulseSentinel                `json:"sentinels"`
	Registrations        []envoyload.RegistrationTranscript `json:"registrations"`
	Frames               []envoyload.FrameTranscript        `json:"frames"`
	ControlEvents        []listenertest.Event               `json:"control_events"`
	Preparation          *rolePulsePreparationLedger        `json:"preparation"`
	Wire                 rolePulseWireSummary               `json:"wire"`
	Samples              []rolePulseSample                  `json:"samples"`
	Release              []rolePulseRelease                 `json:"release"`
	ReadsDrainedAt       *time.Time                         `json:"reads_drained_at"`
	BacklogStoredThrough *time.Time                         `json:"backlog_latest_stored_at"`
	AgedUntil            *time.Time                         `json:"backlog_aged_until"`
	GiveBackLines        []string                           `json:"claim_read_give_back_lines"`
	TimeoutLines         []string                           `json:"claim_read_timeout_lines"`
	LogErrors            []string                           `json:"claim_read_log_errors"`
	TestFailed           bool                               `json:"test_failed"`
	Errors               []string                           `json:"errors"`
	Limitations          []string                           `json:"limitations"`
}

type rolePulseRelease struct {
	Session  string    `json:"session"`
	OldHold  string    `json:"old_hold"`
	NextHold string    `json:"next_hold"`
	Start    time.Time `json:"start"`
	End      time.Time `json:"end"`
}

type rolePulseSentinel struct {
	Phase              string    `json:"phase"`
	Kind               string    `json:"kind"`
	ScheduledAt        time.Time `json:"scheduled_at"`
	StartedAt          time.Time `json:"started_at"`
	FinishedAt         time.Time `json:"finished_at"`
	ElapsedNS          int64     `json:"elapsed_ns"`
	Status             int       `json:"http_status"`
	ConfirmedStored    bool      `json:"confirmed_stored_answer"`
	StorageOutcome     string    `json:"storage_outcome"`
	ClientWithinBudget bool      `json:"client_elapsed_within_budget"`
	BudgetNS           int64     `json:"budget_ns"`
	BudgetOrigin       string    `json:"budget_origin"`
	Error              string    `json:"error"`
}

type rolePulseConsumer struct {
	Session              string                 `json:"session"`
	Role                 string                 `json:"role"`
	Hold                 string                 `json:"hold"`
	Held                 []listenertest.Point   `json:"held"`
	ReadAt               time.Time              `json:"read_at"`
	Info                 *nats.ConsumerInfo     `json:"consumer_info"`
	Error                string                 `json:"error"`
	ObservedDeliveries   int                    `json:"client_observed_deliveries"`
	UnsettledFrames      int                    `json:"client_observed_unique_unsettled_frames"`
	UnobservedDeliveries *int64                 `json:"server_deliveries_not_yet_observed_by_client"`
	RelayFramesInHand    *int                   `json:"relay_frames_in_hand_from_reconciled_tokens"`
	FrameEventCut        uint64                 `json:"control_sequence_before_first_backlog_publish"`
	RunExits             []listenertest.Event   `json:"run_exits_after_frame_event_cut"`
	StoredFrames         []rolePulseStoredFrame `json:"stored_frames"`
}

type rolePulseStoredFrame struct {
	Sequence uint64    `json:"sequence"`
	StreamID string    `json:"stream_id"`
	StoredAt time.Time `json:"stored_at"`
	AgeNS    int64     `json:"age_ns"`
	Bytes    *int      `json:"bytes"`
	SHA256   *string   `json:"sha256"`
	Error    string    `json:"error"`
}

type rolePulsePopulation struct {
	Phase                string              `json:"phase"`
	At                   time.Time           `json:"at"`
	ExpectedSessions     int                 `json:"expected_sessions"`
	Armed                int                 `json:"armed_sessions"`
	Held                 int                 `json:"held_sessions"`
	ConsumerReads        int                 `json:"successful_consumer_reads"`
	AckPending           int                 `json:"ack_pending_observed"`
	UnobservedDeliveries int64               `json:"unobserved_deliveries_observed"`
	RelayFramesInHand    int                 `json:"relay_frames_in_hand_observed"`
	ReconciledRelayRows  int                 `json:"reconciled_relay_rows"`
	Complete             bool                `json:"complete"`
	Consumers            []rolePulseConsumer `json:"consumers"`
}

type rolePulseRig struct {
	stack       *Stack
	listener    *listenertest.Listener
	sessions    *envoyload.ListenerSessions
	js          nats.JetStreamContext
	probe       *rolePulseWire
	cfg         rolePulseConfig
	holds       map[string]listenertest.Hold
	ids         map[string][]string
	roles       map[string]string
	frameCuts   map[string]uint64
	ctx         context.Context
	out         string
	preparation rolePulsePreparationLedger
}

type rolePulseArm struct {
	dir     string
	summary *rolePulseSummary
	written bool
}

func TestRoleFrameRedeliveryDiagnostic(t *testing.T) {
	defaults := rolePulseConfig{Sessions: 1024, Frames: 4, PayloadBytes: 4096, Age: 30 * time.Minute,
		Baseline: 15 * time.Second, Pulse: 45 * time.Second, Recovery: 15 * time.Second, Pace: 100 * time.Millisecond}
	cfg := defaults
	cfg.Control = os.Getenv("ROLE_PULSE_CONTROL")
	out := os.Getenv("RUN")
	if out == "" {
		t.Fatal("RUN must name the external diagnostic's output directory")
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	comparison := filepath.Join(out, "role-redelivery-comparison.json")
	if _, err := os.Lstat(comparison); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("RUN already holds %s, or it cannot be read (%v): each run writes into a RUN no earlier diagnostic wrote into", comparison, err)
	}
	var arms []*rolePulseArm
	for _, name := range []string{"role", "non_role"} {
		dir := filepath.Join(out, "arm-"+name)
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatalf("each arm writes into a directory of its own that no earlier diagnostic wrote into: %v", err)
		}
		arms = append(arms, &rolePulseArm{dir: dir, summary: &rolePulseSummary{Schema: "envoy-role-redelivery-v1", Cohort: name,
			Status: "not_started", Interpretation: "unqualified_development_evidence", Config: cfg,
			Limitations: []string{
				"This focused populated fixture is not the historical retained-data footprint or a native apart proof.",
				"Wire RPC elapsed includes transport, server queueing and service; no separate server queue/service timestamps exist on this probe.",
				"No pre-RPC admission queue is installed or timed; relay gate residence is an experimental hold, not queue service time.",
				"Claim GETs are classified by exact API subject and key, not uniquely attributed to relay versus other users of that key.",
				"A missing wire reply remains unanswered, not a zero-duration RPC or a measured timeout.",
				"Unobserved deliveries include transport, SDK prefetch and relay processing; a held cut requires their total to be zero.",
				"Client elapsed and the listener's stored answer are retained separately; HTTP transport time is not the listener's route elapsed.",
				"Relay in-hand counts reconcile received-only reply tokens with consumer deliveries and require no relay-run exit after seeding; they are not heap introspection.",
				"Each arm runs on its own fresh three-node NATS cluster, listener, client sessions and wire proxies, populated with both cohorts under identical frame, age, registration and hold policies; only the arm's own cohort is pulsed.",
				"The arms run one after another, so their backlogs are built, aged and measured at different times on different processes; cross-arm differences include that fixture-to-fixture variation and are not a same-instant matched comparison.",
			}}})
	}
	t.Cleanup(func() {
		for _, arm := range arms {
			if !arm.written {
				arm.finish(t, nil)
			}
		}
		rolePulseCompare(t, arms, comparison)
	})
	for name, target := range map[string]*int{"ROLE_PULSE_SESSIONS": &cfg.Sessions, "ROLE_PULSE_FRAMES": &cfg.Frames, "ROLE_PULSE_PAYLOAD_BYTES": &cfg.PayloadBytes} {
		if raw := os.Getenv(name); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value < 1 {
				t.Fatalf("%s must be a positive integer", name)
			}
			*target = value
		}
	}
	if raw := os.Getenv("ROLE_PULSE_AGE"); raw != "" {
		value, err := time.ParseDuration(raw)
		if err != nil || value < bus.SessionConsumerAckWait+5*time.Second {
			t.Fatal("ROLE_PULSE_AGE must be at least the unchanged consumer ack wait plus 5s")
		}
		cfg.Age = value
	}
	if cfg.Control != "" && cfg.Control != "omit_claim_observation" {
		t.Fatal("ROLE_PULSE_CONTROL must be empty or omit_claim_observation")
	}
	cfg.Scale = "default_full"
	if cfg.Sessions != defaults.Sessions || cfg.Frames != defaults.Frames || cfg.PayloadBytes != defaults.PayloadBytes || cfg.Age != defaults.Age {
		cfg.Scale = "overridden_development_only"
	}
	for _, arm := range arms {
		arm.summary.Config = cfg
	}
	identity := rolePulseReadIdentity(t)
	for _, arm := range arms {
		arm.summary.Identity = maps.Clone(identity)
		arm.summary.Identity["arm"], arm.summary.Identity["arm_output_directory"], arm.summary.Identity["fixture"] = arm.summary.Cohort, arm.dir, "fresh_per_arm"
	}
	// A pulse leaves its never-acknowledged redeliveries in hand for the rest of its fixture's
	// life, so each arm gets a fixture of its own; one after another, so two fixtures never share
	// the CPU envelope.
	for _, arm := range arms {
		t.Run(arm.summary.Cohort, func(t *testing.T) {
			arm.run(t, cfg)
		})
	}
}

func (a *rolePulseArm) run(t *testing.T, cfg rolePulseConfig) {
	identity := a.summary.Identity
	rig := &rolePulseRig{cfg: cfg, out: a.dir, preparation: rolePulsePreparationLedger{Arm: a.summary.Cohort, Status: "preparing",
		CutMeaning: "one successful Control.Events(after=previous_cut) snapshot before the session's first publish; the cut is its last event, or the previous cut for an empty snapshot; events appended after that server snapshot are not included",
		Limitations: []string{
			"Control.Events exposes returned event count and end-to-end cursor elapsed, not response bytes or separate request, body-read and JSON-decode boundaries.",
			"First-publish HTTP boundaries are net/http transport start/end, WroteRequest callbacks and GotFirstResponseByte; they are not listener admission, handler or backend storage timestamps.",
			"An absent HTTP callback or status remains missing; it does not establish that no bytes were sent or that nothing stored. Later publishes retain operation timing and frame identity but do not install HTTP tracing.",
			"Frame completion is the driver's observed received-only transcript cut. Held completion is the successful existing Holds read, not the exact server barrier-reach time.",
			"An operation that fails inside a shared helper retains failed_without_return and the original test output; no replacement cursor read is made during capture.",
		}}}
	a.summary.Preparation = &rig.preparation
	t.Cleanup(func() { a.finish(t, rig) })
	preparing := true
	defer func() {
		if preparing {
			rig.capturePreparation(t, "failed")
		}
	}()
	rig.start(t, identity)
	rig.populate(t)
	rig.prepare(t, rolePulsePreparation{Operation: "topology"}, func(*rolePulsePreparation) error {
		identity["topology"] = rig.topology(t)
		return nil
	})
	for _, name := range []string{"role", "non_role"} {
		rig.prepare(t, rolePulsePreparation{Cohort: name, Operation: "await_held"}, func(row *rolePulsePreparation) error {
			rig.awaitHeld(t, rig.ids[name], row)
			return nil
		})
	}
	var latest time.Time
	for _, frame := range rig.sessions.Transcripts() {
		if frame.StoredAt.After(latest) {
			latest = frame.StoredAt
		}
	}
	if latest.IsZero() {
		t.Fatal("no server storage timestamps were observed for the backlog")
	}
	aged := latest.Add(cfg.Age)
	a.summary.BacklogStoredThrough, a.summary.AgedUntil = &latest, &aged
	rig.prepare(t, rolePulsePreparation{Operation: "age"}, func(*rolePulsePreparation) error {
		return apartUntil(rig.ctx, aged)
	})
	preparing = false
	status := "completed"
	if t.Failed() {
		status = "failed"
	}
	rig.capturePreparation(t, status)
	rig.measure(t, a.summary)
}

func (a *rolePulseArm) finish(t *testing.T, rig *rolePulseRig) {
	summary := a.summary
	if rig != nil && rig.probe != nil {
		writeJSON(t, filepath.Join(a.dir, "role-redelivery-wire-all.json"), rig.probe.raw())
	}
	if rig != nil && rig.sessions != nil {
		writeJSON(t, filepath.Join(a.dir, "role-redelivery-session-records.json"), map[string]any{
			"frames": rig.sessions.Transcripts(), "registrations": rig.sessions.Registrations()})
	}
	switch {
	case summary.Status == "not_started" && t.Failed():
		summary.Errors = append(summary.Errors, "setup or an earlier phase failed; no samples are imputed for this pulse")
	case summary.Status == "not_started":
		summary.Errors = append(summary.Errors, "this arm did not run in this process, for example because -run did not select it; no samples are imputed")
	case summary.Status == "measuring":
		summary.Status = "measurement_interrupted"
		summary.Errors = append(summary.Errors, "the pulse did not reach its closing cut; retained samples are partial")
	}
	summary.TestFailed = t.Failed()
	if rig != nil && rig.listener != nil {
		rolePulseClaimLogs(summary, rig.stack, rig.listener.Output.Lines("its role's claim could not be read"))
		if err := os.WriteFile(filepath.Join(a.dir, "role-redelivery-listener.log"), []byte(rig.stack.clean(rig.listener.Output.String())), 0o600); err != nil {
			t.Error(err)
		}
	}
	writeJSON(t, filepath.Join(a.dir, "role-redelivery-"+summary.Cohort+".json"), summary)
	a.written = true
	data, err := json.Marshal(summary)
	if err != nil {
		t.Errorf("encode %s diagnostic: %v", summary.Cohort, err)
		return
	}
	fmt.Printf("ROLE_REDELIVERY_DIAGNOSTIC %s\n", data)
}

func (r *rolePulseRig) start(t *testing.T, identity map[string]any) {
	t.Helper()
	cfg := r.cfg
	module := filepath.Clean(filepath.Join(testcheckout.Dir(t), "..", "..", ".."))
	dir := t.TempDir()
	for _, sub := range []string{"logs", "home", "tmp"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := enableChildReaping(); err != nil {
		t.Fatal(err)
	}
	machine := "role-pulse-" + randomHex(t, 8)
	workspace := filepath.Clean(filepath.Join(module, "..", "..", "go.work"))
	stack := &Stack{Dir: dir, module: module, MachineID: machine, SeedFiles: map[string]string{}, Binaries: map[string]string{},
		env: map[string]string{"PATH": os.Getenv("PATH"), "HOME": filepath.Join(dir, "home"), "TMPDIR": filepath.Join(dir, "tmp"),
			"LANG": "C.UTF-8", "GOMAXPROCS": "2", "GOFLAGS": "-p=1 -mod=readonly", "GOWORK": workspace},
		runtimeEnv: map[string]string{"PATH": os.Getenv("PATH"), "HOME": filepath.Join(dir, "home"), "TMPDIR": filepath.Join(dir, "tmp"), "LANG": "C.UTF-8", "GOMAXPROCS": "2"}}
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GOSUMDB"} {
		if value := os.Getenv(name); value != "" {
			stack.env[name] = value
		}
	}
	r.stack = stack
	t.Cleanup(func() {
		manifest, err := tenfoldArchiveStackLogs(filepath.Join(r.out, "role-redelivery-nats-logs.tar.gz"), stack)
		text := ""
		if err != nil {
			text = stack.clean(err.Error())
		}
		identity["nats_log_archive"] = map[string]any{"logs": manifest, "error": text}
	})
	t.Cleanup(func() { stack.cleanup(t) })
	stack.Binaries["nats-server"] = cmdtest.BuildCommand(t, cmdtest.Command{Name: "nats-server", Dir: module,
		Target: "github.com/nats-io/nats-server/v2", Flags: []string{"-p=1"}, Env: append(os.Environ(), "GOWORK="+workspace, "GOMAXPROCS=2")})
	r.holds, r.ids, r.roles, r.ctx = map[string]listenertest.Hold{}, map[string][]string{}, map[string]string{}, testwait.Context(t)
	r.frameCuts = map[string]uint64{}
	users := map[string]natsgrant.Permissions{"pulse-listener": natsgrant.Listener(machine)}
	for _, cohort := range []string{"role", "non_role"} {
		for i := range cfg.Sessions {
			id := fmt.Sprintf("pulse-%s-%06d", strings.ReplaceAll(cohort, "_", "-"), i)
			r.ids[cohort] = append(r.ids[cohort], id)
			r.roles[id] = "role-" + id
		}
	}
	for _, id := range append(append(append([]string{}, r.ids["role"]...), r.ids["non_role"]...), "pulse-sender", "pulse-role-sentinel", "pulse-stored-sentinel") {
		grant, err := natsgrant.Session(id)
		if err != nil {
			t.Fatal(err)
		}
		users[id] = grant
	}
	stack.startCluster(t, Options{Servers: 3, ExtraUsers: users})
	_, r.js = stack.Provisioning(t)
	r.probe = rolePulseStartWire(t, stack, cfg.Control)
	binary := listenertest.Binary(t, listenertest.Build{Tags: []string{listenertest.ObservationTag}})
	identity["listener_binary"] = rolePulseFile(binary)
	identity["nats_binary"] = rolePulseFile(stack.Binaries["nats-server"])
	token := randomHex(t, 16)
	stack.secrets = append(stack.secrets, token)
	r.listener = listenertest.StartAsIs(t, listenertest.Options{Binary: binary, NATSURL: r.probe.urls, MachineID: machine, Token: token, Observe: true,
		Env: []string{"NATS_NKEY_SEED_FILE=" + stack.SeedFiles["pulse-listener"], "ENVOY_NATS_REPLICAS=3", "ENVOY_INSTANCE_ID=" + machine,
			"HOME=" + filepath.Join(dir, "home"), "TMPDIR=" + filepath.Join(dir, "tmp"), "GOMAXPROCS=" + stack.runtimeEnv["GOMAXPROCS"], "ENVOY_PROFILE_PORT=0"}})
	testwait.Until(t, "the observation listener to become ready", func() (int, bool) {
		request, err := http.NewRequestWithContext(r.ctx, http.MethodGet, r.listener.URL+"/readyz", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+token)
		response, err := localHTTP.Do(request)
		if err != nil {
			return 0, false
		}
		_ = response.Body.Close()
		return response.StatusCode, response.StatusCode == http.StatusOK
	})
	transport := &http.Transport{Proxy: nil}
	t.Cleanup(transport.CloseIdleConnections)
	client := &listenerclient.Client{URL: r.listener.URL, Token: token,
		HTTP: &http.Client{Timeout: contracts.ListenerCallTimeout, Transport: rolePulseHTTPTransport{base: transport}}}
	var err error
	r.sessions, err = envoyload.NewListenerSessions(envoyload.ListenerSessionsConfig{Seed: 8421, Listeners: map[string]*listenerclient.Client{machine: client},
		Connect: func(id string) (*nats.Conn, error) {
			option, err := nats.NkeyOptionFromSeed(stack.SeedFiles[id])
			if err != nil {
				return nil, err
			}
			return nats.Connect(stack.URLs(), option, nats.Name(id), nats.Timeout(5*time.Second))
		}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.sessions.Abandon)
	identity["machine_id"] = machine
	identity["configured_runtime_env"] = stack.runtimeEnv
}

func (r *rolePulseRig) populate(t *testing.T) {
	t.Helper()
	for _, id := range []string{"pulse-sender", "pulse-role-sentinel", "pulse-stored-sentinel"} {
		r.prepare(t, rolePulsePreparation{Cohort: "auxiliary", Session: id, Operation: "StartSession"}, func(*rolePulsePreparation) error {
			return r.sessions.StartSession(r.ctx, envoyload.SessionSpec{ID: id, Listener: r.stack.MachineID,
				Topics: []string{"notifications.slack." + id}, Policy: envoyload.AnswerPolicy{DoneShare: 1}, RegistrationInterval: 30 * time.Second})
		})
	}
	r.prepare(t, rolePulsePreparation{Cohort: "auxiliary", Session: "pulse-role-sentinel", Operation: "BindRole"}, func(*rolePulsePreparation) error {
		return r.sessions.BindRole(r.ctx, "pulse-role-sentinel", "role-pulse-sentinel")
	})
	var cursor uint64
	for i := range r.cfg.Sessions {
		for _, cohort := range []string{"role", "non_role"} {
			id := r.ids[cohort][i]
			step := rolePulsePreparation{Cohort: cohort, Index: &i, Session: id, Operation: "StartSession"}
			r.prepare(t, step, func(*rolePulsePreparation) error {
				return r.sessions.StartSession(r.ctx, envoyload.SessionSpec{ID: id, Listener: r.stack.MachineID,
					Topics: []string{"notifications.slack." + id}, Policy: envoyload.AnswerPolicy{ReceivedShare: 1}, RegistrationInterval: 30 * time.Second})
			})
			step.Operation = "BindRole"
			r.prepare(t, step, func(*rolePulsePreparation) error {
				return r.sessions.BindRole(r.ctx, id, r.roles[id])
			})
			step.Operation = "cursor"
			r.prepare(t, step, func(row *rolePulsePreparation) error {
				after := cursor
				row.CursorAfter = &after
				if err := r.ctx.Err(); err != nil {
					return err
				}
				events := r.listener.Control.Events(t, after)
				contextErr := r.ctx.Err()
				// Events has its own timer for the same shared give-up; that timer can fire first.
				if deadline, ok := r.ctx.Deadline(); contextErr == nil && ok && !time.Now().Before(deadline) {
					contextErr = context.DeadlineExceeded
				}
				cut, err := rolePulsePreparationCut(after, events, contextErr)
				if err != nil {
					return err
				}
				count := len(events)
				row.CursorCut, row.CursorEvents = &cut, &count
				cursor, r.frameCuts[id] = cut, cut
				return nil
			})
			for frame := range r.cfg.Frames {
				topic := "notifications.slack." + id
				if cohort == "role" {
					topic = contracts.RoleTopicPrefix + r.roles[id]
				}
				prefix := fmt.Sprintf("%08d:%08d:", i, frame)
				if r.cfg.PayloadBytes < len(prefix) {
					t.Fatal("ROLE_PULSE_PAYLOAD_BYTES cannot hold the backlog's frame identity")
				}
				payload := prefix + strings.Repeat("x", r.cfg.PayloadBytes-len(prefix))
				publish := step
				publish.Operation, publish.Frame, publish.Topic = "PublishTopic", &frame, topic
				publish.PayloadPrefix, publish.PayloadBytes = prefix, &r.cfg.PayloadBytes
				r.prepare(t, publish, func(row *rolePulsePreparation) error {
					ctx := r.ctx
					if frame == 0 {
						trace := &rolePulseHTTPTrace{}
						ctx = context.WithValue(ctx, rolePulseHTTPKey{}, &rolePulseHTTPObservation{preparation: trace})
						defer func() { row.HTTP = trace.snapshot() }()
					}
					return r.sessions.PublishTopic(ctx, "pulse-sender", topic, payload)
				})
			}
			step.Operation, step.Expected = "await_frames", &r.cfg.Frames
			r.prepare(t, step, func(row *rolePulsePreparation) error {
				testwait.Until(t, "the backlog of "+id+" to reach its received-only session", func() (int, bool) {
					seen := map[uint64]bool{}
					row.Frames = row.Frames[:0]
					for _, f := range r.sessions.Transcripts() {
						if f.SessionID != id {
							continue
						}
						row.Frames = append(row.Frames, f)
						if f.AnswerWord != bus.RelayReplyReceived || f.AnswerErr != "" || f.StoredAt.IsZero() || f.StreamSeq == 0 {
							t.Fatalf("invalid never-acknowledging backlog transcript: %+v", f)
						}
						seen[f.StreamSeq] = true
					}
					count := len(seen)
					row.Observed = &count
					return count, count == r.cfg.Frames
				})
				return nil
			})
			step.Operation, step.Expected = "Arm", nil
			r.prepare(t, step, func(row *rolePulsePreparation) error {
				hold := r.listener.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: id})
				row.Hold, r.holds[id] = hold.ID, hold
				return nil
			})
		}
	}
}

func (r *rolePulseRig) awaitHeld(t *testing.T, ids []string, preparation *rolePulsePreparation) {
	t.Helper()
	testwait.Until(t, "every backlog relay to hold its next pull", func() (int, bool) {
		held := map[string]bool{}
		for _, h := range r.listener.Control.Holds(t) {
			for _, p := range h.Reached {
				held[p.SessionID] = true
			}
		}
		count := 0
		if preparation != nil {
			preparation.MissingSessions = preparation.MissingSessions[:0]
		}
		for _, id := range ids {
			if held[id] {
				count++
			} else if preparation != nil {
				preparation.MissingSessions = append(preparation.MissingSessions, id)
			}
		}
		if preparation != nil {
			expected := len(ids)
			preparation.Expected, preparation.Observed = &expected, &count
		}
		return count, count == len(ids)
	})
}

func (r *rolePulseRig) measure(t *testing.T, summary *rolePulseSummary) {
	t.Helper()
	summary.Status = "measuring"
	began := time.Now().UTC()
	startFrames := len(r.sessions.Transcripts())
	ids := r.ids[summary.Cohort]
	other := "role"
	if summary.Cohort == other {
		other = "non_role"
	}
	summary.Populations = append(summary.Populations, r.population(t, "other_cohort_held_before", r.ids[other]))
	before := r.population(t, "held_before", ids)
	summary.Populations = append(summary.Populations, before)
	if !before.Complete {
		summary.Errors = append(summary.Errors, "held population is incomplete; this comparison cannot establish a cause")
		t.Error(summary.Errors[len(summary.Errors)-1])
	}
	cut := time.Now().UTC()
	eventCut := r.listener.Control.Seq(t)
	r.window(t, summary, "held_baseline", r.cfg.Baseline)
	summary.Release = make([]rolePulseRelease, len(ids))
	for i, id := range ids {
		old := r.holds[id]
		next := r.listener.Control.Arm(t, listenertest.BarrierRelayBeforePull, listenertest.Selector{SessionID: id})
		summary.Release[i] = rolePulseRelease{Session: id, OldHold: old.ID, NextHold: next.ID}
		r.holds[id] = next
	}
	var releases sync.WaitGroup
	fire := make(chan struct{})
	for i := range summary.Release {
		releases.Add(1)
		go func(i int) {
			defer releases.Done()
			<-fire
			row := &summary.Release[i]
			row.Start = time.Now().UTC()
			r.listener.Control.Release(t, row.OldHold)
			row.End = time.Now().UTC()
		}(i)
	}
	pulseStart := time.Now().UTC()
	close(fire)
	r.window(t, summary, "pulse", r.cfg.Pulse)
	releases.Wait()
	r.awaitHeld(t, ids, nil)
	summary.Populations = append(summary.Populations, r.population(t, "other_cohort_held_after", r.ids[other]))
	summary.Populations = append(summary.Populations, r.population(t, "held_after", ids))
	if drained := time.Now().UTC(); r.probe.summary(cut, drained).UnansweredClaimReads == 0 {
		summary.ReadsDrainedAt = &drained
	} else {
		summary.Errors = append(summary.Errors, "wire claim reads remain unanswered; recovery after their drain is not established")
	}
	r.window(t, summary, "recovery", r.cfg.Recovery)
	ended := time.Now().UTC()
	summary.Wire = r.probe.summary(cut, ended)
	summary.Wire.PulseStart = pulseStart
	summary.ControlEvents = r.listener.Control.Events(t, eventCut)
	for _, rec := range r.sessions.Registrations() {
		if !rec.At.Before(began) && !rec.At.After(ended) {
			summary.Registrations = append(summary.Registrations, rec)
		}
	}
	frames := r.sessions.Transcripts()
	summary.Frames = append(summary.Frames, frames[startFrames:]...)
	redelivered := map[string]map[uint64]bool{}
	for _, f := range summary.Frames {
		if !strings.HasPrefix(f.SessionID, "pulse-"+strings.ReplaceAll(summary.Cohort, "_", "-")+"-") || f.ReceivedAt.Before(pulseStart) {
			continue
		}
		if f.Delivered > 1 && f.AnswerWord == bus.RelayReplyReceived && f.AnswerErr == "" {
			if redelivered[f.SessionID] == nil {
				redelivered[f.SessionID] = map[uint64]bool{}
			}
			redelivered[f.SessionID][f.StreamSeq] = true
		}
	}
	count := 0
	for _, id := range ids {
		count += len(redelivered[id])
	}
	if count != r.cfg.Sessions*r.cfg.Frames {
		summary.Errors = append(summary.Errors, fmt.Sprintf("observed %d unique redelivered frames, expected %d", count, r.cfg.Sessions*r.cfg.Frames))
	}
	if summary.Cohort == "role" && summary.Wire.CohortClaimReads < r.cfg.Sessions*r.cfg.Frames {
		summary.Errors = append(summary.Errors, "role redeliveries lack the required wire-observed leader claim reads")
	}
	for _, population := range summary.Populations {
		if !population.Complete {
			summary.Errors = append(summary.Errors, population.Phase+" population is incomplete")
		}
	}
	summary.Status = "measured"
	if len(summary.Errors) != 0 {
		summary.Status = "measurement_incomplete"
		t.Errorf("%s pulse: %s", summary.Cohort, strings.Join(summary.Errors, "; "))
	}
}

func (r *rolePulseRig) window(t *testing.T, summary *rolePulseSummary, phase string, duration time.Duration) {
	t.Helper()
	start := time.Now().UTC()
	end := start.Add(duration)
	summary.Windows = append(summary.Windows, rolePulseWindow{Name: phase, Start: start, End: end})
	joined := make(chan []rolePulseSample, 1)
	go func() {
		var rows []rolePulseSample
		for scheduled := start; scheduled.Before(end); scheduled = scheduled.Add(time.Second) {
			if err := apartUntil(r.ctx, scheduled); err != nil {
				rows = append(rows, rolePulseSample{Phase: phase, ScheduledAt: scheduled, Status: "cancelled_before_sample", Error: err.Error()})
				continue
			}
			if time.Since(scheduled) >= time.Second {
				rows = append(rows, rolePulseSample{Phase: phase, ScheduledAt: scheduled, Status: "missed_schedule", Error: "the previous sample or scheduler did not finish before this sample's interval ended"})
				continue
			}
			row := r.sample(phase)
			row.ScheduledAt = scheduled
			rows = append(rows, row)
		}
		joined <- rows
	}()
	var mu sync.Mutex
	var sends sync.WaitGroup
	for scheduled := start; scheduled.Before(end); scheduled = scheduled.Add(r.cfg.Pace) {
		if err := apartUntil(r.ctx, scheduled); err != nil {
			summary.Errors = append(summary.Errors, err.Error())
			break
		}
		for _, kind := range []string{"confirmed_role", "ordinary_stored"} {
			sends.Add(1)
			go func(scheduled time.Time, kind string) {
				defer sends.Done()
				started := time.Now()
				row := rolePulseSentinel{Phase: phase, Kind: kind, ScheduledAt: scheduled, StartedAt: started.UTC(),
					BudgetNS: int64(contracts.ListenerCallTimeout * 7 / 10), BudgetOrigin: "listener route arrival; api.go sendRequestBudget"}
				topic := "notifications.slack.pulse-stored-sentinel"
				if kind == "confirmed_role" {
					topic = contracts.RoleTopicPrefix + "role-pulse-sentinel"
					row.BudgetNS, row.BudgetOrigin = int64(4*time.Second), "listener route arrival; confirmed.go publishDeliveryWindow"
				}
				observation := &rolePulseHTTPObservation{}
				ctx := context.WithValue(r.ctx, rolePulseHTTPKey{}, observation)
				err := r.sessions.PublishTopic(ctx, "pulse-sender", topic, fmt.Sprintf("pulse-sentinel-%d", scheduled.UnixNano()))
				finished := time.Now()
				row.FinishedAt = finished.UTC()
				row.ElapsedNS = finished.Sub(started).Nanoseconds()
				row.Status = observation.status
				row.ConfirmedStored = err == nil && row.Status == http.StatusOK
				row.StorageOutcome = "not_confirmed"
				if row.ConfirmedStored {
					row.StorageOutcome = "confirmed_stored"
				} else if row.Status == http.StatusAccepted {
					row.StorageOutcome = "kept_not_confirmed_for_holder"
				} else if row.Status == 0 {
					row.StorageOutcome = "unanswered_storage_unknown"
				}
				row.ClientWithinBudget = row.ElapsedNS <= row.BudgetNS
				if err != nil {
					row.Error = r.stack.clean(err.Error())
				}
				mu.Lock()
				summary.Sentinels = append(summary.Sentinels, row)
				mu.Unlock()
			}(scheduled, kind)
		}
	}
	if err := apartUntil(r.ctx, end); err != nil {
		summary.Errors = append(summary.Errors, err.Error())
	}
	sends.Wait()
	summary.Samples = append(summary.Samples, (<-joined)...)
}

func (r *rolePulseRig) population(t *testing.T, phase string, ids []string) rolePulsePopulation {
	t.Helper()
	result := rolePulsePopulation{Phase: phase, At: time.Now().UTC(), ExpectedSessions: len(ids), Complete: true}
	holds := map[string]listenertest.Hold{}
	for _, hold := range r.listener.Control.Holds(t) {
		holds[hold.ID] = hold
	}
	frames := r.sessions.Transcripts()
	runExits := map[string][]listenertest.Event{}
	for _, event := range r.listener.Control.Events(t, 0) {
		if event.Kind == listenertest.EventRunExit && event.Seq > r.frameCuts[event.SessionID] {
			runExits[event.SessionID] = append(runExits[event.SessionID], event)
		}
	}
	bySession := map[string][]envoyload.FrameTranscript{}
	for _, frame := range frames {
		bySession[frame.SessionID] = append(bySession[frame.SessionID], frame)
	}
	for _, id := range ids {
		row := rolePulseConsumer{Session: id, Role: r.roles[id], Hold: r.holds[id].ID}
		if hold, ok := holds[row.Hold]; ok {
			result.Armed++
			row.Held = hold.Reached
			if len(row.Held) == 1 {
				result.Held++
			}
		}
		unique := map[uint64]envoyload.FrameTranscript{}
		tokens := map[string]bool{}
		row.FrameEventCut, row.RunExits = r.frameCuts[id], runExits[id]
		for _, frame := range bySession[id] {
			row.ObservedDeliveries++
			unique[frame.StreamSeq] = frame
			if frame.ReplySubject == "" || frame.AnswerWord != bus.RelayReplyReceived || frame.AnswerErr != "" {
				row.Error = "a backlog frame has no received-only reply token"
				result.Complete = false
			}
			tokens[frame.ReplySubject] = true
		}
		name, _ := bus.SessionConsumerName(id)
		row.ReadAt = time.Now().UTC()
		info, err := r.js.ConsumerInfo(bus.Stream, name, nats.Context(r.ctx))
		row.Info = info
		if err != nil {
			row.Error = err.Error()
			result.Complete = false
		} else {
			result.ConsumerReads++
			result.AckPending += info.NumAckPending
			difference := int64(info.Delivered.Consumer) - int64(row.ObservedDeliveries)
			row.UnobservedDeliveries = &difference
			result.UnobservedDeliveries += difference
			if difference != 0 || info.NumWaiting != 0 || info.NumAckPending != r.cfg.Frames || info.NumPending != 0 || info.Config.AckWait != bus.SessionConsumerAckWait {
				result.Complete = false
			}
			if difference == 0 && len(row.RunExits) == 0 && len(tokens) == row.ObservedDeliveries && row.Error == "" {
				inHand := len(tokens)
				row.RelayFramesInHand = &inHand
				result.RelayFramesInHand += inHand
				result.ReconciledRelayRows++
			} else {
				result.Complete = false
			}
		}
		row.UnsettledFrames = len(unique)
		for seq, frame := range unique {
			record := rolePulseStoredFrame{Sequence: seq, StreamID: frame.StreamID, StoredAt: frame.StoredAt, AgeNS: row.ReadAt.Sub(frame.StoredAt).Nanoseconds()}
			if record.AgeNS < int64(r.cfg.Age) {
				result.Complete = false
			}
			stored, err := r.js.GetMsg(bus.Stream, seq, nats.Context(r.ctx))
			if err != nil {
				record.Error = err.Error()
				result.Complete = false
			} else {
				size, digest := len(stored.Data), rolePulseDigest(stored.Data)
				record.Bytes, record.SHA256 = &size, &digest
			}
			row.StoredFrames = append(row.StoredFrames, record)
		}
		if len(unique) != r.cfg.Frames || len(row.Held) != 1 {
			result.Complete = false
		}
		result.Consumers = append(result.Consumers, row)
	}
	return result
}

func rolePulseCompare(t *testing.T, arms []*rolePulseArm, path string) {
	t.Helper()
	var cohorts []*rolePulseSummary
	directories := map[string]string{}
	for _, arm := range arms {
		cohorts = append(cohorts, arm.summary)
		directories[arm.summary.Cohort] = arm.dir
	}
	comparison := map[string]any{"interpretation": "unqualified_development_evidence", "apart_proof": "open",
		"fixtures":        "independent: each arm ran, one after another, on its own fresh three-node NATS cluster, listener, client sessions and wire proxies populated with both cohorts",
		"arm_directories": directories,
		"reason":          "Latency patterns alone are not labelled causal. Inspect matched populations, registration exposure, held baselines, pulse overlap, recovery after claim reads drain, and the separate build and aging times of the two fixtures.",
		"cohorts":         cohorts}
	writeJSON(t, path, comparison)
}
