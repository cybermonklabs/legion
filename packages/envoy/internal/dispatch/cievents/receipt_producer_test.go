package cievents

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

// producerJobs are the jobs of .github/workflows that run .github/scripts/gh-read.sh (or, the
// publish and publish_postgres jobs of release-envoy-infra, each with a GitHub check whose refusal
// it cannot mark), the live control's among them: each ends in the refusal receipt this package
// reads (RefusalReceiptStep).
var producerJobs = []struct{ workflow, job string }{
	{"aws-provider.yaml", "targets"},
	{"dispatch-grant-backfill.yaml", "upload"},
	{"frontdoor-tailscale-image.yaml", "ref"},
	{"job-log-refusal-control.yaml", "lost-mark"},
	{"job-log-refusal-control.yaml", "marked-refusal"},
	{"job-log-refusal-control.yaml", "swallowed-lost-mark"},
	{"main-cache.yaml", "select"},
	{"private-names.yaml", "private-names"},
	{"release-envoy-infra.yaml", "publish"},
	{"release-envoy-infra.yaml", "publish_postgres"},
}

// receiptStep is the receipt step's name as the workflows write it: GitHub expands it once the
// count step ran, and on a cancellation, before the step runs.
const receiptStep = RefusalReceiptStep + " ${{ steps.github_rate_refusals.outputs.receipt || 'unknown' }}"

// tripwire is the one step a release job may keep after its receipt (check-release-credentials.sh:
// a release build's last step is its credential tripwire).
const tripwire = ".github/scripts/release-push.sh no-credential"

type workflowStep struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	If   string `yaml:"if"`
	Run  string `yaml:"run"`
}

// countStep answers the run text of the step that counts a producer job's refusal marks, the same
// in every producer job, after it checked that each job holds the count and, after it, the receipt,
// both `if: always()`, and no step after them but the tripwire.
func countStep(t *testing.T) string {
	t.Helper()
	root := testcheckout.RepositoryRoot(t)
	count := ""
	for _, p := range producerJobs {
		text, err := os.ReadFile(filepath.Join(root, ".github/workflows", p.workflow))
		if err != nil {
			t.Fatal(err)
		}
		var workflow struct {
			Jobs map[string]struct {
				Steps []workflowStep `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(text, &workflow); err != nil {
			t.Fatalf("%s: %v", p.workflow, err)
		}
		steps := workflow.Jobs[p.job].Steps
		at := -1
		for i, step := range steps {
			if step.ID == "github_rate_refusals" {
				if at >= 0 {
					t.Fatalf("%s job %s counts its refusal marks twice", p.workflow, p.job)
				}
				at = i
			}
		}
		if at < 0 || at+1 >= len(steps) {
			t.Fatalf("%s job %s holds no count step github_rate_refusals followed by its receipt", p.workflow, p.job)
		}
		if steps[at].If != "always()" || steps[at+1].Name != receiptStep || steps[at+1].If != "always()" {
			t.Errorf("%s job %s: count step if %q, then step %q if %q; want both `if: always()` and the receipt %q",
				p.workflow, p.job, steps[at].If, steps[at+1].Name, steps[at+1].If, receiptStep)
		}
		for _, step := range steps[at+2:] {
			if strings.TrimSpace(step.Run) != tripwire {
				t.Errorf("%s job %s runs %q after its receipt; only the tripwire may follow it", p.workflow, p.job, step.Name+step.Run)
			}
		}
		switch {
		case count == "":
			count = steps[at].Run
		case steps[at].Run != count:
			t.Errorf("%s job %s counts its marks with another text:\n%s\nwant\n%s", p.workflow, p.job, steps[at].Run, count)
		}
	}
	return count
}

// Each producer job's count prints the marks gh-read.sh kept and any it could not, and its output
// names the receipt step so that owesLog reads it: no refusal owes a passing job nothing, a mark or
// a loss owes the log, and a failed job is owed its log whatever the receipt says. A marks file the
// count step itself cannot add to may have lost marks that no loss file and no flag could say: its
// receipt says lost, and the step prints the loss. The step runs as GitHub runs a step's `run:`
// (bash --noprofile --norc -eo pipefail). Mutants: m-LOSTALL (no count step tries to add to the
// marks file): that job's receipt is "0 whole"; fails. m-AWSLOST (aws-provider's count step alone
// does not): its count differs from the other producer jobs'; fails. m-RULEp (the count step reads
// no GITHUB_RATE_REFUSAL_MARKS_LOST): the flagged job's receipt is "0 whole"; fails.
func TestEachProducerJobsReceiptCountsItsMarksForOwesLog(t *testing.T) {
	count := countStep(t)
	const (
		mark = "github-rate-refusal class=primary credential=actions-job-token request=1D2C:3B4A answer=1 words=gh: API rate limit exceeded for installation ID 4242. (HTTP 403)"
		loss = "github-rate-refusal lost=marks answer=2"
	)
	for _, c := range []struct {
		name, conclusion string
		marks            func(t *testing.T, file string)
		receipt          string
		printed          []string
		owed, download   bool
		env              []string
	}{
		{"a job that met no refusal", "success", func(*testing.T, string) {}, "0 whole", nil, false, false, nil},
		{"a job whose scripts kept two marks", "success", func(t *testing.T, file string) {
			write(t, file, mark+"\n"+strings.Replace(mark, "answer=1", "answer=2", 1)+"\n")
		}, "2 whole", []string{mark, strings.Replace(mark, "answer=1", "answer=2", 1)}, true, true, nil},
		{"a job with a mark it could not keep", "success", func(t *testing.T, file string) {
			write(t, file, mark+"\n")
			write(t, file+".lost", loss+"\n")
		}, "1 lost", []string{mark, loss}, true, true, nil},
		{"a job whose marks cannot be read", "success", func(t *testing.T, file string) {
			if err := os.Mkdir(file, 0o755); err != nil {
				t.Fatal(err)
			}
		}, "0 lost", nil, true, true, nil},
		{"a failed job that met no refusal", "failure", func(*testing.T, string) {}, "0 whole", nil, true, true, nil},
		{"a cancelled job that met no refusal", "cancelled", func(*testing.T, string) {}, "0 whole", nil, false, false, nil},
		// No marks func: a RUNNER_TEMP below a file, where the job's scripts could keep no mark, no
		// loss file and, where GITHUB_ENV refused the write too, no GITHUB_RATE_REFUSAL_MARKS_LOST.
		{"a job whose marks file the count step cannot add to", "success", nil, "0 lost", []string{"github-rate-refusal lost=marks"}, true, true, nil},
		{"a job whose scripts flagged a mark they could not keep", "success", func(*testing.T, string) {}, "0 lost",
			[]string{"github-rate-refusal lost=marks answer=1"}, true, true, []string{"GITHUB_RATE_REFUSAL_MARKS_LOST=1"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			temp, output := t.TempDir(), filepath.Join(t.TempDir(), "output")
			if c.marks == nil {
				write(t, filepath.Join(temp, "file"), "")
				temp = filepath.Join(temp, "file", "temp")
			} else {
				c.marks(t, filepath.Join(temp, "github-rate-refusals"))
			}
			cmd := exec.Command("bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", count)
			cmd.Env = append(append(os.Environ(), "RUNNER_TEMP="+temp, "GITHUB_OUTPUT="+output), c.env...)
			printed, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("the count step failed: %v\n%s", err, printed)
			}
			for _, line := range c.printed {
				if !strings.Contains(string(printed), line+"\n") {
					t.Errorf("the count step printed\n%s\nwithout %q", printed, line)
				}
			}
			outputs, err := os.ReadFile(output)
			if err != nil {
				t.Fatal(err)
			}
			receipt, ok := strings.CutPrefix(strings.TrimSpace(string(outputs)), "receipt=")
			if !ok || receipt != c.receipt {
				t.Fatalf("the count step wrote %q to GITHUB_OUTPUT, want receipt=%s", outputs, c.receipt)
			}
			// GitHub's expansion of the receipt step's name, as the live control showed it.
			name := strings.Replace(receiptStep, "${{ steps.github_rate_refusals.outputs.receipt || 'unknown' }}", receipt, 1)
			steps, _ := json.Marshal([]stepRun{
				{Name: "Count the GitHub rate refusals this job's scripts marked", Conclusion: "success"},
				{Name: name, Conclusion: "success"},
			})
			// owesLog returns the receipt it read, owed or not: a later delivery's usable receipt
			// upgrades a row owed no download (#13698).
			owed, download, read := owesLog(c.conclusion, steps)
			if read != c.receipt || owed != c.owed || download != c.download {
				t.Errorf("owesLog(%s, %q) = owed %v, download %v, receipt %q; want %v, %v, %q",
					c.conclusion, name, owed, download, read, c.owed, c.download, c.receipt)
			}
		})
	}
}

func write(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
