package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

const cgroupIdleBefore = 60 * time.Second

const replayIdleSpan = 30 * time.Second

const replayDrainMax = 300 * time.Second

const cgroupMaxGap = 30 * time.Second

// cgroupSpan is the least span of the intervals that give a role's peak and its saturated share:
// samples taken every second join until they span it, so both stay 5 s readings at either rate,
// while a 5 s sample that its stream brought a little early still makes an interval of its own.
const cgroupSpan = 4500 * time.Millisecond

type cgroupSample struct {
	At            time.Time  `json:"at"`
	Role          string     `json:"role"`
	Pod           string     `json:"pod"`
	Container     string     `json:"container"`
	Deployment    string     `json:"deployment,omitempty"`
	UsageUsec     *int64     `json:"usage_usec"`
	ThrottledUsec *int64     `json:"throttled_usec"`
	Periods       *int64     `json:"nr_periods,omitempty"`
	Throttled     *int64     `json:"nr_throttled,omitempty"`
	CPUMax        string     `json:"cpu_max"`
	MemoryCurrent *int64     `json:"memory_current"`
	InactiveFile  *int64     `json:"inactive_file"`
	MemoryMax     string     `json:"memory_max,omitempty"`
	DiskStats     []diskStat `json:"diskstats,omitempty"`
	Error         string     `json:"error"`
}

type diskStat struct {
	Device         string `json:"device"`
	Writes         uint64 `json:"writes"`
	SectorsWritten uint64 `json:"sectors_written"`
}

func (s *cgroupSample) good() bool {
	return s.Error == "" && s.UsageUsec != nil && s.ThrottledUsec != nil && s.MemoryCurrent != nil && s.InactiveFile != nil
}

func (s *cgroupSample) workingSet() int64 { return max(0, *s.MemoryCurrent-*s.InactiveFile) }

func usageUsec(s *cgroupSample) int64        { return *s.UsageUsec }
func throttledUsec(s *cgroupSample) int64    { return *s.ThrottledUsec }
func cpuPeriods(s *cgroupSample) int64       { return *s.Periods }
func throttledPeriods(s *cgroupSample) int64 { return *s.Throttled }

type roleSamples struct {
	seen          bool
	before, after *cgroupSample
	in            []cgroupSample
}

func (rs *roleSamples) series() (in, good []cgroupSample, cut []bool) {
	in = slices.Clone(rs.in)
	slices.SortStableFunc(in, func(a, b cgroupSample) int { return a.At.Compare(b.At) })
	if rs.before != nil {
		good = append(good, *rs.before)
	}
	for i := range in {
		if in[i].good() {
			good = append(good, in[i])
		}
	}
	if rs.after != nil {
		good = append(good, *rs.after)
	}
	return in, good, restartCuts(good)
}

type roleSeries struct {
	in, good []cgroupSample
	cut      []bool
	cores    []float64
}

func (rs *roleSamples) window(ws, we time.Time) roleSeries {
	in, good, cut := rs.series()
	return roleSeries{in: in, good: good, cut: cut, cores: intervalCores(good, cut, ws, we)}
}

func readCgroupSamples(path string, from, windowEnd, to time.Time) (map[string]*roleSamples, error) {
	return readCgroupSamplesBy(path, from, windowEnd, to, func(s *cgroupSample) string { return s.Role })
}

func readCgroupSamplesBy(path string, from, windowEnd, to time.Time, key func(*cgroupSample) string) (map[string]*roleSamples, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	roles := map[string]*roleSamples{}
	br := bufio.NewReaderSize(f, 1<<16)
	for n := 1; ; n++ {
		line, readErr := br.ReadBytes('\n')
		if readErr != nil && !errors.Is(readErr, io.EOF) {
			return nil, fmt.Errorf("%s: %w", path, readErr)
		}
		if text := bytes.TrimSpace(line); len(text) > 0 {
			var s cgroupSample
			err := json.Unmarshal(text, &s)
			switch {
			case err != nil && readErr != nil:
				fmt.Fprintf(os.Stderr, "loadgen cgroup-merge: %s line %d is incomplete and not JSON; skipped (the sampler may be writing it)\n", path, n)
			case err != nil:
				return nil, fmt.Errorf("%s line %d: %w", path, n, err)
			case s.Role == "" || s.At.IsZero():
				return nil, fmt.Errorf("%s line %d: a sample needs a role and an at time", path, n)
			default:
				if k := key(&s); k != "" {
					keepCgroupSample(roles, k, s, from, windowEnd, to)
				}
			}
		}
		if readErr != nil {
			return roles, nil
		}
	}
}

func keepCgroupSample(roles map[string]*roleSamples, key string, s cgroupSample, from, windowEnd, to time.Time) {
	rs := roles[key]
	if rs == nil {
		rs = &roleSamples{}
		roles[key] = rs
	}
	rs.seen = rs.seen || !s.At.After(windowEnd)
	switch {
	case s.At.Before(from):
		if s.good() && (rs.before == nil || s.At.After(rs.before.At)) {
			rs.before = &s
		}
	case s.At.After(to):
		if s.good() && (rs.after == nil || s.At.Before(rs.after.At)) {
			rs.after = &s
		}
	default:
		rs.in = append(rs.in, s)
	}
}

type cgroupFile struct {
	WindowStart time.Time             `json:"window_start"`
	WindowEnd   time.Time             `json:"window_end"`
	WindowS     float64               `json:"window_s"`
	Failed      bool                  `json:"failed"`
	Failures    []cgroupFailure       `json:"failures,omitempty"`
	Roles       map[string]cgroupRole `json:"roles"`
}

type cgroupFailure struct {
	Role   string `json:"role"`
	Reason string `json:"reason"`
}

const dispatchRoleName = "dispatch"

type cgroupRole struct {
	Pods                []string        `json:"pods"`
	Container           string          `json:"container"`
	Samples             int             `json:"samples"`
	FailedReads         int             `json:"failed_reads"`
	Restarts            int             `json:"restarts"`
	CPUMax              string          `json:"cpu_max"`
	LimitCores          *float64        `json:"limit_cores"`
	CoresMean           *float64        `json:"cores_mean"`
	CoresPeak5s         *float64        `json:"cores_peak_5s"`
	CPUS                *float64        `json:"cpu_s"`
	ThrottledS          *float64        `json:"throttled_s"`
	WorkingSetBytesMean *float64        `json:"working_set_bytes_mean"`
	WorkingSetBytesMax  *int64          `json:"working_set_bytes_max"`
	MaxGapS             float64         `json:"max_gap_s"`
	Minutes             []*cgroupMinute `json:"minutes"`
}

type cgroupMinute struct {
	Cores               float64 `json:"cores"`
	ThrottledS          float64 `json:"throttled_s"`
	WorkingSetBytesMean float64 `json:"working_set_bytes_mean"`
}

func podKey(s *cgroupSample) string {
	return strings.Join([]string{s.Role, s.Deployment, s.Pod}, "\x00")
}

// splitConcurrentPods gives pods that run at once a series each, and keeps a pod and its replacement
// in one, which restartCuts splits where the second takes over.
func splitConcurrentPods(pods map[string]*roleSamples, ws, we time.Time) map[string]*roleSamples {
	type series struct {
		deployment, pod string
		ended           time.Time
		samples         *roleSamples
	}
	type podSpan struct {
		role, deployment, pod string
		from, to              time.Time
		samples               *roleSamples
	}
	var spans []podSpan
	for _, key := range sortedKeys(pods) {
		part := strings.SplitN(key, "\x00", 3)
		span := podSpan{role: part[0], deployment: part[1], pod: part[2], samples: pods[key]}
		for _, s := range span.samples.in {
			if s.At.Before(ws) || s.At.After(we) {
				continue
			}
			if span.from.IsZero() || s.At.Before(span.from) {
				span.from = s.At
			}
			if s.At.After(span.to) {
				span.to = s.At
			}
		}
		spans = append(spans, span)
	}
	slices.SortStableFunc(spans, func(a, b podSpan) int { return a.from.Compare(b.from) })
	byRole := map[string][]*series{}
	for _, span := range spans {
		i := slices.IndexFunc(byRole[span.role], func(s *series) bool {
			return s.deployment == span.deployment && (span.from.IsZero() || !span.from.Before(s.ended))
		})
		if i < 0 {
			byRole[span.role] = append(byRole[span.role], &series{deployment: span.deployment, pod: span.pod, ended: span.to, samples: span.samples})
			continue
		}
		s := byRole[span.role][i]
		s.samples = s.samples.joined(span.samples)
		if !span.from.IsZero() {
			s.pod, s.ended = span.pod, span.to
		}
	}
	out := map[string]*roleSamples{}
	for role, all := range byRole {
		ran := slices.DeleteFunc(slices.Clone(all), func(s *series) bool { return s.ended.IsZero() })
		if len(ran) < 2 {
			one := &roleSamples{}
			for _, s := range all {
				one = one.joined(s.samples)
			}
			out[role] = one
			continue
		}
		for _, s := range ran {
			out[podRoleName(role, s.deployment, s.pod)] = s.samples
		}
	}
	return out
}

func podRoleName(role, deployment, pod string) string {
	if deployment == "" {
		return role + "/" + pod
	}
	return role + "/" + deployment + "/" + pod
}

func (cf *cgroupFile) podRoleNames(role string) []string {
	var names []string
	for name := range cf.Roles {
		if strings.HasPrefix(name, role+"/") {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

func (rs *roleSamples) joined(other *roleSamples) *roleSamples {
	out := &roleSamples{seen: rs.seen || other.seen, before: rs.before, after: rs.after, in: slices.Concat(rs.in, other.in)}
	if out.before == nil || (other.before != nil && other.before.At.After(out.before.At)) {
		out.before = other.before
	}
	if out.after == nil || (other.after != nil && other.after.At.Before(out.after.At)) {
		out.after = other.after
	}
	return out
}

func mergeCgroup(roles map[string]*roleSamples, ws, we time.Time) (cf cgroupFile, dispatch *roleSeries) {
	cf = cgroupFile{WindowStart: ws, WindowEnd: we, WindowS: we.Sub(ws).Seconds(), Roles: map[string]cgroupRole{}}
	names := make([]string, 0, len(roles))
	for name, rs := range roles {
		if rs.seen {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		s := roles[name].window(ws, we)
		if name == "dispatch" {
			dispatch = &s
		}
		r := summarizeCgroupRole(roles[name], s, ws, we)
		cf.Roles[name] = r
		switch {
		case r.Samples == 0:
			cf.Failures = append(cf.Failures, cgroupFailure{Role: name, Reason: "no good sample in the window"})
		case r.MaxGapS > cgroupMaxGap.Seconds():
			cf.Failures = append(cf.Failures, cgroupFailure{Role: name, Reason: fmt.Sprintf(
				"the longest time in the window without a good sample is %.1f s, over %.0f s", r.MaxGapS, cgroupMaxGap.Seconds())})
		}
	}
	cf.Failed = len(cf.Failures) > 0
	if rs := roles["dispatch"]; rs != nil && dispatch == nil {
		s := rs.window(ws, we)
		dispatch = &s
	}
	return cf, dispatch
}

func summarizeCgroupRole(rs *roleSamples, w roleSeries, ws, we time.Time) cgroupRole {
	in, good, cut := w.in, w.good, w.cut

	r := cgroupRole{Pods: []string{}}
	var last *cgroupSample
	var wsSum float64
	var wsMax int64
	gapFrom, maxGap := ws, time.Duration(0)
	for i := range in {
		s := &in[i]
		if s.At.Before(ws) || s.At.After(we) {
			continue
		}
		if !slices.Contains(r.Pods, s.Pod) {
			r.Pods = append(r.Pods, s.Pod)
		}
		if r.Container == "" {
			r.Container = s.Container
		}
		if !s.good() {
			r.FailedReads++
			continue
		}
		r.Samples++
		maxGap, gapFrom = max(maxGap, s.At.Sub(gapFrom)), s.At
		wsSum += float64(s.workingSet())
		wsMax = max(wsMax, s.workingSet())
		last = s
	}
	r.MaxGapS = max(maxGap, we.Sub(gapFrom)).Seconds()
	if r.Samples > 0 {
		mean := wsSum / float64(r.Samples)
		r.WorkingSetBytesMean, r.WorkingSetBytesMax = &mean, &wsMax
	}
	if last == nil {
		last = rs.before
	}
	if last != nil {
		r.CPUMax = last.CPUMax
		r.LimitCores = cpuMaxCores(last.CPUMax)
	}

	windowS := we.Sub(ws).Seconds()
	if usec, ok := counterBetween(good, cut, ws, we, usageUsec); ok && windowS > 0 {
		cpuS := usec / 1e6
		cores := cpuS / windowS
		r.CPUS, r.CoresMean = &cpuS, &cores
	}
	if usec, ok := counterBetween(good, cut, ws, we, throttledUsec); ok {
		throttled := usec / 1e6
		r.ThrottledS = &throttled
	}
	for i := 1; i < len(good); i++ {
		if cut[i] && !good[i].At.Before(ws) && !good[i-1].At.After(we) {
			r.Restarts++
		}
	}
	if len(w.cores) > 0 {
		peak := slices.Max(w.cores)
		r.CoresPeak5s = &peak
	}
	r.Minutes = cgroupMinutes(good, cut, ws, we)
	return r
}

func intervalCores(good []cgroupSample, cut []bool, ws, we time.Time) []float64 {
	var out []float64
	from := 0
	for i := 1; i < len(good); i++ {
		if cut[i] {
			from = i
			continue
		}
		a, b := &good[from], &good[i]
		dt := b.At.Sub(a.At)
		if dt < cgroupSpan {
			continue
		}
		if !a.At.Before(ws) && !b.At.After(we) {
			out = append(out, float64(*b.UsageUsec-*a.UsageUsec)/1e6/dt.Seconds())
		}
		from = i
	}
	return out
}

func gapFreeSpan(good []cgroupSample, from, to time.Time) (lo, hi int, ok bool) {
	lo = sort.Search(len(good), func(i int) bool { return good[i].At.After(from) }) - 1
	hi = sort.Search(len(good), func(i int) bool { return !good[i].At.Before(to) })
	if lo < 0 || hi == len(good) {
		return 0, 0, false
	}
	for i := lo + 1; i <= hi; i++ {
		if good[i].At.Sub(good[i-1].At) > cgroupMaxGap {
			return 0, 0, false
		}
	}
	return lo, hi, true
}

func spanCPUSeconds(good []cgroupSample, cut []bool, from, to time.Time) (cpuS float64, ok bool) {
	lo, hi, ok := gapFreeSpan(good, from, to)
	if !ok {
		return 0, false
	}
	usec, _ := counterBetween(good[lo:hi+1], cut[lo:hi+1], from, to, usageUsec)
	return usec / 1e6, true
}

func cgroupMinutes(good []cgroupSample, cut []bool, ws, we time.Time) []*cgroupMinute {
	out := make([]*cgroupMinute, int(we.Sub(ws)/time.Minute))
	for m := range out {
		from := ws.Add(time.Duration(m) * time.Minute)
		to := from.Add(time.Minute)
		lo, hi, ok := gapFreeSpan(good, from, to)
		if !ok {
			continue
		}
		var wsSum float64
		n := 0
		for _, s := range good[lo : hi+1] {
			if !s.At.Before(from) && s.At.Before(to) {
				wsSum += float64(s.workingSet())
				n++
			}
		}
		usec, _ := counterBetween(good[lo:hi+1], cut[lo:hi+1], from, to, usageUsec)
		throttled, _ := counterBetween(good[lo:hi+1], cut[lo:hi+1], from, to, throttledUsec)
		out[m] = &cgroupMinute{Cores: usec / 1e6 / time.Minute.Seconds(), ThrottledS: throttled / 1e6, WorkingSetBytesMean: wsSum / float64(n)}
	}
	return out
}

func restartCuts(good []cgroupSample) []bool {
	cut := make([]bool, len(good))
	for i := 1; i < len(good); i++ {
		a, b := &good[i-1], &good[i]
		cut[i] = a.Pod != b.Pod || a.Container != b.Container || *b.UsageUsec < *a.UsageUsec || *b.ThrottledUsec < *a.ThrottledUsec
	}
	return cut
}

func counterBetween(good []cgroupSample, cut []bool, from, to time.Time, value func(*cgroupSample) int64) (rise float64, ok bool) {
	if len(good) == 0 || good[0].At.After(from) || good[len(good)-1].At.Before(to) {
		return 0, false
	}
	for i := 1; i < len(good); i++ {
		a, b := &good[i-1], &good[i]
		dt := b.At.Sub(a.At)
		if cut[i] || dt <= 0 {
			continue
		}
		lo, hi := a.At, b.At
		if lo.Before(from) {
			lo = from
		}
		if hi.After(to) {
			hi = to
		}
		if hi.After(lo) {
			rise += float64(value(b)-value(a)) * float64(hi.Sub(lo)) / float64(dt)
		}
	}
	return rise, true
}

func cpuMaxCores(text string) *float64 {
	f := strings.Fields(text)
	if len(f) != 2 || f[0] == "max" {
		return nil
	}
	quota, err1 := strconv.ParseFloat(f[0], 64)
	period, err2 := strconv.ParseFloat(f[1], 64)
	if err1 != nil || err2 != nil || quota <= 0 || period <= 0 {
		return nil
	}
	cores := quota / period
	return &cores
}

const stepFailedKindSamplerGap = "sampler_gap"

type stepFailedReason struct {
	Kind   string `json:"kind"`
	Role   string `json:"role,omitempty"`
	Detail string `json:"detail,omitempty"`
}

func runCgroupMerge(args []string) error {
	fs := newCommandFlagSet("cgroup-merge", "", "")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen cgroup-merge <step dir> <cgroup.jsonl>")
		_, _ = fmt.Fprintln(fs.Output(), "writes <step dir>/cgroup.json from the samples in the window of <step dir>/meta.json, and fills")
		_, _ = fmt.Fprintln(fs.Output(), "the CPU fields of <step dir>/summary.json's replay block from the dispatch role's samples")
		_, _ = fmt.Fprintln(fs.Output(), `
cgroup.json fields:
  window_start, window_end, window_s, failed, failures and roles.
  Each failures entry has role and reason. The list is omitted when empty.
  A role whose pods ran at once has no entry of its own: each of them has one, named
  <role>/<deployment>/<pod>, with its own limits.
  Each entry under roles has pods, container, samples, failed_reads, restarts,
  cpu_max, limit_cores, cores_mean, cores_peak_5s, cpu_s, throttled_s,
  working_set_bytes_mean, working_set_bytes_max, max_gap_s and minutes.
  Each minutes entry has cores and working_set_bytes_mean, or is null.
  Figures the samples cannot provide are null.`)
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if fs.NArg() != 2 {
		fs.Usage()
		return fmt.Errorf("name a step directory and a samples file")
	}
	dir, samplesPath := fs.Arg(0), fs.Arg(1)
	ws, we, end, err := readStepWindow(dir)
	if err != nil {
		return err
	}
	var drainEnd time.Time
	to := we
	if end.After(we) {
		drainEnd = we.Add(replayDrainMax)
		if end.Before(drainEnd) {
			drainEnd = end
		}
		to = drainEnd
	}
	pods, err := readCgroupSamplesBy(samplesPath, ws.Add(-cgroupIdleBefore), we, to, podKey)
	if err != nil {
		return err
	}
	cf, dispatch := mergeCgroup(splitConcurrentPods(pods, ws, we), ws, we)
	b, err := json.MarshalIndent(cf, "", "  ")
	if err != nil {
		return err
	}
	out := filepath.Join(dir, "cgroup.json")
	if err := os.WriteFile(out, append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := recordSamplerGaps(dir, cf.Failures); err != nil {
		return err
	}
	verdict := "the step is not marked failed"
	if cf.Failed {
		verdict = fmt.Sprintf("the step is marked failed (%d sampler gaps, in step-failed.json)", len(cf.Failures))
	}
	fmt.Fprintf(os.Stderr, "loadgen cgroup-merge: wrote %s: %d roles over %.0f s; %s\n", out, len(cf.Roles), cf.WindowS, verdict)
	filled, err := fillReplayCPU(dir, dispatch, cf.Roles["dispatch"], ws, we, drainEnd)
	if err != nil {
		return err
	}
	if filled != "" {
		fmt.Fprintf(os.Stderr, "loadgen cgroup-merge: %s\n", filled)
	}
	return nil
}

func readStepWindow(dir string) (ws, we, end time.Time, err error) {
	path := filepath.Join(dir, "meta.json")
	b, err := os.ReadFile(path)
	if err != nil {
		return ws, we, end, err
	}
	var m metaFile
	if err := json.Unmarshal(b, &m); err != nil {
		return ws, we, end, fmt.Errorf("%s: %w", path, err)
	}
	if m.WindowStart.IsZero() || !m.WindowEnd.After(m.WindowStart) {
		return ws, we, end, fmt.Errorf("%s has no window: window_start %s, window_end %s", path,
			m.WindowStart.UTC().Format(time.RFC3339), m.WindowEnd.UTC().Format(time.RFC3339))
	}
	return m.WindowStart, m.WindowEnd, m.End, nil
}

func recordSamplerGaps(dir string, failures []cgroupFailure) error {
	path := filepath.Join(dir, "step-failed.json")
	doc := map[string]json.RawMessage{}
	var reasons []json.RawMessage
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if len(failures) == 0 {
			return nil
		}
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &doc); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if raw, ok := doc["reasons"]; ok {
			if err := json.Unmarshal(raw, &reasons); err != nil {
				return fmt.Errorf("%s: reasons: %w", path, err)
			}
		}
	}
	kept := make([]json.RawMessage, 0, len(reasons)+len(failures))
	for _, raw := range reasons {
		var r stepFailedReason
		if err := json.Unmarshal(raw, &r); err != nil {
			return fmt.Errorf("%s: reason %s: %w", path, raw, err)
		}
		if r.Kind != stepFailedKindSamplerGap {
			kept = append(kept, raw)
		}
	}
	if len(kept) == len(reasons) && len(failures) == 0 {
		return nil
	}
	if len(kept) == 0 && len(failures) == 0 && len(doc) == 1 {
		return os.Remove(path)
	}
	for _, f := range failures {
		raw, err := json.Marshal(stepFailedReason{Kind: stepFailedKindSamplerGap, Role: f.Role, Detail: f.Reason})
		if err != nil {
			return err
		}
		kept = append(kept, raw)
	}
	raw, err := json.Marshal(kept)
	if err != nil {
		return err
	}
	doc["reasons"] = raw
	out, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(out, '\n'), 0o644)
}

func fillReplayCPU(dir string, w *roleSeries, role cgroupRole, ws, we, drainEnd time.Time) (string, error) {
	path := filepath.Join(dir, "summary.json")
	doc, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	start, end, found, err := topLevelValue(doc, "replay")
	if err != nil {
		return "", fmt.Errorf("%s: %w", path, err)
	}
	if !found || string(doc[start:end]) == "null" {
		return "", nil
	}
	var rec replayRecord
	if err := json.Unmarshal(doc[start:end], &rec); err != nil {
		return "", fmt.Errorf("%s: replay: %w", path, err)
	}
	if rec.CPUSource == "proc" {
		return "summary.json's replay block has cpu_source proc (Dispatch's /proc reads); left as it is", nil
	}
	fillReplayRecord(&rec, w, role, ws, we, drainEnd)
	value, err := json.MarshalIndent(rec, "  ", "  ")
	if err != nil {
		return "", err
	}
	out := slices.Concat(doc[:start], value, doc[end:])
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return "", err
	}
	return fmt.Sprintf("filled %s's replay block from the dispatch role's samples: cpu_source %s, dispatch_cpu_s %s, idle_cores_before %s, drain_cpu_s %s, saturated %t %v",
		path, rec.CPUSource, fmtFloatPtr(rec.DispatchCPUS), fmtFloatPtr(rec.IdleCoresBefore), fmtFloatPtr(rec.DrainCPUS), rec.Saturated, rec.SaturatedReasons), nil
}

func fillReplayRecord(rec *replayRecord, w *roleSeries, role cgroupRole, ws, we, drainEnd time.Time) {
	rec.CPUSource = "none"
	rec.DispatchCPUS, rec.CoresFullRate, rec.IdleCoresBefore, rec.CoresFullRateIdleCorrected, rec.DrainCPUS = nil, nil, nil, nil, nil
	reasons := []string{}
	for _, r := range rec.SaturatedReasons {
		if r == saturatedTimeouts || r == saturatedInflight {
			reasons = append(reasons, r)
		}
	}
	if w != nil {
		good, cut := w.good, w.cut
		windowS := we.Sub(ws).Seconds()
		rate := rec.Inputs.RateFactor
		if role.CPUS != nil {
			cpu := *role.CPUS
			rec.DispatchCPUS, rec.WindowS = &cpu, windowS
			if rate > 0 {
				cores := replayCoresFullRate(cpu, windowS, rate)
				rec.CoresFullRate = &cores
			}
		}
		if idleS, ok := spanCPUSeconds(good, cut, ws.Add(-replayIdleSpan), ws); ok {
			idle := idleS / replayIdleSpan.Seconds()
			rec.IdleCoresBefore = &idle
			if rec.DispatchCPUS != nil && rate > 0 {
				corrected := replayIdleCorrected(*rec.DispatchCPUS, idle, windowS, rate)
				rec.CoresFullRateIdleCorrected = &corrected
			}
		}
		if !drainEnd.IsZero() {
			if drain, ok := spanCPUSeconds(good, cut, we, drainEnd); ok {
				rec.DrainCPUS = &drain
			}
		}
		if rec.DispatchCPUS != nil || rec.IdleCoresBefore != nil || rec.DrainCPUS != nil {
			rec.CPUSource = "cgroup"
		}
		if cores := w.cores; role.LimitCores != nil && len(cores) > 0 {
			high := 0
			for _, c := range cores {
				if c >= 0.9**role.LimitCores {
					high++
				}
			}
			if float64(high) >= 0.1*float64(len(cores)) {
				reasons = append([]string{saturatedCPU}, reasons...)
			}
		}
	}
	rec.Saturated, rec.SaturatedReasons = len(reasons) > 0, reasons
}

func topLevelValue(doc []byte, key string) (start, end int, found bool, err error) {
	dec := json.NewDecoder(bytes.NewReader(doc))
	tok, err := dec.Token()
	if err != nil {
		return 0, 0, false, err
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return 0, 0, false, errors.New("not a JSON object")
	}
	for dec.More() {
		if tok, err = dec.Token(); err != nil {
			return 0, 0, false, err
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return 0, 0, false, err
		}
		if k, _ := tok.(string); k == key {
			end = int(dec.InputOffset())
			return end - len(raw), end, true, nil
		}
	}
	return 0, 0, false, nil
}

func fmtFloatPtr(p *float64) string {
	if p == nil {
		return "null"
	}
	return strconv.FormatFloat(*p, 'f', 3, 64)
}
