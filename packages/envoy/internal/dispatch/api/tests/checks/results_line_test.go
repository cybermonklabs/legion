//go:build testhooks

package checks_test

import (
	"fmt"
	"math/rand/v2"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"

	"github.com/sjawhar/envoy/internal/dispatch/api/issues"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// If this test fails because it is brittle, delete it.
func TestThePullRequestLineKeepsPlainWordsOfTheReading(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.CreateTestProject(t, handler, "ACME", "KERNEL")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	long := "The rig drove the command against a local Dispatch and the refusal named the flag it wanted, which is the whole of the case."
	for _, row := range []struct {
		name     string
		observed string
		want     string
	}{
		{
			name:     "an issue key stays",
			observed: "RESK-1's open-items v14 lists every row; (ACME-12) too.",
			want:     "RESK-1's open-items v14 lists every row; (ACME-12) too.",
		},
		{
			name:     "a dispatch:// reference stays",
			observed: "Matched dispatch://RESK-1/spec line by line.",
			want:     "Matched dispatch://RESK-1/spec line by line.",
		},
		{
			name:     "a dispatch:// reference to a block drops for its #",
			observed: "Matched dispatch://RESK-1/spec#b-r1 line by line.",
			want:     "Matched … line by line.",
		},
		{
			name:     "a dashboard URL",
			observed: "Read https://dispatch.example/issues/RESK-1/spec twice.",
			want:     "Read … twice.",
		},
		{
			name:     "a mention drops, so the line notifies nobody",
			observed: "Asked @alice and @acme/reviewers to look.",
			want:     "Asked … and … to look.",
		},
		{
			name:     "a reference by # to an issue or a pull request drops",
			observed: "Fixed by #12 and acme/widgets#13 today.",
			want:     "Fixed by … and … today.",
		},
		{
			name:     "a link to a GitHub issue or pull request drops, so the link closes none",
			observed: "Fixes https://github.com/acme/widgets/issues/7 and (http://www.GitHub.com/acme/widgets/pull/8/files) now.",
			want:     "Fixes … and … now.",
		},
		{
			name:     "every other web link drops too",
			observed: "Read https://github.com/acme/widgets/actions/runs/31 twice.",
			want:     "Read … twice.",
		},
		{
			name:     "the cut comes after the drop",
			observed: "@alice #12 *bold* depends_on " + long,
			want:     "… The rig drove the command against a local Dispatch and the refusal named the…",
		},
		{
			name:     "a reading of nothing but mentions and references",
			observed: "@alice #12 dispatch://RESK-1/spec#b-r1",
			want:     "The reading holds only words this line leaves out.",
		},
		{
			name:     "a Tailscale MagicDNS host written without a scheme stays",
			observed: "Read logs.example-tailnet.ts.net/issues and it rendered.",
			want:     "Read logs.example-tailnet.ts.net/issues and it rendered.",
		},
		{
			name:     "a credential-shaped word",
			observed: "Read ghp" + "_" + strings.Repeat("a1", 18) + " and it rendered.",
			want:     "Read … and it rendered.",
		},
		{
			name:     "a host below .internal. written without a scheme stays",
			observed: "curl dispatch.internal.example/api/v1 answered 200.",
			want:     "curl dispatch.internal.example/api/v1 answered 200.",
		},
		{
			name:     "this Dispatch's own host written without a scheme",
			observed: "Opened dispatch.example/projects/RESK/documents/notes again.",
			want:     "Opened … again.",
		},
		{
			name:     "a host ending in .internal stays",
			observed: "vm-1.us-central1-a.c.proj-1.internal answered at once.",
			want:     "vm-1.us-central1-a.c.proj-1.internal answered at once.",
		},
		{
			name:     "an issue key with a non-breaking hyphen",
			observed: "RESK\u20111's open-items v14 lists every row.",
			want:     "… open-items v14 lists every row.",
		},
		{
			name:     "an issue key with an en dash",
			observed: "All 40 cases passed (ACME\u201312) on the second run.",
			want:     "All 40 cases passed … on the second run.",
		},
		{
			name:     "an issue key with a zero-width space",
			observed: "All 40 cases passed (ACME\u200b-12) on the second run.",
			want:     "All 40 cases passed … on the second run.",
		},
		{
			name:     "an issue key with a soft hyphen",
			observed: "All 40 cases passed (AC\u00adME-12) on the second run.",
			want:     "All 40 cases passed … on the second run.",
		},
		{
			name:     "a Unicode dash drops a word whole, one that names no project too",
			observed: "UTF\u20118 output and pages 3\u20134 match.",
			want:     "… output and pages … match.",
		},
		{
			name:     "an issue key behind Markdown and HTML escapes",
			observed: "ACME\\-12, ACME&#45;12 and **ACME**-12 passed; dispatch&#58;//RESK-1/spec matched.",
			want:     "… and … passed; … matched.",
		},
		{
			name:     "an escape drops a word whole, one that names no project too",
			observed: "UTF\\-8 and \\*bold\\* stay.",
			want:     "… and … stay.",
		},
		{
			name:     "a cut inside a word",
			observed: strings.Repeat("/", 73) + "abcdefgh tail words",
			want:     strings.Repeat("/", 73) + "abcdefg…",
		},
		{
			name:     "the word internal and a path under internal/ stay",
			observed: "The .internal suffix and internal/dispatch/api stay.",
			want:     "The .internal suffix and internal/dispatch/api stay.",
		},
		{
			name:     "an issue key behind an inline link or an HTML tag",
			observed: "[ACME](#)-12, ACME-[12](#) and ACME-<span class=x>12</span> passed.",
			want:     "… and … passed.",
		},
		{
			name:     "a key or a link joined across an HTML comment",
			observed: "ACME<!-- x -->-12 and dispatch:<!-- y -->//role/notes read.",
			want:     "… x … and … y … read.",
		},
		{
			name:     "a plain arrow, angle brackets and dollar signs drop too, the cost of dropping markup",
			observed: "a->b and Vec<u8> compile; $PATH and $100 too.",
			want:     "… and … compile; … and … too.",
		},
		{
			name:     "an issue key or a host rebuilt by GitHub's math",
			observed: "$\\text{AC}\\text{ME-12}$ ACME-$12$ $ACME$-12 passed; read $\\text{dispatch}.\\text{example}$ then.",
			want:     "… passed; read … then.",
		},
		{
			name:     "an issue key behind a reference link",
			observed: "[ACME][1]-12 and [ACME][]-12 passed.",
			want:     "… and … passed.",
		},
		{
			name:     "a bracket drops a word, a parenthesis does not",
			observed: "Lists [1, 2] and f(x) stay.",
			want:     "Lists … and f(x) stay.",
		},
		{
			name:     "plain words and plain punctuation stay",
			observed: "Plain words, f(x), a/b; it's \"quoted\": done? yes!",
			want:     "Plain words, f(x), a/b; it's \"quoted\": done? yes!",
		},
		{
			name:     "a word that holds + stays, so a diff count keeps its additions",
			observed: "Diff: one file, +5 -9, a+b.",
			want:     "Diff: one file, +5 -9, a+b.",
		},
		{
			name:     "an issue key with an invisible character that is no format character",
			observed: "Ran ACME\u034f-12, ACME\ufe0f-12, ACME\u180b-12 and ACME\u3164-12 again.",
			want:     "Ran … and … again.",
		},
		{
			name:     "an invisible character drops a word whole, one that names no project too",
			observed: "UTF\u034f-8 and x\ufe0f stay.",
			want:     "… and … stay.",
		},
		{
			name:     "a public host written without a scheme stays",
			observed: "github.com/acme/widgets/pull/7 merged cleanly.",
			want:     "github.com/acme/widgets/pull/7 merged cleanly.",
		},
		{
			name:     "hyphenated words whose first part names no project stay",
			observed: "UTF-8 output, SHA-256 digests, x86-64 builds and TEST-1 all match.",
			want:     "UTF-8 output, SHA-256 digests, x86-64 builds and TEST-1 all match.",
		},
		{
			name:     "a project's name followed by a version stays",
			observed: "kernel-6.8 and KERNEL-6.8 both boot.",
			want:     "kernel-6.8 and KERNEL-6.8 both boot.",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": row.observed}))
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			line := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line
			want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. " + row.want
			if line != want {
				t.Fatalf("line = %q, want %q", line, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAResultLineDropsAWordHoldingAServedOrFormerHost(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{
		ServedOrigins: []string{"https://b.example.test", "https://private.example.com"}, FormerOrigins: []string{"https://old.example.test"},
	})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	for _, row := range []struct{ name, observed, want string }{
		{"an issue key stays", "ACME-12's guard held on every row.", "ACME-12's guard held on every row."},
		{"a dispatch:// reference stays", "Matched dispatch://ACME-12/spec line by line.", "Matched dispatch://ACME-12/spec line by line."},
		{"a private host", "Read private.example.com/logs/7 twice.", "Read … twice."},
		{"a private host in full-width letters", "Read \uff50rivate.example.com/logs/7 twice.", "Read … twice."},
		{"an https link to a private host", "Read https://private.example.com/logs/7 twice.", "Read … twice."},
		{"an http link to a private host", "Read http://private.example.com/logs/7 twice.", "Read … twice."},
		{"a link to one of Dispatch's own pages", "Read https://dispatch.example/issues/ACME-12/spec twice.", "Read … twice."},
		{"a web link joined to a dispatch:// reference", "Read dispatch://ACME-12/spec,https://example.com/a twice.", "Read … twice."},
		{"the canonical address's host", "Opened dispatch.example/runs/7 again.", "Opened … again."},
		{"a served address's host", "Opened b.example.test/runs/7 again.", "Opened … again."},
		{"a served address's host in upper case", "Opened B.EXAMPLE.TEST/runs/7 again.", "Opened … again."},
		{"a former address's host", "Opened old.example.test/runs/7 again.", "Opened … again."},
		{"a former address's host in mixed case", "Opened Old.Example.Test/runs/7 again.", "Opened … again."},
		{"a host that is no address of this Dispatch", "Opened other.example.test/runs/7 again.", "Opened other.example.test/runs/7 again."},
	} {
		t.Run(row.name, func(t *testing.T) {
			body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": row.observed})
			recorded := testserver.RecordResult(t, handler, issue.Key, body)
			if recorded.Code != http.StatusCreated {
				t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
			}
			want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. " + row.want
			if line := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line; line != want {
				t.Errorf("line = %q, want %q", line, want)
			}
			dry := apitest.BearerRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/results/dry-run", body)
			if dry.Code != http.StatusOK {
				t.Fatalf("dry-run the result: status=%d body=%s", dry.Code, dry.Body.String())
			}
			if line := apitest.DecodeBody[apitest.ResultDryRun](t, dry).Line; line != want {
				t.Errorf("the dry run's line = %q, want %q", line, want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestThePullRequestLineCarriesNoRunAndNoNegativeControl(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.CreateTestProject(t, handler, "ACME")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)

	recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"run":              "go test -run TestResultLine ./... # RESK-1",
		"negative_control": "Reverted ACME-12's guard and the run failed; see dispatch://RESK-1/spec.",
		"observed":         "ok",
	}))
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	line := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line
	if want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. ok"; line != want {
		t.Fatalf("line = %q, want %q", line, want)
	}
}

func TestAResultsDryRunAnswersTheLineAndRecordsNothing(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESK", "Line", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	target := "/api/v1/issues/" + issue.Key + "/results/dry-run"
	body := apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{
		"run":              "go test ./... # RESK-1",
		"observed":         "RESK-1's open-items v14 lists every row.",
		"negative_control": "Broke RESK-1's guard and watched it fail.",
	})
	testserver.HoldRole(t, handler, issue.Key, "implementer", "ses-implementer")
	events := apitest.IssueEventTypes(t, handler, issue.Key)

	body["actor"] = map[string]any{"kind": "session", "id": "ses-implementer"}
	dry := apitest.BearerRequest(t, handler, http.MethodPost, target, body)
	if dry.Code != http.StatusOK {
		t.Fatalf("dry-run a result: status=%d body=%s, want 200", dry.Code, dry.Body.String())
	}
	line := apitest.DecodeBody[apitest.ResultDryRun](t, dry).Line
	want := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. RESK-1's open-items v14 lists every row."
	if line != want {
		t.Fatalf("the dry run's line = %q, want %q", line, want)
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the dry run recorded %+v, want nothing", results)
	}
	if after := apitest.IssueEventTypes(t, handler, issue.Key); !slices.Equal(after, events) {
		t.Fatalf("the dry run moved the issue's events from %v to %v, want them unmoved", events, after)
	}

	for _, refused := range []struct {
		name string
		body map[string]any
		code string
	}{
		{"a check no Verification document holds", apitest.ResultBody("k9", "pass", apitest.HeadCommit, nil), "UNKNOWN_CHECK"},
		{"a verdict that is neither pass nor fail", apitest.ResultBody("k1", "maybe", apitest.HeadCommit, nil), "RESULT_INPUT"},
		{"a pass that counts a failed case", apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"failed": 1}), "RESULT_CONTRADICTS"},
	} {
		response := apitest.DispatchRequest(t, handler, http.MethodPost, target, refused.body, "alice")
		if code, _ := testserver.RefusalOf(t, response); response.Code != http.StatusBadRequest || code != refused.code {
			t.Fatalf("the dry run of %s: status=%d body=%s, want 400 %s", refused.name, response.Code, response.Body.String(), refused.code)
		}
	}
	if results := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "k1").Results; len(results) != 0 {
		t.Fatalf("the refused dry runs recorded %+v, want nothing", results)
	}

	recorded := testserver.RecordResult(t, handler, issue.Key, body)
	if recorded.Code != http.StatusCreated {
		t.Fatalf("record the result: status=%d body=%s", recorded.Code, recorded.Body.String())
	}
	if got := apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line; got != line {
		t.Fatalf("the record's line = %q, want the dry run's %q", got, line)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCIPullRequestLineKeepsPlainWordsOfTheChecksWords(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCQ", "acme/widgets", "CI line")
	words := "logs.example-tailnet.ts.net/runs shows " + issue.Key + "'s build passing at the head."
	kept := "dispatch.example/runs " + words + " @alice"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		":::check{#c1 "+apitest.CiCheckKept+"}\nhttps://logs.example.com/run "+kept+"\n:::\n")
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(31, apitest.CiCheckRun, "success")})

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if check.Text != kept {
		t.Fatalf("c1's text = %q, want its words without the web link, %q", check.Text, kept)
	}
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	want := "- Check c1 (before_merge): pass at " + apitest.HeadCommit + ", from CI run " + apitest.CiCheckRun + ". … " + words + " …"
	if check.CI.Line != want {
		t.Fatalf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCIPullRequestLineNamesARunWithAnIssueKeyInIt(t *testing.T) {
	t.Parallel()
	handler, _, _ := testserver.NewTestServer(t, testserver.TestServerOptions{})
	issue := apitest.CreateInteractionIssue(t, handler, "RESCQ", "CI run name", "A spec\n")
	withControl := `negative_control="` + apitest.CiCheckNegativeControl + `" `
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", withControl+`ci_check="e2e `+issue.Key+`"`)+"\n"+
			apitest.CiCheckBlock("c2", withControl+`ci_check="`+issue.Key+`"`)+"\n"+
			apitest.CiCheckBlock("c3", withControl+`ci_check="unit_tests (test_build.py, 0)"`)+"\n"+
			apitest.CiCheckBlock("c4", withControl+`ci_check="unit_tests (test_build.py, 1)"`)+"\n"+
			apitest.CiCheckBlock("c5", withControl+`ci_check="e2e build"`)+"\n"+
			apitest.CiCheckBlock("c6", withControl+`ci_check="e2e  build"`))

	read := apitest.ReadResults(t, handler, issue.Key)
	for _, want := range []struct{ check, line string }{
		{"c1", "- Check c1 (before_merge): CI run e2e " + issue.Key + " has no result (no_head)"},
		{"c2", "- Check c2 (before_merge): CI run " + issue.Key + " has no result (no_head)"},
		{"c3", "- Check c3 (before_merge): the CI run the check names has no result (no_head)"},
		{"c4", "- Check c4 (before_merge): the CI run the check names has no result (no_head)"},
		{"c5", "- Check c5 (before_merge): CI run e2e build has no result (no_head)"},
		{"c6", "- Check c6 (before_merge): CI run e2e build has no result (no_head)"},
	} {
		check := apitest.CheckOf(t, read, want.check)
		if check.CI == nil {
			t.Errorf("%s carries no ci", want.check)
			continue
		}
		if check.CI.Line != want.line {
			t.Errorf("%s's pull-request line = %q, want %q", want.check, check.CI.Line, want.line)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCIVerdictLineNamesTheRunOnlyWhenItKeepsEveryWordOfIt(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	issue := testserver.IssueInRepository(t, handler, "RESCQ", "acme/widgets", "CI verdict line")
	const run = "unit_tests (test_build.py, 0)"
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md",
		apitest.CiCheckBlock("c1", `negative_control="`+apitest.CiCheckNegativeControl+`" ci_check="`+run+`"`))
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", issue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(31, run, "success")})

	check := apitest.CheckOf(t, apitest.ReadResults(t, handler, issue.Key), "c1")
	if check.CI == nil {
		t.Fatalf("c1 carries no ci")
	}
	if check.CI.Run != run {
		t.Errorf("c1's ci.run = %q, want the name whole, %q", check.CI.Run, run)
	}
	want := "- Check c1 (before_merge): pass at " + apitest.HeadCommit + ", from the CI run the check names. The server builds at the head."
	if check.CI.Line != want {
		t.Errorf("c1's pull-request line = %q, want %q", check.CI.Line, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestTheLineStopsJudgingOnceItsKeptTextPassesTheCut(t *testing.T) {
	t.Parallel()
	words := checkkit.LineWordsForForTest(apitest.TestOrigins)
	drops := func(word string) bool { return checkkit.LineWordsDropsForTest(words, word) }
	lineOf := func(body string, budget int) string {
		return checkkit.LineCutForTest(checkkit.LineWordsKeepThroughForTest(words, body, budget))
	}
	for _, row := range []struct{ name, body string }{
		{
			name: "dropped words just past the cut",
			body: strings.Repeat("abcd ", 17) + "@alice dispatch.example/x efgh",
		},
		{
			name: "dropped words before the cut, so later words move in",
			body: "@alice https://dispatch.example/a dispatch.example. ab " + strings.Repeat("abcd ", 20) + "#13",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			whole := checkkit.LineCutForTest(wholeTextKept(drops, row.body))
			if got := lineOf(row.body, checkkit.CheckResultReadingRunesForTest); got != whole {
				t.Fatalf("the line from the shortened reading = %q, want the whole reading's %q", got, whole)
			}
			if early := lineOf(row.body, checkkit.CheckResultReadingRunesForTest-2); early == whole {
				t.Fatalf("a stop one word too early gave the whole reading's line %q: the comparison cannot fail", early)
			}
		})
	}
}

func keptKeyFormingWords(rule, control checkkit.LineWordsForTest, first, last rune) (ruleKept, controlKept []string) {
	const key = "ACME-12"
	punctuation := []rune(checkkit.PlainPunctuationForTest)
	for r := first; r <= last; r++ {
		if !utf8.ValidRune(r) || unicode.IsSpace(r) || checkkit.PlainWordForTest(string(r), checkkit.PlainPunctuationForTest) {
			continue
		}
		s, p := string(r), string(punctuation[int(r)%len(punctuation)])
		for _, form := range []string{s + key, key[:4] + s + key[4:], key + s, key + p + s, s + p + key} {
			if !checkkit.LineWordsDropsForTest(rule, form) {
				ruleKept = append(ruleKept, fmt.Sprintf("U+%04X in %q", r, form))
			}
			if !checkkit.LineWordsDropsForTest(control, form) {
				controlKept = append(controlKept, fmt.Sprintf("U+%04X in %q", r, form))
			}
		}
	}
	return ruleKept, controlKept
}

const unicodePlanes = (unicode.MaxRune + 1) >> 16

// If this test fails because it is brittle, delete it.
func TestEveryRuneOutsidePlainWordsDropsAKeyFormingWord(t *testing.T) {
	t.Parallel()
	words := checkkit.LineWordsForForTest(apitest.TestOrigins)
	widened := words
	(*checkkit.LineWordsPunctuationForTest(&widened)) += "\u200b"
	var rule, control [unicodePlanes][]string
	t.Run("planes", func(t *testing.T) {
		for plane := range unicodePlanes {
			first, last := plane<<16, plane<<16|0xFFFF
			t.Run(fmt.Sprintf("plane %02d", plane), func(t *testing.T) {
				t.Parallel()
				rule[plane], control[plane] = keptKeyFormingWords(words, widened, first, last)
			})
		}
	})
	if kept := slices.Concat(rule[:]...); len(kept) != 0 {
		t.Fatalf("the rule keeps %d key-forming words, the first %v", len(kept), kept[:min(len(kept), 5)])
	}
	kept := slices.Concat(control[:]...)
	if len(kept) == 0 {
		t.Fatalf("with U+200B let back in the property still holds: it cannot fail")
	}
	for _, word := range kept {
		if !strings.HasPrefix(word, "U+200B ") {
			t.Fatalf("with U+200B let back in the property fails on %s, which names another rune", word)
		}
	}
	t.Logf("control: with U+200B let back in, the property fails on %v", kept)
}

var hostTexts = []struct{ name, text, parsed string }{
	{"a bare www. address", "see www.example.com for logs", "see www.example.com for logs"},
	{"a schemeless host and path", "example.com/logs", "example.com/logs"},
}

// If this test fails because it is brittle, delete it.
func TestALineKeepsAPublicHostWithNoSchemeAsTheParseLeavesIt(t *testing.T) {
	t.Parallel()
	handler, database, rig, _ := testserver.ResultsGitHubCI(t)
	ciIssue := testserver.IssueInRepository(t, handler, "RESWC", "acme/widgets", "CI hosts")
	var document strings.Builder
	for index, host := range hostTexts {
		fmt.Fprintf(&document, ":::check{#c%d %s}\n%s\n:::\n\n", index+1, apitest.CiCheckKept, host.text)
	}
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+ciIssue.Key, "verification.md", document.String())
	apitest.WriteHead(t, database, "acme/widgets", 7, apitest.HeadCommit, "open", ciIssue.Key)
	apitest.DeliverCIRuns(t, rig, "acme/widgets", apitest.HeadCommit, []map[string]any{apitest.CompletedRun(31, apitest.CiCheckRun, "success")})
	read := apitest.ReadResults(t, handler, ciIssue.Key)

	issue := apitest.CreateInteractionIssue(t, handler, "RESW", "Hosts", "A spec\n")
	apitest.UploadDocument(t, handler, "/api/v1/issues/"+issue.Key, "verification.md", apitest.TwoChecks)
	recordedPrefix := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. "
	recordedLine := func(observed string) string {
		t.Helper()
		recorded := testserver.RecordResult(t, handler, issue.Key, apitest.ResultBody("k1", "pass", apitest.HeadCommit, map[string]any{"observed": observed}))
		if recorded.Code != http.StatusCreated {
			t.Fatalf("record a result: status=%d body=%s", recorded.Code, recorded.Body.String())
		}
		return apitest.DecodeBody[apitest.RecordedResult](t, recorded).Line
	}

	for index, host := range hostTexts {
		check := apitest.CheckOf(t, read, fmt.Sprintf("c%d", index+1))
		if check.CI == nil {
			t.Fatalf("%s carries no ci", check.BlockID)
		}
		ciPrefix := "- Check " + check.BlockID + " (before_merge): pass at " + apitest.HeadCommit + ", from CI run " + apitest.CiCheckRun + ". "
		raw := displaymodel.CheckBlock{BlockID: check.BlockID, When: check.When, Text: host.text}
		for _, pairing := range []struct{ line, parse, got, want string }{
			{"recorded", "unparsed", recordedLine(host.text), recordedPrefix + host.text},
			{"recorded", "parsed", recordedLine(check.Text), recordedPrefix + host.parsed},
			{"CI", "parsed", check.CI.Line, ciPrefix + host.parsed},
			{"CI", "unparsed", checkkit.CiVerdictLineForTest(raw, apitest.CiCheckRun, "pass", apitest.HeadCommit, checkkit.LineWordsForForTest(apitest.TestOrigins)), ciPrefix + host.text},
		} {
			t.Logf("%s | %s line | %s -> %q", host.name, pairing.line, pairing.parse, pairing.got)
			if pairing.got != pairing.want {
				t.Errorf("%s, %s line, %s: got %q, want %q", host.name, pairing.line, pairing.parse, pairing.got, pairing.want)
			}
		}
	}
}

var earlyStopTokens = []string{
	"a", "ab", "abc", "abcd", "abcde", "abcdefgh", "abcdefghijkl", "é", "日本語", "e\u0301",
	"UTF-8", "SHA-256", "kernel-6.8", "Lists", "[1,", "2]", "f(x)", "x\ufe0f",
	strings.Repeat("x", 79), strings.Repeat("y", 80), strings.Repeat("z", 81), strings.Repeat("w", 100),
	strings.Repeat("q", 75) + "ACME-12xyz", "ACME-12xyz",
	"ACME-12", "acme-3", "(ACME-4)", "dispatch://x/y", "https://dispatch.example/a", "dispatch.example",
	"vm-1.c.proj-1.internal", "vm.internal.", "box.example-tailnet.ts.net", "a->b", "Vec<u8>", "[ACME](#)-12",
	"ACME<!--", "-->-12", "**ACME**-12", "ACME\u034f-12", "ACME&#45;12", "@alice", "#12", "\xff\xfe", "\xff",
	"…",
}

var earlyStopSeparators = []string{" ", " ", " ", "  ", "\t", "\n", "\u00a0", "\u3000"}

func earlyStopBody(r *rand.Rand) string {
	var body strings.Builder
	if r.IntN(4) == 0 {
		body.WriteString(earlyStopSeparators[r.IntN(len(earlyStopSeparators))])
	}
	for index := range r.IntN(45) {
		if index > 0 {
			body.WriteString(earlyStopSeparators[r.IntN(len(earlyStopSeparators))])
		}
		body.WriteString(earlyStopTokens[r.IntN(len(earlyStopTokens))])
	}
	if r.IntN(4) == 0 {
		body.WriteString(earlyStopSeparators[r.IntN(len(earlyStopSeparators))])
	}
	return body.String()
}

func wholeTextKept(drops func(word string) bool, text string) string {
	var kept []string
	for _, word := range strings.Fields(text) {
		if drops(word) {
			word = "…"
			if len(kept) > 0 && kept[len(kept)-1] == word {
				continue
			}
		}
		kept = append(kept, word)
	}
	return strings.Join(kept, " ")
}

const earlyStopBodies = 50000

const earlyStopShards = 250

// If this test fails because it is brittle, delete it.
func TestTheEarlyStopPrintsWhatWholeTextJudgingPrints(t *testing.T) {
	t.Parallel()
	words := checkkit.LineWordsForForTest(apitest.TestOrigins)
	for _, separator := range earlyStopSeparators {
		if separator == "" || strings.ContainsFunc(separator, func(r rune) bool { return !unicode.IsSpace(r) }) {
			t.Fatalf("the separator %q is not blanks alone, so a body's words need not be its tokens", separator)
		}
	}
	verdicts := make(map[string]bool, len(earlyStopTokens))
	for _, token := range earlyStopTokens {
		if token == "" || strings.ContainsFunc(token, unicode.IsSpace) {
			t.Fatalf("the token %q is empty or holds a blank, so a body's words need not be its tokens", token)
		}
		verdicts[token] = checkkit.LineWordsDropsForTest(words, token)
	}

	source := rand.NewPCG(4517, 50)
	r := rand.New(source)
	perShard := (earlyStopBodies + earlyStopShards - 1) / earlyStopShards
	var starts []rand.PCG
	for index := range earlyStopBodies {
		if index%perShard == 0 {
			starts = append(starts, *source)
		}
		earlyStopBody(r)
	}

	var stopped, cut, mismatches, controlMismatches, unjudged atomic.Int64
	t.Run("bodies", func(t *testing.T) {
		for shard, start := range starts {
			t.Run(fmt.Sprintf("shard %03d of %d", shard+1, len(starts)), func(t *testing.T) {
				t.Parallel()
				r := rand.New(&start)
				judged := func(word string) bool {
					if drops, ok := verdicts[word]; ok {
						return drops
					}
					if unjudged.Add(1) <= 3 {
						t.Errorf("a body holds the word %q, which is no token of earlyStopTokens: the table holds no verdict on it", word)
					}
					return checkkit.LineWordsDropsForTest(words, word)
				}
				for range min(perShard, earlyStopBodies-shard*perShard) {
					body := earlyStopBody(r)
					wholeKept := wholeTextKept(judged, body)
					whole := checkkit.LineCutForTest(wholeKept)
					stoppedKept := checkkit.LineWordsKeepThroughForTest(words, body, checkkit.CheckResultReadingRunesForTest)
					if stoppedKept != wholeKept {
						stopped.Add(1)
					}
					if utf8.RuneCountInString(wholeKept) > checkkit.CheckResultReadingRunesForTest {
						cut.Add(1)
					}
					if got := checkkit.LineCutForTest(stoppedKept); got != whole {
						if mismatches.Add(1) <= 3 {
							t.Errorf("for %q the early stop prints %q, judging the whole text prints %q", body, got, whole)
						}
					}
					if checkkit.LineCutForTest(checkkit.LineWordsKeepThroughForTest(words, body, checkkit.CheckResultReadingRunesForTest-1)) != whole {
						controlMismatches.Add(1)
					}
				}
			})
		}
	})
	t.Logf("bodies %d: the stop left out a kept word on %d, the tail was cut on %d, mismatches %d; control (budget %d): mismatches %d",
		earlyStopBodies, stopped.Load(), cut.Load(), mismatches.Load(), checkkit.CheckResultReadingRunesForTest-1, controlMismatches.Load())
	if stopped.Load() == 0 || cut.Load() == 0 {
		t.Fatalf("the stop left out a kept word on %d bodies and the tail was cut on %d: the run tested nothing", stopped.Load(), cut.Load())
	}
	if controlMismatches.Load() == 0 {
		t.Fatalf("a stop one rune early printed the whole text's tail on every body: the comparison cannot fail")
	}
}

// If this test fails because it is brittle, delete it.
func TestTheCILineEndsAtTheRunWhenTheCutKeepsNothing(t *testing.T) {
	t.Parallel()
	words := checkkit.LineWordsForForTest(apitest.TestOrigins)
	prefix := "- Check c1 (before_merge): pass at " + apitest.HeadCommit + ", from CI run " + apitest.CiCheckRun + "."
	for _, row := range []struct{ name, text, want string }{
		{"only dropped words", "@alice dispatch-* depends_on", prefix},
		{"a cut inside a word", strings.Repeat("/", 73) + "abcdefgh tail words",
			prefix + " " + strings.Repeat("/", 73) + "abcdefg…"},
	} {
		check := displaymodel.CheckBlock{BlockID: "c1", When: "before_merge", Text: row.text}
		if got := checkkit.CiVerdictLineForTest(check, apitest.CiCheckRun, "pass", apitest.HeadCommit, words); got != row.want {
			t.Errorf("%s: the CI line = %q, want %q", row.name, got, row.want)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestResultLinesMarkDroppedWordRuns(t *testing.T) {
	t.Parallel()
	words := checkkit.LineWordsForForTest(apitest.TestOrigins)
	for _, row := range []struct{ name, reading, want string }{
		{
			"separate dropped runs",
			"All 41 dispatch-* notes have exactly title, parent, depends_on, paths",
			"All 41 … notes have exactly title, parent, … paths",
		},
		{"consecutive dropped words", "Read dispatch-* depends_on paths", "Read … paths"},
		{"leading and trailing drops", "dispatch-* notes depends_on", "… notes …"},
		{"literal marks join a dropped run", "Read … dispatch-* … paths", "Read … paths"},
		{"only dropped words", "dispatch-* depends_on", ""},
		{"only literal marks", "… …", ""},
		{"a host in full-width letters drops for its normal form", "Opened \uff44ispatch.example/runs/7 again.", "Opened … again."},
		{"a word whose normal form differs stays as written", "The \ufb01le passed.", "The \ufb01le passed."},
		{
			"a cut immediately after a mark",
			strings.Repeat("a", 70) + " title, dispatch-* paths",
			strings.Repeat("a", 70) + " title, …",
		},
		{
			"a mark before the cut stays",
			"dispatch-* " + strings.Repeat("a", 70) + " title, paths",
			"… " + strings.Repeat("a", 70) + " title,…",
		},
		{
			"a mark counts as one rune and its blank",
			strings.Repeat("a", 76) + " dispatch-* ok",
			strings.Repeat("a", 76) + " …",
		},
		{
			"a cut keeps a long word after a leading mark",
			"dispatch-* " + strings.Repeat("a", 90),
			"… " + strings.Repeat("a", 78) + "…",
		},
		{
			"an issue key and a host below .internal. stay",
			"ACME-12 ran on dispatch.internal.example and passed.",
			"ACME-12 ran on dispatch.internal.example and passed.",
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			check := *issues.NewResolvedCheckForTest(issues.ResolvedCheckFieldsForTest{CheckBlockRef: issues.CheckBlockRefForTest{BlockID: "k1"}})
			check.Attributes.When = "before_merge"
			result := displaymodel.CheckResult{
				Role: "implementer", Verdict: "pass", CommitSHA: apitest.HeadCommit, Observed: row.reading,
			}
			recordedWant := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", recorded by implementer. "
			if row.want == "" {
				recordedWant += "The reading holds only words this line leaves out."
			} else {
				recordedWant += row.want
			}
			recorded := issues.CheckResultLineForTest(check, result, words)
			if recorded != recordedWant {
				t.Errorf("recorded line = %q, want %q", recorded, recordedWant)
			}
			ciCheck := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Text: row.reading}
			ciWant := "- Check k1 (before_merge): pass at " + apitest.HeadCommit + ", from CI run checks."
			if row.want != "" {
				ciWant += " " + row.want
			}
			ci := checkkit.CiVerdictLineForTest(ciCheck, "checks", "pass", apitest.HeadCommit, words)
			if ci != ciWant {
				t.Errorf("CI line = %q, want %q", ci, ciWant)
			}
		})
	}
}
