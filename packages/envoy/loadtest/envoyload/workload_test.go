package envoyload

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/loadtest/listenerclient"
)

type workloadTestRig struct {
	mu            sync.Mutex
	conn          *nats.Conn
	js            nats.JetStreamContext
	kv            nats.KeyValue
	registrations map[string]listenerwire.SubscribeRequest
	roles         map[string]string
	sequence      atomic.Uint64
	probes        atomic.Int64
	frames        atomic.Int64
}

func (r *workloadTestRig) listener(t *testing.T) *httptest.Server {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch req.URL.Path {
		case "/readyz":
			_, _ = w.Write([]byte(`{"status":"serving"}`))
		case "/v1", "/metrics":
			r.probes.Add(1)
			http.NotFound(w, req)
		case "/v1/interests/subscribe":
			var body listenerwire.SubscribeRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			r.mu.Lock()
			r.registrations[body.SessionID] = body
			r.mu.Unlock()
			if _, err := r.kv.Put(body.SessionID, workloadRaw(body)); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_ = json.NewEncoder(w).Encode(listenerwire.SubscribeResponse{Delivery: &listenerwire.DeliveryAnswer{
				Mode: "consumer", Subject: bus.DeliverSubject(body.SessionID), StreamID: "load-test-stream", ConsumerStart: 1,
			}})
		case "/v1/interests/unsubscribe":
			var body listenerwire.UnsubscribeRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			r.mu.Lock()
			delete(r.registrations, body.SessionID)
			r.mu.Unlock()
			_ = json.NewEncoder(w).Encode(listenerwire.UnsubscribeResponse{Removed: []string{}})
		case "/v1/roles/set":
			var body struct {
				SessionID string `json:"session_id"`
				Role      string `json:"role"`
			}
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			r.mu.Lock()
			r.roles[body.Role] = body.SessionID
			r.mu.Unlock()
			_, _ = w.Write([]byte(`{}`))
		case "/v1/messages/send":
			var body listenerwire.SendRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			subject := "notifications.agent." + body.TargetSession
			if err := r.deliver(subject, subject, "", body.SourceSession, []string{body.TargetSession}); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/v1/messages/publish":
			var body listenerwire.PublishRequest
			if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
			var recipients []string
			subject, role := body.Topic, ""
			r.mu.Lock()
			if strings.HasPrefix(subject, "notifications.role.") {
				role = strings.TrimPrefix(subject, "notifications.role.")
				holder := r.roles[role]
				recipients = append(recipients, holder)
				subject = "notifications.agent." + holder
			} else {
				for id, registration := range r.registrations {
					if slices.Contains(registration.Topics, subject) {
						recipients = append(recipients, id)
					}
				}
			}
			r.mu.Unlock()
			if err := r.deliver(subject, body.Topic, role, body.SourceSession, recipients); err != nil {
				http.Error(w, err.Error(), 500)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		case "/webhook/github", "/webhook/slack":
			if req.Header.Get("X-Hub-Signature-256") == "" && req.Header.Get("X-Slack-Signature") == "" {
				http.Error(w, "no signature", 401)
				return
			}
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, req)
		}
	}))
	t.Cleanup(server.Close)
	return server
}

func (r *workloadTestRig) deliver(subject, original, role, sender string, recipients []string) error {
	id := fmt.Sprintf("stub-%d", r.sequence.Add(1))
	envelope := listenerwire.Envelope{EventID: id, TraceID: id, Source: "agent", SourceEventID: id,
		Topic: original, Role: role, SourceSession: sender, DedupeKey: id, IssuedAt: time.Now().UnixMilli(), PayloadSummary: "Stub delivery"}
	ack, err := r.js.Publish(subject, workloadRaw(envelope))
	if err != nil {
		return err
	}
	stored, err := r.js.GetMsg(bus.Stream, ack.Sequence)
	if err != nil {
		return err
	}
	for _, recipient := range recipients {
		message := nats.NewMsg(bus.DeliverSubject(recipient))
		message.Reply = nats.NewInbox() + "." + recipient + ".answer"
		message.Data = workloadRaw(envelope)
		message.Header.Set(listenerclient.HeaderSubject, original)
		message.Header.Set(listenerclient.HeaderStreamSeq, strconv.FormatUint(ack.Sequence, 10))
		message.Header.Set(listenerclient.HeaderStreamID, "load-test-stream")
		message.Header.Set(listenerclient.HeaderStoredAt, stored.Time.Format(time.RFC3339Nano))
		message.Header.Set(listenerclient.HeaderDelivered, "1")
		if err := r.conn.PublishMsg(message); err != nil {
			return err
		}
		r.frames.Add(1)
	}
	return r.conn.Flush()
}

type workloadTestNodes struct {
	killed  atomic.Bool
	started atomic.Bool
	conn    *nats.Conn
}

func (n *workloadTestNodes) KillServer(context.Context, string) error {
	n.killed.Store(true)
	return nil
}
func (n *workloadTestNodes) RestartServer(context.Context, string) error {
	n.started.Store(true)
	return nil
}
func (n *workloadTestNodes) WaitStreamAccepts(ctx context.Context) error {
	js, err := n.conn.JetStream()
	if err != nil {
		return err
	}
	_, err = js.Publish("notifications.load.recovery", []byte(`{}`), nats.Context(ctx))
	return err
}

func workloadTestPorts(t *testing.T) []int {
	t.Helper()
	var listeners []net.Listener
	ports := make([]int, 4)
	for i := range ports {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		listeners = append(listeners, listener)
		ports[i] = listener.Addr().(*net.TCPAddr).Port
	}
	for _, listener := range listeners {
		_ = listener.Close()
	}
	return ports
}

func TestLoadWorkloadRunsEndToEndWithInProcessStubs(t *testing.T) {
	t.Parallel()
	for _, failBuild := range []bool{false, true} {
		t.Run(fmt.Sprintf("failed_build=%t", failBuild), func(t *testing.T) {
			t.Parallel()
			if newLoadWorkload == nil {
				t.Fatal("the load workload hook is not registered")
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			rig := &workloadTestRig{registrations: map[string]listenerwire.SubscribeRequest{}, roles: map[string]string{}}
			first, second := rig.listener(t), rig.listener(t)
			pf, err := CommittedProfiles()
			if err != nil {
				t.Fatal(err)
			}
			version := pf.Versions[0].Name
			axes := map[string]float64{"live_sessions": 3.0 / 2169, "roles_held": 1.0 / 2008}
			profile, err := ResolveProfile(pf, version, "1", axes)
			if err != nil {
				t.Fatal(err)
			}
			profile.Axes.QuestionMapPerS.Value = 0
			program := func(machine, id, address string) RunProgram {
				return RunProgram{Program: "listener", MachineID: machine, Generations: []RunGeneration{{InstanceID: id, Address: strings.TrimPrefix(address, "http://"), InboxPrefix: "_INBOX." + id, NATSUser: "listener-" + id}}}
			}
			events := []ScheduledEvent{
				{Name: "reconnect_all", Phase: "steady", At: 200 * time.Millisecond},
				{Name: "kill_nats_server", Phase: "steady", At: 350 * time.Millisecond, Params: map[string]any{"server": "stub-peer", "down_for": "0s"}},
				{Name: "kill_delivering_replica", Phase: "steady", At: 500 * time.Millisecond, Params: map[string]any{"machine_id": "machine-0", "messages_after_move": 2}},
				{Name: "revoke_credential", Phase: "steady", At: 800 * time.Millisecond, Params: map[string]any{"sessions": 1}},
			}
			effective := &EffectiveRun{Executor: ExecutorLoad, Observers: []string{ObserverCore}, Settle: 2 * time.Second,
				Builds: []BuildSpec{{Program: "listener", Commit: testHarnessCommit, BeforeCounters: true},
					{Program: "dispatch", Digest: "example.invalid/load@sha256:" + strings.Repeat("a", 64), BeforeCounters: true}},
				Run: RunFile{Executor: ExecutorLoad, Driver: "listener", Seed: 7, Dispatch: "off", ObserverServer: "nats-0",
					Programs: []RunProgram{program("machine-0", "listener-0", first.URL), program("machine-1", "listener-1", second.URL)},
					Sessions: []SessionShare{{MachineID: "machine-0", Share: 0.5}, {MachineID: "machine-1", Share: 0.5}},
					Phases:   []RunPhase{{Name: "steady", Profile: version, Scale: "1", Axes: axes}},
				},
				Phases: []EffectivePhase{{Name: "steady", Profiles: []ResolvedProfile{profile}, Duration: 3 * time.Minute, Events: events}},
			}
			store := newMemoryStore()
			rec := testRecorder(store, "load-e2e", "pod-1", time.Now().UTC(), ExecutorLoad)
			workDir := t.TempDir()
			var builds, fetches atomic.Int64
			builder := func(_ context.Context, _ BuildSpec, out string) error {
				builds.Add(1)
				return os.WriteFile(out, []byte("#!/bin/sh\nprintf 'instance=%s\\n' \"$ENVOY_INSTANCE_ID\"\nprintf 'stderr complete\\n' >&2\nexec sleep 60\n"), 0o755)
			}
			fetcher := func(_ context.Context, _, _, out string) error {
				fetches.Add(1)
				if failBuild {
					return errors.New("injected image fetch failure")
				}
				return os.WriteFile(out, []byte("unused built Dispatch"), 0o755)
			}
			ports := workloadTestPorts(t)
			fixtureRead := capturedStepReader(t)
			noAudit := capturedBytes(t, "audit/subsz-ENVOY-before.json")
			nodes := &workloadTestNodes{}
			var server *natsserver.Server
			var clusterStarts atomic.Int64
			options := WorkloadRuntimeOptions{
				Servers: []WorkloadServer{{Name: "nats-0", ClientPort: ports[0], MonitorPort: ports[1], ProfPort: ports[2], ClusterPort: ports[3]}},
				Fetch:   fetcher, Build: builder, ReadyTimeout: 5 * time.Second, SampleInterval: 100 * time.Millisecond,
				NATSController: nodes,
				ReadStep: func(ctx context.Context, node StepServer, path string) ([]byte, error) {
					if strings.HasPrefix(path, "/subsz?") {
						return noAudit, nil
					}
					return fixtureRead(ctx, node, path)
				},
				StartCluster: func(_ context.Context, auth AuthClusterSpec, configs []string) error {
					clusterStarts.Add(1)
					if _, err := store.ReadObject(ctx, startedObject, ""); err != nil {
						return fmt.Errorf("cluster started before started.json: %w", err)
					}
					rawConf, err := os.ReadFile(configs[0])
					if err != nil {
						return err
					}
					standalone := regexp.MustCompile(`(?s)"cluster":\s*\{.*?\},\s*`).ReplaceAll(rawConf, nil)
					if err := os.WriteFile(configs[0], standalone, 0o600); err != nil {
						return err
					}
					config, err := natsserver.ProcessConfigFile(configs[0])
					if err != nil {
						return err
					}
					config.NoSigs, config.NoLog = true, true
					server, err = natsserver.NewServer(config)
					if err != nil {
						return err
					}
					go server.Start()
					t.Cleanup(server.Shutdown)
					if !server.ReadyForConnections(5 * time.Second) {
						return errors.New("in-process NATS did not become ready")
					}
					user, _ := auth.User(HarnessAdminUser)
					rig.conn, err = nats.Connect(server.ClientURL(), nats.UserInfo(user.Name, user.Password))
					if err != nil {
						return err
					}
					t.Cleanup(rig.conn.Close)
					nodes.conn = rig.conn
					rig.js, err = rig.conn.JetStream(nats.MaxWait(500 * time.Millisecond))
					if err != nil {
						return err
					}
					ready, stop := context.WithTimeout(ctx, 10*time.Second)
					defer stop()
					var lastErr error
					for {
						rig.kv, lastErr = rig.js.CreateKeyValue(&nats.KeyValueConfig{Bucket: "load_measurements", Storage: nats.FileStorage, Replicas: 1})
						if lastErr == nil {
							return nil
						}
						if err := workloadSleep(ready, 20*time.Millisecond); err != nil {
							return fmt.Errorf("CreateKeyValue: %w (last=%v)", err, lastErr)
						}
					}
				},
				ReloadAuth: func(context.Context, AuthClusterSpec) error { return server.Reload() },
				Schedule: func(resolved ResolvedProfile, seed int64, duration time.Duration) (Schedule, error) {
					// Exercise the committed generator before replacing wall-clock
					// volume with a short, deterministic transport fixture.
					generated, err := BuildSchedule(resolved, seed, duration)
					if err != nil {
						return Schedule{}, err
					}
					if len(generated.Sessions) != 3 || len(generated.Roles) != 1 {
						return Schedule{}, errors.New("the effective axes did not reach BuildSchedule")
					}
					return Schedule{Seed: seed, Duration: time.Second,
						Sessions: []ProfileSession{{ID: 0, Topics: 1, AnswerPolicy: "done", RegistrationInterval: time.Hour}, {ID: 1, Topics: 1, AnswerPolicy: "done", RegistrationInterval: time.Hour}, {ID: 2, Topics: 1, AnswerPolicy: "done", RegistrationInterval: time.Hour}},
						Roles:    []ProfileRole{{ID: 0, Session: 0}},
						Messages: []ProfileMessage{
							{At: 20 * time.Millisecond, Family: "github", Recipients: []ProfileRecipients{{Kind: "session", IDs: []int{0}}}},
							{At: 40 * time.Millisecond, Family: "dispatch", Recipients: []ProfileRecipients{{Kind: "role", IDs: []int{0}}}},
							{At: 60 * time.Millisecond, Family: "other", Recipients: []ProfileRecipients{{Kind: "topic", IDs: []int{0}}}},
						}, Webhooks: []ProfileWebhook{{At: 80 * time.Millisecond, Route: "github", Event: "push"}},
					}, nil
				},
			}
			ctx = WithWorkloadRuntimeOptions(ctx, options)
			attempt := &runAttempt{eff: effective, rec: rec, workDir: workDir, controlsDir: t.TempDir(), bound: 3 * time.Second,
				fetch: fetcher, build: builder, workload: buildLoadWorkload}
			end, err := attempt.run(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if builds.Load() != 1 || fetches.Load() != 1 {
				t.Fatalf("each target must be built once: builds=%d fetches=%d", builds.Load(), fetches.Load())
			}
			if len(end.Builds) != 2 {
				t.Fatalf("build records: %+v", end.Builds)
			}
			if failBuild {
				if end.Status != StatusFailed || end.LoadOffered || len(end.ProcessOutput) != 0 || clusterStarts.Load() != 0 {
					t.Fatalf("A3 offered load or started runtime: %+v", end)
				}
				if !slices.Equal(store.names(), []string{failedObject, startedObject}) {
					t.Fatalf("A3 objects: %v", store.names())
				}
				failed := storedEnd(t, store, failedObject)
				if failed.Builds[1].Error == nil || !strings.Contains(*failed.Builds[1].Error, "injected image fetch failure") {
					t.Fatalf("failed build evidence: %+v", failed.Builds)
				}
				return
			}
			if end.Status != StatusComplete || !end.LoadOffered || len(end.Failures) != 0 {
				t.Fatalf("end: status=%s failures=%+v", end.Status, end.Failures)
			}
			if len(end.ProcessOutput) != 2 {
				t.Fatalf("process output: %+v", end.ProcessOutput)
			}
			for _, output := range end.ProcessOutput {
				if problems := output.Problems(); len(problems) != 0 {
					t.Fatalf("unflushed child output: %v", problems)
				}
			}
			if clusterStarts.Load() != 1 || rig.probes.Load() < 4 || rig.frames.Load() == 0 || !nodes.killed.Load() || !nodes.started.Load() {
				t.Fatalf("missing runtime stages: cluster=%d probes=%d frames=%d", clusterStarts.Load(), rig.probes.Load(), rig.frames.Load())
			}
			if end.LoadSections == nil || len(end.EventParts) < 3 {
				t.Fatalf("load evidence: %+v", end.LoadSections)
			}
			var steps []StepRecord
			if err := json.Unmarshal(end.Steps, &steps); err != nil || len(steps) != 1 || !steps[0].Collection.Within5S {
				t.Fatalf("step collector: %+v %v", steps, err)
			}
			if len(steps[0].Servers[0].AdvisorySubscribers) == 0 {
				t.Fatal("the step omitted CheckNoAuditSubscribers")
			}
			var notRun []map[string]any
			if err := json.Unmarshal(end.NotRun, &notRun); err != nil || len(notRun) == 0 {
				t.Fatalf("404 not_served evidence: %s %v", end.NotRun, err)
			}
			summary, err := SummarizeR3(end)
			if err != nil {
				t.Fatal(err)
			}
			if missing := summary.Missing(); len(missing) != 0 {
				t.Fatalf("missing R3 fields: %v", missing)
			}
			if len(end.Finalizers) != 1 || end.Finalizers[0].Verdict != VerdictPass {
				t.Fatalf("observer finalization: %+v", end.Finalizers)
			}
			published := storedEnd(t, store, resultsObject)
			if published.Status != StatusComplete || !slices.Contains(store.names(), startedObject) || slices.Contains(store.names(), failedObject) {
				t.Fatalf("single durable results object: %v", store.names())
			}
			if _, err := os.Stat(filepath.Join(workDir, "bin", "ready")); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestLoadWorkloadStopsAtTheDeadlineReserve(t *testing.T) {
	t.Parallel()
	store := newMemoryStore()
	rec := startedRecorder(t, store, "reserve", "pod-1", time.Now().UTC(), ExecutorLoad)
	rec.DeadlineAt = time.Now().Add(DeadlineReserve - time.Second)
	work := &loadWorkload{oc: &ObserverContext{Recorder: rec}, resources: map[string]*R3Process{}}
	end, err := runLoadExecutor(context.Background(), ExecutorInput{Recorder: rec, Workload: work, Bound: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if end.Status != StatusCutShort || end.LoadOffered {
		t.Fatalf("deadline reserve: %+v", end)
	}
	if !slices.Contains(store.names(), resultsObject) || slices.Contains(store.names(), failedObject) {
		t.Fatalf("A7 objects: %v", store.names())
	}
}

func TestLoadWorkloadJobAppliesHarnessControlsBeforeBuild(t *testing.T) {
	t.Parallel()
	raw, err := os.ReadFile("job.yaml.tmpl")
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	check := strings.Index(text, "git -C /work/src/harness apply --check")
	apply := strings.Index(text, "git -C /work/src/harness apply \"$patch\"")
	build := strings.Index(text, "go build -o /work/bin/loadgen")
	if check < 0 || apply <= check || build <= apply || !strings.Contains(text, "HARNESS_CONTROLS") {
		t.Fatal("the driver does not check and apply controls before building loadgen")
	}
}
