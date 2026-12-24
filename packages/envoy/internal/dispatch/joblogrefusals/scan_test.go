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
// words in another shape, a test's fixture or another service's answer count nothing. Mutants: the
// line-start rule dropped (the fixture lines count; fails); the host rule dropped (another host's
// 429 counts; fails).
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
		{"fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429", GitTransport, UnknownCredential},
		{"error: RPC failed; HTTP 429 curl 22 The requested URL returned error: 429", GitTransport, UnknownCredential},
		{"warning: rate limited, waiting 30 seconds before retry", GitTransport, UnknownCredential},
		{"github-rate-refusal class=secondary credential=installation:9", Secondary, "installation:9"},
		{"2026-12-20T21:49:45.1507657Z github-rate-refusal class=git_transport", GitTransport, UnknownCredential},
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
		"fatal: unable to access 'https://gitlab.example.com/x.git/': The requested URL returned error: 429",
		"gh: Resource not accessible by integration (HTTP 403)",
		"GraphQL: Could not resolve to a Repository with the name 'acme/gone'. (repository)",
		"echo github-rate-refusal class=primary credential=actions-job-token",
		"github-rate-refusal class=git credential=actions-job-token",
	} {
		if class, _, ok := Classify([]byte(line)); ok {
			t.Errorf("Classify(%q) = %q, want no refusal", line, class)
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
	long := "gh: API rate limit exceeded for installation ID 5. " + strings.Repeat("y", 3*scanBuffer)
	findings, err := Scan(strings.NewReader(long + "\ngh: You have exceeded a secondary rate limit. (HTTP 403)\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Class: Primary, Credential: "installation:5", Lines: 1}, {Class: Secondary, Credential: UnknownCredential, Lines: 1}}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}

func TestScanAnswersEachClassOnceInItsOrder(t *testing.T) {
	log := strings.Join([]string{
		"fatal: unable to access 'https://github.com/a/b/': The requested URL returned error: 429",
		"gh: You have exceeded a secondary rate limit. (HTTP 403)",
		"gh: API rate limit exceeded for installation. (HTTP 403)",
		"gh: API rate limit exceeded for installation ID 3. (HTTP 403)",
	}, "\n")
	findings, err := Scan(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{
		{Class: Primary, Credential: "installation", Lines: 2},
		{Class: Secondary, Credential: UnknownCredential, Lines: 1},
		{Class: GitTransport, Credential: UnknownCredential, Lines: 1},
	}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}
