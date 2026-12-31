package joblogrefusals

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// classesOf answers Scan's records for lines, one a line, each as "class credential", with Scan's
// error.
func classesOf(t *testing.T, lines ...string) ([]string, error) {
	t.Helper()
	records, err := Scan(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	shown := make([]string, 0, len(records))
	for _, r := range records {
		shown = append(shown, r.Class+" "+r.Credential)
	}
	return shown, err
}

// scanLines answers classesOf's records, and fails the test on any error.
func scanLines(t *testing.T, lines ...string) []string {
	t.Helper()
	got, err := classesOf(t, lines...)
	if err != nil {
		t.Fatalf("Scan answered %v", err)
	}
	return got
}

// repeat answers n copies of record.
func repeat(record string, n int) []string {
	return slices.Repeat([]string{record}, n)
}

// A real Actions job whose token GitHub refused at the primary limit (testdata/actions-token-refusal.txt)
// holds five refused answers, each a record of the installation GitHub named with no id.
func TestScanCountsAnActionsTokensRefusals(t *testing.T) {
	log, err := os.Open("testdata/actions-token-refusal.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	records, err := Scan(log)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range records {
		got = append(got, r.Class+" "+r.Credential)
	}
	if want := repeat("primary installation", 5); !slices.Equal(got, want) {
		t.Fatalf("Scan = %q, want %q", got, want)
	}
}

// Each shape a client prints GitHub's refusal in is a record under the class the one rule
// (decide, testdata/refusal-cases.tsv) gives its evidence, with the credential its words name; a
// line that holds no evidence of a GitHub refusal, or evidence the rule rules out (a permission
// message, a status other than 403 or 429, another host's URL, a quoted line), is none. Each line
// stands alone in a failed job's step. A mark line outside the mark step is a copy whose mark the
// job lost: a record, with ErrMarksLost.
//
// Changed on purpose from the scanner before the one rule (each counted nothing there): a line
// that states GitHub's limit sentence or a secondary limit's words anywhere in it ("lane-state: ...
// GitHub API rate limit exceeded", a logfmt error, a fixture line, the bare sentence); curl's 429
// with no URL; a bare "Too Many Requests"; and a mark of a class this reader does not know outside
// the mark step. The red team's R3 (POLL, 27 Dec) has a 403, a 429 or the words of a limit with no
// class decided be unclassified or the class its words give, never clean: a failed job's log that
// prints them is read as refused, and an over-count is visible where a drop is not.
//
// Mutants: decide's permission rule removed (the permission rows scan to a record; fails); its
// status rule removed (the 500 and 503 rows count; fails); its host rule removed (gitlab's and
// GHE's rows count; fails); git's RPC failed form removed (curl 92 is unclassified; fails); the
// GraphQL RATE_LIMITED form read anywhere (Dispatch's own 'RATE_LIMITED' row counts; fails).
func TestEachShapeAClientPrintsScansToItsClass(t *testing.T) {
	for _, c := range []struct {
		line, want string
		lost       bool
	}{
		{"gh: API rate limit exceeded for installation ID 171974194. (HTTP 403)", "primary installation:171974194", false},
		{"gh: API rate limit exceeded for user ID 42. (HTTP 403)", "primary user:42", false},
		{"##[error]gh: API rate limit exceeded for installation. If you reach out (HTTP 403)", "primary installation", false},
		{"gh: API rate limit exceeded for 203.0.113.9. (HTTP 403)", "primary unknown", false},
		{"GitHub API: gh: API rate limit exceeded for installation ID 177587978. (HTTP 403)", "primary installation:177587978", false},
		{"gh: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (HTTP 403)", "secondary unknown", false},
		{"gh: You have triggered an abuse detection mechanism. Please wait a few minutes before you try again. (HTTP 403)", "secondary unknown", false},
		{"HttpError: SecondaryRateLimit detected for request POST /repos/{owner}/{repo}/issues", "secondary unknown", false},
		{"GraphQL: API rate limit already exceeded for installation ID 170684165. (RATE_LIMITED)", "primary installation:170684165", false},
		{"GraphQL: API rate limit exceeded for user ID 3.", "primary user:3", false},
		{"gh: API rate limit already exceeded for installation ID 170684165.", "primary installation:170684165", false},
		{"failed to get run: HTTP 403: API rate limit exceeded for installation ID 177587497. (https://api.github.com/repos/acme/widgets/actions/runs/1)", "primary installation:177587497", false},
		{"##[error]HTTP 429: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (https://api.github.com/repos/acme/widgets/pulls)", "secondary unknown", false},
		{"HTTP 403: API rate limit exceeded for user ID 5. (https://api.github.com/graphql)", "primary user:5", false},
		{"GitHub API: HTTP 403: API rate limit exceeded for installation. If you reach out, please review our Terms of Service (https://docs.github.com/en/site-policy) (https://api.github.com/repos/acme/widgets/pulls/7)", "primary installation", false},
		{"fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429", "git_transport unknown", false},
		{"error: RPC failed; HTTP 429 curl 22 The requested URL returned error: 429", "git_transport unknown", false},
		{"error: RPC failed; HTTP 429 curl 92 HTTP/2 stream 5 was not closed cleanly: CANCEL (err 8)", "git_transport unknown", false},
		{"##[error]fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429", "git_transport unknown", false},
		{"warning: rate limited, waiting 30 seconds before retry", "git_transport unknown", false},
		{"##[error]pin-move: gh could not read the check changes of #14848 with GH_CHECKS_TOKEN: gh: API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID 4C16:3A1F9B:1B2C3D4:4E5F6A7:6B284E1A and timestamp 2026-12-20 21:52:03 UTC. (HTTP 403)", "primary installation", false},
		{"##[warning]Failed to load repository properties: Request failed: HttpError: API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID 0400:2B9E1C:5A6B7C8:9D0E1F2:6741A0B3 and timestamp 2025-11-22 10:15:31 UTC.", "primary installation", false},
		{"##[error]API rate limit exceeded for installation ID 171974194.", "primary installation:171974194", false},
		{"RequestError [HttpError]: API rate limit exceeded for installation ID 177587978.", "primary installation:177587978", false},
		{"build: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. If you reach out to GitHub Support for help, please include the request ID 1440:6B63A:1C5BBB2:51AE5D4:6B284D83.", "secondary unknown", false},
		{"gh: Too Many Requests (HTTP 429)", "unclassified unknown", false},
		{"gh: API rate limit exceeded for installation ID 170684165. (HTTP 429)", "primary installation:170684165", false},
		{"##[error]HTTP 429: Too Many Requests (https://api.github.com/repos/acme/widgets/pulls)", "unclassified unknown", false},
		{"HttpError: Too Many Requests", "unclassified unknown", false},
		{"RequestError [HttpError]: Too Many Requests", "unclassified unknown", false},
		{"##[error]Too Many Requests", "unclassified unknown", false},
		{"GraphQL: Request refused. (RATE_LIMITED)", "unclassified unknown", false},
		// Changed on purpose: none before the one rule.
		{"lane-state: run 9 could not be read: GitHub API rate limit exceeded, reset 2026-12-20T22:00:00Z", "primary unknown", false},
		{"time=2026-12-22T10:00:00Z level=WARN msg=refused repo=o/r error=\"You have exceeded a secondary rate limit\"", "secondary unknown", false},
		{"time=2026-12-22T10:00:00Z level=WARN repo=acme/widgets RATE_LIMITED: API rate limit exceeded for installation", "primary unknown", false},
		{"curl: (22) The requested URL returned error: 429", "unclassified unknown", false},
		{"error: The requested URL returned error: 429", "unclassified unknown", false},
		{"API rate limit exceeded for installation ID 171974194.", "primary installation:171974194", false},
		{"    fixture: API rate limit exceeded for installation, request ID none", "primary unknown", false},
		{"Too Many Requests", "unclassified unknown", false},
		{"##[error]Too Many Requests for the cache", "unclassified unknown", false},
		{"github-rate-refusal class=secondary credential=installation:177587978", "secondary installation:177587978", true},
		{"github-rate-refusal class=git_transport", "git_transport unknown", true},
		{"github-rate-refusal class=unclassified credential=installation:170684165", "unclassified installation:170684165", true},
		{"github-rate-refusal class=secondary credential=installation:170684165 request=1440:6B63A:1C5BBB2:51AE5D4:6B284D83", "secondary installation:170684165", true},
		{"github-rate-refusal class=git credential=actions-job-token", "unclassified actions-job-token", true},
		{"github-rate-refusal class=graphql credential=installation:170684165", "unclassified installation:170684165", true},
		// None, as before.
		{"dispatch answered /api/v1/projects/ACME/membership 429 with the code 'RATE_LIMITED'", "", false},
		{"    limits_test.go:88: gh: API rate limit exceeded for installation ID 171974194. (HTTP 403)", "", false},
		{"fatal: unable to access 'https://gitlab.example.com/x.git/': The requested URL returned error: 429", "", false},
		{"Error response from daemon: toomanyrequests: You have reached your pull rate limit.", "", false},
		{"gh: Resource not accessible by integration (HTTP 403)", "", false},
		{"GraphQL: Could not resolve to a Repository with the name 'acme/gone'. (repository)", "", false},
		{"echo github-rate-refusal class=primary credential=actions-job-token", "", false},
		{"HTTP 403: API rate limit exceeded for installation ID 177587497. (https://ghe.example.com/api/v3/repos/acme/widgets)", "", false},
		{"HTTP 403: Resource not accessible by integration (https://api.github.com/repos/acme/widgets/issues)", "", false},
		{"HTTP 500: API rate limit exceeded for installation ID 177587497. (https://api.github.com/repos/acme/widgets)", "", false},
		{"gh: Resource not accessible by integration", "", false},
		{"gh: Too Many Requests (HTTP 503)", "", false},
		{"gh: API rate limit settings could not be read", "", false},
		{"GraphQL: API rate limit settings are hidden from this token. (viewer)", "", false},
	} {
		lines := slices.Concat(runStep("bash .github/scripts/publish.sh"), []string{"2026-12-28T03:00:01.0000000Z " + c.line,
			"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})
		got, err := classesOf(t, lines...)
		var want []string
		if c.want != "" {
			want = []string{c.want}
		}
		if lost := errors.Is(err, ErrMarksLost); !slices.Equal(got, want) || lost != c.lost || err != nil && !lost {
			t.Errorf("%q: Scan = %q, %v; want %q, marks lost %v", c.line, got, err, want, c.lost)
		}
	}
}

// A mark is one record with its copy and with the mark the mark step prints of the same line,
// joined with GitHub's words for the answer by the words it carries; a mark line in the header of
// a run step is the step's script, no mark. A mark a failed test prints from its fixtures, with no
// mark step to print it, is a copy whose mark the job lost: a record, with ErrMarksLost.
//
// Changed on purpose: the second case counted nothing before. A mark line outside the mark step is
// never dropped (R2: no rule takes a record away); the census reads the job as unknown, and the
// fixture's over-count is visible where a drop of a real copy would not be.
//
// Mutants: the header's lines read (the header's secondary mark counts; fails); a copy not joined
// with its file mark (two records; fails); the copy with no file mark not a loss (the second case
// answers nil; fails).
func TestAMarkIsOneRecordWithItsCopyAndAFixturesMarkIsALoss(t *testing.T) {
	words := "gh: API rate limit exceeded for installation. If you reach out to GitHub Support (HTTP 403)"
	passing := scanLines(t,
		"2026-12-20T21:49:38.4865312Z ##[group]Run bash .github/scripts/ci-lane-state.sh read",
		"2026-12-20T21:49:38.4866143Z bash .github/scripts/ci-lane-state.sh read",
		"2026-12-20T21:49:38.4876258Z shell: /usr/bin/bash --noprofile --norc -e -o pipefail {0}",
		"2026-12-20T21:49:38.4883861Z ##[endgroup]",
		"2026-12-20T21:49:45.1507657Z "+words,
		"2026-12-20T21:49:55.3000000Z github-rate-refusal class=primary credential=actions-job-token answer=1 words="+words,
		"2026-12-20T21:49:55.3000001Z ##[warning]class=primary credential=actions-job-token",
		"2026-12-20T21:49:56.0000000Z ci-lane-state: wrote 3 points",
		`2026-12-20T21:49:57.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		`2026-12-20T21:49:57.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		"2026-12-20T21:49:57.0000002Z github-rate-refusal class=secondary credential=header-copy",
		"2026-12-20T21:49:57.0000003Z shell: /usr/bin/bash -e {0}",
		"2026-12-20T21:49:57.0000004Z ##[endgroup]",
		"2026-12-20T21:49:57.1000000Z github-rate-refusal class=primary credential=actions-job-token answer=1 words="+words,
		"2026-12-20T21:49:58.0000000Z Cleaning up orphan processes",
	)
	if want := []string{"primary actions-job-token"}; !slices.Equal(passing, want) {
		t.Errorf("a passing job marked in its last step: Scan = %q, want %q", passing, want)
	}
	failedTest, err := classesOf(t,
		"2026-12-21T10:00:00.0000000Z ##[group]Run bash .github/scripts/ci-lane-state_test.sh",
		"2026-12-21T10:00:00.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-21T10:00:00.0000002Z ##[endgroup]",
		"2026-12-21T10:00:00.0000003Z FAIL: rate-limited run marks the passing job with a primary refusal",
		"2026-12-21T10:00:00.0000004Z github-rate-refusal class=primary credential=actions-job-token",
		"2026-12-21T10:00:00.0000005Z ::warning title=github-rate-refusal::class=primary credential=actions-job-token",
		"2026-12-21T10:00:01.0000000Z ##[error]Process completed with exit code 1.",
	)
	if want := []string{"primary actions-job-token"}; !slices.Equal(failedTest, want) || !errors.Is(err, ErrMarksLost) {
		t.Errorf("a failed test that prints a mark from its fixtures: Scan = %q, %v; want %q and marks lost", failedTest, err, want)
	}
}

// Each refused answer is one record under its own credential, however a script's copy of its mark
// and GitHub's words for it are ordered in the step: legion's gh_wait_reset prints the mark before
// the refused run's words, and the copy joins the nearest print of its step that holds its words; a
// second refusal it does not mark is a record of its own words. A copy that carries no words (a
// mint's script that met no words of GitHub's) is a record of its own. Where no mark step ran, as
// in a job cancelled before it, each copy is still a record, and the job lost its marks.
//
// Changed on purpose: with no mark step, the deploy-app copy counted nothing before and now is a
// record with ErrMarksLost (R2: a record is never taken away). The copies carry answer= and words=,
// the mark grammar of this change; a copy without them is TestAMarkWithNoIdentityIsARecordTheCensusCountsApart.
//
// Mutants: a copy joined with a print of another step (step 1's line count drops; fails); a copy
// joined with the farther of two prints (no change in count but the second record's class; see
// records_test); a copy without words joined by class (user:9's line lost; fails).
func TestScanCountsEachRefusedAnswerOnceUnderItsOwnCredential(t *testing.T) {
	words := "gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)"
	steps := []string{
		"2026-12-27T18:00:00.0000000Z ##[group]Run bash .github/scripts/read-runs.sh",
		"2026-12-27T18:00:00.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-27T18:00:00.0000002Z ##[endgroup]",
		"2026-12-27T18:00:01.0000000Z github-rate-refusal class=primary credential=installation:170684165 answer=1 words=" + words,
		"2026-12-27T18:00:01.0000001Z " + words,
		"2026-12-27T18:00:02.0000000Z " + words,
		"2026-12-27T18:00:02.0000001Z gh: You have exceeded a secondary rate limit. (HTTP 403)",
		"2026-12-27T18:00:03.0000000Z ##[group]Run bash .github/scripts/mint.sh",
		"2026-12-27T18:00:03.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-27T18:00:03.0000002Z ##[endgroup]",
		"2026-12-27T18:00:04.0000000Z gh: API rate limit exceeded for user ID 9. (HTTP 403)",
		"2026-12-27T18:00:05.0000000Z github-rate-refusal class=secondary credential=app-key:deploy-app answer=2",
	}
	markStep := []string{
		`2026-12-27T18:00:06.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		`2026-12-27T18:00:06.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		"2026-12-27T18:00:06.0000002Z shell: /usr/bin/bash -e {0}",
		"2026-12-27T18:00:06.0000003Z ##[endgroup]",
		"2026-12-27T18:00:06.1000000Z github-rate-refusal class=primary credential=installation:170684165 answer=1 words=" + words,
		"2026-12-27T18:00:06.1000001Z github-rate-refusal class=secondary credential=app-key:deploy-app answer=2",
	}
	want := []string{"primary installation:170684165", "primary installation:170684165", "secondary unknown", "primary user:9", "secondary app-key:deploy-app"}
	if got := scanLines(t, slices.Concat(steps, markStep)...); !slices.Equal(got, want) {
		t.Errorf("with the mark step: Scan = %q, want %q", got, want)
	}
	got, err := classesOf(t, steps...)
	if !slices.Equal(got, want) || !errors.Is(err, ErrMarksLost) {
		t.Errorf("with no mark step: Scan = %q, %v; want %q and marks lost", got, err, want)
	}
}

// A script that met a 403 or 429 it could not classify (its body cut or absent, with no remaining
// 0 and no Retry-After) marks it class=unclassified, the class the census reads as that
// credential's hour unknown: the mark's record keeps its credential and the class GitHub's words
// give, here none, so unclassified; never dropped and never read as clean. The script's copy joins
// only the print that holds its words, not another answer's. Mutants: unclassified left out of the
// mark grammar (the mark's credential is lost; fails); the copy joined with the primary words (one
// record; fails).
func TestScanCountsAnUnclassifiedMarkUnderItsOwnClassAndCredential(t *testing.T) {
	steps := []string{
		"2026-12-28T03:00:00.0000000Z ##[group]Run bash .github/scripts/read-runs.sh",
		"2026-12-28T03:00:00.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-28T03:00:00.0000002Z ##[endgroup]",
		"2026-12-28T03:00:01.0000000Z gh: Forbidden (HTTP 403)",
		"2026-12-28T03:00:01.0000001Z github-rate-refusal class=unclassified credential=installation:170684165 answer=1 words=gh: Forbidden (HTTP 403)",
		"2026-12-28T03:00:02.0000000Z gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)",
		`2026-12-28T03:00:03.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		`2026-12-28T03:00:03.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		"2026-12-28T03:00:03.0000002Z shell: /usr/bin/bash -e {0}",
		"2026-12-28T03:00:03.0000003Z ##[endgroup]",
		"2026-12-28T03:00:03.1000000Z github-rate-refusal class=unclassified credential=installation:170684165 answer=1 words=gh: Forbidden (HTTP 403)",
	}
	if got, want := scanLines(t, steps...), []string{"unclassified installation:170684165", "primary installation:170684165"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

// A job that took a minted App token runs the mark step whether or not a refusal was met, so its
// log is read: a refused mint is one record, by the mark the mint's script wrote, joined with
// GitHub's words by the words it carries, and a job whose mint was answered holds none. Mutants:
// the mint step's own copy of the mark not joined with its file mark (two records; fails); the
// copy not joined with GitHub's words (two records; fails).
func TestScanCountsARefusedMintByItsMarkAndAnAnsweredMintNone(t *testing.T) {
	mintStep := []string{
		"2026-12-27T18:00:00.0000000Z ##[group]Run .github/scripts/deploy-app-token.sh",
		"2026-12-27T18:00:00.0000001Z .github/scripts/deploy-app-token.sh",
		"2026-12-27T18:00:00.0000002Z shell: /usr/bin/bash --noprofile --norc -e -o pipefail {0}",
		"2026-12-27T18:00:00.0000003Z ##[endgroup]",
	}
	markStep := []string{
		`2026-12-27T18:00:03.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		`2026-12-27T18:00:03.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		"2026-12-27T18:00:03.0000002Z shell: /usr/bin/bash -e {0}",
		"2026-12-27T18:00:03.0000003Z ##[endgroup]",
	}
	primaryMark := "github-rate-refusal class=primary credential=app-key:deploy-app answer=1 words=API rate limit exceeded for installation ID 176680058."
	bareMark := "github-rate-refusal class=secondary credential=app-key:settings-app answer=1 words=curl: (22) The requested URL returned error: 429"
	for _, c := range []struct {
		name   string
		answer []string
		marks  []string
		want   []string
	}{
		{"a mint GitHub answered", []string{"2026-12-27T18:00:02.0000000Z Minted the App token."}, nil, nil},
		{"a mint refused at the primary limit", []string{
			`2026-12-27T18:00:02.0000000Z {"message":"API rate limit exceeded for installation ID 176680058.","documentation_url":"https://docs.github.com/rest/overview/resources-in-the-rest-api#rate-limiting","status":"403"}`,
			"2026-12-27T18:00:02.0000001Z " + primaryMark,
			"2026-12-27T18:00:02.0000002Z ##[warning]class=primary credential=app-key:deploy-app",
			"2026-12-27T18:00:02.0000003Z ##[error]Process completed with exit code 22.",
		}, []string{"2026-12-27T18:00:03.1000000Z " + primaryMark}, []string{"primary app-key:deploy-app"}},
		{"a mint refused with a bare 429", []string{
			"2026-12-27T18:00:02.0000000Z curl: (22) The requested URL returned error: 429",
			"2026-12-27T18:00:02.0000001Z " + bareMark,
			"2026-12-27T18:00:02.0000002Z ##[error]Process completed with exit code 22.",
		}, []string{"2026-12-27T18:00:03.1000000Z " + bareMark}, []string{"secondary app-key:settings-app"}},
	} {
		lines := slices.Concat(mintStep, c.answer, markStep, c.marks, []string{"2026-12-27T18:00:04.0000000Z Cleaning up orphan processes"})
		if got := scanLines(t, lines...); !slices.Equal(got, c.want) {
			t.Errorf("%s: Scan = %q, want %q", c.name, got, c.want)
		}
	}
}

// A failed job's log that quotes refusal text in a quoted line holds no refusal: a go test failure
// naming its fixtures, a shell's trace, a diff of a fixture file. Mutant: the quoted lines not
// skipped (the trace's, the go test's and the diff's lines count; fails).
//
// Changed on purpose: a shell test that prints a stub's output ("ci-lane-state: ... gh: API rate
// limit exceeded for installation (HTTP 403)") and a mark from its fixtures held none before; it
// is now TestAStubsWordsInAFailedTestAreRecordsAndItsMarkALoss. Its lines are not quoted lines: the
// log cannot tell them from a script's own report of a refusal, and the one rule counts both
// (R3: never clean where a 403 and the limit's words are printed).
func TestScanCountsNothingAFailedTestQuotes(t *testing.T) {
	for name, lines := range map[string][]string{
		"go test failure naming a fixture": {
			"2026-12-21T10:00:00.0000000Z --- FAIL: TestClassifyNamesEachFormOfRefusal (0.00s)",
			`2026-12-21T10:00:00.0000001Z     scan_test.go:46: Classify("gh: API rate limit exceeded for installation ID 171974194. (HTTP 403)") = "", "", false`,
			`2026-12-21T10:00:00.0000002Z     scan_test.go:47: body {"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for user ID 1."}]}`,
			"2026-12-21T10:00:00.0000003Z FAIL",
		},
		"set -x trace of a stub": {
			"2026-12-21T10:00:00.0000000Z + printf '%s\\n' 'gh: API rate limit exceeded for installation (HTTP 403)'",
			"2026-12-21T10:00:00.0000001Z ++ echo '{\"type\":\"RATE_LIMITED\",\"message\":\"API rate limit already exceeded for user ID 1.\"}'",
			"2026-12-21T10:00:01.0000001Z ##[error]Process completed with exit code 1.",
		},
		"diff of a fixture file": {
			`2026-12-21T10:00:00.0000000Z +{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 170684165."}]}`,
			"2026-12-21T10:00:00.0000001Z -gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)",
			"2026-12-21T10:00:00.0000002Z +fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429",
		},
	} {
		if got := scanLines(t, lines...); len(got) != 0 {
			t.Errorf("%s: Scan = %q, want none", name, got)
		}
	}
}

// fixtureDiffLine is line 2243 of the log of theorem-labs/machcsl-linux-task's job 163520312835
// (30 Dec 2026): a unittest failure's diff of a test's fake git error, after the process prefix
// "[0] " that the test runner puts before each line of its first process. Its "+" quotes the
// fixture, and the fixture names installation ID 7, a test's value. The reader at 121d292f counted
// it a primary refusal of installation:7 (INFRA-3663).
const fixtureDiffLine = "2026-12-30T19:48:24.8294500Z [0] +   'refs/tags/linux-grade-code/" +
	"cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc']] : " +
	"git --literal-pathspecs ls-tree: exit 128: remote: API rate limit exceeded for installation ID 7."

// A failed test's diff of its fixture, after the test runner's process prefix, is no refusal: the
// line is quoted, and the installation it names is a test's. Each rule takes away a line alone: the
// same quoted line naming a real installation is a quote, and the same line with no diff mark
// naming a test's installation is a test's value. The same line with no diff mark naming a real
// installation is a refusal. Mutants: neither rule (line 2243 is a primary record of
// installation:7; fails); the process prefix not read before a diff's mark (the quoted line naming
// 170684165 counts; fails); no test-value rule (the line with no diff mark naming 7 counts; fails).
func TestAFixtureInAFailedTestsDiffIsNoRefusal(t *testing.T) {
	realLine := strings.Replace(fixtureDiffLine, "installation ID 7.", "installation ID 170684165.", 1)
	unquoted := func(line string) string { return strings.Replace(line, "[0] +   ", "[0]    ", 1) }
	for _, c := range []struct {
		name, line string
		want       []string
	}{
		{"line 2243 of job 163520312835", fixtureDiffLine, nil},
		{"the quoted line naming a real installation", realLine, nil},
		{"the line with no diff mark naming a test's installation", unquoted(fixtureDiffLine), nil},
		{"the line with no diff mark naming a real installation", unquoted(realLine), []string{"primary installation:170684165"}},
	} {
		got := scanLines(t, slices.Concat(runStep(`python3 -B "$GITHUB_WORKSPACE/dashboards/shard_tests.py" 0 1`), []string{
			c.line,
			"2026-12-30T19:48:24.8295677Z [0] fatal: Could not read from remote repository.",
			"2026-12-30T19:48:24.8365622Z ##[error]Process completed with exit code 1.",
		})...)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: Scan = %q, want %q", c.name, got, c.want)
		}
	}
}

// A diff's "+" or "-" after a test runner's process prefix ("[0] ", "[12] ") quotes a line, as it
// does at the start of a line. The same line with no diff mark is the process's own output, and a
// refusal there counts. Each line names a real installation, so only the quoted-line rule can take
// it away. Mutants: the prefix not read before a diff's mark (the quoted rows count; fails); the
// prefix read as a quote with no diff mark after it (the plain rows count nothing; fails).
func TestADiffMarkAfterAProcessPrefixQuotesTheLine(t *testing.T) {
	const fixture = "'refs/tags/linux-grade-code/cccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccccc']] : " +
		"git --literal-pathspecs ls-tree: exit 128: remote: API rate limit exceeded for installation ID 170684165."
	const gh = "gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)"
	for _, c := range []struct {
		line, want string
	}{
		{"[0] +   " + fixture, ""},
		{"[0] -   " + fixture, ""},
		{"[12] -" + gh, ""},
		{"[1] + gh: Too Many Requests (HTTP 429)", ""},
		{"[0]    " + fixture, "primary installation:170684165"},
		{"[12] " + gh, "primary installation:170684165"},
		{"[1] gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
	} {
		lines := slices.Concat(runStep(`python3 -B "$GITHUB_WORKSPACE/dashboards/shard_tests.py" 0 1`), []string{
			"2026-12-30T19:48:24.0000000Z " + c.line,
			"2026-12-30T19:48:25.0000000Z ##[error]Process completed with exit code 1.",
		})
		var want []string
		if c.want != "" {
			want = []string{c.want}
		}
		if got := scanLines(t, lines...); !slices.Equal(got, want) {
			t.Errorf("%q: Scan = %q, want %q", c.line, got, want)
		}
	}
}

// An installation ID below 1,000,000 is a test's value: the GitHub App installations here have
// nine-digit IDs (161692015, 170684165, 177587497, 177587978), and fixtures name 1, 7 or 12345. A
// line that names one is no refusal in any shape, quoted or not, and adds nothing to gh's print
// before it; the same line naming a real installation is a refusal. The ID counts in each form a
// line names an installation, in any case: GitHub's "installation ID 7", installation_id=7, JSON's
// "installation_id": 7, installation:7, INSTALLATION-ID: 7. A line that names a test's
// installation anywhere is a test's, whatever real installation it names too. A user ID is no
// installation, and a small one counts. The bound is 1,000,000: 999999 is a test's, 1000000 a real
// installation's. Mutants: no test-value rule (the small IDs count; fails); a bound above
// 1,000,000 (the 1000000 row counts nothing; fails); a bound below it (the 999999 row counts;
// fails); the rule read on a user ID (user:12345 counts nothing; fails); GitHub's form alone (the
// installation_id=7, "installation_id": 7, installation:7 rows count; fails); the line's first ID
// alone (the row naming 170684165 and then 7 counts; fails); the ID of the credential the line
// names alone (the row naming 7 and then GitHub's installation ID 170684165 counts; fails); case
// read (the INSTALLATION-ID row counts; fails).
func TestAnInstallationIDBelowAMillionIsATestsValue(t *testing.T) {
	for _, c := range []struct {
		lines, want []string
	}{
		{[]string{"gh: API rate limit exceeded for installation ID 7. (HTTP 403)"}, nil},
		{[]string{"API rate limit exceeded for installation ID 1."}, nil},
		{[]string{"GraphQL: API rate limit already exceeded for installation ID 12345. (RATE_LIMITED)"}, nil},
		{[]string{"git --literal-pathspecs ls-tree: exit 128: remote: API rate limit exceeded for installation ID 7."}, nil},
		{[]string{"##[error]HTTP 403: API rate limit exceeded for installation ID 999999. (https://api.github.com/repos/acme/widgets/pulls)"}, nil},
		{[]string{"gh: Forbidden (HTTP 403)", "API rate limit exceeded for installation ID 7."}, []string{"unclassified unknown"}},
		{[]string{"gh: API rate limit exceeded for installation ID 1000000. (HTTP 403)"}, []string{"primary installation:1000000"}},
		{[]string{"gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)"}, []string{"primary installation:170684165"}},
		{[]string{"git --literal-pathspecs ls-tree: exit 128: remote: API rate limit exceeded for installation ID 170684165."}, []string{"primary installation:170684165"}},
		{[]string{"gh: Forbidden (HTTP 403)", "API rate limit exceeded for installation ID 170684165."}, []string{"primary installation:170684165"}},
		{[]string{"gh: API rate limit exceeded for user ID 12345. (HTTP 403)"}, []string{"primary user:12345"}},
		{[]string{"installation_id=7 gh: API rate limit exceeded (HTTP 403)"}, nil},
		{[]string{"installation_id=170684165 gh: API rate limit exceeded (HTTP 403)"}, []string{"primary unknown"}},
		{[]string{`{"message": "API rate limit exceeded", "installation_id": 7}`}, nil},
		{[]string{`{"message": "API rate limit exceeded", "installation_id": 170684165}`}, []string{"primary unknown"}},
		{[]string{"refused installation:7 gh: API rate limit exceeded (HTTP 403)"}, nil},
		{[]string{"refused installation:170684165 gh: API rate limit exceeded (HTTP 403)"}, []string{"primary unknown"}},
		{[]string{"INSTALLATION-ID: 7 gh: API rate limit exceeded (HTTP 403)"}, nil},
		{[]string{"INSTALLATION-ID: 170684165 gh: API rate limit exceeded (HTTP 403)"}, []string{"primary unknown"}},
		{[]string{"installation_id=7 gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)"}, nil},
		{[]string{"installation_id=170684165 gh: API rate limit exceeded for installation ID 7. (HTTP 403)"}, nil},
	} {
		lines := slices.Concat(runStep("bash .github/scripts/publish.sh"), stamped("03:00:01", c.lines...),
			[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})
		if got := scanLines(t, lines...); !slices.Equal(got, c.want) {
			t.Errorf("%q: Scan = %q, want %q", c.lines, got, c.want)
		}
	}
}

// A JSON body whose message names a test's installation is a test's fixture as a whole: the line
// that names the installation takes away the body's other lines, those before it whose evidence
// waits for it (gh's indented "type": "RATE_LIMITED" member) and those after it (a REST body's
// "status": "403" member). The same bodies naming a real installation are its refusals, and a real
// body after a test's counts. Mutants: the body's waiting block kept (the GraphQL body of a test's
// installation reads one unclassified record; fails); the body's later lines read (the REST body
// of a test's installation reads one; fails); every later body taken away (the real body after a
// test's counts nothing; fails).
//
// A LIMIT this reader does not fix, written down here so that a reader of its records knows it: a
// line of the answer that is in no JSON body (gh's members printed with no "{" before them, curl's
// status line and headers before a body that holds no member before the message) waits for the
// next print of its step or counts on its own: the last row reads one unclassified record. It is an
// over-count, never a refusal dropped. That row pins the bound, and is no rule to keep.
func TestATestsInstallationTakesAwayItsJSONBody(t *testing.T) {
	graphQL := func(id string) []string {
		return []string{"{", `  "errors": [`, "    {", `      "type": "RATE_LIMITED",`,
			`      "message": "API rate limit exceeded for installation ID ` + id + `."`, "    }", "  ]", "}"}
	}
	rest := func(id string) []string {
		return []string{"{", `  "message": "API rate limit exceeded for installation ID ` + id + `.",`,
			`  "documentation_url": "https://docs.github.com/rest/overview/rate-limits-for-the-rest-api",`,
			`  "status": "403"`, "}"}
	}
	for _, c := range []struct {
		name        string
		lines, want []string
	}{
		{"GraphQL body of a test's installation", graphQL("7"), nil},
		{"REST body of a test's installation", rest("7"), nil},
		{"GraphQL body of a real installation", graphQL("170684165"), []string{"primary installation:170684165"}},
		{"REST body of a real installation", rest("170684165"), []string{"primary installation:170684165"}},
		{"a real body after a test's", slices.Concat(rest("7"), graphQL("170684165")), []string{"primary installation:170684165"}},
		{"LIMIT: gh's members with no body around them", []string{
			`      "type": "RATE_LIMITED",`,
			`      "message": "API rate limit exceeded for installation ID 7."`,
		}, []string{"unclassified unknown"}},
	} {
		got := scanLines(t, slices.Concat(runStep("bash .github/scripts/read-runs.sh"), stamped("03:00:01", c.lines...))...)
		if !slices.Equal(got, c.want) {
			t.Errorf("%s: Scan = %q, want %q", c.name, got, c.want)
		}
	}
}

// unittestLines are lines 1212 and 1870 of the log of theorem-labs/machcsl-linux-task's job
// 163520312835 (30 Dec 2026): Python unittest's report of a subtest whose label holds "Too Many
// Requests", as its verbose result line and as the head of its failure, after the test runner's
// process prefix "[1] ". The reader at 5106229f counted each an unclassified refusal (INFRA-3663).
var unittestLines = []string{
	"2026-12-30T19:43:53.0648465Z [1]   test_githubs_text_over_ssh_in_each_of_gits_forms_is_marked_and_no_line_counts_apart (test_release_tags.RefusalMarkTest.test_githubs_text_over_ssh_in_each_of_gits_forms_is_marked_and_no_line_counts_apart) [Too Many Requests on ssh's stderr] ... FAIL",
	"2026-12-30T19:47:25.0241659Z [1] FAIL: test_githubs_text_over_ssh_in_each_of_gits_forms_is_marked_and_no_line_counts_apart (test_release_tags.RefusalMarkTest.test_githubs_text_over_ssh_in_each_of_gits_forms_is_marked_and_no_line_counts_apart) [Too Many Requests on ssh's stderr]",
}

// A line of Python unittest's report names a test, and its words are no refusal: the verbose
// result line "NAME (DOTTED.PATH) [LABEL] ... RESULT" (ok, FAIL, ERROR, skipped REASON, expected
// failure, unexpected success) and the head of a failure "FAIL: NAME (DOTTED.PATH) [LABEL]" or
// "ERROR: ...", each with or without a label, a process prefix ("[1] ") and an indent. A skip's
// REASON is Python's repr of it ("skipped {reason!r}"): in single quotes, in double quotes where
// the reason holds a single quote, and with a backslash before a quote where it holds both. A label
// or a skip's reason that names a real installation is a test's words too. Mutant: no unittest rule
// (each line counts; fails); a skip's reason read in single quotes alone (the two repr rows count;
// fails).
func TestAUnittestReportLineIsNoRefusal(t *testing.T) {
	if got := scanLines(t, slices.Concat(runStep(`python3 -B "$GITHUB_WORKSPACE/dashboards/shard_tests.py" 0 1`), unittestLines,
		[]string{"2026-12-30T19:48:24.8365622Z ##[error]Process completed with exit code 1."})...); len(got) != 0 {
		t.Errorf("lines 1212 and 1870 of job 163520312835: Scan = %q, want none", got)
	}
	const test = "test_reads_gh (test_release_tags.RefusalMarkTest.test_reads_gh)"
	for _, line := range []string{
		test + " [gh: Too Many Requests (HTTP 429)] ... ok",
		"  " + test + " [gh: Too Many Requests (HTTP 429)] ... ERROR",
		"[12] test_reads_gh (test_release_tags.RefusalMarkTest) ... skipped 'gh: Too Many Requests (HTTP 429) is printed on the other path'",
		test + ` ... skipped "gh's Too Many Requests (HTTP 429) is printed on the other path"`,
		test + ` ... skipped 'gh\'s "Too Many Requests" (HTTP 429) is printed on the other path'`,
		"[0] " + test + " [an ERR packet: API rate limit exceeded for installation ID 170684165.] ... expected failure",
		test + " [Too Many Requests] ... unexpected success",
		"ERROR: " + test + " [gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)]",
		"[3]   FAIL: " + test + " [Too Many Requests on ssh's stderr]",
	} {
		lines := slices.Concat(runStep(`python3 -B "$GITHUB_WORKSPACE/dashboards/shard_tests.py" 0 1`), []string{
			"2026-12-30T19:48:24.0000000Z " + line,
			"2026-12-30T19:48:25.0000000Z ##[error]Process completed with exit code 1.",
		})
		if got := scanLines(t, lines...); len(got) != 0 {
			t.Errorf("%q: Scan = %q, want none", line, got)
		}
	}
}

// The unittest rule takes away only a line of unittest's report in its whole shape. A real refusal
// counts as before, the package's own cases of a 429 and of "Too Many Requests" among them, and so
// does a line that has the start of a unittest line and more, or a part of its shape that is not
// unittest's. Mutants, each from a looser rule: "FAIL: " with anything after it (the FAIL: gh row
// counts nothing; fails); a head with text after its path (the ERROR: row; fails); a result line
// with any result (the "... gh:" row; fails); a path of any text in parentheses (the "(HTTP 429)"
// row; fails); a label up to the last "]" of the line (the "[ok] ... [retry]" row; fails); the
// shape found anywhere in the line (the gh row that ends with a result line; fails); a skip with
// any text after "skipped", or after its reason's closing quote (the skip rows; fails). A refusal
// on its own line after a skip line counts too.
func TestARefusalBesideAUnittestShapeStillCounts(t *testing.T) {
	const test = "test_publish (scripts.publish_test)"
	for _, c := range []struct {
		line, want string
	}{
		{"gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
		{"[1] gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
		{"##[error]HTTP 429: Too Many Requests (https://api.github.com/repos/acme/widgets/pulls)", "unclassified unknown"},
		{"fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429", "git_transport unknown"},
		{"gh: API rate limit exceeded for installation ID 170684165. (HTTP 429)", "primary installation:170684165"},
		{"FAIL: gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
		{"ERROR: " + test + " gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
		{test + " ... gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
		{"FAIL: test_publish (HTTP 429) [Too Many Requests]", "unclassified unknown"},
		{"FAIL: " + test + " [ok] gh: Too Many Requests [retry]", "unclassified unknown"},
		{"gh: Too Many Requests (HTTP 429) after " + test + " ... FAIL", "unclassified unknown"},
		{test + " ... skipped 'no token' gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
		{test + " ... skipped gh: Too Many Requests (HTTP 429)", "unclassified unknown"},
		{test + ` ... skipped "no token" gh: Too Many Requests (HTTP 429)`, "unclassified unknown"},
		{test + ` ... skipped 'gh: Too Many Requests (HTTP 429)`, "unclassified unknown"},
	} {
		lines := slices.Concat(runStep("bash .github/scripts/publish.sh"), []string{
			"2026-12-28T03:00:01.0000000Z " + c.line,
			"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1.",
		})
		if got := scanLines(t, lines...); !slices.Equal(got, []string{c.want}) {
			t.Errorf("%q: Scan = %q, want %q", c.line, got, []string{c.want})
		}
	}
	skipThenRefusal := slices.Concat(runStep("bash .github/scripts/publish.sh"), stamped("03:00:01",
		test+" ... skipped 'no token'", "gh: Too Many Requests (HTTP 429)"),
		[]string{"2026-12-28T03:00:02.0000000Z ##[error]Process completed with exit code 1."})
	if got, want := scanLines(t, skipThenRefusal...), []string{"unclassified unknown"}; !slices.Equal(got, want) {
		t.Errorf("a refusal on its own line after a skip line: Scan = %q, want %q", got, want)
	}
}

// realRefusalShapes are the shapes in which a job's clients print GitHub's refusal of a real
// installation, 170684165, at the primary limit: gh's REST line with each refusal status, gh's
// and GraphQL's words for a query, gh's line with GitHub's request ID, Octokit's error, an
// action's annotation, a REST body, git's line for an ERR packet over ssh, and a line of a test
// runner's process ("[0] ").
var realRefusalShapes = []string{
	"gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)",
	"gh: API rate limit exceeded for installation ID 170684165. (HTTP 429)",
	"gh: API rate limit already exceeded for installation ID 170684165.",
	"GraphQL: API rate limit already exceeded for installation ID 170684165. (RATE_LIMITED)",
	"failed to get run: HTTP 403: API rate limit exceeded for installation ID 170684165. (https://api.github.com/repos/acme/widgets/actions/runs/1)",
	"HttpError: API rate limit exceeded for installation ID 170684165. - https://docs.github.com/rest/overview/rate-limits-for-the-rest-api",
	"##[error]API rate limit exceeded for installation ID 170684165.",
	`{"message":"API rate limit exceeded for installation ID 170684165.","documentation_url":"https://docs.github.com/rest/overview/rate-limits-for-the-rest-api","status":"403"}`,
	"git --literal-pathspecs ls-tree: exit 128: remote: API rate limit exceeded for installation ID 170684165.",
	"[0] gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)",
}

// Every refusal of a real installation counts, in each shape a client prints it: fifty refusals of
// installation 170684165, each in a step of its own, are fifty primary records of it. The two
// refusals of theorem-labs/agent-infra's job 163597446453 (30 Dec 2026), gh's reads with the
// job's Actions token, are its two records, each told by its request ID. Mutants: a bound above
// 170684165 (the fifty count nothing; fails); a process prefix read as a quote with no diff mark
// after it (the "[0] " shape counts nothing; fails).
func TestEveryRealRefusalOfAnInstallationCounts(t *testing.T) {
	var lines, want []string
	for i := range 50 {
		lines = slices.Concat(lines, runStep(fmt.Sprintf("bash .github/scripts/read-%d.sh", i)),
			[]string{"2026-12-28T03:00:01.0000000Z " + realRefusalShapes[i%len(realRefusalShapes)]})
		want = append(want, "primary installation:170684165")
	}
	if got := scanLines(t, lines...); !slices.Equal(got, want) {
		t.Errorf("fifty refusals of installation 170684165: Scan = %q (%d records), want %q", got, len(got), want)
	}
	const support = " and timestamp 2026-12-30 21:55:%s UTC. For more on scraping GitHub and how it may affect your rights, " +
		"please review our Terms of Service (https://docs.github.com/en/site-policy/github-terms/github-terms-of-service) (HTTP 403)"
	refused := "gh: API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID "
	got, err := recordsOf(t, slices.Concat(runStep("go run ./cmd/envoy-dispatch"), []string{
		"2026-12-30T21:55:17.0980657Z " + refused + "EE02:332DFD:2ED8C4C:8756619:6B357DC4" + fmt.Sprintf(support, "17"),
		"2026-12-30T21:55:19.1722246Z " + refused + "D68E:3CCCC:6507BE6:1247008D:6B357DC7" + fmt.Sprintf(support, "19"),
		"2026-12-30T21:55:19.1773967Z ##[error]Process completed with exit code 1.",
	})...)
	if want := []string{
		"primary installation EE02:332DFD:2ED8C4C:8756619:6B357DC4 request",
		"primary installation D68E:3CCCC:6507BE6:1247008D:6B357DC7 request",
	}; err != nil || !slices.Equal(got, want) {
		t.Errorf("agent-infra job 163597446453: Scan = %q, %v; want %q", got, err, want)
	}
}

// A shell test that prints a stub's output prints GitHub's words for a refusal as a script's report
// of one does, and its fixture's mark with no mark step: the words are a record and the mark is a
// copy whose mark the job lost, a record with ErrMarksLost. The over-count is visible in the census
// (the job's hour reads unknown), where a rule that dropped such lines would drop a real
// refusal's report in the same shape. Mutant: an unanchored "line starts with a client's prefix"
// rule restored (the stub line counts nothing; fails).
func TestAStubsWordsInAFailedTestAreRecordsAndItsMarkALoss(t *testing.T) {
	got, err := classesOf(t,
		"2026-12-21T10:00:00.0000000Z FAIL: rate-limited run marks the passing job with a primary refusal",
		"2026-12-21T10:00:00.0000001Z ci-lane-state: the jobs of run 4243 could not be read: gh: API rate limit exceeded for installation (HTTP 403)",
		"2026-12-21T10:00:00.0000002Z github-rate-refusal class=primary credential=actions-job-token",
		"2026-12-21T10:00:00.0000003Z ##[warning]class=primary credential=actions-job-token",
		"2026-12-21T10:00:01.0000000Z 41 passed, 1 failed",
		"2026-12-21T10:00:01.0000001Z ##[error]Process completed with exit code 1.",
	)
	if want := []string{"primary unknown", "primary actions-job-token"}; !slices.Equal(got, want) || !errors.Is(err, ErrMarksLost) {
		t.Errorf("Scan = %q, %v; want %q and marks lost", got, err, want)
	}
}

// GraphQL's refusal is one record in each form gh and Octokit print it: compact JSON, gh's indented
// JSON with the type and the message on lines of their own (the type line joins the next print of
// its step), Octokit's error name with the message on the next line, and a message after a
// "GraphQL: " error. Its words decide its class, as a REST answer's do: the limit's sentence is
// primary. gh api graphql prints the JSON on stdout and the message on stderr, one answer printed
// twice in two forms, one record. A RATE_LIMITED type with no words of a limit after it is a
// refusal of no known class: unclassified. Mutants: the type line not joined (the indented form is
// two records, or none; fails); the JSON and gh's line not joined (two records; fails); a
// RATE_LIMITED type with no words dropped (no record; fails).
func TestScanCountsGraphQLsRefusalInEachFormItIsPrinted(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  string
	}{
		{"compact JSON", []string{
			`2026-12-21T10:00:00.0000000Z {"data":null,"errors":[{"type":"RATE_LIMITED","code":"graphql_rate_limit","message":"API rate limit already exceeded for user ID 12345."}]}`,
		}, "primary user:12345"},
		{"gh api graphql, indented JSON", []string{
			"2026-12-21T10:00:00.0000000Z {",
			`2026-12-21T10:00:00.0000001Z   "errors": [`,
			"2026-12-21T10:00:00.0000002Z     {",
			`2026-12-21T10:00:00.0000003Z       "type": "RATE_LIMITED",`,
			`2026-12-21T10:00:00.0000004Z       "message": "API rate limit exceeded for installation ID 170684165."`,
			"2026-12-21T10:00:00.0000005Z     }",
			"2026-12-21T10:00:00.0000006Z   ]",
			"2026-12-21T10:00:00.0000007Z }",
		}, "primary installation:170684165"},
		{"Octokit over two lines", []string{
			"2026-12-21T10:00:00.0000000Z GraphqlResponseError: Request failed due to following response errors:",
			"2026-12-21T10:00:00.0000001Z  - API rate limit exceeded for installation ID 170684165.",
		}, "primary installation:170684165"},
		{"gh api graphql, the JSON on stdout and gh's error on stderr", []string{
			`2026-12-21T10:00:00.0000000Z       "type": "RATE_LIMITED",`,
			`2026-12-21T10:00:00.0000001Z       "message": "API rate limit exceeded for installation ID 170684165."`,
			"2026-12-21T10:00:00.0000002Z gh: API rate limit exceeded for installation ID 170684165.",
		}, "primary installation:170684165"},
		{"a RATE_LIMITED type and no words of a limit after it", []string{
			`2026-12-21T10:00:00.0000000Z       "type": "RATE_LIMITED",`,
			`2026-12-21T10:00:00.0000001Z       "path": [`,
			`2026-12-21T10:00:00.0000002Z         "repository",`,
			`2026-12-21T10:00:00.0000003Z         "pullRequests"`,
			"2026-12-21T10:00:00.0000004Z       ],",
			`2026-12-21T10:00:00.0000005Z       "locations": [`,
			`2026-12-21T10:00:00.0000006Z         {"line": 2, "column": 3}`,
			"2026-12-21T10:00:00.0000007Z       ],",
			`2026-12-21T10:00:00.0000008Z       "extensions": {}`,
			"2026-12-21T10:00:00.0000009Z     }",
			"2026-12-21T10:00:00.0000010Z   ]",
			"2026-12-21T10:00:00.0000011Z }",
		}, "unclassified unknown"},
		{"a GraphQL error, then the limit's message", []string{
			"2026-12-21T10:00:00.0000000Z GraphQL: Something went wrong while executing your query. (repository)",
			"2026-12-21T10:00:00.0000001Z API rate limit exceeded for installation ID 170684165.",
		}, "primary installation:170684165"},
		{"a GraphQL error, then a REST answer", []string{
			"2026-12-21T10:00:00.0000000Z GraphQL: Something went wrong while executing your query. (repository)",
			"2026-12-21T10:00:00.0000001Z gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)",
		}, "primary installation:170684165"},
	} {
		if got := scanLines(t, c.lines...); !slices.Equal(got, []string{c.want}) {
			t.Errorf("%s: Scan = %q, want %q", c.name, got, []string{c.want})
		}
	}
}

// curl -i prints an answer's status line and headers before its body: the lines of one answer, one
// record, under the class its headers give (remaining 0 primary, Retry-After secondary), and a
// header of an answer whose status is no refusal's counts nothing. Mutants: the headers not joined
// with the body (two records; fails); a 200's headers read (the 200 answer counts; fails).
func TestCurlsHeadersAndBodyAreOneRecord(t *testing.T) {
	got := scanLines(t, slices.Concat(runStep("bash .github/scripts/mint.sh"), stamped("03:00:01",
		"HTTP/2 403",
		"x-ratelimit-remaining: 0",
		"x-github-request-id: 1440:6B63A:1C5BBB2:51AE5D4:6B284D83",
		`{"message":"Forbidden"}`,
		"HTTP/2 200",
		"x-ratelimit-remaining: 0",
		`{"token":"ghs_example"}`,
		"HTTP/2 429",
		"retry-after: 60",
		`{"message":"Too Many Requests"}`,
	))...)
	if want := []string{"primary unknown", "secondary unknown"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

func TestScanSkipsTheScriptOfARunStepsHeaderAndCountsAScriptsOwnGroup(t *testing.T) {
	got := scanLines(t,
		"2026-12-20T21:49:38.4865312Z ##[group]Run if grep -q 'API rate limit exceeded for ' err; then",
		"2026-12-20T21:49:38.4866143Z gh: API rate limit exceeded for installation ID 171974194. (HTTP 403)",
		"2026-12-20T21:49:38.4876258Z shell: /usr/bin/bash -e {0}",
		"2026-12-20T21:49:38.4883861Z ##[endgroup]",
		"2026-12-20T21:49:39.0000000Z ##[group]Run the tests",
		"2026-12-20T21:49:40.0000000Z fatal: unable to access 'https://github.com/a/b/': The requested URL returned error: 429",
		"2026-12-20T21:49:41.0000000Z ##[endgroup]",
		"2026-12-20T21:49:42.0000000Z fatal: unable to access 'https://github.com/a/b/': The requested URL returned error: 429",
	)
	if want := repeat("git_transport unknown", 2); !slices.Equal(got, want) {
		t.Fatalf("Scan = %q, want %q", got, want)
	}
}

// What a failed test printed in Bazel's test output section is no record; a refusal after the
// section is. Mutant: the section not skipped (the fixture counts; fails).
func TestScanSkipsBazelsTestOutput(t *testing.T) {
	got := scanLines(t,
		"2026-12-22T10:00:00.0000000Z ==================== Test output for //packages/envoy/githubrate:githubrate_test:",
		"2026-12-22T10:00:00.1000000Z gh: You have exceeded a secondary rate limit. (HTTP 403)",
		"2026-12-22T10:00:00.2000000Z github-rate-refusal class=primary credential=installation:171974194",
		"2026-12-22T10:00:00.3000000Z "+strings.Repeat("=", 80),
		"2026-12-22T10:00:01.0000000Z gh: API rate limit exceeded for installation ID 161692015. (HTTP 403)",
	)
	if want := []string{"primary installation:161692015"}; !slices.Equal(got, want) {
		t.Fatalf("Scan = %q, want %q", got, want)
	}
}

func TestScanJudgesALineLongerThanItsBufferByItsStartAndReadsTheNextLine(t *testing.T) {
	long := "HttpError: API rate limit exceeded for installation ID 170684165. " + strings.Repeat("y", 3*scanBuffer)
	got := scanLines(t, long, "gh: You have exceeded a secondary rate limit. (HTTP 403)")
	if want := []string{"primary installation:170684165", "secondary unknown"}; !slices.Equal(got, want) {
		t.Fatalf("Scan = %q, want %q", got, want)
	}
}

// Scan answers its records in the order of their first prints, each with its first print's line and
// log time, and with the identity by which its prints were joined. Mutant: records sorted by class
// (the git line is not first; fails).
func TestScanAnswersEachRecordInItsOrder(t *testing.T) {
	records, err := Scan(strings.NewReader(strings.Join([]string{
		"fatal: unable to access 'https://github.com/a/b/': The requested URL returned error: 429",
		"2026-12-28T03:00:01.2500000Z gh: You have exceeded a secondary rate limit. (HTTP 403)",
		"gh: API rate limit exceeded for installation. (HTTP 403)",
		"gh: API rate limit exceeded for installation ID 176680058. (HTTP 403)",
		"gh: API rate limit exceeded for installation. (HTTP 403)",
	}, "\n")))
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, r := range records {
		got = append(got, fmt.Sprintf("%d %s %s %s %s", r.Line, r.Class, r.Credential, r.Identity, r.RefusedAt.Format("15:04:05.00")))
	}
	want := []string{
		"1 git_transport unknown line 00:00:00.00",
		"2 secondary unknown line 03:00:01.25",
		"3 primary installation line 00:00:00.00",
		"4 primary installation:176680058 line 00:00:00.00",
		"5 primary installation line 00:00:00.00",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Scan = %q, want %q", got, want)
	}
}

// git's words for an HTTP 429 from GitHub (git 2.56: remote-curl.c's "unable to access" and "RPC
// failed", http.c's warning before each retry and remote-curl.c's die once the retries run out)
// count; other statuses and other hosts do not. curl's words with no URL may come from any host a
// job's git or curl asks, and a job's log names no remote, so they count only with a github.com URL.
// Mutants: a wording dropped from the regexes (its row is missed; fails); a host other than
// github.com let through (the cache's row counts; fails).
func TestGitTransportCountsGitsWordsForGitHubsTooManyRequests(t *testing.T) {
	for _, row := range []struct {
		message string
		want    bool
	}{
		{"unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: 403", false},
		{"RPC failed; HTTP 500 curl 22 The requested URL returned error: 500", false},
		{"HTTP 503, waiting 1 seconds before retry", false},
		{"unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: 4290", false},
		{"you are rate limited by 'policy'", false},
		{"", false},
		{"rate limited, waiting 1 seconds before retry", true},
		{"RPC failed; HTTP 429 curl 22 The requested URL returned error: 429", true},
		{"unable to access 'https://github.com/acme/widgets.git/': The requested URL returned error: 429", true},
		{"unable to access 'https://git-cache.example.test/acme/widgets.git/': The requested URL returned error: 429", false},
		{"rate limited by 'https://github.com/acme/widgets.git/', please try again in 1 seconds", true},
		{"could not read Username for 'https://github.com': terminal prompts disabled", false},
		{"The requested URL returned error: 429", false},
	} {
		if got := gitTransportRefusal([]byte(row.message)); got != row.want {
			t.Errorf("gitTransportRefusal(%q) = %v, want %v", row.message, got, row.want)
		}
	}
}

// markStep is the job's last step, which prints $RUNNER_TEMP/github-rate-refusals, as GitHub
// prints its header.
var markStep = []string{
	`2026-12-28T03:00:09.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
	`2026-12-28T03:00:09.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
	"2026-12-28T03:00:09.0000002Z shell: /usr/bin/bash -e {0}",
	"2026-12-28T03:00:09.0000003Z ##[endgroup]",
}

// runStep is the header GitHub prints before a run step's output.
func runStep(script string) []string {
	return []string{
		"2026-12-28T03:00:00.0000000Z ##[group]Run " + script,
		"2026-12-28T03:00:00.0000001Z " + script,
		"2026-12-28T03:00:00.0000002Z shell: /usr/bin/bash -e {0}",
		"2026-12-28T03:00:00.0000003Z ##[endgroup]",
	}
}

// One refused answer is one record, however many lines name its request ID: GitHub's words and a
// script's annotation of them, the same words printed again in a later step, and the mark of the
// script that met it, which names the request (request=<id>) and is the record's class and
// credential. Each retry is an answer of its own, with its own request ID, and a record. Where no
// mark step ran, GitHub's words are the records, one an answer. Mutants: request IDs not read (the
// repeated words count again; fails); the mark not joined with GitHub's words by its request (they
// count beside it; fails).
func TestScanCountsEachAnswerOnceByItsRequestID(t *testing.T) {
	const first, second, third = "1440:6B63A:1C5BBB2:51AE5D4:6B284D83", "1440:23C2A3:EB235E:29CAA6F:6B284D97", "1445:121DD8:F80C44:2C543C7:6B284D79"
	refused := func(id string) string {
		return "gh: API rate limit exceeded for installation ID 170684165. If you reach out to GitHub Support for help, please include the request ID " +
			id + " and timestamp 2026-12-28 03:00:01 UTC. (HTTP 403)"
	}
	steps := slices.Concat(runStep("bash .github/scripts/read-runs.sh"), []string{
		"2026-12-28T03:00:01.0000000Z " + refused(first),
		"2026-12-28T03:00:01.0000001Z ##[error]" + refused(first),
		"2026-12-28T03:00:02.0000000Z " + refused(second),
	}, runStep("bash .github/scripts/report.sh"), []string{
		"2026-12-28T03:00:04.0000000Z report: the last read failed: " + refused(second),
		"2026-12-28T03:00:05.0000000Z " + refused(third),
	})
	marks := []string{"2026-12-28T03:00:09.1000000Z github-rate-refusal class=secondary credential=app-key:deploy-app request=" + third}
	got, err := recordsOf(t, slices.Concat(steps, markStep, marks)...)
	want := []string{"primary installation:170684165 " + first + " request", "primary installation:170684165 " + second + " request",
		"secondary app-key:deploy-app " + third + " request"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("with the mark step: Scan = %q, %v; want %q", got, err, want)
	}
	if got, want := scanLines(t, steps...), repeat("primary installation:170684165", 3); !slices.Equal(got, want) {
		t.Errorf("with no mark step: Scan = %q, want %q", got, want)
	}
}

// An action that fails on a refusal prints it twice: create-github-app-token prints the error
// (console.error: "HttpError: <message>" and its stack) and then fails the step with the message
// alone (core.setFailed: "##[error]<message>"). The two prints of one answer are one record; two
// answers with the same words are two. Mutant: the annotation not joined with the error it repeats
// (each pair is two records; fails).
func TestScanCountsTheTwoPrintsOfOneAnswerOnce(t *testing.T) {
	action := []string{
		"2026-12-28T03:00:00.0000000Z ##[group]Run actions/create-github-app-token@acaece7d8da19e4b5d04e168913c70a76932682e",
		"2026-12-28T03:00:00.0000001Z with:",
		"2026-12-28T03:00:00.0000002Z   client-id: Iv23liExampleClient0",
		"2026-12-28T03:00:00.0000003Z ##[endgroup]",
	}
	stack := "2026-12-28T03:00:01.0000001Z     at fetchWrapper (file:///home/runner/work/_actions/actions/create-github-app-token/v3/dist/main.js:1:1)"
	for _, c := range []struct {
		name  string
		lines []string
		want  []string
	}{
		{"a bare 429", []string{
			"2026-12-28T03:00:01.0000000Z HttpError: Too Many Requests", stack,
			"2026-12-28T03:00:01.0000002Z ##[error]Too Many Requests",
		}, []string{"unclassified unknown"}},
		{"the primary limit", []string{
			"2026-12-28T03:00:01.0000000Z HttpError: API rate limit exceeded for installation ID 177587978. - https://docs.github.com/rest/overview/rate-limits-for-the-rest-api", stack,
			"2026-12-28T03:00:01.0000002Z ##[error]API rate limit exceeded for installation ID 177587978. - https://docs.github.com/rest/overview/rate-limits-for-the-rest-api",
		}, []string{"primary installation:177587978"}},
		{"two answers, each printed twice", []string{
			"2026-12-28T03:00:01.0000000Z HttpError: Too Many Requests", stack,
			"2026-12-28T03:00:01.0000002Z ##[error]Too Many Requests",
			"2026-12-28T03:00:02.0000000Z HttpError: Too Many Requests", stack,
			"2026-12-28T03:00:02.0000002Z ##[error]Too Many Requests",
		}, repeat("unclassified unknown", 2)},
	} {
		if got := scanLines(t, slices.Concat(action, c.lines)...); !slices.Equal(got, c.want) {
			t.Errorf("%s: Scan = %q, want %q", c.name, got, c.want)
		}
	}
}

// actions/checkout's retry helper prints a failed call's message alone (core.info), then "Waiting N
// seconds before trying again", and fails the step with the message of its last attempt. Each
// message that names a refusal is a record under the class its words give (a bare "Too Many
// Requests" is unclassified), and the last attempt's annotation is an answer of its own, never a
// repeat of an earlier message of no form. A message that names no refusal is none. Mutant: the
// annotation joined with the bare message before it (two records; fails).
func TestScanCountsCheckoutsRetriedAnswers(t *testing.T) {
	got := scanLines(t,
		"2026-12-28T03:00:00.0000000Z ##[group]Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1",
		"2026-12-28T03:00:00.0000001Z with:",
		"2026-12-28T03:00:00.0000002Z   repository: example/widgets",
		"2026-12-28T03:00:00.0000003Z ##[endgroup]",
		"2026-12-28T03:00:01.0000000Z Syncing repository: example/widgets",
		"2026-12-28T03:00:01.0000001Z API rate limit exceeded for installation ID 161692015. - https://docs.github.com/rest/overview/rate-limits-for-the-rest-api",
		"2026-12-28T03:00:01.0000002Z Waiting 14 seconds before trying again",
		"2026-12-28T03:00:15.0000000Z Too Many Requests",
		"2026-12-28T03:00:15.0000001Z Waiting 19 seconds before trying again",
		"2026-12-28T03:00:34.0000000Z The process '/usr/bin/git' failed with exit code 128",
		"2026-12-28T03:00:34.0000001Z Waiting 12 seconds before trying again",
		"2026-12-28T03:00:46.0000000Z ##[error]Too Many Requests",
	)
	if want := []string{"primary installation:161692015", "unclassified unknown", "unclassified unknown"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

// A mark the mark step prints whose class this reader does not know (a marker of another version)
// is a refusal of no known kind: unclassified under its credential. Mutant: such a line dropped (no
// record; fails).
func TestScanCountsAMarkOfAnUnknownClassUnclassified(t *testing.T) {
	got := scanLines(t, slices.Concat(markStep, []string{"2026-12-28T03:00:09.1000000Z github-rate-refusal class=graphql credential=installation:170684165"})...)
	if want := []string{"unclassified installation:170684165"}; !slices.Equal(got, want) {
		t.Errorf("Scan = %q, want %q", got, want)
	}
}

// Where a job's marks were lost, its log cannot tell its refusals: the mark step's cat found no
// file (the file was removed, or no script could write it), the mark step failed, or a script said
// it could not keep a mark. Scan answers ErrMarksLost with the records it read, so the census
// reads that job as unknown. The same words in a step's script, cat's words in another step, and a
// mark step that printed its marks are no loss. Mutants: the mark step's failure not read (the
// first two cases answer nil; fails); a script's words not read (the next two answer nil; fails);
// the words read in a step's script (a control errs; fails).
func TestScanAnswersMarksLost(t *testing.T) {
	refused := slices.Concat(runStep("bash .github/scripts/read-runs.sh"), []string{
		"2026-12-28T03:00:01.0000000Z gh: API rate limit exceeded for installation ID 170684165. (HTTP 403)",
	})
	for _, c := range []struct {
		name  string
		lines []string
		lost  bool
	}{
		{"the marks file removed before the mark step", slices.Concat(refused, markStep, []string{
			"2026-12-28T03:00:09.1000000Z cat: /home/runner/work/_temp/github-rate-refusals: No such file or directory",
			"2026-12-28T03:00:09.1000001Z ##[error]Process completed with exit code 1.",
		}), true},
		{"the mark step failed", slices.Concat(refused, markStep, []string{
			"2026-12-28T03:00:09.1000001Z ##[error]Process completed with exit code 1.",
		}), true},
		{"a script could not keep the mark", slices.Concat(refused, []string{
			"2026-12-28T03:00:02.0000000Z ##[warning]could not keep the mark in /home/runner/work/_temp/github-rate-refusals: Permission denied",
		}, markStep), true},
		{"a script could not keep the flag", slices.Concat(refused, []string{
			"2026-12-28T03:00:02.0000000Z ##[warning]github-rate-refusal: could not keep GITHUB_RATE_REFUSAL in the job's environment",
		}), true},
		{"the words in a step's script", slices.Concat([]string{
			`2026-12-28T03:00:00.0000000Z ##[group]Run printf '%s\n' "$line" >> "$RUNNER_TEMP/github-rate-refusals" || echo '::warning::could not keep the mark'`,
			`2026-12-28T03:00:00.0000001Z printf '%s\n' "$line" >> "$RUNNER_TEMP/github-rate-refusals" || echo '::warning::could not keep the mark'`,
			"2026-12-28T03:00:00.0000002Z shell: /usr/bin/bash -e {0}",
			"2026-12-28T03:00:00.0000003Z ##[endgroup]",
		}, markStep, []string{"2026-12-28T03:00:09.1000000Z github-rate-refusal class=primary credential=installation:170684165"}), false},
		{"cat's words in another step", slices.Concat(refused, []string{
			"2026-12-28T03:00:02.0000000Z cat: /tmp/github-rate-refusals: No such file or directory",
		}), false},
	} {
		got, err := classesOf(t, c.lines...)
		if lost := errors.Is(err, ErrMarksLost); lost != c.lost || err != nil && !lost {
			t.Errorf("%s: Scan answered the error %v, want marks lost %v", c.name, err, c.lost)
		}
		if want := []string{"primary installation:170684165"}; !slices.Equal(got, want) {
			t.Errorf("%s: Scan = %q, want %q", c.name, got, want)
		}
	}
}
