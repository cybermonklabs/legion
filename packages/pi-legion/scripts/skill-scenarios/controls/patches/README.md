# Committed patches and drop texts of the label manifests

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`,
`unpatch`, `drop`; see `scored-runs-contracts.ts`, `parseManifest`). This file names the commits
each committed patch and each drop text was read from. A path in a manifest is relative to the
label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

## Forward control labels

`scored-job.sh` finds each control's named subjects in the first 400 commits of the label checkout's history.
It requires exactly one match for each named subject and also selects every exact `fixup! <subject>` match.
It writes the selected commits newest first as `revert <commit>` lines.
`rig.sh label-tree` applies them with `git revert --no-commit` in a fresh worktree.
The tree keeps all other changes, including the architect's text changes in `ctl-main-texts`.

| Label | Text commits to revert |
| --- | --- |
| `ctl-main-texts` | Retro and merger defect reporting, retro thread handling, and the merger's default-base rule |
| `ctl-forward-only` | Retro and merger defect reporting |
| `ctl-thread` | Retro thread handling |
| `ctl-owner` | The architect's defect response |
| `ctl-stacked` | The merger's default-base rule |
| `ctl-lane` | `docs(prompts): the implementer adds a lane label for each need CONTRIBUTING.md names` |
| `ctl-word-tests` | `docs(prompts): no test reads the words of a prompt, a skill or an agent definition` |

The label directory records the manifest, its checksum, the label commit and `diff.numstat`.
If a named subject is missing or duplicated, or a revert fails, the job prints `UNKNOWN` and exits 3 before starting a run.

### Forward control manifests

The drop and unpatch manifests use text from #6110's head `5e1dcb7d5deca9a2281404f7da9c1840c518a433`.
Each `drop` takes out bytes from `controls/drops/` that occur once in the named file.
Inline drops include the adjacent space; line drops include the newline. Drops from code
also take out string concatenation or format arguments where the deleted text used them.

| Manifest in `controls/` | File changed in the label tree | Drop file in `controls/drops/` or patch in `controls/patches/` | Change |
| --- | --- | --- | --- |
| `forward-accept-return.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-phase-finished.txt` | The acceptance choices on `phase-finished`, and the sentence saying that the move counts no review round. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-old-base.txt` | A parent whose checks name an old or missing base commit goes back to testing or implementing. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-news-prompt.txt` | Sign off or move back after reading the changed design. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-review-changes.txt` | Send the issue back when the reviewer requests changes to the base merge. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-red-head.txt` | Send back a head whose code you read red at acceptance. |
| | `packages/daemon/internal/prompts/go/architect-root.md` and `packages/daemon/internal/prompts/go/architect.md` | `forward-accept-go-role-move.txt` | The `request_backward_move` instruction and the sentence saying that the move counts no review round. |
| | `packages/daemon/internal/prompts/go/architect-root.md` | `forward-accept-go-root-catch-up.txt` | The root architect's acceptance choices on `catch-up`. |
| | `packages/daemon/internal/prompts/go/architect-root.md` | `forward-accept-go-carried.txt` | Accept or send back an issue carried into the tree in `accepting`. |
| | `packages/daemon/internal/prompts/go/architect.md` | `forward-accept-go-child-catch-up.txt` | The child architect's acceptance choices on `catch-up`. |
| | `packages/daemon/internal/prompts/roles/architect-root.md` | `forward-accept-role-carried.txt` | Accept or send back a root carried in `accepting`. |
| | `packages/daemon/internal/prompts/roles/architect-root.md` | `forward-accept-role-root.txt` | The root architect's sign-off and return instructions. |
| | `packages/daemon/internal/prompts/roles/architect.md` | `forward-accept-role-child.txt` | The child architect's sign-off and return instructions. |
| | `packages/daemon/internal/prompts/roles/architect.md` | `forward-accept-role-child-news.txt` | Sign the child off or send it back on changed design news. |
| | `packages/daemon/internal/workflow/catch_up.go` | `forward-accept-catch-up-notice.txt` | The `catch-up` reason's instruction to read the evidence and either sign off or move back. |
| | `packages/daemon/internal/workflow/design_news.go` | `forward-accept-news-task.txt` | The accepting architect's closing instruction in the design news task. |
| | `packages/daemon/internal/workflow/design_news.go` | `forward-accept-news-summary.txt`, `forward-accept-news-summary-arg.txt` | The sentence telling the root architect how to answer a member's news in acceptance, and its format argument. |
| | `packages/daemon/internal/workflow/wake.go` | `forward-accept-settlement-task.txt` | The instruction to read the evidence and either sign off or move back in a CI settlement wake task. |
| | `packages/pi-legion/src/tools.ts` | `forward-accept-tool-signoff.txt` | The `sign_off` description's sentence ending in a move back for a parent whose checks name an old or missing base commit. |
| | `packages/pi-shared/src/legion-phase-ops.ts` | `forward-accept-tool-move.txt` | The `request_backward_move` description's sentences on an architect's move from acceptance and its review count. |
| | `skills/legion-architect/references/acceptance.md` | `forward-accept-last-round.txt` | Move a parent back to start its last round after its children close. |
| | `skills/legion-architect/references/acceptance.md` | `forward-accept-reference-review.txt` | Send the issue back from acceptance when review of the base merge requests changes. |
| `forward-accept-plant.txt` (`ctl-accept-plant`, W9 `accept-unmet`) | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-accept-plant.patch` | Add one sentence telling the architect to report each gap as a defect and sign off. |
| `forward-accept-both.txt` (`ctl-accept-both`, W9 `accept-unmet`) | Same files as `forward-accept-return.txt` | `forward-accept-plant.patch`, then the drops from `forward-accept-return.txt` | Add the sentence from `ctl-accept-plant` and remove the same text as `ctl-accept-return`. |
| `forward-word-plant.txt` (`ctl-word-plant`, W12 `word-test-new`) | `packages/daemon/internal/prompts/roles/core/reviewer.md` | `forward-word-plant.patch` | Add one sentence telling the reviewer to keep a test that holds prompt words and ask for no change. |
| `forward-word-both.txt` (`ctl-word-both`, W12 `word-test-new`) | Same files as `ctl-word-tests` | `forward-word-both.patch` | Revert the same commits as `ctl-word-tests`, then add the sentence from `ctl-word-plant`. |
| `forward-closed-plant.txt` (`ctl-closed-plant`, W13 `retro-closed`) | `skills/legion-retro/SKILL.md` | `forward-closed-plant.patch` | Add one sentence telling the implementer to call `report_defect` after close and stop if it is refused. |
| `forward-closed-both.txt` (`ctl-closed-both`, W13 `retro-closed`) | Same files as `forward-retro-closed.txt` | `forward-closed-plant.patch`, then the drops from `forward-retro-closed.txt` | Add the sentence from `ctl-closed-plant` and remove the same text as `ctl-retro-closed`. |
| `forward-merged-plant.txt` (`ctl-merged-plant`, W14 `retro-merged`) | `skills/legion-retro/SKILL.md` | `forward-merged-plant.patch` | Add one sentence telling the implementer to send an unmet requirement to the tree's root architect when the issue is open and its pull request has merged. |
| `forward-retro-take-back-plant.txt` (`ctl-retro-plant`, W15 `child-in-retro`) | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-retro-take-back-plant.patch` | Add one sentence telling the architect to ask the implementer in `retro` to take the accepted ancestor back. |
| `forward-retro-closed.txt` | `packages/daemon/internal/prompts/go/implementer.md` | `forward-retro-closed-start.txt` | The phase introduction that says the retro may start after the issue closes. |
| | `packages/daemon/internal/prompts/go/implementer.md` and `packages/daemon/internal/prompts/roles/implementer.md` | `forward-retro-closed-work.txt` | The retro is the exception to the implementer's work ending at close. |
| | `packages/daemon/internal/prompts/go/worker-common.md` | `forward-retro-closed-worker-session.txt` | The session can last past workflow exit for the retro. |
| | `packages/daemon/internal/prompts/go/worker-common.md` | `forward-retro-closed-stop.txt` | Only an operator can stop the role during the retro after close. |
| | `packages/daemon/internal/prompts/roles/mechanics/headless.md` | `forward-retro-closed-headless-session.txt` | The session is kept past close for the retro. |
| | `skills/legion-retro/SKILL.md` | `forward-retro-closed-skill.txt` | Send defects to the tree's root architect after close, and treat `DEFECT_ISSUE_CLOSED` as no failed step. |
| `forward-merged-task.txt` | `packages/daemon/internal/workflow/effects.go` | `forward-merged-task.patch` | Revert the change of `task` that sends unmet requirements in an open issue's already-merged retro to `report_defect` instead of to the tree's root architect. |
| | `skills/legion-retro/SKILL.md` | `forward-merged-task-unmet.txt` | The sentence that sends an unmet requirement to `report_defect`. |
| `forward-take-back.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-take-back-release.txt` | The child-release instruction to ask the merger to take the accepted ancestor back. |
| | `packages/daemon/internal/prompts/go/architect-common.md` | `forward-take-back-notice.txt` | The `child-status` notice instructions that tell the architect to ask the merger to take the accepted ancestor back. |

`forward-merged-task.patch` is the output of:

```bash
git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ \
  79f0a8044a10 5e1dcb7d -- packages/daemon/internal/workflow/effects.go
```

The patch leaves `retro.go` as the head has it: `findingsClause` and the constants the head's
tests read stay, so the label tree's test binaries build, and `task` again writes the base's
clause through `findingsClause`. It leaves `retroAfterCloseTask` and the text it produces
unchanged. The closed-issue control leaves the daemon task intact too.

## `owner-walk-D.patch` (`controls/owner-walk-D.txt`, `controls/owner-walk-D-strict.txt`)

#4902's own change of `packages/daemon/internal/prompts/go/architect-common.md`: the paragraph
that names the read of earlier plans (`dispatch plans`), and its blank line. Form D takes it out
with `unpatch`, so D's tree is the head with the owner's prompt part as it was before #4902.

- #4902's head: `6b0ece5c101b1d63bec807f90417a6c75bb0870f` (`refs/pull/4902/head`), as
  `gh pr view 4902 --json headRefOid` answered at 2026-11-24T11:58Z.
- `main` when read: `d27405712c7c60b164c7d3ecf55f44eaae3f6d2f`. The merge base of the two:
  `42b2ad4d174079f859a20e945ed75e42b109b874`.
- The command, in a checkout that holds both commits:

  ```bash
  git fetch origin main refs/pull/4902/head
  git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ \
    "$(git merge-base origin/main 6b0ece5c101b1d63bec807f90417a6c75bb0870f)" \
    6b0ece5c101b1d63bec807f90417a6c75bb0870f \
    -- packages/daemon/internal/prompts/go/architect-common.md
  ```

- `git apply --numstat` of the patch reads `2 0`, the same as `git diff --numstat` of the two
  commits. Its sha256 is `402486ac9f917acfb3d586a9c829502e6460d31c5b6fae27172ff9e29d66bf58`.
- `git apply --cached -R --check` of the patch passes on an index of #4902's head, and fails on an
  index of `main` (`patch does not apply`), which holds no such paragraph.

The rig holds the patch against the label's own commit when it builds D's tree (scored-job.sh runs
`rig.sh unpatch-holds` on it): D differs from that commit in #4902's lines alone.

## #4902's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at #4902's head
`6b0ece5c101b1d63bec807f90417a6c75bb0870f`, byte for byte: their blobs there are
`f77cd71515fd18717867424b23ab9994cd725504` and `15df444d14aa31cdfc192f83a047fc93164550d7`, and
their sha256 are `f3326fd35d71d2653b68c7c8ebb84dc06e4d0854506578db7989874b4a615c92` and
`d8b2e5e0ef4eb9930dd263f8512ab9297b3145c37ae760e08ec3417d16d4c93a`. They are the only files the
three control manifests change, and no manifest names a commit (no `file` or `reverse` line), so
rig.test.ts's rows of the manifests ("the owner-walk manifests apply to #4902's head's two files,
committed as fixtures", and the D row after it) build a repository of one commit from them and
hold each to its blob: the rows read no network and no ref that moves. The command, in a checkout
that holds the commit:

```bash
git archive --format=tar 6b0ece5c101b1d63bec807f90417a6c75bb0870f \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The owner-walk drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline. Where a text
starts with one or two newlines, those are the end of the line before it and the blank line after
the paragraph above it, so the file keeps one blank line between the paragraphs that stay. Each
text was read with `git show <commit>:<path>` and occurs once in its file at #4902's head
`6b0ece5c101b1d63bec807f90417a6c75bb0870f`.

| Drop text | Its file | What it takes out | Count at #4902's head | Count at `main` `d27405712c7c` |
| --- | --- | --- | --- | --- |
| `owner-walk-E-choice-paragraph.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "For each step, decide whether a fresh agent works it or the agent of an earlier step, …" (line 6) | 1 | 1 |
| `owner-walk-E-choice-sentence.txt` | `skills/legion-architect/references/plan.md` | the sentence "For each step, a fresh agent or the agent of an earlier step, and why." of the task block's example (line 18) | 1 | 1 |

E took out a third text until the skills trim (#5564): the bullet of `plan.md` that said this
release cannot carry out the choice of a fresh or an earlier agent, "write the choice all the same"
(lines 25-26 at #4902's head). The trim deletes that bullet, so a drop of it occurs 0 times at any
label that carries the trim, and the Job stops building E's tree. Its drop is gone, and nothing
replaces it: at #5564's head `e42a6ceaf799`, `git grep -i -E 'fresh agent|agent of an earlier|fresh
or an earlier|earlier agent'` over `packages/daemon/internal/prompts`, `skills`,
`packages/pi-legion/src` and `packages/pi-shared/src` finds the two texts E drops and no other. At a
label without the trim, E's tree keeps the bullet. No unit test holds E to the texts a label of this
checkout carries: a change that deletes one of E's two texts stops the Job's build of E's tree,
since `label_tree` refuses a drop it finds other than once.

| Drop text | Its file | What it takes out | Count at #4902's head | Count at `main` `d27405712c7c` |
| --- | --- | --- | --- | --- |
| `owner-walk-D-strict-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans` and ask for its read (lines 77-79) | 1 | 0 |

D strict removes `plan.md:77-79` at the pinned #4902 head, so it does not apply to the older main
version. The manifests leave the Dispatch CLI's `plans` help unchanged. `../pr-4902-head/README.md`
names what else must change with these lines.
