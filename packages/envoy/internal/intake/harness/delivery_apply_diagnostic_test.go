//go:build intake_harness && envoy_delivery_apply_diagnostic && unix

package harness

import (
	"bytes"
	"context"
	"crypto/sha256"
	"debug/buildinfo"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nuid"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/processor"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/intake/stores"
	"github.com/sjawhar/envoy/internal/verify"
	"github.com/sjawhar/envoy/loadtest/envoyload"
	"github.com/sjawhar/envoy/testcheckout"
)

const (
	deliveryApplyInventory = 131072
	deliveryApplyPairs     = 32
	deliveryApplyCadence   = time.Second
	deliveryApplyCap       = 180 * time.Second
	deliveryApplyManifest  = "5490fe40accac26b48ea7bf43961667ff87ad40fe6c467c2b6d4c608609d5b99"
)

type deliveryApplyCorpus struct {
	manifest envoyload.CorpusManifest
	files    map[string][]byte
	routes   map[delivery.Route][]envoyload.CorpusDelivery
	slack    map[string]tenfoldSlackBody
}

type deliveryApplyProbe struct {
	Pair              int            `json:"pair"`
	Path              string         `json:"path"`
	Route             delivery.Route `json:"route"`
	ID                string         `json:"sender_id"`
	Source            string         `json:"corpus_body"`
	BodySHA256        string         `json:"body_sha256"`
	Due               time.Time      `json:"due"`
	Start             time.Time      `json:"start"`
	End               time.Time      `json:"end"`
	WroteRequest      time.Time      `json:"client_wrote_request"`
	FirstResponseByte time.Time      `json:"client_first_response_byte"`
	Status            int            `json:"status"`
	Response          string         `json:"response"`
	Error             string         `json:"error"`
	Duplicate         bool           `json:"duplicate"`
}

type deliveryApplyDrain struct {
	Route    delivery.Route `json:"route"`
	Taken    int            `json:"taken"`
	Acked    int            `json:"acked"`
	Expected int            `json:"expected"`
	Error    string         `json:"error"`
}

type deliveryApplySummary struct {
	Arm                      string               `json:"arm"`
	Control                  string               `json:"control"`
	Start                    time.Time            `json:"start"`
	End                      time.Time            `json:"end"`
	Stop                     string               `json:"stop"`
	Seeded                   int                  `json:"seeded"`
	Probes                   []deliveryApplyProbe `json:"probes"`
	Drain                    []deliveryApplyDrain `json:"drain"`
	MissingPairs             []int                `json:"missing_pairs"`
	EvidenceErrors           []string             `json:"evidence_errors"`
	Qualified                bool                 `json:"qualified_finite_observation"`
	IncidentCauseEstablished bool                 `json:"incident_cause_established"`
}

type deliveryApplyRig struct {
	stack    *Stack
	js       nats.JetStreamContext
	store    receiver.Store
	direct   *nats.Conn
	wire     *deliveryApplyWire
	observer *deliveryApplyObserver
	out      string
}

func TestDeliveryApplyDiagnostic(t *testing.T) {
	control := os.Getenv("DELIVERY_APPLY_CONTROL")
	if control != "" && control != "omit_raft" && control != "broken_publisher" {
		t.Fatal("DELIVERY_APPLY_CONTROL must be empty, omit_raft or broken_publisher")
	}
	out := os.Getenv("RUN")
	if !filepath.IsAbs(out) {
		t.Fatal("RUN must name a fresh absolute evidence directory")
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	identity := deliveryApplyIdentity(t)
	corpus := deliveryApplyLoadCorpus(t)
	writeJSON(t, filepath.Join(out, "identity.json"), identity)
	var arms []*deliveryApplySummary
	for _, arm := range []string{"parked", "released"} {
		summary := &deliveryApplySummary{Arm: arm, Control: control, Stop: "setup_incomplete"}
		arms = append(arms, summary)
		t.Run(arm, func(t *testing.T) {
			armOut := filepath.Join(out, arm)
			if err := os.Mkdir(armOut, 0o700); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() {
				if summary.Stop == "setup_incomplete" {
					summary.EvidenceErrors = append(summary.EvidenceErrors, "setup did not reach the observation barrier")
				}
				if t.Failed() {
					summary.Qualified = false
				}
				writeJSON(t, filepath.Join(armOut, "summary.json"), summary)
			})
			rig := deliveryApplyStart(t, armOut, identity)
			rig.seed(t, corpus, summary)
			rig.measure(t, corpus, summary)
		})
		if len(summary.EvidenceErrors) != 0 {
			break
		}
	}
	qualified := len(arms) == 2
	for _, arm := range arms {
		qualified = qualified && arm.Qualified
	}
	writeJSON(t, filepath.Join(out, "comparison.json"), map[string]any{
		"arms": arms, "incident_cause_established": false, "native_acceptance": false,
		"qualified_finite_comparison": qualified,
		"interpretation":              "Compare matched elapsed times and member evidence, not test exit status. Only pull-barrier release differs. A negative observation applies only to this finite inventory, ordering and warm layout.",
		"missing_boundaries":          deliveryApplyMissingBoundaries,
	})
	for _, arm := range arms {
		if !arm.Qualified {
			t.Errorf("%s observation is unqualified: %v", arm.Arm, arm.EvidenceErrors)
		}
	}
}

func TestDeliveryApplyBackendSurface(t *testing.T) {
	out := os.Getenv("RUN")
	if !filepath.IsAbs(out) {
		t.Fatal("RUN must name an absolute evidence directory")
	}
	if err := os.MkdirAll(out, 0o700); err != nil {
		t.Fatal(err)
	}
	identity := deliveryApplyIdentity(t)
	rig := deliveryApplyStart(t, out, identity)
	rig.observer = deliveryApplyStartObserver(t, rig, "")
	rig.observer.sample(t.Context(), "backend_preflight")
	entry := envoyload.CorpusDelivery{Route: "/webhook/github", Event: "ping"}
	body, id := []byte(`{}`), "backend-surface-1"
	msg, _, err := deliveryApplyMessage(entry, id, body, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 7*time.Second)
	defer cancel()
	duplicate, err := rig.store.Publish(ctx, msg)
	if err != nil || duplicate {
		t.Fatalf("fresh backend publication: duplicate=%v, error=%v", duplicate, err)
	}
	failures := rig.wire.qualify([]deliveryApplyProbe{{Path: "direct", Route: delivery.GitHub, ID: id, BodySHA256: deliveryApplyDigest(body)}})
	rig.observer.profile("backend_preflight")
	rig.observer.stop()
	failures = append(failures, rig.observer.errors()...)
	writeJSON(t, filepath.Join(out, "backend-preflight.json"), map[string]any{
		"identity": identity, "delivery_group": rig.observer.deliveryGroup, "failures": failures,
	})
	if len(failures) != 0 {
		t.Fatalf("backend evidence is incomplete: %v", failures)
	}
}

func deliveryApplyLoadCorpus(t testing.TB) *deliveryApplyCorpus {
	t.Helper()
	if os.Getenv(tenfoldCorpusManifestEnv) != deliveryApplyManifest {
		t.Fatalf("%s must identify the unreduced fixed corpus %s", tenfoldCorpusManifestEnv, deliveryApplyManifest)
	}
	manifest, files, err := envoyload.LoadAndVerifyCorpus(os.Getenv(tenfoldCorpusDirEnv))
	if err != nil {
		t.Fatal(err)
	}
	if deliveryApplyDigest(files["manifest.json"]) != deliveryApplyManifest || len(manifest.Deliveries) != 10000 {
		t.Fatal("the verified corpus is not the fixed 10000-entry mix")
	}
	c := &deliveryApplyCorpus{manifest: manifest, files: files,
		routes: map[delivery.Route][]envoyload.CorpusDelivery{}, slack: map[string]tenfoldSlackBody{}}
	for _, entry := range manifest.Deliveries {
		route := delivery.GitHub
		if entry.Route == "/webhook/slack" {
			route = delivery.Slack
		} else if entry.Route != "/webhook/github" {
			t.Fatalf("unsupported corpus route %q", entry.Route)
		}
		c.routes[route] = append(c.routes[route], entry)
	}
	for _, body := range tenfoldSlackBodies(t, manifest, files) {
		c.slack[body.File] = body
	}
	if len(c.routes[delivery.GitHub]) != 9997 || len(c.routes[delivery.Slack]) != 3 {
		t.Fatal("the fixed corpus route census differs")
	}
	return c
}

func (c *deliveryApplyCorpus) body(entry envoyload.CorpusDelivery, id string) []byte {
	if entry.Route == "/webhook/slack" {
		return tenfoldSlackSend(c.slack[entry.BodyFile], id)
	}
	return c.files[entry.BodyFile]
}

func deliveryApplyMessage(entry envoyload.CorpusDelivery, id string, body []byte, at time.Time) (*nats.Msg, string, error) {
	route, event := delivery.GitHub, entry.Event
	if entry.Route == "/webhook/slack" {
		route, event = delivery.Slack, "event_callback"
	}
	digest := deliveryApplyDigest(body)
	identity, err := delivery.NewIdentity(route, id, digest)
	if err != nil {
		return nil, "", err
	}
	d := delivery.Delivery{Route: route, Attempt: nuid.Next(), SenderID: id, Received: at,
		Event: event, Body: body, Size: int64(len(body)), Digest: digest}
	if route == delivery.GitHub {
		d.Hook, d.TargetType = GitHubHookID, "integration"
	}
	if len(body) > delivery.InlineLimit {
		d.Object = delivery.ObjectName(identity, d.Attempt)
	}
	msg, err := d.Message()
	return msg, d.Object, err
}

func (r *deliveryApplyRig) seed(t *testing.T, corpus *deliveryApplyCorpus, s *deliveryApplySummary) {
	log := tenfoldOpenLog(t, r.out, "seed.jsonl")
	counts := map[delivery.Route]int{}
	var inline, objects int64
	for i := range deliveryApplyInventory {
		entry := corpus.manifest.Deliveries[i%len(corpus.manifest.Deliveries)]
		id := fmt.Sprintf("apply-seed-%016d", i)
		body := corpus.body(entry, id)
		start := time.Now().UTC()
		msg, object, err := deliveryApplyMessage(entry, id, body, start)
		if err != nil {
			t.Fatal(err)
		}
		route, bound := deliveryApplyRoute(entry)
		ctx, cancel := context.WithTimeout(t.Context(), bound)
		if object != "" {
			err = r.store.PutBody(ctx, object, body)
			objects += int64(len(body))
		} else {
			inline += int64(len(body))
		}
		var ack *nats.PubAck
		if err == nil {
			ack, err = r.js.PublishMsg(msg, nats.Context(ctx), nats.ExpectStream(bus.IntakeDeliveriesStream))
		}
		inlineSize := len(body)
		if object != "" {
			inlineSize = 0
		}
		if msg.Size()+34-inlineSize > 1024 {
			cancel()
			t.Fatal("receipt metadata exceeds the prelaunch 1024-byte per-record ceiling")
		}
		cancel()
		log.Write(map[string]any{"inventory_index": i, "source": entry.BodyFile, "body_sha256": deliveryApplyDigest(body),
			"subject": msg.Subject, "msg_id": msg.Header.Get(nats.MsgIdHdr), "start": start, "end": time.Now().UTC(),
			"ack": ack, "object": object, "error": deliveryApplyError(err)})
		if err != nil || ack == nil || ack.Sequence != uint64(i+1) || ack.Duplicate || ack.Stream != bus.IntakeDeliveriesStream {
			log.flush()
			t.Fatalf("inventory %d did not receive its unique sequential acknowledgement: %+v, %v", i, ack, err)
		}
		counts[route]++
		s.Seeded++
	}
	log.flush()
	info, err := r.js.StreamInfo(bus.IntakeDeliveriesStream)
	if err != nil || info.State.Msgs != deliveryApplyInventory || info.State.LastSeq != deliveryApplyInventory {
		t.Fatalf("inventory cut is not complete: %+v, %v", info, err)
	}
	for _, route := range delivery.Routes() {
		info, err := r.js.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(route))
		if err != nil || info.Delivered.Consumer != 0 || info.NumAckPending != 0 {
			t.Fatalf("%s was not parked for seeding: %+v, %v", route, info, err)
		}
		s.Drain = append(s.Drain, deliveryApplyDrain{Route: route, Expected: counts[route]})
	}
	writeJSON(t, filepath.Join(r.out, "inventory-cut.json"), map[string]any{
		"state": info, "routes": counts, "inline_body_bytes": inline, "object_body_bytes": objects,
		"order": "verified mixed corpus in file order, repeated modulo 10000; no supplemental schedule",
	})
}

func (r *deliveryApplyRig) measure(t *testing.T, corpus *deliveryApplyCorpus, s *deliveryApplySummary) {
	r.observer = deliveryApplyStartObserver(t, r, s.Control)
	r.observer.sample(t.Context(), "barrier")
	ctx, cancel := context.WithTimeout(t.Context(), deliveryApplyCap)
	defer cancel()
	s.Start, s.Stop = time.Now().UTC(), "observing"
	barrier := make(chan struct{})
	drain := make(chan deliveryApplyDrain, 2)
	drainResults := make(map[delivery.Route]deliveryApplyDrain, 2)
	var workers sync.WaitGroup
	for _, expected := range s.Drain {
		workers.Add(1)
		go func() {
			defer workers.Done()
			drain <- r.drain(ctx, barrier, expected)
		}()
	}
	if s.Arm == "released" {
		close(barrier)
	}
	if s.Control == "broken_publisher" {
		r.direct.Close()
	}
	probes := make(chan deliveryApplyProbe, 2*deliveryApplyPairs)
	var publishers sync.WaitGroup
	stop := "sentinel_limit"
	cadence := time.NewTicker(deliveryApplyCadence)
	defer cadence.Stop()
	launched := 0
launch:
	for i := range deliveryApplyPairs {
		if i > 0 {
			select {
			case <-cadence.C:
			case <-ctx.Done():
				stop = "observation_cap"
				break launch
			case <-r.observer.decisive:
				stop = "member_failure_or_evidence_limit"
				break launch
			}
		}
		select {
		case <-r.observer.decisive:
			stop = "member_failure_or_evidence_limit"
			break launch
		default:
		}
		route := delivery.GitHub
		if i%2 == 1 {
			route = delivery.Slack
		}
		entries := corpus.routes[route]
		entry := entries[(i/2)%len(entries)]
		due := s.Start.Add(time.Duration(i) * deliveryApplyCadence)
		for _, path := range []string{"receiver", "direct"} {
			publishers.Add(1)
			go func() {
				defer publishers.Done()
				probe := r.sentinel(ctx, corpus, entry, path, i, due)
				probes <- probe
				if probe.Error != "" || (path == "receiver" && probe.Status != http.StatusOK) || probe.Duplicate {
					r.observer.fail("sentinel_failure")
				}
			}()
		}
		launched++
	}
	publishers.Wait()
	close(probes)
	for probe := range probes {
		s.Probes = append(s.Probes, probe)
	}
	for i := launched; i < deliveryApplyPairs; i++ {
		s.MissingPairs = append(s.MissingPairs, i)
	}
	if stop == "sentinel_limit" && s.Arm == "released" {
		completed := 0
		for completed < 2 {
			select {
			case result := <-drain:
				drainResults[result.Route] = result
				completed++
			case <-ctx.Done():
				stop = "observation_cap"
				completed = 2
			case <-r.observer.decisive:
				stop = "decisive_failure"
				completed = 2
			}
		}
	}
	cancel()
	workers.Wait()
	close(drain)
	for result := range drain {
		drainResults[result.Route] = result
	}
	for i := range s.Drain {
		if result, ok := drainResults[s.Drain[i].Route]; ok {
			s.Drain[i] = result
		}
	}
	s.End, s.Stop = time.Now().UTC(), stop
	r.observer.stop()
	if reason := r.observer.reason(); reason != "" && s.Stop == "sentinel_limit" {
		s.Stop = reason
	}
	s.EvidenceErrors = append(s.EvidenceErrors, r.observer.errors()...)
	s.EvidenceErrors = append(s.EvidenceErrors, r.wire.qualify(s.Probes)...)
	if s.Control == "broken_publisher" {
		// A locally closed connection is a broken probe, not a server refusal.
		s.EvidenceErrors = append(s.EvidenceErrors, "direct publisher was closed by the measurement control")
	}
	if s.Arm == "released" && s.Stop == "sentinel_limit" {
		for _, result := range s.Drain {
			if result.Acked != result.Expected || result.Error != "" {
				s.EvidenceErrors = append(s.EvidenceErrors, "released inventory did not finish its explicit acknowledgements")
			}
		}
	}
	s.Qualified = len(s.EvidenceErrors) == 0 && len(s.Probes) != 0
}

func (r *deliveryApplyRig) drain(ctx context.Context, barrier <-chan struct{}, result deliveryApplyDrain) deliveryApplyDrain {
	select {
	case <-barrier:
	case <-ctx.Done():
		return result
	}
	info, err := r.js.ConsumerInfo(bus.IntakeDeliveriesStream, delivery.Durable(result.Route), nats.Context(ctx))
	if err != nil {
		result.Error = err.Error()
		r.observer.fail("bind_failure")
		return result
	}
	pull, err := bus.BindPull(r.stack.provisioning, info, delivery.Filter(result.Route))
	if err != nil {
		result.Error = err.Error()
		r.observer.fail("bind_failure")
		return result
	}
	limit, allowance := processor.GitHubPrefetchLimit, processor.GitHubPrefetchBytes
	if result.Route == delivery.Slack {
		limit, allowance = processor.SlackPrefetchLimit, processor.SlackPrefetchBytes
	}
	for result.Acked < result.Expected && ctx.Err() == nil && r.observer.reason() == "" {
		waiting, cancel := context.WithTimeout(ctx, 5*time.Second)
		start := time.Now().UTC()
		msgs, fetchErr := pull.Fetch(waiting, min(limit, result.Expected-result.Taken), allowance)
		cancel()
		r.observer.events.Write(map[string]any{"operation": "fetch", "route": result.Route, "start": start, "end": time.Now().UTC(),
			"count": len(msgs), "max_count": limit, "max_bytes": allowance, "error": deliveryApplyError(fetchErr)})
		if fetchErr != nil && !errors.Is(fetchErr, context.DeadlineExceeded) && !errors.Is(fetchErr, nats.ErrTimeout) {
			result.Error = fetchErr.Error()
			r.observer.fail("pull_failure")
			return result
		}
		bytes := 0
		for _, msg := range msgs {
			bytes += msg.Size()
		}
		if len(msgs) > limit || bytes > allowance {
			result.Error = "pull exceeded the unchanged route count or byte allowance"
			r.observer.fail("pull_allowance_failure")
			return result
		}
		var ackers sync.WaitGroup
		failures := make(chan error, len(msgs))
		for _, msg := range msgs {
			result.Taken++
			ackers.Add(1)
			go func() {
				defer ackers.Done()
				at := time.Now().UTC()
				metadata, err := msg.Metadata()
				if err == nil && (metadata.Sequence.Stream > deliveryApplyInventory || metadata.NumDelivered != 1) {
					err = errors.New("drain received a sentinel or a redelivery instead of fresh inventory")
				}
				if err == nil {
					err = msg.AckSync(nats.Context(ctx))
				}
				r.observer.events.Write(map[string]any{"operation": "ack_sync", "subject": msg.Subject,
					"metadata": metadata, "start": at, "end": time.Now().UTC(), "error": deliveryApplyError(err)})
				failures <- err
			}()
		}
		ackers.Wait()
		close(failures)
		for err := range failures {
			if err != nil {
				result.Error = err.Error()
				r.observer.fail("ack_failure")
			} else {
				result.Acked++
			}
		}
		if result.Error != "" {
			return result
		}
	}
	return result
}

func (r *deliveryApplyRig) sentinel(ctx context.Context, c *deliveryApplyCorpus, entry envoyload.CorpusDelivery, path string, pair int, due time.Time) deliveryApplyProbe {
	route, bound := deliveryApplyRoute(entry)
	id := fmt.Sprintf("apply-%s-%016d", path, pair)
	body := c.body(entry, id)
	p := deliveryApplyProbe{Pair: pair, Path: path, Route: route, ID: id, Source: entry.BodyFile,
		BodySHA256: deliveryApplyDigest(body), Due: due, Start: time.Now().UTC()}
	requestCtx, cancel := context.WithTimeout(ctx, bound)
	defer cancel()
	slow := time.AfterFunc(250*time.Millisecond, func() { r.observer.profile("slow_sentinel") })
	defer slow.Stop()
	if path == "direct" {
		msg, object, err := deliveryApplyMessage(entry, id, body, p.Start)
		if err == nil && object != "" {
			err = r.store.PutBody(requestCtx, object, body)
		}
		if err == nil {
			p.Duplicate, err = r.store.Publish(requestCtx, msg)
		}
		p.Error = deliveryApplyError(err)
	} else {
		var traceMu sync.Mutex
		var wroteRequest, firstResponseByte time.Time
		trace := &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				traceMu.Lock()
				wroteRequest = time.Now().UTC()
				traceMu.Unlock()
			},
			GotFirstResponseByte: func() {
				traceMu.Lock()
				firstResponseByte = time.Now().UTC()
				traceMu.Unlock()
			},
		}
		requestCtx = httptrace.WithClientTrace(requestCtx, trace)
		req, err := http.NewRequestWithContext(requestCtx, http.MethodPost, "http://"+r.stack.receiver.Address+entry.Route, bytes.NewReader(body))
		if err == nil {
			req.Header.Set("Content-Type", "application/json")
			if route == delivery.GitHub {
				for key, value := range tenfoldGitHubHeaders(tenfoldGeneratorLine{Headers: entry.Headers, Event: entry.Event}) {
					req.Header.Set(key, value)
				}
				req.Header.Set("X-GitHub-Delivery", id)
				req.Header.Set("X-Hub-Signature-256", verify.GithubSignature(r.stack.githubSecret, body))
			} else {
				stamp := fmt.Sprint(time.Now().Unix())
				req.Header.Set("X-Slack-Request-Timestamp", stamp)
				req.Header.Set("X-Slack-Signature", verify.SlackSignature(r.stack.slackSecret, stamp, body))
			}
			var response *http.Response
			response, err = (&http.Client{Transport: localHTTP.Transport}).Do(req)
			if err == nil {
				p.Status = response.StatusCode
				var raw []byte
				raw, err = io.ReadAll(io.LimitReader(response.Body, 4097))
				_ = response.Body.Close()
				p.Response = string(raw)
				if len(raw) > 4096 {
					err = errors.New("receiver response exceeded 4096 bytes")
				}
			}
		}
		p.Error = deliveryApplyError(err)
		traceMu.Lock()
		p.WroteRequest, p.FirstResponseByte = wroteRequest, firstResponseByte
		traceMu.Unlock()
	}
	p.End = time.Now().UTC()
	r.observer.events.Write(p)
	return p
}

func deliveryApplyRoute(entry envoyload.CorpusDelivery) (delivery.Route, time.Duration) {
	if entry.Route == "/webhook/slack" {
		return delivery.Slack, 2 * time.Second
	}
	return delivery.GitHub, 7 * time.Second
}

func deliveryApplyStart(t *testing.T, out string, identity map[string]any) *deliveryApplyRig {
	t.Helper()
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
	workspace := filepath.Clean(filepath.Join(module, "..", "..", "go.work"))
	s := &Stack{Dir: dir, module: module, MachineID: "delivery-apply-" + randomHex(t, 8),
		SeedFiles: map[string]string{}, Binaries: map[string]string{},
		env: map[string]string{"PATH": os.Getenv("PATH"), "HOME": filepath.Join(dir, "home"), "TMPDIR": filepath.Join(dir, "tmp"),
			"LANG": "C.UTF-8", "GOMAXPROCS": "2", "GOFLAGS": "-p=1 -mod=readonly", "GOWORK": workspace},
		runtimeEnv: map[string]string{"PATH": os.Getenv("PATH"), "HOME": filepath.Join(dir, "home"), "TMPDIR": filepath.Join(dir, "tmp"), "LANG": "C.UTF-8", "GOMAXPROCS": "2"}}
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "GOPROXY", "GOSUMDB"} {
		if value := os.Getenv(name); value != "" {
			s.env[name] = value
		}
	}
	r := &deliveryApplyRig{stack: s, out: out}
	t.Cleanup(func() { deliveryApplySaveLogs(t, s, out) })
	t.Cleanup(func() { s.cleanup(t) })
	launcher := filepath.Join(dir, "nats-profile-launcher")
	binary := strings.ReplaceAll(os.Getenv("DELIVERY_APPLY_NATS_BIN"), "'", "'\"'\"'")
	if err := os.WriteFile(launcher, []byte("#!/bin/sh\nexec '"+binary+"' -profile=-1 \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	s.Binaries["nats-server"] = launcher
	s.Binaries["envoy-intake-receiver"] = os.Getenv("DELIVERY_APPLY_RECEIVER_BIN")
	s.startCluster(t, Options{Servers: 3})
	_, r.js = s.Provisioning(t)
	r.wire = deliveryApplyStartWire(t, s, out)
	option, err := nats.NkeyOptionFromSeed(s.SeedFiles["receiver"])
	if err != nil {
		t.Fatal(err)
	}
	r.direct, err = nats.Connect(r.wire.proxy.URL(), option, nats.Name("delivery-apply-direct"), nats.CustomInboxPrefix(bus.IntakeReceiverInbox), nats.Timeout(5*time.Second), nats.MaxReconnects(5))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(r.direct.Close)
	js, err := r.direct.JetStream(nats.MaxWait(3 * time.Second))
	if err != nil {
		t.Fatal(err)
	}
	r.store, err = receiver.NATSStore(js)
	if err != nil {
		t.Fatal(err)
	}
	s.githubSecret, s.slackSecret = randomHex(t, 24), randomHex(t, 24)
	s.secrets = append(s.secrets, s.githubSecret, s.slackSecret)
	s.receiver = s.program("receiver", s.Binaries["envoy-intake-receiver"], map[string]string{
		"NATS_URLS": r.wire.proxy.URL(), "NATS_NKEY_SEED_FILE": s.SeedFiles["receiver"],
		"ENVOY_GITHUB_WEBHOOK_SECRET": s.githubSecret, "ENVOY_SLACK_SIGNING_SECRET": s.slackSecret})
	s.receiver.prepare = func(t testing.TB, p *Program) {
		p.Address, p.MetricsAddress = loopbackAddress(t), loopbackAddress(t)
		p.Env["ENVOY_INTAKE_LISTEN"], p.Env["ENVOY_INTAKE_METRICS_LISTEN"] = p.Address, p.MetricsAddress
	}
	s.receiver.Start(t)
	writeJSON(t, filepath.Join(out, "topology.json"), map[string]any{"declaration": stores.Declared(3),
		"source": identity, "runtime_environment": s.runtimeEnv, "listener_started": false, "processor_started": false,
		"nats_urls": s.urls, "receiver_pid": s.receiver.PID()})
	return r
}

func deliveryApplyIdentity(t testing.TB) map[string]any {
	t.Helper()
	identity := map[string]any{}
	for _, name := range []string{"DELIVERY_APPLY_NATS_BIN", "DELIVERY_APPLY_RECEIVER_BIN", "DELIVERY_APPLY_SOURCE_IDENTITY"} {
		path := os.Getenv(name)
		if !filepath.IsAbs(path) {
			t.Fatalf("%s must name an absolute staged input", name)
		}
		identity[name] = deliveryApplyFile(t, path)
	}
	info, err := buildinfo.ReadFile(os.Getenv("DELIVERY_APPLY_NATS_BIN"))
	if err != nil || info.Main.Path != "github.com/nats-io/nats-server/v2" || info.Main.Version != "v2.15.1" {
		t.Fatalf("NATS input is not the pinned server v2.15.1: %+v, %v", info, err)
	}
	identity["nats_build_info"] = info
	scratch := os.Getenv("DELIVERY_APPLY_SCRATCH_ROOT")
	if !filepath.IsAbs(scratch) {
		t.Fatal("DELIVERY_APPLY_SCRATCH_ROOT must name the inherited TMPDIR before harness isolation")
	}
	for _, name := range []string{"GOCACHE", "GOMODCACHE", "GOPATH", "TMPDIR"} {
		path := os.Getenv(name)
		rel, err := filepath.Rel(scratch, path)
		if !filepath.IsAbs(path) || err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			t.Fatalf("%s must remain under DELIVERY_APPLY_SCRATCH_ROOT", name)
		}
	}
	raw, err := os.ReadFile(os.Getenv("DELIVERY_APPLY_SOURCE_IDENTITY"))
	var source map[string]any
	if err != nil || json.Unmarshal(raw, &source) != nil || source["source_tree"] == nil || source["resources"] == nil {
		t.Fatal("DELIVERY_APPLY_SOURCE_IDENTITY must be JSON containing source_tree and resources")
	}
	identity["source_descriptor"] = source
	identity["corpus_manifest_sha256"] = deliveryApplyManifest
	identity["bounds"] = map[string]any{"inventory": deliveryApplyInventory, "sentinel_pairs": deliveryApplyPairs,
		"cadence_ns": deliveryApplyCadence, "observation_cap_ns": deliveryApplyCap,
		"nats_memory_per_member": 64 << 20, "nats_file_capacity_per_member": int64(120) << 30,
		"github_pull_count": processor.GitHubPrefetchLimit, "github_pull_bytes": processor.GitHubPrefetchBytes,
		"slack_pull_count": processor.SlackPrefetchLimit, "slack_pull_bytes": processor.SlackPrefetchBytes}
	return identity
}

func deliveryApplyDigest(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func deliveryApplyFile(t testing.TB, path string) map[string]any {
	t.Helper()
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	hash := sha256.New()
	n, err := io.Copy(hash, file)
	if err != nil {
		t.Fatal(err)
	}
	return map[string]any{"path": path, "bytes": n, "sha256": hex.EncodeToString(hash.Sum(nil))}
}

func deliveryApplyError(err error) string {
	if err != nil {
		return err.Error()
	}
	return ""
}
