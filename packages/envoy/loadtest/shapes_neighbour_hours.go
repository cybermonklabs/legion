package main

import (
	"cmp"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const voidNeighbourHour = "neighbour_hour"

// shapeNeighbourHours is a shared run's two readings of the hours of the other databases' load: Gate from
// just before its Job was made, and Record as of its replay's start, by which the run is judged. GapS is
// the time between their moments. CPU is the run's with the busiest hour of the 7 days, AgainCPU with the
// busiest hour of the window.
type shapeNeighbourHours struct {
	Gate     *neighbourHoursFile     `json:"gate"`
	Record   *neighbourHoursFile     `json:"record"`
	GapS     *float64                `json:"gap_s"`
	CPU      *shapeNeighbourHoursCPU `json:"cpu,omitempty"`
	AgainCPU *shapeNeighbourHoursCPU `json:"again_cpu,omitempty"`
}

// shapeNeighbourHoursCPU is the run's instance CPU, as a share of its vCPUs, beside what it would be with
// the other databases at another hour in place of the load that ran, minute for minute.
type shapeNeighbourHoursCPU struct {
	VCPUs      int     `json:"vcpus"`
	P95        float64 `json:"p95"`
	Max        float64 `json:"max"`
	BusiestP95 float64 `json:"busiest_p95"`
	BusiestMax float64 `json:"busiest_max"`
	Differs    bool    `json:"differs"`
}

func (n shapeNeighbourHours) void(replayStart *time.Time, profileSHA256 string) string {
	switch r := n.Record; {
	case r == nil:
		return "no reading of the hours of the other databases' load as of its replay's start (" + neighbourHoursFileName + "), so nothing shows that the calibrated hour stood for it"
	case replayStart == nil || !r.At.Equal(replayStart.Truncate(time.Second)):
		return fmt.Sprintf("%s is of %s, not of its replay's start", neighbourHoursFileName, stampUTC(r.At))
	case r.ProfileSHA256 != profileSHA256:
		return fmt.Sprintf("%s is of another profile (%s) than its neighbour load's (%s)", neighbourHoursFileName, r.ProfileSHA256, profileSHA256)
	case !r.Holds:
		return "the calibrated hour did not stand for the other databases' load at its replay's start: " + r.Why
	}
	return ""
}

// undecided says why a run under the heavier load has no verdict by rule. A machine that carries the heavier
// load carries the lighter one, but the lighter hour can still hold a higher minute, and a miss can be the
// heavier load's own doing.
func (n shapeNeighbourHours) undecided(run shapeRun, missedOther bool) string {
	if n.Record == nil || n.Record.AgeS >= 0 {
		return ""
	}
	c := n.AgainCPU
	arithmetic := ""
	switch {
	case c != nil:
		arithmetic = fmt.Sprintf("with the hour taken again its CPU would be %.3f in its p95 minute and %.3f in its highest, against %.2f and %.2f", c.BusiestP95, c.BusiestMax, cpuP95Limit, cpuMaxLimit)
	case n.Record.AgainCPU == nil:
		arithmetic = fmt.Sprintf("its CPU with the hour taken again is not worked out (%s): loadgen neighbour-hours -at %s reads that hour again", cmp.Or(n.Record.AgainCPUWhy, "the reading has none"), stampUTC(n.Record.At))
	default:
		arithmetic = "its CPU with the hour taken again is not worked out, since " + neighbourCPUFileName + " is not there: loadgen neighbour-cpu makes it from the run's " + shapeNeighbourFile + " while Cloud Monitoring keeps the window, for 6 weeks"
	}
	var why []string
	switch {
	case !run.Passes:
		why = append(why, "it missed a limit ("+strings.Join(run.Reasons, "; ")+")")
		if !run.CPU {
			why = append(why, arithmetic)
		}
		if missedOther {
			why = append(why, "no arithmetic decides a miss on a time or on failed requests")
		}
	case c == nil || c.BusiestP95 > cpuP95Limit || c.BusiestMax > cpuMaxLimit:
		why = append(why, "it passed, but "+arithmetic)
	default:
		return ""
	}
	return fmt.Sprintf("undecided: INFRA-7170's architect decides. The run carried a heavier load of the other databases than the hour taken again, %s, against the calibrated %s: %s",
		n.Record.Busiest, n.Record.Calibrated, strings.Join(why, "; "))
}

func readShapeNeighbourHours(dir string, n *neighbourCPUFile) (*shapeNeighbourHours, error) {
	read := func(name string) (*neighbourHoursFile, error) {
		f, found, err := readWrittenFile[neighbourHoursFile](filepath.Join(dir, name), "a neighbour-hours output")
		if err != nil || !found {
			return nil, err
		}
		return &f, nil
	}
	h := &shapeNeighbourHours{}
	var err error
	if h.Gate, err = read(neighbourHoursGateFileName); err != nil {
		return nil, err
	}
	if h.Record, err = read(neighbourHoursFileName); err != nil {
		return nil, err
	}
	if h.Gate != nil && h.Record != nil {
		h.GapS = new(h.Record.At.Sub(h.Gate.At).Seconds())
	}
	if h.Record != nil && n != nil && n.VCPUs > 0 {
		if h.Record.CPU != nil {
			h.CPU = shapeNeighbourHoursCPUOf(*h.Record.CPU, *n)
		}
		if h.Record.AgainCPU != nil {
			h.AgainCPU = shapeNeighbourHoursCPUOf(*h.Record.AgainCPU, *n)
		}
	}
	return h, nil
}

func shapeNeighbourHoursCPUOf(busiest neighbourHoursCPU, n neighbourCPUFile) *shapeNeighbourHoursCPU {
	var ran, with []float64
	for m := n.StartMinute; m < n.StartMinute+neighbourWindowMinutes(n.StartMinute, n.Minutes); m++ {
		ran = append(ran, n.CPUSecondsPerSecond[m]/float64(n.VCPUs))
		with = append(with, max(0, n.CPUSecondsPerSecond[m]-n.Load.CPU[m]+busiest.Target[m])/float64(n.VCPUs))
	}
	slices.Sort(ran)
	slices.Sort(with)
	c := &shapeNeighbourHoursCPU{VCPUs: n.VCPUs, P95: nearestRank(ran, 0.95), Max: ran[len(ran)-1], BusiestP95: nearestRank(with, 0.95), BusiestMax: with[len(with)-1]}
	c.Differs = (c.P95 <= cpuP95Limit && c.Max <= cpuMaxLimit) != (c.BusiestP95 <= cpuP95Limit && c.BusiestMax <= cpuMaxLimit)
	return c
}

func writeShapeNeighbourHours(b *strings.Builder, shapes []shapeResult) {
	type posted struct {
		name, dir string
		*shapeNeighbourHours
	}
	var all []posted
	for _, s := range shapes {
		for _, r := range s.Runs {
			if r.NeighbourHours != nil {
				all = append(all, posted{s.Name, r.Dir, r.NeighbourHours})
			}
		}
	}
	b.WriteString("\n## The hour of the other databases' load\n\n" +
		"A shared run carries the load of one calibrated hour of the other databases. It counts only where the hour taken again had less than a fifth more work: the busiest in production " +
		"as of its replay's start, in a window that a release may shorten, with the calibration at most 7 days old. The first reading, just before the run's Job was made, decided whether it was made. " +
		"Where the hour taken again had a fifth less work or even less, the run carried the heavier load: a pass counts unless, by arithmetic, the CPU would miss a limit with that hour, and a miss is undecided; " +
		"INFRA-7170's architect decides both. The hours are compared by the sum of the databases' work, so an hour with less work can hold more of one database's.\n\n" +
		"| Shape | Run | Reading | As of | Window from | Whole hours | Hour taken again | Its work, s | Calibrated hour | Its work, s | Ratio | Busiest hour of the 7 days | Its work, s | Calibration's age | Holds |\n" +
		"| --- | --- | --- | --- | --- | ---: | --- | ---: | --- | ---: | ---: | --- | ---: | --- | --- |\n")
	for _, p := range all {
		for _, reading := range []struct {
			what string
			f    *neighbourHoursFile
		}{{"before its Job", p.Gate}, {"at its replay's start", p.Record}} {
			if reading.f == nil {
				fmt.Fprintf(b, "| %s | %s | %s | none | - | - | - | - | - | - | - | - | - | - | - |\n", p.name, p.dir, reading.what)
				continue
			}
			f := *reading.f
			cells := func(h *neighbourHour) (string, string) {
				if h == nil {
					return "none whole", "-"
				}
				return stampUTC(h.Start), fmt.Sprintf("%.1f", h.WorkS)
			}
			again, work := cells(f.Busiest)
			var busiest *neighbourHour
			if i := busiestOfTheWeek(f.Hours); i >= 0 {
				busiest = &f.Hours[i]
			}
			week, weekWork := cells(busiest)
			holds := "yes"
			switch {
			case !f.Holds:
				holds = "**no**: " + f.Why
			case f.Heavier:
				holds = "yes, as the heavier load"
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %d | %s | %s | %s | %.1f | %.3f | %s | %s | %s | %s |\n", p.name, p.dir, reading.what, stampUTC(f.At), stampUTC(f.WindowStart), f.WholeHours,
				again, work, stampUTC(f.Calibrated.Start), f.Calibrated.WorkS, f.Ratio, week, weekWork, time.Duration(f.AgeS*float64(time.Second)).Round(time.Minute), holds)
		}
	}
	for _, p := range all {
		if p.Record == nil {
			continue
		}
		fmt.Fprintf(b, "\n### %s, %s: the hours before its replay\n\n", p.name, p.dir)
		if p.GapS != nil {
			fmt.Fprintf(b, "The replay started %s after the first reading. ", time.Duration(*p.GapS*float64(time.Second)))
		}
		writeNeighbourHours(b, *p.Record)
		writeNeighbourHoursCPU(b, *p.Record, p.CPU)
	}
}

func writeNeighbourHours(b *strings.Builder, f neighbourHoursFile) {
	fmt.Fprintf(b, "The window starts at %s: %s.\n\n", stampUTC(f.WindowStart), f.WindowWhy)
	for _, r := range f.Releases {
		fmt.Fprintf(b, "- Release %s, fully in production at %s, changed the work by %+.1f%%. Its effect: %s.\n", r.What, stampUTC(r.At), 100*r.Share, r.Effect)
	}
	b.WriteString("\nThe other databases' work in each hour (UTC), in seconds. An hour in brackets is outside the window; one with a question mark is incomplete and not ranked.\n\n| Day |")
	for h := range 24 {
		fmt.Fprintf(b, " %02d |", h)
	}
	b.WriteString("\n| --- |" + strings.Repeat(" ---: |", 24) + "\n")
	days := map[string]*[24]string{}
	for _, h := range f.Hours {
		day := h.Start.UTC().Format(time.DateOnly)
		if days[day] == nil {
			days[day] = &[24]string{}
		}
		cell := fmt.Sprintf("%.0f", h.WorkS)
		if h.Incomplete != "" {
			cell += "?"
		}
		if !h.InWindow {
			cell = "(" + cell + ")"
		}
		days[day][h.Start.UTC().Hour()] = cell
	}
	for _, day := range sortedKeys(days) {
		fmt.Fprintf(b, "| %s | %s |\n", day, strings.Join(days[day][:], " | "))
	}
	for _, h := range f.Hours {
		if h.Incomplete != "" {
			fmt.Fprintf(b, "\n%s is not counted: %s.\n", stampUTC(h.Start), h.Incomplete)
		}
	}
}

func writeNeighbourHoursCPU(b *strings.Builder, f neighbourHoursFile, run *shapeNeighbourHoursCPU) {
	c := f.CPU
	if c == nil {
		return
	}
	const decides = " **These differ, so the architect decides, not this rule.**"
	where := "in the window"
	if !c.Hour.InWindow {
		where = "outside the window"
	}
	fewest := func(vcpus int) string {
		if vcpus == 0 {
			return "no tier holds it"
		}
		return fmt.Sprintf("%d vCPUs are the fewest that hold it", vcpus)
	}
	fmt.Fprintf(b, "\nBy arithmetic, with the busiest hour of all 7 days, %s, %s:\n\n", c.Hour, where)
	fmt.Fprintf(b, "- The other databases take %.2f CPU seconds a second in their p95 minute and %.2f in their highest at %g times: %s. The calibrated hour's target is %.2f and %.2f: %s.",
		c.P95, c.Peak, c.Multiple, fewest(c.FewestVCPUs), c.CalibratedP95, c.CalibratedPeak, fewest(c.CalibratedFewestVCPUs))
	if c.TierHolds != nil {
		fmt.Fprintf(b, " Their own instance's tier, %d vCPUs, would hold the busiest hour: %t.", c.TierVCPUs, *c.TierHolds)
		if !*c.TierHolds {
			b.WriteString(decides)
		}
	}
	b.WriteString("\n")
	if run == nil {
		b.WriteString("- The run's own instance: not worked out, since " + neighbourCPUFileName + " is not there.\n")
		return
	}
	fmt.Fprintf(b, "- The run's own instance, %d vCPUs, ran at %.3f in its p95 minute and %.3f in its highest; it would run at %.3f and %.3f, against %.2f and %.2f.",
		run.VCPUs, run.P95, run.Max, run.BusiestP95, run.BusiestMax, cpuP95Limit, cpuMaxLimit)
	if run.Differs {
		b.WriteString(decides)
	}
	b.WriteString("\n")
}
