//go:build spellingjob

package docs

import (
	"fmt"
	"math"
	"os"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

func jobFull() bool { return os.Getenv("SPELLINGJOB_FULL") == "1" }

func jobSize[T any](full, reduced T) T {
	if jobFull() {
		return full
	}
	return reduced
}

func jobInt(name string, fallback int) int {
	if value, err := strconv.Atoi(os.Getenv(name)); err == nil && value > 0 {
		return value
	}
	return fallback
}

func mainHold(t *testing.T, name string) time.Duration {
	t.Helper()
	for _, pair := range strings.Split(os.Getenv("SPELLINGJOB_MAIN_HOLDS"), ",") {
		if key, value, ok := strings.Cut(pair, "="); ok && key == name {
			return mainHoldValue(t, "SPELLINGJOB_MAIN_HOLDS", name, value)
		}
	}
	t.Fatalf("SPELLINGJOB_MAIN_HOLDS gives no hold of main's for %s: measure it at main on this machine", name)
	return 0
}

func mainHoldValue(t *testing.T, source, row, raw string) time.Duration {
	t.Helper()
	hold, ok := parseMainHold(raw)
	if !ok {
		t.Fatalf("%s gives main's hold of %s as %q, want a positive duration in milliseconds with 250 ms headroom", source, row, raw)
	}
	return hold
}

func parseMainHold(raw string) (time.Duration, bool) {
	ms, err := strconv.ParseFloat(strings.TrimSpace(raw), 64)
	ns := ms * float64(time.Millisecond)
	if err != nil || !(ns >= 1) || ns >= float64(math.MaxInt64) {
		return 0, false
	}
	hold := time.Duration(ns)
	return hold, hold > 0 && hold <= time.Duration(math.MaxInt64)-250*time.Millisecond
}

func TestMainHoldValueRejectsUnrepresentableComparisonBounds(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		raw  string
		want bool
	}{
		{"50", true}, {" 0.000001 ", true}, {"9223372036604", true}, {"9223372036604.775", true},
		{"0", false}, {"-1", false}, {"0.0000009", false}, {"1e-300", false},
		{"NaN", false}, {"+Inf", false}, {"-Inf", false}, {"not-a-number", false}, {"", false},
		{"9223372036604.777", false}, {"9223372036605", false}, {"9223372036854", false}, {"9223372036855", false}, {"1e100", false},
	} {
		t.Run(test.raw, func(t *testing.T) {
			hold, ok := parseMainHold(test.raw)
			if ok != test.want {
				t.Fatalf("parseMainHold(%q) = %s, %t, want accepted %t", test.raw, hold, ok, test.want)
			}
			if ok && (hold <= 0 || hold > time.Duration(math.MaxInt64)-250*time.Millisecond) {
				t.Fatalf("accepted hold %s has no positive duration or 250 ms headroom", hold)
			}
		})
	}
	for _, test := range []struct {
		raw  string
		want time.Duration
	}{{"50", 50 * time.Millisecond}, {"0.000001", time.Nanosecond}} {
		if got, ok := parseMainHold(test.raw); !ok || got != test.want {
			t.Errorf("parseMainHold(%q) = %s, %t, want %s, true", test.raw, got, ok, test.want)
		}
	}
}

func cgroupLimits() (cpu, memory string) {
	read := func(path string) string {
		raw, err := os.ReadFile(path)
		if err != nil {
			return ""
		}
		return strings.TrimSpace(string(raw))
	}
	cpu, memory = read("/sys/fs/cgroup/cpu.max"), read("/sys/fs/cgroup/memory.max")
	if cpu == "" {
		if quota := read("/sys/fs/cgroup/cpu/cpu.cfs_quota_us"); quota != "" {
			cpu = quota + " " + read("/sys/fs/cgroup/cpu/cpu.cfs_period_us")
		}
	}
	if memory == "" {
		memory = read("/sys/fs/cgroup/memory/memory.limit_in_bytes")
	}
	if cpu == "" {
		cpu = "none"
	}
	if memory == "" {
		memory = "none"
	}
	return cpu, memory
}

func jobNode() string {
	name := os.Getenv("NODE_NAME")
	if name == "" {
		name = "-"
	}
	model := "-"
	if raw, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, line := range strings.Split(string(raw), "\n") {
			if key, value, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(key) == "model name" {
				model = strings.TrimSpace(value)
				break
			}
		}
	}
	return name + ", " + model
}

const raisedH = 3 * holdBound

var slowedRatios = map[int]float64{25: 0.355, 40: 0.387}

const referenceWrite = 14070 * time.Millisecond

func referenceRoomWrite(t *testing.T, doc *pmdoc.Node) time.Duration {
	t.Helper()
	service, artifactID, _, _ := workBoundService(t)
	seedRoom(t, service, artifactID, "Start.\n", doc)
	started := time.Now()
	settleBrowserWrite(t, service, artifactID)
	return time.Since(started)
}

func referenceFields(reference time.Duration) string {
	return fmt.Sprintf("reference_path=room reference_h_ms=%d reference_ms=%d", raisedH.Milliseconds(), reference.Milliseconds())
}

func machineFactor(t *testing.T) (time.Duration, float64) {
	t.Helper()
	reference := referenceRoomWrite(t, pmdoctest.NearBoundDocument(t, 25))
	return reference, float64(reference) / float64(referenceWrite)
}

func scaledHoldPath(f float64) time.Duration { return time.Duration(f * float64(holdPathBound)) }

func factorFields(reference time.Duration, f float64, bound time.Duration) string {
	return fmt.Sprintf("%s f=%.3f bound_ms=%d", referenceFields(reference), f, bound.Milliseconds())
}

type jobSpelling struct {
	artifactID, path string
	spelling         pmdoc.DocumentSpelling
	at               time.Time
	goroutine        uint64
}

type jobHold struct{ start, end time.Time }

type jobRecord struct {
	mu        sync.Mutex
	holds     []jobHold
	spellings []jobSpelling
}

func recordJob(t *testing.T) *jobRecord {
	t.Helper()
	record := &jobRecord{}
	restoreHolds := OwnerLockHoldsForTest(func(_ OwnerLockRunForTest, start, end time.Time) {
		record.mu.Lock()
		record.holds = append(record.holds, jobHold{start, end})
		record.mu.Unlock()
	})
	restoreSpellings := SpellingsForTest(func(artifactID, path string, spelling pmdoc.DocumentSpelling) {
		record.mu.Lock()
		record.spellings = append(record.spellings, jobSpelling{artifactID, path, spelling, time.Now(), goroutineID()})
		record.mu.Unlock()
	})
	testcleanup.Add(t, func() {
		restoreSpellings()
		restoreHolds()
	})
	return record
}

func (r *jobRecord) take() ([]jobHold, []jobSpelling) {
	r.mu.Lock()
	defer r.mu.Unlock()
	holds, spellings := r.holds, r.spellings
	r.holds, r.spellings = nil, nil
	return holds, spellings
}

func summed(holds []jobHold) time.Duration {
	var total time.Duration
	for _, hold := range holds {
		total += hold.end.Sub(hold.start)
	}
	return total
}

type jobWrite struct {
	path        string
	took        time.Duration
	holds       []jobHold
	settlements int
	spellings   []jobSpelling
}

func (w jobWrite) stopped() bool {
	for _, s := range w.spellings {
		if s.spelling.Stopped {
			return true
		}
	}
	return false
}

func (w jobWrite) held() bool {
	for _, s := range w.spellings {
		if s.spelling.Held != nil {
			return true
		}
	}
	return false
}

func printRow(row string, w jobWrite, extra ...string) {
	var works, bounds, atStop []string
	for _, s := range w.spellings {
		works = append(works, strconv.FormatUint(s.spelling.Work, 10))
		bounds = append(bounds, strconv.FormatUint(s.spelling.Bound, 10))
		if s.spelling.Stopped {
			atStop = append(atStop, strconv.FormatUint(s.spelling.Work, 10))
		}
	}
	list := func(values []string) string {
		if len(values) == 0 {
			return "-"
		}
		return strings.Join(values, ",")
	}
	cpu, memory := cgroupLimits()
	fmt.Printf("JOBROW %s path=%s unit=bytes work=%s bound=%s unit_at_stop=%s stopped=%t held=%t spellings=%d settlements=%d time_ms=%.1f holds_ms=%.1f holds=%d gomaxprocs=%d gomemlimit=%q cpu_max=%q memory_max=%q node=%q full=%t %s\n",
		row, w.path, list(works), list(bounds), list(atStop), w.stopped(), w.held(), len(w.spellings), w.settlements,
		float64(w.took.Microseconds())/1000, float64(summed(w.holds).Microseconds())/1000, len(w.holds),
		runtime.GOMAXPROCS(0), os.Getenv("GOMEMLIMIT"), cpu, memory, jobNode(), jobFull(), strings.Join(extra, " "))
}

func jobLines(logs *storetest.LockedLog, message, artifactID string) []string {
	var lines []string
	for line := range strings.Lines(linesHolding(linesHolding(logs.String(), message), "artifact="+artifactID+" ")) {
		lines = append(lines, line)
	}
	return lines
}

var referencesTitle = regexp.MustCompile(`\(https://u\.test "([^"]*)"\)`)

var seedlessBlocks sync.Map

func seedlessUpload(t *testing.T, doc *pmdoc.Node) string {
	t.Helper()
	blocks := make([]string, 0, len(doc.Children))
	plain := make([]bool, 0, len(doc.Children))
	size := 0
	for _, block := range doc.Children {
		alone := &pmdoc.Node{Type: "doc", Children: []*pmdoc.Node{block}}
		first := strings.TrimSuffix(pmdoctest.FirstChoice(t, alone), "\n")
		spelled := first
		if pmdoc.HoldsCandidate(alone) {
			spelled = seedlessBlock(t, block, first)
		}
		blocks = append(blocks, spelled)
		plain = append(plain, !pmdoc.HoldsCandidate(alone) && block.Type == "paragraph")
		size += len(spelled) + len("\n\n")
	}
	size -= len("\n")
	for index := 0; size > pmdoc.MaxDocumentBytes && index < len(blocks); index++ {
		if plain[index] {
			size -= len(blocks[index]) + len("\n\n")
			blocks[index] = ""
		}
	}
	kept := slices.DeleteFunc(blocks, func(block string) bool { return block == "" })
	upload := strings.Join(kept, "\n\n") + "\n"
	back, err := pmdoc.ParseForWrite(upload, nil)
	if err != nil || len(back.Children) != len(kept) || len(upload) > pmdoc.MaxDocumentBytes {
		t.Fatalf("the seedless upload of %d bytes does not read as %d blocks within the byte bound: %v", len(upload), len(kept), err)
	}
	return upload
}

func seedlessBlock(t *testing.T, block *pmdoc.Node, first string) string {
	t.Helper()
	if markdown, kept := seedlessBlocks.Load(first); kept {
		return markdown.(string)
	}
	const sentinel = "Seedless sentinel."
	padded := []*pmdoc.Node{block, plainParagraph(sentinel)}
	for range 2400 {
		padded = append(padded, pmdoctest.PlainParagraph())
	}
	doc := &pmdoc.Node{Type: "doc", Children: padded}
	pmdoc.EnsureBlockIDs(doc)
	spelling, err := pmdoc.Form{}.Spell(doc)
	if err != nil || spelling.Stopped {
		t.Fatalf("the padded spelling of a crafted block: stopped %t, %v; want it unstopped", spelling.Stopped, err)
	}
	cut := strings.Index(spelling.Markdown, "\n\n"+sentinel+"\n")
	if cut < 0 {
		t.Fatal("the padded spelling lost its sentinel paragraph")
	}
	spelled := spelling.Markdown[:cut]
	seedless := referencesTitle.ReplaceAllString(spelled, `(https://u.test '$1')`)
	want, err := pmdoc.ParseForWrite(spelled, nil)
	if err != nil {
		t.Fatalf("the padded spelling of a crafted block does not read: %v", err)
	}
	if got, err := pmdoc.ParseForWrite(seedless, nil); err != nil || !got.Equal(want) {
		t.Fatalf("the block with its titles in single quotes reads otherwise than its spelling (%v)", err)
	}
	seedlessBlocks.Store(first, seedless)
	return seedless
}

func eventCountsOf(t *testing.T, registry *metrics.Registry) map[string]int {
	t.Helper()
	if registry == nil {
		return map[string]int{}
	}
	return spellingEventCounts(t, registry)
}

func countsField(counts map[string]int) string {
	var fields []string
	for _, event := range spellingEvents {
		fields = append(fields, event+"="+strconv.Itoa(counts[event]))
	}
	return "events=" + strings.Join(fields, ",")
}
