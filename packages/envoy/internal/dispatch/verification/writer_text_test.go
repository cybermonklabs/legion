package verification

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

const (
	textRepo   = "acme/app"
	textHead   = "1111111111111111111111111111111111111111"
	textOrigin = "https://dispatch.example.test"
)

// textRecords is n counted records of kind.
func textRecords(kind string, n int) []Record {
	records := make([]Record, n)
	for i := range records {
		records[i] = Record{Kind: kind, ID: fmt.Sprintf("%s-%d", kind, i+1), Commit: textHead, Source: "session s1 (tester)", Detail: "passed"}
	}
	return records
}

// textCounted is a decision's counted records: checks check results, attestations attestations and
// acceptances acceptance records.
func textCounted(checks, attestations, acceptances int) []Record {
	return slices.Concat(textRecords(KindCheck, checks), textRecords(KindAttestation, attestations), textRecords(KindAcceptance, acceptances))
}

func textPR(number int, issueKey string, revision int64, decision Decision) DecidedPR {
	return DecidedPR{Repo: textRepo, Number: number, Issue: issueKey, Revision: revision, Decision: decision}
}

func textPass(legion bool, counted []Record) Decision {
	return Decision{Pass: true, LegionPR: legion, Counted: counted, Missing: []Missing{}}
}

func textFail(legion bool, counted []Record, missing ...Missing) Decision {
	return Decision{LegionPR: legion, Counted: counted, Missing: missing}
}

// textRead is the line that reads number's stored decision of revision, on textOrigin.
func textRead(number int, revision int64) string {
	return fmt.Sprintf("Read the decision: [%[1]s#%[2]d at revision %[3]d](%[4]s/api/v2/verification?repo=acme%%2Fapp&number=%[2]d&revision=%[3]d), "+
		"or dispatch verification --repo %[1]s --pr %[2]d --revision %[3]d", textRepo, number, revision, textOrigin)
}

// textLines is the summary's lines, blank lines left out.
func textLines(summary string) []string {
	var lines []string
	for line := range strings.SplitSeq(summary, "\n") {
		if line != "" {
			lines = append(lines, line)
		}
	}
	return lines
}

func wantTextLines(t *testing.T, summary string, want ...string) {
	t.Helper()
	if got := textLines(summary); !slices.Equal(got, want) {
		t.Errorf("the summary's lines are\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func wantTextRun(t *testing.T, conclusion, title, wantConclusion, wantTitle string) {
	t.Helper()
	if conclusion != wantConclusion || title != wantTitle {
		t.Errorf("the run is %q %q, want %q %q", conclusion, title, wantConclusion, wantTitle)
	}
}

func TestTheCheckRunSummarizesItsCountedRecords(t *testing.T) {
	t.Parallel()
	offLegion := textPR(12, "ACME-1", 41, textPass(false, textCounted(2, 0, 1)))
	gate := Record{Kind: KindDesignGate, ID: "ACME-1", Commit: textHead, Source: "the design gate the daemon published", Detail: "open"}
	legion := textPR(13, "ACME-1", 42, textPass(true, slices.Concat([]Record{gate}, textCounted(2, 1, 1))))
	private := offLegion
	private.Private = true
	missing := textPR(13, "ACME-1", 43, textFail(true, slices.Concat([]Record{gate}, textCounted(2, 0, 1)),
		Missing{Kind: KindCheck, Detail: "k3 has no state at 1111111111"},
		Missing{Kind: KindAttestation, Detail: "task impl has no attestation of review"}))
	for _, row := range []struct {
		name string
		pr   DecidedPR
		want []string
	}{
		{"a pull request off Legion", offLegion, []string{
			"#12 (ACME-1, not Legion), decision 41: counted 2 check results, 0 attestations, 1 acceptance records; passes", textRead(12, 41)}},
		{"a Legion pull request", legion, []string{
			"#13 (ACME-1, Legion), decision 42: counted 2 check results, 1 attestations, 1 acceptance records; passes", textRead(13, 42)}},
		{"a pull request of a private project", private, []string{
			"#12 (an issue of a private project), decision 41: counted 3 records; passes", textRead(12, 41)}},
		{"a pull request with missing items", missing, []string{
			"#13 (ACME-1, Legion), decision 43: counted 2 check results, 0 attestations, 1 acceptance records; " +
				"missing check: k3 has no state at 1111111111; missing attestation: task impl has no attestation of review",
			textRead(13, 43)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			_, _, summary := CheckRunText(textOrigin, []DecidedPR{row.pr})
			wantTextLines(t, summary, row.want...)
		})
	}
}

func TestTheCheckRunTellsWhoAcceptsAPullRequestOffLegion(t *testing.T) {
	t.Parallel()
	noAcceptance := Missing{Kind: KindAcceptance, Detail: "no acceptance names #12"}
	noCheck := Missing{Kind: KindCheck, Detail: "k3 has no state at 1111111111"}
	for _, row := range []struct {
		name  string
		pr    DecidedPR
		title string
		want  []string
	}{
		{"off Legion with no acceptance", textPR(12, "ACME-1", 41, textFail(false, textCounted(2, 0, 0), noAcceptance)),
			"Missing for #12: no acceptance names #12", []string{
				"#12 (ACME-1, not Legion), decision 41: counted 2 check results, 0 attestations, 0 acceptance records; missing acceptance: no acceptance names #12",
				"ACME-1's assignee accepts #12: dispatch accept --issue ACME-1 --pull-request acme/app#12, or Accept in the Acceptance row of ACME-1's page.",
				textRead(12, 41)}},
		{"a Legion pull request, whose acceptance is not the assignee's", textPR(12, "ACME-1", 41, textFail(true, textCounted(2, 1, 0), noAcceptance)),
			"Missing for #12: no acceptance names #12", []string{
				"#12 (ACME-1, Legion), decision 41: counted 2 check results, 1 attestations, 0 acceptance records; missing acceptance: no acceptance names #12",
				textRead(12, 41)}},
		{"off Legion with its acceptance", textPR(12, "ACME-1", 41, textFail(false, textCounted(1, 0, 1), noCheck)),
			"Missing for #12: k3 has no state at 1111111111", []string{
				"#12 (ACME-1, not Legion), decision 41: counted 1 check results, 0 attestations, 1 acceptance records; missing check: k3 has no state at 1111111111",
				textRead(12, 41)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conclusion, title, summary := CheckRunText(textOrigin, []DecidedPR{row.pr})
			wantTextRun(t, conclusion, title, "failure", row.title)
			wantTextLines(t, summary, row.want...)
		})
	}
}

// Every key, check id, task id, source and detail of the private issue holds the word "secret", so
// a title or summary that holds the word names something of it.
func TestTheWriterNamesNothingOfAPrivateProjectOnTheCheck(t *testing.T) {
	t.Parallel()
	private := DecidedPR{Repo: textRepo, Number: 12, Issue: "SECRET-9", Private: true, Revision: 41, Decision: textFail(false, []Record{
		{Kind: KindCheck, ID: "k-secret-check", Commit: textHead, Source: "session secret-session (tester)", Detail: "a secret reason"},
		{Kind: KindCheck, ID: "k-secret-other", Commit: textHead, Source: "CI job secret-job run 7", Detail: "secret-test passed"},
	},
		Missing{Kind: KindCheck, Detail: "k-secret-gate reads no (secret-reason) at 1111111111"},
		Missing{Kind: KindAttestation, Detail: "task t-secret-task has no attestation of t-secret-review"},
		Missing{Kind: KindAcceptance, Detail: "no acceptance of SECRET-9 names #12"})}
	passing := DecidedPR{Repo: textRepo, Number: 12, Issue: "SECRET-9", Private: true, Revision: 41, Decision: textPass(true, []Record{
		{Kind: KindDesignGate, ID: "SECRET-9", Commit: textHead, Source: "the design gate the daemon published", Detail: "open"},
		{Kind: KindAttestation, ID: "t-secret-task", Commit: textHead, Source: "session secret-session (reviewer)", Detail: "secret review passed"},
	})}
	public := textPR(11, "ACME-1", 40, textPass(false, textCounted(1, 0, 1)))
	publicFails := textPR(13, "ACME-1", 42, textFail(false, textCounted(1, 0, 1), Missing{Kind: KindCheck, Detail: "k3 has no state at 1111111111"}))
	for _, row := range []struct {
		name              string
		prs               []DecidedPR
		conclusion, title string
		want              []string
	}{
		{"a private pull request that misses items", []DecidedPR{private, public}, "failure", "Missing for #12: 3 items of an issue of a private project", []string{
			"#11 (ACME-1, not Legion), decision 40: counted 1 check results, 0 attestations, 1 acceptance records; passes", textRead(11, 40),
			"#12 (an issue of a private project), decision 41: counted 2 records; 3 items missing", textRead(12, 41)}},
		{"a private pull request that passes", []DecidedPR{passing}, "success", "Checks, attestations and acceptance stand at this commit", []string{
			"#12 (an issue of a private project), decision 41: counted 2 records; passes", textRead(12, 41)}},
		{"a private pull request that passes beside one that fails", []DecidedPR{publicFails, passing}, "failure", "Missing for #13: k3 has no state at 1111111111", []string{
			"#12 (an issue of a private project), decision 41: counted 2 records; passes", textRead(12, 41),
			"#13 (ACME-1, not Legion), decision 42: counted 1 check results, 0 attestations, 1 acceptance records; missing check: k3 has no state at 1111111111", textRead(13, 42)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conclusion, title, summary := CheckRunText(textOrigin, row.prs)
			wantTextRun(t, conclusion, title, row.conclusion, row.title)
			wantTextLines(t, summary, row.want...)
			for field, value := range map[string]string{"title": title, "summary": summary} {
				if strings.Contains(strings.ToLower(value), "secret") {
					t.Errorf("the %s names something of the private issue: %q", field, value)
				}
			}
		})
	}
}

func TestTheCheckRunTitleOfASuccessSaysWhetherAnyPullRequestIsALegionPR(t *testing.T) {
	t.Parallel()
	off := textPR(12, "ACME-1", 41, textPass(false, textCounted(1, 0, 1)))
	legion := textPR(13, "ACME-2", 42, textPass(true, textCounted(1, 1, 1)))
	for _, row := range []struct {
		name  string
		prs   []DecidedPR
		title string
	}{
		{"off Legion", []DecidedPR{off}, "Checks and acceptance stand at this commit"},
		{"a Legion pull request", []DecidedPR{legion}, "Checks, attestations and acceptance stand at this commit"},
		{"a Legion pull request beside one off Legion", []DecidedPR{off, legion}, "Checks, attestations and acceptance stand at this commit"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conclusion, title, _ := CheckRunText(textOrigin, row.prs)
			wantTextRun(t, conclusion, title, "success", row.title)
		})
	}
}

func TestTheCheckRunClipsAFailureTitleTo255Bytes(t *testing.T) {
	t.Parallel()
	const prefix = "Missing for #12: "
	for _, row := range []struct {
		name, detail, title string
	}{
		{"a detail that fits", "k3 has no state at 1111111111", prefix + "k3 has no state at 1111111111"},
		{"a long detail", strings.Repeat("a", 300), prefix + strings.Repeat("a", 255-len(prefix))},
		{"a long detail of three-byte runes", strings.Repeat("界", 300), prefix + strings.Repeat("界", (255-len(prefix))/3)},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pr := textPR(12, "ACME-1", 41, textFail(true, textCounted(1, 1, 1),
				Missing{Kind: KindCheck, Detail: row.detail}, Missing{Kind: KindCheck, Detail: "k9 has no state at 1111111111"}))
			conclusion, title, summary := CheckRunText(textOrigin, []DecidedPR{pr})
			wantTextRun(t, conclusion, title, "failure", row.title)
			if len(title) > 255 || !utf8.ValidString(title) {
				t.Errorf("the title holds %d bytes (valid UTF-8: %t), want at most 255 of valid UTF-8", len(title), utf8.ValidString(title))
			}
			if !strings.Contains(summary, "; missing check: "+row.detail+"; ") {
				t.Errorf("the summary %q does not hold the whole detail", summary)
			}
		})
	}
}

func TestTheCheckRunOfAPullRequestWithNoIssueIsNeverASuccess(t *testing.T) {
	t.Parallel()
	// No issue owns #12, so no decision of it is stored; its Decision says it passes, and the run
	// still gets no success.
	orphan := DecidedPR{Repo: textRepo, Number: 12, Decision: Decision{Pass: true, Counted: []Record{}, Missing: []Missing{}}}
	passing := textPR(13, "ACME-1", 42, textPass(false, textCounted(1, 0, 1)))
	for _, row := range []struct {
		name string
		prs  []DecidedPR
		want []string
	}{
		{"alone", []DecidedPR{orphan}, []string{"#12 has no issue"}},
		{"beside a pull request that passes", []DecidedPR{passing, orphan}, []string{
			"#12 has no issue",
			"#13 (ACME-1, not Legion), decision 42: counted 1 check results, 0 attestations, 1 acceptance records; passes", textRead(13, 42)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			conclusion, title, summary := CheckRunText(textOrigin, row.prs)
			wantTextRun(t, conclusion, title, "failure", "Missing for #12: #12 has no issue")
			wantTextLines(t, summary, row.want...)
		})
	}
}

func TestTheCheckRunOfTwoPullRequestsAtOneHeadPassesOnlyWhenBothPass(t *testing.T) {
	t.Parallel()
	pass12 := textPR(12, "ACME-1", 41, textPass(false, textCounted(1, 0, 1)))
	pass13 := textPR(13, "ACME-2", 42, textPass(false, textCounted(2, 0, 1)))
	fail12 := textPR(12, "ACME-1", 43, textFail(false, textCounted(1, 0, 1),
		Missing{Kind: KindCheck, Detail: "k2 reads no (failed) at 1111111111"}, Missing{Kind: KindCheck, Detail: "k3 has no state at 1111111111"}))
	fail13 := textPR(13, "ACME-2", 44, textFail(false, textCounted(2, 0, 1), Missing{Kind: KindCheck, Detail: "k4 has no state at 1111111111"}))
	const (
		line12 = "#12 (ACME-1, not Legion), decision 41: counted 1 check results, 0 attestations, 1 acceptance records; passes"
		line13 = "#13 (ACME-2, not Legion), decision 42: counted 2 check results, 0 attestations, 1 acceptance records; passes"
		miss12 = "#12 (ACME-1, not Legion), decision 43: counted 1 check results, 0 attestations, 1 acceptance records; " +
			"missing check: k2 reads no (failed) at 1111111111; missing check: k3 has no state at 1111111111"
		miss13 = "#13 (ACME-2, not Legion), decision 44: counted 2 check results, 0 attestations, 1 acceptance records; missing check: k4 has no state at 1111111111"
	)
	for _, row := range []struct {
		name              string
		prs               []DecidedPR
		conclusion, title string
		want              []string
	}{
		{"both pass", []DecidedPR{pass13, pass12}, "success", "Checks and acceptance stand at this commit",
			[]string{line12, textRead(12, 41), line13, textRead(13, 42)}},
		{"the first fails", []DecidedPR{pass13, fail12}, "failure", "Missing for #12: k2 reads no (failed) at 1111111111",
			[]string{miss12, textRead(12, 43), line13, textRead(13, 42)}},
		{"the second fails", []DecidedPR{fail13, pass12}, "failure", "Missing for #13: k4 has no state at 1111111111",
			[]string{line12, textRead(12, 41), miss13, textRead(13, 44)}},
		{"both fail", []DecidedPR{fail13, fail12}, "failure", "Missing for #12: k2 reads no (failed) at 1111111111",
			[]string{miss12, textRead(12, 43), miss13, textRead(13, 44)}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			given := slices.Clone(row.prs)
			conclusion, title, summary := CheckRunText(textOrigin, row.prs)
			wantTextRun(t, conclusion, title, row.conclusion, row.title)
			wantTextLines(t, summary, row.want...)
			if !slices.EqualFunc(row.prs, given, func(a, b DecidedPR) bool { return a.Number == b.Number && a.Revision == b.Revision }) {
				t.Errorf("CheckRunText reordered its caller's pull requests")
			}
		})
	}
}

func TestTheCheckRunSummaryStaysWithinItsBoundAndKeepsItsReadLines(t *testing.T) {
	t.Parallel()
	// #1 misses one item longer than the whole bound, and each of the 99 others misses 1,000 bytes,
	// so no summary holds every line.
	var prs []DecidedPR
	var reads []string
	whole := map[string]bool{}
	for n := 1; n <= 100; n++ {
		detail := strings.Repeat("x", 1000)
		if n == 1 {
			detail = strings.Repeat("界", mergewindow.MaxSummaryBytes/3+1)
		}
		revision := int64(100 + n)
		prs = append(prs, textPR(n, "ACME-1", revision, textFail(false, textCounted(1, 0, 0),
			Missing{Kind: KindCheck, Detail: detail}, Missing{Kind: KindAcceptance, Detail: fmt.Sprintf("no acceptance names #%d", n)})))
		reads = append(reads, textRead(n, revision))
		whole[fmt.Sprintf("#%d (ACME-1, not Legion), decision %d: counted 1 check results, 0 attestations, 0 acceptance records; missing check: %s; missing acceptance: no acceptance names #%d", n, revision, detail, n)] = true
		whole[fmt.Sprintf("ACME-1's assignee accepts #%d: dispatch accept --issue ACME-1 --pull-request acme/app#%d, or Accept in the Acceptance row of ACME-1's page.", n, n)] = true
	}
	conclusion, title, summary := CheckRunText(textOrigin, prs)
	if conclusion != "failure" || len(title) > 255 {
		t.Errorf("the run is %q with a title of %d bytes, want failure within 255", conclusion, len(title))
	}
	if len(summary) > mergewindow.MaxSummaryBytes || !utf8.ValidString(summary) {
		t.Fatalf("the summary holds %d bytes (valid UTF-8: %t), want at most %d of valid UTF-8", len(summary), utf8.ValidString(summary), mergewindow.MaxSummaryBytes)
	}
	var gotReads, notes []string
	kept := 0
	for _, line := range textLines(summary) {
		switch {
		case strings.HasPrefix(line, "Read the decision: "):
			gotReads = append(gotReads, line)
		case whole[line]:
			kept++
		default:
			notes = append(notes, line)
		}
	}
	if !slices.Equal(gotReads, reads) {
		t.Errorf("the summary keeps %d Read lines, want each of the %d in number order", len(gotReads), len(reads))
	}
	if kept == 0 || strings.Contains(summary, "#1 (ACME-1") {
		t.Errorf("the summary keeps %d whole lines and holds #1's line: %t; want lines that fit, and not #1's, which is longer than the bound", kept, strings.Contains(summary, "#1 (ACME-1"))
	}
	note := fmt.Sprintf("%d lines are left out: a summary holds %d bytes at most. The Read lines read each decision whole.", len(whole)-kept, mergewindow.MaxSummaryBytes)
	if !slices.Equal(notes, []string{note}) {
		t.Errorf("the summary's lines other than whole lines and Read lines are %q, want only %q", notes, note)
	}
}

func TestTheCheckRunOfNoPullRequestIsNoSuccess(t *testing.T) {
	t.Parallel()
	conclusion, title, summary := CheckRunText(textOrigin, nil)
	wantTextRun(t, conclusion, title, "failure", "No pull request decides this commit")
	if summary != "" {
		t.Errorf("the summary is %q, want none", summary)
	}
}
