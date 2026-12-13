//go:build intake_harness && envoy_delivery_apply_diagnostic && unix

package harness

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var deliveryApplyMissingBoundaries = []string{
	"Raftz exposes queued apply entries. Ipqueuesz separately exposes popped-but-not-recycled CommittedEntry count for the mapped delivery group; neither exposes its current index, opcode, elapsed time or remaining subentries.",
	"The stock server does not enable mutex sampling. Its actual mutex profile is retained with sampling_disabled, never interpreted as absence of contention.",
	"Stock receiver logs and wire probes do not expose body-budget admission, read completion, codec completion or PutBody entry/return timestamps. Received is the real receipt header, not an invented application queue.",
	"Proxy receive/reply times are client-side observations, not server proposal, commit, apply or PubAck-emission timestamps.",
	"No supported probe splits retention deletion into lock wait, block load, tombstone, compaction and callback, or identifies the contemporaneous psim.Match branch and lock holder.",
	"Cgroup CPU and io.stat are container totals. Process io is syscall accounting, not device latency. Neither attributes storage latency to an apply operation.",
}

type deliveryApplyWireRecord struct {
	Subject        string       `json:"subject"`
	MsgID          string       `json:"msg_id"`
	ReceivedHeader string       `json:"receipt_received_header"`
	Request        time.Time    `json:"proxy_request_received"`
	Reply          time.Time    `json:"proxy_reply_received"`
	Ack            *nats.PubAck `json:"ack"`
	RawReply       string       `json:"raw_reply"`
	ReplyError     string       `json:"reply_error"`
}

type deliveryApplyWire struct {
	proxy   *proctest.WireProxy
	mu      sync.Mutex
	records map[string]*deliveryApplyWireRecord
	log     *tenfoldLog
}

func deliveryApplyStartWire(t testing.TB, stack *Stack, out string) *deliveryApplyWire {
	w := &deliveryApplyWire{proxy: proctest.StartWireProxy(t, strings.Split(stack.urls, ",")[0]),
		records: map[string]*deliveryApplyWireRecord{}, log: tenfoldOpenLog(t, out, "publish-wire.jsonl")}
	w.proxy.Set(func(msg *nats.Msg) bool {
		if !strings.HasPrefix(msg.Subject, bus.IntakeDeliverySubjects+".") {
			return true
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		id := msg.Header.Get(nats.MsgIdHdr)
		record := &deliveryApplyWireRecord{Subject: msg.Subject, MsgID: id, Request: time.Now().UTC(),
			ReceivedHeader: msg.Header.Get("Envoy-Intake-Received")}
		w.records[id] = record
		w.log.Write(map[string]any{"event": "request", "record": record})
		return true
	}, func(msg *nats.Msg, raw []byte) {
		if !strings.HasPrefix(msg.Subject, bus.IntakeDeliverySubjects+".") {
			return
		}
		w.mu.Lock()
		defer w.mu.Unlock()
		record := w.records[msg.Header.Get(nats.MsgIdHdr)]
		if record == nil {
			w.log.Write(map[string]any{"event": "unmatched_reply", "subject": msg.Subject, "raw_reply": string(raw)})
			return
		}
		record.Reply, record.RawReply = time.Now().UTC(), string(raw)
		var ack nats.PubAck
		if err := json.Unmarshal(raw, &ack); err != nil {
			record.ReplyError = err.Error()
		} else if ack.Stream != bus.IntakeDeliveriesStream || ack.Sequence == 0 || ack.Duplicate {
			record.ReplyError = "reply is not a fresh delivery-stream PubAck"
		} else {
			record.Ack = &ack
		}
		w.log.Write(map[string]any{"event": "reply", "record": record})
	})
	return w
}

func (w *deliveryApplyWire) qualify(probes []deliveryApplyProbe) []string {
	w.mu.Lock()
	defer w.mu.Unlock()
	var failures []string
	for _, p := range probes {
		identity, err := delivery.NewIdentity(p.Route, p.ID, p.BodySHA256)
		if err != nil {
			failures = append(failures, err.Error())
			continue
		}
		record := w.records[delivery.MessageID(identity)]
		if record == nil {
			w.log.Write(map[string]any{"event": "missing_request", "pair": p.Pair, "path": p.Path, "sender_id": p.ID})
			failures = append(failures, fmt.Sprintf("%s pair %d has no wire publish observation", p.Path, p.Pair))
			continue
		}
		if record.Ack == nil {
			w.log.Write(map[string]any{"event": "missing_success_ack", "record": record})
			if p.Error == "" && (p.Path == "direct" || p.Status == http.StatusOK) {
				failures = append(failures, fmt.Sprintf("%s pair %d reported success without a fresh observed PubAck", p.Path, p.Pair))
			}
		}
	}
	w.log.flush()
	return failures
}

type deliveryApplyHTTP struct {
	Member     int             `json:"member"`
	PID        int             `json:"pid"`
	Path       string          `json:"path"`
	Start      time.Time       `json:"start"`
	End        time.Time       `json:"end"`
	Status     int             `json:"status"`
	Bytes      int             `json:"bytes"`
	Error      string          `json:"error"`
	Missing    []string        `json:"missing"`
	Body       json.RawMessage `json:"body,omitempty"`
	FailedBody string          `json:"failed_body,omitempty"`
}

type deliveryApplyObserver struct {
	rig            *deliveryApplyRig
	events         *tenfoldLog
	samples        *tenfoldLog
	profiles       *tenfoldLog
	client         *http.Client
	profileAddress []string
	deliveryGroup  string
	control        string
	cancel         context.CancelFunc
	work           sync.WaitGroup
	mu             sync.Mutex
	closed         bool
	failure        string
	failures       []string
	decisive       chan struct{}
	profiled       bool
	stopOnce       sync.Once
}

func deliveryApplyStartObserver(t testing.TB, rig *deliveryApplyRig, control string) *deliveryApplyObserver {
	o := &deliveryApplyObserver{rig: rig, control: control, decisive: make(chan struct{}),
		events: tenfoldOpenLog(t, rig.out, "events.jsonl"), samples: tenfoldOpenLog(t, rig.out, "members.jsonl"),
		profiles: tenfoldOpenLog(t, rig.out, "profiles.jsonl"),
		client:   &http.Client{Transport: localHTTP.Transport, Timeout: 2 * time.Second}}
	t.Cleanup(o.stop)
	for i, server := range rig.stack.servers {
		path := filepath.Join(rig.stack.Dir, fmt.Sprintf("nats-%d.json", i))
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var config map[string]any
		if err := json.Unmarshal(raw, &config); err != nil {
			t.Fatal(err)
		}
		config["prof_block_rate"] = 1000000
		writeJSON(t, path, config)
		server.Signal(t, syscall.SIGHUP)
		if !testwait.Holds(waitBound(t, time.Minute), 20*time.Millisecond, func() bool {
			raw, err := os.ReadFile(server.LogPath)
			return err == nil && strings.Contains(string(raw), "Reloaded: prof_block_rate = 1000000")
		}) {
			t.Fatalf("member %d did not confirm block-profile sampling", i)
		}
		log, err := os.ReadFile(server.LogPath)
		if err != nil {
			t.Fatal(err)
		}
		match := regexp.MustCompile(`profiling port: ([0-9]+)`).FindSubmatch(log)
		if len(match) != 2 {
			t.Fatalf("member %d did not expose its supported profiler port", i)
		}
		host, _, err := net.SplitHostPort(server.MetricsAddress)
		if err != nil {
			t.Fatal(err)
		}
		o.profileAddress = append(o.profileAddress, net.JoinHostPort(host, string(match[1])))
		raw, _, err = o.get(t.Context(), "http://"+server.MetricsAddress+"/jsz?acc=%24G&streams=true&consumers=true&config=true&raft=true", 256<<10)
		group, mappingErr := deliveryApplyGroup(raw)
		if err != nil || mappingErr != nil || (o.deliveryGroup != "" && o.deliveryGroup != group) {
			t.Fatalf("member %d delivery Raft mapping: %s, %v, %v", i, group, err, mappingErr)
		}
		o.deliveryGroup = group
		o.samples.Write(map[string]any{"phase": "topology", "member": i, "delivery_group": group, "jsz": json.RawMessage(raw)})
	}
	ctx, cancel := context.WithCancel(context.Background())
	o.cancel = cancel
	o.work.Add(1)
	go func() {
		defer o.work.Done()
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		previous := time.Now()
		for range 180 {
			select {
			case <-ctx.Done():
				return
			case at := <-tick.C:
				if gap := at.Sub(previous); gap > 1500*time.Millisecond {
					o.samples.Write(map[string]any{"scheduled": at, "status": "missed_ticks", "gap_ns": gap})
					o.evidenceError("member sampler missed its fixed one-second cadence")
				}
				previous = at
				o.sample(context.Background(), "tick")
			}
		}
	}()
	return o
}

func (o *deliveryApplyObserver) fail(reason string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failure == "" {
		o.failure = reason
		o.events.Write(map[string]any{"event": "first_decisive_failure", "reason": reason, "at": time.Now().UTC()})
		close(o.decisive)
	}
}

func (o *deliveryApplyObserver) evidenceError(text string) {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.failures = append(o.failures, text)
}

func (o *deliveryApplyObserver) reason() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return o.failure
}

func (o *deliveryApplyObserver) errors() []string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return append([]string(nil), o.failures...)
}

func (o *deliveryApplyObserver) sample(ctx context.Context, phase string) {
	at := time.Now().UTC()
	var work sync.WaitGroup
	for i, server := range o.rig.stack.servers {
		work.Add(1)
		go func() {
			defer work.Done()
			for _, path := range []string{"/raftz?acc=%24G", "/jsz?acc=%24G&streams=true&consumers=true&config=true&raft=true", "/varz", "/ipqueuesz?all=true"} {
				if o.control == "omit_raft" && i == 1 && strings.HasPrefix(path, "/raftz") {
					o.samples.Write(map[string]any{"scheduled": at, "phase": phase, "member": i,
						"path": path, "error": "measurement control omitted this observation"})
					o.evidenceError("member 1 Raft observation omitted")
					continue
				}
				r := deliveryApplyHTTP{Member: i, PID: server.PID(), Path: path, Start: time.Now().UTC()}
				raw, status, err := o.get(ctx, "http://"+server.MetricsAddress+path, 256<<10)
				r.End, r.Status, r.Bytes = time.Now().UTC(), status, len(raw)
				if err == nil && !json.Valid(raw) {
					err = errors.New("monitor returned invalid JSON")
				}
				if err == nil {
					r.Body = raw
					if strings.HasPrefix(path, "/raftz") {
						r.Missing = deliveryApplyCheckRaft(raw, o.deliveryGroup)
						if len(r.Missing) > 0 {
							err = fmt.Errorf("incomplete Raft fields: %v", r.Missing)
						}
						var accounts map[string]map[string]map[string]json.RawMessage
						_ = json.Unmarshal(raw, &accounts)
						for _, group := range accounts["$G"] {
							if string(group["overrun"]) == "true" || string(group["paused"]) == "true" {
								o.fail("raft_member_overrun_or_pause")
								o.profile("raft_member_overrun_or_pause")
							}
						}
					}
					if strings.HasPrefix(path, "/jsz") {
						if group, mappingErr := deliveryApplyGroup(raw); mappingErr != nil || group != o.deliveryGroup {
							err = fmt.Errorf("delivery Raft mapping changed or disappeared: %s, %v", group, mappingErr)
						}
					}
					if strings.HasPrefix(path, "/ipqueuesz") {
						var queues map[string]map[string]json.RawMessage
						queue := fmt.Sprintf("[ACC:$G] RAFT '%s' committedEntry", o.deliveryGroup)
						if json.Unmarshal(raw, &queues) != nil || queues[queue] == nil || queues[queue]["pending"] == nil {
							err = errors.New("delivery committedEntry queue observation is absent")
						}
					}
				}
				r.Error = deliveryApplyError(err)
				if err != nil {
					r.FailedBody = string(raw)
					o.evidenceError(fmt.Sprintf("member %d %s: %v", i, path, err))
				}
				o.samples.Write(map[string]any{"scheduled": at, "phase": phase, "reading": r})
			}
			for _, suffix := range []string{"stat", "io"} {
				path := fmt.Sprintf("/proc/%d/%s", server.PID(), suffix)
				raw, err := os.ReadFile(path)
				o.samples.Write(map[string]any{"scheduled": at, "member": i, "path": path, "raw": string(raw), "error": deliveryApplyError(err)})
				if err != nil {
					o.evidenceError(fmt.Sprintf("member %d resource %s: %v", i, suffix, err))
				}
			}
			if info, err := os.Stat(server.LogPath); err != nil || info.Size() > 16<<20 {
				o.evidenceError(fmt.Sprintf("member %d log unavailable or above the 16 MiB stop threshold", i))
				o.fail("log_evidence_limit")
			}
		}()
	}
	work.Wait()
	cpu, quota := apartReadCPU("/sys/fs/cgroup/cpu.stat", false), apartReadCPU("/sys/fs/cgroup/cpu.max", true)
	o.samples.Write(map[string]any{"scheduled": at, "phase": phase, "cpu_stat": cpu, "cpu_max": quota})
	if cpu.Status != "ok" || quota.Status != "ok" {
		o.evidenceError("CPU quota or throttle observation is incomplete")
	}
	raw, err := os.ReadFile("/sys/fs/cgroup/io.stat")
	o.samples.Write(map[string]any{"scheduled": at, "path": "/sys/fs/cgroup/io.stat", "raw": string(raw), "error": deliveryApplyError(err)})
	if err != nil {
		o.evidenceError("container storage-operation counters unavailable: " + err.Error())
	}
}

func deliveryApplyCheckRaft(raw []byte, requiredGroup string) []string {
	var accounts map[string]map[string]map[string]json.RawMessage
	if json.Unmarshal(raw, &accounts) != nil || len(accounts["$G"]) == 0 {
		return []string{"$G groups"}
	}
	var missing []string
	if _, ok := accounts["$G"][requiredGroup]; !ok {
		missing = append(missing, "delivery Raft group "+requiredGroup)
	}
	for name, group := range accounts["$G"] {
		for _, field := range []string{"id", "state", "size", "quorum_needed", "committed", "applied", "ever_had_leader", "term", "pterm", "pindex", "ipq_proposal_len", "ipq_entry_len", "ipq_resp_len", "ipq_apply_len", "wal", "peers"} {
			if value, ok := group[field]; !ok || string(value) == "null" {
				missing = append(missing, name+"."+field)
			}
		}
	}
	return missing
}

func deliveryApplyGroup(raw []byte) (string, error) {
	var js struct {
		Accounts []struct {
			Name    string `json:"name"`
			Streams []struct {
				Name      string `json:"name"`
				Group     string `json:"stream_raft_group"`
				Consumers []struct {
					Name  string `json:"name"`
					Group string `json:"raft_group"`
				} `json:"consumer_raft_groups"`
			} `json:"stream_detail"`
		} `json:"account_details"`
	}
	if err := json.Unmarshal(raw, &js); err != nil {
		return "", err
	}
	for _, account := range js.Accounts {
		for _, stream := range account.Streams {
			if account.Name != "$G" || stream.Name != bus.IntakeDeliveriesStream {
				continue
			}
			if stream.Group == "" || len(stream.Consumers) != 2 {
				return "", errors.New("delivery stream or its two consumer Raft mappings are incomplete")
			}
			for _, route := range delivery.Routes() {
				found := false
				for _, consumer := range stream.Consumers {
					found = found || (consumer.Name == delivery.Durable(route) && consumer.Group != "")
				}
				if !found {
					return "", fmt.Errorf("%s consumer Raft mapping absent", route)
				}
			}
			return stream.Group, nil
		}
	}
	return "", errors.New("delivery stream absent from member account detail")
}

func (o *deliveryApplyObserver) get(ctx context.Context, address string, limit int64) ([]byte, int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return nil, 0, err
	}
	response, err := o.client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer response.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if len(raw) > int(limit) {
		return nil, response.StatusCode, fmt.Errorf("probe response exceeds %d bytes; not silently truncated", limit)
	}
	if err == nil && response.StatusCode != http.StatusOK {
		err = fmt.Errorf("HTTP %d: %s", response.StatusCode, raw)
	}
	return raw, response.StatusCode, err
}

func (o *deliveryApplyObserver) profile(trigger string) {
	o.mu.Lock()
	if o.profiled || o.closed {
		o.mu.Unlock()
		return
	}
	o.profiled = true
	o.work.Add(1)
	o.mu.Unlock()
	go func() {
		defer o.work.Done()
		var work sync.WaitGroup
		for i, address := range o.profileAddress {
			for _, profile := range []string{"profile?seconds=1", "mutex?seconds=1", "block?seconds=1", "goroutine?debug=2"} {
				work.Add(1)
				go func() {
					defer work.Done()
					start := time.Now().UTC()
					ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
					defer cancel()
					raw, status, err := o.get(ctx, "http://"+address+"/debug/pprof/"+profile, 8<<20)
					name, _, _ := strings.Cut(profile, "?")
					file := filepath.Join(o.rig.out, fmt.Sprintf("member-%d-%s.profile", i, name))
					if err == nil {
						err = os.WriteFile(file, raw, 0o600)
					}
					o.profiles.Write(map[string]any{"trigger": trigger, "member": i, "profile": profile,
						"start": start, "end": time.Now().UTC(), "http_status": status, "bytes": len(raw),
						"path": file, "sha256": deliveryApplyDigest(raw), "error": deliveryApplyError(err),
						"mutex_sampling_disabled": name == "mutex", "block_sampling_rate_ns": 1000000})
					if err != nil {
						o.evidenceError(fmt.Sprintf("member %d profile %s: %v", i, profile, err))
					}
				}()
			}
		}
		work.Wait()
	}()
}

func (o *deliveryApplyObserver) stop() {
	o.stopOnce.Do(func() {
		o.mu.Lock()
		o.closed = true
		profiled := o.profiled
		o.mu.Unlock()
		if o.cancel != nil {
			o.cancel()
		}
		o.work.Wait()
		if !profiled {
			o.profiles.Write(map[string]any{"status": "not_triggered", "reason": "no sentinel exceeded 250ms and no member pause was observed"})
		}
		o.samples.flush()
		o.profiles.flush()
		o.events.flush()
	})
}

func deliveryApplySaveLogs(t testing.TB, stack *Stack, out string) {
	t.Helper()
	entries, err := os.ReadDir(filepath.Join(stack.Dir, "logs"))
	if err != nil {
		t.Errorf("enumerate complete stack logs: %v", err)
		return
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".log") {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(stack.Dir, "logs", entry.Name()))
		if err != nil {
			t.Errorf("retain complete %s: %v", entry.Name(), err)
			continue
		}
		if err := os.WriteFile(filepath.Join(out, entry.Name()), []byte(stack.clean(string(raw))), 0o600); err != nil {
			t.Error(err)
		}
	}
}

func TestDeliveryApplyRejectsMissingEvidence(t *testing.T) {
	if missing := deliveryApplyCheckRaft([]byte(`{"$G":{}}`), "delivery"); len(missing) == 0 {
		t.Fatal("an omitted member observation looked complete")
	}
	if missing := deliveryApplyCheckRaft([]byte(`{"$G":{"delivery":{"committed":100001,"applied":0}}}`), "delivery"); len(missing) == 0 {
		t.Fatal("queue and topology fields may not be imputed from an apply gap")
	}
	w := &deliveryApplyWire{records: map[string]*deliveryApplyWireRecord{}, log: tenfoldOpenLog(t, t.TempDir(), "wire.jsonl")}
	p := deliveryApplyProbe{Pair: 0, Path: "direct", Route: delivery.GitHub, ID: "probe", BodySHA256: strings.Repeat("a", 64)}
	if failures := w.qualify([]deliveryApplyProbe{p}); len(failures) == 0 {
		t.Fatal("a publisher with no observed request looked complete")
	}
	identity, err := delivery.NewIdentity(p.Route, p.ID, p.BodySHA256)
	if err != nil {
		t.Fatal(err)
	}
	w.records[delivery.MessageID(identity)] = &deliveryApplyWireRecord{Request: time.Now()}
	if failures := w.qualify([]deliveryApplyProbe{p}); len(failures) == 0 {
		t.Fatal("a successful publisher without an observed acknowledgement looked complete")
	}
}
