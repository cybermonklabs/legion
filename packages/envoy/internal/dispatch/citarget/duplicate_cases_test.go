package citarget

import "testing"

func TestRepeatedQualifiedCasesAreNotAnExactCasePass(t *testing.T) {
	t.Parallel()
	report := passing("head", "executed")
	report.Records[0].Cases = []Case{{Name: "suite / repeated", Status: "pass"}, {Name: "suite / repeated", Status: "pass"}}
	if err := ValidateReport(report.Records, report.Summaries); err != nil {
		t.Fatalf("real runner duplicates must not drop target observations: %v", err)
	}
	if answer := Derive([]Report{report}, nil, report.Repository, "head", target, "", ""); answer.State != "pass" {
		t.Fatalf("target's own pass was lost: %+v", answer)
	}
	if answer := Derive([]Report{report}, nil, report.Repository, "head", target, "suite / repeated", ""); answer.State != "no_result" {
		t.Fatalf("ambiguous exact case became a pass: %+v", answer)
	}
}
