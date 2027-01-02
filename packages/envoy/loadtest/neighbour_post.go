package main

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const neighbourPostStatementsATable = 4

func renderNeighbourComparison(run neighbourFile, f neighbourCPUFile) string {
	var md markdown
	first, n := run.StartMinute, neighbourWindowMinutes(run.StartMinute, run.Minutes)
	md.line("# The neighbour load beside production's figures\n")
	md.line("Profile %s: minutes %d to %d of the replayed hour from %s for %g times production's work, measured from %s to %s on an instance of %d vCPUs. "+
		"A database's CPU is its share of the instance's work times the instance's CPU, its share from %s.",
		run.ProfileSHA256, first, first+n-1, run.Hour.Format(time.RFC3339), run.Multiple, run.WindowStart.Format(time.RFC3339), run.WindowEnd.Format(time.RFC3339), f.VCPUs, f.ShareSource)
	md.line("Each series is read in full clock minutes: a sample that covers parts of two minutes is shared out between them by time.")
	renderNeighbourCalls(&md, run)
	renderNeighbourSetting(&md, run)
	renderNeighbourLoad(&md, run)
	renderNeighbourSentBytes(&md, f)
	renderNeighbourCalibration(&md, f)
	renderNeighbourWorkCost(&md, f)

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

func renderNeighbourCalls(md *markdown, run neighbourFile) {
	first, n := run.StartMinute, neighbourWindowMinutes(run.StartMinute, run.Minutes)
	md.line("\n## Calls and transactions\n")
	md.line("Production's records count more calls than they name statements of. The load sends those too, as many as production counts as utility calls as the start and the end of a transaction and the rest as reads of one row by its key. "+
		"What they read in production, and how they are grouped, is an assumption. "+
		"Each other statement of the load is a transaction of its own, so a database can have more transactions than production's. Each figure is a mean second of %s.\n", neighbourWindowSpan(run.StartMinute, run.Minutes))
	x := fmt.Sprintf("x%g", run.Multiple)
	md.header("Database", "Production's calls "+x, "Sent", "Of them unnamed", "Production's transactions "+x, "Sent")
	for _, d := range run.Databases {
		var calls, transactions, sent, unnamed, sentTransactions float64
		for m := first; m < first+n; m++ {
			calls, transactions = calls+d.CallsTarget[m], transactions+d.TransactionsTarget[m]
			for _, s := range d.Statements {
				sent += float64(s.Sent[m])
				if s.Transactions == nil {
					sentTransactions += float64(s.Sent[m])
				} else {
					unnamed += float64(s.Sent[m])
					sentTransactions += float64(s.Transactions[m])
				}
			}
		}
		mean := func(v float64) string { return fmt.Sprintf("%.1f", v/float64(60*n)) }
		md.row(d.Name, mean(calls), mean(sent), mean(unnamed), mean(transactions), mean(sentTransactions))
	}
}

func renderNeighbourSentBytes(md *markdown, f neighbourCPUFile) {
	if f.SentBytes == nil {
		md.line("\nCloud Monitoring holds no bytes that the instance sent in this window.")
		return
	}
	var gbits []string
	for m := f.StartMinute; m < f.StartMinute+neighbourWindowMinutes(f.StartMinute, f.Minutes); m++ {
		gbits = append(gbits, fmt.Sprintf("%.1f", f.SentBytes[m]*8/1e9))
	}
	md.line("\nThe instance sent, in Gbit/s, by minute from minute %d: %s.", f.StartMinute, strings.Join(gbits, " "))
}

func renderNeighbourLoad(md *markdown, run neighbourFile) {
	if len(run.SendingSessions) == 0 {
		return
	}
	md.line("\n## What the load did to the server\n")
	var sending []string
	for m := run.StartMinute; m < run.StartMinute+neighbourWindowMinutes(run.StartMinute, run.Minutes); m++ {
		if n := run.SendingSessions[m]; n != nil {
			sending = append(sending, fmt.Sprintf("%.1f", *n))
		} else {
			sending = append(sending, "not read")
		}
	}
	md.line("Sessions that waited for their client to take their rows (`ClientWrite`), by minute from minute %d: %s.", run.StartMinute, strings.Join(sending, " "))
	if len(run.ServerSpeed) > 0 {
		md.line("\nOne fixed computation over no table, on one connection:\n")
		md.header("When", "Seconds")
		for _, s := range run.ServerSpeed {
			when := "before the load"
			if s.Minute != nil {
				when = fmt.Sprintf("minute %d", *s.Minute)
			}
			md.row(when, fmt.Sprintf("%.3f", s.Seconds))
		}
	}
	if run.LoadNote != "" {
		md.line("\nSome of these readings failed: %s.", mdCell(run.LoadNote))
	}
}

func renderNeighbourSetting(md *markdown, run neighbourFile) {
	s := run.Setting
	if s == nil {
		return
	}
	md.line("\n## The reads of each minute\n")
	md.line("The reads of each database were set for each minute from what each statement cost in earlier trials, so that the database is forecast to cost %.0f%% more than %g times its own share of production's CPU there. They are the same in every run of this profile. Its writes run at %g times production's. "+
		"Up to %g times production's calls, a read sends its rows as production's does. Above that, a read of more than %d kB of rows does its whole work on the server and sends none, unless an explain of it touches over %.0f%% more or fewer blocks, for which it is sent as production's too. So the reads run at another number of calls than %g times production's.\n",
		100*(s.Aim-1), run.Multiple, run.Multiple, run.Multiple, neighbourSerializeRowBytes>>10, 100*neighbourSerializeBlocksApart, run.Multiple)
	md.header("Trial", "Of the profile", "Minutes in memory", "CPU, s/s", "Load, s/s", "CPU seconds for a second of load")
	for _, t := range s.Trials {
		var cpu, load float64
		for _, r := range t.Readings {
			cpu, load = cpu+r.CPU/float64(len(t.Readings)), load+r.Load/float64(len(t.Readings))
		}
		md.row(fmt.Sprintf("%s (sha256 %s)", t.File, t.SHA256), t.ProfileSHA256, neighbourWindowSpan(t.Readings[0].Minute, len(t.Readings)), fmt.Sprintf("%.2f", cpu), fmt.Sprintf("%.2f", load), fmt.Sprintf("%.3f", ratio(cpu, load)))
	}
	md.line("")
	md.header("The load with", "Forecast")
	md.row("the reads of this run", s.Forecast.String())
	md.row(fmt.Sprintf("%g times production's calls alone", run.Multiple), s.TenTimesCalls.String())
	md.row(fmt.Sprintf("%g times production's work", run.Multiple), s.TenTimesWork.String())
	if s.RanForecast != nil {
		md.row("the reads that the newest trial ran, which these replace", s.RanForecast.String())
	}
	md.line("\nThe work of every database together is %.2f times %g times production's, at most %g.\n", s.WorkOfProduction, run.Multiple, neighbourWorkMost)
	md.line("Production's own statements in the records do not cover all of a database's work, so its mix is scaled up to the whole of it. The next two figures of its reads are over that mix, so they are lower than over the calls that the records name.\n")
	md.header("Database", "Share of production's work", "What its reads cost, times that of production's", "Their calls, times production's", "In a minute", "Its CPU by the forecast, of its own target", "Blocks a call, of production's")
	for _, d := range s.Databases {
		most, _ := d.Minutes.peak()
		blocks := "-"
		if d.Blocks != nil {
			blocks = fmt.Sprintf("%.3f", d.Blocks.OfProduction)
		}
		md.row(d.Name, neighbourPercent(d.WorkShare), fmt.Sprintf("%.2f", d.ReadsCost), fmt.Sprintf("%.2f", d.ReadsCalls), fmt.Sprintf("%.2f to %.2f", slices.Min(d.Minutes[:]), most), fmt.Sprintf("%.3f of %.3f s/s", d.CPUOfTarget, d.TargetSPerS), blocks)
	}
	if len(s.NoTrial) > 0 {
		md.line("\nNo trial timed these statements, so the forecast counts nothing for them. Each keeps %g times production's calls where it runs, and one that does not run on the schema sends none: %s.", run.Multiple, mdCell(strings.Join(s.NoTrial, "; ")))
	}
	for _, b := range s.Beyond {
		md.line("\nBeyond a limit of the setting: %s.", mdCell(b.String()))
	}
}

func renderNeighbourWorkCost(md *markdown, f neighbourCPUFile) {
	md.line("\n## CPU for each second of work\n")
	md.line("Work is execution − I/O − lock time over %s. Production's CPU for each second of work is known for its whole instance alone, Dispatch's work included, so the target gives every database that same figure in each minute.\n", neighbourWindowSpan(f.StartMinute, f.Minutes))
	md.header("Group or database", "CPU, s/s", "Of its own target", "Work, s/s", "Of its target", "CPU seconds for each second of work", "By the target")
	row := func(name string, cpu, target neighbourMinutes, c neighbourWorkCost) {
		n := float64(neighbourWindowMinutes(f.StartMinute, f.Minutes))
		md.row(name, fmt.Sprintf("%.3f", cpu.sum()/n), fmt.Sprintf("%.3f", ratio(cpu.sum(), target.sum())), fmt.Sprintf("%.3f", c.Work), fmt.Sprintf("%.3f", c.WorkOfTarget), fmt.Sprintf("%.3f", c.CPUPerWork), fmt.Sprintf("%.3f", c.TargetPerWork))
	}
	of := func(target neighbourMinutes) (window neighbourMinutes) {
		for m := f.StartMinute; m < f.StartMinute+neighbourWindowMinutes(f.StartMinute, f.Minutes); m++ {
			window[m] = target[m]
		}
		return window
	}
	for _, g := range f.Groups {
		row("group "+g.Name, g.CPU, of(g.CPUTarget), g.neighbourWorkCost)
	}
	for _, d := range f.Databases {
		row(d.Name, d.CPU, of(d.CPUTarget), d.neighbourWorkCost)
	}
}

func renderNeighbourCalibration(md *markdown, f neighbourCPUFile) {
	md.line("\n## The calibration\n")
	span := neighbourWindowSpan(f.StartMinute, f.Minutes)
	meets := "no"
	if f.Meets {
		meets = "yes"
	}
	md.line("Meets: %s. The CPU of every neighbour database together reaches at least its target and at most %.0f%% above it over %s, in the minute the target is at its p95 and in the minute the target is highest, each beside the target in that minute, and each database's blocks for each call come within %.0f%% of production's, but for one that runs another's statements. "+
		"Each group's CPU, and all block accesses, are posted beside their targets and not judged.\n",
		meets, 100*neighbourCPUTolerance, span, 100*neighbourBlockTolerance)
	if len(f.SQLProxies) > 0 {
		md.line("Auth Proxy void: %t. A proxy must stay below 90%% of its CPU limit at p95 over whole minutes.\n", f.Void)
		for _, line := range sqlProxyVoidMeasures(f.SQLProxies) {
			md.line("- %s: %s. %s", mdCell(line.ID), line.State, mdCell(line.Reason))
		}
		md.line("")
	}
	for _, miss := range f.Misses {
		md.line("- %s", mdCell(miss))
	}
	if len(f.Misses) > 0 {
		md.line("")
	}
	if len(f.NeedsRuling) > 0 {
		md.line("INFRA-7170's architect decides before a run uses this load:\n")
		for _, r := range f.NeedsRuling {
			md.line("- %s", mdCell(r))
		}
		md.line("")
	}
	held := func(of float64, within bool) string {
		switch {
		case f.isTrial() || len(f.Only) > 0:
			return fmt.Sprintf("%.3f", of)
		case within:
			return fmt.Sprintf("%.3f (holds)", of)
		}
		return fmt.Sprintf("%.3f (misses)", of)
	}
	minute := func(m int, at, replayed time.Time) string {
		return fmt.Sprintf("%d: %s (replayed %s)", m, at.Format(time.RFC3339), replayed.Format(time.RFC3339))
	}
	md.header("Databases", "CPU over "+span+", of its target", "Target's p95 minute", "CPU there, of the target", "Target's highest minute", "CPU there, of the target",
		"Block accesses over "+span+", of their target")
	row := func(g neighbourCPUGroup, of func(v float64, within bool) string) {
		md.row(g.Name, of(g.CPUHourOfTarget, g.CPUHourWithin),
			minute(g.CPUP95Minute, g.CPUP95MinuteAt, g.CPUP95ReplayedAt), of(g.CPUP95OfTarget, g.CPUP95Within),
			minute(g.CPUPeakMinute, g.CPUPeakMinuteAt, g.CPUPeakReplayedAt), of(g.CPUPeakOfTarget, g.CPUPeakWithin),
			fmt.Sprintf("%.3f", g.BlocksHourOfTarget))
	}
	row(f.Load, held)
	for _, g := range f.Groups {
		row(g, func(v float64, _ bool) string { return fmt.Sprintf("%.3f", v) })
	}

	md.line("\nEach database's blocks for each call of its reads, ours and production's, each statement weighted in both by the calls this run sent of it; the last column is the share of the work of its reads whose blocks are not known, which both leave out.\n")
	md.header("Database", "Blocks a call", "Production's", "Of production's", "Its last 15 minutes of its first", "Work left out", fmt.Sprintf("All its block accesses, of %g times production's", f.Multiple))
	var notJudged []string
	for _, d := range f.Databases {
		b := d.CallBlocks
		if b == nil {
			continue
		}
		of := held(b.OfProduction, b.Within)
		if b.NotJudged != "" {
			of = fmt.Sprintf("%.3f (not judged)", b.OfProduction)
			production := "production's mean was not given"
			if b.Stat != nil {
				production = fmt.Sprintf("production's %.1f (pg_stat_statements at %s, %s)", b.Stat.MeanBlocks, b.Stat.ReadAt.Format(time.RFC3339), b.Stat.Source)
			}
			notJudged = append(notJudged, fmt.Sprintf("%s is not judged: %s. Over every statement it sent, its writes too, a call touched %.1f blocks; %s.", d.Name, b.NotJudged, b.AllPerCall, production))
		}
		var accesses, target float64
		for m := range d.Disk {
			accesses += d.Disk[m] + d.BufferCache[m]
			target += d.DiskTarget[m] + d.BufferCacheTarget[m]
		}
		drift := "-"
		if b.Drift > 0 {
			drift = fmt.Sprintf("%.3f", b.Drift)
		}
		md.row(d.Name, fmt.Sprintf("%.1f", b.Run), fmt.Sprintf("%.1f", b.Production), of, drift, neighbourPercent(b.LeftOutWorkShare), fmt.Sprintf("%.3f", ratio(accesses, target)))
	}
	for _, line := range notJudged {
		md.line("\n%s", mdCell(line))
	}
}

func renderNeighbourDatabase(md *markdown, run neighbourFile, d neighbourDatabaseRun, reading neighbourCPUDatabase) {
	x := fmt.Sprintf("×%g", run.Multiple)
	first, n := run.StartMinute, neighbourWindowMinutes(run.StartMinute, run.Minutes)
	span := neighbourWindowSpan(first, n)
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
	md.line("A table that took fewer than %d updates and deletes for each of its rows is made to its size by the width of its rows, every other by dead space among them.\n", neighbourWideChurn)
	md.header("Relation", "Kind", "Measured bytes", "Run bytes", "Rows", "Updates and deletes a row")
	for _, r := range d.Relations {
		got := "-"
		if r.RunBytes != nil {
			got = fmt.Sprint(*r.RunBytes)
		}
		rows, churn := "-", "-"
		if r.Rows > 0 {
			rows, churn = fmt.Sprint(r.Rows), fmt.Sprintf("%.1f", r.Churn)
		}
		md.row(mdCell(r.Name), r.Kind, fmt.Sprint(r.ProductionBytes), got, rows, churn)
	}

	short := false
	for _, s := range d.Statements {
		if s.Tuples == nil || s.TuplesWritten == nil {
			continue
		}
		var asked, written int64
		for m := first; m < first+n; m++ {
			asked, written = asked+s.Tuples[m], written+s.TuplesWritten[m]
		}
		if float64(written) >= neighbourWriteFloor*float64(asked) {
			continue
		}
		if !short {
			md.line("\n### Writes under %.0f%% of the tuples they asked for\n", 100*neighbourWriteFloor)
			md.header("Write", "Tuples asked for", "Tuples written", "Share of its operation's tuples")
			short = true
		}
		md.row(mdCell(s.Hash), fmt.Sprint(asked), fmt.Sprint(written), neighbourPercent(s.Share))
	}

	md.line("\n### Each minute\n")
	md.line("CPU in CPU seconds a second and blocks a second, each beside its target; each write operation's statements and tuples, every table's together, beside production's %s. "+
		"Synthetic statements are additional calls planned only where that operation has tuples and no measured statements.\n", x)
	header := []string{"Minute", "Factor", "CPU", "CPU target", "Disk", "Disk target", "Buffer cache", "Buffer cache target"}
	for _, w := range d.Writes {
		header = append(header, w.Operation+" statements "+x, w.Operation+" synthetic statements", w.Operation+" sent", w.Operation+" tuples "+x, w.Operation+" tuples written")
	}
	md.header(header...)
	for m := first; m < first+n; m++ {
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
		for m := first; m < first+n; m++ {
			tuples := w.ProductionTuples[m]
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
	md.line("Each statement's calls in each minute, those the profile schedules (production's %s scaled to its database's work, times the reads' factor where the profile carries one) beside those sent that returned, and its mean time a call, production's beside %s, in ms.\n", x, runMean)
	var added float64
	for _, s := range statements {
		added += s.AddedCalls.sum()
	}
	if added > 0 {
		md.line("Of the calls sent, %.0f are above production's own and ran inside an explain: the server read and wrote their rows and sent none. Their time and blocks are from the explains' answers, since pg_stat_statements counts no such read.\n", added)
	}
	md.header("Statement", "Hash", "Origin", "Share of the mix's work", "Calls over "+span, "Sent over "+span, "Blocks a call", "Production's", "Text")
	for i, s := range statements {
		var sent int64
		var calls float64
		for m := first; m < first+n; m++ {
			sent += s.Sent[m]
			calls += s.ProfileCalls[m]
		}
		md.row(fmt.Sprintf("S%d", i+1), mdCell(s.Hash), mdCell(s.Origin), neighbourPercent(s.Share), fmt.Sprintf("%.0f", calls), fmt.Sprint(sent), blocksCell(s.touchedMean()), blocksCell(s.ProductionBlocks), mdCell(truncText(s.Text, 200)))
	}
	for start := 0; start < len(statements); start += neighbourPostStatementsATable {
		part := statements[start:min(start+neighbourPostStatementsATable, len(statements))]
		header := []string{"Minute"}
		for i := range part {
			n := fmt.Sprintf("S%d", start+i+1)
			header = append(header, n+" calls", n+" sent", n+" ms", n+" run ms")
		}
		md.line("")
		md.header(header...)
		for m := first; m < first+n; m++ {
			cells := []string{fmt.Sprint(m)}
			for _, s := range part {
				mean := s.RunMeanMs[m]
				if run.ServerStatements && s.ServerCalls != nil && s.ServerMeanMs != nil {
					_, both := s.answered()
					mean = both[m]
				}
				cells = append(cells, fmt.Sprintf("%.0f", s.ProfileCalls[m]), fmt.Sprint(s.Sent[m]), fmt.Sprintf("%.3f", s.ProductionMeanMs[m]), fmt.Sprintf("%.3f", mean))
			}
			md.row(cells...)
		}
	}
}

func neighbourPercent(share float64) string { return fmt.Sprintf("%.1f%%", 100*share) }

func blocksCell(blocks float64) string {
	if blocks == 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f", blocks)
}
