//go:build unix

package processor_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/fixtureenv"
	"github.com/sjawhar/envoy/internal/testwait"
)

const memoryProofRole = "ENVOY_MEMORY_PROOF_ROLE"

// The router, probe and refusal remain in ordinary builds. Losing the tagged
// proof must never turn a marked helper into a recursive test runner.
var memoryProofHelper = func(role string) error {
	return fmt.Errorf("role %q requires -tags=intake_memory_proof", role)
}

// runMemoryProofHelper runs the helper role names. Beside the tagged proof's roles, three run no
// tests and need no tag: "probe" refuses at once, "echo" answers each JSON command with itself until
// its stdin ends, and "mute" reads its commands, answers none and outlives its stdin, as a helper
// whose command loop hangs does.
func runMemoryProofHelper(role string) error {
	switch role {
	case "probe":
		return errors.New("probe role, no tests run")
	case "echo":
		return memoryProofEcho(os.Stdin, os.Stdout)
	case "mute":
		_, _ = io.Copy(io.Discard, os.Stdin)
		time.Sleep(time.Hour)
		return errors.New("mute role outlived its hour")
	}
	return memoryProofHelper(role)
}

func memoryProofEcho(in io.Reader, out io.Writer) error {
	decoder, encoder := json.NewDecoder(in), json.NewEncoder(out)
	for {
		var command json.RawMessage
		if err := decoder.Decode(&command); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if err := encoder.Encode(command); err != nil {
			return err
		}
	}
}

func memoryProofCopyRefusal() error {
	if role := os.Getenv(memoryProofRole); role != "" {
		return fmt.Errorf("%s=%s: a helper is running tests without its TestMain; refusing a recursive copy", memoryProofRole, role)
	}
	return nil
}

func memoryProofCopy(t *testing.T) string {
	t.Helper()
	if err := memoryProofCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	return os.Args[0]
}

// memoryProofProcess is the driver's end of a helper process: one JSON command written to its
// stdin and one JSON reply read from its stdout per exchange, each exchange due by an end, and a
// stop that ends the process once with every wait bounded.
type memoryProofProcess struct {
	cmd  *exec.Cmd
	w    io.WriteCloser
	in   *json.Encoder
	out  *json.Decoder
	life context.Context
	// grace is how long stop waits for the process to exit once its stdin closed, and again once
	// it was killed.
	grace    time.Duration
	stopOnce sync.Once
	// broken is why the protocol carries no further exchange: a reply that did not come by its
	// end, or a pipe that failed.
	broken error
}

// newMemoryProofProcess takes cmd's stdin and stdout for the protocol and sends its stderr to
// stderr; cmd runs under life and has not started. cmd's wait gives a process that still holds the
// output pipes once cmd exited, or once life ended, half of grace before it closes them itself, so a
// stop's bounded wait sees the wait return.
func newMemoryProofProcess(life context.Context, cmd *exec.Cmd, stderr io.Writer, grace time.Duration) (*memoryProofProcess, error) {
	w, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		return nil, errors.Join(err, w.Close())
	}
	cmd.Stderr = stderr
	cmd.WaitDelay = grace / 2
	return &memoryProofProcess{cmd: cmd, w: w, in: json.NewEncoder(w), out: json.NewDecoder(out), life: life, grace: grace}, nil
}

// request is exchange with the failure's diagnosis: op, what failed, and then stderr's text, which
// only a failure reads.
func (p *memoryProofProcess) request(op string, command, reply any, end time.Time, stderr fmt.Stringer) error {
	if err := p.exchange(command, reply, end); err != nil {
		return fmt.Errorf("%s: %w; %s", op, err, stderr.String())
	}
	return nil
}

// exchange writes command and decodes the process's reply into reply by end, or with no end when
// end is zero. A reply that does not come by end, or a pipe that fails, leaves the protocol out of
// step, since a late reply would answer the next command: the process is then stopped at once, and
// every later exchange refuses without touching the pipes. After an error reply holds nothing the
// caller may read.
func (p *memoryProofProcess) exchange(command, reply any, end time.Time) error {
	if p.broken != nil {
		return fmt.Errorf("refused, since an earlier command left the protocol out of step: %w", p.broken)
	}
	began := time.Now()
	replied := make(chan error, 1)
	go func() {
		err := p.in.Encode(command)
		if err == nil {
			err = p.out.Decode(reply)
		}
		replied <- err
	}()
	var err error
	if end.IsZero() {
		err = <-replied
	} else if answered, ok := testwait.Within(replied, time.Until(end)); ok {
		err = answered
	} else {
		err = fmt.Errorf("no reply %s after the command, by %s", time.Since(began).Round(time.Millisecond), end.Format(time.TimeOnly))
	}
	if err == nil {
		return nil
	}
	p.broken = err
	return errors.Join(err, p.stop(true))
}

// stop ends the process once and returns how it ended, nil for an exit 0 once its stdin closed.
// Unless kill, it closes the process's stdin, which ends a helper's command loop, and waits grace
// for the exit. A process still running then, or one stop kills at once, is killed, and the wait
// after the kill is bounded by grace too, so neither a process that outlives its kill nor a pipe
// another process holds keeps stop waiting. A process life ended is reported as such. Its first
// caller reports what it returns; a later call returns nil.
func (p *memoryProofProcess) stop(kill bool) (ended error) {
	p.stopOnce.Do(func() {
		exited := make(chan error, 1)
		go func() { exited <- p.cmd.Wait() }()
		if !kill {
			_ = p.w.Close()
			if err, ok := testwait.Within(exited, p.grace); ok {
				ended = p.how(err)
				return
			}
			ended = fmt.Errorf("still running %s after its stdin closed", p.grace)
		}
		killErr := p.cmd.Process.Kill()
		if err, ok := testwait.Within(exited, p.grace); ok {
			ended = errors.Join(ended, fmt.Errorf("killed; its wait returned %v", p.how(err)))
		} else {
			ended = errors.Join(ended, fmt.Errorf("killed (%v), and still not exited %s later", killErr, p.grace))
		}
	})
	return ended
}

// how is err, the error the process's wait returned, named as the end of life where life ended.
func (p *memoryProofProcess) how(err error) error {
	if err != nil && p.life.Err() != nil {
		return fmt.Errorf("ended by the test's give-up deadline: %w", err)
	}
	return err
}

// memoryProofCPUStatFields are the counters of a cgroup v2 cpu.stat file a scan cost reads: the
// CPU time the cgroup used, by user and system, and how often and how long its CPU quota throttled
// it.
var memoryProofCPUStatFields = []string{"usage_usec", "user_usec", "system_usec", "nr_throttled", "throttled_usec"}

// memoryProofReadCPUStat reads the counters memoryProofCPUStatFields names from the cgroup v2
// cpu.stat file at path. A file that does not exist, as where no cgroup v2 hierarchy is mounted
// there (gVisor, cgroup v1), is no error and no counters.
func memoryProofReadCPUStat(path string) (map[string]uint64, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return memoryProofParseCPUStat(string(data))
}

// memoryProofParseCPUStat reads the counters memoryProofCPUStatFields names from the text of a
// cpu.stat file, a "name value" pair a line. A counter the text does not carry is absent from the
// map, never zero: a cgroup whose cpu controller is off carries no throttling counter. A counter
// whose value is no unsigned integer is an error.
func memoryProofParseCPUStat(text string) (map[string]uint64, error) {
	counters := map[string]uint64{}
	for line := range strings.Lines(text) {
		name, value, _ := strings.Cut(strings.TrimSpace(line), " ")
		if !slices.Contains(memoryProofCPUStatFields, name) {
			continue
		}
		n, err := strconv.ParseUint(strings.TrimSpace(value), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("cpu.stat %s: %w", name, err)
		}
		counters[name] = n
	}
	return counters, nil
}

// memoryProofCPUStatDelta is how far each counter both readings carry moved from before to after.
// A counter that went back, as one of another cgroup would, is left out, and so is every counter
// when either reading has none.
func memoryProofCPUStatDelta(before, after map[string]uint64) map[string]uint64 {
	if before == nil || after == nil {
		return nil
	}
	delta := map[string]uint64{}
	for name, then := range before {
		if now, ok := after[name]; ok && now >= then {
			delta[name] = now - then
		}
	}
	return delta
}

// A delta needs both readings. Keep their failures separate, including a
// missing cpu.stat that supplied no error, rather than presenting an empty or
// partial delta as a complete observation.
func memoryProofCPUStatDeltaReading(before, after map[string]uint64, beforeError, afterError string) (map[string]uint64, string) {
	if beforeError == "" && len(before) == 0 {
		beforeError = "no counters available"
	}
	if afterError == "" && len(after) == 0 {
		afterError = "no counters available"
	}
	if beforeError == "" && afterError == "" {
		return memoryProofCPUStatDelta(before, after), ""
	}
	var problems [2]string
	n := 0
	if beforeError != "" {
		problems[n] = "baseline cpu.stat: " + beforeError
		n++
	}
	if afterError != "" {
		problems[n] = "current cpu.stat: " + afterError
		n++
	}
	return nil, strings.Join(problems[:n], "; ")
}

// memoryProofScanCost attributes the held store's leader reads as the proof bridge's read hook sees
// them (held.ProofBridge.ReadHooks): how many it asked, the time from each request to its response,
// the wire and the server, and from each response to its decoded record, the record's decode and
// validation. It keeps a read's moments only while the read is open, under the number the hook gave
// that read and never its key, so two reads of one key open at once are timed apart, and drops them
// at the read's done, or at its response when that is a delete or purge marker, which no decode or
// done follows. At most limit reads are open at once, so reads the store never finishes (a record
// it fails to decode) keep the map bounded: a read requested while limit reads are open is counted
// as untimed, and its later points, which match no open read, change nothing.
type memoryProofScanCost struct {
	limit                                 int
	mu                                    sync.Mutex
	open                                  map[uint64]memoryProofOpenRead
	activity                              memoryProofScanActivity
	requests, responses, decoded, untimed atomic.Int64
	waitNanos, decodeNanos                atomic.Int64
}

// memoryProofScanActivity integrates the current occupancy between successive
// events. It retains no event history; read numbers remain in the bounded cost
// meter. Listing and read time can overlap, so only listing with no read open
// is subtracted beside AnyReadNanos when computing the unattributed remainder.
type memoryProofScanActivity struct {
	last                time.Time
	reads, pages, limit int64
	memoryProofScanActivityReading
}

type memoryProofScanActivityReading struct {
	ElapsedNanos, OpenReadNanos, AnyReadNanos int64
	// This counts all timed leader reads, not just refresh workers. Equality
	// with the configured count is not evidence of refresh-pool saturation.
	LeaderReadsAtConfiguredCountNanos                   int64
	ListingNanos, ListingNoReadNanos, UnattributedNanos int64
}

func (s *memoryProofScanActivity) advance(at time.Time) {
	if s.last.IsZero() {
		s.last = at
		return
	}
	if at.Before(s.last) {
		at = s.last
	}
	nanos := int64(at.Sub(s.last))
	s.last = at
	s.ElapsedNanos += nanos
	s.OpenReadNanos += nanos * s.reads
	if s.reads > 0 {
		s.AnyReadNanos += nanos
		if s.reads == s.limit {
			s.LeaderReadsAtConfiguredCountNanos += nanos
		}
	}
	s.ListingNanos += nanos * s.pages
	if s.reads == 0 {
		if s.pages > 0 {
			s.ListingNoReadNanos += nanos
		} else {
			s.UnattributedNanos += nanos
		}
	}
}

func (s *memoryProofScanActivity) change(at time.Time, reads, pages int64) {
	s.advance(at)
	s.reads += reads
	s.pages += pages
}

func (r memoryProofScanActivityReading) since(before memoryProofScanActivityReading) memoryProofScanActivityReading {
	return memoryProofScanActivityReading{
		ElapsedNanos:                      r.ElapsedNanos - before.ElapsedNanos,
		OpenReadNanos:                     r.OpenReadNanos - before.OpenReadNanos,
		AnyReadNanos:                      r.AnyReadNanos - before.AnyReadNanos,
		LeaderReadsAtConfiguredCountNanos: r.LeaderReadsAtConfiguredCountNanos - before.LeaderReadsAtConfiguredCountNanos,
		ListingNanos:                      r.ListingNanos - before.ListingNanos,
		ListingNoReadNanos:                r.ListingNoReadNanos - before.ListingNoReadNanos,
		UnattributedNanos:                 r.UnattributedNanos - before.UnattributedNanos,
	}
}

// memoryProofConcurrentOccupancy requires both lanes to be full in the same
// observation and continuously across the overlap interval. Separate lane
// peaks cannot satisfy it, and any intervening partial occupancy restarts it.
type memoryProofConcurrentOccupancy struct {
	armed, firstReads, full, fullSince time.Time
}

func (s *memoryProofConcurrentOccupancy) observe(at time.Time, active [2]int64, limit int64) bool {
	if s.firstReads.IsZero() && active[0] > 0 && active[1] > 0 {
		s.firstReads = at
	}
	if active != [2]int64{limit, limit} {
		s.fullSince = time.Time{}
		return false
	}
	if s.full.IsZero() {
		s.full = at
	}
	if s.fullSince.IsZero() {
		s.fullSince = at
	}
	return at.Sub(s.fullSince) >= 50*time.Millisecond
}

// Numeric durations distinguish an observation at arming from no observation
// without allocating formatted strings during a retained-heap measurement.
type memoryProofElapsed struct {
	Elapsed  time.Duration
	Observed bool
}

func (d memoryProofElapsed) String() string {
	if !d.Observed {
		return "not observed"
	}
	return d.Elapsed.String()
}

func (s memoryProofConcurrentOccupancy) times() (first, full memoryProofElapsed) {
	if !s.firstReads.IsZero() {
		first = memoryProofElapsed{Elapsed: s.firstReads.Sub(s.armed), Observed: true}
	}
	if !s.full.IsZero() {
		full = memoryProofElapsed{Elapsed: s.full.Sub(s.armed), Observed: true}
	}
	return first, full
}

func memoryProofRefreshOccupancyError(peaks [2]int64, concurrentFull bool, limit int64) error {
	for lane, peak := range peaks {
		if peak > limit {
			return fmt.Errorf("refresh lane %d recorded peak %d exceeds limit %d", lane, peak, limit)
		}
	}
	if !concurrentFull {
		return errors.New("no concurrent full refresh occupancy across 50ms")
	}
	return nil
}

type memoryProofOpenRead struct{ requested, responded time.Time }

// memoryProofScanCostReading is a memoryProofScanCost's counts: Requests every leader read,
// Responses and WaitNanos the timed reads answered and their request-to-response time, Decoded and
// DecodeNanos the timed records decoded and their response-to-decoded time, Untimed the reads left
// untimed, and Open the reads open at the reading.
type memoryProofScanCostReading struct {
	Requests, Responses, Decoded, Untimed, Open int64
	WaitNanos, DecodeNanos                      int64
}

func newMemoryProofScanCost(limit int) *memoryProofScanCost {
	return &memoryProofScanCost{limit: limit, open: make(map[uint64]memoryProofOpenRead, limit)}
}

// observe takes one point of the leader read the hook numbered read, as the hook passes it, at the
// moment at.
func (s *memoryProofScanCost) observe(read uint64, point string, encoded uint64, at time.Time) {
	switch point {
	case "request":
		s.requests.Add(1)
		s.mu.Lock()
		timed := len(s.open) < s.limit
		if timed {
			s.open[read] = memoryProofOpenRead{requested: at}
			s.activity.change(at, 1, 0)
		}
		s.mu.Unlock()
		if !timed {
			s.untimed.Add(1)
		}
	case "response":
		s.mu.Lock()
		moments, ok := s.open[read]
		if ok && encoded == 0 {
			delete(s.open, read)
			s.activity.change(at, -1, 0)
		} else if ok {
			moments.responded = at
			s.open[read] = moments
		}
		s.mu.Unlock()
		if ok {
			s.responses.Add(1)
			s.waitNanos.Add(int64(at.Sub(moments.requested)))
		}
	case "decoded":
		s.mu.Lock()
		moments, ok := s.open[read]
		s.mu.Unlock()
		if ok && !moments.responded.IsZero() {
			s.decoded.Add(1)
			s.decodeNanos.Add(int64(at.Sub(moments.responded)))
		}
	case "done":
		s.mu.Lock()
		if _, ok := s.open[read]; ok {
			s.activity.change(at, -1, 0)
			delete(s.open, read)
		}
		s.mu.Unlock()
	}
}

func (s *memoryProofScanCost) snapshot() memoryProofScanCostReading {
	s.mu.Lock()
	open := len(s.open)
	s.mu.Unlock()
	r := memoryProofScanCostReading{Requests: s.requests.Load(), Responses: s.responses.Load(), Decoded: s.decoded.Load(), Untimed: s.untimed.Load(), Open: int64(open)}
	r.WaitNanos, r.DecodeNanos = s.waitNanos.Load(), s.decodeNanos.Load()
	return r
}

func (s *memoryProofScanCost) activityAt(at time.Time) memoryProofScanActivityReading {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activity.advance(at)
	return s.activity.memoryProofScanActivityReading
}

func (s *memoryProofScanCost) listing(at time.Time, delta int64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.activity.change(at, 0, delta)
}

// since is r less before, the reads between the two readings; Open stays r's.
func (r memoryProofScanCostReading) since(before memoryProofScanCostReading) memoryProofScanCostReading {
	since := memoryProofScanCostReading{Requests: r.Requests - before.Requests, Responses: r.Responses - before.Responses, Decoded: r.Decoded - before.Decoded, Untimed: r.Untimed - before.Untimed, Open: r.Open}
	since.WaitNanos, since.DecodeNanos = r.WaitNanos-before.WaitNanos, r.DecodeNanos-before.DecodeNanos
	return since
}

func (r memoryProofScanCostReading) attributionIncomplete() string {
	if r.Untimed == 0 {
		return ""
	}
	return fmt.Sprintf("%d untimed leader reads since boot; read timing, occupancy and unattributed residual are incomplete", r.Untimed)
}

func TestAProcessStartedAsAMemoryProofHelperStartsNoCopy(t *testing.T) {
	// Not parallel: this tests the process marker inherited by every copy.
	fixtureenv.Unset(t, memoryProofRole)
	if err := memoryProofCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	for _, role := range []string{"measure", "omitted-snapshot", "occupancy", "probe"} {
		t.Setenv(memoryProofRole, role)
		if err := memoryProofCopyRefusal(); err == nil || !strings.Contains(err.Error(), memoryProofRole+"="+role) {
			t.Fatalf("role %s: %v; want a refusal naming the marker", role, err)
		}
	}
}

func TestACopyStartedAsAMemoryProofHelperRunsAsTheHelper(t *testing.T) {
	t.Parallel()
	cmd := exec.CommandContext(t.Context(), memoryProofCopy(t), "-h")
	cmd.Env = append(os.Environ(), memoryProofRole+"=probe")
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	const want = "memory proof helper: probe role, no tests run\n"
	if !errors.As(err, &exit) || exit.ExitCode() != 1 || string(out) != want {
		t.Fatalf("helper with -h: %v, %q; want exit 1 and %q (not testing flag usage)", err, out, want)
	}
}

// memoryProofStartHelper starts this test binary as a helper of role under life, whose stop waits
// grace.
func memoryProofStartHelper(t *testing.T, life context.Context, role string, grace time.Duration) *memoryProofProcess {
	t.Helper()
	cmd := exec.CommandContext(life, memoryProofCopy(t))
	cmd.Env = append(os.Environ(), memoryProofRole+"="+role)
	p, err := newMemoryProofProcess(life, cmd, io.Discard, grace)
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = p.stop(true) })
	return p
}

// memoryProofStderrReads is a helper's stderr text that counts how often it is read.
type memoryProofStderrReads struct{ reads atomic.Int64 }

func (s *memoryProofStderrReads) String() string {
	s.reads.Add(1)
	return "the helper's stderr"
}

func TestAMemoryProofRequestReadsTheHelperStderrOnlyOnFailure(t *testing.T) {
	t.Parallel()
	stderr := &memoryProofStderrReads{}
	echo := memoryProofStartHelper(t, t.Context(), "echo", time.Minute)
	var reply map[string]string
	if err := echo.request("echo", map[string]string{"Op": "echo"}, &reply, time.Now().Add(time.Minute), stderr); err != nil || reply["Op"] != "echo" {
		t.Fatalf("echo: %v, reply %v; want the command back", err, reply)
	}
	if n := stderr.reads.Load(); n != 0 {
		t.Fatalf("an answered request read the helper's stderr %d times; want none", n)
	}
	if err := echo.stop(false); err != nil {
		t.Fatalf("echo helper once its stdin closed: %v; want an exit 0", err)
	}
	// A helper that never answers is killed once the reply's end has passed, however long it would
	// have kept the command: the mute helper outlives its stdin by an hour.
	mute := memoryProofStartHelper(t, t.Context(), "mute", time.Minute)
	var unanswered map[string]string
	err := mute.request("status", map[string]string{"Op": "status"}, &unanswered, time.Now().Add(100*time.Millisecond), stderr)
	if err == nil || !strings.Contains(err.Error(), "status: no reply") || !strings.Contains(err.Error(), "killed") || !strings.HasSuffix(err.Error(), "; the helper's stderr") {
		t.Fatalf("unanswered request: %v; want no reply, the kill and the helper's stderr", err)
	}
	if n := stderr.reads.Load(); n != 1 {
		t.Fatalf("the failed request read the helper's stderr %d times; want once", n)
	}
	// The protocol is out of step: a later request refuses at once, without writing a command the
	// late reply would answer.
	if err := mute.exchange(map[string]string{"Op": "stop"}, &unanswered, time.Time{}); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("request after a lost reply: %v; want a refusal", err)
	}
	if err := mute.stop(false); err != nil {
		t.Fatalf("stop after the request's kill: %v; want nil, since the request reported the kill", err)
	}
}

func TestAMemoryProofHelperStopReportsHowEachHelperEnded(t *testing.T) {
	t.Parallel()
	// A helper that outlives its stdin is killed once its grace has passed, and the second wait,
	// after the kill, is bounded too.
	mute := memoryProofStartHelper(t, t.Context(), "mute", 200*time.Millisecond)
	if err := mute.stop(false); err == nil || !strings.Contains(err.Error(), "still running 200ms after its stdin closed") || !strings.Contains(err.Error(), "killed") {
		t.Fatalf("helper that outlives its stdin: %v; want it named still running and killed", err)
	}
	if err := mute.stop(false); err != nil {
		t.Fatalf("second stop: %v; want nil, since the first reported the end", err)
	}
	// A helper that exits nonzero is reported with its exit.
	probe := memoryProofStartHelper(t, t.Context(), "probe", time.Minute)
	var exit *exec.ExitError
	if err := probe.stop(false); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("helper that exits 1: %v; want its exit", err)
	}
	// A helper its life ended is reported as ended by the test's give-up deadline.
	life, cancel := context.WithCancel(t.Context())
	ended := memoryProofStartHelper(t, life, "mute", time.Minute)
	cancel()
	if err := ended.stop(false); err == nil || !strings.Contains(err.Error(), "ended by the test's give-up deadline") {
		t.Fatalf("helper its life ended: %v; want the give-up deadline named", err)
	}
}

func TestAMemoryProofCPUStatReadsOnlyTheCountersItCarries(t *testing.T) {
	t.Parallel()
	got, err := memoryProofParseCPUStat("usage_usec 1000\nuser_usec 600\nsystem_usec 400\nnr_periods 9\nnr_throttled 3\nthrottled_usec 250\nnr_bursts 0\nburst_usec 0\n")
	want := map[string]uint64{"usage_usec": 1000, "user_usec": 600, "system_usec": 400, "nr_throttled": 3, "throttled_usec": 250}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("full cpu.stat: %v, %v; want %v", got, err, want)
	}
	// A cgroup whose cpu controller is off carries the usage counters alone: its throttling
	// counters are absent, never zero.
	got, err = memoryProofParseCPUStat("usage_usec 10\nuser_usec 6\nsystem_usec 4")
	want = map[string]uint64{"usage_usec": 10, "user_usec": 6, "system_usec": 4}
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("cpu.stat without the cpu controller: %v, %v; want %v", got, err, want)
	}
	for _, text := range []string{"usage_usec -1\n", "nr_throttled\n", "throttled_usec 1.5\n"} {
		if got, err := memoryProofParseCPUStat(text); err == nil {
			t.Fatalf("cpu.stat %q: %v; want an error", text, got)
		}
	}
	// No cgroup v2 hierarchy mounted there, as under gVisor: no error and no counters.
	if got, err := memoryProofReadCPUStat(filepath.Join(t.TempDir(), "cpu.stat")); err != nil || got != nil {
		t.Fatalf("absent cpu.stat: %v, %v; want no counters and no error", got, err)
	}
	path := filepath.Join(t.TempDir(), "cpu.stat")
	if err := os.WriteFile(path, []byte("usage_usec 7\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := memoryProofReadCPUStat(path); err != nil || !reflect.DeepEqual(got, map[string]uint64{"usage_usec": 7}) {
		t.Fatalf("cpu.stat file: %v, %v; want usage_usec 7", got, err)
	}
	// A delta carries the counters both readings carry, and none that went back.
	delta := memoryProofCPUStatDelta(map[string]uint64{"usage_usec": 10, "user_usec": 6, "nr_throttled": 5}, map[string]uint64{"usage_usec": 25, "user_usec": 4, "throttled_usec": 7})
	if !reflect.DeepEqual(delta, map[string]uint64{"usage_usec": 15}) {
		t.Fatalf("delta: %v; want usage_usec 15 alone", delta)
	}
	if delta := memoryProofCPUStatDelta(nil, want); delta != nil {
		t.Fatalf("delta from no reading: %v; want none", delta)
	}
}

func TestAMemoryProofScanCostKeepsNoKeyPastItsRead(t *testing.T) {
	t.Parallel()
	cost := newMemoryProofScanCost(2)
	at := time.Unix(0, 0)
	step := func(d time.Duration) time.Time { at = at.Add(d); return at }
	// A live record: its request, response, decoded record and done.
	cost.observe(1, "request", 0, step(0))
	cost.observe(1, "response", 100, step(3*time.Millisecond))
	cost.observe(1, "decoded", 100, step(2*time.Millisecond))
	cost.observe(1, "done", 100, step(0))
	// A read that failed: its request, then done with no response.
	cost.observe(2, "request", 0, step(0))
	cost.observe(2, "done", 0, step(time.Millisecond))
	// A delete marker: its request and an empty response, which no decode or done follows.
	cost.observe(3, "request", 0, step(0))
	cost.observe(3, "response", 0, step(time.Millisecond))
	want := memoryProofScanCostReading{Requests: 3, Responses: 2, Decoded: 1, WaitNanos: int64(4 * time.Millisecond), DecodeNanos: int64(2 * time.Millisecond)}
	first := cost.snapshot()
	if first != want {
		t.Fatalf("finished reads: %+v; want %+v with none open", first, want)
	}
	// Records the store never finishes stay open, at most limit of them: reads 4 and 5. Reads
	// requested past that go untimed: read 6, and read 7, a second read of read 4's key.
	cost.observe(4, "request", 0, step(0))
	cost.observe(4, "response", 100, step(time.Millisecond))
	cost.observe(5, "request", 0, step(0))
	cost.observe(5, "response", 100, step(time.Millisecond))
	cost.observe(6, "request", 0, step(0))
	cost.observe(7, "request", 0, step(0))
	want = memoryProofScanCostReading{Requests: 7, Responses: 4, Decoded: 1, Untimed: 2, Open: 2, WaitNanos: int64(6 * time.Millisecond), DecodeNanos: int64(2 * time.Millisecond)}
	if got := cost.snapshot(); got != want {
		t.Fatalf("unfinished reads: %+v; want %+v", got, want)
	}
	since := cost.snapshot().since(first)
	if want := (memoryProofScanCostReading{Requests: 4, Responses: 2, Untimed: 2, Open: 2, WaitNanos: int64(2 * time.Millisecond)}); since != want {
		t.Fatalf("reads since the first reading: %+v; want %+v", since, want)
	}
	for _, read := range []uint64{4, 5} {
		cost.observe(read, "done", 100, step(0))
	}
	if open := cost.snapshot().Open; open != 0 {
		t.Fatalf("%d reads open after every done; want none", open)
	}
}

func TestAMemoryProofScanCostLetsNoReadChangeAnother(t *testing.T) {
	t.Parallel()
	cost := newMemoryProofScanCost(2)
	ms := func(n int) time.Time { return time.Unix(0, 0).Add(time.Duration(n) * time.Millisecond) }
	check := func(after string, want memoryProofScanCostReading) {
		t.Helper()
		if got := cost.snapshot(); got != want {
			t.Fatalf("after %s: %+v; want %+v", after, got, want)
		}
	}
	// Reads 1, 2 and 3 are all of one key, github.a, and open at once. Reads 1 and 2 fill the
	// limit, so read 3 goes untimed.
	cost.observe(1, "request", 0, ms(0))
	cost.observe(2, "request", 0, ms(1))
	cost.observe(3, "request", 0, ms(2))
	check("three requests", memoryProofScanCostReading{Requests: 3, Untimed: 1, Open: 2})
	// Read 2 is answered first, and waited 2ms from its own request, not 3ms from read 1's.
	cost.observe(2, "response", 100, ms(3))
	check("read 2's response", memoryProofScanCostReading{Requests: 3, Responses: 1, Untimed: 1, Open: 2, WaitNanos: int64(2 * time.Millisecond)})
	cost.observe(1, "response", 100, ms(5))
	check("read 1's response", memoryProofScanCostReading{Requests: 3, Responses: 2, Untimed: 1, Open: 2, WaitNanos: int64(7 * time.Millisecond)})
	// Read 1 is decoded 1ms after its own response, not 3ms after read 2's, and its done leaves
	// read 2 open.
	cost.observe(1, "decoded", 100, ms(6))
	cost.observe(1, "done", 100, ms(6))
	check("read 1's done", memoryProofScanCostReading{Requests: 3, Responses: 2, Decoded: 1, Untimed: 1, Open: 1, WaitNanos: int64(7 * time.Millisecond), DecodeNanos: int64(time.Millisecond)})
	// Read 4, another read of github.a, takes the place read 1 left. The untimed read 3 is then
	// answered, decoded and done before either open read, and changes neither of them nor any count.
	cost.observe(4, "request", 0, ms(7))
	cost.observe(3, "response", 100, ms(8))
	cost.observe(3, "decoded", 100, ms(9))
	cost.observe(3, "done", 100, ms(9))
	check("the untimed read's done", memoryProofScanCostReading{Requests: 4, Responses: 2, Decoded: 1, Untimed: 1, Open: 2, WaitNanos: int64(7 * time.Millisecond), DecodeNanos: int64(time.Millisecond)})
	// Read 2 is decoded 7ms after its own response, not 5ms after read 1's.
	cost.observe(2, "decoded", 100, ms(10))
	cost.observe(2, "done", 100, ms(10))
	check("read 2's done", memoryProofScanCostReading{Requests: 4, Responses: 2, Decoded: 2, Untimed: 1, Open: 1, WaitNanos: int64(7 * time.Millisecond), DecodeNanos: int64(8 * time.Millisecond)})
	// Read 4 waited 5ms from its own request and is decoded 1ms after its response.
	cost.observe(4, "response", 100, ms(12))
	cost.observe(4, "decoded", 100, ms(13))
	cost.observe(4, "done", 100, ms(13))
	check("read 4's done", memoryProofScanCostReading{Requests: 4, Responses: 3, Decoded: 3, Untimed: 1, WaitNanos: int64(12 * time.Millisecond), DecodeNanos: int64(9 * time.Millisecond)})
}

func TestAMemoryProofScanActivityAttributesOverlappingReadsAndListing(t *testing.T) {
	t.Parallel()
	ms := func(n int) time.Time { return time.Unix(0, 0).Add(time.Duration(n) * time.Millisecond) }
	activity := memoryProofScanActivity{last: ms(0), limit: 2}
	activity.change(ms(1), 0, 1) // A page begins without an open read.
	activity.change(ms(3), 1, 0) // A read begins during that page.
	activity.change(ms(4), 0, -1)
	activity.change(ms(5), 1, 0) // Two reads overlap for three milliseconds.
	activity.change(ms(8), -1, 0)
	activity.change(ms(10), -1, 0)
	activity.advance(ms(12)) // Neither reads nor listing explain this gap.
	want := memoryProofScanActivityReading{
		ElapsedNanos:                      int64(12 * time.Millisecond),
		OpenReadNanos:                     int64(10 * time.Millisecond),
		AnyReadNanos:                      int64(7 * time.Millisecond),
		LeaderReadsAtConfiguredCountNanos: int64(3 * time.Millisecond),
		ListingNanos:                      int64(3 * time.Millisecond),
		ListingNoReadNanos:                int64(2 * time.Millisecond),
		UnattributedNanos:                 int64(3 * time.Millisecond),
	}
	if got := activity.memoryProofScanActivityReading; got != want {
		t.Fatalf("scan attribution: %+v; want %+v", got, want)
	}
	if want.ElapsedNanos != want.AnyReadNanos+want.ListingNoReadNanos+want.UnattributedNanos {
		t.Fatal("read, listing-only and unattributed intervals do not partition elapsed time")
	}
	before := activity.memoryProofScanActivityReading
	activity.change(ms(12), 0, 1)
	activity.advance(ms(15))
	if got := activity.memoryProofScanActivityReading.since(before); got != (memoryProofScanActivityReading{
		ElapsedNanos: int64(3 * time.Millisecond), ListingNanos: int64(3 * time.Millisecond), ListingNoReadNanos: int64(3 * time.Millisecond),
	}) {
		t.Fatalf("attribution since mark: %+v", got)
	}
}

func TestAMemoryProofFullOccupancyRequiresConcurrentLanes(t *testing.T) {
	t.Parallel()
	ms := func(n int) time.Time { return time.Unix(0, 0).Add(time.Duration(n) * time.Millisecond) }
	for _, rows := range [][][2]int64{
		{{2, 0}, {2, 0}, {2, 0}},
		{{2, 1}, {1, 2}, {2, 1}},
	} {
		occupancy := memoryProofConcurrentOccupancy{armed: ms(0)}
		for i, active := range rows {
			if occupancy.observe(ms(100*(i+1)), active, 2) {
				t.Fatalf("separate lane occupancies passed: %v", rows)
			}
		}
		if _, full := occupancy.times(); full.Observed {
			t.Fatalf("separate lane occupancies reported time-to-full: %q", full)
		}
	}
	occupancy := memoryProofConcurrentOccupancy{armed: ms(0)}
	occupancy.observe(ms(10), [2]int64{1, 1}, 2)
	if occupancy.observe(ms(20), [2]int64{2, 2}, 2) {
		t.Fatal("one full observation passed without the overlap interval")
	}
	occupancy.observe(ms(40), [2]int64{2, 1}, 2)
	if occupancy.observe(ms(80), [2]int64{2, 2}, 2) || occupancy.observe(ms(129), [2]int64{2, 2}, 2) {
		t.Fatal("interrupted full occupancy passed before a new overlap interval")
	}
	if !occupancy.observe(ms(130), [2]int64{2, 2}, 2) {
		t.Fatal("concurrent full occupancy across the overlap interval did not pass")
	}
	if first, full := occupancy.times(); first != (memoryProofElapsed{Elapsed: 10 * time.Millisecond, Observed: true}) || full != (memoryProofElapsed{Elapsed: 20 * time.Millisecond, Observed: true}) {
		t.Fatalf("first reads=%q full occupancy=%q; want 10ms and 20ms from arming", first, full)
	}
}

func TestAMemoryProofScanCostIntegratesReadNumbersAndListing(t *testing.T) {
	t.Parallel()
	ms := func(n int) time.Time { return time.Unix(0, 0).Add(time.Duration(n) * time.Millisecond) }
	cost := newMemoryProofScanCost(2)
	cost.activity = memoryProofScanActivity{last: ms(0), limit: 2}
	cost.listing(ms(1), 1)
	cost.observe(1, "request", 0, ms(3))
	cost.listing(ms(4), -1)
	cost.observe(2, "request", 0, ms(5))
	cost.observe(1, "response", 100, ms(6))
	cost.observe(3, "request", 0, ms(6)) // The bounded meter leaves this read untimed.
	cost.observe(3, "response", 100, ms(7))
	cost.observe(3, "decoded", 100, ms(7))
	cost.observe(3, "done", 100, ms(7))
	cost.observe(1, "decoded", 100, ms(7))
	cost.observe(1, "done", 100, ms(8))
	cost.observe(2, "response", 0, ms(10)) // Markers close without a decode.
	cost.observe(2, "done", 0, ms(10))     // A duplicate close cannot change occupancy.
	want := memoryProofScanActivityReading{
		ElapsedNanos:                      int64(12 * time.Millisecond),
		OpenReadNanos:                     int64(10 * time.Millisecond),
		AnyReadNanos:                      int64(7 * time.Millisecond),
		LeaderReadsAtConfiguredCountNanos: int64(3 * time.Millisecond),
		ListingNanos:                      int64(3 * time.Millisecond),
		ListingNoReadNanos:                int64(2 * time.Millisecond),
		UnattributedNanos:                 int64(3 * time.Millisecond),
	}
	if got := cost.activityAt(ms(12)); got != want {
		t.Fatalf("read-number attribution: %+v; want %+v", got, want)
	}
	if reads := cost.snapshot(); reads.Open != 0 || reads.Untimed != 1 {
		t.Fatalf("bounded reads after completion: %+v; want no open reads and one untimed read", reads)
	}
}

func TestAMemoryProofCPUStatDeltaLabelsUnknownReadings(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name                               string
		before, after                      map[string]uint64
		beforeError, afterError, wantError string
		want                               map[string]uint64
	}{
		{name: "complete", before: map[string]uint64{"usage_usec": 10}, after: map[string]uint64{"usage_usec": 13}, want: map[string]uint64{"usage_usec": 3}},
		{name: "missing baseline", after: map[string]uint64{"usage_usec": 13}, wantError: "baseline cpu.stat: no counters available"},
		{name: "missing current", before: map[string]uint64{"usage_usec": 10}, wantError: "current cpu.stat: no counters available"},
		{name: "failed baseline", after: map[string]uint64{"usage_usec": 13}, beforeError: "permission denied", wantError: "baseline cpu.stat: permission denied"},
		{name: "failed current", before: map[string]uint64{"usage_usec": 10}, afterError: "invalid counter", wantError: "current cpu.stat: invalid counter"},
		{name: "both failed", beforeError: "permission denied", afterError: "invalid counter", wantError: "baseline cpu.stat: permission denied; current cpu.stat: invalid counter"},
		{name: "both missing", wantError: "baseline cpu.stat: no counters available; current cpu.stat: no counters available"},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, problem := memoryProofCPUStatDeltaReading(test.before, test.after, test.beforeError, test.afterError)
			if !reflect.DeepEqual(got, test.want) || problem != test.wantError {
				t.Fatalf("delta=%v problem=%q; want delta=%v problem=%q", got, problem, test.want, test.wantError)
			}
		})
	}
}

func TestAMemoryProofConfiguredReadCountExcludesHigherOccupancy(t *testing.T) {
	t.Parallel()
	ms := func(n int) time.Time { return time.Unix(0, 0).Add(time.Duration(n) * time.Millisecond) }
	activity := memoryProofScanActivity{last: ms(0), limit: 2}
	activity.change(ms(0), 2, 0)
	activity.change(ms(1), 1, 0)
	activity.change(ms(3), -1, 0)
	activity.change(ms(4), -2, 0)
	activity.advance(ms(5))
	if got := activity.LeaderReadsAtConfiguredCountNanos; got != int64(2*time.Millisecond) {
		t.Fatalf("leader reads at configured count=%s; want 2ms excluding time above that count", time.Duration(got))
	}
}

func TestAMemoryProofRefreshOccupancyRejectsRecordedOvershoot(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		name       string
		peaks      [2]int64
		concurrent bool
		wantError  string
	}{
		{name: "joint full within bound", peaks: [2]int64{16, 16}, concurrent: true},
		{name: "github overshoot before joint full", peaks: [2]int64{17, 16}, concurrent: true, wantError: "refresh lane 0 recorded peak 17 exceeds limit 16"},
		{name: "slack overshoot before joint full", peaks: [2]int64{16, 17}, concurrent: true, wantError: "refresh lane 1 recorded peak 17 exceeds limit 16"},
		{name: "independent peaks only", peaks: [2]int64{16, 16}, wantError: "no concurrent full refresh occupancy across 50ms"},
	} {
		t.Run(test.name, func(t *testing.T) {
			err := memoryProofRefreshOccupancyError(test.peaks, test.concurrent, 16)
			if test.wantError == "" {
				if err != nil {
					t.Fatal(err)
				}
			} else if err == nil || err.Error() != test.wantError {
				t.Fatalf("occupancy error=%v; want %q", err, test.wantError)
			}
		})
	}
}

func TestAMemoryProofElapsedDistinguishesMissingFromArming(t *testing.T) {
	t.Parallel()
	at := time.Unix(0, 0)
	occupancy := memoryProofConcurrentOccupancy{armed: at}
	if first, full := occupancy.times(); first.Observed || full.Observed {
		t.Fatalf("unobserved times: first=%v full=%v", first, full)
	}
	occupancy.observe(at, [2]int64{16, 16}, 16)
	want := memoryProofElapsed{Observed: true}
	if first, full := occupancy.times(); first != want || full != want {
		t.Fatalf("reads at arming: first=%v full=%v; want observed zero durations", first, full)
	}
}
