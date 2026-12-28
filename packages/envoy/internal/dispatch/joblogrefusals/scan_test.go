package joblogrefusals

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestScanCountsAnActionsTokensRefusalsAsOnePrimaryFinding(t *testing.T) {
	log, err := os.Open("testdata/actions-token-refusal.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer log.Close()
	findings, err := Scan(log)
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Class: Primary, Credential: "installation", Lines: 5}}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}

// Each shape a client prints GitHub's refusal in counts, under its class and credential; the same
// words in another shape, a test's fixture or another service's answer count nothing. GitHub's
// sentence with its own request ID counts wherever the line starts, as does an annotation that
// starts with it, which a JavaScript action prints. Mutants: the line-start rule dropped (the
// fixture lines count; fails); the host rule dropped (another host's 429, or curl's 429 that names
// no host, counts; fails); git's RPC failed form dropped (curl 92 missed; fails); gh's status not
// read (the GraphQL error gh api graphql prints counts as primary; fails); gh's HTTPError form not
// read (the refusals of gh's other commands are missed; fails); its host not read (another host's
// answer counts; fails); the request ID rule dropped (sessions-pin's and CodeQL's lines missed;
// fails); a bare 429 not read (gh's Too Many Requests missed; fails).
func TestClassifyCountsOnlyTheShapesAClientPrintsARefusalIn(t *testing.T) {
	for _, c := range []struct {
		line, class, credential string
	}{
		{"gh: API rate limit exceeded for installation ID 171974194. (HTTP 403)", Primary, "installation:171974194"},
		{"2026-12-20T21:49:45.1507657Z gh: API rate limit exceeded for user ID 42. (HTTP 403)", Primary, "user:42"},
		{"##[error]gh: API rate limit exceeded for installation. If you reach out (HTTP 403)", Primary, "installation"},
		{"gh: API rate limit exceeded for 203.0.113.9. (HTTP 403)", Primary, UnknownCredential},
		{"GitHub API: gh: API rate limit exceeded for installation ID 9. (HTTP 403)", Primary, "installation:9"},
		{"gh: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (HTTP 403)", Secondary, UnknownCredential},
		{"gh: You have triggered an abuse detection mechanism. Please wait a few minutes before you try again. (HTTP 403)", Secondary, UnknownCredential},
		{"HttpError: SecondaryRateLimit detected for request POST /repos/{owner}/{repo}/issues", Secondary, UnknownCredential},
		{"GraphQL: API rate limit already exceeded for installation ID 7. (RATE_LIMITED)", GraphQL, "installation:7"},
		{"GraphQL: API rate limit exceeded for user ID 3.", GraphQL, "user:3"},
		{"gh: API rate limit already exceeded for installation ID 7.", GraphQL, "installation:7"},
		{"gh: API rate limit exceeded for installation ID 7.", GraphQL, "installation:7"},
		{"failed to get run: HTTP 403: API rate limit exceeded for installation ID 8. (https://api.github.com/repos/acme/widgets/actions/runs/1)", Primary, "installation:8"},
		{"##[error]HTTP 429: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (https://api.github.com/repos/acme/widgets/pulls)", Secondary, UnknownCredential},
		{"HTTP 403: API rate limit exceeded for user ID 5. (https://api.github.com/graphql)", GraphQL, "user:5"},
		{"GitHub API: HTTP 403: API rate limit exceeded for installation. If you reach out, please review our Terms of Service (https://docs.github.com/en/site-policy) (https://api.github.com/repos/acme/widgets/pulls/7)", Primary, "installation"},
		{"fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429", GitTransport, UnknownCredential},
		{"error: RPC failed; HTTP 429 curl 22 The requested URL returned error: 429", GitTransport, UnknownCredential},
		{"error: RPC failed; HTTP 429 curl 92 HTTP/2 stream 5 was not closed cleanly: CANCEL (err 8)", GitTransport, UnknownCredential},
		{"##[error]fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429", GitTransport, UnknownCredential},
		{"warning: rate limited, waiting 30 seconds before retry", GitTransport, UnknownCredential},
		{"github-rate-refusal class=secondary credential=installation:9", Secondary, "installation:9"},
		{"2026-12-20T21:49:45.1507657Z github-rate-refusal class=git_transport", GitTransport, UnknownCredential},
		{"github-rate-refusal class=unclassified credential=installation:7", "unclassified", "installation:7"},
		{"##[error]pin-move: gh could not read the check changes of #14848 with GH_CHECKS_TOKEN: gh: API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID 4C16:3A1F9B:1B2C3D4:4E5F6A7:6B284E1A and timestamp 2026-12-20 21:52:03 UTC. (HTTP 403)", Primary, "installation"},
		{"##[warning]Failed to load repository properties: Request failed: HttpError: API rate limit exceeded for installation. If you reach out to GitHub Support for help, please include the request ID 0400:2B9E1C:5A6B7C8:9D0E1F2:6741A0B3 and timestamp 2025-11-22 10:15:31 UTC.", Primary, "installation"},
		{"##[error]API rate limit exceeded for installation ID 171974194.", Primary, "installation:171974194"},
		{"RequestError [HttpError]: API rate limit exceeded for installation ID 9.", Primary, "installation:9"},
		{"build: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. If you reach out to GitHub Support for help, please include the request ID 1440:6B63A:1C5BBB2:51AE5D4:6B284D83.", Secondary, UnknownCredential},
		{"gh: Too Many Requests (HTTP 429)", Secondary, UnknownCredential},
	} {
		class, credential, ok := Classify([]byte(c.line))
		if !ok || class != c.class || credential != c.credential {
			t.Errorf("Classify(%q) = %q, %q, %v; want %q, %q", c.line, class, credential, ok, c.class, c.credential)
		}
	}
	for _, line := range []string{
		"lane-state: run 9 could not be read: GitHub API rate limit exceeded, reset 2026-12-20T22:00:00Z",
		"time=2026-12-22T10:00:00Z level=WARN msg=refused repo=o/r error=\"You have exceeded a secondary rate limit\"",
		"time=2026-12-22T10:00:00Z level=WARN repo=acme/widgets RATE_LIMITED: API rate limit exceeded for installation",
		"dispatch answered /api/v1/projects/ACME/membership 429 with the code 'RATE_LIMITED'",
		"    limits_test.go:88: gh: API rate limit exceeded for installation ID 1. (HTTP 403)",
		"curl: (22) The requested URL returned error: 429",
		"error: The requested URL returned error: 429",
		"fatal: unable to access 'https://gitlab.example.com/x.git/': The requested URL returned error: 429",
		"Error response from daemon: toomanyrequests: You have reached your pull rate limit.",
		"gh: Resource not accessible by integration (HTTP 403)",
		"GraphQL: Could not resolve to a Repository with the name 'acme/gone'. (repository)",
		"echo github-rate-refusal class=primary credential=actions-job-token",
		"github-rate-refusal class=git credential=actions-job-token",
		"HTTP 403: API rate limit exceeded for installation ID 8. (https://ghe.example.com/api/v3/repos/acme/widgets)",
		"HTTP 403: Resource not accessible by integration (https://api.github.com/repos/acme/widgets/issues)",
		"HTTP 500: API rate limit exceeded for installation ID 8. (https://api.github.com/repos/acme/widgets)",
		"gh: Resource not accessible by integration",
		"API rate limit exceeded for installation ID 1.",
		"    fixture: API rate limit exceeded for installation, request ID none",
		"gh: Too Many Requests (HTTP 503)",
	} {
		if class, _, ok := Classify([]byte(line)); ok {
			t.Errorf("Classify(%q) = %q, want no refusal", line, class)
		}
	}
}

// scanLines answers Scan's findings for lines, one a line.
func scanLines(t *testing.T, lines ...string) []Finding {
	t.Helper()
	findings, err := Scan(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return findings
}

// A script's mark line counts in the output of the job's last step, which prints
// $RUNNER_TEMP/github-rate-refusals, and nowhere else: a script also prints it on stderr where it
// met the refusal, and a failed test prints it from its fixtures. The copy on stderr takes the
// place of gh's line it marks, so the refusal counts once, as the mark's. Mutants: the mark counted
// in any step (the stderr copy and the test's copy count; fails); the mark step not known (the
// passing job's mark is lost; fails); the copy not paired (gh's line counts too; fails).
func TestScanCountsAMarkOnlyInTheStepThatPrintsTheMarksFile(t *testing.T) {
	passing := scanLines(t,
		"2026-12-20T21:49:38.4865312Z ##[group]Run bash .github/scripts/ci-lane-state.sh read",
		"2026-12-20T21:49:38.4866143Z bash .github/scripts/ci-lane-state.sh read",
		"2026-12-20T21:49:38.4876258Z shell: /usr/bin/bash --noprofile --norc -e -o pipefail {0}",
		"2026-12-20T21:49:38.4883861Z ##[endgroup]",
		"2026-12-20T21:49:45.1507657Z gh: API rate limit exceeded for installation. If you reach out to GitHub Support (HTTP 403)",
		"2026-12-20T21:49:55.3000000Z github-rate-refusal class=primary credential=actions-job-token",
		"2026-12-20T21:49:55.3000001Z ##[warning]class=primary credential=actions-job-token",
		"2026-12-20T21:49:56.0000000Z ci-lane-state: wrote 3 points",
		`2026-12-20T21:49:57.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		`2026-12-20T21:49:57.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		"2026-12-20T21:49:57.0000002Z github-rate-refusal class=secondary credential=header-copy",
		"2026-12-20T21:49:57.0000003Z shell: /usr/bin/bash -e {0}",
		"2026-12-20T21:49:57.0000004Z ##[endgroup]",
		"2026-12-20T21:49:57.1000000Z github-rate-refusal class=primary credential=actions-job-token",
		"2026-12-20T21:49:58.0000000Z Cleaning up orphan processes",
	)
	if want := []Finding{{Class: Primary, Credential: "actions-job-token", Lines: 1}}; !slices.Equal(passing, want) {
		t.Errorf("a passing job marked in its last step: Scan = %+v, want %+v", passing, want)
	}
	failedTest := scanLines(t,
		"2026-12-21T10:00:00.0000000Z ##[group]Run bash .github/scripts/ci-lane-state_test.sh",
		"2026-12-21T10:00:00.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-21T10:00:00.0000002Z ##[endgroup]",
		"2026-12-21T10:00:00.0000003Z FAIL: rate-limited run marks the passing job with a primary refusal",
		"2026-12-21T10:00:00.0000004Z github-rate-refusal class=primary credential=actions-job-token",
		"2026-12-21T10:00:00.0000005Z ::warning title=github-rate-refusal::class=primary credential=actions-job-token",
		"2026-12-21T10:00:01.0000000Z ##[error]Process completed with exit code 1.",
	)
	if len(failedTest) != 0 {
		t.Errorf("a failed test that prints a mark from its fixtures: Scan = %+v, want none", failedTest)
	}
}

// Each refused answer counts once under its own credential, however a script's copy of its mark
// and GitHub's words for it are ordered in the step: legion's gh_wait_reset prints the mark before
// the refused run's words, and a second refusal it does not mark counts by its own words. A copy
// takes a line of its own class in its own step only. Where no mark step ran, as in a job cancelled
// before it, the copy is no mark, and GitHub's words count. Mutants: a copy taking a line of another
// step (step 1's secondary line lost; fails); taken lines not restored with no mark step (fails); a
// copy taking a line of another class (user:9's line lost; fails).
func TestScanCountsEachRefusedAnswerOnceUnderItsOwnCredential(t *testing.T) {
	steps := []string{
		"2026-12-27T18:00:00.0000000Z ##[group]Run bash .github/scripts/read-runs.sh",
		"2026-12-27T18:00:00.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-27T18:00:00.0000002Z ##[endgroup]",
		"2026-12-27T18:00:01.0000000Z github-rate-refusal class=primary credential=installation:7",
		"2026-12-27T18:00:01.0000001Z gh: API rate limit exceeded for installation ID 7. (HTTP 403)",
		"2026-12-27T18:00:02.0000000Z gh: API rate limit exceeded for installation ID 7. (HTTP 403)",
		"2026-12-27T18:00:02.0000001Z gh: You have exceeded a secondary rate limit. (HTTP 403)",
		"2026-12-27T18:00:03.0000000Z ##[group]Run bash .github/scripts/mint.sh",
		"2026-12-27T18:00:03.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-27T18:00:03.0000002Z ##[endgroup]",
		"2026-12-27T18:00:04.0000000Z gh: API rate limit exceeded for user ID 9. (HTTP 403)",
		"2026-12-27T18:00:05.0000000Z github-rate-refusal class=secondary credential=app-key:deploy-app",
	}
	markStep := []string{
		`2026-12-27T18:00:06.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		`2026-12-27T18:00:06.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		"2026-12-27T18:00:06.0000002Z shell: /usr/bin/bash -e {0}",
		"2026-12-27T18:00:06.0000003Z ##[endgroup]",
		"2026-12-27T18:00:06.1000000Z github-rate-refusal class=primary credential=installation:7",
		"2026-12-27T18:00:06.1000001Z github-rate-refusal class=secondary credential=app-key:deploy-app",
	}
	if got, want := scanLines(t, slices.Concat(steps, markStep)...), []Finding{
		{Class: Primary, Credential: "installation:7", Lines: 2},
		{Class: Primary, Credential: "user:9", Lines: 1},
		{Class: Secondary, Credential: UnknownCredential, Lines: 1},
		{Class: Secondary, Credential: "app-key:deploy-app", Lines: 1},
	}; !slices.Equal(got, want) {
		t.Errorf("with the mark step: Scan = %+v, want %+v", got, want)
	}
	if got, want := scanLines(t, steps...), []Finding{
		{Class: Primary, Credential: "installation:7", Lines: 2},
		{Class: Primary, Credential: "user:9", Lines: 1},
		{Class: Secondary, Credential: UnknownCredential, Lines: 1},
	}; !slices.Equal(got, want) {
		t.Errorf("with no mark step: Scan = %+v, want %+v", got, want)
	}
}

// A script that met a 403 or 429 it could not classify (its body cut or absent, with no remaining
// 0 and no Retry-After) marks it class=unclassified, the class the census reads as that
// credential's hour unknown: the mark step's line counts under that class and credential, never
// dropped and never read as clean. The script's copy beside gh's words for the answer takes no
// line of another class. Mutants: unclassified left out of the mark grammar (no finding; fails);
// unclassified left out of the classes Scan answers (no finding; fails).
func TestScanCountsAnUnclassifiedMarkUnderItsOwnClassAndCredential(t *testing.T) {
	steps := []string{
		"2026-12-28T03:00:00.0000000Z ##[group]Run bash .github/scripts/read-runs.sh",
		"2026-12-28T03:00:00.0000001Z shell: /usr/bin/bash -e {0}",
		"2026-12-28T03:00:00.0000002Z ##[endgroup]",
		"2026-12-28T03:00:01.0000000Z gh: Forbidden (HTTP 403)",
		"2026-12-28T03:00:01.0000001Z github-rate-refusal class=unclassified credential=installation:7",
		"2026-12-28T03:00:02.0000000Z gh: API rate limit exceeded for installation ID 7. (HTTP 403)",
		`2026-12-28T03:00:03.0000000Z ##[group]Run cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		`2026-12-28T03:00:03.0000001Z cat -- "$RUNNER_TEMP/github-rate-refusals"`,
		"2026-12-28T03:00:03.0000002Z shell: /usr/bin/bash -e {0}",
		"2026-12-28T03:00:03.0000003Z ##[endgroup]",
		"2026-12-28T03:00:03.1000000Z github-rate-refusal class=unclassified credential=installation:7",
	}
	if got, want := scanLines(t, steps...), []Finding{
		{Class: Primary, Credential: "installation:7", Lines: 1},
		{Class: "unclassified", Credential: "installation:7", Lines: 1},
	}; !slices.Equal(got, want) {
		t.Errorf("Scan = %+v, want %+v", got, want)
	}
}

// A job that took a minted App token runs the mark step whether or not a refusal was met, so its
// log is read: a refused mint counts once, by the mark the mint's script wrote, and a job whose
// mint was answered counts nothing. Mutants: the mint step's own copy of the mark counted (Lines 2;
// fails); the mark step not known (the refused mints count nothing; fails).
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
	for _, c := range []struct {
		name   string
		answer []string
		marks  []string
		want   []Finding
	}{
		{"a mint GitHub answered", []string{"2026-12-27T18:00:02.0000000Z Minted the App token."}, nil, nil},
		{"a mint refused at the primary limit", []string{
			`2026-12-27T18:00:02.0000000Z {"message":"API rate limit exceeded for installation ID 176680058.","documentation_url":"https://docs.github.com/rest/overview/resources-in-the-rest-api#rate-limiting","status":"403"}`,
			"2026-12-27T18:00:02.0000001Z github-rate-refusal class=primary credential=app-key:deploy-app",
			"2026-12-27T18:00:02.0000002Z ##[warning]class=primary credential=app-key:deploy-app",
			"2026-12-27T18:00:02.0000003Z ##[error]Process completed with exit code 22.",
		}, []string{"2026-12-27T18:00:03.1000000Z github-rate-refusal class=primary credential=app-key:deploy-app"},
			[]Finding{{Class: Primary, Credential: "app-key:deploy-app", Lines: 1}}},
		{"a mint refused with a bare 429", []string{
			"2026-12-27T18:00:02.0000000Z curl: (22) The requested URL returned error: 429",
			"2026-12-27T18:00:02.0000001Z github-rate-refusal class=secondary credential=app-key:settings-app",
			"2026-12-27T18:00:02.0000002Z ##[error]Process completed with exit code 22.",
		}, []string{"2026-12-27T18:00:03.1000000Z github-rate-refusal class=secondary credential=app-key:settings-app"},
			[]Finding{{Class: Secondary, Credential: "app-key:settings-app", Lines: 1}}},
	} {
		lines := slices.Concat(mintStep, c.answer, markStep, c.marks, []string{"2026-12-27T18:00:04.0000000Z Cleaning up orphan processes"})
		if got := scanLines(t, lines...); !slices.Equal(got, c.want) {
			t.Errorf("%s: Scan = %+v, want %+v", c.name, got, c.want)
		}
	}
}

// A failed job's log that quotes refusal text holds no refusal: a shell test that prints a stub's
// output, a go test failure naming its fixtures, a shell's trace, a diff of a fixture file.
// Mutants: the line-start rule dropped (the shell test's stub line counts; fails); the quoted lines
// not skipped (the trace's and the diff's JSON open GraphQL's window and count; fails).
func TestScanCountsNothingAFailedTestQuotes(t *testing.T) {
	for name, lines := range map[string][]string{
		"shell test printing a stub's output": {
			"2026-12-21T10:00:00.0000000Z FAIL: rate-limited run marks the passing job with a primary refusal",
			"2026-12-21T10:00:00.0000001Z ci-lane-state: the jobs of run 4243 could not be read: gh: API rate limit exceeded for installation (HTTP 403)",
			"2026-12-21T10:00:00.0000002Z github-rate-refusal class=primary credential=actions-job-token",
			"2026-12-21T10:00:00.0000003Z ##[warning]class=primary credential=actions-job-token",
			"2026-12-21T10:00:01.0000000Z 41 passed, 1 failed",
			"2026-12-21T10:00:01.0000001Z ##[error]Process completed with exit code 1.",
		},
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
			`2026-12-21T10:00:00.0000000Z +{"errors":[{"type":"RATE_LIMITED","message":"API rate limit already exceeded for installation ID 7."}]}`,
			"2026-12-21T10:00:00.0000001Z -gh: API rate limit exceeded for installation ID 7. (HTTP 403)",
			"2026-12-21T10:00:00.0000002Z +fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429",
		},
	} {
		if got := scanLines(t, lines...); len(got) != 0 {
			t.Errorf("%s: Scan = %+v, want none", name, got)
		}
	}
}

// GraphQL's refusal counts once, as graphql, in each form gh and Octokit print it: compact JSON,
// gh's indented JSON with the type and the message on lines of their own, Octokit's error name
// with the message on the next line, and a message after a "GraphQL: " error; a REST answer
// within those lines keeps the class its own status gives it. Mutants: the window not opened (the
// pretty and Octokit forms count as primary; fails); a "GraphQL: " line not opening it (the
// message after it counts as primary; fails); the window taking a REST answer (it counts as
// graphql; fails).
func TestScanCountsGraphQLsRefusalInEachFormItIsPrinted(t *testing.T) {
	for _, c := range []struct {
		name  string
		lines []string
		want  Finding
	}{
		{"compact JSON", []string{
			`2026-12-21T10:00:00.0000000Z {"data":null,"errors":[{"type":"RATE_LIMITED","code":"graphql_rate_limit","message":"API rate limit already exceeded for user ID 12345."}]}`,
		}, Finding{Class: GraphQL, Credential: "user:12345", Lines: 1}},
		{"gh api graphql, indented JSON", []string{
			"2026-12-21T10:00:00.0000000Z {",
			`2026-12-21T10:00:00.0000001Z   "errors": [`,
			"2026-12-21T10:00:00.0000002Z     {",
			`2026-12-21T10:00:00.0000003Z       "type": "RATE_LIMITED",`,
			`2026-12-21T10:00:00.0000004Z       "message": "API rate limit exceeded for installation ID 7."`,
			"2026-12-21T10:00:00.0000005Z     }",
			"2026-12-21T10:00:00.0000006Z   ]",
			"2026-12-21T10:00:00.0000007Z }",
		}, Finding{Class: GraphQL, Credential: "installation:7", Lines: 1}},
		{"Octokit over two lines", []string{
			"2026-12-21T10:00:00.0000000Z GraphqlResponseError: Request failed due to following response errors:",
			"2026-12-21T10:00:00.0000001Z  - API rate limit exceeded for installation ID 7.",
		}, Finding{Class: GraphQL, Credential: "installation:7", Lines: 1}},
		{"gh api graphql, the JSON on stdout and gh's error on stderr", []string{
			`2026-12-21T10:00:00.0000000Z       "type": "RATE_LIMITED",`,
			`2026-12-21T10:00:00.0000001Z       "message": "API rate limit exceeded for installation ID 7."`,
			"2026-12-21T10:00:00.0000002Z gh: API rate limit exceeded for installation ID 7.",
		}, Finding{Class: GraphQL, Credential: "installation:7", Lines: 2}},
		{"a GraphQL error, then the limit's message", []string{
			"2026-12-21T10:00:00.0000000Z GraphQL: Something went wrong while executing your query. (repository)",
			"2026-12-21T10:00:00.0000001Z API rate limit exceeded for installation ID 7.",
		}, Finding{Class: GraphQL, Credential: "installation:7", Lines: 1}},
		{"a GraphQL error, then a REST answer", []string{
			"2026-12-21T10:00:00.0000000Z GraphQL: Something went wrong while executing your query. (repository)",
			"2026-12-21T10:00:00.0000001Z gh: API rate limit exceeded for installation ID 7. (HTTP 403)",
		}, Finding{Class: Primary, Credential: "installation:7", Lines: 1}},
	} {
		if got := scanLines(t, c.lines...); !slices.Equal(got, []Finding{c.want}) {
			t.Errorf("%s: Scan = %+v, want %+v", c.name, got, []Finding{c.want})
		}
	}
}

func TestScanSkipsTheScriptOfARunStepsHeaderAndCountsAScriptsOwnGroup(t *testing.T) {
	log := strings.Join([]string{
		"2026-12-20T21:49:38.4865312Z ##[group]Run if grep -q 'API rate limit exceeded for ' err; then",
		"2026-12-20T21:49:38.4866143Z gh: API rate limit exceeded for installation ID 1. (HTTP 403)",
		"2026-12-20T21:49:38.4876258Z shell: /usr/bin/bash -e {0}",
		"2026-12-20T21:49:38.4883861Z ##[endgroup]",
		"2026-12-20T21:49:39.0000000Z ##[group]Run the tests",
		"2026-12-20T21:49:40.0000000Z fatal: unable to access 'https://github.com/a/b/': The requested URL returned error: 429",
		"2026-12-20T21:49:41.0000000Z ##[endgroup]",
		"2026-12-20T21:49:42.0000000Z fatal: unable to access 'https://github.com/a/b/': The requested URL returned error: 429",
	}, "\n")
	findings, err := Scan(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Class: GitTransport, Credential: UnknownCredential, Lines: 2}}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}

// What a failed test printed in Bazel's test output section counts nothing; a refusal after the
// section counts. Mutant: the section not skipped (the fixture counts; fails).
func TestScanSkipsBazelsTestOutput(t *testing.T) {
	log := strings.Join([]string{
		"2026-12-22T10:00:00.0000000Z ==================== Test output for //packages/envoy/githubrate:githubrate_test:",
		"2026-12-22T10:00:00.1000000Z gh: You have exceeded a secondary rate limit. (HTTP 403)",
		"2026-12-22T10:00:00.2000000Z github-rate-refusal class=primary credential=installation:1",
		"2026-12-22T10:00:00.3000000Z " + strings.Repeat("=", 80),
		"2026-12-22T10:00:01.0000000Z gh: API rate limit exceeded for installation ID 4. (HTTP 403)",
	}, "\n")
	findings, err := Scan(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Class: Primary, Credential: "installation:4", Lines: 1}}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}

func TestScanJudgesALineLongerThanItsBufferByItsStartAndReadsTheNextLine(t *testing.T) {
	long := "HttpError: API rate limit exceeded for installation ID 5. " + strings.Repeat("y", 3*scanBuffer)
	findings, err := Scan(strings.NewReader(long + "\ngh: You have exceeded a secondary rate limit. (HTTP 403)\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Class: Primary, Credential: "installation:5", Lines: 1}, {Class: Secondary, Credential: UnknownCredential, Lines: 1}}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}

func TestScanAnswersEachClassAndCredentialInItsOrder(t *testing.T) {
	log := strings.Join([]string{
		"fatal: unable to access 'https://github.com/a/b/': The requested URL returned error: 429",
		"gh: You have exceeded a secondary rate limit. (HTTP 403)",
		"gh: API rate limit exceeded for installation. (HTTP 403)",
		"gh: API rate limit exceeded for installation ID 3. (HTTP 403)",
		"gh: API rate limit exceeded for installation. (HTTP 403)",
	}, "\n")
	findings, err := Scan(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{
		{Class: Primary, Credential: "installation", Lines: 2},
		{Class: Primary, Credential: "installation:3", Lines: 1},
		{Class: Secondary, Credential: UnknownCredential, Lines: 1},
		{Class: GitTransport, Credential: UnknownCredential, Lines: 1},
	}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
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
