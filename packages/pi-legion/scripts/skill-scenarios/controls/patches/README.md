# Committed patches, drop texts and replacement texts

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`, `unpatch`, `drop`, `replace`;
see `scored-runs-contracts.ts`, `parseManifest`).
A path in a manifest is relative to the label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

## `owner-walk-D.patch` (`controls/owner-walk-D.txt`)

- The change's head: the merge of approved head `e5f2c713310099832fbf73e2d2c3c138c355491b`
  with `force-march/int-base` `06e38f48d289f54730819c0196fb348452cb72db` (`<head>` below).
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
  commits. The sha256 here is that of the committed patch:
  `0287ab2ec3739900ec0628a23b984d60e224ea94965840786bfccc3cd480f1fe`.

## `separate-pod.patch` (`controls/separate-pod.txt`)

The change of `packages/daemon/internal/prompts/go/architect-common.md` and
`packages/daemon/internal/prompts/go/worker-common.md` from `5dfd9cdbb0a^`, the commit before
the `SEPARATE-POD` line was added to both, to `main` when read.

- The commit that added the line: `5dfd9cdbb0a745990017b4fe0894cf4ae368032b`; its parent:
  `54b78b717b125eea4baecd7876105187d706df1c`.
- `main` when read: `ce5e30e7989318c62570aae89e738927e355656e`.
- The command, in a checkout that holds both commits (the parent and `main`; the commit that added
  the line itself need not be there):
  ```bash
  git diff --no-color --no-ext-diff --full-index --src-prefix=a/ --dst-prefix=b/ \
    54b78b717b125eea4baecd7876105187d706df1c ce5e30e7989318c62570aae89e738927e355656e \
    -- packages/daemon/internal/prompts/go/architect-common.md \
    packages/daemon/internal/prompts/go/worker-common.md
  ```
- `git apply --numstat` of the patch reads `107 28` for `architect-common.md` and `56 16` for
  `worker-common.md`. Its sha256 is
  `940743c74363dd8a4e9137e3972afb6ac7ddb3efae5a04b9fd04f67065adeb8e`.
- The two files at `main` when read, copied to `controls/separate-pod-head/`: blobs
  `f3b2b94ed06c8fb0449da435474c4353c8315c22` and `c45f5de43dceabc5b12fc3b67e646a52e208e69a`, sha256
  `48f46e49059e7dd57af9c143e1d862c39abf7dfc67cd7ca9eb7876f4b999a02b` and
  `b9c797960049eda15aa738439defb9276bfdefef9e1b3584f537792ee252709f`.

## The change's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at the change's head, byte for byte: their blobs
there are `e4b46dcc805f302ffa842bad10e2aa20d2f59824` and `99757a9cb97969c68da51b7f2af444bffe1f0d0c`,
and their sha256 are `1fb2972732d9fef6c9a89c2867c35d21a9b81b8f91e0562495a1b661e68eff4a` and
`e3c124fa893f5fea2f9af4afeb617145a909f7a5acfb9496b0397a482cf3f9ec`.
The command, in a checkout that holds the commit:

```bash
git archive --format=tar <head> \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The owner-walk drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline. Each
text was read with `git show <commit>:<path>` and occurs once in its file at the change's head.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-E-choice-paragraph.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "For every step of every task, your own `acceptance:owner` step included, write in the task's text which agent works it, and why. …" (line 10) | E | 1 | 0 |
| `owner-walk-E-choice-sentence.txt` | `skills/legion-architect/references/plan.md` | the sentences "For every step, `acceptance:owner` included where the task has it, the agent the work needs …" and "Where this release cannot start that agent, …" of the task block's example (lines 18-25) | E | 1 | 0 |

E drops no third text: the skills trim deletes the bullet of `plan.md` that says this
release cannot carry out the choice of a fresh or an earlier agent, "write the choice all the same"
(lines 40-41 at the head), so a drop of it would occur 0 times at a label that carries the trim,
and the Job would stop building E's tree.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans --project` and ask for its read (lines 95-97) | every form: A, B and C (`owner-walk-head.txt`), D and E | 1 | 0 |

## The owner-cases arms of v-guidance-walk (`controls/owner-cases-D.txt`, `controls/owner-cases-E.txt`)

Each arm takes out of the owner's role text, `packages/daemon/internal/prompts/roles/architect.md`, the text that carries its behavior.
The texts were read from that file at `272ec58d6f96345379f8cdc5a35b949fe5891cc8`; each occurs once there, and each line number is the text's line there.

| Drop text | Its file | What it takes out | Arms that take it | Count |
| --- | --- | --- | --- | --- |
| `owner-cases-D-lessons.txt` | `packages/daemon/internal/prompts/roles/architect.md` | the bullet "**Earlier plans.** Read how similar issues' plans in the project went (`dispatch plans`) before choosing tasks, …" (line 42), the read of earlier plans | D | 1 |
| `owner-cases-E-agent-choice.txt` | `packages/daemon/internal/prompts/roles/architect.md` | the sentences of the "**Staffing.**" bullet from "Choose agents for what they must know." to "Give independent tasks different agents when they should overlap." (line 45), the choice of an agent for each task and its reason in the task's text | E | 1 |
| `owner-cases-E-own-acceptance.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "Give acceptance yourself as a separate task." of "**Independent evidence.**" (line 50), the agent of the acceptance task | E | 1 |
| `owner-cases-E-plan-field.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "Leave `agent` unset for a fresh agent, or name the reusable agent." of "**Plans that Legion runs.**" (line 75), the plan field that gives a step a fresh or an earlier agent | E | 1 |

E keeps "Assign each test or review task that attests work to an agent who wrote none of that work." (line 50).
It says which agent must not attest a piece of work, not whether a step goes to a fresh agent or to the agent of an earlier step.

## `forward-delivery-guidance.patch` (`controls/forward-delivery-baseline.txt`)

The guidance of #20692 (`b119852f3d1b20ff58754013af40bbb82cfbaab7`, parent `b765f3f3a15ea4b66c07ff5039f0310e7a521856`): checks and acceptance stand after a base merge that Dispatch's conflict worker classifies, and a retrospective's findings reach their architect.
The baseline takes it out of `.legion/roles/merger.md`, `roles/implementer.md`, `roles/merger.md`, `roles/reviewer.md`, `roles/tester.md` and `skills/legion-retro/SKILL.md`.

- The baseline files: each file at `272ec58d6f96345379f8cdc5a35b949fe5891cc8` with the change `b765f3f3..b119852f` of that file reversed (`git merge-file <head file> <b119852f file> <b765f3f3 file>`).
  Each conflict takes the text before #20692 where #20692 wrote it, and keeps the later text that #20692 did not write:
  the train lines that #20680 added to the base-merge bullet of `.legion/roles/merger.md`, and its rewrite of that file's train section, which holds none of the guidance;
  the later pair of `task_by_command` lines of `roles/merger.md`'s “Notify the architect” bullet;
  the later “Returned work” bullet of `roles/implementer.md`, next to the retro bullet that #20692 split;
  the later “Evidence.” step of `roles/tester.md` and its sub-line;
  and `roles/reviewer.md`'s later heading of the base-merge bullet, whose body is #20692's own text, so the whole bullet takes the text before #20692.
- The baseline's `roles/reviewer.md` keeps the head's reviewer vocabulary (INFRA-4192). Its base-merge bullet has the head's heading, and it says “a failing review, with the event your submission instructions give for it” for `REQUEST_CHANGES`, “the earlier passing review” and “the reviewed changes” for the earlier approval, “GitHub still counts the earlier passing review” for `reviewDecision` `APPROVED`, “Post no new passing review” for “Do not post a new `APPROVE`”, and “a fresh review” for “a fresh approval”.
  Outside the Dispatch spec and plan approval sentences, the baseline's reviewer text holds no form of “approve”, no “request changes” and no “changes requested” (INFRA-4192's rule, checked by reading since INFRA-6331 R8 removed the test that compared those words).
- The patch is `git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ --abbrev=13 <baseline tree> 272ec58d6f96345379f8cdc5a35b949fe5891cc8` over the six files, so `unpatch` at that commit gives the baseline.
- `git apply --numstat` reads `4 6`, `4 1`, `43 6`, `13 5`, `4 1` and `36 17`, in the order of the files above.

## The forward-accept drop texts (`controls/forward-accept-return.txt`)

Each text was read with `git show 272ec58d6f96345379f8cdc5a35b949fe5891cc8:<path>` and occurs once in its file there; each line number is the text's line there.
A drop in a Go or TypeScript file starts and ends inside string literals, so the file still parses and the format arguments still match.
`label-texts.sh` builds the label tree's daemon test binaries, so the control's daemon composes its notices without the dropped texts.

| Drop text | Its file | What it takes out | Line |
| --- | --- | --- | --- |
| `forward-accept-news-prompt.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "When an approved change makes the work under acceptance wrong, name the approved version and the affected task in your return." | 15 |
| `forward-accept-shortfall.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "Send work that falls short of the approved spec back for correction." | 17 |
| `forward-accept-missing-evidence.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "Missing evidence alone does not return work." of "**Acceptance.**" | 66 |
| `forward-accept-faulty-resolution.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "Return a faulty resolution for repair." of "**Acceptance.**" | 66 |
| `forward-accept-goal-return.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "If a requirement is unmet, name the unmerged task that needs repair and the requirement it missed." of "**Acceptance.**" | 66 |
| `forward-accept-implementer-fix.txt` | `packages/daemon/internal/prompts/roles/architect.md` | "If no required check covers it, have the implementer fix the failure." | 67 |
| `forward-accept-last-round.txt` | `packages/daemon/internal/prompts/roles/architect.md` | the first five sentences of "**Parent acceptance.**", on missing evidence for the combined work | 68 |
| `forward-accept-owner-rule.txt` | `packages/daemon/internal/prompts/roles/architect.md` | the "**Failing acceptance.**" bullet, its `task_by_command: yes` line | 86 |
| `forward-accept-catch-up-notice.txt`, `forward-accept-settlement-task.txt` | `packages/daemon/internal/workflow/catch_up.go` | the catch-up's " (read the evidence, then sign_off or request_backward_move)" and ", which no worker gives" | 384 |
| `forward-accept-news-task.txt`, `forward-accept-news-summary.txt`, `forward-accept-news-summary-arg.txt` | `packages/daemon/internal/workflow/design_news.go` | the answer in `accepting` of the design-news task and summary, `sign_off` or a backward move | 164-165, 299 |
| `forward-accept-ordered-notice.txt` | `packages/daemon/internal/workflow/effects_tasks.go` | the last string of `ownerAcceptanceGuidance`, the owner's acceptance notice: "If a requirement is unmet, use `request_backward_move`. Give the approved version and requirement." | 360-361 |
| `forward-accept-tool-signoff.txt` | `packages/pi-legion/src/tools.ts` | the tool's "Follow the architect's acceptance procedure if evidence is missing. … Missing evidence alone needs no backward move." | 762-763 |
| `forward-accept-tool-move.txt` | `packages/pi-shared/src/legion-phase-ops.ts` | the backward move's sentences on moving a task from `accepting` | 424-427 |
