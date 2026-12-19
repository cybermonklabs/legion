//go:build intake_harness && envoy_role_redelivery_diagnostic && unix

package harness

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/intake/proctest"
	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/loadtest/envoyload"
	"github.com/sjawhar/envoy/testcheckout"
)

type rolePulseRPC struct {
	Class              string     `json:"class"`
	Server             string     `json:"server"`
	Subject            string     `json:"subject"`
	Reply              string     `json:"reply"`
	Key                string     `json:"key"`
	StartedAt          time.Time  `json:"started_at"`
	AnsweredAt         *time.Time `json:"answered_at"`
	ElapsedNS          *int64     `json:"elapsed_ns"`
	Outcome            string     `json:"outcome"`
	began              time.Time
	ServerError        *nats.APIError `json:"server_error"`
	ReplyAfterWindowAt *time.Time     `json:"reply_after_window_at,omitempty"`
}

type rolePulseWireSummary struct {
	PulseStart           time.Time      `json:"pulse_start"`
	WindowStart          time.Time      `json:"window_start"`
	WindowEnd            time.Time      `json:"window_end"`
	Attribution          string         `json:"attribution"`
	Requests             []rolePulseRPC `json:"requests_started_in_window"`
	CarriedClaimReads    []rolePulseRPC `json:"claim_reads_outstanding_at_window_start"`
	ClaimReads           int            `json:"leader_claim_reads_started_in_window"`
	CohortClaimReads     int            `json:"role_cohort_leader_claim_reads_started_in_window"`
	PeakClaimInFlight    int            `json:"peak_claim_reads_in_flight_in_window"`
	UnansweredClaimReads int            `json:"claim_reads_without_reply_by_window_end"`
	ConsumerAPIRequests  int            `json:"consumer_api_requests_started_in_window"`
	PullRequests         int            `json:"pull_requests_started_in_window"`
	ServerQueueWaitNS    *int64         `json:"server_queue_wait_ns"`
	ServerServiceNS      *int64         `json:"server_service_ns"`
	PreRPCQueueWaitNS    *int64         `json:"pre_rpc_queue_wait_ns"`
	QueueMeasurement     string         `json:"queue_measurement"`
	ProxyConnections     []int          `json:"proxy_connections_at_capture"`
	Control              string         `json:"measurement_control"`
}

type rolePulseWireRaw struct {
	CapturedAt       time.Time      `json:"captured_at"`
	Timing           string         `json:"timing"`
	Requests         []rolePulseRPC `json:"requests"`
	ProxyConnections []int          `json:"proxy_connections_at_capture"`
	Control          string         `json:"measurement_control"`
}

type rolePulseWire struct {
	mu       sync.Mutex
	requests []rolePulseRPC
	pending  map[*nats.Msg]int
	proxies  []*proctest.WireProxy
	urls     string
	control  string
}

func rolePulseStartWire(t testing.TB, stack *Stack, control string) *rolePulseWire {
	t.Helper()
	w := &rolePulseWire{pending: map[*nats.Msg]int{}, control: control}
	var urls []string
	for i, endpoint := range strings.Split(stack.URLs(), ",") {
		name := stack.Server(i).Name
		proxy := proctest.StartWireProxy(t, endpoint)
		proxy.Set(func(msg *nats.Msg) bool {
			if !strings.HasPrefix(msg.Subject, "$JS.API.") {
				return true
			}
			row := rolePulseRPC{Class: "other_api", Server: name, Subject: msg.Subject, Reply: msg.Reply, Outcome: "unanswered"}
			switch {
			case msg.Subject == "$JS.API.STREAM.MSG.GET.KV_"+bus.RoleClaimBucket:
				row.Class = "leader_claim_get"
				var request struct {
					LastBySubject string `json:"last_by_subj"`
				}
				if json.Unmarshal(msg.Data, &request) == nil {
					row.Key = strings.TrimPrefix(request.LastBySubject, "$KV."+bus.RoleClaimBucket+".")
				}
				if control == "omit_claim_observation" {
					return true
				}
			case strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER.MSG.NEXT."):
				row.Class, row.Outcome = "consumer_pull", "multi_reply_request"
			case strings.HasPrefix(msg.Subject, "$JS.API.CONSUMER."):
				row.Class = "consumer_api"
			}
			// Stamped under w.mu, so a snapshot taken after a window's end holds every request and
			// reply stamped at or before that end.
			w.mu.Lock()
			row.began = time.Now()
			row.StartedAt = row.began.UTC()
			w.pending[msg] = len(w.requests)
			w.requests = append(w.requests, row)
			w.mu.Unlock()
			return true
		}, func(request *nats.Msg, reply []byte) {
			w.mu.Lock()
			defer w.mu.Unlock()
			finished := time.Now()
			at := finished.UTC()
			index, ok := w.pending[request]
			if !ok {
				return
			}
			delete(w.pending, request)
			row := &w.requests[index]
			row.AnsweredAt = &at
			elapsed := finished.Sub(row.began).Nanoseconds()
			row.ElapsedNS = &elapsed
			if row.Class == "consumer_pull" {
				row.Outcome = "first_reply_only_not_rpc_completion"
				return
			}
			var answer struct {
				Error *nats.APIError `json:"error"`
			}
			if err := json.Unmarshal(reply, &answer); err != nil {
				row.Outcome = "undecodable_reply"
				return
			}
			row.ServerError = answer.Error
			row.Outcome = "answered"
			if answer.Error != nil {
				row.Outcome = "server_error"
			}
		})
		w.proxies = append(w.proxies, proxy)
		urls = append(urls, proxy.URL())
	}
	w.urls = strings.Join(urls, ",")
	return w
}

func (w *rolePulseWire) summary(start, end time.Time) rolePulseWireSummary {
	w.mu.Lock()
	requests := append([]rolePulseRPC{}, w.requests...)
	w.mu.Unlock()
	result := rolePulseSummarize(requests, start, end)
	result.Control = w.control
	for _, p := range w.proxies {
		result.ProxyConnections = append(result.ProxyConnections, p.Connections())
	}
	return result
}

func (w *rolePulseWire) raw() rolePulseWireRaw {
	w.mu.Lock()
	result := rolePulseWireRaw{CapturedAt: time.Now().UTC(), Control: w.control, Requests: append([]rolePulseRPC{}, w.requests...),
		Timing: "unclipped capture: answered_at is the first reply observed by captured_at; no window attribution is applied"}
	w.mu.Unlock()
	for _, p := range w.proxies {
		result.ProxyConnections = append(result.ProxyConnections, p.Connections())
	}
	return result
}

func rolePulseSummarize(requests []rolePulseRPC, start, end time.Time) rolePulseWireSummary {
	result := rolePulseWireSummary{WindowStart: start, WindowEnd: end,
		Attribution:      "requests started in [window_start, window_end]; claim reads started earlier and unanswered at window_start are carried, with in-flight edges from window_start; a reply after window_end is no_reply_by_window_end with reply_after_window_at retained; role-redelivery-wire-all.json holds the unclipped capture",
		QueueMeasurement: "unavailable: the wire exposes RPC boundaries, not server enqueue/start/end or listener pre-RPC admission boundaries"}
	type edge struct {
		at    time.Time
		delta int
	}
	var edges []edge
	for _, row := range requests {
		if row.StartedAt.After(end) {
			continue
		}
		carried := row.StartedAt.Before(start)
		if carried && (row.Class != "leader_claim_get" || (row.AnsweredAt != nil && !row.AnsweredAt.After(start))) {
			continue
		}
		if row.AnsweredAt != nil && row.AnsweredAt.After(end) {
			late := *row.AnsweredAt
			row.ReplyAfterWindowAt = &late
			row.AnsweredAt, row.ElapsedNS, row.ServerError, row.Outcome = nil, nil, nil, "no_reply_by_window_end"
		}
		if row.Class == "leader_claim_get" {
			opened := row.StartedAt
			if carried {
				opened = start
			}
			edges = append(edges, edge{opened, 1})
			if row.AnsweredAt == nil {
				result.UnansweredClaimReads++
			} else {
				edges = append(edges, edge{*row.AnsweredAt, -1})
			}
		}
		if carried {
			result.CarriedClaimReads = append(result.CarriedClaimReads, row)
			continue
		}
		result.Requests = append(result.Requests, row)
		switch row.Class {
		case "leader_claim_get":
			result.ClaimReads++
			if strings.HasPrefix(row.Key, "role-pulse-role-") {
				result.CohortClaimReads++
			}
		case "consumer_api":
			result.ConsumerAPIRequests++
		case "consumer_pull":
			result.PullRequests++
		}
	}
	sort.Slice(edges, func(i, j int) bool {
		if edges[i].at.Equal(edges[j].at) {
			return edges[i].delta < edges[j].delta
		}
		return edges[i].at.Before(edges[j].at)
	})
	inflight := 0
	for _, e := range edges {
		inflight += e.delta
		result.PeakClaimInFlight = max(result.PeakClaimInFlight, inflight)
	}
	return result
}

func TestRolePulseWireSummaryClipsToItsWindow(t *testing.T) {
	t.Parallel()
	at := func(hour, minute, second int) time.Time {
		return time.Date(2026, 12, 13, hour, minute, second, 0, time.UTC)
	}
	reply := func(hour, minute, second int) *time.Time {
		value := at(hour, minute, second)
		return &value
	}
	elapsed := func(seconds int64) *int64 {
		value := seconds * int64(time.Second)
		return &value
	}
	rows := []rolePulseRPC{
		{Class: "leader_claim_get", Reply: "before-left", Key: "role-pulse-role-000000", StartedAt: at(9, 59, 50), AnsweredAt: reply(9, 59, 55), ElapsedNS: elapsed(5), Outcome: "answered"},
		{Class: "leader_claim_get", Reply: "carried-inside", Key: "role-pulse-role-000001", StartedAt: at(9, 59, 58), AnsweredAt: reply(10, 0, 10), ElapsedNS: elapsed(12), Outcome: "answered"},
		{Class: "leader_claim_get", Reply: "inside-late-reply", Key: "role-pulse-role-000002", StartedAt: at(10, 0, 5), AnsweredAt: reply(10, 1, 5), ElapsedNS: elapsed(60), Outcome: "server_error", ServerError: &nats.APIError{Code: 503, Description: "late"}},
		{Class: "leader_claim_get", Reply: "carried-unanswered", Key: "role-pulse-role-000003", StartedAt: at(9, 59, 59), Outcome: "unanswered"},
		{Class: "leader_claim_get", Reply: "inside-replied", Key: "role-pulse-non-role-000000", StartedAt: at(10, 0, 20), AnsweredAt: reply(10, 0, 30), ElapsedNS: elapsed(10), Outcome: "answered"},
		{Class: "consumer_api", Reply: "inside-consumer", StartedAt: at(10, 0, 40), AnsweredAt: reply(10, 0, 41), ElapsedNS: elapsed(1), Outcome: "answered"},
		{Class: "leader_claim_get", Reply: "after-end-unanswered", Key: "role-pulse-role-000004", StartedAt: at(10, 1, 1), Outcome: "unanswered"},
		{Class: "leader_claim_get", Reply: "after-end-replied", Key: "role-pulse-role-000005", StartedAt: at(10, 1, 2), AnsweredAt: reply(10, 1, 3), ElapsedNS: elapsed(1), Outcome: "answered"},
		{Class: "consumer_api", Reply: "after-end-consumer", StartedAt: at(10, 1, 4), Outcome: "unanswered"},
	}
	ids := func(rows []rolePulseRPC) []string {
		var out []string
		for _, row := range rows {
			out = append(out, row.Reply)
		}
		return out
	}
	got := rolePulseSummarize(rows, at(10, 0, 0), at(10, 1, 0))
	if !got.WindowStart.Equal(at(10, 0, 0)) || !got.WindowEnd.Equal(at(10, 1, 0)) {
		t.Fatalf("window = %s..%s, want 10:00:00..10:01:00", got.WindowStart, got.WindowEnd)
	}
	if want := []string{"carried-inside", "carried-unanswered"}; !slices.Equal(ids(got.CarriedClaimReads), want) {
		t.Fatalf("carried claim reads = %v, want %v", ids(got.CarriedClaimReads), want)
	}
	if want := []string{"inside-late-reply", "inside-replied", "inside-consumer"}; !slices.Equal(ids(got.Requests), want) {
		t.Fatalf("requests started in the window = %v, want %v", ids(got.Requests), want)
	}
	if got.ClaimReads != 2 || got.CohortClaimReads != 1 || got.PeakClaimInFlight != 3 || got.UnansweredClaimReads != 2 || got.ConsumerAPIRequests != 1 || got.PullRequests != 0 {
		t.Fatalf("claims %d, cohort claims %d, peak in flight %d, without reply %d, consumer API %d, pulls %d; want 2, 1, 3, 2, 1, 0",
			got.ClaimReads, got.CohortClaimReads, got.PeakClaimInFlight, got.UnansweredClaimReads, got.ConsumerAPIRequests, got.PullRequests)
	}
	late := got.Requests[0]
	if late.AnsweredAt != nil || late.ElapsedNS != nil || late.ServerError != nil || late.Outcome != "no_reply_by_window_end" || late.ReplyAfterWindowAt == nil || !late.ReplyAfterWindowAt.Equal(at(10, 1, 5)) {
		t.Fatalf("the reply after the window's end reads %+v, want no reply by the end and the late reply at 10:01:05 kept apart", late)
	}
	inside := got.CarriedClaimReads[0]
	if !inside.StartedAt.Equal(at(9, 59, 58)) || inside.AnsweredAt == nil || !inside.AnsweredAt.Equal(at(10, 0, 10)) || inside.Outcome != "answered" || inside.ReplyAfterWindowAt != nil {
		t.Fatalf("the carried read answered inside the window reads %+v, want its 09:59:58 start and 10:00:10 answer", inside)
	}
	missing := got.CarriedClaimReads[1]
	if missing.AnsweredAt != nil || missing.ElapsedNS != nil || missing.Outcome != "unanswered" || missing.ReplyAfterWindowAt != nil {
		t.Fatalf("the carried read with no reply reads %+v, want it unanswered with no elapsed time", missing)
	}
	if raw := rows[2]; raw.AnsweredAt == nil || !raw.AnsweredAt.Equal(at(10, 1, 5)) || raw.Outcome != "server_error" || raw.ServerError == nil || raw.ElapsedNS == nil {
		t.Fatalf("the summary changed the raw capture: %+v", raw)
	}
}

func TestRolePulsePreparationCutRejectsCanceledSnapshots(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		after  uint64
		events []listenertest.Event
		ctxErr error
		want   uint64
	}{
		{name: "delta", after: 40, events: []listenertest.Event{{Seq: 41}, {Seq: 47}}, want: 47},
		{name: "empty delta preserves the carried cut", after: 47, want: 47},
		{name: "canceled empty read is not an empty snapshot", after: 47, ctxErr: context.Canceled, want: 47},
		{name: "deadline during a read cannot advance the cut", after: 47, events: []listenertest.Event{{Seq: 48}}, ctxErr: context.DeadlineExceeded, want: 47},
	} {
		t.Run(row.name, func(t *testing.T) {
			got, err := rolePulsePreparationCut(row.after, row.events, row.ctxErr)
			if got != row.want || !errors.Is(err, row.ctxErr) {
				t.Fatalf("cut = %d, error = %v; want %d, %v", got, err, row.want, row.ctxErr)
			}
		})
	}
}

type rolePulsePreparationLedger struct {
	Arm         string                 `json:"arm"`
	Status      string                 `json:"status"`
	CapturedAt  time.Time              `json:"captured_at"`
	Capture     string                 `json:"capture"`
	CutMeaning  string                 `json:"cut_meaning"`
	Limitations []string               `json:"limitations"`
	Operations  []rolePulsePreparation `json:"operations"`
}

type rolePulsePreparation struct {
	Arm               string                      `json:"arm"`
	Cohort            string                      `json:"cohort"`
	Index             *int                        `json:"index"`
	Session           string                      `json:"session"`
	Frame             *int                        `json:"frame"`
	Operation         string                      `json:"operation"`
	StartedAt         time.Time                   `json:"started_at"`
	FinishedAt        time.Time                   `json:"finished_at"`
	ElapsedNS         int64                       `json:"elapsed_ns"`
	SharedDeadline    *time.Time                  `json:"shared_deadline"`
	RemainingBeforeNS *int64                      `json:"remaining_before_ns"`
	RemainingAfterNS  *int64                      `json:"remaining_after_ns"`
	ContextBefore     string                      `json:"context_error_before"`
	ContextAfter      string                      `json:"context_error_after"`
	Status            string                      `json:"status"`
	Error             string                      `json:"error"`
	Topic             string                      `json:"topic,omitempty"`
	PayloadPrefix     string                      `json:"payload_identity_prefix,omitempty"`
	PayloadBytes      *int                        `json:"payload_bytes,omitempty"`
	Hold              string                      `json:"hold,omitempty"`
	Expected          *int                        `json:"expected,omitempty"`
	Observed          *int                        `json:"observed,omitempty"`
	MissingSessions   []string                    `json:"missing_sessions,omitempty"`
	Frames            []envoyload.FrameTranscript `json:"frames,omitempty"`
	CursorAfter       *uint64                     `json:"cursor_requested_after,omitempty"`
	CursorCut         *uint64                     `json:"cursor_cut,omitempty"`
	CursorEvents      *int                        `json:"cursor_events,omitempty"`
	HTTP              *rolePulsePreparationHTTP   `json:"http,omitempty"`
}

func rolePulsePreparationCut(after uint64, events []listenertest.Event, ctxErr error) (uint64, error) {
	if ctxErr != nil {
		return after, ctxErr
	}
	if len(events) != 0 {
		after = events[len(events)-1].Seq
	}
	return after, nil
}

func (r *rolePulseRig) prepare(t *testing.T, row rolePulsePreparation, call func(*rolePulsePreparation) error) {
	t.Helper()
	started := time.Now()
	row.Arm, row.StartedAt = r.preparation.Arm, started.UTC()
	if err := r.ctx.Err(); err != nil {
		row.ContextBefore = err.Error()
	}
	deadline, bounded := r.ctx.Deadline()
	if bounded {
		stamp, remaining := deadline.UTC(), deadline.Sub(started).Nanoseconds()
		row.SharedDeadline, row.RemainingBeforeNS = &stamp, &remaining
	}
	returned, failedBefore := false, t.Failed()
	var err, contextAfter error
	var finished time.Time
	defer func() {
		if !returned {
			finished, contextAfter = time.Now(), r.ctx.Err()
		}
		row.FinishedAt, row.ElapsedNS = finished.UTC(), finished.Sub(started).Nanoseconds()
		if contextAfter != nil {
			row.ContextAfter = contextAfter.Error()
		}
		if bounded {
			remaining := deadline.Sub(finished).Nanoseconds()
			row.RemainingAfterNS = &remaining
		}
		row.Status = "completed"
		switch {
		case !returned:
			row.Status, row.Error = "failed_without_return", "the operation did not return; the original failure remains in the test output"
		case err != nil:
			row.Status, row.Error = "failed", r.stack.clean(err.Error())
		case !failedBefore && t.Failed():
			row.Status, row.Error = "failed_without_error", "the operation reported a test failure without returning an error; see the original test output"
		}
		r.preparation.Operations = append(r.preparation.Operations, row)
	}()
	err = call(&row)
	finished, contextAfter = time.Now(), r.ctx.Err()
	returned = true
	if err != nil {
		index, frame := "not_applicable", "not_applicable"
		if row.Index != nil {
			index = fmt.Sprint(*row.Index)
		}
		if row.Frame != nil {
			frame = fmt.Sprint(*row.Frame)
		}
		t.Fatalf("preparation arm=%s cohort=%s session=%s operation=%s index=%s frame=%s: %v",
			row.Arm, row.Cohort, row.Session, row.Operation, index, frame, err)
	}
}

func (r *rolePulseRig) capturePreparation(t *testing.T, status string) {
	t.Helper()
	r.preparation.Status, r.preparation.CapturedAt = status, time.Now().UTC()
	r.preparation.Capture = "before session Abandon and child-process teardown"
	writeJSON(t, filepath.Join(r.out, "role-redelivery-preparation.json"), r.preparation)
}

type rolePulseTextReading struct {
	Path  string  `json:"path"`
	Value *string `json:"value"`
	Error string  `json:"error"`
}

type rolePulseSample struct {
	Phase       string                 `json:"phase"`
	ScheduledAt time.Time              `json:"scheduled_at"`
	Status      string                 `json:"status"`
	Error       string                 `json:"error"`
	At          time.Time              `json:"at"`
	FinishedAt  time.Time              `json:"finished_at"`
	DriverPID   int                    `json:"driver_pid"`
	ListenerPID int                    `json:"listener_pid"`
	CPUStat     apartDiagnosticReading `json:"cpu_stat"`
	CPUMax      apartDiagnosticReading `json:"cpu_max"`
	Resources   []rolePulseTextReading `json:"resources"`
	Servers     []apartClusterServer   `json:"servers"`
}

func (r *rolePulseRig) sample(phase string) rolePulseSample {
	row := rolePulseSample{Phase: phase, Status: "sampled", At: time.Now().UTC(), DriverPID: os.Getpid(), ListenerPID: r.listener.Cmd.Process.Pid,
		CPUStat: apartReadCPU("/sys/fs/cgroup/cpu.stat", false), CPUMax: apartReadCPU("/sys/fs/cgroup/cpu.max", true)}
	for _, path := range []string{"/sys/fs/cgroup/memory.current", "/sys/fs/cgroup/memory.max", "/sys/fs/cgroup/memory.events",
		"/proc/self/cgroup", "/proc/self/status", fmt.Sprintf("/proc/%d/cgroup", row.ListenerPID), fmt.Sprintf("/proc/%d/status", row.ListenerPID)} {
		row.Resources = append(row.Resources, rolePulseReadText(path))
	}
	for _, server := range r.stack.servers {
		row.Resources = append(row.Resources, rolePulseReadText(fmt.Sprintf("/proc/%d/status", server.PID())), rolePulseReadText(fmt.Sprintf("/proc/%d/cgroup", server.PID())))
	}
	var wg sync.WaitGroup
	row.Servers = make([]apartClusterServer, len(r.stack.servers))
	for i, server := range r.stack.servers {
		wg.Add(1)
		go func(i int, server *Program) {
			defer wg.Done()
			row.Servers[i] = apartClusterServer{Name: server.Name, PID: server.PID(),
				Varz: apartReadClusterHTTP(r.ctx, server.MetricsAddress, "/varz", apartVarzFields),
				JSz:  apartReadClusterHTTP(r.ctx, server.MetricsAddress, "/jsz", []string{"meta_cluster.leader", "meta_cluster.cluster_size", "api.total", "api.errors", "api.inflight"})}
		}(i, server)
	}
	wg.Wait()
	row.FinishedAt = time.Now().UTC()
	return row
}

func (r *rolePulseRig) topology(t testing.TB) map[string]any {
	t.Helper()
	result := map[string]any{"kind": "replicated3nodeNATS", "creator": "harness.Stack.startCluster", "replicas": 3,
		"listener_count": 1, "nats_urls": r.stack.URLs(), "listener_proxy_urls": r.probe.urls,
		"listener_tag": listenertest.ObservationTag, "driver_gomaxprocs": runtime.GOMAXPROCS(0)}
	var servers []map[string]any
	for i, server := range r.stack.servers {
		servers = append(servers, map[string]any{"name": server.Name, "pid": server.PID(), "monitor": server.MetricsAddress,
			"configuration": rolePulseFile(filepath.Join(r.stack.Dir, fmt.Sprintf("nats-%d.json", i))),
			"varz_identity": rolePulseServerIdentity(server.MetricsAddress)})
		path := filepath.Join(r.stack.Dir, fmt.Sprintf("nats-%d.json", i))
		raw, err := os.ReadFile(path)
		var configuration map[string]any
		if err == nil {
			err = json.Unmarshal(raw, &configuration)
		}
		if err != nil {
			servers[len(servers)-1]["configuration_error"] = err.Error()
		} else {
			delete(configuration, "authorization")
			servers[len(servers)-1]["configuration_without_authorization"] = configuration
		}
	}
	result["servers"] = servers
	var streams []map[string]any
	for _, name := range append([]string{bus.Stream}, rolePulseBucketStreams()...) {
		info, err := r.js.StreamInfo(name, nats.Context(r.ctx))
		entry := map[string]any{"name": name, "info": info, "error": ""}
		if err != nil {
			entry["error"] = err.Error()
		} else if info.Config.Replicas != 3 || info.Config.Storage != nats.FileStorage {
			t.Errorf("%s does not have the declared three-copy file storage: %+v", name, info.Config)
		}
		streams = append(streams, entry)
	}
	result["streams"] = streams
	return result
}

func rolePulseBucketStreams() []string {
	var streams []string
	for _, bucket := range bus.ListenerBuckets() {
		streams = append(streams, "KV_"+bucket)
	}
	return streams
}

func rolePulseServerIdentity(address string) map[string]any {
	data, status := getHTTP("http://" + address + "/varz")
	result := map[string]any{"http_status": status, "values": nil, "missing": []string{}, "error": ""}
	var body map[string]json.RawMessage
	if status != 200 {
		result["error"] = fmt.Sprintf("varz identity read did not return HTTP 200 (status %d; 0 means no HTTP answer)", status)
		return result
	}
	if err := json.Unmarshal(data, &body); err != nil {
		result["error"] = "varz identity was not a JSON object"
		return result
	}
	values := map[string]json.RawMessage{}
	var missing []string
	for _, name := range []string{"server_id", "server_name", "version", "host", "port", "start", "now", "max_payload", "max_connections"} {
		if value, ok := body[name]; ok {
			values[name] = value
		} else {
			missing = append(missing, name)
		}
	}
	result["values"], result["missing"] = values, missing
	return result
}

func rolePulseReadText(path string) rolePulseTextReading {
	row := rolePulseTextReading{Path: path}
	data, err := os.ReadFile(path)
	if err != nil {
		row.Error = err.Error()
	} else {
		text := string(data)
		row.Value = &text
	}
	return row
}

func rolePulseDigest(data []byte) string {
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:])
}

func rolePulseFile(path string) map[string]any {
	row := map[string]any{"path": path, "sha256": nil, "bytes": nil, "error": ""}
	file, err := os.Open(path)
	if err != nil {
		row["error"] = err.Error()
		return row
	}
	defer file.Close()
	digest := sha256.New()
	size, err := io.Copy(digest, file)
	if err != nil {
		row["error"] = err.Error()
	} else {
		row["sha256"], row["bytes"] = hex.EncodeToString(digest.Sum(nil)), size
	}
	return row
}

func rolePulseReadIdentity(t testing.TB) map[string]any {
	t.Helper()
	declared := map[string]any{}
	input := map[string]any{"status": "not_supplied", "path": nil, "sha256": nil}
	if path := os.Getenv("ROLE_PULSE_IDENTITY"); path != "" {
		if !filepath.IsAbs(path) {
			t.Fatal("ROLE_PULSE_IDENTITY must be an absolute path when supplied")
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(data, &declared); err != nil || declared == nil {
			t.Fatal("ROLE_PULSE_IDENTITY must contain a JSON object")
		}
		input["status"], input["path"], input["sha256"] = "read", path, rolePulseDigest(data)
	}
	var missingSource []string
	for key, pattern := range map[string]string{
		"source_commit":         `^[a-f0-9]{40}$`,
		"source_tree":           `^[a-f0-9]{40}$`,
		"source_archive_sha256": `^[a-f0-9]{64}$`,
	} {
		value, supplied := declared[key]
		if !supplied || value == nil || value == "" {
			missingSource = append(missingSource, key)
			continue
		}
		text, ok := value.(string)
		if !ok || !regexp.MustCompile(pattern).MatchString(text) {
			t.Fatalf("ROLE_PULSE_IDENTITY has an invalid supplied %s", key)
		}
	}
	sort.Strings(missingSource)
	runtimeFields := []string{"run_id", "job_uid", "pod_uid", "node", "image_digest"}
	runtimeValues := map[string]any{}
	for _, key := range runtimeFields {
		runtimeValues[key] = nil
	}
	identity := map[string]any{
		"declared":                    declared,
		"declaration_input":           input,
		"missing_source_declarations": missingSource,
		"approved_resource_envelope":  map[string]any{"cpu_cores": 8, "memory_bytes": int64(16) << 30},
		"outer_runtime_metadata": map[string]any{
			"status": "not_bound", "values": runtimeValues, "missing": runtimeFields,
			"reason": "the existing external route's watcher binds actual metadata after submission; input declarations are not that binding",
		},
		"qualification": "unqualified_pending_independent_source_and_runtime_binding",
	}
	archive := map[string]any{"path": nil, "sha256": nil, "bytes": nil, "error": "source_archive_path not supplied"}
	if value, supplied := declared["source_archive_path"]; supplied && value != nil && value != "" {
		path, ok := value.(string)
		if !ok || !filepath.IsAbs(path) {
			t.Fatal("source_archive_path must be an absolute path when supplied")
		}
		archive = rolePulseFile(path)
		if expected, ok := declared["source_archive_sha256"].(string); ok && expected != "" && archive["error"] == "" && archive["sha256"] != expected {
			t.Fatal("the observed staged source archive differs from its declared SHA256")
		}
	}
	identity["source_archive_observed"] = archive
	identity["go_version"] = runtime.Version()
	identity["goos"], identity["goarch"] = runtime.GOOS, runtime.GOARCH
	identity["driver_pid"] = os.Getpid()
	if executable, err := os.Executable(); err != nil {
		identity["driver_binary_error"] = err.Error()
	} else {
		identity["driver_binary"] = rolePulseFile(executable)
	}
	if build, ok := debug.ReadBuildInfo(); ok {
		identity["driver_build_info"] = build
	}
	module := filepath.Clean(filepath.Join(testcheckout.Dir(t), "..", "..", ".."))
	var sources []map[string]any
	for _, relative := range []string{"go.mod", "go.sum", "cmd/listener/role_takeover.go", "cmd/listener/role_keep.go", "cmd/listener/session_relay.go",
		"cmd/listener/confirmed.go", "cmd/listener/observation_hooks_control.go", "internal/bus/session_pull.go", "internal/bus/session_consumers.go",
		"internal/store/roles.go", "internal/intake/proctest/wire.go", "internal/intake/harness/stack_test.go", "internal/intake/harness/program_test.go",
		"internal/intake/harness/role_redelivery_diagnostic_test.go", "internal/intake/harness/role_redelivery_observe_test.go",
		"cmd/listener/observation_barriers.go", "internal/listenertest/control.go", "internal/testwait/testwait.go",
		"loadtest/listenerclient/listenerclient.go",
		"loadtest/envoyload/profiles.go", "loadtest/envoyload/sessions_listener.go"} {
		row := rolePulseFile(filepath.Join(module, relative))
		row["path"] = relative
		sources = append(sources, row)
		if row["error"] != "" {
			t.Errorf("source identity for %s: %s", relative, row["error"])
		}
	}
	for _, relative := range []string{"go.work", "go.work.sum"} {
		sources = append(sources, rolePulseFile(filepath.Join(module, "..", "..", relative)))
	}
	identity["source_files"] = sources
	identity["cgroup_path"] = rolePulseReadText("/proc/self/cgroup")
	identity["initial_cpu_max"] = apartReadCPU("/sys/fs/cgroup/cpu.max", true)
	identity["initial_memory_max"] = rolePulseReadText("/sys/fs/cgroup/memory.max")
	identity["initial_environment_gomaxprocs"] = os.Getenv("GOMAXPROCS")
	identity["registration_interval_ns"] = int64(30 * time.Second)
	identity["answer_policy"] = "persistent_received_only_for_both_backlog_cohorts"
	return identity
}

func rolePulseClaimLogs(summary *rolePulseSummary, stack *Stack, lines string) {
	if len(summary.Windows) == 0 {
		return
	}
	start, end := summary.Windows[0].Start, summary.Windows[len(summary.Windows)-1].End
	for line := range strings.Lines(lines) {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var row struct {
			Time string `json:"time"`
			TS   string `json:"ts"`
		}
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			summary.LogErrors = append(summary.LogErrors, "undecodable claim-read give-back line: "+stack.clean(line))
			continue
		}
		stamp := row.Time
		if stamp == "" {
			stamp = row.TS
		}
		at, err := time.Parse(time.RFC3339Nano, stamp)
		if err != nil {
			summary.LogErrors = append(summary.LogErrors, "claim-read give-back has no usable timestamp: "+stack.clean(line))
			continue
		}
		if at.Before(start) || at.After(end) {
			continue
		}
		summary.GiveBackLines = append(summary.GiveBackLines, stack.clean(line))
		if strings.Contains(line, "deadline exceeded") || strings.Contains(line, "timeout") {
			summary.TimeoutLines = append(summary.TimeoutLines, stack.clean(line))
		}
	}
}

type rolePulseHTTPKey struct{}

type rolePulseHTTPObservation struct {
	status      int
	preparation *rolePulseHTTPTrace
}

type rolePulseHTTPTransport struct {
	base http.RoundTripper
}

type rolePulseHTTPWrite struct {
	At    time.Time `json:"at"`
	Error string    `json:"error"`
}

type rolePulsePreparationHTTP struct {
	Method              string               `json:"method"`
	Path                string               `json:"path"`
	RoundTripStartedAt  *time.Time           `json:"round_trip_started_at"`
	RoundTripFinishedAt *time.Time           `json:"round_trip_finished_at"`
	Writes              []rolePulseHTTPWrite `json:"wrote_request"`
	FirstResponseByteAt *time.Time           `json:"first_response_byte_at"`
	Status              *int                 `json:"status"`
	Error               string               `json:"round_trip_error"`
	Missing             []string             `json:"missing"`
}

type rolePulseHTTPTrace struct {
	mu      sync.Mutex
	reading rolePulsePreparationHTTP
}

func (p *rolePulseHTTPTrace) snapshot() *rolePulsePreparationHTTP {
	p.mu.Lock()
	result := p.reading
	result.Writes = slices.Clone(result.Writes)
	p.mu.Unlock()
	if result.RoundTripStartedAt == nil {
		result.Missing = append(result.Missing, "round_trip_start")
	}
	if result.RoundTripFinishedAt == nil {
		result.Missing = append(result.Missing, "round_trip_end")
	}
	if len(result.Writes) == 0 {
		result.Missing = append(result.Missing, "wrote_request_callback")
	}
	if result.FirstResponseByteAt == nil {
		result.Missing = append(result.Missing, "first_response_byte_callback")
	}
	if result.Status == nil {
		result.Missing = append(result.Missing, "http_status")
	}
	return &result
}

func TestRolePulsePreparationHTTPKeepsMissingBoundaries(t *testing.T) {
	t.Parallel()
	trace := &rolePulseHTTPTrace{}
	missing := trace.snapshot()
	if missing.RoundTripStartedAt != nil || missing.RoundTripFinishedAt != nil || len(missing.Writes) != 0 || missing.FirstResponseByteAt != nil || missing.Status != nil {
		t.Fatalf("unobserved HTTP boundaries = %+v, want unavailable timestamps and status", missing)
	}
	if want := []string{"round_trip_start", "round_trip_end", "wrote_request_callback", "first_response_byte_callback", "http_status"}; !slices.Equal(missing.Missing, want) {
		t.Fatalf("missing HTTP boundaries = %v, want %v", missing.Missing, want)
	}
	start := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	end := start.Add(time.Second)
	status := http.StatusServiceUnavailable
	trace.reading = rolePulsePreparationHTTP{RoundTripStartedAt: &start, RoundTripFinishedAt: &end, Status: &status,
		Writes: []rolePulseHTTPWrite{{At: start, Error: "write failed"}}, Error: "transport failed"}
	partial := trace.snapshot()
	if partial.Status == nil || *partial.Status != http.StatusServiceUnavailable || len(partial.Writes) != 1 || partial.Writes[0].Error != "write failed" || partial.Error != "transport failed" || partial.FirstResponseByteAt != nil {
		t.Fatalf("partial HTTP observation = %+v, want the real refusal/write error with no first byte imputed", partial)
	}
	if want := []string{"first_response_byte_callback"}; !slices.Equal(partial.Missing, want) {
		t.Fatalf("missing partial HTTP boundaries = %v, want %v", partial.Missing, want)
	}
}

func (t rolePulseHTTPTransport) RoundTrip(request *http.Request) (*http.Response, error) {
	observation, _ := request.Context().Value(rolePulseHTTPKey{}).(*rolePulseHTTPObservation)
	var trace *rolePulseHTTPTrace
	if observation != nil {
		trace = observation.preparation
	}
	if trace != nil {
		started := time.Now().UTC()
		trace.mu.Lock()
		trace.reading.Method, trace.reading.Path = request.Method, request.URL.Path
		trace.reading.RoundTripStartedAt = &started
		trace.mu.Unlock()
		request = request.WithContext(httptrace.WithClientTrace(request.Context(), &httptrace.ClientTrace{
			WroteRequest: func(info httptrace.WroteRequestInfo) {
				row := rolePulseHTTPWrite{At: time.Now().UTC()}
				if info.Err != nil {
					row.Error = info.Err.Error()
				}
				trace.mu.Lock()
				trace.reading.Writes = append(trace.reading.Writes, row)
				trace.mu.Unlock()
			},
			GotFirstResponseByte: func() {
				at := time.Now().UTC()
				trace.mu.Lock()
				if trace.reading.FirstResponseByteAt == nil {
					trace.reading.FirstResponseByteAt = &at
				}
				trace.mu.Unlock()
			},
		}))
	}
	response, err := t.base.RoundTrip(request)
	if observation != nil && response != nil {
		observation.status = response.StatusCode
	}
	if trace != nil {
		finished := time.Now().UTC()
		trace.mu.Lock()
		trace.reading.RoundTripFinishedAt = &finished
		if response != nil {
			status := response.StatusCode
			trace.reading.Status = &status
		}
		if err != nil {
			trace.reading.Error = err.Error()
		}
		trace.mu.Unlock()
	}
	return response, err
}
