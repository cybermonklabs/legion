package joblogrefusals

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

// standInGH is a gh whose first `gh api` call meets one refused answer: the GH_DEBUG log of its
// status and headers, as gh writes it under GH_DEBUG=api (which gh-read.sh reads), with GitHub's
// request ID, then gh's words for it on stderr, and for GraphQL the answer on stdout; gh fails on it.
// GET /rate_limit (gh-read.sh's read of a spent budget's reset) shows no budget at 0, and every later
// call is answered.
const standInGH = `#!/usr/bin/env bash
if [ "$1 $2" = "api rate_limit" ]; then echo 0; exit 0; fi
calls=$(( $(cat "$STAND_IN/calls" 2> /dev/null || echo 0) + 1 ))
echo "$calls" > "$STAND_IN/calls"
if [ "$calls" -gt 1 ]; then echo '{}'; exit 0; fi
{
  printf '* Request at 2026-12-28 03:59:59.000000000 +0000 UTC\n'
  printf '* Request to https://api.github.com/%s\n' "$STAND_IN_ROUTE"
  printf '< HTTP/2.0 %s\n' "$STAND_IN_STATUS"
  printf '< X-Github-Request-Id: 1D2C:3B4A:5E6F:7A8B:9C0D\n'
  [ "$STAND_IN_REMAINING" = - ] || printf '< X-Ratelimit-Remaining: %s\n' "$STAND_IN_REMAINING"
  [ "$STAND_IN_RETRY_AFTER" = - ] || printf '< Retry-After: %s\n' "$STAND_IN_RETRY_AFTER"
  printf '< Content-Type: application/json\n\n{}\n* Request took 1ms\n'
  printf '%s\n' "$STAND_IN_WORDS"
} >&2
[ -z "$STAND_IN_ANSWER" ] || printf '%s\n' "$STAND_IN_ANSWER"
exit 1
`

// producerRun is one job's run of gh-read.sh's gh_wait_reset over a stand-in gh, then of the job's
// refusal count (the step main-cache.yaml's select job runs, the same in each job that runs
// gh-read.sh: cievents' TestEachProducerJobsReceiptCountsItsMarksForOwesLog), and the job's log as
// GitHub writes it.
type producerRun struct {
	status  int    // gh_wait_reset's exit status
	marks   string // $RUNNER_TEMP/github-rate-refusals, as the count step leaves it
	receipt string // the count step's receipt output
	log     string
}

// runProducer runs one gh_wait_reset call of the case's answer in a job whose RUNNER_TEMP is temp.
func runProducer(t *testing.T, c refusalCase, temp string) producerRun {
	t.Helper()
	root := testcheckout.RepositoryRoot(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(standInGH), 0o755); err != nil {
		t.Fatal(err)
	}
	route, status, words, answer := "repos/example/widgets", c.status, c.line, ""
	switch c.status {
	case "200":
		// GraphQL answers its errors with a 200; gh prints the answer and its error's message.
		route, status, words, answer = "graphql", "200 OK", "gh: "+c.message, c.line
	case "403":
		status = "403 Forbidden"
	case "429":
		status = "429 Too Many Requests"
	case "500":
		status = "500 Internal Server Error"
	}
	command := "gh api " + route
	if route == "graphql" {
		command = "gh api graphql -f query=q"
	}
	call := exec.Command("bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c",
		`source "$1" && gh_wait_reset `+command, "_", filepath.Join(root, ".github/scripts/gh-read.sh"))
	call.Env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "RUNNER_TEMP=" + temp,
		"GITHUB_ACTIONS=true", "GH_TOKEN=fixture-actions-token", "STAND_IN=" + bin,
		"STAND_IN_ROUTE=" + route, "STAND_IN_STATUS=" + status, "STAND_IN_REMAINING=" + c.remaining,
		"STAND_IN_RETRY_AFTER=" + c.retryAfter, "STAND_IN_WORDS=" + words, "STAND_IN_ANSWER=" + answer,
	}
	stepOutput, err := call.CombinedOutput()
	run := producerRun{}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.status = exit.ExitCode()
	case err != nil:
		t.Fatal(err)
	}

	count := receiptCount(t, root)
	output := filepath.Join(t.TempDir(), "output")
	counting := exec.Command("bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", count)
	counting.Env = append(os.Environ(), "RUNNER_TEMP="+temp, "GITHUB_OUTPUT="+output)
	countOutput, err := counting.CombinedOutput()
	if err != nil {
		t.Fatalf("the count step failed: %v\n%s", err, countOutput)
	}
	outputs, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	run.receipt, _ = strings.CutPrefix(strings.TrimSpace(string(outputs)), "receipt=")
	marks, _ := os.ReadFile(filepath.Join(temp, "github-rate-refusals"))
	run.marks = string(marks)

	var log strings.Builder
	line := 0
	stamp := func(text string) {
		line++
		// The runner shows a step's workflow commands as their annotations.
		text = strings.Replace(text, "::error::", "##[error]", 1)
		text = strings.Replace(text, "::warning::", "##[warning]", 1)
		fmt.Fprintf(&log, "2026-12-28T04:00:%02d.%07dZ %s\n", line/1000, line%1000, text)
	}
	step := func(script string, output []byte) {
		first, _, _ := strings.Cut(script, "\n")
		stamp("##[group]Run " + first)
		for text := range strings.SplitSeq(strings.TrimRight(script, "\n"), "\n") {
			stamp(text)
		}
		stamp("shell: /usr/bin/bash --noprofile --norc -e -o pipefail {0}")
		stamp("##[endgroup]")
		for text := range strings.SplitSeq(strings.TrimRight(string(output), "\n"), "\n") {
			if text != "" {
				stamp(text)
			}
		}
	}
	step("source .github/scripts/gh-read.sh\ngh_wait_reset "+command, stepOutput)
	if run.status != 0 {
		stamp(fmt.Sprintf("##[error]Process completed with exit code %d.", run.status))
	}
	step(count, countOutput)
	step("true", nil)
	run.log = log.String()
	return run
}

// receiptCount answers the run text of main-cache.yaml's select job's refusal count step.
func receiptCount(t *testing.T, root string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(root, ".github/workflows/main-cache.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var workflow struct {
		Jobs map[string]struct {
			Steps []struct {
				ID  string `yaml:"id"`
				Run string `yaml:"run"`
			} `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(text, &workflow); err != nil {
		t.Fatal(err)
	}
	for _, step := range workflow.Jobs["select"].Steps {
		if step.ID == "github_rate_refusals" {
			return step.Run
		}
	}
	t.Fatal("main-cache.yaml's select job holds no step github_rate_refusals")
	return ""
}

// Each case-file row gh-read.sh can meet, as the one refused answer of a job's script: gh-read.sh
// marks it under the row's producer_class (the reader's one rule, remaining 0 before Retry-After),
// or, for none, not at all; the job's receipt counts that mark; and the job's whole log, gh's words,
// the mark's copy, gh-read.sh's own lines and the count step's print of the mark, scans to that one
// record and no lost mark, or to no record. One refused answer is one record whatever its prints.
// Mutant m-R3c (gh-read.sh reads Retry-After before remaining 0): the row remaining 0 with
// Retry-After marks secondary; fails.
func TestGhReadsPrintsOfOneRefusedAnswerScanAsOneRecord(t *testing.T) {
	ran := 0
	for _, c := range refusalCases(t) {
		if c.producerClass == "skip" {
			continue
		}
		ran++
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := runProducer(t, c, t.TempDir())
			wantMarks, wantReceipt := 1, "1 whole"
			if c.producerClass == "none" {
				wantMarks, wantReceipt = 0, "0 whole"
			}
			kept := strings.Count(run.marks, "github-rate-refusal class=")
			if kept != wantMarks || wantMarks == 1 && !strings.HasPrefix(run.marks, "github-rate-refusal class="+c.producerClass+" ") {
				t.Fatalf("gh-read.sh kept the marks %q; want %d of class %s\n%s", run.marks, wantMarks, c.producerClass, run.log)
			}
			if run.receipt != wantReceipt {
				t.Errorf("the count step's receipt is %q, want %q", run.receipt, wantReceipt)
			}
			records, err := Scan(strings.NewReader(run.log))
			if err != nil {
				t.Errorf("Scan: %v", err)
			}
			if len(records) != wantMarks || wantMarks == 1 && records[0].Class != c.producerClass {
				t.Errorf("the job's log scans to %+v; want %d record of class %s\n%s", records, wantMarks, c.producerClass, run.log)
			}
		})
	}
	if ran == 0 {
		t.Fatal("testdata/refusal-cases.tsv holds no row gh-read.sh can meet")
	}
}

// A mark gh-read.sh cannot keep is said, on stderr and in the loss file where that can be written,
// and fails the step (exit 74), so the reader downloads the job's log: the log scans to the refusal's
// record and a lost mark, and the receipt says lost where the loss file was kept.
func TestAMarkGhReadCannotKeepFailsTheStepAndItsLogScansAsLost(t *testing.T) {
	forbidden := refusalCase{name: "forbidden_bare", status: "403", remaining: "-", retryAfter: "-",
		message: "Forbidden", line: "gh: Forbidden (HTTP 403)", logClass: Unclassified, producerClass: Unclassified}
	for _, c := range []struct {
		name    string
		temp    func(t *testing.T) string
		receipt string
	}{
		{"a marks file that cannot be written", func(t *testing.T) string {
			temp := t.TempDir()
			if err := os.Mkdir(filepath.Join(temp, "github-rate-refusals"), 0o755); err != nil {
				t.Fatal(err)
			}
			return temp
		}, "0 lost"},
		{"a RUNNER_TEMP that cannot be written", func(t *testing.T) string {
			file := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(file, "temp")
		}, "0 whole"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := runProducer(t, forbidden, c.temp(t))
			if run.status != 74 {
				t.Errorf("gh_wait_reset exited %d, want 74\n%s", run.status, run.log)
			}
			if !strings.Contains(run.log, " github-rate-refusal lost=marks answer=1\n") {
				t.Errorf("the log says no loss\n%s", run.log)
			}
			if run.receipt != c.receipt {
				t.Errorf("the count step's receipt is %q, want %q", run.receipt, c.receipt)
			}
			records, err := Scan(strings.NewReader(run.log))
			if !errors.Is(err, ErrMarksLost) || len(records) != 1 || records[0].Class != Unclassified {
				t.Errorf("the job's log scans to %+v, %v; want one unclassified record and ErrMarksLost\n%s", records, err, run.log)
			}
		})
	}
}
