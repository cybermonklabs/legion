package joblogrefusals

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

const (
	countStepID = "github_rate_refusals"
	receiptName = "github-rate-refusals ${{ steps.github_rate_refusals.outputs.receipt || 'unknown' }}"
)

type workflowStep struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	If   string `yaml:"if"`
	Run  string `yaml:"run"`
}

func readJobSteps(t *testing.T, root, workflow, job string) []workflowStep {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(root, ".github/workflows", workflow))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(text, &doc); err != nil {
		t.Fatalf("parse %s: %v", workflow, err)
	}
	steps := doc.Jobs[job].Steps
	if len(steps) == 0 {
		t.Fatalf("%s job %s has no steps", workflow, job)
	}
	return steps
}

func receiptCount(t *testing.T, root string) string {
	t.Helper()
	for _, step := range readJobSteps(t, root, "main-cache.yaml", "select") {
		if step.ID == countStepID {
			return step.Run
		}
	}
	t.Fatalf("main-cache.yaml job select has no step %s", countStepID)
	return ""
}

func TestProducerJobReceipts(t *testing.T) {
	root := testcheckout.RepositoryRoot(t)
	count := receiptCount(t, root)
	for _, p := range []struct{ workflow, job string }{
		{"aws-provider.yaml", "targets"},
		{"dispatch-grant-backfill.yaml", "upload"},
		{"frontdoor-tailscale-image.yaml", "ref"},
		{"job-log-refusal-control.yaml", "clean-pass"},
		{"job-log-refusal-control.yaml", "lost-mark"},
		{"job-log-refusal-control.yaml", "marked-refusal"},
		{"job-log-refusal-control.yaml", "swallowed-lost-mark"},
		{"main-cache.yaml", "select"},
		{"private-names.yaml", "private-names"},
		{"release-envoy-infra.yaml", "publish"},
		{"release-envoy-infra.yaml", "publish_postgres"},
	} {
		t.Run(p.workflow+"/"+p.job, func(t *testing.T) {
			steps := readJobSteps(t, root, p.workflow, p.job)
			// The release credential guard requires the AWS provider's tripwire to run last.
			if p.workflow == "aws-provider.yaml" && p.job == "targets" &&
				steps[len(steps)-1].Run == ".github/scripts/release-push.sh no-credential" {
				steps = steps[:len(steps)-1]
			}
			if len(steps) < 2 {
				t.Fatal("want a count step followed by the receipt step")
			}
			for _, step := range steps[:len(steps)-2] {
				if step.ID == countStepID || strings.HasPrefix(step.Name, "github-rate-refusals") {
					t.Errorf("unexpected count or receipt step before the final pair: %+v", step)
				}
			}
			countStep, receiptStep := steps[len(steps)-2], steps[len(steps)-1]
			if countStep.ID != countStepID || countStep.If != "always()" {
				t.Errorf("step before receipt has id %q and if %q, want %q and always()", countStep.ID, countStep.If, countStepID)
			}
			if receiptStep.Name != receiptName || receiptStep.If != "always()" {
				t.Errorf("receipt step has name %q and if %q, want %q and always()", receiptStep.Name, receiptStep.If, receiptName)
			}
			firstLine, _, _ := strings.Cut(countStep.Run, "\n")
			if !strings.Contains(firstLine, "github-rate-refusals") {
				t.Errorf("count step's first run line must contain github-rate-refusals for Scan, got %q", firstLine)
			}
			if countStep.Run != count {
				t.Errorf("count script differs from main-cache.yaml job select:\n%s\nwant\n%s", countStep.Run, count)
			}
		})
	}

	const (
		mark = "github-rate-refusal class=primary credential=actions-job-token request=1D2C:3B4A:5E6F:7A8B answer=1 words=gh: API rate limit exceeded for installation ID 4242. (HTTP 403)"
		loss = "github-rate-refusal lost=marks answer=2"
	)
	secondMark := strings.Replace(mark, "answer=1", "answer=2", 1)
	for _, c := range []struct {
		name        string
		marks       func(t *testing.T, file string)
		blockedTemp bool
		env         []string
		wantReceipt string
		wantPrinted []string
	}{
		{name: "no refusal", wantReceipt: "0 whole"},
		{
			name: "two saved marks",
			marks: func(t *testing.T, file string) {
				writeReceiptFixture(t, file, mark+"\n"+secondMark+"\n")
			},
			wantReceipt: "2 whole", wantPrinted: []string{mark, secondMark},
		},
		{
			name: "saved and lost marks",
			marks: func(t *testing.T, file string) {
				writeReceiptFixture(t, file, mark+"\n")
				writeReceiptFixture(t, file+".lost", loss+"\n")
			},
			wantReceipt: "1 lost", wantPrinted: []string{mark, loss},
		},
		{
			name: "unreadable marks",
			marks: func(t *testing.T, file string) {
				if err := os.Mkdir(file, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			wantReceipt: "0 lost",
		},
		{
			name: "no writable marks file", blockedTemp: true,
			wantReceipt: "0 lost", wantPrinted: []string{"github-rate-refusal lost=marks"},
		},
		{
			name: "loss flagged in job environment", env: []string{"GITHUB_RATE_REFUSAL_MARKS_LOST=1"},
			wantReceipt: "0 lost", wantPrinted: []string{"github-rate-refusal lost=marks answer=1"},
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			temp := t.TempDir()
			if c.blockedTemp {
				file := filepath.Join(temp, "file")
				writeReceiptFixture(t, file, "")
				temp = filepath.Join(file, "temp")
			}
			if c.marks != nil {
				c.marks(t, filepath.Join(temp, "github-rate-refusals"))
			}
			receipt, printed := runReceiptCount(t, count, temp, c.env...)
			if receipt != c.wantReceipt {
				t.Errorf("receipt = %q, want %q", receipt, c.wantReceipt)
			}
			for _, line := range c.wantPrinted {
				if !strings.Contains(printed, line+"\n") {
					t.Errorf("count output %q is missing line %q", printed, line)
				}
			}
		})
	}
}

func runReceiptCount(t *testing.T, count, temp string, env ...string) (string, string) {
	t.Helper()
	output := filepath.Join(t.TempDir(), "output")
	cmd := exec.Command("bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", count)
	cmd.Env = append([]string{"PATH=" + os.Getenv("PATH"), "RUNNER_TEMP=" + temp, "GITHUB_OUTPUT=" + output}, env...)
	printed, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("count step failed: %v\n%s", err, printed)
	}
	outputs, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	receipt, ok := strings.CutPrefix(strings.TrimSpace(string(outputs)), "receipt=")
	if !ok {
		t.Fatalf("count step's GITHUB_OUTPUT is %q, want a receipt", outputs)
	}
	return receipt, string(printed)
}

func writeReceiptFixture(t *testing.T, path, text string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
		t.Fatal(err)
	}
}
