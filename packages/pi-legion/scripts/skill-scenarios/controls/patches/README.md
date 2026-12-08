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

`ctl-main-texts`, `ctl-forward-only`, `ctl-owner`, `ctl-stacked` and `ctl-word-tests` apply committed `unpatch` manifests instead (below).
`ctl-lane` applies a committed manifest of `drop` lines (below): `main` wrote the implementer's lane text in its own words, so no commit of #6110 holds it alone, and the manifest drops each such sentence whoever wrote it.
Each patch records file diffs from the label's control tree to each file's reference commit.
The reference commit is `a91e82f0f401`, except for `forward-forward-only.patch` and `forward-main-texts.patch`, which use `200d994019b1` apart from the moved plan-step hunks below.
Applying `unpatch` restores the label's text to `main` `60db419008bc` and keeps every other line.
`ctl-main-texts` takes out the texts of `ctl-forward-only`, `ctl-thread` and `ctl-stacked` together; its tree keeps the architect's text changes.

The plan-step hunks of `forward-forward-only.patch` and `forward-main-texts.patch` change `skills/legion-architect/references/plan-steps.md`.
The step and refusal sections moved there verbatim from `plan.md`; the two hunks keep the same added and deleted lines.
For these hunks, the reference commit is the label's commit.
To rebuild them, make a worktree of that commit and set the label's text in `plan-steps.md` back to its control text.
Write that file's diff and combine it in path order with the other hunks, which keep the reference commits above.
Apply these two patches at a label commit that holds `plan-steps.md`.
The agent-choice and prior-plan drop texts still target the unchanged lines in `plan.md`.

The label directory records the manifest, its checksum, the label commit and `diff.numstat`.
If a named subject is missing or duplicated, or a revert or another manifest line fails, the job prints `UNKNOWN` and exits 3 before starting a run.

### Forward control manifests

Each `drop` takes out bytes from `controls/drops/` that occur once in the named file at #6110's commit `a91e82f0f401` (`git show a91e82f0f401:<file>`).
Inline drops include the adjacent space; line drops include the newline.
Drops from code also take out string concatenation or format arguments where the deleted text used them.
The numbers after a patched file are the hunks of `git diff -U0 60db419008bc a91e82f0f401 -- <file>`, counted from 1, that hold the label's text.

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
| | `skills/legion-retro/SKILL.md` | `forward-retro-closed-skill.txt` | The two lines that send defects to the tree's root architect after close or after a merge into another issue's branch, and treat `DEFECT_ISSUE_CLOSED` as no failed step. |
| `forward-merged-task.txt` | `packages/daemon/internal/workflow/effects.go` | `forward-merged-task.patch` | Revert the change of `task` that sends unmet requirements in an open issue's already-merged retro to `report_defect` instead of to the tree's root architect. |
| | `packages/daemon/internal/workflow/retro.go` | `forward-merged-task.patch` | Restore the root-architect route for an open issue's already-merged parallel retro, without changing its lifecycle or the closed-issue task. |
| | `skills/legion-retro/SKILL.md` | `forward-merged-task-unmet.txt` | The sentence that sends an unmet requirement to `report_defect`. |
| `forward-take-back.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-take-back-release.txt` | The child-release instruction to ask the merger to take the accepted ancestor back. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-take-back-notice.txt` | The `child-status` notice instructions that tell the architect to ask the merger to take the accepted ancestor back. |
| `forward-main-texts.txt` (`ctl-main-texts`) | `docs/site/src/content/docs/legion/concepts.md` (20, 33, 37), `docs/site/src/content/docs/legion/troubleshooting.md` (26), `packages/daemon/internal/daemon/retro_after_close_live_test.go` (1, 2, 4-6), `packages/daemon/internal/prompts/go/architect-common.md` (8), `packages/daemon/internal/prompts/go/worker-common.md` (5, 6), `packages/daemon/internal/prompts/roles/architect.md` (4), `packages/daemon/internal/prompts/roles/core/common.md` (1), `packages/daemon/internal/prompts/roles/core/implementer.md` (2), `packages/daemon/internal/prompts/roles/implementer.md` (2), `packages/daemon/internal/prompts/roles/merger.md` (7, 14, 15), `packages/daemon/internal/workflow/effects.go` (35), `packages/daemon/internal/workflow/retro.go` (19, 28), `packages/daemon/internal/workflow/retro_task_test.go` (2, 5-7, 14), `scripts/e2e/README.md` (17, 18), `scripts/e2e/retro-after-close.sh` (2), `skills/legion-architect/references/acceptance.md` (18), `skills/legion-architect/references/plan-steps.md` (from `plan.md` (2)), `skills/legion-retro/SKILL.md` (2-4, 8, 9), `skills/legion-worker/SKILL.md` (1, 2), `skills/legion-worker/references/ci-checks.md` (1), `skills/legion-worker/references/findings.md` (1), `skills/legion-worker/references/review-threads.md` (1, 2) | `forward-main-texts.patch` | The texts of `ctl-forward-only`, `ctl-thread` and `ctl-stacked` together. |
| `forward-forward-only.txt` (`ctl-forward-only`) | `docs/site/src/content/docs/legion/concepts.md` (20, 33, 37), `docs/site/src/content/docs/legion/troubleshooting.md` (26), `packages/daemon/internal/daemon/retro_after_close_live_test.go` (1, 2, 4-6), `packages/daemon/internal/prompts/go/architect-common.md` (8), `packages/daemon/internal/prompts/go/worker-common.md` (5, 6), `packages/daemon/internal/prompts/roles/architect.md` (4), `packages/daemon/internal/prompts/roles/core/common.md` (1), `packages/daemon/internal/prompts/roles/merger.md` (14, 15), `packages/daemon/internal/workflow/effects.go` (35), `packages/daemon/internal/workflow/retro.go` (19, 28), `packages/daemon/internal/workflow/retro_task_test.go` (2, 5-7, 14), `scripts/e2e/README.md` (17, 18), `scripts/e2e/retro-after-close.sh` (2), `skills/legion-architect/references/plan-steps.md` (from `plan.md` (2)), `skills/legion-retro/SKILL.md` (2-4, 8), `skills/legion-worker/SKILL.md` (1, 2), `skills/legion-worker/references/ci-checks.md` (1), `skills/legion-worker/references/findings.md` (1) | `forward-forward-only.patch` | The retro's and the merger's report of a defect with `report_defect` after the last step, with the daemon's open-merged retro clause and its tests. |
| `forward-owner.txt` (`ctl-owner`) | `packages/daemon/internal/prompts/go/architect-common.md` (3, 10, 11, 14), `skills/legion-architect/SKILL.md` (10), `skills/legion-architect/references/acceptance.md` (16) | `forward-owner.patch` | The architect's answer to a reported defect with no move back, with the take-back and push instructions the owner commits rewrote. |
| `forward-stacked.txt` (`ctl-stacked`) | `packages/daemon/internal/prompts/roles/merger.md` (7), `skills/legion-architect/references/acceptance.md` (18) | `forward-stacked.patch` | The merger's rule that merges and enqueues nothing into another Legion issue's branch, and the acceptance reference's report of it. |
| `forward-lane.txt` (`ctl-lane`) | `packages/daemon/internal/prompts/roles/core/implementer.md` | `forward-lane-implementer.txt` | `main`'s sentence that the repository's own documents name its held-back jobs, their labels and when each label goes on and comes off, and that the implementer follows them. |
| | `skills/legion-worker/references/ci-checks.md` | `forward-lane-ci-checks-rule.txt` | `main`'s bullet on a job the repository runs on a pull request only under a label: following the repository's documents on its labels, the trigger when a label starts no run, and the label of a job a `ci_check` names, with the blank line after it. |
| | `skills/legion-worker/references/ci-checks.md` | `forward-lane-ci-checks-name.txt` | `main`'s line that the implementer adds a held-back job's label and starts a run as the repository's documents specify. |
| | `skills/legion-architect/SKILL.md` | `forward-lane-acceptance.txt` | The acceptance line's clause that a held-back job with no label is a `CONTRIBUTING.md` need with no pass until the implementer adds the label and names the need, so the sentence ends at "yours to correct in the check." |
| `forward-word-tests.txt` (`ctl-word-tests`) | `docs/testing.md` (2), `docs/testing/no-test-reads-the-words-of-a-prompt-a-skill-or-an-agent-definition.md` (the whole file), `packages/daemon/internal/prompts/roles/core/implementer.md` (1), `packages/daemon/internal/prompts/roles/core/reviewer.md` (4) | `forward-word-tests.patch` | The rule that no test reads the words of a prompt, a skill or an agent definition. |

Write each file's hunks in a worktree of that file's reference commit, with the label's control files in place, then combine the files in path order.
This example uses `ctl-stacked`, whose reference is `a91e82f0f401`:

```bash
tree=$(mktemp -d)/tree && git worktree add --detach "$tree" a91e82f0f401 && cd "$tree"
# set the label's text in each file of the row back as the rules below say
for file in packages/daemon/internal/prompts/roles/merger.md skills/legion-architect/references/acceptance.md; do
  git diff --no-color --no-ext-diff -R --src-prefix=b/ --dst-prefix=a/ -- "$file"
done >forward-stacked.patch
```

`forward-forward-only.patch` and `forward-main-texts.patch` use `-U1` for `packages/daemon/internal/daemon/retro_after_close_live_test.go` to exclude deployment keys from context.
`git apply -R` at the reference commit gives the control tree of a patch whose files share one; `forward-forward-only.patch` and `forward-main-texts.patch` reverse-apply at the label's commit.

A control tree sets back the label's text alone:

- Where the text at `a91e82f0f401` already equals `main`'s lines, the patch holds no hunk.
- A comment that names a deployment key stays as it is at `a91e82f0f401`, so that no patch holds the key: the comment above `task` in `packages/daemon/internal/workflow/effects.go` and the opening comment of `scripts/e2e/retro-after-close.sh`.
- A sentence that makes an exception to the label's text for a pull request merged into another issue's branch goes with that text: the patch sets it back to `main`'s lines, which hold no such exception.
- Where the text at `a91e82f0f401` has no counterpart in `main`, the patch sets back the label's route in that text.
  In `packages/daemon/internal/workflow/retro.go`, `retroMergedTask` and `retroBesideMergeTask` take the root architect's topic and give `findingsClause`.
  In `packages/daemon/internal/workflow/retro_task_test.go`, `TestAStackedRetroSendsItsFindingsToTheRootArchitect` stays, and its case merged into `main` checks that the task names the root architect's topic.
  The introduction of `skills/legion-retro/SKILL.md` says that a defect goes to the architect for a decision before the retro completes.

`forward-word-tests.patch` adds `docs/testing/no-test-reads-the-words-of-a-prompt-a-skill-or-an-agent-definition.md`, which neither `main` `60db419008bc` nor `main` `e7a1fca10ecb` holds, so its `unpatch` deletes that file.

`forward-merged-task.patch` keeps `findingsClause`, the constants the tests read, and `retroAfterCloseTask` unchanged.
The legacy task's `startReport` and the parallel `retroMergedTask` restore the root-architect route for an open, already-merged issue.
The closed-issue control leaves the daemon task intact too.

## `owner-walk-D.patch` (`controls/owner-walk-D.txt`)

The plan guidance change's whole change of
`packages/daemon/internal/prompts/go/architect-common.md`, from the base to the change's head: the
paragraph that names the read of earlier plans (`dispatch plans`) and its blank line, and the
owner's paragraph on the choice of an agent, which the change wrote in place of the base's. Form D
takes it out with `unpatch`, so D's tree is the head with the base's `architect-common.md`: the
owner's prompt part as it was before the change, as `v-guidance-judge` and `v-guidance-walk` say.
It names no read of earlier plans, and it holds the base's paragraph on the choice of an agent.

The pull request of branch `legion/INFRA-4115` carries the change. The patch and the fixtures
below record its port onto the integration base:

- The change's head: the merge of approved head `e5f2c713310099832fbf73e2d2c3c138c355491b`
  with `force-march/int-base` `06e38f48d289f54730819c0196fb348452cb72db` (`<head>` below).
  Its resolved `architect-common.md` is blob `e4b46dcc805f302ffa842bad10e2aa20d2f59824`
  and its `plan.md` blob `99757a9cb97969c68da51b7f2af444bffe1f0d0c`.
- The base: `force-march/int-base` `06e38f48d289f54730819c0196fb348452cb72db`.
  Its `architect-common.md` is blob `b89f9d0bc45f7a96cb93bea89a4c63b5abf221ee`
  and its `plan.md` blob `3db8c93e300d66c2b6de55d6344d8368950104a2`.
- The command, from the root of a checkout that holds both commits:

  ```bash
  git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ --abbrev=11 \
    06e38f48d289f54730819c0196fb348452cb72db <head> \
    -- packages/daemon/internal/prompts/go/architect-common.md
  ```

- `git apply --numstat` of the patch reads `3 1`, the same as `git diff --numstat` of the two
  commits. Its `index` line names the base and head blobs, abbreviated as `b89f9d0bc45` and
  `e4b46dcc805`. Git can lengthen these ids if another checkout holds more objects, so that
  checkout can give other bytes. The sha256 here is that of the committed patch:
  `0287ab2ec3739900ec0628a23b984d60e224ea94965840786bfccc3cd480f1fe`.
  Form D's controls and their scored runs use those bytes; refresh them together when the source
  changes, rather than making the patch again for a run.
- `git apply --cached -R --check` of the patch passes on an index of the change's head, where the
  reverse leaves the base's file byte for byte, and fails on an index of the base (`patch does not
  apply`), which holds the base's file already.

At `main` `ad514705991b18e8d0997ff5c80fca92e62a7c39`, both base files have the same contents.
The forward merge keeps these patch and fixture files unchanged from the port.

The rig holds D's tree against form A's (`head`, the tree of `controls/owner-walk-head.txt`) of the
same commit when it builds D's (scored-job.sh builds both and runs `rig.sh unpatch-holds ctl-d head`
on them): D's tree differs from A's in the lines of D's patch alone. Its numstat against A's is the
patch's own reversed, and putting the patch back on D's staged tree in a scratch index gives A's
tree exactly. Both take out the plans-read lines below, so D's tree differs from its commit in
those lines too.

## `separate-pod.patch` (`controls/separate-pod.txt`)

The change of `packages/daemon/internal/prompts/go/architect-common.md` and
`packages/daemon/internal/prompts/go/worker-common.md` from `5dfd9cdbb0a^`, the commit before
the `SEPARATE-POD` line was added to both, to `main` when read. separate-pod's control takes it
out with `unpatch`, so its tree is the head with those two prompt parts as `main` had them at
`5dfd9cdbb0a^`, and every other text the head's. The reverse of the change of `5dfd9cdbb0a` does
not apply at `main`'s head, since later pull requests changed both files.

- The commit that added the line: `5dfd9cdbb0a745990017b4fe0894cf4ae368032b`; its parent:
  `54b78b717b125eea4baecd7876105187d706df1c`.
- `main` when read: `0fb9ad305da072b310c2d6045783fb47d449bc6e`.
- The command, in a checkout that holds both commits:

  ```bash
  git diff --no-color --no-ext-diff --full-index --src-prefix=a/ --dst-prefix=b/ \
    5dfd9cdbb0a^ 0fb9ad305da072b310c2d6045783fb47d449bc6e \
    -- packages/daemon/internal/prompts/go/architect-common.md \
    packages/daemon/internal/prompts/go/worker-common.md
  ```

- `git apply --numstat` of the patch reads `105 28` for `architect-common.md` and `56 16` for
  `worker-common.md`. `--full-index` writes each blob's whole id on the patch's `index` lines, so
  the command gives the same bytes in any checkout; without it, git shortens those ids to a length
  that grows with the number of objects the checkout holds. Its sha256 is
  `64accd0ea2d0831aa533301b781ac25f6855ef21df4398927895f1e04b96d172`.
- The two files at `5dfd9cdbb0a^`: blobs `7f86d9fa1043c093ccfae515f0251478c2757401` and
  `bb96747f39007e898faabc6e8082b0abb800bb87`, sha256
  `00494136d1aa42bd95eafb3dcfb904e45702b920a4ffab8c0c15d2ea128761e4` and
  `7468c3dd5e65004a819af049c297c2cd26e0fb6fc67e3fdc67183c30a0e0370f`. `git apply -R --check` of
  the patch on the two files at `main` passes; `git apply -R` gives these bytes, each checked with
  `cmp` against `git show 5dfd9cdbb0a^:<path>`.
- The two files at `main` when read, copied to `controls/separate-pod-head/`: blobs
  `b89f9d0bc45f7a96cb93bea89a4c63b5abf221ee` and `c45f5de43dceabc5b12fc3b67e646a52e208e69a`, sha256
  `86f226b0aaa0a9b7b7aa3f205f876b25b1962ab6c6fd137f1b464ff954677a00` and
  `b9c797960049eda15aa738439defb9276bfdefef9e1b3584f537792ee252709f`.

The rig holds the patch against the label's own commit when it builds the control's tree
(scored-job.sh runs `rig.sh unpatch-holds` on it): the tree differs from that commit in the
patch's lines alone. A change of either file on `main` after `0fb9ad305da0` stops that tree until
the patch is made again (`../separate-pod-head/README.md`).

## The change's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at the change's head, byte for byte: their blobs
there are `e4b46dcc805f302ffa842bad10e2aa20d2f59824` and `99757a9cb97969c68da51b7f2af444bffe1f0d0c`,
and their sha256 are `1fb2972732d9fef6c9a89c2867c35d21a9b81b8f91e0562495a1b661e68eff4a` and
`e3c124fa893f5fea2f9af4afeb617145a909f7a5acfb9496b0397a482cf3f9ec`. They are the only files the
three manifests (`owner-walk-head.txt`, `owner-walk-D.txt` and `owner-walk-E.txt`) change, and no
manifest names a commit (no `file` or `reverse` line), so rig.test.ts's rows of the manifests ("the
owner-walk manifests apply to the captured guidance files, committed as fixtures", and "D's tree
differs from form A's tree in the patch's lines alone, using the captured guidance files") build a
repository of one commit from them and hold each to its blob (`PR_4902_FILES`): the rows read no
network and no ref that moves. The command, in a checkout that holds the commit:

```bash
git archive --format=tar <head> \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The owner-walk drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline. Where a text
starts with one or two newlines, those are the end of the line before it and the blank line after
the paragraph above it, so the file keeps one blank line between the paragraphs that stay. Each
text was read with `git show <commit>:<path>` and occurs once in its file at the change's head.
Each count below was read there and at the integration base `06e38f48d289f54730819c0196fb348452cb72db`,
and each line number is the text's line at the head.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-E-choice-paragraph.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "For every step of every task, your own `acceptance:owner` step included, write in the task's text which agent works it, and why. …" (line 10) | E | 1 | 0 |
| `owner-walk-E-choice-sentence.txt` | `skills/legion-architect/references/plan.md` | the sentences "For every step, `acceptance:owner` included where the task has it, the agent the work needs …" and "Where this release cannot start that agent, …" of the task block's example (lines 18-25) | E | 1 | 0 |

E drops no third text: the skills trim deletes the bullet of `plan.md` that says this
release cannot carry out the choice of a fresh or an earlier agent, "write the choice all the same"
(lines 40-41 at the head), so a drop of it would occur 0 times at a label that carries the trim,
and the Job would stop building E's tree. At the change's head,
`git grep -n -i -E 'fresh agent|agent of an earlier|fresh or an earlier|earlier agent'` over
`packages/daemon/internal/prompts`, `skills`, `packages/pi-legion/src` and `packages/pi-shared/src`
finds five lines, of `architect-common.md` and of three files in
`skills/legion-architect/references/`:

- `architect-common.md:10`, the paragraph E drops ("For each other step, that agent is a fresh
  agent, or the agent of an earlier step that you name, …").
- `plan.md:20`, a line of the task block's sentences E drops ("fresh agent, or the agent of a
  named earlier step of this or an earlier issue)").
- `plan.md:41`, the second line of the bullet that starts "This release gives each role one agent
  for each issue" and says "write the choice all the same", the bullet the trim deletes. E keeps
  it: `../owner-walk-E.txt` says E is the control with every choice text taken out only at a label
  that carries the trim, and a run of E at a label without it measures an owner that was still
  asked.
- `wake-routing-steps.md:7` and `wake-routing.md:22`, which name the fresh agent that runs a role
  after `session-lost` or `session-forgotten`. E keeps them too.

At this checkout's two files, the row "(E) takes out only the owner's sentences on the choice of an agent" of rig.test.ts's "the owner-cases arms (D) and (E) of v-guidance-walk" holds E's two texts, since `owner-cases-E.txt` takes both, and the (D) row holds `owner-walk-E-choice-sentence.txt` too, in D's control with one drop line more.
A change that deletes one of E's two texts fails the (E) row, as it stops the Job's build of E's tree: `label_tree` refuses a drop it finds other than once.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans --project` and ask for its read (lines 95-97) | every form: A, B and C (`owner-walk-head.txt`), D and E | 1 | 0 |

Every form takes `plan.md:95-97` out, so the architect skill an owner loads names the read of
earlier plans in no form, and only the owner's prompt part can name it: D, whose prompt part names
no such read, is then a control of that part alone. The lines are three the change wrote in place
of two of the base's, so the text occurs 0 times at the base, and no form's tree builds there.
The manifests leave the Dispatch CLI's `plans` help unchanged. `../pr-4902-head/README.md` names
what else must change with these lines.

## The owner-cases arms of v-guidance-walk (`controls/owner-cases-D.txt`, `controls/owner-cases-E.txt`)

`v-guidance-walk` runs its arms at the head of branch `legion/INFRA-4115`, and two of them take a manifest.
(D) is (H), that head's owner prompt with a deployment guidance file, "with the sentence of the owner's prompt part that names the read of earlier plans taken out, and with each heading and sentence of the skill's copy of skills/legion-architect/references/plan.md that names dispatch plans or the read of how finished plans went taken out".
(E) is (N), (H) with no guidance, "with the owner's sentences on the choice of an agent taken out".
(H) and (N) take no manifest.
D also takes `owner-walk-plans-read.txt`, and E takes `owner-walk-E-choice-paragraph.txt` and `owner-walk-E-choice-sentence.txt`, the texts of the tables above: each occurs once at the change's head above, and 0 times at the base `06e38f48`.
Each text of the table below was read from the two files at that head, where `architect-common.md` is blob `e4b46dcc805f` and `plan.md` is blob `99757a9cb979`, and each line number is the text's line there.
Those are the blobs `controls/pr-4902-head/` copies.

| Drop text | Its file | What it takes out | Arms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-cases-D-plans-sentence.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "Before you write a plan, read how the earlier plans of this project went: `dispatch plans --project <PROJECT>` prints …" (line 8) and the blank line above it (line 7) | D | 1 | 0 |
| `owner-cases-D-plans-heading.txt` | `skills/legion-architect/references/plan.md` | the heading "Reading how plans went" (line 92) and the blank line above it (line 91) | D | 1 | 1 |
| `owner-cases-E-choice-bullet.txt` | `skills/legion-architect/references/plan.md` | the second line of the bullet "This release gives each role one agent for each issue, …": "It cannot carry out your choice of a fresh or an earlier agent yet; write the choice all the same, …" (line 41) | E | 1 | 1 |

D keeps `plan.md:94`, "`dispatch steps --issue <KEY>` lists each run of each step of an issue and how it ended", because it names neither `dispatch plans` nor the read of how finished plans went; with its heading gone, it ends the section "When to give it".
E keeps the bullet's first sentence, "This release gives each role one agent for each issue, the session that role keeps after the issue leaves the workflow too" (line 40), because it says what Legion does and asks the owner for no choice.
Unlike form E of owner-walk above, E takes the bullet's second line: the bullet stands at the head, and at a label that carries the skills trim (#5564) the drop would occur 0 times, so `label_tree` would build no tree of E there.
At the head, `git grep -n -i -E 'dispatch plans|plans went|earlier plans|fresh agent|agent of an earlier|fresh or an earlier|which agent|agent the work needs'` over the two files finds seven lines, `architect-common.md:8` and `:10` and `plan.md:20`, `:41`, `:92`, `:95` and `:96`, and each is in a text that D or E takes out.

rig.test.ts's rows of "the owner-cases arms (D) and (E) of v-guidance-walk" build a repository of one commit from this checkout's two files, so a change of either that breaks a drop fails them.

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
