//go:build intake_harness && unix

package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/testwait"
)

const apartSampleInterval = 10 * time.Second
const apartSampleBound = 2 * time.Second
const apartDiagnosticBodyLimit = 1 << 20

var apartCPUFields = []string{"usage_usec", "user_usec", "system_usec", "nr_periods", "nr_throttled", "throttled_usec"}
var apartVarzFields = []string{"cpu", "mem", "slow_consumers", "connections"}
var apartJSzFields = []string{"meta_cluster.leader", "meta_cluster.cluster_size", "api.total", "api.errors"}

// Values contains only fields actually read and parsed. Missing and Invalid name fields, not
// values inferred from another reading. Status distinguishes an absent source from a failed
// read, malformed input, cancellation, and an otherwise successful but incomplete reading.
type apartDiagnosticReading struct {
	Status    string         `json:"status"`
	ElapsedNS int64          `json:"elapsed_ns"`
	Values    map[string]any `json:"values,omitempty"`
	Missing   []string       `json:"missing,omitempty"`
	Invalid   []string       `json:"invalid,omitempty"`
	Error     string         `json:"error,omitempty"`
}

type apartClusterServer struct {
	Name string                 `json:"name"`
	PID  int                    `json:"pid"`
	Varz apartDiagnosticReading `json:"varz"`
	JSz  apartDiagnosticReading `json:"jsz"`
}

type apartClusterTotals struct {
	Samples       uint64 `json:"samples"`
	FailedReads   uint64 `json:"failed_reads"`
	MissingReads  uint64 `json:"missing_reads"`
	MissingFields uint64 `json:"missing_fields"`
}

type apartClusterRecord struct {
	Kind         string                  `json:"kind"`
	At           string                  `json:"at"`
	Phase        string                  `json:"phase"`
	DriverPID    int                     `json:"driver_pid"`
	StackReady   bool                    `json:"stack_ready"`
	ElapsedNS    int64                   `json:"elapsed_ns"`
	CPUStat      *apartDiagnosticReading `json:"cpu_stat,omitempty"`
	CPUMax       *apartDiagnosticReading `json:"cpu_max,omitempty"`
	Servers      []apartClusterServer    `json:"servers,omitempty"`
	Totals       apartClusterTotals      `json:"totals"`
	Logs         []tenfoldStackLog       `json:"logs,omitempty"`
	ArchiveError string                  `json:"archive_error,omitempty"`
	Error        string                  `json:"error,omitempty"`
}

type apartClusterTarget struct {
	name, address string
	pid           int
}

// The file stays open after Stop: the pre-Start archive cleanup appends its omission manifest
// after stack drain, then closes it. Only the collector writes while it runs; every later
// writer first joins it. No diagnostic failure changes the test or verdict.
type apartClusterSampler struct {
	file                    *os.File
	writeErr                error
	cpuStatPath, cpuMaxPath string
	targets                 []apartClusterTarget
	ready                   bool
	cancel                  context.CancelFunc
	done                    chan struct{}
	stopOnce                sync.Once
	totals                  apartClusterTotals

	mu            sync.Mutex
	phase         string
	scheduleStart time.Time
}

func apartOpenClusterSampler(t testing.TB, path string) *apartClusterSampler {
	t.Helper()
	file, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		t.Logf("apart cluster diagnostics unavailable: %v", err)
	}
	s := &apartClusterSampler{file: file, writeErr: err, cpuStatPath: "/sys/fs/cgroup/cpu.stat", cpuMaxPath: "/sys/fs/cgroup/cpu.max", phase: "startup"}
	s.write(s.record("awaiting_stack_readiness"))
	return s
}

func (s *apartClusterSampler) Phase(name string) {
	s.mu.Lock()
	s.phase = name
	s.mu.Unlock()
}

func (s *apartClusterSampler) Schedule(at time.Time) {
	s.mu.Lock()
	s.scheduleStart, s.phase = at, "schedule"
	s.mu.Unlock()
}

func (s *apartClusterSampler) record(kind string) apartClusterRecord {
	now := time.Now().UTC()
	s.mu.Lock()
	phase := s.phase
	if phase == "schedule" {
		switch {
		case now.Before(s.scheduleStart.Add(apartRamp)):
			phase = "schedule-ramp"
		case now.Before(s.scheduleStart.Add(apartRamp + apartSteady)):
			phase = "schedule-steady"
		default:
			phase = "schedule-finishing"
		}
	}
	s.mu.Unlock()
	return apartClusterRecord{Kind: kind, At: now.Format(time.RFC3339Nano), Phase: phase, DriverPID: os.Getpid(), StackReady: s.ready, Totals: s.totals}
}

func (s *apartClusterSampler) Start(ctx context.Context, stack *Stack) {
	// NATS programs do not restart in apart. Copy identities now rather than reading Program's
	// non-concurrent fields while cleanup or a workload transition might change a program.
	for _, server := range stack.servers {
		s.targets = append(s.targets, apartClusterTarget{name: server.Name, address: server.MetricsAddress, pid: server.PID()})
	}
	s.ready = true
	s.Phase("stack-ready")
	ctx, s.cancel = context.WithCancel(ctx)
	s.done = make(chan struct{})
	go func() {
		defer close(s.done)
		tick := time.NewTicker(apartSampleInterval)
		defer tick.Stop()
		s.sample(ctx, "initial")
		for {
			select {
			case <-ctx.Done():
				// A terminal sample uses the cancelled context: it reads current cgroup state
				// but records HTTP cancellation, never starting another request during shutdown.
				s.sample(ctx, "terminal")
				return
			case <-tick.C:
				if ctx.Err() == nil {
					s.sample(ctx, "sample")
				}
			}
		}
	}()
}

func (s *apartClusterSampler) Stop() {
	s.stopOnce.Do(func() {
		if s.cancel != nil {
			s.cancel()
			<-s.done
			return
		}
		r := s.record("terminal")
		r.Error = "stack did not reach readiness; cluster sampling did not start"
		s.write(r)
	})
}

func (s *apartClusterSampler) sample(ctx context.Context, kind string) {
	began := time.Now()
	r := s.record(kind)
	cpu := apartReadCPU(s.cpuStatPath, false)
	r.CPUStat = &cpu
	s.count(cpu)
	if kind == "initial" {
		quota := apartReadCPU(s.cpuMaxPath, true)
		r.CPUMax = &quota
		s.count(quota)
	}
	// All requests share one two-second collection budget, and each request also has its own
	// cancellation. Every request goroutine joins before this sample returns.
	asking, cancel := context.WithTimeout(ctx, apartSampleBound)
	defer cancel()
	r.Servers = make([]apartClusterServer, len(s.targets))
	var requests sync.WaitGroup
	for i, target := range s.targets {
		server := &r.Servers[i]
		server.Name, server.PID = target.name, target.pid
		requests.Add(2)
		go func() {
			defer requests.Done()
			server.Varz = apartReadClusterHTTP(asking, target.address, "/varz", apartVarzFields)
		}()
		go func() {
			defer requests.Done()
			server.JSz = apartReadClusterHTTP(asking, target.address, "/jsz", apartJSzFields)
		}()
	}
	requests.Wait()
	for _, server := range r.Servers {
		s.count(server.Varz)
		s.count(server.JSz)
	}
	s.totals.Samples++
	r.Totals, r.ElapsedNS = s.totals, time.Since(began).Nanoseconds()
	s.write(r)
}

func (s *apartClusterSampler) count(r apartDiagnosticReading) {
	if r.Status != "ok" && r.Status != "incomplete" && r.Status != "missing" {
		s.totals.FailedReads++
	}
	if r.Status == "missing" || len(r.Missing) > 0 {
		s.totals.MissingReads++
	}
	s.totals.MissingFields += uint64(len(r.Missing))
}

func (s *apartClusterSampler) write(r apartClusterRecord) {
	if s.file == nil || s.writeErr != nil {
		return
	}
	data, err := json.Marshal(r)
	if err == nil {
		_, err = s.file.Write(append(data, '\n'))
	}
	if err == nil {
		err = s.file.Sync()
	}
	s.writeErr = err
}

func (s *apartClusterSampler) ArchiveAndClose(t testing.TB, path string, stack *Stack) {
	t.Helper()
	s.Stop()
	r := s.record("stack_logs")
	began := time.Now()
	logs, err := tenfoldArchiveStackLogs(path, stack)
	clean := func(text string) string {
		if stack != nil {
			text = stack.clean(text)
		}
		return apartDiagnosticError(text)
	}
	for i := range logs {
		logs[i].Error = clean(logs[i].Error)
	}
	r.Logs = logs
	if err != nil {
		r.ArchiveError = clean(err.Error())
		t.Logf("apart stack log diagnostics: %s", r.ArchiveError)
	}
	r.ElapsedNS = time.Since(began).Nanoseconds()
	s.write(r)
	if s.file != nil {
		s.writeErr = errors.Join(s.writeErr, s.file.Close())
	}
	if s.writeErr != nil {
		t.Logf("apart cluster diagnostic file: %s", clean(s.writeErr.Error()))
	}
}

// cpu.stat is the shared container cgroup, not a per-server attribution. cpu.max is read once
// and keeps quota_usec either as an integer or "max"; period_usec is always numeric when present.
func apartReadCPU(path string, quota bool) (r apartDiagnosticReading) {
	began := time.Now()
	defer func() { r.ElapsedNS = time.Since(began).Nanoseconds() }()
	fields := apartCPUFields
	if quota {
		fields = []string{"quota_usec", "period_usec"}
	}
	r.Values = map[string]any{}
	file, err := os.Open(path)
	if err == nil {
		defer file.Close()
		var data []byte
		data, err = io.ReadAll(io.LimitReader(file, (64<<10)+1))
		if err == nil && len(data) > 64<<10 {
			err = fmt.Errorf("cgroup source exceeds 64 KiB")
		}
		if err == nil {
			if quota {
				parts := strings.Fields(string(data))
				if len(parts) != 2 {
					r.Invalid = append(r.Invalid, fields...)
				} else {
					for i, field := range fields {
						if i == 0 && parts[i] == "max" {
							r.Values[field] = "max"
						} else if value, parseErr := strconv.ParseUint(parts[i], 10, 64); parseErr == nil {
							r.Values[field] = value
						} else {
							r.Invalid = append(r.Invalid, field)
						}
					}
				}
			} else {
				seen := map[string]bool{}
				for line := range strings.Lines(string(data)) {
					parts := strings.Fields(line)
					if len(parts) == 0 {
						continue
					}
					for _, field := range fields {
						if parts[0] != field {
							continue
						}
						duplicate := seen[field]
						seen[field] = true
						if len(parts) == 2 && !duplicate {
							if value, parseErr := strconv.ParseUint(parts[1], 10, 64); parseErr == nil {
								r.Values[field] = value
								continue
							}
						}
						delete(r.Values, field)
						r.Invalid = append(r.Invalid, field)
					}
				}
			}
		}
	}
	apartFinishReading(&r, fields)
	if err != nil {
		r.Status = "unavailable"
		if errors.Is(err, os.ErrNotExist) {
			r.Status = "missing"
		}
		r.Error = apartDiagnosticError(err.Error())
	}
	return r
}

func apartReadClusterHTTP(ctx context.Context, address, path string, fields []string) (r apartDiagnosticReading) {
	began := time.Now()
	defer func() { r.ElapsedNS = time.Since(began).Nanoseconds() }()
	r.Values = map[string]any{}
	asking, cancel := context.WithTimeout(ctx, apartSampleBound)
	defer cancel()
	request, err := http.NewRequestWithContext(asking, http.MethodGet, "http://"+address+path, nil)
	if err == nil {
		var response *http.Response
		response, err = localHTTP.Do(request)
		if err == nil {
			defer response.Body.Close()
			if response.StatusCode != http.StatusOK {
				err = fmt.Errorf("%s answered HTTP %d", path, response.StatusCode)
			} else {
				var data []byte
				data, err = io.ReadAll(io.LimitReader(response.Body, apartDiagnosticBodyLimit+1))
				if err == nil && len(data) > apartDiagnosticBodyLimit {
					err = fmt.Errorf("%s exceeds 1 MiB", path)
				}
				if err == nil {
					var body map[string]any
					decoder := json.NewDecoder(bytes.NewReader(data))
					decoder.UseNumber()
					decodeErr := decoder.Decode(&body)
					var extra any
					if decodeErr != nil || body == nil || decoder.Decode(&extra) != io.EOF {
						// Do not copy parser errors: they may quote response contents.
						r.Status, r.Error = "malformed", "response is not one JSON object"
					} else {
						for _, field := range fields {
							var value any = body
							for _, part := range strings.Split(field, ".") {
								object, ok := value.(map[string]any)
								if !ok {
									if value != nil {
										r.Invalid = append(r.Invalid, field)
									}
									value = nil
									break
								}
								value = object[part]
							}
							if value == nil {
								continue
							}
							valid := false
							if field == "meta_cluster.leader" {
								if leader, ok := value.(string); ok && len(leader) <= 256 {
									valid = true
								}
							} else if number, ok := value.(json.Number); ok {
								if field == "cpu" {
									_, parseErr := strconv.ParseFloat(string(number), 64)
									valid = parseErr == nil
								} else {
									_, parseErr := strconv.ParseUint(string(number), 10, 64)
									valid = parseErr == nil
								}
							}
							if valid {
								r.Values[field] = value
							} else {
								r.Invalid = append(r.Invalid, field)
							}
						}
					}
				}
			}
		}
	}
	apartFinishReading(&r, fields)
	if err != nil {
		r.Status = "unavailable"
		if asking.Err() != nil {
			r.Status = "cancelled"
		}
		r.Error = apartDiagnosticError(err.Error())
	}
	return r
}

func apartFinishReading(r *apartDiagnosticReading, fields []string) {
	for _, field := range fields {
		if _, present := r.Values[field]; !present {
			r.Missing = append(r.Missing, field)
		}
	}
	if r.Status != "" {
		return
	}
	switch {
	case len(r.Invalid) > 0:
		r.Status, r.Error = "malformed", "invalid fields: "+strings.Join(r.Invalid, ", ")
	case len(r.Missing) > 0:
		r.Status, r.Error = "incomplete", "missing fields: "+strings.Join(r.Missing, ", ")
	default:
		r.Status = "ok"
	}
	r.Error = apartDiagnosticError(r.Error)
}

func apartDiagnosticError(text string) string {
	const limit = 256
	if len(text) <= limit {
		return text
	}
	text = text[:limit-3]
	for !utf8.ValidString(text) {
		text = text[:len(text)-1]
	}
	return text + "..."
}

func TestApartClusterSamplesPreserveMissingData(t *testing.T) {
	t.Parallel()
	t.Run("cgroup", func(t *testing.T) {
		t.Parallel()
		dir := t.TempDir()
		partial := filepath.Join(dir, "cpu.stat")
		if err := os.WriteFile(partial, []byte("usage_usec 0\nuser_usec 7\nnr_periods 0\nnr_throttled invalid\nnot_whitelisted 99\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct {
			path, status string
			want         map[string]any
		}{
			{dir, "unavailable", map[string]any{}}, // A directory is unreadable even as root.
			{filepath.Join(dir, "absent"), "missing", map[string]any{}},
			{partial, "malformed", map[string]any{"usage_usec": uint64(0), "user_usec": uint64(7), "nr_periods": uint64(0)}},
		} {
			r := apartReadCPU(tc.path, false)
			if r.Status != tc.status || r.Error == "" || !reflect.DeepEqual(r.Values, tc.want) || len(r.Missing) == 0 {
				t.Fatalf("cpu reading = %+v; want %s and values %v", r, tc.status, tc.want)
			}
		}
		if err := os.WriteFile(partial, []byte("usage_usec 0\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		r := apartReadCPU(partial, false)
		if r.Status != "incomplete" || len(r.Missing) != len(apartCPUFields)-1 || r.Error == "" {
			t.Fatalf("successful partial read lost its absent counters: %+v", r)
		}
		quota := filepath.Join(dir, "cpu.max")
		if err := os.WriteFile(quota, []byte("max 100000\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := apartReadCPU(quota, true); got.Status != "ok" || got.Values["quota_usec"] != "max" || got.Values["period_usec"] != uint64(100000) {
			t.Fatalf("cpu.max = %+v", got)
		}
	})
	t.Run("http", func(t *testing.T) {
		t.Parallel()
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/varz":
				_, _ = io.WriteString(w, `{"cpu":0,"connections":0,"configuration":"private-response-marker"}`)
			case "/jsz":
				_, _ = io.WriteString(w, `{"meta_cluster":{"leader":"nats-test"},"api":{"total":0},"account_details":["private-response-marker"]}`)
			case "/malformed":
				_, _ = io.WriteString(w, `{"cpu":"private-response-marker"}`)
			case "/bad-json":
				_, _ = io.WriteString(w, "private-response-marker")
			case "/oversize":
				_, _ = io.WriteString(w, strings.Repeat("x", apartDiagnosticBodyLimit+1))
			default:
				w.WriteHeader(http.StatusServiceUnavailable)
				_, _ = io.WriteString(w, "private-response-marker")
			}
		}))
		t.Cleanup(server.Close)
		address := strings.TrimPrefix(server.URL, "http://")
		for _, tc := range []struct {
			path, status string
			fields       []string
			want         map[string]any
		}{
			{"/varz", "incomplete", apartVarzFields, map[string]any{"cpu": json.Number("0"), "connections": json.Number("0")}},
			{"/jsz", "incomplete", apartJSzFields, map[string]any{"meta_cluster.leader": "nats-test", "api.total": json.Number("0")}},
			{"/failure", "unavailable", apartVarzFields, map[string]any{}},
			{"/malformed", "malformed", apartVarzFields, map[string]any{}},
			{"/bad-json", "malformed", apartVarzFields, map[string]any{}},
			{"/oversize", "unavailable", apartVarzFields, map[string]any{}},
		} {
			r := apartReadClusterHTTP(testwait.Context(t), address, tc.path, tc.fields)
			if r.Status != tc.status || r.Error == "" || !reflect.DeepEqual(r.Values, tc.want) || len(r.Missing) == 0 {
				t.Fatalf("%s = %+v; want %s with values %v", tc.path, r, tc.status, tc.want)
			}
			encoded, err := json.Marshal(r)
			if err != nil || bytes.Contains(encoded, []byte("private-response-marker")) {
				t.Fatalf("%s copied non-whitelisted response data: %s (%v)", tc.path, encoded, err)
			}
		}
	})
}

func TestApartClusterSamplerJoinsCancellation(t *testing.T) {
	t.Parallel()
	entered, ended := make(chan struct{}, 2), make(chan struct{}, 2)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		entered <- struct{}{}
		// Hold a real HTTP body read, not a custom transport or forwarding stand-in.
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
		ended <- struct{}{}
	}))
	t.Cleanup(server.Close)
	dir := t.TempDir()
	path := filepath.Join(dir, "samples.jsonl")
	s := apartOpenClusterSampler(t, path)
	if s.writeErr != nil {
		t.Fatal(s.writeErr)
	}
	t.Cleanup(func() { _ = s.file.Close() })
	// Neither source exists: this also exercises cumulative missing counts in the output.
	s.cpuStatPath, s.cpuMaxPath = filepath.Join(dir, "cpu.stat"), filepath.Join(dir, "cpu.max")
	ctx, cancel := context.WithCancel(testwait.Context(t))
	t.Cleanup(cancel)
	stack := &Stack{servers: []*Program{{Name: "nats-test", MetricsAddress: strings.TrimPrefix(server.URL, "http://")}}}
	s.Start(ctx, stack)
	t.Cleanup(s.Stop)
	testwait.Receive(t, "varz or jsz body read to block", entered)
	testwait.Receive(t, "the other body read to block", entered)
	cancel()
	testwait.Receive(t, "collector to join cancellation", s.done)
	s.Stop()
	s.Stop() // Cleanup and an explicit stop must be safe together.
	testwait.Receive(t, "one handler to see cancellation", ended)
	testwait.Receive(t, "the other handler to see cancellation", ended)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	var records []apartClusterRecord
	for {
		var record apartClusterRecord
		err := decoder.Decode(&record)
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, record)
	}
	if len(records) != 3 || records[0].Kind != "awaiting_stack_readiness" || records[1].Kind != "initial" || records[2].Kind != "terminal" {
		t.Fatalf("collector records = %+v; want readiness state, initial sample and terminal summary", records)
	}
	for _, record := range records[1:] {
		if _, err := time.Parse(time.RFC3339Nano, record.At); err != nil || !strings.HasSuffix(record.At, "Z") || record.DriverPID != os.Getpid() || record.Phase == "" || len(record.Servers) != 1 || record.Servers[0].Name != "nats-test" {
			t.Fatalf("record labels = %+v (%v)", record, err)
		}
		for _, reading := range []apartDiagnosticReading{*record.CPUStat, record.Servers[0].Varz, record.Servers[0].JSz} {
			if len(reading.Values) != 0 || reading.Error == "" {
				t.Fatalf("failed source fabricated counters: %+v", reading)
			}
		}
	}
	if records[1].CPUMax == nil || records[2].CPUMax != nil || records[2].Totals.Samples != 2 || records[2].Totals.FailedReads != 4 || records[2].Totals.MissingReads != 7 || records[2].Totals.MissingFields != 30 {
		t.Fatalf("terminal summary = %+v; want one cpu.max read and cumulative failures/missing fields", records[2])
	}
}
