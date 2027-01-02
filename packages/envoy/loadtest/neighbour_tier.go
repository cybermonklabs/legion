package main

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

var neighbourTierVCPUs = []int{32, 48, 64, 96}

const neighbourTierMiBPerVCPU = 6656

const (
	neighbourTierP95Share  = 0.65
	neighbourTierPeakShare = 0.85
)

const neighbourTierRule = "the cheapest of 32, 48, 64 and 96 vCPUs at 6,656 MiB a vCPU whose vCPUs hold the target's p95 minute at 65% " +
	"and its highest minute at 85%, then the next tier, one step at a time, while the CPU the load alone measured on an instance of that tier misses either"

type neighbourTier struct {
	Tier         string             `json:"tier,omitempty"`
	VCPUs        int                `json:"vcpus,omitempty"`
	MemoryMiB    int                `json:"memory_mib,omitempty"`
	Why          string             `json:"why"`
	NextRunVCPUs int                `json:"next_run_vcpus,omitempty"`
	TargetP95    float64            `json:"target_p95_s_per_s"`
	TargetPeak   float64            `json:"target_peak_s_per_s"`
	TargetVCPUs  int                `json:"target_vcpus,omitempty"`
	Runs         []neighbourTierRun `json:"runs,omitempty"`
}

type neighbourTierRun struct {
	VCPUs       int              `json:"vcpus"`
	WindowStart time.Time        `json:"window_start"`
	MeasuredCPU neighbourMinutes `json:"measured_cpu_s_per_s"`
	P95         float64          `json:"p95_s_per_s"`
	Peak        float64          `json:"peak_s_per_s"`
	Holds       bool             `json:"holds"`
}

func neighbourGroupsTotal(groups []neighbourGroup) (cpu, own neighbourMinutes) {
	for _, g := range groups {
		for m := range cpu {
			cpu[m] += g.CPUTarget[m]
			own[m] += g.OwnWorkTarget[m]
		}
	}
	return cpu, own
}

func neighbourP95Peak(m neighbourMinutes) (float64, float64) {
	sorted := slices.Clone(m[:])
	slices.Sort(sorted)
	return nearestRank(sorted, 0.95), sorted[len(sorted)-1]
}

func neighbourTierHolds(vcpus int, p95, peak float64) bool {
	return p95 <= neighbourTierP95Share*float64(vcpus) && peak <= neighbourTierPeakShare*float64(vcpus)
}

func neighbourTierOf(target neighbourMinutes, runs []neighbourTierRun) neighbourTier {
	p95, peak := neighbourP95Peak(target)
	t := neighbourTier{TargetP95: p95, TargetPeak: peak}
	for _, r := range runs {
		r.P95, r.Peak = neighbourP95Peak(r.MeasuredCPU)
		r.Holds = neighbourTierHolds(r.VCPUs, r.P95, r.Peak)
		t.Runs = append(t.Runs, r)
	}
	slices.SortStableFunc(t.Runs, func(a, b neighbourTierRun) int { return a.WindowStart.Compare(b.WindowStart) })
	start := slices.IndexFunc(neighbourTierVCPUs, func(v int) bool { return neighbourTierHolds(v, p95, peak) })
	if start < 0 {
		t.Why = fmt.Sprintf("no tier up to %d vCPUs holds the target (p95 %.2f s/s, highest minute %.2f)", neighbourTierVCPUs[len(neighbourTierVCPUs)-1], p95, peak)
		return t
	}
	t.TargetVCPUs = neighbourTierVCPUs[start]
	why := fmt.Sprintf("%d vCPUs are the fewest that hold the target (p95 %.2f s/s at %.0f%%, highest minute %.2f at %.0f%%)",
		t.TargetVCPUs, p95, 100*p95/float64(t.TargetVCPUs), peak, 100*peak/float64(t.TargetVCPUs))
	var misses []string
	for _, v := range neighbourTierVCPUs[start:] {
		at := -1
		for i, r := range t.Runs {
			if r.VCPUs == v {
				at = i
			}
		}
		if at < 0 {
			t.NextRunVCPUs = v
			t.Why = fmt.Sprintf("%s%s; no run of the load alone on %d vCPUs measured it yet: run it there", why, strings.Join(misses, ""), v)
			return t
		}
		r := t.Runs[at]
		if !r.Holds {
			misses = append(misses, fmt.Sprintf("; the load alone measured p95 %.2f s/s (%.0f%%) and highest minute %.2f (%.0f%%) on %d vCPUs, which miss",
				r.P95, 100*r.P95/float64(v), r.Peak, 100*r.Peak/float64(v), v))
			continue
		}
		t.Tier, t.VCPUs, t.MemoryMiB = fmt.Sprintf("db-custom-%d-%d", v, v*neighbourTierMiBPerVCPU), v, v*neighbourTierMiBPerVCPU
		t.Why = fmt.Sprintf("%s%s; the load alone measured p95 %.2f s/s (%.0f%%) and highest minute %.2f (%.0f%%) on %d vCPUs, which hold: %s",
			why, strings.Join(misses, ""), r.P95, 100*r.P95/float64(v), r.Peak, 100*r.Peak/float64(v), v, t.Tier)
		return t
	}
	t.Why = fmt.Sprintf("%s%s; no tier up to %d vCPUs holds the load", why, strings.Join(misses, ""), neighbourTierVCPUs[len(neighbourTierVCPUs)-1])
	return t
}

func checkNeighbourTier(path string, p neighbourProfile, sum string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("-tier: %w", err)
	}
	var f neighbourCPUFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("-tier %s does not decode as a %s: %w", path, neighbourCPUFileName, err)
	}
	if f.Tier == nil || f.OwnWorkTier == nil {
		return nil, fmt.Errorf("-tier %s posts no tier: it is not of a whole hour of the load", path)
	}
	var diffs []string
	if f.ProfileSHA256 != sum {
		diffs = append(diffs, fmt.Sprintf("-tier %s is of profile %s, not this one's %s", path, f.ProfileSHA256, sum))
	}
	cpu, own := neighbourGroupsTotal(p.Groups)
	for _, c := range []struct {
		what   string
		posted *neighbourTier
		target neighbourMinutes
	}{{"tier", f.Tier, cpu}, {"own work tier", f.OwnWorkTier, own}} {
		want := neighbourTierOf(c.target, c.posted.Runs)
		if want.Tier != c.posted.Tier || want.VCPUs != c.posted.VCPUs || want.MemoryMiB != c.posted.MemoryMiB || want.NextRunVCPUs != c.posted.NextRunVCPUs {
			diffs = append(diffs, fmt.Sprintf("%s posts the %s %q (%d vCPUs), recomputed %q (%d vCPUs): %s", path, c.what, c.posted.Tier, c.posted.VCPUs, want.Tier, want.VCPUs, want.Why))
		}
	}
	return diffs, nil
}
