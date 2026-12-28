package main

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"
)

// shapeDiskReads is a shared run's disk reads in each measured minute with the reads the neighbour databases
// left out: a load whose tables lie in memory reads less than its target, and the disk's limit is on the whole.
// It gates nothing. A block the neighbours did not read counts as one operation, the most it can take.
type shapeDiskReads struct {
	Unread         string                 `json:"unread,omitempty"`
	LimitIOPS      float64                `json:"limit_iops,omitempty"`
	LimitBytesPerS float64                `json:"limit_bytes_per_s,omitempty"`
	MinutesOver    int                    `json:"minutes_over"`
	Minutes        []shapeDiskReadsMinute `json:"minutes,omitempty"`
}

type shapeDiskReadsMinute struct {
	Minute           time.Time `json:"minute"`
	ReadIOPS         float64   `json:"read_iops"`
	ReadBytesPerS    float64   `json:"read_bytes_per_s"`
	NeighboursPerS   float64   `json:"neighbours_blocks_per_s"`
	NeighboursTarget float64   `json:"neighbours_blocks_target_per_s"`
	WithMissingIOPS  float64   `json:"with_missing_iops"`
	WithMissingBytes float64   `json:"with_missing_bytes_per_s"`
	IOPSOfLimit      float64   `json:"iops_of_limit"`
	BytesPerSOfLimit float64   `json:"bytes_per_s_of_limit"`
}

func (m shapeDiskReadsMinute) ofLimit() float64 { return max(m.IOPSOfLimit, m.BytesPerSOfLimit) }

func shapeDiskReadsOf(r *reportReadings, n neighbourCPUFile) *shapeDiskReads {
	if r == nil {
		return &shapeDiskReads{Unread: reportFile + " holds no readings"}
	}
	d := &shapeDiskReads{LimitIOPS: r.DiskLimits.ReadIOPS, LimitBytesPerS: r.DiskLimits.ReadMiBps * mibBytes}
	if d.LimitIOPS <= 0 || d.LimitBytesPerS <= 0 {
		d.Unread = reportFile + " holds no limit of the disk's read operations and bytes"
		return d
	}
	byMinute := func(id string) map[time.Time]float64 {
		at := map[time.Time]float64{}
		for _, s := range r.Series {
			if s.ID == id {
				for _, p := range s.Points {
					at[p.At.Add(-cloudsqlAlignment).UTC().Truncate(time.Minute)] = p.Value
				}
			}
		}
		return at
	}
	operations, bytes := byMinute(measureDiskReadIOPS), byMinute(measureDiskReadBytes)
	for i := range neighbourWindowMinutes(n.StartMinute, n.Minutes) {
		m := shapeDiskReadsMinute{Minute: n.WindowStart.UTC().Truncate(time.Minute).Add(time.Duration(i) * time.Minute),
			NeighboursPerS: n.Load.Disk[n.StartMinute+i], NeighboursTarget: n.Load.DiskTarget[n.StartMinute+i]}
		var haveOperations, haveBytes bool
		m.ReadIOPS, haveOperations = operations[m.Minute]
		m.ReadBytesPerS, haveBytes = bytes[m.Minute]
		if !haveOperations || !haveBytes {
			continue
		}
		missing := max(0, m.NeighboursTarget-m.NeighboursPerS)
		m.WithMissingIOPS, m.WithMissingBytes = m.ReadIOPS+missing, m.ReadBytesPerS+missing*prewarmBlockBytes
		m.IOPSOfLimit, m.BytesPerSOfLimit = m.WithMissingIOPS/d.LimitIOPS, m.WithMissingBytes/d.LimitBytesPerS
		if m.ofLimit() > 1 {
			d.MinutesOver++
		}
		d.Minutes = append(d.Minutes, m)
	}
	if len(d.Minutes) == 0 {
		d.Unread = fmt.Sprintf("no minute of the neighbour load's window holds the disk's reads (%s and %s)", measureDiskReadIOPS, measureDiskReadBytes)
	}
	return d
}

func writeShapeDiskReads(b *strings.Builder, shapes []shapeResult) {
	b.WriteString("\n## Disk reads with those the other databases left out\n\n" +
		"For each shared run, what its disk read in each minute plus what the other databases read below their target, a block they did not read counted as one operation, beside the disk's limits. It changes no verdict: a minute past a limit in a run that passes is the database owner's to read.\n\n" +
		"| Shape | Run | Minutes read | Minutes past a limit | Highest minute | Operations a second there, of the limit | MiB/s there, of the limit |\n| --- | --- | ---: | ---: | --- | --- | --- |\n")
	type posted struct {
		name, dir string
		*shapeDiskReads
	}
	var all []posted
	for _, s := range shapes {
		for _, r := range s.Runs {
			if r.DiskReads != nil {
				all = append(all, posted{s.Name, r.Dir, r.DiskReads})
			}
		}
	}
	of := func(value, limit, share float64) string {
		return fmt.Sprintf("%.0f of %.0f (%.2f)", value, limit, share)
	}
	for _, r := range all {
		if r.Unread != "" {
			fmt.Fprintf(b, "| %s | %s | 0 | - | %s | - | - |\n", r.name, r.dir, r.Unread)
			continue
		}
		top := slices.MaxFunc(r.Minutes, func(x, y shapeDiskReadsMinute) int { return cmp.Compare(x.ofLimit(), y.ofLimit()) })
		fmt.Fprintf(b, "| %s | %s | %d | %d | %s | %s | %s |\n", r.name, r.dir, len(r.Minutes), r.MinutesOver, top.Minute.Format(time.RFC3339),
			of(top.WithMissingIOPS, r.LimitIOPS, top.IOPSOfLimit), of(top.WithMissingBytes/mibBytes, r.LimitBytesPerS/mibBytes, top.BytesPerSOfLimit))
	}
	for _, r := range all {
		if r.Unread != "" {
			continue
		}
		fmt.Fprintf(b, "\n### %s, %s: disk reads by minute\n\n| Minute | Operations a second | With those left out | Of the limit | MiB/s | With those left out | Of the limit | Other databases' blocks a second, of target |\n| --- | ---: | ---: | ---: | ---: | ---: | ---: | --- |\n", r.name, r.dir)
		for _, m := range r.Minutes {
			fmt.Fprintf(b, "| %s | %.0f | %.0f | %.2f | %.1f | %.1f | %.2f | %.0f of %.0f |\n", m.Minute.Format("15:04"), m.ReadIOPS, m.WithMissingIOPS, m.IOPSOfLimit,
				m.ReadBytesPerS/mibBytes, m.WithMissingBytes/mibBytes, m.BytesPerSOfLimit, m.NeighboursPerS, m.NeighboursTarget)
		}
	}
}
