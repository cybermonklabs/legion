package joblogrefusals

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"gopkg.in/yaml.v3"
)

// countStepID is the id of a job's count step, whose output the receipt step's name reads.
const countStepID = "github_rate_refusals"

type workflowStep struct {
	ID   string `yaml:"id"`
	Name string `yaml:"name"`
	If   string `yaml:"if"`
	Run  string `yaml:"run"`
	Uses string `yaml:"uses"`
}

var (
	// sourcesGhRead is a shell line that sources gh-read.sh, whose helpers mark each GitHub rate
	// refusal of the commands they run.
	sourcesGhRead = regexp.MustCompile(`(?m)^[ \t]*(?:source|\.)[ \t]+.*\bgh-read\.sh\b`)
	// caseBranch is a branch of a script's top-level case: one of its subcommands.
	caseBranch = regexp.MustCompile(`^  ([a-z][a-z0-9-]*)\)[ \t]*$`)
	// receiptName is the one form of a receipt step's name. Once the count step ran, GitHub expands
	// it to that step's output, or to the default where the count wrote none.
	receiptName = regexp.MustCompile(`^github-rate-refusals \$\{\{ steps\.([A-Za-z_][A-Za-z0-9_-]*)\.outputs\.([A-Za-z_][A-Za-z0-9_-]*) \|\| '([^']*)' \}\}$`)
)

// shellCode drops the comment lines of a script or a step: a comment names a script it does not run.
func shellCode(text string) string {
	var kept []string
	for _, line := range strings.Split(text, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "#") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

// markingScripts answers, from the scripts' own text, each way a step can run a script of
// .github/scripts that marks refusals: by its name and the branch of its top-level case (a
// subcommand) that sources gh-read.sh, or by its name alone ("") where it sources gh-read.sh outside
// such a branch or runs another such script. gh-read.sh itself and the tests' scripts are no step's.
func markingScripts(t *testing.T, root string) map[string][]string {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, ".github/scripts/*.sh"))
	if err != nil {
		t.Fatal(err)
	}
	texts := map[string]string{}
	for _, path := range paths {
		name := filepath.Base(path)
		if name == "gh-read.sh" || strings.HasSuffix(name, ".test.sh") || strings.HasSuffix(name, "-test-lib.sh") {
			continue
		}
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		texts[name] = string(text)
	}
	if len(texts) == 0 {
		t.Fatalf("read no script under %s/.github/scripts", root)
	}
	marking := map[string][]string{}
	for name, text := range texts {
		inCase, branch, seen := false, "", map[string]bool{}
		for _, line := range strings.Split(text, "\n") {
			switch {
			case strings.HasPrefix(line, "case "):
				inCase, branch = true, ""
				continue
			case strings.HasPrefix(line, "esac"):
				inCase, branch = false, ""
				continue
			}
			if m := caseBranch.FindStringSubmatch(line); inCase && m != nil {
				branch = m[1]
			}
			if !sourcesGhRead.MatchString(line) {
				continue
			}
			way := ""
			if inCase {
				way = branch
			}
			if !seen[way] {
				seen[way] = true
				marking[name] = append(marking[name], way)
			}
		}
	}
	for grew := true; grew; {
		grew = false
		for name, text := range texts {
			if _, ok := marking[name]; !ok && runsMarkingScript(shellCode(text), marking) {
				marking[name], grew = []string{""}, true
			}
		}
	}
	return marking
}

// runsMarkingScript answers whether code runs a marking script in a way that marks: the script's
// name, then the subcommand where only that subcommand sources gh-read.sh.
func runsMarkingScript(code string, marking map[string][]string) bool {
	for name, ways := range marking {
		for _, way := range ways {
			pattern := `(?:^|[^\w.-])` + regexp.QuoteMeta(name)
			if way == "" {
				pattern += `\b`
			} else {
				pattern += `"?(?:[ \t]|\\\n)+` + regexp.QuoteMeta(way) + `\b`
			}
			if regexp.MustCompile(pattern).MatchString(code) {
				return true
			}
		}
	}
	return false
}

// localAction is the text of the action a step uses from this repository, or "" for any other.
func localAction(t *testing.T, root, uses string) string {
	t.Helper()
	dir, ok := strings.CutPrefix(uses, "./")
	if !ok {
		return ""
	}
	for _, name := range []string{"action.yml", "action.yaml"} {
		text, err := os.ReadFile(filepath.Join(root, dir, name))
		if err == nil {
			return string(text)
		}
		if !errors.Is(err, os.ErrNotExist) {
			t.Fatal(err)
		}
	}
	t.Fatalf("a step uses %s, which holds no action.yml", uses)
	return ""
}

// workflowJob is one job of a workflow: whether a step of it marks GitHub rate refusals (sources
// gh-read.sh, runs a marking script or writes the marks' files) and whether it has the count or the
// receipt step.
type workflowJob struct {
	workflow, job  string
	steps          []workflowStep
	marks, receipt bool
}

func workflowJobs(t *testing.T, root string, marking map[string][]string) []workflowJob {
	t.Helper()
	paths, err := filepath.Glob(filepath.Join(root, ".github/workflows/*.y*ml"))
	if err != nil {
		t.Fatal(err)
	}
	if len(paths) == 0 {
		t.Fatalf("read no workflow under %s/.github/workflows", root)
	}
	var jobs []workflowJob
	for _, path := range paths {
		text, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Jobs map[string]struct {
				Steps []workflowStep `yaml:"steps"`
			} `yaml:"jobs"`
		}
		if err := yaml.Unmarshal(text, &doc); err != nil {
			t.Fatalf("parse %s: %v", path, err)
		}
		for name, body := range doc.Jobs {
			job := workflowJob{workflow: filepath.Base(path), job: name, steps: body.Steps}
			for _, step := range body.Steps {
				if step.ID == countStepID || strings.HasPrefix(step.Name, "github-rate-refusals") {
					job.receipt = true
					continue
				}
				code := shellCode(step.Run + "\n" + localAction(t, root, step.Uses))
				if sourcesGhRead.MatchString(code) || strings.Contains(code, "github-rate-refusals") ||
					runsMarkingScript(code, marking) {
					job.marks = true
				}
			}
			jobs = append(jobs, job)
		}
	}
	sort.Slice(jobs, func(a, b int) bool {
		return jobs[a].workflow+"/"+jobs[a].job < jobs[b].workflow+"/"+jobs[b].job
	})
	return jobs
}

func receiptCount(t *testing.T, root string) string {
	t.Helper()
	text, err := os.ReadFile(filepath.Join(root, ".github/workflows/main-cache.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Jobs map[string]struct {
			Steps []workflowStep `yaml:"steps"`
		} `yaml:"jobs"`
	}
	if err := yaml.Unmarshal(text, &doc); err != nil {
		t.Fatalf("parse main-cache.yaml: %v", err)
	}
	for _, step := range doc.Jobs["select"].Steps {
		if step.ID == countStepID {
			return step.Run
		}
	}
	t.Fatalf("main-cache.yaml job select has no step %s", countStepID)
	return ""
}

// The derivation finds a job that marks and has no receipt, whichever way it marks, and passes over a
// job whose script or subcommand cannot mark, or which names a marking script in a comment alone.
// release-push.sh and check-pr-text.sh are this repository's own.
func TestProducerJobsAreFoundFromTheirSteps(t *testing.T) {
	repository := testcheckout.RepositoryRoot(t)
	root := t.TempDir()
	write := func(path, text string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(filepath.Join(root, path)), 0o755); err != nil {
			t.Fatal(err)
		}
		writeReceiptFixture(t, filepath.Join(root, path), text)
	}
	for _, name := range []string{"release-push.sh", "check-pr-text.sh"} {
		text, err := os.ReadFile(filepath.Join(repository, ".github/scripts", name))
		if err != nil {
			t.Fatal(err)
		}
		write(".github/scripts/"+name, string(text))
	}
	write(".github/scripts/wraps-pr-text.sh", "#!/usr/bin/env bash\n\"$(dirname \"$0\")/check-pr-text.sh\" \"$@\"\n")
	write(".github/scripts/names-pr-text.sh", "#!/usr/bin/env bash\n# Not check-pr-text.sh: this script reads nothing.\necho done\n")
	write(".github/actions/marks/action.yml", "runs:\n  using: composite\n  steps:\n"+
		"    - shell: bash\n      run: .github/scripts/release-push.sh add-asset v1 file\n")
	write(".github/workflows/planted.yaml", `jobs:
  inline:
    steps:
      - run: |
          source .github/scripts/gh-read.sh
          gh_wait_reset --once gh api repos/o/r
  asset:
    steps:
      - run: .github/scripts/release-push.sh add-asset v1 file
  decision-continued:
    steps:
      - run: |
          "$GITHUB_WORKSPACE/.github/scripts/release-push.sh" \
            aws-provider-decision v1 identity record file
  wrapped:
    steps:
      - run: .github/scripts/wraps-pr-text.sh 7
  lost:
    steps:
      - run: echo 'github-rate-refusal lost=check' >> "$RUNNER_TEMP/github-rate-refusals.lost"
  action:
    steps:
      - uses: ./.github/actions/marks
  pin:
    steps:
      - run: .github/scripts/release-push.sh push-pin v1
  named:
    steps:
      - run: .github/scripts/names-pr-text.sh
  comment:
    steps:
      - run: |
          # source .github/scripts/gh-read.sh, as release-push.sh add-asset does
          echo ok
`)
	var marks, quiet []string
	for _, job := range workflowJobs(t, root, markingScripts(t, root)) {
		if job.marks {
			marks = append(marks, job.job)
		} else {
			quiet = append(quiet, job.job)
		}
	}
	if got, want := strings.Join(marks, " "), "action asset decision-continued inline lost wrapped"; got != want {
		t.Errorf("jobs found marking: %s; want %s", got, want)
	}
	if got, want := strings.Join(quiet, " "), "comment named pin"; got != want {
		t.Errorf("jobs found not marking: %s; want %s", got, want)
	}
}

// Each job that can mark a GitHub rate refusal, found from the workflows and the scripts their
// steps run, ends in the count step and the receipt step that carries its count; so does a job with
// either step.
func TestProducerJobReceipts(t *testing.T) {
	root := testcheckout.RepositoryRoot(t)
	count := receiptCount(t, root)
	outputs := countOutputs(t, count)
	marking := markingScripts(t, root)
	if len(marking) == 0 {
		t.Fatal("no script under .github/scripts sources gh-read.sh: the derivation has nothing to find")
	}
	producers := 0
	for _, job := range workflowJobs(t, root, marking) {
		if !job.marks && !job.receipt {
			continue
		}
		if job.marks {
			producers++
		}
		t.Run(job.workflow+"/"+job.job, func(t *testing.T) {
			steps := job.steps
			// The release credential guard requires the release tripwire to run last.
			if len(steps) > 0 && steps[len(steps)-1].Run == ".github/scripts/release-push.sh no-credential" {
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
			// always(): a job whose step failed still counts its marks and names its receipt.
			if countStep.ID != countStepID || countStep.If != "always()" || receiptStep.If != "always()" {
				t.Errorf("the final pair has count id %q, if %q and receipt if %q; want %q and always() for both",
					countStep.ID, countStep.If, receiptStep.If, countStepID)
			}
			firstLine, _, _ := strings.Cut(countStep.Run, "\n")
			if !strings.Contains(firstLine, "github-rate-refusals") {
				t.Errorf("count step's first run line must contain github-rate-refusals for Scan, got %q", firstLine)
			}
			if countStep.Run != count {
				t.Errorf("count script differs from main-cache.yaml job select:\n%s\nwant\n%s", countStep.Run, count)
			}
			name := receiptName.FindStringSubmatch(receiptStep.Name)
			if name == nil {
				t.Fatalf("receipt step name %q is not github-rate-refusals ${{ steps.<id>.outputs.<key> || '<default>' }}",
					receiptStep.Name)
			}
			if name[1] != countStep.ID {
				t.Errorf("receipt step name reads step %q's output, not the count step's %q", name[1], countStep.ID)
			}
			// As GitHub expands the name after a count with no marks, and where the count wrote nothing.
			if got := "github-rate-refusals " + outputs[name[2]]; got != "github-rate-refusals 0 whole" {
				t.Errorf("receipt step name expands to %q after a count with no marks (outputs %v); want github-rate-refusals 0 whole",
					got, outputs)
			}
			if name[3] != "unknown" {
				t.Errorf("receipt step name expands to %q where the count wrote nothing; want github-rate-refusals unknown, which the collector reads",
					"github-rate-refusals "+name[3])
			}
		})
	}
	if producers == 0 {
		t.Fatal("found no job that marks GitHub rate refusals: the derivation saw none")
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

// countOutputs runs the count step with no marks and answers the outputs it wrote.
func countOutputs(t *testing.T, count string) map[string]string {
	t.Helper()
	output := filepath.Join(t.TempDir(), "output")
	cmd := exec.Command("bash", "--noprofile", "--norc", "-e", "-o", "pipefail", "-c", count)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "RUNNER_TEMP=" + t.TempDir(), "GITHUB_OUTPUT=" + output}
	if printed, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("count step failed: %v\n%s", err, printed)
	}
	text, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	outputs := map[string]string{}
	for _, line := range strings.Split(strings.TrimSpace(string(text)), "\n") {
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			t.Fatalf("count step output line %q is not key=value", line)
		}
		outputs[key] = value
	}
	return outputs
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
