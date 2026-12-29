package mergebot_test

import (
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const (
	// lintStep is a step with neither name nor id, under a condition and a shell of its own.
	lintStep = "      - if: github.event_name == 'pull_request'\n        shell: bash\n        run: echo lint\n"
	// optionalReport is a tolerated step named by an expression.
	optionalReport = "      - name: ${{ 'Optional report' }}\n" + tolerate + "        run: report.sh\n"
	// localCheckStep is an action step without inputs.
	localCheckStep = "      - name: Run the local check\n        uses: ./.github/actions/check\n"
	// titleCondition is a condition whose string literal holds }}.
	titleCondition = "contains(github.event.pull_request.title, '}}')"
	// optionalUploads is a named parallel: group that may fail, holding one step.
	optionalUploads = "      - name: Optional uploads\n" + tolerate + "        parallel:\n          - name: Upload extra logs\n            run: upload-logs.sh\n"
	// namelessUploads is optionalUploads without its name.
	namelessUploads = "      - continue-on-error: true\n        parallel:\n          - name: Upload extra logs\n            run: upload-logs.sh\n"
	// slowTestsMember is a step of a parallel: group, beside Upload extra logs.
	slowTestsMember = "          - name: Run the slow tests\n            run: bazel test //slow/...\n"
)

// collectUnder is the test reports step under the condition given.
func collectUnder(condition string) string {
	return "      - name: Collect test reports\n        if: " + condition + "\n"
}

// TestOwnCIPassComparesEachStepAsTheRulesSay tests the workflow comparator against the rules the
// guide states, through Reads.OwnCI. A step with neither name nor id is matched, in order, with the
// head's next step that has neither, and every key of it but its work must stay. A step that may
// fail in the head must be the same step, at the same place among the steps of its key, as one
// the default branch's copy tolerates: a step with neither name nor id among the steps with
// neither, a step named by an expression among the same YAML nodes, so that one tolerated step
// tolerates one occurrence. A step of a parallel: group that may fail may fail too, so it is
// judged as a tolerated step. An action's inputs and a step's env are its work, which may change,
// and an input or a variable named continue-on-error is not a tolerance: GitHub fails the step
// when its action or script fails, whatever its inputs and environment say. An if: compares as
// the expression it holds where the text is one expression, which ends at the first }} outside a
// quoted string, as GitHub reads it. The merge base's copy is the default branch's unless a row
// gives another, so a refused row stays refused when judged again.
func TestOwnCIPassComparesEachStepAsTheRulesSay(t *testing.T) {
	t.Parallel()
	const run, check = 1001, 1008
	passed := mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: run}
	refused := func(why string) mergebot.OwnCI {
		return mergebot.OwnCI{State: mergebot.OwnCINotPassed, Run: run, Why: why}
	}
	edit := func(edits ...string) func(*testing.T) string {
		return func(t *testing.T) string { return editedWorkflow(t, edits...) }
	}
	before := func(at int, steps ...[2]string) [][2]string {
		return slices.Insert(slices.Clone(ownCIWorkflowSteps), at, steps...)
	}
	for _, row := range []struct {
		name                string
		head, trusted, fork func(*testing.T) string
		steps               [][2]string
		want                mergebot.OwnCI
		wantFileReads       int
	}{
		// Finding 6: the head's next step with neither name nor id is the rules step's, so its
		// shell change is refused even where a later such step holds the rules step's keys.
		{name: "a_nameless_steps_shell_changed_before_a_copy_of_its_keys", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, strings.Replace(lintStep, "shell: bash", "shell: sh", 1)+strings.Replace(lintStep, "echo lint", "echo placeholder", 1)+buildStep),
			trusted: edit(buildStep, lintStep+buildStep),
			steps:   before(3, [2]string{"Run echo lint", "success"}, [2]string{"Run echo placeholder", "success"})},
		{name: "a_nameless_steps_shell_changed", want: refused("required_step"), wantFileReads: 3,
			head:    edit(buildStep, strings.Replace(lintStep, "shell: bash", "shell: sh", 1)+buildStep),
			trusted: edit(buildStep, lintStep+buildStep),
			steps:   before(3, [2]string{"Run echo lint", "success"})},
		{name: "a_nameless_steps_script_changed_before_an_added_nameless_step", want: passed, wantFileReads: 2,
			head:    edit(buildStep, strings.Replace(lintStep, "echo lint", "echo lint --all", 1)+strings.Replace(lintStep, "echo lint", "echo placeholder", 1)+buildStep),
			trusted: edit(buildStep, lintStep+buildStep),
			steps:   before(3, [2]string{"Run echo lint --all", "success"}, [2]string{"Run echo placeholder", "success"})},

		// Finding 7: a tolerated step named by an expression tolerates one occurrence of it.
		{name: "a_tolerated_step_named_by_an_expression_twice", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, optionalReport+optionalReport+buildStep),
			trusted: edit(buildStep, optionalReport+buildStep),
			steps:   before(3, [2]string{"Optional report", "success"}, [2]string{"Optional report", "success"})},
		{name: "a_tolerated_step_named_by_an_expression_twice_by_an_alias", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, strings.Replace(optionalReport, "      - name:", "      - &report\n        name:", 1)+"      - *report\n"+buildStep),
			trusted: edit(buildStep, optionalReport+buildStep),
			steps:   before(3, [2]string{"Optional report", "success"}, [2]string{"Optional report", "success"})},
		{name: "a_tolerated_step_named_by_an_expression_once", want: passed, wantFileReads: 2,
			head:    edit(buildStep, "      # The report may fail.\n"+optionalReport+buildStep),
			trusted: edit(buildStep, optionalReport+buildStep),
			steps:   before(3, [2]string{"Optional report", "success"})},
		{name: "a_tolerated_step_named_by_an_expression_under_another_shell", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, optionalReport+"        shell: sh\n"+buildStep),
			trusted: edit(buildStep, optionalReport+buildStep),
			steps:   before(3, [2]string{"Optional report", "success"})},

		// Finding 8 (its row a_nameless_tolerated_steps_script_changed is in
		// TestOwnCIPassKeepsTheStepsItsWorkflowMayNotFail): a nameless tolerated step is told
		// apart by its place among the steps with neither name nor id, not by its script.
		{name: "a_nameless_tolerated_step_given_a_shell", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, "      - continue-on-error: true\n        shell: sh\n        run: upload-logs.sh --all\n"+buildStep),
			trusted: edit(buildStep, namelessTolerated+buildStep)},
		{name: "a_nameless_tolerated_step_copied", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, namelessTolerated+namelessTolerated+buildStep),
			trusted: edit(buildStep, namelessTolerated+buildStep)},
		{name: "a_nameless_tolerated_step_moved_past_another_nameless_step", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(bepUpload, bepUpload+namelessTolerated),
			trusted: edit(buildStep, namelessTolerated+buildStep)},

		// Finding 9: an action's inputs and a step's env are its work.
		{name: "an_action_given_an_input_named_continue_on_error", want: passed, wantFileReads: 2,
			head:    edit(buildStep, localCheckStep+"        with:\n          continue-on-error: true\n"+buildStep),
			trusted: edit(buildStep, localCheckStep+buildStep),
			steps:   before(3, [2]string{"Run the local check", "success"})},
		{name: "a_step_given_a_variable_named_continue_on_error", want: passed, wantFileReads: 2,
			head:    edit(buildStep, localCheckStep+"        env:\n          continue-on-error: true\n"+buildStep),
			trusted: edit(buildStep, localCheckStep+buildStep),
			steps:   before(3, [2]string{"Run the local check", "success"})},
		{name: "an_action_given_continue_on_error", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, localCheckStep+tolerate+buildStep),
			trusted: edit(buildStep, localCheckStep+buildStep),
			steps:   before(3, [2]string{"Run the local check", "success"})},

		// Finding 10: an expression ends at the first }} outside a quoted string.
		{name: "a_condition_whose_string_holds_closing_braces_written_another_way", want: passed, wantFileReads: 2,
			head:    edit(collectBlock, collectUnder("${{ "+titleCondition+" }}")),
			trusted: edit(collectBlock, collectUnder(titleCondition)),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "a_condition_whose_string_holds_an_escaped_quote_written_another_way", want: passed, wantFileReads: 2,
			head:    edit(collectBlock, collectUnder("${{ contains(github.event.pull_request.title, 'it''s }}') }}")),
			trusted: edit(collectBlock, collectUnder("contains(github.event.pull_request.title, 'it''s }}')")),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "a_condition_whose_string_holds_closing_braces_turned_off", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, collectUnder("${{ false }}")),
			trusted: edit(collectBlock, collectUnder(titleCondition)),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},
		{name: "a_condition_whose_string_holds_closing_braces_joined_to_another_expression", want: refused("required_step"), wantFileReads: 3,
			head:    edit(collectBlock, collectUnder("${{ "+titleCondition+" }} == ${{ true }}")),
			trusted: edit(collectBlock, collectUnder(titleCondition+" == true")),
			steps:   stepsWith("Collect test reports", "Collect test reports", "skipped")},

		// A step of a parallel: group that may fail may fail too: a step added to such a group
		// is an added step that lets a failure pass, named or not, and the build's work run
		// there runs under a tolerance while the build's name runs other work.
		{name: "a_step_added_to_a_named_group_that_may_fail", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, optionalUploads+slowTestsMember+buildStep),
			trusted: edit(buildStep, optionalUploads+buildStep),
			steps:   before(3, [2]string{"Optional uploads", "success"}, [2]string{"Upload extra logs", "success"}, [2]string{"Run the slow tests", "success"})},
		{name: "the_builds_work_moved_into_a_group_that_may_fail", want: refused("tolerated_step"), wantFileReads: 3,
			head: edit(selectionBlock+buildBlock, strings.Replace(selectionAndBuildBeside, "            run: bazel test --config=ci //...\n", "            run: 'true'\n", 1)+
				optionalUploads+"          - name: Build it\n            timeout-minutes: 60\n            run: bazel test --config=ci //...\n"),
			trusted: edit(selectionBlock+buildBlock, selectionAndBuildBeside+optionalUploads),
			steps:   before(4, [2]string{"Optional uploads", "success"}, [2]string{"Upload extra logs", "success"}, [2]string{"Build it", "success"})},
		{name: "a_step_added_to_a_nameless_group_that_may_fail", want: refused("tolerated_step"), wantFileReads: 3,
			head:    edit(buildStep, namelessUploads+slowTestsMember+buildStep),
			trusted: edit(buildStep, namelessUploads+buildStep),
			steps:   before(3, [2]string{"Upload extra logs", "success"}, [2]string{"Run the slow tests", "success"})},
		{name: "a_script_changed_in_a_group_that_may_fail", want: passed, wantFileReads: 2,
			head:    edit(buildStep, strings.Replace(namelessUploads, "upload-logs.sh", "upload-logs.sh --all", 1)+buildStep),
			trusted: edit(buildStep, namelessUploads+buildStep),
			steps:   before(3, [2]string{"Upload extra logs", "success"})},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newOwnCIWorld()
			steps := row.steps
			if steps == nil {
				steps = ownCIWorkflowSteps
			}
			w.finished(ownCIRunOf(run, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", check, steps...))
			ownCIWorkflowWorld(w)
			fork := row.fork
			if fork == nil {
				fork = row.trusted
			}
			for ref, text := range map[string]func(*testing.T) string{ownCIHead: row.head, "HEAD": row.trusted, ownCIFork: fork} {
				if text != nil {
					w.workflows[ref] = text(t)
				}
			}
			reads := ownCIReads(t, w)
			if got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want {
				t.Fatalf("OwnCI = %+v, want %+v", got, row.want)
			}
			if got := w.count("contents"); got != row.wantFileReads {
				t.Errorf("the read made %d workflow file reads, want %d", got, row.wantFileReads)
			}
			reads0 := w.count("contents") + w.count("jobs") + w.count("compare")
			if got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main"); got != row.want || w.count("contents")+w.count("jobs")+w.count("compare") != reads0 {
				t.Fatalf("a second read answered %+v after %d more reads; want the kept %+v", got, w.count("contents")+w.count("jobs")+w.count("compare")-reads0, row.want)
			}
		})
	}
}

// TestOwnCIPassReadsNestedToleratedMappingsInLinearCost holds the reader's cost to a linear growth
// in mappings that may fail nested in each other: parallel: groups with neither name nor id, the
// same groups named by an expression, and mappings under a key GitHub may add later. Each shape
// stands in both copies, which pass. Four times the levels may take at most eight times the bytes
// allocated. A reader that wrote out each such mapping whole, everything under it included, to
// look it up takes about fourteen times.
func TestOwnCIPassReadsNestedToleratedMappingsInLinearCost(t *testing.T) {
	for _, shape := range []struct {
		name string
		step func(levels int) string
	}{
		{"nameless groups", func(levels int) string {
			step := "{run: leaf.sh}"
			for range levels {
				step = "{continue-on-error: true, parallel: [" + step + "]}"
			}
			return "      - " + step + "\n"
		}},
		{"groups named by an expression", func(levels int) string {
			step := "{run: leaf.sh}"
			for range levels {
				step = "{name: \"${{ 'Group' }}\", continue-on-error: true, parallel: [" + step + "]}"
			}
			return "      - " + step + "\n"
		}},
		{"mappings under a key GitHub may add later", func(levels int) string {
			mapping := "{continue-on-error: true}"
			for range levels {
				mapping = "{continue-on-error: true, inner: " + mapping + "}"
			}
			return "      - {run: leaf.sh, x-later: " + mapping + "}\n"
		}},
	} {
		allocated := func(levels int) uint64 {
			text := editedWorkflow(t, buildStep, shape.step(levels)+buildStep)
			w := newOwnCIWorld()
			w.finished(ownCIRunOf(1001, 1, ownCIHead, ownCIHeadBranch, "completed", "success", ownCIStart, ownCINumber), ciJobs(1, ownCIHead, "success", 1008, ownCIWorkflowSteps...))
			ownCIWorkflowWorld(w)
			w.workflows[ownCIHead], w.workflows["HEAD"] = text, text
			reads := ownCIReads(t, w)
			var before, after runtime.MemStats
			runtime.GC()
			runtime.ReadMemStats(&before)
			got := reads.OwnCI(t.Context(), ownCIRepo, ownCINumber, ownCIHead, "main")
			runtime.ReadMemStats(&after)
			if want := (mergebot.OwnCI{State: mergebot.OwnCIPassed, Run: 1001}); got != want {
				t.Fatalf("OwnCI of %d levels of %s = %+v, want %+v", levels, shape.name, got, want)
			}
			return after.TotalAlloc - before.TotalAlloc
		}
		small, large := allocated(64), allocated(256)
		t.Logf("%s: %d bytes allocated for 64 levels, %d for 256 (%.2f times)", shape.name, small, large, float64(large)/float64(small))
		if large > 8*small {
			t.Errorf("256 levels of %s took %d bytes of allocation, more than eight times the %d of 64", shape.name, large, small)
		}
	}
}
