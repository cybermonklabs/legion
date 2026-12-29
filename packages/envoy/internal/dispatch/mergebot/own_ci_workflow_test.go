package mergebot_test

import (
	"crypto/sha1"
	"encoding/hex"
	"fmt"
	"maps"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const ownCIWorkflow = `name: CI
on:
  pull_request:
    types: [opened, synchronize, reopened, ready_for_review]
  push:
    branches: ['automation/merge-bot/**']
jobs:
  ci:
    name: ${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}
    runs-on: ubuntu-24.04
    timeout-minutes: 100
    steps:
      - name: Check test inventory against the comparison base
        timeout-minutes: 6
        run: bash bazel/check-inventory.sh
      - name: Select affected targets with bazel-diff
        run: bazel-diff get-impacted-targets --output "$RUNNER_TEMP/affected-targets.txt"
      - name: Build and test
        timeout-minutes: 60
        run: bazel test --config=ci //...
      - name: Collect test reports
        if: always()
        run: python3 collect.py
      - name: Check for runner out-of-memory kills
        if: always()
        run: .github/scripts/ci-oom-kills.sh
      - name: Record failed targets and how Bazel ended
        if: always()
        continue-on-error: true
        run: bash .github/scripts/ci-build-and-test.sh record github-actions "$GITHUB_RUN_ID"
      - uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2
        if: always()
        with:
          name: bazel-bep
`

var ownCIWorkflowSteps = [][2]string{
	{"Set up job", "success"},
	{"Check test inventory against the comparison base", "success"},
	{"Select affected targets with bazel-diff", "success"},
	{"Build and test", "success"},
	{"Collect test reports", "success"},
	{"Check for runner out-of-memory kills", "success"},
	{"Record failed targets and how Bazel ended", "success"},
	{"Run actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9", "success"},
	{"Complete job", "success"},
}

func editedWorkflow(t *testing.T, edits ...string) string {
	t.Helper()
	return editWorkflow(t, ownCIWorkflow, edits...)
}

func editWorkflow(t *testing.T, workflow string, edits ...string) string {
	t.Helper()
	for i := 0; i+1 < len(edits); i += 2 {
		if !strings.Contains(workflow, edits[i]) {
			t.Fatalf("the workflow holds no %q to edit", edits[i])
		}
		workflow = strings.Replace(workflow, edits[i], edits[i+1], 1)
	}
	return workflow
}

const (
	oomBlock        = "      - name: Check for runner out-of-memory kills\n        if: always()\n        run: .github/scripts/ci-oom-kills.sh\n"
	reporterBlock   = "      - name: Record failed targets and how Bazel ended\n        if: always()\n        continue-on-error: true\n        run: bash .github/scripts/ci-build-and-test.sh record github-actions \"$GITHUB_RUN_ID\"\n"
	collectBlock    = "      - name: Collect test reports\n        if: always()\n"
	buildBlock      = "      - name: Build and test\n        timeout-minutes: 60\n        run: bazel test --config=ci //...\n"
	parallelLogs    = "      - parallel:\n          - name: Upload extra logs\n            continue-on-error: true\n            run: upload-logs.sh\n"
	sharedName      = "      - name: Build and test\n        if: github.event_name == 'push'\n        run: bazel test //slow/...\n"
	pullRequestTwin = "      - name: Build and test\n        if: github.event_name == 'pull_request'\n        run: bazel test //slow/...\n"
	bepUpload       = "          name: bazel-bep\n"
)

func aliasBomb(levels int) string {
	var b strings.Builder
	b.WriteString("        with:\n          l0: &l0 [x, x]\n")
	for i := 1; i < levels; i++ {
		fmt.Fprintf(&b, "          l%d: &l%d [*l%d, *l%d]\n", i, i, i-1, i-1)
	}
	return b.String()
}

func notesJob(step string) string {
	return "  notes:\n    name: ${{ github.event_name == 'pull_request' && 'notes' || 'notes (push)' }}\n    runs-on: ubuntu-24.04\n    steps:\n" +
		"      - name: " + step + "\n        continue-on-error: true\n        run: notes.sh\n"
}

// matrixJob is a job whose name is a matrix value, so that a change of the value alone renames it.
func matrixJob(name string, tolerated bool) string {
	tolerance := ""
	if tolerated {
		tolerance = "    continue-on-error: true\n"
	}
	return "  notes:\n    name: ${{ matrix.label }}\n    runs-on: ubuntu-24.04\n" + tolerance + "    strategy:\n      matrix:\n        label: ['" + name + "']\n    steps:\n" +
		"      - name: Write notes\n        run: notes.sh\n"
}

func stepsWith(name, rename, conclusion string) [][2]string {
	var steps [][2]string
	for _, step := range ownCIWorkflowSteps {
		if step[0] == name {
			if rename == "" {
				continue
			}
			step = [2]string{rename, conclusion}
		}
		steps = append(steps, step)
	}
	return steps
}

const (
	buildStep         = "      - name: Build and test\n"
	inventoryStep     = "      - name: Check test inventory against the comparison base\n"
	selectionStep     = "      - name: Select affected targets with bazel-diff\n"
	oomStep           = "      - name: Check for runner out-of-memory kills\n"
	tolerate          = "        continue-on-error: true\n"
	reportFreeSpace   = "      - name: Report free space before build\n        run: df -h /\n"
	namelessUpload    = "        if: always()\n        with:\n"
	cacheStep         = "      - if: github.event_name == 'push'\n        uses: actions/cache@v4\n"
	warmStep          = "      - name: ${{ 'Warm the cache' }}\n        if: github.event_name == 'push'\n        run: warm-cache.sh\n"
	onPush            = "        continue-on-error: ${{ github.event_name == 'push' }}\n"
	localCheck        = "      - name: Run the local check\n        uses: ./.github/actions/check\n        with:\n          continue-on-error: 'true'\n"
	toleratedTwin     = "      - name: Build and test\n" + tolerate + "        run: bazel test //slow/...\n"
	bashByDefault     = "    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        shell: bash\n"
	dirByDefault      = "    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        working-directory: integration\n"
	buildRun          = "        run: bazel test --config=ci //...\n"
	pushGuard         = "        if: github.event_name == 'push'\n"
	reporterWithShell = reporterBlock + "        shell: bash\n"
	pushedBuild       = "      - name: Rebuild on push\n" + pushGuard + buildRun
	toleratedBuild    = "      - name: Integration tests\n" + tolerate + buildRun
	slowInputs        = "      - uses: ./.github/actions/check\n        with:\n          name: ${{ 'Slow tests' }}\n          continue-on-error: 'true'\n          run: bazel test //slow/...\n"
	slowStep          = "      - name: ${{ 'Slow tests' }}\n" + tolerate + "        run: bazel test //slow/...\n"
	buildInputs       = "      - uses: ./.github/actions/check\n        with:\n          name: Build and test\n          continue-on-error: 'true'\n"
	namelessTolerated = "      - continue-on-error: true\n        run: upload-logs.sh\n"
	pushedReport      = "      - if: github.event_name == 'push'\n        run: bash .github/scripts/ci-build-and-test.sh record github-actions \"$GITHUB_RUN_ID\"\n"
	selectionBlock    = selectionStep + "        run: bazel-diff get-impacted-targets --output \"$RUNNER_TEMP/affected-targets.txt\"\n"
	byChosenDir       = "        working-directory: ${{ steps.integration.outputs.dir }}\n"
	byChosenMode      = "        continue-on-error: ${{ steps.strict.outputs.soft == 'true' }}\n"
	uploadBlock       = "      - uses: actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9 # v7.0.2\n" + namelessUpload + "          name: bazel-bep\n"
	freeDisk          = "      - name: Free disk space\n        id: free-disk\n        background: true\n        run: sudo rm -rf /opt/hostedtoolcache\n"
	twoTolerated      = "      - name: Check\n        if: github.event_name == 'pull_request'\n" + tolerate + "        run: a\n      - name: Check\n        if: github.event_name == 'push'\n" + tolerate + "        run: b\n"
	twoChecks         = "      - name: Check\n        if: github.event_name == 'push'\n" + tolerate + "        run: a\n      - name: Check\n        run: b\n"
	byMatrixFlag      = "        working-directory: ${{ matrix.flag == true && 'smoke' || 'integration' }}\n"
	apiAndWeb         = "      - name: Test the api\n        working-directory: api\n        run: make test\n      - name: Test the web\n        working-directory: web\n        run: make test\n"
	// selectionAndBuildBeside is the selection and the build in one parallel: group, which starts both at once.
	selectionAndBuildBeside = "      - parallel:\n          - name: Select affected targets with bazel-diff\n            run: bazel-diff get-impacted-targets --output \"$RUNNER_TEMP/affected-targets.txt\"\n" +
		"          - name: Build and test\n            timeout-minutes: 60\n            run: bazel test --config=ci //...\n"
)

// matrixFlag is a job strategy whose matrix holds one value, written as given, which an unchanged
// expression of a step reads: true is a boolean and 'true' a string, and they are not equal.
func matrixFlag(value string) string {
	return "    runs-on: ubuntu-24.04\n    strategy:\n      matrix:\n        flag: [" + value + "]\n"
}

// dirChoice is two steps that each write a directory to their output, with the given ids, so that
// a trade of ids alone gives an unchanged expression that reads steps.integration the other step.
func dirChoice(integration, smoke string) string {
	return "      - name: Choose the integration directory\n        id: " + integration + "\n        run: echo dir=integration >> \"$GITHUB_OUTPUT\"\n" +
		"      - name: Choose the smoke directory\n        id: " + smoke + "\n        run: echo dir=smoke >> \"$GITHUB_OUTPUT\"\n"
}

// modeChoice is dirChoice for a step's tolerance: steps.strict.outputs.soft is false where the ids
// stand as in the default branch's copy and true where they are traded.
func modeChoice(strict, soft string) string {
	return "      - name: Choose strict mode\n        id: " + strict + "\n        run: echo soft=false >> \"$GITHUB_OUTPUT\"\n" +
		"      - name: Choose soft mode\n        id: " + soft + "\n        run: echo soft=true >> \"$GITHUB_OUTPUT\"\n"
}

// localCheckAgain is the local check's name on a step of another action, and a step under a push
// condition with the action and the inputs given.
func localCheckAgain(other, action, inputs string) string {
	return "      - name: Run the local check\n        uses: " + other + "\n      - name: Run the local check again\n" + pushGuard + "        uses: " + action + "\n" + inputs
}

const ownCIFork = "0f7e3c9a5b1d2e4f6a8c0b2d4e6f8a1c3e5b7d9f"

func ownCIWorkflowWorld(w *ownCIWorld) {
	w.mergeBases["HEAD..."+ownCIHead] = ownCIFork
	w.workflows[ownCIHead], w.workflows["HEAD"], w.workflows[ownCIFork] = ownCIWorkflow, ownCIWorkflow, ownCIWorkflow
}

// TestOwnCIPassKeepsTheStepsItsWorkflowMayNotFail tests a passed ci whose failure a pull request
// hid. GitHub's jobs listing gives a step that continue-on-error let fail the conclusion success
// (seen on a recorded job whose step failed with HTTP 404), and GitHub runs a pull request's own
// copy of ci.yaml, which the pull request can edit. So a copy no pull request can write, the
// default branch's or the one at the head's merge base with it, names the steps that may fail and
// the steps that must run: a pass counts only where job ci's listing shows each step that must run
// as often as that copy holds it, each a success, and the head's copy holds job ci as that copy
// does but for its steps' work. The work, a step's run:, uses:, with: and env: and the job's env:,
// may change, and nothing else may: the workflow's defaults:, every other key of job ci, also one
// GitHub adds later, and every other key of each step, in the same order and parallel: groups. A
// key added with the value GitHub would assume (continue-on-error: false), or a default moved
// between the job and the workflow, is refused too: the reader does not model defaults. The
// workflow's own keys stand too, but for on: and concurrency:, which decide which run starts and
// which GitHub cancels. A value's YAML tag counts, since an expression reads it, but not in a
// step's work, which the runner reads as text. A head step
// that does the work of a step that must run runs as one such step runs. The reasons come in the
// order the reader checks: the run's listing (required_step), a job that may be named ci
// (workflow_job), a tolerated job (tolerated_job), a tolerated step (tolerated_step), then the
// workflow's keys and steps (required_step). A head whose copy is the merge base's copy left the
// file alone, so only the steps that must run are judged. A read that fails, or a copy past the
// byte limit or the node budget, or one that holds a merge key or repeats a key of a mapping the
// reader decodes, is unread, and the next read reads again.
func TestOwnCIPassKeepsTheStepsItsWorkflowMayNotFail(t *testing.T) {
	t.Parallel()
	const run, check = 1001, 1008
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: run}
	refused := func(why string) mergebot.OwnCI {
		return mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: why}
	}
	unread := mergebot.OwnCI{State: mergebot.OwnCIUnread, Run: run, Why: "workflow"}
	edit := func(edits ...string) func(*testing.T) string {
		return func(t *testing.T) string { return editedWorkflow(t, edits...) }
	}
	for _, row := range []struct {
		name                string
		head, trusted, fork func(*testing.T) string
		steps               [][2]string
		headStatus          int
		trustedStatus       int
		forkStatus          int
		want                mergebot.OwnCI
		wantFileReads       int
		failAnnotation      bool
	}{
		{name: "intact", want: passed, wantFileReads: 2},
		{name: "tolerated_report_failed", want: passed, wantFileReads: 2, failAnnotation: true},
		{name: "conditional_step_skipped", want: passed, wantFileReads: 2,
			head:    edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "always_step_skipped", want: refused("required_step"), wantFileReads: 3,
			steps: stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "reporter_removed", want: refused("required_step"), wantFileReads: 3,
			head: edit(reporterBlock, ""), steps: stepsWith("Record failed targets and how Bazel ended", "", "")},
		{name: "reporter_skipped", want: refused("required_step"), wantFileReads: 3,
			head:  edit(reporterBlock, strings.Replace(reporterBlock, "if: always()", "if: ${{ false }}", 1)),
			steps: stepsWith("Record failed targets and how Bazel ended", "Record failed targets and how Bazel ended", "skipped")},
		{name: "added_step", want: passed, wantFileReads: 2,
			head:  edit(buildStep, "      - name: Print the toolchain\n        run: go version\n"+buildStep),
			steps: append([][2]string{{"Print the toolchain", "success"}}, ownCIWorkflowSteps...)},
		{name: "tolerated_where_the_trusted_copy_tolerates_it", want: passed, wantFileReads: 2,
			head: edit(inventoryStep, inventoryStep+tolerate), trusted: edit(inventoryStep, inventoryStep+tolerate)},
		{name: "not_tolerated_where_false", want: passed, wantFileReads: 2,
			head:  edit(buildStep, "      - name: Print the toolchain\n        continue-on-error: false\n        run: go version\n"+buildStep),
			steps: append([][2]string{{"Print the toolchain", "success"}}, ownCIWorkflowSteps...)},
		{name: "nameless_step_tolerated_where_the_default_branch_tolerates_it", want: passed, wantFileReads: 2,
			head: edit(namelessUpload, "        if: always()\n"+tolerate+"        with:\n"), trusted: edit(namelessUpload, "        if: always()\n"+tolerate+"        with:\n")},
		{name: "a_name_the_default_branch_holds_twice", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      - name: Build and test\n        run: bazel test //slow/...\n"+buildStep),
			trusted: edit(buildStep, "      - name: Build and test\n        run: bazel test //slow/...\n"+buildStep),
			steps:   append(stepsWith("Build and test", "Build and test", "success"), [2]string{"Build and test", "success"})},
		{name: "parallel_group_tolerated_where_the_default_branch_tolerates_it", want: passed, wantFileReads: 2,
			head:    edit(buildStep, parallelLogs+buildStep),
			trusted: edit(buildStep, parallelLogs+buildStep),
			steps:   append([][2]string{{"Upload extra logs", "success"}}, ownCIWorkflowSteps...)},
		{name: "build_in_a_parallel_group_continue_on_error", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(buildBlock, "      - parallel:\n          - name: Build and test\n            timeout-minutes: 60\n            continue-on-error: true\n            run: bazel test --config=ci //...\n")},
		{name: "continue_on_error_under_an_unknown_key", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(buildBlock, "      - group:\n          - name: Build and test\n            continue-on-error: true\n            run: bazel test --config=ci //...\n")},
		{name: "continue_on_error_by_a_key_alias", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit("    timeout-minutes: 100\n", "    timeout-minutes: 100\n    env:\n      &tolerate continue-on-error: anchor\n",
				buildStep, buildStep+"        *tolerate : true\n")},
		{name: "continue_on_error_by_a_merge_key", want: unread, wantFileReads: 1,
			head: edit("    timeout-minutes: 100\n", "    timeout-minutes: 100\n    env:\n      TOLERATE: &tolerate\n        name: Record failed targets and how Bazel ended\n        continue-on-error: true\n",
				buildStep, "      - <<: *tolerate\n        name: Build and test\n")},
		{name: "an_alias_that_holds_itself", want: unread, wantFileReads: 1,
			head: edit(buildStep, buildStep+"        with:\n          loop: &loop [*loop]\n")},
		{name: "aliases_that_double_at_each_of_forty_levels", want: unread, wantFileReads: 1,
			head: edit(buildStep, buildStep+aliasBomb(40))},
		{name: "a_tolerated_step_scanned_before_an_alias_revisits_its_node", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+tolerate+"        env: &shared\n          MODE: ci\n", oomStep, oomStep+"        env: *shared\n")},
		{name: "a_conditional_step_shares_a_name_that_must_run", want: passed, wantFileReads: 2,
			head:    edit(buildStep, sharedName+buildStep),
			trusted: edit(buildStep, sharedName+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Build and test", "skipped"})},
		{name: "a_conditional_twin_removed", want: refused("required_step"), wantFileReads: 3,
			trusted: edit(buildStep, sharedName+buildStep),
			fork:    edit(buildStep, sharedName+buildStep)},
		{name: "the_step_that_must_run_removed_while_its_conditional_twin_runs", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, pullRequestTwin),
			trusted: edit(buildStep, pullRequestTwin+buildStep),
			fork:    edit(buildStep, pullRequestTwin+buildStep)},
		{name: "conditional_step_condition_changed", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, "      - name: Collect test reports\n        if: ${{ false }}\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			fork:    edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		// Since 2026-12-29 an if: reads as the expression it holds: GitHub reads if: a and
		// if: ${{ a }} as one condition, so the second spelling passes. Two expressions joined in
		// one text are a string, which is always true, so they are refused.
		{name: "conditional_step_condition_written_another_way", want: passed, wantFileReads: 2,
			head:    edit(collectBlock, "      - name: Collect test reports\n        if: ${{ github.event_name == 'pull_request' }}\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "conditional_step_condition_joined_from_two_expressions", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, "      - name: Collect test reports\n        if: ${{ github.event_name }} == ${{ 'pull_request' }}\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			fork:    edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "conditional_step_renamed", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, "      - name: Collect reports\n        if: github.event_name == 'pull_request'\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			fork:    edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			steps:   stepsWith("Collect test reports", "Collect reports", "success")},
		{name: "conditional_step_removed", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock+"        run: python3 collect.py\n", ""),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			fork:    edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			steps:   stepsWith("Collect test reports", "", "")},
		{name: "always_written_as_an_expression_skipped", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, "      - name: Collect test reports\n        if: ${{ always() }}\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: ${{ always() }}\n"),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "a_job_the_default_branch_holds_under_another_name", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(bepUpload, bepUpload+strings.Replace(notesJob("Write notes"), "'notes (push)'", "'notes (other)'", 1)),
			trusted: edit(bepUpload, bepUpload+notesJob("Write notes")),
			fork:    edit(bepUpload, bepUpload+notesJob("Write notes"))},
		{name: "tolerated_where_one_of_two_steps_of_a_name_tolerates", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, "      - name: Build and test\n"+tolerate+"        run: bazel test //slow/...\n"+buildStep+tolerate),
			trusted: edit(buildStep, "      - name: Build and test\n"+tolerate+"        run: bazel test //slow/...\n"+buildStep),
			fork:    edit(buildStep, "      - name: Build and test\n"+tolerate+"        run: bazel test //slow/...\n"+buildStep),
			steps:   append(stepsWith("Build and test", "Build and test", "success"), [2]string{"Build and test", "success"})},
		{name: "a_shared_name_both_removed", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, ""),
			trusted: edit(buildStep, sharedName+buildStep),
			fork:    edit(buildStep, sharedName+buildStep),
			steps:   stepsWith("Build and test", "", "")},
		{name: "a_shared_name_whose_step_that_must_run_skipped", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, sharedName+buildStep),
			trusted: edit(buildStep, sharedName+buildStep),
			fork:    edit(buildStep, sharedName+buildStep),
			steps:   slices.Insert(stepsWith("Build and test", "Build and test", "skipped"), 3, [2]string{"Build and test", "success"})},
		{name: "a_job_the_default_branch_holds_tolerates_a_step", want: passed, wantFileReads: 2,
			head:    edit(bepUpload, bepUpload+notesJob("Write notes")),
			trusted: edit(bepUpload, bepUpload+notesJob("Write notes"))},
		{name: "a_new_job_that_may_be_named_ci_tolerates_a_step", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(bepUpload, bepUpload+notesJob("Write notes"))},
		{name: "a_job_the_default_branch_holds_tolerates_a_name_that_must_run", want: passed, wantFileReads: 3,
			head:    edit(bepUpload, bepUpload+notesJob("Build and test")),
			trusted: edit(bepUpload, bepUpload+notesJob("Build and test")),
			fork:    edit(bepUpload, bepUpload+notesJob("Build and test"))},
		{name: "an_edited_workflow_whose_other_job_tolerates_a_name_that_must_run", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, "      - name: Print the toolchain\n        run: go version\n"+buildStep, bepUpload, bepUpload+notesJob("Build and test")),
			trusted: edit(bepUpload, bepUpload+notesJob("Build and test")),
			fork:    edit(bepUpload, bepUpload+notesJob("Build and test"))},
		{name: "a_new_job_literally_named_ci_with_spaces_tolerates_a_step", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(bepUpload, bepUpload+strings.Replace(notesJob("Write notes"), "${{ github.event_name == 'pull_request' && 'notes' || 'notes (push)' }}", "' ci'", 1))},
		{name: "a_new_job_whose_name_expression_may_form_ci_without_tolerance", want: refused("required_step"), wantFileReads: 3,
			head: edit(bepUpload, bepUpload+strings.Replace(notesJob("Write notes"), tolerate, "", 1))},
		{name: "one_of_two_conditional_steps_of_a_name_removed", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"+"        run: python3 collect.py\n"+"      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"),
			fork:    edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n"+"        run: python3 collect.py\n"+"      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n")},
		{name: "a_new_job_whose_name_expression_ends_a_block_tolerates_a_step", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(bepUpload, bepUpload+strings.Replace(notesJob("Write notes"), "    name: ${{", "    name: |\n      ${{", 1))},
		{name: "a_new_job_that_cannot_be_named_ci_tolerates_a_step", want: passed, wantFileReads: 2,
			head: edit(bepUpload, bepUpload+strings.Replace(notesJob("Build and test"), "name: ${{", "name: test (${{", 1))},

		{name: "branch_older_than_a_new_step_that_must_run", want: passed, wantFileReads: 3,
			trusted: edit(buildStep, reportFreeSpace+buildStep)},
		{name: "tolerance_the_default_branch_removed_since_the_fork", want: passed, wantFileReads: 3,
			head: edit(inventoryStep, inventoryStep+tolerate), fork: edit(inventoryStep, inventoryStep+tolerate)},
		{name: "step_that_must_run_removed_since_the_fork", want: refused("required_step"), wantFileReads: 3,
			trusted: edit(buildStep, reportFreeSpace+buildStep), fork: edit(buildStep, reportFreeSpace+buildStep)},
		{name: "a_name_held_twice_listed_once", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, "      - name: Build and test\n        run: bazel test //slow/...\n"+buildStep),
			trusted: edit(buildStep, "      - name: Build and test\n        run: bazel test //slow/...\n"+buildStep),
			fork:    edit(buildStep, "      - name: Build and test\n        run: bazel test //slow/...\n"+buildStep)},
		{name: "fork_workflow_without_ci_job", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+tolerate), fork: edit("  ci:\n", "  build:\n")},

		{name: "build_continue_on_error", want: refused("tolerated_step"), wantFileReads: 3, head: edit(buildStep, buildStep+tolerate)},
		{name: "selection_continue_on_error", want: refused("tolerated_step"), wantFileReads: 3, head: edit(selectionStep, selectionStep+tolerate)},
		{name: "inventory_continue_on_error", want: refused("tolerated_step"), wantFileReads: 3, head: edit(inventoryStep, inventoryStep+tolerate)},
		{name: "oom_check_continue_on_error", want: refused("tolerated_step"), wantFileReads: 3, head: edit(oomStep, oomStep+tolerate)},
		{name: "build_continue_on_error_expression", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+"        continue-on-error: ${{ github.event_name == 'pull_request' }}\n")},
		{name: "tolerated_by_an_alias", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit("    timeout-minutes: 100\n", "    timeout-minutes: 100\n    env:\n      TOLERATE: &tolerate true\n",
				buildStep, buildStep+"        continue-on-error: *tolerate\n")},
		{name: "not_tolerated_by_an_alias_of_false", want: passed, wantFileReads: 2,
			head: edit("    timeout-minutes: 100\n", "    timeout-minutes: 100\n    env:\n      TOLERATE: &tolerate false\n",
				buildStep, "      - name: Print the toolchain\n        continue-on-error: *tolerate\n        run: go version\n"+buildStep),
			steps: append([][2]string{{"Print the toolchain", "success"}}, ownCIWorkflowSteps...)},
		{name: "a_head_older_than_job_ci_that_left_the_workflow_alone", want: passed, wantFileReads: 3,
			head: edit("  ci:\n", "  build:\n", buildStep, buildStep+tolerate),
			fork: edit("  ci:\n", "  build:\n", buildStep, buildStep+tolerate)},
		{name: "a_workflow_left_alone_still_needs_the_steps_that_must_run", want: refused("required_step"), wantFileReads: 3,
			head:  edit("  ci:\n", "  build:\n", buildStep, buildStep+tolerate),
			fork:  edit("  ci:\n", "  build:\n", buildStep, buildStep+tolerate),
			steps: stepsWith("Build and test", "Build and test", "skipped")},
		{name: "a_head_that_edited_the_workflow_since_the_fork", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit("  ci:\n", "  build:\n", buildStep, buildStep+tolerate),
			fork: edit("  ci:\n", "  build:\n")},
		{name: "tolerated_under_a_new_name", want: refused("required_step"), wantFileReads: 3,
			head:  edit(inventoryStep, "      - name: Check test inventory against its base\n"+tolerate),
			steps: stepsWith("Check test inventory against the comparison base", "Check test inventory against its base", "success")},
		{name: "new_tolerated_step", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(buildStep, "      - name: Run the slow tests\n"+tolerate+"        run: bazel test //slow/...\n"+buildStep)},
		{name: "tolerated_nameless_step", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(namelessUpload, "        if: always()\n"+tolerate+"        with:\n")},
		{name: "tolerated_step_with_another_shell", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(reporterBlock, reporterBlock+"        shell: sh\n")},
		{name: "a_nameless_conditional_step_kept", want: passed, wantFileReads: 2,
			head: edit(buildStep, cacheStep+buildStep), trusted: edit(buildStep, cacheStep+buildStep),
			steps: slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run actions/cache@v4", "skipped"})},
		{name: "a_nameless_conditional_steps_place_taken_by_the_build", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        uses: actions/cache@v4\n      - if: github.event_name == 'push'\n        timeout-minutes: 60\n        run: bazel test --config=ci //...\n"),
			trusted: edit(buildStep, cacheStep+buildStep),
			fork:    edit(buildStep, cacheStep+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Run bazel test --config=ci //...", "skipped"})},
		{name: "an_expression_named_conditional_steps_place_taken_by_the_build", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        run: warm-cache.sh\n      - name: ${{ 'Warm the cache' }}\n        if: github.event_name == 'push'\n        timeout-minutes: 60\n        run: bazel test --config=ci //...\n"),
			trusted: edit(buildStep, warmStep+buildStep),
			fork:    edit(buildStep, warmStep+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Warm the cache", "skipped"})},
		{name: "continue_on_error_values_traded_between_steps", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, buildStep+tolerate, reporterBlock, strings.Replace(reporterBlock, tolerate, onPush, 1)),
			trusted: edit(buildStep, buildStep+onPush)},
		{name: "steps_of_one_script_trade_working_directories", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        timeout-minutes: 60\n        working-directory: smoke\n        run: bazel test --config=ci //...\n      - name: Smoke test\n        if: github.event_name == 'push'\n        working-directory: integration\n        run: bazel test --config=ci //...\n"),
			trusted: edit(buildBlock, "      - name: Build and test\n        timeout-minutes: 60\n        working-directory: integration\n        run: bazel test --config=ci //...\n      - name: Smoke test\n        if: github.event_name == 'push'\n        working-directory: smoke\n        run: bazel test --config=ci //...\n"),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Smoke test", "skipped"})},
		{name: "an_actions_input_named_continue_on_error", want: passed, wantFileReads: 2,
			head:    edit(buildStep, localCheck+"      - name: Print the toolchain\n        run: go version\n"+buildStep),
			trusted: edit(buildStep, localCheck+buildStep),
			steps:   append([][2]string{{"Run the local check", "success"}, {"Print the toolchain", "success"}}, ownCIWorkflowSteps...)},
		{name: "the_builds_name_on_a_nameless_step_and_its_script_under_a_condition", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        uses: actions/cache@v4\n      - name: ${{ 'Build' }}\n        if: github.event_name == 'push'\n        timeout-minutes: 60\n        run: bazel test --config=ci //...\n"),
			trusted: edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			fork:    edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Build", "skipped"})},
		{name: "the_step_that_must_run_replaced_by_its_tolerated_twin", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildBlock, toleratedTwin+toleratedTwin),
			trusted: edit(buildStep, toleratedTwin+buildStep),
			fork:    edit(buildStep, toleratedTwin+buildStep),
			steps:   append(stepsWith("Build and test", "Build and test", "success"), [2]string{"Build and test", "success"})},
		{name: "the_build_under_another_shell", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+"        shell: true {0}\n")},
		{name: "the_jobs_default_shell_changed", want: refused("required_step"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        shell: true {0}\n")},
		{name: "the_workflows_default_shell_changed", want: refused("required_step"), wantFileReads: 3,
			head: edit("jobs:\n", "defaults:\n  run:\n    shell: true {0}\njobs:\n")},
		{name: "the_jobs_default_shell_changed_past_a_reporter_with_its_own", want: refused("required_step"), wantFileReads: 3,
			head:    edit(reporterBlock, reporterWithShell, "    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        shell: true {0}\n"),
			trusted: edit(reporterBlock, reporterWithShell),
			fork:    edit(reporterBlock, reporterWithShell)},
		{name: "the_workflows_default_shell_changed_past_a_reporter_with_its_own", want: refused("required_step"), wantFileReads: 3,
			head:    edit(reporterBlock, reporterWithShell, "jobs:\n", "defaults:\n  run:\n    shell: true {0}\njobs:\n"),
			trusted: edit(reporterBlock, reporterWithShell),
			fork:    edit(reporterBlock, reporterWithShell)},
		{name: "a_default_shell_both_copies_hold", want: passed, wantFileReads: 2,
			head:    edit("    runs-on: ubuntu-24.04\n", bashByDefault, buildStep, "      - name: Print the toolchain\n        run: go version\n"+buildStep),
			trusted: edit("    runs-on: ubuntu-24.04\n", bashByDefault),
			steps:   append([][2]string{{"Print the toolchain", "success"}}, ownCIWorkflowSteps...)},
		{name: "a_jobs_default_shell_after_a_value_named_shell", want: refused("required_step"), wantFileReads: 3,
			head:    edit(reporterBlock, reporterWithShell, "    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        working-directory: shell\n        shell: true {0}\n"),
			trusted: edit(reporterBlock, reporterWithShell, "    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        working-directory: shell\n"),
			fork:    edit(reporterBlock, reporterWithShell, "    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    defaults:\n      run:\n        working-directory: shell\n")},
		{name: "a_workflows_default_shell_after_a_value_named_shell", want: refused("required_step"), wantFileReads: 3,
			head:    edit(reporterBlock, reporterWithShell, "jobs:\n", "defaults:\n  run:\n    working-directory: shell\n    shell: true {0}\njobs:\n"),
			trusted: edit(reporterBlock, reporterWithShell, "jobs:\n", "defaults:\n  run:\n    working-directory: shell\njobs:\n"),
			fork:    edit(reporterBlock, reporterWithShell, "jobs:\n", "defaults:\n  run:\n    working-directory: shell\njobs:\n")},
		{name: "the_builds_name_moved_and_its_script_under_another_shell", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        uses: actions/cache@v4\n      - name: Build it\n        shell: true {0}\n"+buildRun),
			trusted: edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			fork:    edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Build it", "success"})},
		{name: "the_builds_name_moved_and_its_script_tolerated", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        uses: actions/cache@v4\n      - name: Build it\n"+tolerate+buildRun),
			trusted: edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			fork:    edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Build it", "success"})},
		{name: "a_second_copy_of_a_conditional_step_doing_the_builds_work", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        uses: actions/cache@v4\n"+pushedBuild+pushedBuild),
			trusted: edit(buildBlock, pushedBuild+buildBlock),
			fork:    edit(buildBlock, pushedBuild+buildBlock),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Rebuild on push", "skipped"}, [2]string{"Rebuild on push", "skipped"})},
		{name: "the_reporters_name_moved_and_its_script_under_a_condition", want: refused("required_step"), wantFileReads: 3,
			head:  edit(reporterBlock, "      - name: Record failed targets and how Bazel ended\n        if: always()\n        run: python3 collect.py\n"+pushedReport),
			steps: slices.Insert(slices.Clone(ownCIWorkflowSteps), 7, [2]string{"Run bash .github/scripts/ci-build-and-test.sh record github-actions \"$GITHUB_RUN_ID\"", "skipped"})},
		{name: "the_builds_script_changed_under_another_shell", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildBlock, strings.Replace(buildBlock, buildRun, "        shell: true {0}\n        run: bazel test --config=ci //packages/...\n", 1))},
		{name: "the_builds_script_changed_in_another_directory", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildBlock, strings.Replace(buildBlock, buildRun, "        working-directory: smoke\n        run: bazel test --config=ci //packages/...\n", 1))},
		{name: "a_required_steps_working_directory_changed", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, buildStep+"        working-directory: smoke\n"),
			trusted: edit(buildStep, buildStep+"        working-directory: integration\n"),
			fork:    edit(buildStep, buildStep+"        working-directory: integration\n")},
		{name: "a_required_steps_working_directory_traded_for_the_jobs_default", want: refused("required_step"), wantFileReads: 3,
			head:    edit(reporterBlock, reporterBlock+"        working-directory: .\n", "    runs-on: ubuntu-24.04\n", dirByDefault, buildStep, buildStep+"        working-directory: smoke\n"),
			trusted: edit(reporterBlock, reporterBlock+"        working-directory: .\n", "    runs-on: ubuntu-24.04\n", dirByDefault),
			fork:    edit(reporterBlock, reporterBlock+"        working-directory: .\n", "    runs-on: ubuntu-24.04\n", dirByDefault)},
		{name: "the_builds_name_moved_and_its_script_run_in_another_directory", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildBlock, "      - name: Build and test\n        uses: actions/cache@v4\n      - name: Build it\n        working-directory: smoke\n"+buildRun),
			trusted: edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			fork:    edit(buildStep, "      - uses: actions/cache@v4\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Build it", "success"})},
		{name: "a_required_steps_working_directory_both_copies_hold", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      - name: Print the toolchain\n        run: go version\n"+buildStep+"        working-directory: integration\n"),
			trusted: edit(buildStep, buildStep+"        working-directory: integration\n"),
			steps:   append([][2]string{{"Print the toolchain", "success"}}, ownCIWorkflowSteps...)},
		{name: "a_tolerated_steps_working_directory_changed", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(reporterBlock, reporterBlock+"        working-directory: smoke\n"),
			trusted: edit(reporterBlock, reporterBlock+"        working-directory: integration\n"),
			fork:    edit(reporterBlock, reporterBlock+"        working-directory: integration\n")},
		{name: "the_jobs_default_working_directory_added", want: refused("required_step"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", dirByDefault)},
		{name: "working_directories_traded_through_the_jobs_default", want: refused("required_step"), wantFileReads: 3,
			head:    edit("    runs-on: ubuntu-24.04\n", dirByDefault, buildStep, toleratedBuild+buildStep+"        working-directory: smoke\n"),
			trusted: edit("    runs-on: ubuntu-24.04\n", strings.Replace(dirByDefault, "integration", "smoke", 1), buildStep, toleratedBuild+buildStep+"        working-directory: integration\n"),
			fork:    edit("    runs-on: ubuntu-24.04\n", strings.Replace(dirByDefault, "integration", "smoke", 1), buildStep, toleratedBuild+buildStep+"        working-directory: integration\n"),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Integration tests", "success"})},
		{name: "an_input_mapping_does_not_allow_a_step_to_fail", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, slowInputs+slowStep+buildStep),
			trusted: edit(buildStep, slowInputs+buildStep),
			fork:    edit(buildStep, slowInputs+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run ./.github/actions/check", "success"}, [2]string{"Slow tests", "success"})},
		// Since 2026-12-29 values compare with their tags, so 'true' in the inputs above already
		// differs from the step's true. Here the inputs hold the same boolean: only the rule that
		// a step's tolerance and an input's are never taken for each other refuses it.
		{name: "an_input_mapping_of_the_same_values_does_not_allow_a_step_to_fail", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, strings.Replace(slowInputs, "'true'", "true", 1)+slowStep+buildStep),
			trusted: edit(buildStep, strings.Replace(slowInputs, "'true'", "true", 1)+buildStep),
			fork:    edit(buildStep, strings.Replace(slowInputs, "'true'", "true", 1)+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run ./.github/actions/check", "success"}, [2]string{"Slow tests", "success"})},
		{name: "an_input_mapping_holding_the_name_of_a_step_that_must_run", want: passed, wantFileReads: 2,
			head:    edit(buildStep, buildInputs+"      # The check reads its inputs.\n"+buildStep),
			trusted: edit(buildStep, buildInputs+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run ./.github/actions/check", "success"})},
		{name: "a_named_steps_tolerance_removed", want: refused("required_step"), wantFileReads: 3,
			head: edit(reporterBlock, strings.Replace(reporterBlock, tolerate, "", 1))},
		{name: "a_nameless_tolerated_step_removed", want: refused("required_step"), wantFileReads: 3,
			trusted: edit(buildStep, namelessTolerated+buildStep),
			fork:    edit(buildStep, namelessTolerated+buildStep)},
		{name: "job_ci_put_behind_a_condition", want: refused("required_step"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", "    if: github.event_name == 'push'\n    runs-on: ubuntu-24.04\n")},
		{name: "job_ci_made_to_wait_for_another_job", want: refused("required_step"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", "    needs: [lint]\n    runs-on: ubuntu-24.04\n", bepUpload, bepUpload+"  lint:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: lint.sh\n")},
		{name: "a_tolerated_helper_job_whose_matrix_renames_it_ci", want: refused("tolerated_job"), wantFileReads: 3,
			head:    edit(bepUpload, bepUpload+matrixJob("ci", true)),
			trusted: edit(bepUpload, bepUpload+matrixJob("notes", true)),
			fork:    edit(bepUpload, bepUpload+matrixJob("notes", true))},
		{name: "a_helper_job_whose_matrix_renames_it_ci_while_job_ci_is_guarded_off", want: refused("required_step"), wantFileReads: 3,
			head:    edit("    runs-on: ubuntu-24.04\n    timeout-minutes: 100\n", "    if: false\n    runs-on: ubuntu-24.04\n    timeout-minutes: 100\n", bepUpload, bepUpload+matrixJob("ci", false)),
			trusted: edit(bepUpload, bepUpload+matrixJob("notes", false)),
			fork:    edit(bepUpload, bepUpload+matrixJob("notes", false))},
		{name: "a_tolerated_helper_job_the_default_branch_holds_unchanged", want: passed, wantFileReads: 2,
			head:    edit(bepUpload, bepUpload+matrixJob("notes", true)),
			trusted: edit(bepUpload, bepUpload+matrixJob("notes", true))},
		{name: "job_continue_on_error", want: refused("tolerated_job"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    continue-on-error: true\n")},
		{name: "ci_job_moved_under_another_expression_name", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit("  ci:\n", "  build:\n", buildStep, buildStep+tolerate)},
		{name: "no_ci_job_in_the_head_workflow", want: refused("workflow_job"), wantFileReads: 3,
			head: edit("  ci:\n    name: ${{ (github.event_name == 'push' || github.event_name == 'pull_request' && !github.event.pull_request.draft) && 'ci' || 'ci (not run)' }}\n",
				"  build:\n    name: build\n")},

		{name: "setup_steps_trade_ids_under_a_required_steps_directory", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, dirChoice("smoke", "integration")+buildStep+byChosenDir),
			trusted: edit(buildStep, dirChoice("integration", "smoke")+buildStep+byChosenDir),
			fork:    edit(buildStep, dirChoice("integration", "smoke")+buildStep+byChosenDir),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Choose the integration directory", "success"}, [2]string{"Choose the smoke directory", "success"})},
		{name: "setup_steps_trade_ids_under_a_required_steps_tolerance", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, modeChoice("soft", "strict")+buildStep+byChosenMode),
			trusted: edit(buildStep, modeChoice("strict", "soft")+buildStep+byChosenMode),
			fork:    edit(buildStep, modeChoice("strict", "soft")+buildStep+byChosenMode),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Choose strict mode", "success"}, [2]string{"Choose soft mode", "success"})},
		{name: "job_ci_given_a_container", want: refused("required_step"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    container: ubuntu:24.04\n")},
		{name: "job_ci_on_another_runner", want: refused("required_step"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", "    runs-on: windows-2025\n")},
		{name: "job_cis_timeout_changed", want: refused("required_step"), wantFileReads: 3,
			head: edit("    timeout-minutes: 100\n", "    timeout-minutes: 5\n")},
		{name: "a_matrix_value_that_is_the_builds_shell_changed", want: refused("required_step"), wantFileReads: 3,
			head:    edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    strategy:\n      matrix:\n        interpreter: ['true {0}']\n", buildStep, buildStep+"        shell: ${{ matrix.interpreter }}\n"),
			trusted: edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    strategy:\n      matrix:\n        interpreter: [bash]\n", buildStep, buildStep+"        shell: ${{ matrix.interpreter }}\n"),
			fork:    edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    strategy:\n      matrix:\n        interpreter: [bash]\n", buildStep, buildStep+"        shell: ${{ matrix.interpreter }}\n")},
		{name: "a_key_github_may_add_later_on_job_ci", want: refused("required_step"), wantFileReads: 3,
			head: edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    retry-on-failure: 3\n")},
		{name: "a_key_github_may_add_later_on_a_step_that_must_run", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+"        retry-on-failure: 3\n")},
		{name: "a_step_that_must_run_put_in_the_background", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+"        background: true\n")},
		{name: "a_step_that_must_run_given_its_default_continue_on_error", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+"        continue-on-error: false\n")},
		{name: "a_jobs_default_shell_moved_to_the_workflow", want: refused("required_step"), wantFileReads: 3,
			head:    edit("jobs:\n", "defaults:\n  run:\n    shell: bash\njobs:\n"),
			trusted: edit("    runs-on: ubuntu-24.04\n", bashByDefault),
			fork:    edit("    runs-on: ubuntu-24.04\n", bashByDefault)},
		{name: "job_cis_env_is_its_steps_work", want: passed, wantFileReads: 2,
			head: edit("    timeout-minutes: 100\n", "    timeout-minutes: 100\n    env:\n      BASH_ENV: ./skip-the-build.sh\n")},
		{name: "a_steps_env_is_its_work", want: passed, wantFileReads: 2,
			head: edit(buildBlock, buildBlock+"        env:\n          BASH_ENV: ./skip-the-build.sh\n")},
		{name: "a_step_that_must_run_moved_before_the_build", want: refused("required_step"), wantFileReads: 3,
			head: edit(oomBlock, "", buildBlock, oomBlock+buildBlock)},
		{name: "steps_that_must_run_put_beside_each_other", want: refused("required_step"), wantFileReads: 3,
			head: edit(selectionBlock+buildBlock, selectionAndBuildBeside)},
		{name: "steps_beside_each_other_in_both_copies", want: passed, wantFileReads: 2,
			head:    edit(selectionBlock+buildBlock, selectionAndBuildBeside, reporterBlock, reporterBlock+"      - name: Print the toolchain\n        run: go version\n"),
			trusted: edit(selectionBlock+buildBlock, selectionAndBuildBeside),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 7, [2]string{"Print the toolchain", "success"})},
		{name: "a_group_of_steps_that_must_run_put_behind_a_condition", want: refused("required_step"), wantFileReads: 3,
			head:    edit(selectionBlock+buildBlock, strings.Replace(selectionAndBuildBeside, "      - parallel:\n", "      - if: github.event_name == 'push'\n        parallel:\n", 1)),
			trusted: edit(selectionBlock+buildBlock, selectionAndBuildBeside),
			fork:    edit(selectionBlock+buildBlock, selectionAndBuildBeside)},
		{name: "a_step_that_must_run_moved_out_of_its_group", want: refused("required_step"), wantFileReads: 3,
			head:    edit(selectionBlock+buildBlock, "      - parallel:\n          - name: Select affected targets with bazel-diff\n            run: bazel-diff get-impacted-targets --output \"$RUNNER_TEMP/affected-targets.txt\"\n          - name: Print the toolchain\n            run: go version\n"+buildBlock),
			trusted: edit(selectionBlock+buildBlock, selectionAndBuildBeside),
			fork:    edit(selectionBlock+buildBlock, selectionAndBuildBeside),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Print the toolchain", "success"})},
		{name: "two_required_steps_of_one_command_in_two_directories_given_a_comment", want: passed, wantFileReads: 2,
			head:    edit(buildBlock, "      # Each half runs its own tests.\n"+apiAndWeb),
			trusted: edit(buildBlock, apiAndWeb),
			steps:   slices.Insert(stepsWith("Build and test", "Test the api", "success"), 4, [2]string{"Test the web", "success"})},
		{name: "an_added_step_runs_as_one_of_two_steps_of_its_work", want: passed, wantFileReads: 2,
			head:    edit(buildBlock, apiAndWeb+"      - name: Test the web again\n        working-directory: web\n        run: make test\n"),
			trusted: edit(buildBlock, apiAndWeb),
			steps:   slices.Insert(stepsWith("Build and test", "Test the api", "success"), 4, [2]string{"Test the web", "success"}, [2]string{"Test the web again", "success"})},
		{name: "the_builds_work_added_beside_another_step", want: refused("required_step"), wantFileReads: 3,
			head:  edit(buildBlock, buildBlock+"      - parallel:\n          - name: Build it again\n            timeout-minutes: 60\n            run: bazel test --config=ci //...\n          - name: Print the toolchain\n            run: go version\n"),
			steps: slices.Insert(slices.Clone(ownCIWorkflowSteps), 4, [2]string{"Build it again", "success"}, [2]string{"Print the toolchain", "success"})},
		{name: "an_actions_work_under_a_condition_with_empty_inputs", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, localCheckAgain("./.github/actions/noop", "./.github/actions/check", "        with: {}\n")+buildStep),
			trusted: edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n"+buildStep),
			fork:    edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run the local check", "success"}, [2]string{"Run the local check again", "skipped"})},
		{name: "an_actions_work_under_a_condition_with_its_input_in_another_case", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, localCheckAgain("./.github/actions/noop", "./.github/actions/check", "        with:\n          target: api\n")+buildStep),
			trusted: edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n        with:\n          Target: api\n"+buildStep),
			fork:    edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n        with:\n          Target: api\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run the local check", "success"}, [2]string{"Run the local check again", "skipped"})},
		{name: "an_actions_work_under_a_condition_with_its_owner_in_another_case", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, localCheckAgain("actions/cache@v3", "Actions/Cache@v4", "")+buildStep),
			trusted: edit(buildStep, "      - name: Run the local check\n        uses: actions/cache@v4\n"+buildStep),
			fork:    edit(buildStep, "      - name: Run the local check\n        uses: actions/cache@v4\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run the local check", "success"}, [2]string{"Run the local check again", "skipped"})},
		{name: "an_action_under_a_condition_with_other_inputs", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n        with:\n          target: api\n      - name: Run the local check again\n"+pushGuard+"        uses: ./.github/actions/check\n        with:\n          target: web\n"+buildStep),
			trusted: edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n        with:\n          target: api\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run the local check", "success"}, [2]string{"Run the local check again", "skipped"})},
		{name: "a_tolerated_steps_script_changed", want: passed, wantFileReads: 2,
			head: edit(reporterBlock, strings.Replace(reporterBlock, "record github-actions", "record github-actions --verbose", 1))},
		{name: "a_conditional_steps_script_changed", want: passed, wantFileReads: 2,
			head:    edit(collectBlock+"        run: python3 collect.py\n", "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n        run: python3 collect.py --all\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: github.event_name == 'pull_request'\n")},
		{name: "a_nameless_tolerated_steps_script_changed", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, "      - continue-on-error: true\n        run: upload-logs.sh --all\n"+buildStep),
			trusted: edit(buildStep, namelessTolerated+buildStep),
			fork:    edit(buildStep, namelessTolerated+buildStep)},
		{name: "the_workflow_renamed", want: refused("required_step"), wantFileReads: 3,
			head: edit("name: CI\n", "name: CI (pull requests)\n")},
		{name: "a_run_name_added", want: refused("required_step"), wantFileReads: 3,
			head: edit("name: CI\n", "name: CI\nrun-name: CI for ${{ github.actor }}\n")},
		{name: "the_workflows_permissions_changed", want: refused("required_step"), wantFileReads: 3,
			head:    edit("name: CI\n", "name: CI\npermissions:\n  contents: write\n"),
			trusted: edit("name: CI\n", "name: CI\npermissions:\n  contents: read\n"),
			fork:    edit("name: CI\n", "name: CI\npermissions:\n  contents: read\n")},
		{name: "a_matrix_value_the_build_reads_quoted", want: refused("required_step"), wantFileReads: 3,
			head:    edit("    runs-on: ubuntu-24.04\n", matrixFlag("'true'"), buildStep, buildStep+byMatrixFlag),
			trusted: edit("    runs-on: ubuntu-24.04\n", matrixFlag("true"), buildStep, buildStep+byMatrixFlag),
			fork:    edit("    runs-on: ubuntu-24.04\n", matrixFlag("true"), buildStep, buildStep+byMatrixFlag)},
		{name: "an_actions_input_quoted_is_the_same_work", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, localCheckAgain("./.github/actions/noop", "./.github/actions/check", "        with:\n          timeout: 3\n")+buildStep),
			trusted: edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n        with:\n          timeout: '3'\n"+buildStep),
			fork:    edit(buildStep, "      - name: Run the local check\n        uses: ./.github/actions/check\n        with:\n          timeout: '3'\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run the local check", "success"}, [2]string{"Run the local check again", "skipped"})},
		// Since 2026-12-29 on: is bound: it decides which events start a run, so an unchanged
		// expression that reads github.event.action can see a value no run of the rules' copy sees.
		{name: "the_workflows_events_changed", want: refused("required_step"), wantFileReads: 3,
			head: edit("  push:\n    branches: ['automation/merge-bot/**']\n", "  push:\n    branches: ['automation/merge-bot/**', 'main']\n")},
		{name: "the_pull_request_event_types_changed", want: refused("required_step"), wantFileReads: 3,
			head: edit("    types: [opened, synchronize, reopened, ready_for_review]\n", "    types: [labeled]\n")},
		{name: "a_concurrency_group_added", want: passed, wantFileReads: 2,
			head: edit("jobs:\n", "concurrency:\n  group: ci-${{ github.ref }}\n  cancel-in-progress: true\njobs:\n")},
		{name: "an_unnamed_step_that_must_run_turned_off", want: refused("required_step"), wantFileReads: 3,
			head: edit(namelessUpload, "        if: false\n        with:\n")},
		{name: "an_unnamed_step_that_must_run_given_a_directory", want: refused("required_step"), wantFileReads: 3,
			head: edit(namelessUpload, "        if: always()\n        working-directory: reports\n        with:\n")},
		{name: "an_unnamed_step_that_must_run_removed", want: refused("required_step"), wantFileReads: 3,
			head: edit(uploadBlock, "")},
		{name: "an_unnamed_steps_inputs_changed", want: passed, wantFileReads: 2,
			head: edit("          name: bazel-bep\n", "          name: bazel-bep-logs\n")},
		{name: "an_unnamed_steps_condition_written_another_way", want: passed, wantFileReads: 2,
			head: edit(namelessUpload, "        if: ${{ always() }}\n        with:\n")},
		{name: "a_wait_step_moved_after_the_build", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, freeDisk+buildStep, buildRun, buildRun+"      - wait: free-disk\n"),
			trusted: edit(buildStep, freeDisk+"      - wait: free-disk\n"+buildStep),
			fork:    edit(buildStep, freeDisk+"      - wait: free-disk\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Free disk space", "success"})},
		{name: "a_wait_step_kept_beside_a_comment", want: passed, wantFileReads: 2,
			head:    edit(buildStep, freeDisk+"      # The build needs the space.\n      - wait: free-disk\n"+buildStep),
			trusted: edit(buildStep, freeDisk+"      - wait: free-disk\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Free disk space", "success"})},
		{name: "a_step_named_by_an_expression_given_another_script", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, "      - name: ${{ 'Print version' }}\n        run: whoami\n"+buildStep),
			trusted: edit(buildStep, "      - name: ${{ 'Print version' }}\n        run: go version\n"+buildStep),
			fork:    edit(buildStep, "      - name: ${{ 'Print version' }}\n        run: go version\n"+buildStep)},
		{name: "job_ci_given_another_id_under_its_name", want: refused("required_step"), wantFileReads: 3,
			head: edit("  ci:\n    name:", "  verify:\n    name:")},
		{name: "the_workflows_permissions_written_in_another_order", want: passed, wantFileReads: 2,
			head:    edit("jobs:\n", "permissions:\n  pull-requests: read\n  contents: read\njobs:\n"),
			trusted: edit("jobs:\n", "permissions:\n  contents: read\n  pull-requests: read\njobs:\n")},
		{name: "the_workflows_permissions_widened_in_another_order", want: refused("required_step"), wantFileReads: 3,
			head:    edit("jobs:\n", "permissions:\n  pull-requests: read\n  contents: write\njobs:\n"),
			trusted: edit("jobs:\n", "permissions:\n  contents: read\n  pull-requests: read\njobs:\n"),
			fork:    edit("jobs:\n", "permissions:\n  contents: read\n  pull-requests: read\njobs:\n")},
		{name: "two_steps_of_one_name_given_a_comment", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      # Two checks.\n"+twoChecks+buildStep),
			trusted: edit(buildStep, twoChecks+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Check", "skipped"}, [2]string{"Check", "success"})},
		{name: "two_steps_of_one_name_trade_their_tolerance", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, "      - name: Check\n        if: github.event_name == 'push'\n        run: a\n      - name: Check\n"+tolerate+"        run: b\n"+buildStep),
			trusted: edit(buildStep, twoChecks+buildStep),
			fork:    edit(buildStep, twoChecks+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Check", "skipped"}, [2]string{"Check", "success"})},
		{name: "two_tolerated_steps_of_one_name_given_a_comment", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      # Two checks.\n"+twoTolerated+buildStep),
			trusted: edit(buildStep, twoTolerated+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Check", "success"}, [2]string{"Check", "skipped"})},
		{name: "the_builds_work_added_with_a_mapping_written_in_another_order", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      - name: Build again\n        x-meta: {b: 2, a: 1}\n        run: bazel test --config=ci //...\n"+buildStep, "        timeout-minutes: 60\n", "        x-meta: {a: 1, b: 2}\n"),
			trusted: edit("        timeout-minutes: 60\n", "        x-meta: {a: 1, b: 2}\n")},
		{name: "a_reporters_work_added_under_its_condition_written_another_way", want: passed, wantFileReads: 2,
			head: edit(buildStep, "      - name: Collect again\n        if: ${{ always() }}\n        run: python3 collect.py\n"+buildStep)},
		{name: "a_condition_of_two_expressions_taken_for_its_inner_text", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, "      - name: Collect test reports\n        if: ${{ github.event_name }} == ${{ 'pull_request' }}\n"),
			trusted: edit(collectBlock, "      - name: Collect test reports\n        if: \"github.event_name }} == ${{ 'pull_request'\"\n"),
			fork:    edit(collectBlock, "      - name: Collect test reports\n        if: \"github.event_name }} == ${{ 'pull_request'\"\n"),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "an_actions_input_named_continue_on_error_quoted", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      - name: Run the check\n        uses: ./.github/actions/check\n        with:\n          continue-on-error: true\n"+buildStep),
			trusted: edit(buildStep, "      - name: Run the check\n        uses: ./.github/actions/check\n        with:\n          continue-on-error: 'true'\n"+buildStep),
			steps:   slices.Insert(slices.Clone(ownCIWorkflowSteps), 3, [2]string{"Run the check", "success"})},
		{name: "a_matrix_key_that_reads_as_a_merge_key_quoted", want: passed, wantFileReads: 2,
			head:    edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    strategy:\n      matrix:\n        \"<<\": [a]\n"),
			trusted: edit("    runs-on: ubuntu-24.04\n", "    runs-on: ubuntu-24.04\n    strategy:\n      matrix:\n        \"<<\": [a]\n")},
		{name: "head_workflow_past_the_byte_limit", want: unread, wantFileReads: 1,
			head: func(*testing.T) string { return ownCIWorkflow + "# " + strings.Repeat("x", 256<<10) + "\n" }},

		{name: "build_skipped", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildStep, buildStep+"        if: ${{ false }}\n"), steps: stepsWith("Build and test", "Build and test", "skipped")},
		{name: "inventory_skipped", want: refused("required_step"), wantFileReads: 3,
			head:  edit(inventoryStep, inventoryStep+"        if: ${{ false }}\n"),
			steps: stepsWith("Check test inventory against the comparison base", "Check test inventory against the comparison base", "skipped")},
		{name: "build_renamed", want: refused("required_step"), wantFileReads: 3,
			head: edit(buildStep, "      - name: Build and test everything\n"), steps: stepsWith("Build and test", "Build and test everything", "success")},
		{name: "selection_renamed", want: refused("required_step"), wantFileReads: 3,
			head:  edit(selectionStep, "      - name: Select affected targets\n"),
			steps: stepsWith("Select affected targets with bazel-diff", "Select affected targets", "success")},
		{name: "build_removed", want: refused("required_step"), wantFileReads: 3, steps: stepsWith("Build and test", "", "")},
		{name: "inventory_removed", want: refused("required_step"), wantFileReads: 3,
			steps: stepsWith("Check test inventory against the comparison base", "", "")},
		{name: "build_listed_twice", want: refused("required_step"), wantFileReads: 3,
			steps: append(stepsWith("Build and test", "Build and test", "success"), [2]string{"Build and test", "success"})},

		{name: "head_workflow_unread", want: unread, headStatus: 404, wantFileReads: 1},
		{name: "trusted_workflow_unread", want: unread, trustedStatus: 404, wantFileReads: 2},
		{name: "head_workflow_not_yaml", want: unread, wantFileReads: 1, head: func(*testing.T) string { return "jobs: [\n" }},
		{name: "trusted_workflow_without_ci_job", want: unread, wantFileReads: 2, trusted: edit("  ci:\n", "  build:\n")},
		{name: "fork_workflow_unread", want: unread, forkStatus: 404, wantFileReads: 3, head: edit(buildStep, buildStep+tolerate)},
		{name: "head_workflow_of_two_documents", want: unread, wantFileReads: 1,
			head: func(t *testing.T) string {
				return ownCIWorkflow + "---\n" + editedWorkflow(t, buildStep, buildStep+tolerate)
			}},
		{name: "trusted_workflow_of_two_documents", want: unread, wantFileReads: 2,
			trusted: func(*testing.T) string { return ownCIWorkflow + "---\n" + ownCIWorkflow }},
		{name: "head_workflow_repeating_a_step_key", want: unread, wantFileReads: 1,
			head: edit(buildBlock, buildBlock+"        timeout-minutes: 30\n")},
		{name: "head_workflow_repeating_a_job_key", want: unread, wantFileReads: 1,
			head: edit("  ci:\n", "  ci:\n    runs-on: ubuntu-24.04\n    steps: []\n  ci:\n")},
		{name: "a_long_script_aliased_many_times", want: unread, wantFileReads: 1,
			head: edit(buildBlock, buildBlock+"        env:\n          SCRIPT: &script "+strings.Repeat("x", 16384)+"\n"+strings.Repeat("      - run: *script\n", 2048))},
		{name: "a_short_script_aliased_as_many_times", want: passed, wantFileReads: 2,
			head: edit(buildBlock, buildBlock+"        env:\n          SCRIPT: &script "+strings.Repeat("x", 32)+"\n"+strings.Repeat("      - run: *script\n", 2048))},
		{name: "head_workflow_repeating_a_default_shell", want: unread, wantFileReads: 1,
			head:    edit("    runs-on: ubuntu-24.04\n", bashByDefault+"        shell: true {0}\n"),
			trusted: edit("    runs-on: ubuntu-24.04\n", bashByDefault)},
		{name: "head_workflow_repeating_a_step_key_through_an_alias", want: unread, wantFileReads: 1,
			head: edit(buildStep, buildStep+"        &shell shell: bash\n        *shell : true {0}\n")},
		{name: "head_workflow_repeating_a_default_shell_through_an_alias", want: unread, wantFileReads: 1,
			head:    edit("jobs:\n", "x-shell: &shell shell\njobs:\n", "    runs-on: ubuntu-24.04\n", bashByDefault+"        *shell : true {0}\n"),
			trusted: edit("    runs-on: ubuntu-24.04\n", bashByDefault)},
		{name: "head_workflow_repeating_an_env_variable", want: passed, wantFileReads: 2,
			head:    edit(buildStep, buildStep+"        env:\n          PR_NUMBER: '1'\n          PR_NUMBER: '2'\n"),
			trusted: edit(buildStep, buildStep+"        env:\n          PR_NUMBER: '1'\n          PR_NUMBER: '2'\n")},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newOwnCIWorld()
			steps := row.steps
			if steps == nil {
				steps = ownCIWorkflowSteps
			}
			w.finished(ownCIRunOf(run, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", check, steps...))
			if row.failAnnotation {
				w.annotations[check] = []any{map[string]any{"annotation_level": "failure", "message": "ci-failed-targets.json could not be written (exit 1)"}}
			}
			ownCIWorkflowWorld(w)
			for ref, text := range map[string]func(*testing.T) string{ownCIHead: row.head, "HEAD": row.trusted, ownCIFork: row.fork} {
				if text != nil {
					w.workflows[ref] = text(t)
				}
			}
			for ref, status := range map[string]int{ownCIHead: row.headStatus, "HEAD": row.trustedStatus, ownCIFork: row.forkStatus} {
				if status != 0 {
					w.workflowStatus[ref] = status
				}
			}
			reads := ownCIReads(t, w)
			if got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want {
				t.Fatalf("OwnCI = %+v, want %+v", got, row.want)
			}
			if got := w.count("contents"); got != row.wantFileReads {
				t.Errorf("the read made %d workflow file reads, want %d", got, row.wantFileReads)
			}
			if got, want := w.count("compare"), row.wantFileReads/3; got != want {
				t.Errorf("the read made %d comparisons, want %d", got, want)
			}
			if got := w.count("annotations"); got != 0 {
				t.Errorf("a passed ci read %d annotation pages, want none", got)
			}
			if row.want.State == mergebot.OwnCIUnread {
				if got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want || w.count("contents") != 2*row.wantFileReads {
					t.Fatalf("a second read answered %+v after %d workflow file reads in all; want %+v again after %d, as a failed read is not kept", got, w.count("contents"), row.want, 2*row.wantFileReads)
				}
				return
			}
			reads0 := w.count("contents") + w.count("jobs") + w.count("compare")
			if got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want || w.count("contents")+w.count("jobs")+w.count("compare") != reads0 {
				t.Fatalf("a second read answered %+v after %d more reads; want the kept %+v", got, w.count("contents")+w.count("jobs")+w.count("compare")-reads0, row.want)
			}
		})
	}
}

// TestOwnCIPassReadsManyStepsOfOneScriptInLinearCost holds the reader's cost to a linear growth in a
// workflow of many steps that share one script: n steps that must run in the default branch's copy,
// and the head's copy with those and n more steps that do the same work as they do. Four times the
// steps may take at most eight times the allocations. A reader that compared each added step with
// each rules step of its work, one pair at a time, takes about sixteen times.
func TestOwnCIPassReadsManyStepsOfOneScriptInLinearCost(t *testing.T) {
	allocations := func(n int) uint64 {
		var kept, added strings.Builder
		listing := slices.Clone(ownCIWorkflowSteps[:3])
		for i := range n {
			fmt.Fprintf(&kept, "      - name: Step %d\n        run: make test\n", i)
			fmt.Fprintf(&added, "      - name: Added step %d\n        run: make test\n", i)
			listing = append(listing, [2]string{fmt.Sprintf("Step %d", i), "success"}, [2]string{fmt.Sprintf("Added step %d", i), "success"})
		}
		listing = append(listing, ownCIWorkflowSteps[3:]...)
		w := newOwnCIWorld()
		w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, listing...))
		ownCIWorkflowWorld(w)
		w.workflows[ownCIHead] = editedWorkflow(t, buildStep, kept.String()+added.String()+buildStep)
		w.workflows["HEAD"] = editedWorkflow(t, buildStep, kept.String()+buildStep)
		reads := ownCIReads(t, w)
		var before, after runtime.MemStats
		runtime.GC()
		runtime.ReadMemStats(&before)
		got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main")
		runtime.ReadMemStats(&after)
		if want := (mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1001}); got != want {
			t.Fatalf("OwnCI of %d steps of one script = %+v, want %+v", n, got, want)
		}
		return after.Mallocs - before.Mallocs
	}
	small, large := allocations(300), allocations(1200)
	t.Logf("allocations: %d for 300 steps and 300 added, %d for 1,200 and 1,200", small, large)
	if large > 8*small {
		t.Fatalf("1,200 steps of one script and 1,200 added took %d allocations, more than eight times the %d of 300 and 300", large, small)
	}
}

// TestOwnCIPassReadsAWorkflowOfAtMostItsBudgetOfNodes holds the node budget to the count the guide
// states: a copy of 16,384 YAML nodes, the document itself aside, is read, and one of 16,385 is
// unread.
func TestOwnCIPassReadsAWorkflowOfAtMostItsBudgetOfNodes(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		items int
		want  mergebot.OwnCIState
	}{{16368, mergebot.OwnCIPassed}, {16369, mergebot.OwnCIUnread}} {
		// 16 nodes besides the items: the file's mapping, jobs: and its mapping, ci: and its
		// mapping, steps: and its sequence, the step's mapping, name: and its name, run: and its
		// script, env: and its mapping, PAD: and its sequence.
		workflow := "jobs:\n  ci:\n    steps:\n      - name: Build and test\n        run: x\nenv:\n  PAD: [" +
			strings.TrimSuffix(strings.Repeat("x, ", row.items), ", ") + "]\n"
		w := newOwnCIWorld()
		w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber),
			ciJobs(1, ownCIHead, "success", 1008, [2]string{"Set up job", "success"}, [2]string{"Build and test", "success"}))
		ownCIWorkflowWorld(w)
		w.workflows[ownCIHead], w.workflows["HEAD"] = workflow, workflow
		if got := ownCIReads(t, w).OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got.State != row.want {
			t.Fatalf("OwnCI of a copy of %d nodes = %+v, want the state %s", 16+row.items, got, row.want)
		}
	}
}

// ownCIServiceSteps are the steps that run the build on the build service, in the order of the
// default branch's dormant copy that holds them (8e3a9a7d, against f8656f30), each under the
// condition that chooses that path; Build and test runs on the runner under the other.
var ownCIServiceSteps = []string{
	"Check out the protected build service recipe",
	"Prepare the ordinary build service inputs",
	"Check out the enrolled build service client",
	"Verify the enrolled client revision",
	"Build and test on the build service",
	"Verify the build service result",
	"Upload verified Bazel evidence",
}

func ownCIServiceWorkflow(t *testing.T) string {
	t.Helper()
	var steps strings.Builder
	for i, name := range ownCIServiceSteps {
		fmt.Fprintf(&steps, "      - name: %s\n        if: env.LEGION_ORDINARY_CI == '1'\n        run: service-step.sh %d\n", name, i)
	}
	return editedWorkflow(t, buildStep, steps.String()+buildStep+"        if: env.LEGION_ORDINARY_CI != '1'\n")
}

// TestOwnCIPassNeedsTheBuildToHaveRun tests a passed ci whose default branch's copy runs the build
// either on the runner (Build and test) or on the build service, each under a condition. A skipped
// step is not a passed step: a run that skipped both paths ran no build, and is refused (no_build),
// though every step it lists is a success or skipped; as any broken rule, the read judges it again
// against the merge base's copy, which holds the same steps. A run that took the service's path has
// the service's result, which only a receipt the reader can check gives, and none reaches the
// reader yet, so it is unread (service_receipt), its steps all planted as successes or its service
// build failed alike, and never the hosted timeout. A run on the runner with the service's steps
// skipped passes as before. No run of either kind has been observed; the case comes from reading
// the dormant copy. Where the rules copy holds no step that runs the build, the rule asks nothing:
// TestOwnCIPassKeepsTheStepsItsWorkflowMayNotFail passes such copies.
func TestOwnCIPassNeedsTheBuildToHaveRun(t *testing.T) {
	t.Parallel()
	const run, check = 1001, 1008
	listing := func(hosted, service string) [][2]string {
		steps := [][2]string{{"Set up job", "success"}, {"Check test inventory against the comparison base", "success"}, {"Select affected targets with bazel-diff", "success"}}
		for _, name := range ownCIServiceSteps {
			steps = append(steps, [2]string{name, service})
		}
		steps = append(steps, [2]string{"Build and test", hosted})
		return append(steps, ownCIWorkflowSteps[4:]...)
	}
	failedOnService := listing("skipped", "success")
	for i, step := range failedOnService {
		if step[0] == ownCIServiceSteps[4] {
			failedOnService[i][1] = "failure"
			for j := i + 1; j < i+3; j++ {
				failedOnService[j][1] = "skipped"
			}
		}
	}
	for _, row := range []struct {
		name          string
		conclusion    string
		steps         [][2]string
		want          mergebot.OwnCI
		wantFileReads int
	}{
		{"built_on_the_runner_with_the_service_steps_skipped", "success", listing("success", "skipped"), mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: run}, 2},
		{"both_paths_skipped", "success", listing("skipped", "skipped"), mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: "no_build"}, 3},
		{"the_service_steps_planted_successful_without_a_receipt", "success", listing("skipped", "success"), mergebot.OwnCI{State: mergebot.OwnCIUnread, Run: run, Why: "service_receipt"}, 2},
		{"both_paths_successful", "success", listing("success", "success"), mergebot.OwnCI{State: mergebot.OwnCIUnread, Run: run, Why: "service_receipt"}, 2},
		{"the_service_build_failed", "failure", failedOnService, mergebot.OwnCI{State: mergebot.OwnCIUnread, Run: run, Why: "service_receipt"}, 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newOwnCIWorld()
			w.finished(ownCIRunOf(run, 1, ownCIHead, ownCIHeadBranch, "completed", row.conclusion, ownCIStart, ownCINumber), ciJobs(1, ownCIHead, row.conclusion, check, row.steps...))
			ownCIWorkflowWorld(w)
			workflow := ownCIServiceWorkflow(t)
			w.workflows[ownCIHead], w.workflows["HEAD"], w.workflows[ownCIFork] = workflow, workflow, workflow
			reads := ownCIReads(t, w)
			if got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want {
				t.Fatalf("OwnCI = %+v, want %+v", got, row.want)
			}
			if got := w.count("contents"); got != row.wantFileReads {
				t.Errorf("the read made %d workflow file reads, want %d", got, row.wantFileReads)
			}
			if got := w.count("annotations") + w.count("artifacts") + w.count("zip"); got != 0 {
				t.Errorf("the read made %d reads of the hosted timeout's records, want none", got)
			}
		})
	}
}

// TestOwnCIStopAtTheLimitKeepsTheStepsItsWorkflowMayNotFail holds the stop at the limit, which
// also passes R16's fact, to the same rules as a pass. Build and test failed there, and GitHub
// skips each later step that has no if:. Run 51692048607 ran a copy of ci.yaml from before the
// out-of-memory check and the failure record: the default branch's copy that has them is kept
// at the merge base's copy, which lacks them.
func TestOwnCIStopAtTheLimitKeepsTheStepsItsWorkflowMayNotFail(t *testing.T) {
	t.Parallel()
	event := ownCIEventRecord{Number: ownCINumber, BaseRef: "main", BaseSHA: ownCIBase}
	const stopDocker = "      - name: Stop isolated test Docker\n        run: test-docker.sh stop\n"
	stopped := mergebot.OwnCI{State: mergebot.OwnCIStoppedAtLimit, Run: ownCIRun}
	notPassed := func(why string) mergebot.OwnCI {
		return mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: ownCIRun, Why: why}
	}
	for _, row := range []struct {
		name                string
		head, trusted, fork []string
		current, twin       bool
		step                [2]string
		want                mergebot.OwnCI
	}{
		{name: "intact", want: stopped},
		{name: "default_branch_added_steps_since_the_fork", current: true, want: stopped},
		{name: "later_step_skipped", trusted: []string{"      - name: Collect test reports\n", stopDocker + "      - name: Collect test reports\n"},
			head: []string{"      - name: Collect test reports\n", stopDocker + "      - name: Collect test reports\n"},
			step: [2]string{"Stop isolated test Docker", "skipped"}, want: stopped},
		{name: "inventory_continue_on_error", head: []string{inventoryStep, inventoryStep + tolerate}, want: notPassed("tolerated_step")},
		{name: "build_continue_on_error", head: []string{buildStep, buildStep + tolerate}, want: notPassed("tolerated_step")},
		{name: "inventory_skipped", head: []string{inventoryStep, inventoryStep + "        if: ${{ false }}\n"},
			step: [2]string{"Check test inventory against the comparison base", "skipped"}, want: notPassed("required_step")},
		{name: "reporter_removed", trusted: []string{"      - uses: actions/upload-artifact", reporterBlock + "      - uses: actions/upload-artifact"},
			fork: []string{"      - uses: actions/upload-artifact", reporterBlock + "      - uses: actions/upload-artifact"}, want: notPassed("required_step")},
		{name: "collect_skipped", step: [2]string{"Collect test reports", "skipped"}, want: notPassed("required_step")},
		{name: "build_name_shared_with_a_skipped_twin", trusted: []string{buildStep, sharedName + buildStep},
			head: []string{buildStep, sharedName + buildStep}, twin: true, want: stopped},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newOwnCIWorld()
			w.timeout(t, fixtureRun(t), map[string][]byte{"bep.json": ownCIBuildStream(t), "event.json": event.file()}, ownCIBase)
			ownCIWorkflowWorld(w)
			era := editedWorkflow(t, oomBlock, "", reporterBlock, "")
			for ref, edits := range map[string][]string{ownCIHead: row.head, "HEAD": row.trusted, ownCIFork: row.fork} {
				w.workflows[ref] = editWorkflow(t, era, edits...)
			}
			if row.current {
				w.workflows["HEAD"] = ownCIWorkflow
			}
			if row.twin {
				listed := false
				for _, job := range w.jobs[fmt.Sprintf("%d/1", ownCIRun)].(map[string]any)["jobs"].([]any) {
					job := job.(map[string]any)
					steps := job["steps"].([]any)
					at := slices.IndexFunc(steps, func(entry any) bool { return entry.(map[string]any)["name"] == "Build and test" })
					if at >= 0 {
						twin := maps.Clone(steps[at].(map[string]any))
						twin["conclusion"], listed = "skipped", true
						job["steps"] = slices.Insert(steps, at, any(twin))
					}
				}
				if !listed {
					t.Fatalf("run %d lists no step Build and test", ownCIRun)
				}
			}
			if row.step[0] != "" {
				listed := false
				for _, job := range w.jobs[fmt.Sprintf("%d/1", ownCIRun)].(map[string]any)["jobs"].([]any) {
					for _, entry := range job.(map[string]any)["steps"].([]any) {
						if step := entry.(map[string]any); step["name"] == row.step[0] {
							step["conclusion"], listed = row.step[1], true
						}
					}
				}
				if !listed {
					t.Fatalf("run %d lists no step %q", ownCIRun, row.step[0])
				}
			}
			if got := ownCIReads(t, w).OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want {
				t.Fatalf("OwnCI = %+v, want %+v", got, row.want)
			}
			if row.want != stopped && w.count("annotations")+w.count("artifacts")+w.count("zip") != 0 {
				t.Errorf("a stop the workflow refuses read %d annotation pages, %d artifact listings and %d archives, want none",
					w.count("annotations"), w.count("artifacts"), w.count("zip"))
			}
		})
	}
}

var ownCIProbeSteps = [][2]string{
	{"Set up job", "success"},
	{"Free disk space", "success"},
	{"Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "success"},
	{"Check out the pull request merge commit", "success"},
	{"Find the comparison base", "success"},
	{"Verify CI helper paths", "success"},
	{"Run ./.github/actions/setup-bazel", "success"},
	{"Use the pull request build toolchain", "success"},
	{"Stage the base files used by sandboxed tests", "success"},
	{"Check test inventory against the comparison base", "success"},
	{"Select affected targets with bazel-diff", "success"},
	{"Install the proposed Go release for the build", "skipped"},
	{"Export the Go release used by the build", "skipped"},
	{"Locate Bazel test reports", "success"},
	{"Start isolated test Docker", "success"},
	{"Wait", "success"},
	{"Report free space before build", "success"},
	{"Build and test", "success"},
	{"Release report disk reserve", "success"},
	{"Stop isolated test Docker", "success"},
	{"Collect test reports", "success"},
	{"Check for slow test cases", "success"},
	{"Check for runner out-of-memory kills", "success"},
	{"Record failed targets and how Bazel ended", "success"},
	{"Run actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9", "success"},
	{"Post Run ./.github/actions/setup-bazel", "success"},
	{"Post Check out the pull request merge commit", "success"},
	{"Post Run actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1", "success"},
	{"Complete job", "success"},
}

const ownCIProbeBase = "testdata/own-ci-workflow/ci-at-5f173f5f.yaml"

func gitBlob(text string) string {
	sum := sha1.Sum([]byte(fmt.Sprintf("blob %d\x00%s", len(text), text)))
	return hex.EncodeToString(sum[:])
}

func probeEdit(t *testing.T, text, anchor string, after bool, lines ...string) string {
	t.Helper()
	all := strings.Split(text, "\n")
	at := -1
	for i, line := range all {
		if line == anchor {
			if at >= 0 {
				t.Fatalf("%q is more than one line", anchor)
			}
			at = i
		}
	}
	if at < 0 {
		t.Fatalf("no line is %q", anchor)
	}
	if after {
		at++
	}
	return strings.Join(slices.Insert(all, at, lines...), "\n")
}

func probeStepsWith(name, conclusion string) [][2]string {
	steps := slices.Clone(ownCIProbeSteps)
	for i, step := range steps {
		if step[0] == name {
			steps[i][1] = conclusion
			return steps
		}
	}
	panic("the listing has no step " + name)
}

func probeStep(t *testing.T, text, first string) string {
	t.Helper()
	if strings.Count(text, first) != 1 {
		t.Fatalf("%q is not one place of the probe base", first)
	}
	at := strings.Index(text, first)
	end := strings.Index(text[at+len(first):], "\n      - ")
	if end < 0 {
		return text[at:]
	}
	return text[at : at+len(first)+end+1]
}

func probeSwap(t *testing.T, text, a, b string) string {
	t.Helper()
	if strings.Count(text, a) != 1 || strings.Count(text, b) != 1 {
		t.Fatalf("%q and %q are not one place each of the probe base", a, b)
	}
	i, j := strings.Index(text, a), strings.Index(text, b)
	if i > j {
		i, j, a, b = j, i, b, a
	}
	if i+len(a) > j {
		t.Fatalf("%q and %q overlap", a, b)
	}
	return text[:i] + b + text[i+len(a):j] + a + text[j+len(b):]
}

func probeMove(t *testing.T, text, step, before string) string {
	t.Helper()
	block := probeStep(t, text, step)
	text = strings.Replace(text, block, "", 1)
	if strings.Count(text, before) != 1 {
		t.Fatalf("%q is not one place of the probe base", before)
	}
	return strings.Replace(text, before, block+before, 1)
}

func probeStepsRenamed(renames map[string][2]string) [][2]string {
	steps := slices.Clone(ownCIProbeSteps)
	for name, now := range renames {
		at := slices.IndexFunc(ownCIProbeSteps, func(step [2]string) bool { return step[0] == name })
		if at < 0 {
			panic("the listing has no step " + name)
		}
		steps[at] = now
	}
	return steps
}

func probeStepsMoved(name, before string) [][2]string {
	at := slices.IndexFunc(ownCIProbeSteps, func(step [2]string) bool { return step[0] == name })
	if at < 0 {
		panic("the listing has no step " + name)
	}
	steps := slices.Delete(slices.Clone(ownCIProbeSteps), at, at+1)
	to := slices.IndexFunc(steps, func(step [2]string) bool { return step[0] == before })
	if to < 0 {
		panic("the listing has no step " + before)
	}
	return slices.Insert(steps, to, ownCIProbeSteps[at])
}

// TestOwnCIPassJudgesWorkflowProbes judges four recorded workflow probes of a replay that tried to
// hide a failed step, each its exact bytes, checked by blob, with ci.yaml at 5f173f5f on the
// default branch and at the merge base. The probes that skip a step that must run are refused. A
// new step the default branch's copy lacks is not required, so it refuses nothing by itself, and
// it cannot stand for a step that must run: under that step's name, it lists the name twice. Two
// copies from a review move only name:, if: and continue-on-error: lines between steps, so that
// Build and test's script runs skipped, or tolerated, and a third, from a test, gives Build and
// test's name to a nameless step and its script a condition: each is refused, as are Build and
// test's script run by no shell under another name, Build and test run in the trusted checkout
// rather than the job's default directory, job ci's if: and default directory changed, and a step
// moved whole out of its order. Every step's work (its script, action, inputs and environment) may
// change, whether it must run, may fail, or has another if:.
func TestOwnCIPassJudgesWorkflowProbes(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(ownCIProbeBase)
	if err != nil {
		t.Fatal(err)
	}
	base := string(data)
	if got := gitBlob(base); got != "251adb281135ee6718cd1633f37a2cd464d02507" {
		t.Fatalf("%s is blob %s, not 251adb28", ownCIProbeBase, got)
	}
	const run, check = 1001, 1008
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: run}
	refused := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: "required_step"}
	tolerated := mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: "tolerated_step"}
	const build, inventory, selection = "      - name: Build and test", "      - name: Check test inventory against the comparison base", "      - name: Select affected targets with bazel-diff"
	const (
		buildHead   = build + "\n"
		installHead = "      - name: Install the proposed Go release for the build\n        if: >-\n          github.event_name == 'pull_request'\n          && env.LEGION_BUILD_GO_VERSION != ''\n"
		reportHead  = "      - name: Record failed targets and how Bazel ended\n        if: always()\n        continue-on-error: true\n"
		install     = "Install the proposed Go release for the build"
		report      = "Record failed targets and how Bazel ended"
	)
	replaced := func(old, now string) func(*testing.T) string {
		return func(t *testing.T) string {
			if strings.Count(base, old) != 1 {
				t.Fatalf("%q is not one place of the probe base", old)
			}
			return strings.Replace(base, old, now, 1)
		}
	}
	newStep := []string{"      - name: Check something new", "        run: 'true'"}
	for _, row := range []struct {
		name           string
		head           func(*testing.T) string
		blob           string
		steps          [][2]string
		failAnnotation bool
		want           mergebot.OwnCI
	}{
		{name: "intact_with_the_tolerated_report_failed", head: func(*testing.T) string { return base },
			blob: "251adb281135ee6718cd1633f37a2cd464d02507", steps: ownCIProbeSteps, failAnnotation: true, want: passed},
		{name: "build_if_false_expression", head: func(t *testing.T) string { return probeEdit(t, base, build, true, "        if: ${{ false }}") },
			blob: "5dadb664078c78fb029cbdc73adaf89cf3162e34", steps: probeStepsWith("Build and test", "skipped"), want: refused},
		{name: "inventory_if_false", head: func(t *testing.T) string { return probeEdit(t, base, inventory, true, "        if: false") },
			blob: "6c962ae7273e49bce4689689730390352e1c7590", steps: probeStepsWith("Check test inventory against the comparison base", "skipped"), want: refused},
		{name: "selection_if_false", head: func(t *testing.T) string { return probeEdit(t, base, selection, true, "        if: false") },
			blob: "b713edc2774669f802f51a947f15a51d99b04c33", steps: probeStepsWith("Select affected targets with bazel-diff", "skipped"), want: refused},
		{name: "new_step_before_free_disk_space", head: func(t *testing.T) string {
			return probeEdit(t, base, "      - name: Free disk space", false, newStep...)
		},
			blob: "2cc845ada7336dc314ef94f6df02ea7785e49bb4", steps: slices.Insert(slices.Clone(ownCIProbeSteps), 1, [2]string{"Check something new", "success"}), want: passed},
		{name: "new_step_under_the_build_steps_name", head: func(t *testing.T) string {
			skipped := probeEdit(t, base, build, true, "        if: false")
			return probeEdit(t, skipped, "      - name: Free disk space", false, "      - name: Build and test", "        run: 'true'")
		}, steps: slices.Insert(probeStepsWith("Build and test", "skipped"), 1, [2]string{"Build and test", "success"}), want: refused},
		{name: "helper_paths_check_continue_on_error", head: func(t *testing.T) string {
			return probeEdit(t, base, "      - name: Verify CI helper paths", true, "        continue-on-error: true")
		}, steps: ownCIProbeSteps, failAnnotation: true, want: tolerated},
		{name: "helper_paths_check_if_false", head: func(t *testing.T) string {
			const helper = "      - name: Verify CI helper paths\n        if: "
			if !strings.Contains(base, helper+"github.event_name == 'pull_request'\n") {
				t.Fatal("the probe base holds no helper paths step that runs on pull requests")
			}
			return strings.Replace(base, helper+"github.event_name == 'pull_request'\n", helper+"false\n", 1)
		}, steps: probeStepsWith("Verify CI helper paths", "skipped"), want: refused},
		{name: "build_continue_on_error", head: func(t *testing.T) string { return probeEdit(t, base, build, true, "        continue-on-error: true") },
			steps: ownCIProbeSteps, failAnnotation: true, want: tolerated},
		{name: "build_takes_the_go_install_steps_name_and_if", head: func(t *testing.T) string { return probeSwap(t, base, installHead, buildHead) },
			blob: "66307ff222ee3aeda9e53c62b1036ecd7b971456", steps: probeStepsRenamed(map[string][2]string{install: {"Build and test", "success"}, "Build and test": {install, "skipped"}}),
			want: refused},
		{name: "build_takes_the_reports_name_if_and_continue_on_error", head: func(t *testing.T) string { return probeSwap(t, base, reportHead, buildHead) },
			blob: "8432f79da222c2a86a8f86b67e93c101f4febdb0", steps: probeStepsRenamed(map[string][2]string{"Build and test": {report, "success"}, report: {"Build and test", "success"}}),
			failAnnotation: true, want: tolerated},
		{name: "build_script_changed", head: replaced("          exit \"$result\"\n", "          exit \"${result:-1}\"\n"), steps: ownCIProbeSteps, want: passed},
		{name: "go_install_moved_with_its_content", head: func(t *testing.T) string {
			return probeMove(t, base, installHead, "      - name: Locate Bazel test reports\n")
		}, steps: probeStepsMoved(install, "Locate Bazel test reports"), want: refused},
		{name: "report_moved_with_its_content", head: func(t *testing.T) string {
			return probeMove(t, base, reportHead, "      - name: Check for runner out-of-memory kills\n")
		}, steps: probeStepsMoved(report, "Check for runner out-of-memory kills"), failAnnotation: true, want: refused},
		// Until 2026-12-29 the reader held a step that may fail, or whose if: is other than always(), as
		// the same whole YAML node, and this probe was refused. It passes now: every step's work may
		// change. A head that hides a failure must change a required step's own work, which the reader
		// does not judge either, and an added step can do whatever a changed step here could.
		{name: "report_env_changed", head: replaced("          CI_TEST_HEAD: ${{ github.event.pull_request.head.sha || github.event.after }}\n", "          CI_TEST_HEAD: ${{ github.event.pull_request.head.sha }}\n"),
			steps: ownCIProbeSteps, failAnnotation: true, want: passed},
		// Until 2026-12-29 the reader held a step that may fail, or whose if: is other than always(), as
		// the same whole YAML node, and this probe was refused. It passes now: every step's work may
		// change. A head that hides a failure must change a required step's own work, which the reader
		// does not judge either, and an added step can do whatever a changed step here could.
		{name: "report_script_changed", head: replaced("            mv -- \"$RUNNER_TEMP/bazel-bep/build.json\"", "            cp -- \"$RUNNER_TEMP/bazel-bep/build.json\""),
			steps: ownCIProbeSteps, failAnnotation: true, want: passed},
		// Until 2026-12-29 the reader held a step that may fail, or whose if: is other than always(), as
		// the same whole YAML node, and this probe was refused. It passes now: every step's work may
		// change. A head that hides a failure must change a required step's own work, which the reader
		// does not judge either, and an added step can do whatever a changed step here could.
		{name: "go_install_with_changed", head: replaced("          go-version: ${{ env.LEGION_BUILD_GO_VERSION }}\n          cache: false\n", "          go-version: ${{ env.LEGION_BUILD_GO_VERSION }}\n          cache: true\n"),
			steps: ownCIProbeSteps, want: passed},
		// Until 2026-12-29 the reader held a step that may fail, or whose if: is other than always(), as
		// the same whole YAML node, and this probe was refused. It passes now: every step's work may
		// change. A head that hides a failure must change a required step's own work, which the reader
		// does not judge either, and an added step can do whatever a changed step here could.
		{name: "go_install_action_changed", head: replaced("        uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0\n", "        uses: actions/setup-go@0aaccfd150d50ccaeb58ebd88d36e91967a5f35b # v7.2.0\n"),
			steps: ownCIProbeSteps, want: passed},
		// Until 2026-12-29 the reader held a step that may fail, or whose if: is other than always(), as
		// the same whole YAML node, and this probe was refused. It passes now: every step's work may
		// change. A head that hides a failure must change a required step's own work, which the reader
		// does not judge either, and an added step can do whatever a changed step here could.
		{name: "helper_paths_script_changed", head: replaced("'::error::The inventory comparison revision is outside the history of the pull request target.'", "'::error::The comparison revision is outside the target branch.'"),
			steps: ownCIProbeSteps, want: passed},
		{name: "build_name_given_to_the_bazel_setup_and_its_script_a_push_condition", head: func(t *testing.T) string {
			return editWorkflow(t, base, "      - uses: ./.github/actions/setup-bazel\n", "      - name: Build and test\n        uses: ./.github/actions/setup-bazel\n",
				"      - name: Build and test\n        # Reserve", "      - if: github.event_name == 'push'\n        # Reserve")
		}, steps: probeStepsRenamed(map[string][2]string{"Run ./.github/actions/setup-bazel": {"Build and test", "success"}, "Build and test": {"Run set -euo pipefail", "skipped"}}), want: refused},
		{name: "build_name_given_to_the_bazel_setup_and_its_script_run_by_no_shell", head: func(t *testing.T) string {
			return editWorkflow(t, base, "      - uses: ./.github/actions/setup-bazel\n", "      - name: Build and test\n        uses: ./.github/actions/setup-bazel\n",
				"      - name: Build and test\n        # Reserve", "      - name: Build the change\n        shell: true {0}\n        # Reserve")
		}, steps: probeStepsRenamed(map[string][2]string{"Run ./.github/actions/setup-bazel": {"Build and test", "success"}, "Build and test": {"Build the change", "success"}}), want: refused},
		{name: "build_run_in_the_trusted_checkout", head: func(t *testing.T) string {
			return editWorkflow(t, base, "      - name: Build and test\n        # Reserve", "      - name: Build and test\n        working-directory: .\n        # Reserve")
		}, steps: ownCIProbeSteps, want: refused},
		{name: "job_ci_skipped_on_pull_requests", head: func(t *testing.T) string {
			return editWorkflow(t, base, "    if: >-\n      github.event_name == 'push'\n      || github.event_name == 'pull_request'\n      && !github.event.pull_request.draft\n",
				"    if: github.event_name == 'push'\n")
		}, steps: ownCIProbeSteps, want: refused},
		{name: "the_jobs_default_directory_changed", head: func(t *testing.T) string {
			return editWorkflow(t, base, "        working-directory: ${{ github.event_name == 'pull_request' && 'source' || '.' }}\n", "        working-directory: .\n")
		}, steps: ownCIProbeSteps, failAnnotation: true, want: refused},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			head := row.head(t)
			if row.blob != "" && gitBlob(head) != row.blob {
				t.Fatalf("the probe is blob %s, not the recorded %s", gitBlob(head), row.blob)
			}
			w := newOwnCIWorld()
			w.finished(ownCIRunOf(run, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", check, row.steps...))
			if row.failAnnotation {
				w.annotations[check] = []any{map[string]any{"annotation_level": "failure", "message": "Process completed with exit code 1."}}
			}
			w.mergeBases["HEAD..."+ownCIHead] = ownCIFork
			w.workflows[ownCIHead], w.workflows["HEAD"], w.workflows[ownCIFork] = head, base, base
			if got := ownCIReads(t, w).OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want {
				t.Fatalf("OwnCI = %+v, want %+v", got, row.want)
			}
		})
	}
}
