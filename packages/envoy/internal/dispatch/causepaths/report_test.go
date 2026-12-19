package causepaths

import (
	"strings"
	"testing"
	"time"
)

// span is the window the report tests judge, inside the hour, and the logs' observation of it.
var spanFrom, spanTo = hourStart.Add(10 * time.Minute), hourStart.Add(10*time.Minute + 30*time.Second)

// observedLog is pod-a's log, observed from 10 s before the span to its end, with what more adds.
func observedLog(more func(*logText)) *logText {
	var l logText
	l.observed("pa", spanFrom.Add(-10*time.Second), spanTo)
	if more != nil {
		more(&l)
	}
	return &l
}

func localReport(t *testing.T, l *logText, processes ...string) Report {
	t.Helper()
	run := judged(t, spanFrom, spanTo, processes, l.local("pod-a"))
	return Build(Input{From: spanFrom, To: spanTo, Local: true, Reader: run, Processes: enumeration(spanFrom, spanTo, processes...)})
}

// A process the rollout and lifecycle evidence names that the export holds nothing of is a gap
// the reader marks, and the report does not pass; the same export with that process unnamed
// passes.
func TestAMissingServingProcessMakesTheReportNonpassing(t *testing.T) {
	t.Parallel()
	l := observedLog(nil)
	missing := localReport(t, l, "pod-a", "pod-b")
	if missing.Verdict != Incomplete || !strings.Contains(strings.Join(missing.Reasons, "\n"), "pod-b") {
		t.Errorf("an export without pod-b, which served, reads %s for %q, want incomplete for pod-b", missing.Verdict, missing.Reasons)
	}
	var record *ProcessRecord
	for i := range missing.Processes {
		if missing.Processes[i].Source == "pod-b" {
			record = &missing.Processes[i]
		}
	}
	if record == nil || !record.Enumerated || len(record.Gaps) != 1 || record.Gaps[0].Reason != "missing process" {
		t.Errorf("pod-b's coverage reads %+v, want enumerated with a missing-process gap", record)
	}
	if whole := localReport(t, observedLog(nil), "pod-a"); whole.Verdict != Pass {
		t.Errorf("the same export with pod-a alone named reads %s for %q, want a pass", whole.Verdict, whole.Reasons)
	}
}

// A transaction of an R1 path confirmed open past 5 s fails the report, and is recorded under its
// path; so is one of a moved wait.
func TestALongTransactionOfAnR1PathOrAMovedWaitFails(t *testing.T) {
	t.Parallel()
	for path, want := range map[string]Classification{
		editPath:  {ID: "version-insert", Role: R1},
		patchPath: {ID: "owner-lock", Role: MovedWait},
	} {
		report := localReport(t, observedLog(func(l *logText) {
			l.open(spanFrom.Add(10*time.Second), "pa", "7@1#3/4", path, 5001*time.Millisecond)
			l.end(spanFrom.Add(11*time.Second), "pa", "7@1#3/4", path, 6*time.Second)
		}), "pod-a")
		if report.Verdict != Fail || len(report.ByPath) != 1 || report.ByPath[0].ID != want.ID || report.ByPath[0].Role != want.Role {
			t.Errorf("a long transaction of %s reads %s by path %+v, want a fail recorded under %s", want.ID, report.Verdict, report.ByPath, want.ID)
			continue
		}
		if records := report.ByPath[0]; records.Count != 1 || records.LongestAgeMs != 6000 || records.Transactions[0].Tx != "7@1#3/4" {
			t.Errorf("%s's records read %+v, want the one transaction, at least 6000 ms open", want.ID, records)
		}
		if len(report.Census.Paths) != 0 {
			t.Errorf("%s's transaction is in the census: %+v", want.ID, report.Census.Paths)
		}
	}
}

// A long transaction of a path neither R1 nor a moved wait names is in the census, with its count
// and longest age, and fails nothing.
func TestALongTransactionOfAnotherPathIsInTheCensusAndPasses(t *testing.T) {
	t.Parallel()
	report := localReport(t, observedLog(func(l *logText) {
		l.open(spanFrom.Add(5*time.Second), "pa", "7@1#3/4", fixturePath, 5002*time.Millisecond)
		l.end(spanFrom.Add(7*time.Second), "pa", "7@1#3/4", fixturePath, 6500*time.Millisecond)
		l.open(spanFrom.Add(15*time.Second), "pa", "7@1#3/5", fixturePath, 5003*time.Millisecond)
		l.end(spanFrom.Add(16*time.Second), "pa", "7@1#3/5", fixturePath, 6*time.Second)
	}), "pod-a")
	if report.Verdict != Pass {
		t.Errorf("census transactions alone read %s for %q, want a pass", report.Verdict, report.Reasons)
	}
	if len(report.Census.Paths) != 1 || report.Census.Paths[0].Path != fixturePath || report.Census.Paths[0].Count != 2 || report.Census.Paths[0].LongestAgeMs != 6500 || report.Census.Paths[0].Class != OtherID {
		t.Errorf("the census reads %+v, want the fixture's path twice, the longest at least 6500 ms", report.Census.Paths)
	}
	if report.Census.InsightsRead || report.Census.Families != nil {
		t.Errorf("a local reading reads Query Insights: %+v", report.Census)
	}
}

// A coverage record, an end that straddles 5 s here, leaves the report incomplete, never a pass,
// and names the path it is of; the acknowledgements are counted apart from it.
func TestACoverageRecordLeavesTheReportIncomplete(t *testing.T) {
	t.Parallel()
	report := localReport(t, observedLog(func(l *logText) {
		l.coverage(spanFrom.Add(8*time.Second), "pa", "unresolved", "7@1#3/4", editPath, spanFrom.Add(3*time.Second))
	}), "pod-a")
	if report.Verdict != Incomplete || len(report.CoverageFailures) != 1 || len(report.ByPath) != 0 {
		t.Fatalf("an unresolved record reads %s with %d coverage failures and %+v, want incomplete with the one record and no long transaction", report.Verdict, len(report.CoverageFailures), report.ByPath)
	}
	if class := report.CoverageFailures[0].Class; class.ID != "version-insert" || class.Role != R1 {
		t.Errorf("the record is classified %+v, want the R1 group version-insert", class)
	}
	if report.Acknowledgements == 0 {
		t.Error("no acknowledgement is counted beside the coverage failure")
	}
}

// A production reading passes only with a serving commit that holds the merge, a qualifying hour
// that is the span, and the span's own rate at the baseline's; it is pending with no qualifying
// hour.
func TestAProductionReportNeedsTheReleaseTheChosenHourAndItsRate(t *testing.T) {
	t.Parallel()
	run := judged(t, spanFrom, spanTo, []string{"pod-a"}, observedLog(nil).local("pod-a"))
	qualified := Load{Baseline: Rate{PerSecond: 2}, Roll: spanFrom.Add(-time.Hour), Status: LoadQualified, Chosen: spanFrom,
		Hours: []Hour{{Rate: Rate{From: spanFrom, To: spanTo, PerSecond: 3}, Qualifies: true}}}
	base := Input{From: spanFrom, To: spanTo, Reader: run, Processes: enumeration(spanFrom, spanTo, "pod-a"),
		Release: Release{Commit: "c1", Merge: "m1", HoldsMerge: true}, Load: qualified, HourRate: Rate{From: spanFrom, To: spanTo, PerSecond: 3},
		Insights: Insights{Families: []Family{{QueryHash: "h", Status: FamilyUnresolved, Spanning: 1}}}}
	if report := Build(base); report.Verdict != Pass || report.Release == nil || report.Load == nil || len(report.Census.Families) != 1 {
		t.Fatalf("a whole production reading reads %s for %q, want a pass recording the release, the load and the census's family", report.Verdict, report.Reasons)
	}
	for what, change := range map[string]func(*Input){
		"a release without the merge":   func(in *Input) { in.Release.HoldsMerge = false },
		"a release git could not judge": func(in *Input) { in.Release.Error = "no such commit" },
		"another hour chosen": func(in *Input) {
			in.Load.Chosen = spanTo
			in.Load.Hours = []Hour{{Rate: Rate{From: spanTo, To: spanTo.Add(time.Hour)}, Qualifies: true}}
		},
		"a span rate below the baseline": func(in *Input) { in.HourRate.PerSecond = 1 },
	} {
		in := base
		in.Load.Hours = append([]Hour{}, base.Load.Hours...)
		change(&in)
		if report := Build(in); report.Verdict != Incomplete {
			t.Errorf("%s reads %s for %q, want incomplete", what, report.Verdict, report.Reasons)
		}
	}
	pending := base
	pending.Load = Load{Baseline: base.Load.Baseline, Roll: base.Load.Roll, Status: LoadPending}
	if report := Build(pending); report.Verdict != Pending {
		t.Errorf("a load with no qualifying hour reads %s, want pending", report.Verdict)
	}
}
