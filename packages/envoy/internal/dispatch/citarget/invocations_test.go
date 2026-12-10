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
		answer := Derive(reports, nil, pass.Repository, "head", target, "", "")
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
		if answer := Derive(reports, nil, first.Repository, "head", target, "", ""); answer.State != "no_result" {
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
				if answer := Derive([]Report{report}, nil, report.Repository, "head", target, "TestA/sub", ""); answer.State != "fail" {
					t.Fatalf("a named case failure was hidden by %s: %+v", absent, answer)
				}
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
}
