package joblogrefusals

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

// standInRequest is the request ID GitHub names in the stand-in's refused answer, where the case
// names none of its own.
const standInRequest = "1D2C:3B4A:5E6F:7A8B:9C0D"

// standInGH is a gh whose first `gh api` calls, one for each request ID of STAND_IN_REQUESTS, each
// meet one refused answer: the GH_DEBUG log of its status and headers, as gh writes it under
// GH_DEBUG=api (which gh-read.sh reads), with that request ID, then gh's words for it on stderr, and
// for GraphQL the answer on stdout; gh fails on it. GET /rate_limit (gh-read.sh's read of a spent
// budget's reset) shows no budget at 0, and every later call is answered.
const standInGH = `#!/usr/bin/env bash
if [ "$1 $2" = "api rate_limit" ]; then echo 0; exit 0; fi
calls=$(( $(cat "$STAND_IN/calls" 2> /dev/null || echo 0) + 1 ))
echo "$calls" > "$STAND_IN/calls"
read -ra requests <<< "$STAND_IN_REQUESTS"
if [ "$calls" -gt "${#requests[@]}" ]; then echo '{}'; exit 0; fi
{
  printf '* Request at 2026-12-28 03:59:59.000000000 +0000 UTC\n'
  printf '* Request to https://api.github.com/%s\n' "$STAND_IN_ROUTE"
  printf '< HTTP/2.0 %s\n' "$STAND_IN_STATUS"
  printf '< X-Github-Request-Id: %s\n' "${requests[calls - 1]}"
  [ "$STAND_IN_REMAINING" = - ] || printf '< X-Ratelimit-Remaining: %s\n' "$STAND_IN_REMAINING"
  [ "$STAND_IN_RETRY_AFTER" = - ] || printf '< Retry-After: %s\n' "$STAND_IN_RETRY_AFTER"
  printf '< Content-Type: application/json\n\n{}\n* Request took 1ms\n'
  printf '%s\n' "$STAND_IN_WORDS"
} >&2
[ -z "$STAND_IN_ANSWER" ] || printf '%s\n' "$STAND_IN_ANSWER"
exit 1
`

// ghAPIWords answers what gh api prints on stderr for a GraphQL answer, which has no message of its
// own: "gh: " and each error's message, one a line (cli/cli pkg/cmd/api, parseErrorResponse).
func ghAPIWords(t *testing.T, body string) string {
	t.Helper()
	var answer struct {
		Errors []struct{ Message string }
	}
	if err := json.Unmarshal([]byte(body), &answer); err != nil || len(answer.Errors) == 0 {
		t.Fatalf("the GraphQL answer %q holds no errors for gh api to print (%v)", body, err)
	}
	messages := make([]string, 0, len(answer.Errors))
	for _, e := range answer.Errors {
		messages = append(messages, e.Message)
	}
	return "gh: " + strings.Join(messages, "\n")
}

// ghRESTWords answers what gh api prints on stderr for a REST answer's body: "gh: ", its top-level
// message and "(HTTP <status>)", none of its errors beside the message (cli/cli pkg/cmd/api,
// parseErrorResponse).
func ghRESTWords(t *testing.T, body, status string) string {
	t.Helper()
	var answer struct{ Message string }
	if err := json.Unmarshal([]byte(body), &answer); err != nil || answer.Message == "" {
		t.Fatalf("the REST answer %q holds no message for gh api to print (%v)", body, err)
	}
	return "gh: " + answer.Message + " (HTTP " + status + ")"
}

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

// runProducer runs gh_wait_reset in a job whose RUNNER_TEMP is temp: one call that meets the case's
// answer, or, with requests, one call for each, each meeting the case's answer under that request
// ID. The job's environment file (GITHUB_ENV) passes what the calls set to the count step, as the
// runner does.
func runProducer(t *testing.T, c refusalCase, temp string, requests ...string) producerRun {
	t.Helper()
	root := testcheckout.RepositoryRoot(t)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte(standInGH), 0o755); err != nil {
		t.Fatal(err)
	}
	// gh's words are the row's line, one line of the log a line of gh's stderr (gh api prints a
	// GraphQL answer's errors refused with a 403 one message a line).
	route, status, words, answer := "repos/example/widgets", c.status, strings.ReplaceAll(c.line, `\n`, "\n"), ""
	switch c.status {
	case "200":
		// GraphQL answers its errors with a 200; gh api prints the answer on stdout and its errors'
		// messages on stderr.
		route, status, words, answer = "graphql", "200 OK", ghAPIWords(t, c.line), c.line
	case "403", "422":
		status = map[string]string{"403": "403 Forbidden", "422": "422 Unprocessable Entity"}[c.status]
		if strings.HasPrefix(c.line, "{") {
			// A REST answer's body: gh api prints it on stdout and its top-level message on stderr.
			words, answer = ghRESTWords(t, c.line, c.status), c.line
		}
	case "429":
		status = "429 Too Many Requests"
	case "500":
		status = "500 Internal Server Error"
	}
	command := "gh api " + route
	if route == "graphql" {
		command = "gh api graphql -f query=q"
	}
	script := `source "$1" && gh_wait_reset ` + command
	if len(requests) == 0 {
		requests = []string{standInRequest}
	} else {
		script = `source "$1"; status=0; for call in ` + strings.Repeat("x ", len(requests)) + `; do gh_wait_reset ` + command + ` || status=$?; done; exit "$status"`
	}
	environment := filepath.Join(t.TempDir(), "github-env")
	call := exec.Command("bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c",
		script, "_", filepath.Join(root, ".github/scripts/gh-read.sh"))
	call.Env = []string{
		"PATH=" + bin + string(os.PathListSeparator) + os.Getenv("PATH"),
		"HOME=" + t.TempDir(), "TMPDIR=" + t.TempDir(), "RUNNER_TEMP=" + temp, "GITHUB_ENV=" + environment,
		"GITHUB_ACTIONS=true", "GH_TOKEN=fixture-actions-token", "STAND_IN=" + bin,
		"STAND_IN_ROUTE=" + route, "STAND_IN_STATUS=" + status, "STAND_IN_REMAINING=" + c.remaining,
		"STAND_IN_RETRY_AFTER=" + c.retryAfter, "STAND_IN_WORDS=" + words, "STAND_IN_ANSWER=" + answer,
		"STAND_IN_REQUESTS=" + strings.Join(requests, " "),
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
	if set, err := os.ReadFile(environment); err == nil {
		for line := range strings.Lines(string(set)) {
			counting.Env = append(counting.Env, strings.TrimRight(line, "\n"))
		}
	}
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
// with GitHub's whole request ID, or, for none, not at all; the job's receipt counts that mark; and
// the job's whole log, gh's words, the mark's copy, gh-read.sh's own lines and the count step's
// print of the mark, scans to that one record, under that request ID, and no lost mark, or to no
// record. One refused answer is one record whatever its prints. Mutants: m-R3c (gh-read.sh reads
// Retry-After before remaining 0): the row remaining 0 with Retry-After marks secondary; fails.
// m-M1 (the header line split at every colon): the mark names request=1D2C; fails. m-TOPLEVELp
// (gh-read.sh reads a documented message among a GraphQL answer's error messages, as gh api and
// gh's own commands print them): the 403 answers whose first error is a FORBIDDEN entry and whose
// later error names a limit are not marked; fails. m-SIXp (the SAML enforcement message dropped
// from gh-read.sh's six): saml_enforcement is marked unclassified; fails. m-429p (gh-read.sh reads
// a documented message on a 429 too): the 429 rows are not marked; fails. m-RETRYDATEp (gh-read.sh
// reads a Retry-After of seconds only): forbidden_with_retry_after_date is marked unclassified;
// fails. m-422p (a 422 is never a refusal): the 422 rows with rate evidence are not marked; fail.
// m-200WORDSp (a GraphQL 200 is a refusal only with RATE_LIMITED): query_200_*_gh_api are not
// marked; fail. m-AEVIDENCEp (a 403 whose own message is one of the six is no refusal whatever its
// answer names): permission_message_with_a_*_json are not marked; fail. m-SAIDLIMITp (the mark
// quotes gh's line, not the limit's words): the reader's rule (A) drops those marks; fail.
// m-SUBMITTEDp ("was submitted too quickly" is no secondary limit's words): the 422 rows that say
// it are not marked; fail. m-OUTp (the answer gh printed is not read): the rows whose limit only
// the answer's body names are not marked; fail.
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
			if wantMarks == 1 && !strings.Contains(run.marks, " request="+standInRequest+" ") {
				t.Errorf("gh-read.sh kept the mark %q; want it to name the request %s whole", run.marks, standInRequest)
			}
			if run.receipt != wantReceipt {
				t.Errorf("the count step's receipt is %q, want %q", run.receipt, wantReceipt)
			}
			records, err := Scan(strings.NewReader(run.log))
			if err != nil {
				t.Errorf("Scan: %v", err)
			}
			if len(records) != wantMarks || wantMarks == 1 && (records[0].Class != c.producerClass || records[0].Request != standInRequest) {
				t.Errorf("the job's log scans to %+v; want %d record of class %s, request %s\n%s", records, wantMarks, c.producerClass, standInRequest, run.log)
			}
		})
	}
	if ran == 0 {
		t.Fatal("testdata/refusal-cases.tsv holds no row gh-read.sh can meet")
	}
}

// Two refused answers whose request IDs share their first part are two marks, each with its whole
// request ID, and two records. Mutant m-M1 (the header line split at every colon): both marks name
// request=1D2C, and the log scans to one record; fails.
func TestTwoAnswersWhoseRequestIDsShareAFirstPartAreTwoRecords(t *testing.T) {
	t.Parallel()
	ids := []string{standInRequest, "1D2C:4C5B:6F70:8B9C:AD1E"}
	run := runProducer(t, forbiddenBare, t.TempDir(), ids...)
	for i, id := range ids {
		if mark := fmt.Sprintf(" request=%s answer=%d ", id, i+1); !strings.Contains(run.marks, mark) {
			t.Errorf("gh-read.sh kept the marks %q; want one naming%q", run.marks, mark)
		}
	}
	if run.receipt != "2 whole" {
		t.Errorf("the count step's receipt is %q, want 2 whole", run.receipt)
	}
	records, err := Scan(strings.NewReader(run.log))
	var requests []string
	for _, r := range records {
		requests = append(requests, r.Request)
	}
	if err != nil || !slices.Equal(requests, ids) {
		t.Errorf("the job's log scans to the requests %q, %v; want %q\n%s", requests, err, ids, run.log)
	}
}

// forbiddenBare is the case-file row of a 403 whose words name no limit.
var forbiddenBare = refusalCase{name: "forbidden_bare", status: "403", remaining: "-", retryAfter: "-",
	message: "Forbidden", line: "gh: Forbidden (HTTP 403)", logClass: Unclassified, producerClass: Unclassified}

// owedResult answers the result Dispatch gives the log of a job that ran the producer run and
// completed with conclusion: the job's completion, its steps the script's, the count and the
// receipt named as GitHub expands it from the count's output, applied by cievents'
// JobLogOwedHandler, then one Reader pass whose GitHub serves the run's log; "" where the job is
// owed no row. It is the job's eligibility and read, not a scan of the log alone.
func owedResult(t *testing.T, run producerRun, conclusion string) string {
	t.Helper()
	pool := storetest.Open(t).Pool
	const job = 501
	receipt := cievents.RefusalReceiptStep + " " + run.receipt
	if run.receipt == "" {
		receipt = cievents.RefusalReceiptStep + " unknown"
	}
	body, err := json.Marshal(map[string]any{
		"action": "completed", "repository": map[string]any{"full_name": "example/widgets"},
		"workflow_job": map[string]any{"id": job, "run_id": 601, "run_attempt": 1, "head_sha": strings.Repeat("c", 40),
			"status": "completed", "conclusion": conclusion, "started_at": "2026-12-28T03:59:00Z", "completed_at": "2026-12-28T04:01:00Z",
			"steps": []map[string]any{
				{"name": "Set up job", "conclusion": "success"},
				{"name": "Read through gh_wait_reset", "conclusion": "success"},
				{"name": "Count the GitHub rate refusals this job's scripts marked", "conclusion": "success"},
				{"name": receipt, "conclusion": "success"},
			}},
	})
	if err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	msg := cievents.Message{Kind: contracts.GithubWorkflowJob, ID: "delivery-501", Envelope: contracts.Envelope{Payload: string(body)}}
	if _, err := cievents.JobLogOwedHandler().Apply(t.Context(), tx, msg); err != nil {
		_ = tx.Rollback(t.Context())
		t.Fatalf("apply the job's completion: %v", err)
	}
	if err := tx.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	reader := &Reader{DB: pool, GitHub: &countedLogs{text: map[int64]string{job: run.log}}, Log: slog.New(slog.NewJSONHandler(io.Discard, nil))}
	reader.Pass(t.Context())
	var rows int
	var result string
	if err := pool.QueryRow(t.Context(), `select count(*), coalesce(max(coalesce(result, 'no result')), '')
		from ci_job_logs_owed where job_id = $1`, job).Scan(&rows, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

// A mark gh-read.sh cannot keep is said on stderr and fails the step (exit 74), and gh-read.sh
// flags it for the job (the loss file where it can be written, and GITHUB_RATE_REFUSAL_MARKS_LOST
// in the job's environment), so the job's receipt says lost whatever the caller made of the exit:
// a job that passed because its script swallowed the exit, as front-door's and main-cache's do, is
// owed its log, and the reader reads it as marks_lost (unknown), never clean. (The count step says
// lost here also by its own failed write to the marks file; cievents' receipt test reads the flag
// alone and kills m-RULEp.)
func TestAMarkGhReadCannotKeepFailsTheStepAndItsLogScansAsLost(t *testing.T) {
	for _, c := range []struct {
		name string
		temp func(t *testing.T) string
	}{
		{"a marks file that cannot be written", func(t *testing.T) string {
			temp := t.TempDir()
			if err := os.Mkdir(filepath.Join(temp, "github-rate-refusals"), 0o755); err != nil {
				t.Fatal(err)
			}
			return temp
		}},
		{"a RUNNER_TEMP that cannot be written", func(t *testing.T) string {
			file := filepath.Join(t.TempDir(), "file")
			if err := os.WriteFile(file, nil, 0o644); err != nil {
				t.Fatal(err)
			}
			return filepath.Join(file, "temp")
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			run := runProducer(t, forbiddenBare, c.temp(t))
			if run.status != 74 {
				t.Errorf("gh_wait_reset exited %d, want 74\n%s", run.status, run.log)
			}
			if !strings.Contains(run.log, " github-rate-refusal lost=marks answer=1\n") {
				t.Errorf("the log says no loss\n%s", run.log)
			}
			if run.receipt != "0 lost" {
				t.Errorf("the count step's receipt is %q, want 0 lost", run.receipt)
			}
			if result := owedResult(t, run, "success"); result != ResultMarksLost {
				t.Errorf("the passing job's log reads %q, want %s (\"\" is no row)\n%s", result, ResultMarksLost, run.log)
			}
		})
	}
}
