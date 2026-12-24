package joblogrefusals

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestScanCountsAnActionsTokensRefusalsAsOnePrimaryFinding(t *testing.T) {
	log, err := os.Open("testdata/actions-token-refusal.log")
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

func TestClassifyNamesEachFormOfRefusal(t *testing.T) {
	for _, c := range []struct {
		line, class, credential string
	}{
		{"gh: API rate limit exceeded for installation ID 171974194. (HTTP 403)", Primary, "installation:171974194"},
		{"gh: API rate limit exceeded for user ID 42. (HTTP 403)", Primary, "user:42"},
		{"gh: API rate limit exceeded for installation. If you reach out (HTTP 403)", Primary, "installation"},
		{"gh: API rate limit exceeded for 203.0.113.9. (HTTP 403)", Primary, UnknownCredential},
		{"gh: You have exceeded a secondary rate limit. Please wait a few minutes before you try again. (HTTP 403)", Secondary, UnknownCredential},
		{"gh: You have triggered an abuse detection mechanism. Please wait a few minutes before you try again. (HTTP 403)", Secondary, UnknownCredential},
		{"HttpError: SecondaryRateLimit detected for request POST /repos/{owner}/{repo}/issues", Secondary, UnknownCredential},
		{"GraphQL: API rate limit already exceeded for installation ID 7. (RATE_LIMITED)", GraphQL, "installation:7"},
		{`{"errors":[{"type":"RATE_LIMITED","message":"rate limited"}]}`, GraphQL, UnknownCredential},
		{"fatal: unable to access 'https://github.com/example/widgets/': The requested URL returned error: 429", Git, UnknownCredential},
		{"curl: (22) The requested URL returned error: 429", Git, UnknownCredential},
		{"github-rate-refusal class=secondary credential=installation:9", Secondary, "installation:9"},
		{"github-rate-refusal class=primary", Primary, UnknownCredential},
	} {
		class, credential, ok := Classify([]byte(c.line))
		if !ok || class != c.class || credential != c.credential {
			t.Errorf("Classify(%q) = %q, %q, %v; want %q, %q", c.line, class, credential, ok, c.class, c.credential)
		}
	}
	for _, line := range []string{
		"lane-state: run 9 could not be read: GitHub API rate limit exceeded, reset 2026-12-20T22:00:00Z",
		"gh: Resource not accessible by integration (HTTP 403)",
		"The requested URL returned error: 403",
		"NOT_RATE_LIMITED_YET",
	} {
		if class, _, ok := Classify([]byte(line)); ok {
			t.Errorf("Classify(%q) = %q, want no refusal", line, class)
		}
	}
}

func TestScanSkipsTheScriptOfARunStepsHeaderAndCountsAScriptsOwnGroup(t *testing.T) {
	log := strings.Join([]string{
		"2026-12-20T21:49:38.4865312Z ##[group]Run if grep -q 'API rate limit exceeded for ' err; then",
		"2026-12-20T21:49:38.4866143Z if grep -q 'API rate limit exceeded for ' err; then echo github-rate-refusal class=primary; fi",
		"2026-12-20T21:49:38.4876258Z shell: /usr/bin/bash -e {0}",
		"2026-12-20T21:49:38.4883861Z ##[endgroup]",
		"2026-12-20T21:49:39.0000000Z ##[group]Run the tests",
		"2026-12-20T21:49:40.0000000Z curl: (22) The requested URL returned error: 429",
		"2026-12-20T21:49:41.0000000Z ##[endgroup]",
		"2026-12-20T21:49:42.0000000Z curl: (22) The requested URL returned error: 429",
	}, "\n")
	findings, err := Scan(strings.NewReader(log))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Class: Git, Credential: UnknownCredential, Lines: 2}}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}

func TestScanFindsAPhraseAcrossThePartsOfALongLineOnce(t *testing.T) {
	phrase := "API rate limit exceeded for installation ID 5."
	cut := scanBuffer - len(phrase)/2
	line := strings.Repeat("x", cut) + phrase + strings.Repeat("y", 3*scanBuffer)
	findings, err := Scan(strings.NewReader(line + "\nnext line\n"))
	if err != nil {
		t.Fatal(err)
	}
	want := []Finding{{Class: Primary, Credential: "installation:5", Lines: 1}}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}

func TestScanAnswersEachClassOnceInItsOrder(t *testing.T) {
	log := strings.Join([]string{
		"fatal: unable to access: The requested URL returned error: 429",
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
		{Class: Git, Credential: UnknownCredential, Lines: 1},
	}
	if !slices.Equal(findings, want) {
		t.Fatalf("Scan = %+v, want %+v", findings, want)
	}
}
