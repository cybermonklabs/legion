package citarget

import "testing"

func TestConfigurationSelectorMatchesAtTheHead(t *testing.T) {
	t.Parallel()
	at := func(commit, configuration, id string) Report {
		report := passing(commit, "executed")
		report.Configuration, report.ID = configuration, id
		return report
	}
	race := at("head", "race", "race")
	plain := at("head", "", "plain")
	plainFail := plain
	plainFail.ID = "plain-fail"
	plainFail.Records = []Record{plain.Records[0]}
	plainFail.Summaries = []Summary{plain.Summaries[0]}
	plainFail.Records[0].Status, plainFail.Summaries[0].Status = "FAILED", "FAILED"
	for _, row := range []struct {
		name, selector, want string
		reports              []Report
	}{
		{name: "exact race pass at head", selector: "race", reports: []Report{race}, want: "pass"},
		{name: "plain-only head is not race", selector: "race", reports: []Report{plain}, want: "no_result"},
		{name: "plain failure cannot be hidden by race", selector: "race", reports: []Report{race, plainFail}, want: "fail"},
		{name: "a superset is not exact race", selector: "race", reports: []Report{at("head", "natslive race", "combined")}, want: "no_result"},
		{name: "configuration names are a set", selector: "race natslive race", reports: []Report{at("head", "natslive race", "combined")}, want: "pass"},
		{name: "without a selector v8 accepts a plain pass", reports: []Report{plain}, want: "pass"},
		{name: "without a selector v8 accepts race", reports: []Report{race}, want: "pass"},
		{name: "without a selector failures still dominate", reports: []Report{race, plainFail}, want: "fail"},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := derive(t, row.reports, nil, "head", "", row.selector)
			if answer.State != row.want {
				t.Fatalf("configuration %q: %+v, want %s", row.selector, answer, row.want)
			}
		})
	}
}
