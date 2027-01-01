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

const blocksRowsShown = 20

// shapeBlocksRead is what each table, index and statement of a run read from outside shared_buffers, beside what the
// whole instance read from its disk in the same window and the time that PostgreSQL waited for its reads.
type shapeBlocksRead struct {
	pgBlocksRead
	InstanceDiskBytes *float64 `json:"instance_disk_bytes,omitempty"`
	ReadWaitMs        *float64 `json:"read_wait_ms,omitempty"`
}

func shapeBlocksReadOf(rep report) *shapeBlocksRead {
	b := &shapeBlocksRead{}
	if rep.Readings == nil || rep.Readings.BlocksRead == nil {
		b.Unread = reportFile + " holds no blocks read"
		b.StatementsUnread = b.Unread
	} else {
		b.pgBlocksRead = *rep.Readings.BlocksRead
	}
	if rep.Readings != nil {
		for _, s := range rep.Readings.Series {
			if s.ID == measureDiskReadBytes {
				b.InstanceDiskBytes = new(0.0)
				for _, p := range s.Points {
					*b.InstanceDiskBytes += p.Value * cloudsqlAlignment.Seconds()
				}
			}
		}
	}
	for _, m := range rep.Measures {
		if m.ID == measureDBIOReadTime {
			b.ReadWaitMs = m.Value
		}
	}
	return b
}

// blocksLine is one line of a run's table of blocks: one part of a table, or the same part of all its partitions.
type blocksLine struct {
	table, part      string
	added            bool
	n                int
	read, hits, size int64
	unread           int
	why              string
}

func (l *blocksLine) add(r relationBlocks) {
	l.n++
	l.read, l.hits, l.size = l.read+r.ReadBytes, l.hits+r.Hits, l.size+r.SizeBytes
	if r.Unread != "" {
		l.unread, l.why = l.unread+1, r.Unread
	}
}

func (l *blocksLine) write(b *strings.Builder) {
	part, note := l.part, "-"
	if l.added {
		part = fmt.Sprintf("%d %s", l.n, l.part)
	}
	if l.unread > 0 {
		note = fmt.Sprintf("%d not read: %s", l.unread, l.why)
	}
	fmt.Fprintf(b, "| %s | %s | %.1f | %d | %.0f | %s |\n", l.table, part, float64(l.read)/mibBytes, l.hits, float64(l.size)/mibBytes, note)
}

func blocksLineOf(r relationBlocks) *blocksLine {
	l := &blocksLine{table: r.Table, part: r.Part}
	if r.Part == blocksPartIndex {
		l.part = fmt.Sprintf("index %s (%s)", r.Index, r.Method)
	}
	l.add(r)
	return l
}

func writeBlocksOf(b *strings.Builder, table string, relations []relationBlocks) {
	var lines []*blocksLine
	byPart := map[string]*blocksLine{}
	for _, r := range relations {
		switch {
		case r.root() != table:
		case r.Of == "":
			lines = append(lines, blocksLineOf(r))
		default:
			part := map[string]string{blocksPartTable: "partitions", blocksPartLongTexts: "partitions' long texts", blocksPartIndex: r.Method + " indexes"}[r.Part]
			if byPart[part] == nil {
				byPart[part] = &blocksLine{table: table, part: part, added: true}
				lines = append(lines, byPart[part])
			}
			byPart[part].add(r)
		}
	}
	for _, l := range lines {
		l.write(b)
	}
	if len(lines) == 0 {
		fmt.Fprintf(b, "| %s | - | - | - | - | the reading names no such table |\n", table)
	}
}

func writeShapeBlocksRead(b *strings.Builder, sum shapesSummary) {
	const head = "| Table | Part | MiB read | Blocks found in shared_buffers | Size, MiB | Note |\n| --- | --- | ---: | ---: | ---: | --- |\n"
	b.WriteString("\n## Blocks that each table, index and statement read\n\n" +
		"A block that was read came from outside PostgreSQL's own memory (shared_buffers). Linux's cache may have held it, so it is no proof of a read from the disk. " +
		"The tables hold the Dispatch database alone, and the reads of every process in it, autovacuum's too. It changes no verdict.\n\n" +
		"A block from Linux's cache takes some hundredths of a millisecond, and one from the disk several tenths or more, so the mean time of one block says which statements really went to the disk. " +
		"PostgreSQL 18 asks for many blocks at once and counts only the time that it waited, so a low mean does not rule the disk out.\n")
	for _, named := range sum.everyRun() {
		r := named.run.BlocksRead
		if r == nil {
			continue
		}
		fmt.Fprintf(b, "\n### %s, %s: blocks read\n\n", named.name, named.run.Dir)
		disk, wait := "Google's reading of the instance's disk is not there", "PostgreSQL's time for its reads is not there"
		if r.InstanceDiskBytes != nil {
			disk = fmt.Sprintf("By Google, the whole instance read %.0f MiB from its disk", *r.InstanceDiskBytes/mibBytes)
		}
		if r.ReadWaitMs != nil {
			wait = fmt.Sprintf("by pg_stat_io, PostgreSQL waited %.0f s for its reads, all its processes added up", *r.ReadWaitMs/1000)
		}
		fmt.Fprintf(b, "In the same window: %s; %s.\n\n", disk, wait)
		if r.Unread != "" {
			fmt.Fprintf(b, "Tables and indexes not read: %s.\n", r.Unread)
		} else {
			fmt.Fprintf(b, "The %d that read the most:\n\n%s", blocksRowsShown, head)
			for _, rel := range r.Relations[:min(len(r.Relations), blocksRowsShown)] {
				if rel.ReadBytes > 0 {
					blocksLineOf(rel).write(b)
				}
			}
			fmt.Fprintf(b, "\nAlways shown, with a partitioned table's parts added up:\n\n%s", head)
			for _, table := range blocksTables {
				writeBlocksOf(b, table, r.Relations)
			}
		}
		if r.StatementsUnread != "" {
			fmt.Fprintf(b, "\nStatements not read: %s.\n", r.StatementsUnread)
			continue
		}
		fmt.Fprintf(b, "\nThe %d statements that read the most blocks:\n\n| queryid | Statement | Calls | Blocks read | Mean time of one block, ms |\n| --- | --- | ---: | ---: | ---: |\n", pgTopBlocksStatements)
		for _, s := range r.Statements {
			each := "-"
			if s.MsEachBlock != nil {
				each = fmt.Sprintf("%.3f", *s.MsEachBlock)
			}
			fmt.Fprintf(b, "| %d | %s | %d | %d | %s |\n", s.QueryID, cmp.Or(s.Name, "-"), s.Calls, s.BlocksRead, each)
		}
		if r.StatementsPartial {
			b.WriteString("\nPostgreSQL dropped statements from its list in the window, so one that read many blocks may be missing.\n")
		}
	}
}
