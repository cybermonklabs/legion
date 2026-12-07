# Committed patches, drop texts and replacement texts

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`, `unpatch`, `drop`, `replace`;
see `scored-runs-contracts.ts`, `parseManifest`).
This file names the commits each committed patch and each drop text was read from.
A path in a manifest is relative to the label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

## Forward control labels

Only `ctl-thread` reverts commits.
`scored-job.sh` finds its named subject in the last 400 commits of the label checkout's first-parent history.
It requires exactly one match for the named subject and also selects every exact `fixup! <subject>` match.
It writes the selected commits newest first as `revert <commit>` lines.
`rig.sh label-tree` applies them with `git revert --no-commit` in a fresh worktree.
The tree keeps all other changes.

| Label | Text commits to revert |
| --- | --- |
| `ctl-thread` | Retro thread handling |

`ctl-main-texts`, `ctl-forward-only`, `ctl-owner`, `ctl-stacked` and `ctl-word-tests` apply committed `unpatch` manifests instead (below), built at the merge of `main` `60db419008bc` into #6110's head `10f9503c12e4`: there the reverts of their commits conflict with the merge's resolution of the same texts.
`ctl-lane` applies a committed manifest of `drop` lines (below): `main` wrote the implementer's lane text in its own words, so no commit of #6110 holds it alone, and the manifest drops each such sentence whoever wrote it.
Each patch is the diff from the label's control tree to the merge, so its `unpatch` gives the merged files with the label's text set back to `main`'s lines, and keeps every other line.
`ctl-main-texts` takes out the texts of `ctl-forward-only`, `ctl-thread` and `ctl-stacked` together, as its reverts did; its tree keeps the architect's text changes.

The label directory records the manifest, its checksum, the label commit and `diff.numstat`.
If a named subject is missing or duplicated, or a revert or another manifest line fails, the job prints `UNKNOWN` and exits 3 before starting a run.

### Forward control manifests

The drop and unpatch manifests use text from the merge of `main` `60db419008bc` into #6110's head `10f9503c12e4`, except the owner acceptance and merger return reason manifests, which use the text in this checkout.
The forward merge of `4803fa09` keeps the parallel-retro lifecycle in each label.
Its adapted hunks restore the selected finding route in the shared task builders, not the old lifecycle.
The hunk numbers below describe the original selection.
The skill hunks follow the merged sections, and the owner and take-back controls use the merged sentences.
In `forward-forward-only.patch` and `forward-main-texts.patch`, the added side of the README proof hunk follows the corrected text in `scripts/e2e/README.md`.
Each removed side still restores `main`'s control wording.
The forward merge of `c8826048` moves the rule of `ctl-word-tests` out of `docs/testing.md` into `docs/testing/no-test-reads-the-words-of-a-prompt-a-skill-or-an-agent-definition.md`, and `docs/testing.md` keeps the rule's heading with a link to that file.
`forward-word-tests.patch` therefore adds that file and that index entry in place of its original `docs/testing.md` hunk, so its `unpatch` deletes both and gives `main`'s index.
The forward merge of `760ef63c` regenerates `forward-forward-only.patch`, `forward-main-texts.patch` and `forward-owner.patch` against the merged text, with the same control text taken out.
The merge procedure updates the parent-integration drops to require a base carrying every needed child's merge, not the latest base.
The role and tool drops follow that same condition.
The merger context of `forward-forward-only.patch` and `forward-main-texts.patch` follows the merge procedure through a three-way merge.
Those hunks still remove only the same conflict-return sentence.
The acceptance-return control also removes the merge procedure's replacement actual-fault return sentence and red-required-check return clause.
The latter drop keeps the mergeability read and leaves the sentence "A conflict waits for the merger."
The case-2 drop keeps the wording-only no-restart exception and the retro's defect-reporting route.
The merger's defect-reporting patch hunks follow that paragraph's wording-only finding rule.
The merger's steps 3 and 4 stand as context in those two patches' merger hunks, and they follow the merger's current text.
The start task's merged-head sentence of `workflow/effects.go` stands as the last context line of the `startReport` hunk in `forward-forward-only.patch`, `forward-main-texts.patch` and `forward-merged-task.patch`, and it follows the current sentence.
Neither context change alters what a patch takes out.
Each `drop` takes out bytes from `controls/drops/` that occur once in the named file.
Inline drops include the adjacent space; line drops include the newline.
Drops from code also take out string concatenation or format arguments where the deleted text used them.

| Manifest in `controls/` | File changed in the label tree | Drop file in `controls/drops/` or patch in `controls/patches/` | Change |
| --- | --- | --- | --- |
| `forward-accept-return.txt` (`ctl-accept-return`) | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-owner-rule.txt` | Read the head against the goal and spec, then sign off or return it. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-fault-return.txt` | Only case 2's actual-fault return sentence, which repeats `forward-accept-owner-rule.txt`; keep the wording-only no-restart exception and retro reporting route. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-old-base.txt` | A parent's pass naming no base commit, or one without a needed child's merge, returns it to testing or implementing. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-news-prompt.txt` | What to put in the reason when returning work after design news. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-red-head.txt` | Send back a head whose code you read red at acceptance. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-retarget-red.txt` | Only the red-required-check return clause after the retarget comparison; keep the read, merge evidence and conflict wait. |
| | `packages/daemon/internal/prompts/roles/architect-root.md` and `packages/daemon/internal/prompts/roles/architect.md` | `forward-accept-role-root.txt` | The shared merge procedure pointer and the rules that an unrelated later base and a merge alone start no new round. |
| | `packages/daemon/internal/prompts/roles/architect.md` | `forward-accept-role-child-news.txt` | What to put in the reason when returning a child after design news. |
| | `packages/daemon/internal/workflow/catch_up.go` | `forward-accept-catch-up-notice.txt` | The `catch-up` reason's instruction to read the evidence and either sign off or move back. |
| | `packages/daemon/internal/workflow/design_news.go` | `forward-accept-news-task.txt` | The accepting architect's closing instruction in the design news task. |
| | `packages/daemon/internal/workflow/design_news.go` | `forward-accept-news-summary.txt`, `forward-accept-news-summary-arg.txt` | The sentence telling the root architect how to answer a member's news in acceptance, and its format argument. |
| | `packages/daemon/internal/workflow/wake.go` | `forward-accept-settlement-task.txt` | The instruction to read the evidence and either sign off or move back in a CI settlement wake task. |
| | `packages/pi-legion/src/tools.ts` | `forward-accept-tool-signoff.txt` | The sign-off description's refusal and child-wait conditions, parent-integration return where no earlier run proves needed child work, carried-record exception, and exception for unrelated later base commits. |
| | `packages/pi-shared/src/legion-phase-ops.ts` | `forward-accept-tool-move.txt` | The `request_backward_move` description's sentences on an architect's move from acceptance and its review count. |
| | `skills/legion-architect/references/acceptance.md` | `forward-accept-last-round.txt` | Return a parent only when its needed child integration is not proven; keep unaffected-pass recording. |
| `forward-return-names.txt` (`ctl-return-names`) | `packages/daemon/internal/prompts/roles/merger.md` | `forward-return-names.txt` | Remove only the sentence requiring the return reason to name the cause and every other defect the merger saw. |
| `forward-retro-closed.txt` | `packages/daemon/internal/prompts/go/implementer.md` | `forward-retro-closed-start.txt` | Remove only the introduction's after-close clause, keeping its parallel and legacy retro ordering. |
| | `packages/daemon/internal/prompts/go/implementer.md` and `packages/daemon/internal/prompts/roles/implementer.md` | `forward-retro-closed-work.txt` | The retro is the exception to the implementer's work ending at close. |
| | `packages/daemon/internal/prompts/go/worker-common.md` | `forward-retro-closed-worker-session.txt` | The session can last past workflow exit for the retro. |
| | `packages/daemon/internal/prompts/go/worker-common.md` | `forward-retro-closed-stop.txt` | Only an operator can stop the role during the retro after close. |
| | `packages/daemon/internal/prompts/roles/mechanics/headless.md` | `forward-retro-closed-headless-session.txt` | The session is kept past close for the retro. |
| | `skills/legion-retro/SKILL.md` | `forward-retro-closed-skill.txt` | Send defects to the tree's root architect after close, and treat `DEFECT_ISSUE_CLOSED` as no failed step. |
| `forward-merged-task.txt` | `packages/daemon/internal/workflow/effects.go` | `forward-merged-task.patch` | Revert the change of `task` that sends unmet requirements in an open issue's already-merged retro to `report_defect` instead of to the tree's root architect. |
| | `packages/daemon/internal/workflow/retro.go` | `forward-merged-task.patch` | Restore the root-architect route for an open issue's already-merged parallel retro, without changing its lifecycle or the closed-issue task. |
| | `skills/legion-retro/SKILL.md` | `forward-merged-task-unmet.txt` | The sentence that sends an unmet requirement to `report_defect`. |
| `forward-take-back.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-take-back-release.txt` | The child-release instruction to ask the merger to take the accepted ancestor back. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-take-back-notice.txt` | The `child-status` notice instructions that tell the architect to ask the merger to take the accepted ancestor back. |
| `forward-main-texts.txt` (`ctl-main-texts`) | `docs/site/src/content/docs/legion/concepts.md` (1, 3, 6), `docs/site/src/content/docs/legion/troubleshooting.md` (1), `packages/daemon/internal/daemon/retro_after_close_live_test.go` (1-5), `packages/daemon/internal/prompts/go/architect-common.md` (4), `packages/daemon/internal/prompts/go/worker-common.md` (1, 2), `packages/daemon/internal/prompts/roles/architect.md` (1), `packages/daemon/internal/prompts/roles/core/common.md` (1), `packages/daemon/internal/prompts/roles/core/implementer.md` (2), `packages/daemon/internal/prompts/roles/implementer.md` (1), `packages/daemon/internal/prompts/roles/merger.md` (1-6), `packages/daemon/internal/workflow/effects.go` (1, 2), `packages/daemon/internal/workflow/retro.go` (1-4), `packages/daemon/internal/workflow/retro_task_test.go` (1-6), `scripts/e2e/README.md` (2, 3), `scripts/e2e/retro-after-close.sh` (1, 2), `skills/legion-architect/references/acceptance.md` (3), `skills/legion-architect/references/plan.md` (1, 2), `skills/legion-retro/SKILL.md` (1-6), `skills/legion-worker/SKILL.md` (1, 2), `skills/legion-worker/references/ci-checks.md` (1), `skills/legion-worker/references/findings.md` (1), `skills/legion-worker/references/review-threads.md` (1, 2) | `forward-main-texts.patch` | The texts of `ctl-forward-only`, `ctl-thread` and `ctl-stacked` together. |
| `forward-forward-only.txt` (`ctl-forward-only`) | `docs/site/src/content/docs/legion/concepts.md` (1, 3, 6), `docs/site/src/content/docs/legion/troubleshooting.md` (1), `packages/daemon/internal/daemon/retro_after_close_live_test.go` (1-5), `packages/daemon/internal/prompts/go/architect-common.md` (4), `packages/daemon/internal/prompts/go/worker-common.md` (1, 2), `packages/daemon/internal/prompts/roles/architect.md` (1), `packages/daemon/internal/prompts/roles/core/common.md` (1), `packages/daemon/internal/prompts/roles/merger.md` (5, 6), `packages/daemon/internal/workflow/effects.go` (1, 2), `packages/daemon/internal/workflow/retro.go` (1-4), `packages/daemon/internal/workflow/retro_task_test.go` (1-6), `scripts/e2e/README.md` (2, 3), `scripts/e2e/retro-after-close.sh` (1, 2), `skills/legion-architect/references/plan.md` (1, 2), `skills/legion-retro/SKILL.md` (1-5), `skills/legion-worker/SKILL.md` (1, 2), `skills/legion-worker/references/ci-checks.md` (1), `skills/legion-worker/references/findings.md` (1) | `forward-forward-only.patch` | The retro's and the merger's report of a defect with `report_defect` after the last step, with the daemon's open-merged retro clause and its tests. |
| `forward-owner.txt` (`ctl-owner`) | `packages/daemon/internal/prompts/go/architect-common.md` (1, 5, 6, 8), `skills/legion-architect/SKILL.md` (1), `skills/legion-architect/references/acceptance.md` (2) | `forward-owner.patch` | The architect's answer to a reported defect with no move back, with the take-back and push instructions the owner commits rewrote. |
| `forward-stacked.txt` (`ctl-stacked`) | `packages/daemon/internal/prompts/roles/merger.md` (1-4), `skills/legion-architect/references/acceptance.md` (3) | `forward-stacked.patch` | The merger's rule that merges and enqueues nothing into another Legion issue's branch, and the acceptance reference's report of it. |
| `forward-lane.txt` (`ctl-lane`) | `packages/daemon/internal/prompts/roles/core/implementer.md` | `forward-lane-implementer.txt` | `main`'s sentence that the repository's own documents name its held-back jobs, their labels and when each label goes on and comes off, and that the implementer follows them. |
| | `skills/legion-worker/references/ci-checks.md` | `forward-lane-ci-checks-rule.txt` | `main`'s bullet on a job the repository runs on a pull request only under a label: following the repository's documents on its labels, the trigger when a label starts no run, and the label of a job a `ci_check` names, with the blank line after it. |
| | `skills/legion-worker/references/ci-checks.md` | `forward-lane-ci-checks-name.txt` | `main`'s line that the implementer adds a held-back job's label and starts a run as the repository's documents specify. |
| | `skills/legion-architect/SKILL.md` | `forward-lane-acceptance.txt` | The acceptance line's clause that a held-back job with no label is a `CONTRIBUTING.md` need with no pass until the implementer adds the label and names the need, so the sentence ends at "yours to correct in the check." |
| `forward-word-tests.txt` (`ctl-word-tests`) | `docs/testing.md` (1), `docs/testing/no-test-reads-the-words-of-a-prompt-a-skill-or-an-agent-definition.md` (the whole file), `packages/daemon/internal/prompts/roles/core/implementer.md` (1), `packages/daemon/internal/prompts/roles/core/reviewer.md` (1) | `forward-word-tests.patch` | The rule that no test reads the words of a prompt, a skill or an agent definition. |

`main`'s merge removed from `architect-common.md` and `acceptance.md` the instruction to send the issue back from acceptance when the reviewer requests changes to the base merge, so `ctl-accept-return` no longer drops it.

`forward-merged-task.patch` is the output of, at that merge:

```bash
git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ \
  60db419008bc HEAD -- packages/daemon/internal/workflow/effects.go
```

The patch keeps `findingsClause`, the constants the tests read, and `retroAfterCloseTask` unchanged.
The legacy task's `startReport` and the parallel `retroMergedTask` restore the root-architect route for an open, already-merged issue.
The closed-issue control leaves the daemon task intact too.

The five patches of the text controls are made at that merge too.
The numbers in the table are hunks of `git diff -U0 60db419008bc HEAD -- <file>`, counted from 1: those that hold the label's text.
A worktree of the merge takes each of them back, and the patch is the worktree's diff from its files to the merge, here for `ctl-stacked`:

```bash
pick() { git diff -U0 60db419008bc HEAD -- "$1" | awk -v keep=",$2," '/^@@ / { n++; on = index(keep, "," n ",") > 0 } n == 0 || on'; }
tree=$(mktemp -d)/tree && git worktree add --detach "$tree" HEAD && cd "$tree"
pick packages/daemon/internal/prompts/roles/merger.md 1,2,3,4 | git apply -R --unidiff-zero   # one call for each file of the row
pick skills/legion-architect/references/acceptance.md 3 | git apply -R --unidiff-zero
git diff --no-color --no-ext-diff -R --src-prefix=b/ --dst-prefix=a/ >forward-stacked.patch
```

## `owner-walk-D.patch` (`controls/owner-walk-D.txt`, `controls/owner-walk-D-strict.txt`)

#4902's own change of `packages/daemon/internal/prompts/go/architect-common.md`:
the paragraph that names the read of earlier plans (`dispatch plans`), and its blank line.
Form D takes it out with `unpatch`, so D's tree is the head with the owner's prompt part as it was before #4902.

- #4902's head: `6b0ece5c101b1d63bec807f90417a6c75bb0870f` (`refs/pull/4902/head`), as
  `gh pr view 4902 --json headRefOid` answered at 2026-11-24T11:58Z.

- `main` when read: `d27405712c7c60b164c7d3ecf55f44eaae3f6d2f`.
  The merge base of the two: `42b2ad4d174079f859a20e945ed75e42b109b874`.

- The command, in a checkout that holds both commits:

  ```bash
  git fetch origin main refs/pull/4902/head
  git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ \
    "$(git merge-base origin/main 6b0ece5c101b1d63bec807f90417a6c75bb0870f)" \
    6b0ece5c101b1d63bec807f90417a6c75bb0870f \
    -- packages/daemon/internal/prompts/go/architect-common.md
  ```

- `git apply --numstat` of the patch reads `2 0`, the same as `git diff --numstat` of the two commits.
  Its sha256 is `402486ac9f917acfb3d586a9c829502e6460d31c5b6fae27172ff9e29d66bf58`.

- `git apply --cached -R --check` of the patch passes on an index of #4902's head, and fails on an
  index of `main` (`patch does not apply`), which holds no such paragraph.

The rig holds the patch against the label's own commit when it builds D's tree (scored-job.sh runs
`rig.sh unpatch-holds` on it): D differs from that commit in #4902's lines alone.

## #4902's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md` and `skills/legion-architect/references/plan.md` at #4902's head `6b0ece5c101b1d63bec807f90417a6c75bb0870f`, byte for byte:
their blobs there are `f77cd71515fd18717867424b23ab9994cd725504` and `15df444d14aa31cdfc192f83a047fc93164550d7`, and their sha256 are `f3326fd35d71d2653b68c7c8ebb84dc06e4d0854506578db7989874b4a615c92` and `d8b2e5e0ef4eb9930dd263f8512ab9297b3145c37ae760e08ec3417d16d4c93a`.
They are the only files the three control manifests change, and no manifest names a commit (no `file` or `reverse` line), so rig.test.ts's rows of the manifests ("the owner-walk manifests apply to #4902's head's two files, committed as fixtures", and the D row after it) build a repository of one commit from them and hold each to its blob:
the rows read no network and no ref that moves.
The command, in a checkout that holds the commit:

```bash
git archive --format=tar 6b0ece5c101b1d63bec807f90417a6c75bb0870f \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The owner-walk drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline.
Where a text starts with one or two newlines, those are the end of the line before it and the blank line after the paragraph above it, so the file keeps one blank line between the paragraphs that stay.
Each text was read with `git show <commit>:<path>` and occurs once in its file at #4902's head `6b0ece5c101b1d63bec807f90417a6c75bb0870f`.

| Drop text | Its file | What it takes out | Count at #4902's head | Count at `main` `d27405712c7c` |
| --- | --- | --- | --- | --- |
| `owner-walk-E-choice-paragraph.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "For each step, decide whether a fresh agent works it or the agent of an earlier step, …" (line 6) | 1 | 1 |
| `owner-walk-E-choice-sentence.txt` | `skills/legion-architect/references/plan.md` | the sentence "For each step, a fresh agent or the agent of an earlier step, and why." of the task block's example (line 18) | 1 | 1 |

E took out a third text until the skills trim (#5564):
the bullet of `plan.md` that said this release cannot carry out the choice of a fresh or an earlier agent, "write the choice all the same" (lines 25-26 at #4902's head).
The trim deletes that bullet, so a drop of it occurs 0 times at any label that carries the trim, and the Job stops building E's tree.
Its drop is gone, and nothing replaces it: at #5564's head `e42a6ceaf799`, `git grep -i -E 'fresh agent|agent of an earlier|fresh
or an earlier|earlier agent'` over `packages/daemon/internal/prompts`, `skills`, `packages/pi-legion/src` and `packages/pi-shared/src` finds the two texts E drops and no other.
At a label without the trim, E's tree keeps the bullet.
No unit test holds E to the texts a label of this checkout carries:
a change that deletes one of E's two texts stops the Job's build of E's tree, since `label_tree` refuses a drop it finds other than once.

| Drop text | Its file | What it takes out | Count at #4902's head | Count at `main` `d27405712c7c` |
| --- | --- | --- | --- | --- |
| `owner-walk-D-strict-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans` and ask for its read (lines 77-79) | 1 | 0 |

D strict removes `plan.md:77-79` at the pinned #4902 head, so it does not apply to the older main version.
The manifests leave the Dispatch CLI's `plans` help unchanged.
`../pr-4902-head/README.md` names what else must change with these lines.

## Controller step 3 (`controls/controller-p0-base-step3.txt`)

`base-step3` replaces only step 3 of `skills/legion-controller/references/backlog-stewardship.md` in the `head` label's checkout.
`replace` requires the #6622 text to occur exactly once; a checkout without that text cannot produce the control.
The rest of the skill and the daemon launch are the same in both labels.

Run both scored labels in the build Job image without the real `agent-secrets` client.
The rig checks the final pane before listing plugins or starting the controller.
It rejects the first non-absolute entry in the pane's `PATH`, including `.` and empty entries.
It checks that `PATH` reaches the shim and that neither `PATH` nor `/opt/legion/bin` contains another executable client.
It checks for broker settings in the pane environment, in the client settings files, and in the home, active profile root, and agent directory `.env` files.
It checks both the pane's `HOME` and the password-file home, follows Oh My Pi's profile and directory overrides, and skips missing files.
It does not check project `.env` files because Oh My Pi removes their settings from the Bash child environment.

Only after these checks pass does the rig run the label's pinned `omp plugin list --json` under the final pane environment and from the controller's working directory.
It reads the installed `package.json` of each enabled plugin in the listing and checks its `omp.bin` directories against the same shim.
The rig stops if the listing fails, if it cannot interpret the listing, or if it cannot read or interpret a listed enabled plugin's manifest.
A failed check produces a `rig-error` row without starting a session.
The diagnostic identifies a `PATH` entry by position, a file by role, or a variable by name, without printing values, discovered paths, or file contents.
The rig does not hide installed clients or change their settings.

| Frozen file | Commit | Git blob |
| --- | --- | --- |
| `controls/pr-6622-head/backlog-stewardship.md` | `ce99be98dcbd2ceae36e76297026805755e6283b` | `0b46eb5467602384408becfd67cdad5a6dca2fc7` |
| `controls/pr-6622-base/backlog-stewardship.md` | `1862d4ccadf1c47abff48f41908be40651582d89` | `4e183bcf8912b75780634fee5814ab103e874277` |

In a repository holding those commits, read the full files and extract step 3 up to, but not including, step 4.
Keep the final newline of step 3.

```bash
file=skills/legion-controller/references/backlog-stewardship.md
git show "ce99be98dcbd2ceae36e76297026805755e6283b:$file"
git show "1862d4ccadf1c47abff48f41908be40651582d89:$file"
```

| Replacement text under `controls/replaces/` | SHA-256 |
| --- | --- |
| `controller-p0-step3-6622.md` | `83f9e6c5bacdf801b11698a1a224275000e188a7ce3f5d7bf4e125cab3652fa6` |
| `controller-p0-step3-base.md` | `b12e9eb772b9d38335ed79711631a30e5bb91563026fdd1e74d712aeb2cdb6ad` |

The controller manifest test builds a repository from the frozen head file.
It checks that the manifest produces the frozen base file byte for byte and changes only that path.
