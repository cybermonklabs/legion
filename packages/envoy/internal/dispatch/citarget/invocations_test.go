package citarget

import "testing"

func TestIndependentInvocationsDoNotSupersedeBazelAttempts(t *testing.T) {
	t.Parallel()
	pass, fail := passing("head", "executed"), passing("head", "executed")
	pass.Invocation, fail.Invocation = "first", "second"
	pass.Records[0].ID.Attempt = 3
	fail.ID, fail.JobName = "deciding-failure", "The actual failing job"
	fail.Records[0].Status, fail.Summaries[0].Status = "FAILED", "FAILED"
	for _, reports := range [][]Report{{pass, fail}, {fail, pass}} {
		answer := derive(t, reports, nil, "head", "", "")
		if answer.State != "fail" || answer.ReportID != fail.ID || answer.JobName != fail.JobName {
			t.Fatalf("an attempt of another invocation hid its failure: %+v", answer)
		}
	}
}

func TestContradictoryCompletedSummariesEstablishNoPass(t *testing.T) {
	t.Parallel()
	first, second := passing("head", "executed"), passing("head", "executed")
	second.Summaries[0].Runs = 2
	for _, reports := range [][]Report{{first, second}, {second, first}} {
		if answer := derive(t, reports, nil, "head", "", ""); answer.State != "no_result" {
			t.Fatalf("contradictory immutable summaries: %+v", answer)
		}
	}
}

func TestNamedCaseFailureDominatesOtherShardsWithoutAPass(t *testing.T) {
	t.Parallel()
	for _, absent := range []string{"skip", "unfinished", "missing"} {
		t.Run(absent, func(t *testing.T) {
			report := passing("head", "executed")
			failed := report.Records[0]
			failed.ID.Shard = 2
			failed.Cases = []Case{{Name: "TestA/sub", Status: "fail"}}
			report.Records[0].Cases = []Case{{Name: "TestA/sub", Status: absent}}
			if absent == "missing" {
				report.Records[0].Cases = nil
			}
			report.Records = append(report.Records, failed)
			report.Summaries[0].Shards, report.Summaries[0].Total = 2, 2
			for range 10 {
				if answer := derive(t, []Report{report}, nil, "head", "TestA/sub", ""); answer.State != "fail" {
					t.Fatalf("a named case failure was hidden by %s: %+v", absent, answer)
				}
			}
		})
	}
}

// sharded is one complete report of a target run runs times over shards shards, every final
// record PASSED, with the cases cases gives each (run, shard).
func sharded(runs, shards int, cases func(run, shard int) []Case) Report {
	report := passing("head", "executed")
	report.Records = nil
	for run := 1; run <= runs; run++ {
		for shard := 1; shard <= shards; shard++ {
			report.Records = append(report.Records, Record{ID: ResultID{Label: target, Configuration: ConfigurationID{ID: "cfg"}, Run: run, Shard: shard, Attempt: 1}, Status: "PASSED", Execution: "executed", Cases: cases(run, shard)})
		}
	}
	report.Summaries[0].Runs, report.Summaries[0].Shards, report.Summaries[0].Total = runs, shards, runs*shards
	return report
}

func TestNamedCaseAcrossShardsAndRuns(t *testing.T) {
	t.Parallel()
	const named = "TestA/sub"
	in := func(status string) []Case { return []Case{{Name: named, Status: status}} }
	other := []Case{{Name: "TestB", Status: "pass"}}
	only := func(runShards map[[2]int][]Case) func(run, shard int) []Case {
		return func(run, shard int) []Case {
			if cases, ok := runShards[[2]int{run, shard}]; ok {
				return cases
			}
			return other
		}
	}
	for _, row := range []struct {
		name, want   string
		runs, shards int
		cases        map[[2]int][]Case
		change       func(*Report)
		targetOnly   bool
	}{
		{name: "one shard of two holds the case's pass", want: "pass", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 2}: in("pass")}},
		{name: "no shard holds the case", want: "no_result", runs: 1, shards: 2, cases: map[[2]int][]Case{}},
		{name: "two shards each pass the case", want: "no_result", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass"), {1, 2}: in("pass")}},
		{name: "a skipped copy beside a passing copy", want: "no_result", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("skip"), {1, 2}: in("pass")}},
		{name: "the case's only copy is unfinished", want: "no_result", runs: 1, shards: 3, cases: map[[2]int][]Case{{1, 3}: in("unfinished")}},
		{name: "a failing copy beside a passing copy fails", want: "fail", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass"), {1, 2}: in("fail")}},
		{name: "a repeated failing copy still fails", want: "fail", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 1}: append(in("fail"), in("fail")...)}},
		{name: "each run holds the case's pass in a different shard", want: "pass", runs: 2, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass"), {2, 2}: in("pass")}},
		{name: "the second run lacks the case", want: "no_result", runs: 2, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass")}},
		{name: "the second run fails the case", want: "fail", runs: 2, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass"), {2, 1}: in("fail")}},
		{name: "the second run repeats the case", want: "no_result", runs: 2, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass"), {2, 1}: in("pass"), {2, 2}: in("pass")}},
		{name: "another shard's target failure fails beside the case's pass", want: "fail", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass")}, change: func(report *Report) {
			report.Records[1].Status = "FAILED"
		}},
		{name: "a missing shard record is an incomplete grid", want: "no_result", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass")}, change: func(report *Report) {
			report.Records = report.Records[:1]
		}},
		{name: "a final Bazel retry folds an earlier failed copy of the case", want: "pass", runs: 1, shards: 2, cases: map[[2]int][]Case{{1, 1}: in("pass")}, change: func(report *Report) {
			earlier := report.Records[0]
			earlier.Status, earlier.Cases = "FAILED", in("fail")
			report.Records[0].ID.Attempt = 2
			report.Records = append(report.Records, earlier)
			report.Summaries[0].Status, report.Summaries[0].Total = "FLAKY", 3
		}},
		{name: "the target's own pass needs no case", want: "pass", runs: 2, shards: 2, cases: map[[2]int][]Case{}, targetOnly: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			report := sharded(row.runs, row.shards, only(row.cases))
			if row.change != nil {
				row.change(&report)
			}
			test := named
			if row.targetOnly {
				test = ""
			}
			if err := ValidateReport(report.Records, report.Summaries); err != nil {
				t.Fatalf("the sharded report itself is valid: %v", err)
			}
			answer := derive(t, []Report{report}, nil, "head", test, "")
			if answer.State != row.want {
				t.Fatalf("answer=%+v, want %s", answer, row.want)
			}
			if row.want == "no_result" && test != "" && row.change == nil && answer.Detail == "" {
				t.Fatalf("no reason given: %+v", answer)
			}
		})
	}
}

func TestCanonicalLabelsShareImmutableIdentities(t *testing.T) {
	t.Parallel()
	for _, contradictory := range []bool{false, true} {
		t.Run(map[bool]string{false: "identical", true: "contradictory"}[contradictory], func(t *testing.T) {
			report := passing("head", "executed")
			record, summary := report.Records[0], report.Summaries[0]
			record.ID.Label, summary.Label = "@@"+target, "@@"+target
			if contradictory {
				record.Status, summary.Status = "FAILED", "FAILED"
			}
			for _, err := range []error{
				ValidateReport(append(report.Records, record), report.Summaries),
				ValidateReport(report.Records, append(report.Summaries, summary)),
			} {
				if (err != nil) != contradictory {
					t.Errorf("canonical duplicate validation = %v, contradictory=%t", err, contradictory)
				}
			}
		})
	}
	// An absent tag or case list and an empty one are one observation to validation and to
	// derivation alike; a real difference is still a contradiction to both.
	for _, row := range []struct {
		name          string
		tags          []string
		cases         []Case
		contradictory bool
	}{
		{name: "empty lists beside absent ones", tags: []string{}, cases: []Case{}},
		{name: "a tag beside an absent tag list", tags: []string{"external"}, cases: []Case{}, contradictory: true},
		{name: "a case beside an absent case list", tags: []string{}, cases: []Case{{Name: "TestA", Status: "pass"}}, contradictory: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			absent := passing("head", "executed")
			absent.ID = "absent"
			absent.Records[0].Tags, absent.Records[0].Cases = nil, nil
			present := passing("head", "executed")
			present.ID = "present"
			present.Records[0].ID.Label, present.Summaries[0].Label = "@@"+target, "@@"+target
			present.Records[0].Tags, present.Records[0].Cases = row.tags, row.cases
			if err := ValidateReport(append(absent.Records, present.Records...), absent.Summaries); (err != nil) != row.contradictory {
				t.Errorf("validation = %v, contradictory=%t", err, row.contradictory)
			}
			for _, reports := range [][]Report{{absent, present}, {present, absent}} {
				answer := derive(t, reports, nil, "head", "", "")
				if want := map[bool]string{false: "pass", true: "no_result"}[row.contradictory]; answer.State != want {
					t.Errorf("derivation=%+v, want %s", answer, want)
				}
			}
		})
	}
}
