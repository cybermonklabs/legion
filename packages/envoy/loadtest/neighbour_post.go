package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// neighbourPostStatementsATable is how many of a database's statements one table of its minutes
// sets beside each other: each takes four columns, and a wider table is no longer read.
const neighbourPostStatementsATable = 4

// renderNeighbourComparison is the comparison neighbour-cpu writes beside its JSON, to post: the
// run's load, run, beside production's figures at the multiple, and what f read of the run's
// instance, its databases in run's order.
func renderNeighbourComparison(run neighbourFile, f neighbourCPUFile) string {
	var md markdown
	md.line("# The neighbour load beside production's figures\n")
	md.line("Profile %s: the replayed hour from %s at %g times production's figures, measured from %s to %s on an instance of %d vCPUs. "+
		"A database's CPU is its share of the instance's work times the instance's CPU, its share from %s.",
		run.ProfileSHA256, run.Hour.Format(time.RFC3339), run.Multiple, run.WindowStart.Format(time.RFC3339), run.WindowEnd.Format(time.RFC3339), f.VCPUs, f.ShareSource)
	md.line("Stored and live series assign each increment to the minute holding its interval's midpoint. " +
		"Query Insights' 60-second increments ending at :38 are assigned at :08 to the minute holding 38 of their 60 seconds; " +
		"the increment still includes 22 seconds of the preceding minute.")
	renderNeighbourCalibration(&md, f)

	md.line("\n## Work by source\n")
	md.line("Each source's share of every neighbour database's measured work (execution − I/O − lock time) at %g times.\n", run.Multiple)
	md.header("Source", "Share of the work", "Databases")
	for _, s := range f.Sources {
		md.row(s.Source, neighbourPercent(s.WorkShare), mdCell(strings.Join(s.Databases, ", ")))
	}

	for i, d := range run.Databases {
		var reading neighbourCPUDatabase
		if i < len(f.Databases) && f.Databases[i].Name == d.Name {
			reading = f.Databases[i]
		}
		renderNeighbourDatabase(&md, run, d, reading)
	}
	return md.String()
}

// renderNeighbourCalibration is the calibration's verdict: each group's CPU and block accesses
// beside its targets, and each miss.
func renderNeighbourCalibration(md *markdown, f neighbourCPUFile) {
	md.line("\n## The calibration\n")
	if f.WritesOnly {
		md.line("A run of the writes alone, judged against no target.\n")
	} else {
		meets := "no"
		if f.Meets {
			meets = "yes"
		}
		md.line("Meets: %s. Each group's CPU reaches at least its target and at most %.0f%% above it over the hour, in the minute its target is at its p95 and in the minute its target is highest, each beside the target in that minute; its block accesses come within %.0f%% of theirs over the hour.\n",
			meets, 100*neighbourCPUTolerance, 100*neighbourBlockTolerance)
	}
	for _, miss := range f.Misses {
		md.line("- %s", mdCell(miss))
	}
	if len(f.Misses) > 0 {
		md.line("")
	}
	held := func(of float64, within bool) string {
		if within {
			return fmt.Sprintf("%.3f (holds)", of)
		}
		return fmt.Sprintf("%.3f (misses)", of)
	}
	minute := func(m int, at, replayed time.Time) string {
		return fmt.Sprintf("%d: %s (replayed %s)", m, at.Format(time.RFC3339), replayed.Format(time.RFC3339))
	}
	md.header("Group", "CPU over the hour, of its target", "Target's p95 minute", "CPU there, of the target", "Target's highest minute", "CPU there, of the target",
		"Block accesses over the hour, of their target")
	for _, g := range f.Groups {
		md.row(g.Name, held(g.CPUHourOfTarget, g.CPUHourWithin),
			minute(g.CPUP95Minute, g.CPUP95MinuteAt, g.CPUP95ReplayedAt), held(g.CPUP95OfTarget, g.CPUP95Within),
			minute(g.CPUPeakMinute, g.CPUPeakMinuteAt, g.CPUPeakReplayedAt), held(g.CPUPeakOfTarget, g.CPUPeakWithin),
			held(g.BlocksHourOfTarget, g.BlocksHourWithin))
	}
}

// renderNeighbourDatabase is one database beside production's figures: its mix's source and the
// share of its work its own statements cover, its sizes, its minutes (factor, CPU and blocks
// beside their targets, each write operation beside production's), each tuple-only minute, and
// its statements' minutes.
func renderNeighbourDatabase(md *markdown, run neighbourFile, d neighbourDatabaseRun, reading neighbourCPUDatabase) {
	x := fmt.Sprintf("×%g", run.Multiple)
	md.line("\n## %s (%s)\n", d.Name, d.Group)
	md.line("Its mix: %s (%s); its own statements cover %s of its work. Its relations measure %d bytes; its test database, %s, holds %d.",
		d.Source, mdCell(d.SourceWhy), neighbourPercent(d.OwnMixWorkShare), d.ProductionBytes, d.TestDatabase, d.RunBytes)
	if len(d.NotRun) > 0 {
		md.line("%d of its statements do not run on its schema, %s of its work.", len(d.NotRun), neighbourPercent(d.NotRunShare))
	}
	if len(d.WritesNotRun) > 0 {
		md.line("%d of its tables' writes cannot be made.", len(d.WritesNotRun))
	}
	if len(d.Gaps) > 0 {
		md.line("Gaps: %s.", mdCell(strings.Join(d.Gaps, "; ")))
	}

	md.line("\n### Sizes\n")
	md.header("Relation", "Kind", "Measured bytes", "Run bytes")
	for _, r := range d.Relations {
		got := "-"
		if r.RunBytes != nil {
			got = fmt.Sprint(*r.RunBytes)
		}
		md.row(mdCell(r.Name), r.Kind, fmt.Sprint(r.ProductionBytes), got)
	}

	md.line("\n### Each minute\n")
	md.line("CPU in CPU seconds a second and blocks a second, each beside its target; each write operation's statements and tuples, every table's together, beside production's %s. "+
		"Synthetic statements are additional calls planned only where that operation has tuples and no measured statements.\n", x)
	header := []string{"Minute", "Factor", "CPU", "CPU target", "Disk", "Disk target", "Buffer cache", "Buffer cache target"}
	for _, w := range d.Writes {
		header = append(header, w.Operation+" statements "+x, w.Operation+" synthetic statements", w.Operation+" sent", w.Operation+" tuples "+x, w.Operation+" tuples written")
	}
	md.header(header...)
	for m := range 60 {
		factor := "-"
		if d.Factor != nil {
			factor = fmt.Sprintf("%.3f", d.Factor[m])
		}
		cells := []string{fmt.Sprint(m), factor, fmt.Sprintf("%.3f", reading.CPU[m]), fmt.Sprintf("%.3f", d.CPUTarget[m]),
			fmt.Sprintf("%.1f", reading.Disk[m]), fmt.Sprintf("%.1f", d.DiskTarget[m]), fmt.Sprintf("%.1f", reading.BufferCache[m]), fmt.Sprintf("%.1f", d.BufferCacheTarget[m])}
		for _, w := range d.Writes {
			cells = append(cells, fmt.Sprintf("%.0f", w.ProductionStatements[m]), fmt.Sprint(w.SyntheticStatements[m]),
				fmt.Sprint(w.Sent[m]), fmt.Sprintf("%.0f", w.ProductionTuples[m]), fmt.Sprint(w.TuplesWritten[m]))
		}
		md.row(cells...)
	}

	tupleOnly := false
	for _, w := range d.Writes {
		for m, tuples := range w.ProductionTuples {
			if w.ProductionStatements[m] != 0 || tuples <= 0 {
				continue
			}
			if !tupleOnly {
				md.line("\n### Tuples without measured statements\n")
				md.header("Minute", "Operation", "Production statements "+x, "Synthetic statements", "Tuples "+x, "Reason")
				tupleOnly = true
			}
			md.row(fmt.Sprint(m), w.Operation, fmt.Sprintf("%.0f", w.ProductionStatements[m]),
				fmt.Sprint(w.SyntheticStatements[m]), fmt.Sprintf("%.0f", tuples), neighbourTupleOnlyReason)
		}
	}

	statements := slices.DeleteFunc(slices.Clone(d.Statements), func(s neighbourStatementRun) bool { return s.Origin == neighbourOriginWrites })
	if len(statements) == 0 {
		return
	}
	md.line("\n### Statements\n")
	runMean := "the driver's"
	if run.ServerStatements {
		runMean = "the server's (pg_stat_statements)"
	}
	md.line("Each statement's calls in each minute, production's %s beside those sent that returned, and its mean time a call, production's beside %s, in ms.\n", x, runMean)
	md.header("Statement", "Hash", "Origin", "Share of the mix's work", "Calls "+x+" over the hour", "Sent over the hour", "Text")
	for i, s := range statements {
		var sent int64
		for _, n := range s.Sent {
			sent += n
		}
		md.row(fmt.Sprintf("S%d", i+1), mdCell(s.Hash), mdCell(s.Origin), neighbourPercent(s.Share), fmt.Sprintf("%.0f", s.ProductionCalls.sum()), fmt.Sprint(sent), mdCell(truncText(s.Text, 200)))
	}
	for start := 0; start < len(statements); start += neighbourPostStatementsATable {
		part := statements[start:min(start+neighbourPostStatementsATable, len(statements))]
		header := []string{"Minute"}
		for i := range part {
			n := fmt.Sprintf("S%d", start+i+1)
			header = append(header, n+" calls "+x, n+" sent", n+" ms", n+" run ms")
		}
		md.line("")
		md.header(header...)
		for m := range 60 {
			cells := []string{fmt.Sprint(m)}
			for _, s := range part {
				mean := s.RunMeanMs[m]
				if run.ServerStatements && s.ServerMeanMs != nil {
					mean = s.ServerMeanMs[m]
				}
				cells = append(cells, fmt.Sprintf("%.0f", s.ProductionCalls[m]), fmt.Sprint(s.Sent[m]), fmt.Sprintf("%.3f", s.ProductionMeanMs[m]), fmt.Sprintf("%.3f", mean))
			}
			md.row(cells...)
		}
	}
}

// neighbourPercent is a share as a percentage to a tenth.
func neighbourPercent(share float64) string { return fmt.Sprintf("%.1f%%", 100*share) }
