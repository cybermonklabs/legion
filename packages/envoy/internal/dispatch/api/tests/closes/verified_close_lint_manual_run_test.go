//go:build testhooks

package closes_test

import (
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

const (
	manualRunCheck    = "manual"
	manualRunLint     = "lint"
	manualRunCommand  = "git grep -q -F title=Widgets HEAD -- page.md"
	manualRunControl  = "Remove title=Widgets from page.md; the same command exits 1."
	manualRunTitled   = "title=Widgets\n"
	manualRunUntitled = "untitled\n"
)

type manualRunCheckout struct {
	t   *testing.T
	dir string
}

func newManualRunCheckout(t *testing.T) *manualRunCheckout {
	t.Helper()
	c := &manualRunCheckout{t: t, dir: t.TempDir()}
	c.git("init", "-q")
	return c
}

func (c *manualRunCheckout) command(args ...string) *exec.Cmd {
	cmd := exec.CommandContext(c.t.Context(), "git", append([]string{"-c", "user.name=Close test", "-c", "user.email=close-test@example.com"}, args...)...)
	cmd.Dir = c.dir
	cmd.Env = []string{"HOME=" + c.dir, "PATH=" + os.Getenv("PATH"), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0"}
	return cmd
}

func (c *manualRunCheckout) git(args ...string) string {
	c.t.Helper()
	out, err := c.command(args...).CombinedOutput()
	if err != nil {
		c.t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func (c *manualRunCheckout) commit(parent, message string, files map[string]string) string {
	c.t.Helper()
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(c.dir, name), []byte(content), 0o600); err != nil {
			c.t.Fatal(err)
		}
	}
	c.git("add", "-A")
	args := []string{"commit-tree", c.git("write-tree"), "-m", message}
	if parent != "" {
		args = append(args, "-p", parent)
	}
	return c.git(args...)
}

func (c *manualRunCheckout) run(commit string) int {
	c.t.Helper()
	fields := strings.Fields(strings.Replace(manualRunCommand, "HEAD", commit, 1))
	err := c.command(fields[1:]...).Run()
	var exit *exec.ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &exit):
		return exit.ExitCode()
	}
	c.t.Fatalf("run %q at %s: %v", manualRunCommand, commit, err)
	return -1
}

type manualRunHeads struct {
	first, firstMerge, firstBroken, next, nextMerge, nextBroken string
}

func newManualRunHeads(c *manualRunCheckout) manualRunHeads {
	base := c.commit("", "base", map[string]string{"page.md": manualRunUntitled, "lib.txt": "one\n"})
	var h manualRunHeads
	h.first = c.commit(base, "give the page its title", map[string]string{"page.md": manualRunTitled})
	h.firstBroken = c.commit(h.first, "break the title", map[string]string{"page.md": manualRunUntitled})
	h.firstMerge = c.commit(base, "merge the title (#70)", map[string]string{"page.md": manualRunTitled})
	h.next = c.commit(h.firstMerge, "change the library", map[string]string{"lib.txt": "two\n"})
	h.nextMerge = c.commit(h.firstMerge, "merge the library change (#71)", nil)
	h.nextBroken = c.commit(h.next, "break the title", map[string]string{"page.md": manualRunUntitled})
	return h
}

type manualRunRig struct {
	testserver.CloseRig
	ci       *apitest.CiRecordRig
	checkout *manualRunCheckout
	heads    manualRunHeads
}

func newManualRunRig(t *testing.T, project string) manualRunRig {
	t.Helper()
	checkout := newManualRunCheckout(t)
	heads := newManualRunHeads(checkout)
	rig := testserver.NewCloseRigWithComparison(t, project, func(base, head string) (int, string) {
		if base == "main" && (head == heads.firstMerge || head == heads.nextMerge) {
			return http.StatusOK, "behind"
		}
		return http.StatusOK, "diverged"
	})
	ci := apitest.NewCIRecordRig(t)
	ci.Attach(rig.Database.Pool)
	apitest.PublishGatedSteps(t, rig.Handler, rig.Project, []string{model.GatedStepCriteria})
	rig.ApproveVerification(t, apitest.CiCheckBlock(manualRunLint, `negative_control="Break the linter." ci_check="`+manualRunLint+`"`)+"\n"+
		apitest.CheckStatesBlock(manualRunCheck, `run="`+manualRunCommand+`" negative_control="`+manualRunControl+`"`, "The page at the head carries its title."))
	return manualRunRig{CloseRig: rig, ci: ci, checkout: checkout, heads: heads}
}

func manualRunJobs(first int64, suite string, lint map[string]any) []map[string]any {
	return []map[string]any{apitest.CompletedRun(first, "ci", suite), lint}
}

func (r manualRunRig) testerRecordsPass(t *testing.T, head, broken string) {
	t.Helper()
	if passed, failed := r.checkout.run(head), r.checkout.run(broken); passed != 0 || failed != 1 {
		t.Fatalf("the manual command exits %d at the head %s and %d at its negative control %s, want 0 and 1", passed, head, failed, broken)
	}
	body := apitest.ResultBody(manualRunCheck, "pass", head, map[string]any{"run": manualRunCommand, "negative_control": manualRunControl})
	if response := testserver.RecordResultAsRole(t, r.Handler, r.Issue, "tester", body); response.Code != http.StatusCreated {
		t.Fatalf("the tester records the manual pass at %s: %d %s", head, response.Code, response.Body.String())
	}
}

type manualRunStands struct{ head, answer, reason, ci, ciCase, url string }

func (r manualRunRig) held(t *testing.T, head string, want map[string]manualRunStands, code apicode.Code, held string) {
	t.Helper()
	read := apitest.ReadResults(t, r.Handler, r.Issue)
	for id, want := range want {
		check := apitest.CheckOf(t, read, id)
		if len(check.PassStands.Subjects) != 1 {
			t.Fatalf("%s stands %+v, want one subject, the head %s", id, check.PassStands, head)
		}
		subject := check.PassStands.Subjects[0]
		got := manualRunStands{head: subject.Basis.Commit, answer: subject.Answer, reason: subject.Reason}
		if subject.CI != nil {
			got.ci, got.url = subject.CI.State, subject.CI.URL
			if want.ciCase != "" {
				got.ciCase = subject.CI.Case
			}
		}
		if want.head = head; got != want || check.PassStands.Answer != want.answer {
			t.Fatalf("%s stands %+v at %+v (ci %+v), want %+v", id, check.PassStands, subject.Basis, subject.CI, want)
		}
	}
	if state := r.CloseState(t, r.Daemon); len(state.Blockers) != 1 || state.Blockers[0].Rule != code.Name() ||
		!slices.Equal(state.Blockers[0].Keys, []string{held}) {
		t.Fatalf("the close blockers are %+v, want %s for %s alone", state.Blockers, code.Name(), held)
	}
	refusal := testserver.WantCloseRefused(t, r.Close(t, r.Daemon, uuid.NewString(), r.Revision(t)), code, held)
	if other := map[string]string{manualRunLint: manualRunCheck, manualRunCheck: manualRunLint}[held]; strings.Contains(refusal.Reason, other+" (") {
		t.Fatalf("the refusal %q names %s too", refusal.Reason, other)
	}
}

// TestAVerifiedCloseWaitsForLintAndForTheTestersOwnRunOfTheManualCheck closes an issue whose
// Verification holds a check the CI job lint decides and a check the issue's tester runs by hand
// against a checkout of each head, with its negative control. Each head is a protected merge. At the
// first head lint failed while the suite job ci passed and lint passed at the next head, which no
// pull request heads yet, and the tester's pass stands: the close is refused for lint alone. At the
// next head lint passed and the tester has not run the check there: the close is refused for the
// manual check alone. Once the tester runs it and its negative control and records the pass, both
// checks stand passed at that head, with the lint job that decides lint, and the verified close
// closes the issue. A lint job that was skipped or has not completed holds the close as pending.
func TestAVerifiedCloseWaitsForLintAndForTheTestersOwnRunOfTheManualCheck(t *testing.T) {
	t.Parallel()
	t.Run("heads-in-turn", func(t *testing.T) {
		t.Parallel()
		rig := newManualRunRig(t, "VCLMR")
		heads := rig.heads
		apitest.DeliverCIRuns(t, rig.ci, apitest.CloseRepo, heads.next, manualRunJobs(21, "success", apitest.CompletedRun(22, manualRunLint, "success")))
		rig.ProtectedMergeAt(t, 70, heads.first, heads.firstMerge)
		apitest.DeliverCIRuns(t, rig.ci, apitest.CloseRepo, heads.first, manualRunJobs(11, "success", apitest.CompletedRun(12, manualRunLint, "failure")))
		rig.testerRecordsPass(t, heads.first, heads.firstBroken)
		rig.held(t, heads.first, map[string]manualRunStands{
			manualRunLint:  {answer: model.PassStandsNo, reason: model.PassSubjectReasonFail, ci: model.CIStateFail, url: apitest.CiRunURL(12)},
			manualRunCheck: {answer: model.PassStandsYes},
		}, apicode.CloseCheckFailed, manualRunLint)

		rig.ProtectedMergeAt(t, 71, heads.next, heads.nextMerge)
		apitest.SeedExec(t, rig.Database, "merge the next head after the first", `update pull_request_heads set merged_at = merged_at + interval '1 hour'
			where repo = $1 and number = 71`, apitest.CloseRepo)
		rig.held(t, heads.next, map[string]manualRunStands{
			manualRunLint:  {answer: model.PassStandsYes, ci: model.CIStatePass, url: apitest.CiRunURL(22)},
			manualRunCheck: {answer: model.PassStandsNo, reason: model.PassSubjectReasonNoResult},
		}, apicode.CloseCheckPending, manualRunCheck)

		rig.testerRecordsPass(t, heads.next, heads.nextBroken)
		read := apitest.ReadResults(t, rig.Handler, rig.Issue)
		lint, manual := apitest.CheckOf(t, read, manualRunLint), apitest.CheckOf(t, read, manualRunCheck)
		if len(lint.PassStands.Subjects) != 1 || lint.PassStands.Answer != model.PassStandsYes || lint.PassStands.Subjects[0].Basis.Commit != heads.next ||
			lint.PassStands.Subjects[0].CI == nil || lint.PassStands.Subjects[0].CI.State != model.CIStatePass || lint.PassStands.Subjects[0].CI.URL != apitest.CiRunURL(22) {
			t.Fatalf("lint stands %+v, want a pass at %s from the lint job %s", lint.PassStands, heads.next, apitest.CiRunURL(22))
		}
		if len(manual.PassStands.Subjects) != 1 || manual.PassStands.Answer != model.PassStandsYes || manual.PassStands.Subjects[0].Basis.Commit != heads.next ||
			!slices.ContainsFunc(manual.Results, func(result displaymodel.CheckResult) bool {
				return result.Session == "ses-tester" && result.CommitSHA == heads.next && result.Verdict == "pass" && result.Run == manualRunCommand
			}) {
			t.Fatalf("the manual check stands %+v with results %+v, want the tester's pass at %s", manual.PassStands, manual.Results, heads.next)
		}
		if state := rig.CloseState(t, rig.Daemon); len(state.Blockers) != 0 {
			t.Fatalf("the close blockers are %+v, want none once both checks pass", state.Blockers)
		}
		testserver.WantClosed(t, rig.Close(t, rig.Daemon, uuid.NewString(), rig.Revision(t)), core.CloseOutcomeClosedForTest)
		if mark := rig.ClosedMark(t); mark == nil || mark.Disposition != model.IssueCloseVerified {
			t.Fatalf("issue.closed marks %+v, want a verified close", mark)
		}
	})
	for _, lint := range []struct {
		name, ciCase string
		run          map[string]any
	}{
		{"skipped-lint", "skipped", apitest.CompletedRun(12, manualRunLint, "skipped")},
		{"pending-lint", "not_completed", apitest.PendingRun(12, manualRunLint, "in_progress")},
	} {
		t.Run(lint.name, func(t *testing.T) {
			t.Parallel()
			rig := newManualRunRig(t, "VCLM"+strings.ToUpper(lint.name[:1]))
			rig.ProtectedMergeAt(t, 70, rig.heads.first, rig.heads.firstMerge)
			apitest.DeliverCIRuns(t, rig.ci, apitest.CloseRepo, rig.heads.first, manualRunJobs(11, "success", lint.run))
			rig.testerRecordsPass(t, rig.heads.first, rig.heads.firstBroken)
			rig.held(t, rig.heads.first, map[string]manualRunStands{
				manualRunLint:  {answer: model.PassStandsNo, reason: model.PassSubjectReasonNoResult, ci: model.CIStateNoResult, ciCase: lint.ciCase},
				manualRunCheck: {answer: model.PassStandsYes},
			}, apicode.CloseCheckPending, manualRunLint)
		})
	}
}
