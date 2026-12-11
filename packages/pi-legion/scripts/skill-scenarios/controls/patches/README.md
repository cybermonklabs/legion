# Committed patches, drop texts and replacement texts

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`, `unpatch`, `drop`, `replace`;
see `scored-runs-contracts.ts`, `parseManifest`).
This file names the commits each committed patch and each drop text was read from.
A path in a manifest is relative to the label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

## `owner-walk-D.patch` (`controls/owner-walk-D.txt`)

The plan guidance change's whole change of
`packages/daemon/internal/prompts/go/architect-common.md`, from the base to the change's head: the
paragraph that names the read of earlier plans (`dispatch plans`) and its blank line, and the
owner's paragraph on the choice of an agent, which the change wrote in place of the base's.
Form D takes it out with `unpatch`, so D's tree is the head with the base's `architect-common.md`: the
owner's prompt part as it was before the change, as `v-guidance-judge` and `v-guidance-walk` say.
It names no read of earlier plans, and it holds the base's paragraph on the choice of an agent.

The pull request of branch `legion/INFRA-4115` carries the change.
The patch and the fixtures below record its port onto the integration base:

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

- `git apply --numstat` of the patch reads `3 1`, the same as `git diff --numstat` of the two commits.
  Its `index` line names the base and head blobs, abbreviated as `b89f9d0bc45` and `e4b46dcc805`.
  Git can lengthen these ids if another checkout holds more objects, so that checkout can give other bytes.
  The sha256 here is that of the committed patch:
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
on them): D's tree differs from A's in the lines of D's patch alone.
Its numstat against A's is the patch's own reversed, and putting the patch back on D's staged tree in a scratch index gives A's tree exactly.
Both take out the plans-read lines below, so D's tree differs from its commit in those lines too.

## `separate-pod.patch` (`controls/separate-pod.txt`)

The change of `packages/daemon/internal/prompts/go/architect-common.md` and
`packages/daemon/internal/prompts/go/worker-common.md` from `5dfd9cdbb0a^`, the commit before
the `SEPARATE-POD` line was added to both, to `main` when read.
separate-pod's control takes it out with `unpatch`, so its tree is the head with those two prompt parts as `main` had them at
`5dfd9cdbb0a^`, and every other text the head's.
The reverse of the change of `5dfd9cdbb0a` does not apply at `main`'s head, since later pull requests changed both files.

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

- `git apply --numstat` of the patch reads `107 28` for `architect-common.md` and `56 16` for `worker-common.md`.
  `--full-index` writes each blob's whole id on the patch's `index` lines, so
  the command gives the same bytes in any checkout; without it, git shortens those ids to a length
  that grows with the number of objects the checkout holds.
  Its sha256 is `940743c74363dd8a4e9137e3972afb6ac7ddb3efae5a04b9fd04f67065adeb8e`.

- The two files at `5dfd9cdbb0a^`: blobs `7f86d9fa1043c093ccfae515f0251478c2757401` and
  `bb96747f39007e898faabc6e8082b0abb800bb87`, sha256
  `00494136d1aa42bd95eafb3dcfb904e45702b920a4ffab8c0c15d2ea128761e4` and
  `7468c3dd5e65004a819af049c297c2cd26e0fb6fc67e3fdc67183c30a0e0370f`.
  `git apply -R --check` of the patch on the two files at `main` passes; `git apply -R` gives these bytes:
  `git hash-object` of each result names the blob above, and `sha256sum` prints the sha256 above.

- The two files at `main` when read, copied to `controls/separate-pod-head/`: blobs
  `f3b2b94ed06c8fb0449da435474c4353c8315c22` and `c45f5de43dceabc5b12fc3b67e646a52e208e69a`, sha256
  `48f46e49059e7dd57af9c143e1d862c39abf7dfc67cd7ca9eb7876f4b999a02b` and
  `b9c797960049eda15aa738439defb9276bfdefef9e1b3584f537792ee252709f`.

The rig holds the patch against the label's own commit when it builds the control's tree
(scored-job.sh runs `rig.sh unpatch-holds` on it): the tree differs from that commit in the patch's lines alone.
A change of either file on `main` after `ce5e30e79893` stops that tree until the patch is made again (`../separate-pod-head/README.md`).

## The change's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at the change's head, byte for byte: their blobs
there are `e4b46dcc805f302ffa842bad10e2aa20d2f59824` and `99757a9cb97969c68da51b7f2af444bffe1f0d0c`,
and their sha256 are `1fb2972732d9fef6c9a89c2867c35d21a9b81b8f91e0562495a1b661e68eff4a` and
`e3c124fa893f5fea2f9af4afeb617145a909f7a5acfb9496b0397a482cf3f9ec`.
They are the only files the five captured manifests (`owner-walk-head.txt`, `owner-walk-D.txt`, `owner-walk-E.txt`,
`owner-cases-D.txt` and `pr-4902-head/owner-cases-E.txt`) change, and no manifest names a commit (no `file` or `reverse` line), so
rig.test.ts's rows of the manifests ("the owner-walk and owner-cases manifests apply to the
captured guidance files, committed as fixtures", and "D's tree differs from form A's tree in the
patch's lines alone, using the captured guidance files") build a repository of one commit from
them and hold each to its blob (`PR_4902_FILES`): the rows read no network and no ref that moves.
The command, in a checkout that holds the commit:

```bash
git archive --format=tar <head> \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The owner-walk drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline.
Where a text starts with one or two newlines, those are the end of the line before it and the blank line after
the paragraph above it, so the file keeps one blank line between the paragraphs that stay.
Each text was read with `git show <commit>:<path>` and occurs once in its file at the change's head.
Each count below was read there and at the integration base `06e38f48d289f54730819c0196fb348452cb72db`,
and each line number is the text's line at the head.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-E-choice-paragraph.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "For every step of every task, your own `acceptance:owner` step included, write in the task's text which agent works it, and why. …" (line 10) | E | 1 | 0 |
| `owner-walk-E-choice-sentence.txt` | `skills/legion-architect/references/plan.md` | the sentences "For every step, `acceptance:owner` included where the task has it, the agent the work needs …" and "Where this release cannot start that agent, …" of the task block's example (lines 18-25) | E | 1 | 0 |

E drops no third text: the skills trim deletes the bullet of `plan.md` that says this
release cannot carry out the choice of a fresh or an earlier agent, "write the choice all the same"
(lines 40-41 at the head), so a drop of it would occur 0 times at a label that carries the trim,
and the Job would stop building E's tree.
At the change's head,
`git grep -n -i -E 'fresh agent|agent of an earlier|fresh or an earlier|earlier agent'` over
`packages/daemon/internal/prompts`, `skills`, `packages/pi-legion/src` and `packages/pi-shared/src`
finds five lines, of `architect-common.md` and of three files in `skills/legion-architect/references/`:

- `architect-common.md:10`, the paragraph E drops ("For each other step, that agent is a fresh
  agent, or the agent of an earlier step that you name, …").

- `plan.md:20`, a line of the task block's sentences E drops ("fresh agent, or the agent of a
  named earlier step of this or an earlier issue)").

- `plan.md:41`, the second line of the bullet that starts "This release gives each role one agent
  for each issue" and says "write the choice all the same", the bullet the trim deletes.
  E keeps it: `../owner-walk-E.txt` says E is the control with every choice text taken out only at a label
  that carries the trim, and a run of E at a label without it measures an owner that was still asked.

- `wake-routing-steps.md:7` and `wake-routing.md:22`, which name the fresh agent that runs a role
  after `session-lost` or `session-forgotten`.
  E keeps them too.

`pr-4902-head/owner-cases-E.txt`, the captured owner-cases arm (E) below, takes E's two texts too.
A change that deletes one stops that captured arm's construction: `label_tree` refuses a drop it finds other than once.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans --project` and ask for its read (lines 95-97) | every form: A, B and C (`owner-walk-head.txt`), D and E | 1 | 0 |

Every form takes `plan.md:95-97` out, so the architect skill an owner loads names the read of
earlier plans in no form, and only the owner's prompt part can name it: D, whose prompt part names
no such read, is then a control of that part alone.
The lines are three the change wrote in place of two of the base's, so the text occurs 0 times at the base, and no form's tree builds there.
The manifests leave the Dispatch CLI's `plans` help unchanged.
`../pr-4902-head/README.md` names what else must change with these lines.

## The captured owner-cases arms of v-guidance-walk

`v-guidance-walk` runs its arms at the head of branch `legion/INFRA-4115`, and two of them take a manifest.
(D) is (H), that head's owner prompt with a deployment guidance file, "with the sentence of the owner's prompt part that names the read of earlier plans taken out, and with each heading and sentence of the skill's copy of skills/legion-architect/references/plan.md that names dispatch plans or the read of how finished plans went taken out".
(E) is (N), (H) with no guidance, "with the owner's sentences on the choice of an agent taken out".
(H) and (N) take no manifest.

The captured recipes are `controls/owner-cases-D.txt` and
`controls/pr-4902-head/owner-cases-E.txt`.
The latter is the former `controls/owner-cases-E.txt`, byte for byte.
The live recipe of arm (E) is separate, as “Live owner-cases arm (E)” below says.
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

This checkout holds neither of the two files, and no row of rig.test.ts reads them.
A change of either that breaks a drop makes `rig.sh label-tree` refuse that arm's tree when a run of `v-guidance-walk` builds it, since `label_tree` refuses a drop it finds other than once.
rig.test.ts's label_tree rows hold the `drop` verb on planted text, among them several drop lines of one file applied in order, and build both arms' manifests on the copies in `controls/pr-4902-head/`; the scored runs of `v-guidance-walk` and `v-guidance-judge` show what each arm's tree tells the owner.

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

## Canonical forward controls

The independent canonical recipes were cut at `3102a8050c1bd38a4b9c5a3e0c3247964d26f39a`.
They include the staged retro-report description below and the companion prompt and site-report corrections.
The three dependent recipes below use the integrated source and corrected live proof recorded under “Dependent recipe provenance”.
Each manifest uses the existing `patch` operation.
Each patch runs from the canonical source to its control, not in reverse.
`rig.sh label-tree` records every input's hash and removes the tree when an operation fails.
No recipe selects a commit by its subject.
`scored-job.sh` takes each forward control label's manifest from `controls/forward-<name>.txt`, where `<name>` is the label without `ctl-`.
It finds no commit by its subject: a squash merge leaves none of a pull request's own commits on `main`.
An absent manifest makes `scored-job.sh` print `UNKNOWN: <label> at <commit>: no committed manifest controls/forward-<name>.txt` and exit 3 before it builds a tree.
A manifest line that does not apply makes `rig.sh label-tree` fail, and `scored-job.sh` reports `UNKNOWN` and exits 3.
Either way it profiles and launches no agent.
An empty manifest, a no-op patch or a partial recipe is not a replacement control.
A successful construction is usable only when it removes the corresponding rule from the label's actual instructions.

The original control inputs are from source `45b6f17be5c444d02a2967b490e3e687057e715c`.
Their earlier reference commits are `a91e82f0f401`, `200d994019b1` and `60db419008bc`.
The live recipes retain their controlled rules, not retired prompt or skill paths.
The rule suppliers are the rebuilt layout in #7574, the consolidated canonical port, and retained repository guidance from main.
The testing rule page is present through text commit `41bf021529b42e814758433e8cfc22d3a4b20cdd`; #6110 also supplies that documentation when integrated.

Paths below abbreviate `packages/daemon/internal/prompts/roles/` as `roles/`,
`skills/legion-pr-state/references/` as `pr-state/`, and
`skills/legion-plan-review/references/` as `plan-review/`.
Patch names are under `controls/patches/`.
Each entry names the manifest under `controls/`, without its `forward-` prefix.

### Canonical rule map

#### `forward-only.txt`

Rule supplier: #7574's merger reporting and bounded returns, retro no-return/no-wait and no-phase rules;
the canonical port's no-deferral and stale-news rules; #6110's producers and site copies.

Canonical copies and operation: `forward-merged-route.patch`, then `forward-forward-only.patch`: all broad rows below.
Ordinary merged and beside-merge tasks select the root findings clause.
Closed/stacked builders, approvals, owner acceptance, thread handling and stacked-base restrictions stay.

#### `main-texts.txt`

Rule supplier: The semantic union of the forward-only, thread and stacked rows.

Canonical copies and operation: The same first two patches, then `forward-main-texts.patch`, then the existing `forward-stacked.patch`.
The third patch is the thread cut recut against the broad patch's output, not a second application of `forward-thread.patch`.
Decline-only qualification, declined IDs/reasons and unconcluded runs stay.
This is not a first-parent snapshot.

#### `merged-task.txt`

Rule supplier: #7574's unmet-requirement and missing-pass reporting, the canonical port's stale-news reporting,
and #6110's already-merged task producers.

Canonical copies and operation: `forward-merged-route.patch`, then `forward-merged-task.patch`: W14 only.
The task's direct-root route replaces these three categories for an open retro whose PR already merged.
The ordinary beside-merge task, including the link-held-close path, keeps report-first and the closed-during-run fallback.
Other defect and thread reporting, no-return/no-hold, merger and stacked-base rules stay.

#### `thread.txt`

Rule supplier: #7574's needed-fix classification, retained from main; the canonical port's reporting, reply and resolution.

Canonical copies and operation: `forward-thread.patch`: `skills/legion-retro/SKILL.md` step 3
and its `references/report-defects.md` list and reply step.
Declined threads, failed CI checks and unconcluded runs stay.

#### `owner.txt`

Rule supplier: #7574's no-answer notice and later-request rule; the canonical port's withdrawal restriction.

Canonical copies and operation: `forward-owner.patch`: `roles/architect.md`, `roles/architect-child.md`, `roles/core/common.md`,
and the `withdraw_defect` description in `packages/pi-legion/src/tools.ts`.
General spec approval, the distinct root-finding route and refusal enforcement stay.

#### `stacked.txt`

Rule supplier: The canonical port's merger prohibition; #7574's acceptance wait.

Canonical copies and operation: `forward-stacked.patch`: `pr-state/stacked-base.md`, reached from the merger, architect and shared skill,
and the site's `legion/concepts.md` identification, prohibition and wait copy.
The reference's antecedentless “Any other base” sentence is cut too.
The site's ordinary-base policy, prerequisite-diff reading and conditional base-merge triggers stay.

#### `lane.txt`

Rule supplier: #7574's required-job label and no-pass rules; the canonical port's shared pointer; retained repository label instructions.

Canonical copies and operation: `forward-lane.patch`: `roles/core/common.md`, `roles/implementer.md`, `skills/legion-retro/SKILL.md`,
and local `.legion/roles/{implementer,planner,reviewer}.md`.
`forward-lane-docs.patch`: `CONTRIBUTING.md`, `.github/ci-notes/{ci,ci-job-daemon-go}.md`,
the cleanup-detector and browser-cost pages reached through `docs/testing.md`, and `docs/solutions/github/join-a-job-to-the-ci-router.md`.
CI routing, no-manual-dispatch, fast/slow placement, no-label-runs-all facts,
the architect repository role's factual routing and the reviewer's duplicate-test finding stay.

#### `word-tests.txt`

Rule supplier: #7574's rejection rules; the canonical port's delete-not-repin and program-name rules and rule page;
retained repository-role prohibitions.

Canonical copies and operation: `forward-word-tests.patch`: the three `roles/core/` craft files,
the rejection sentence in `roles/architect.md` and `roles/planner.md`, `packages/pi-legion/agents/spec-reviewer.md`, `docs/testing.md`,
its linked word-test page, and local `.legion/roles/{implementer,reviewer,tester}.md`.
The rule page is deleted.
Composed-size/ceiling rules remain under `Prompt size`.
Behaviour tests, unrelated circular-test findings, duplicate-test rules and CI-cost rules stay.

#### `accept-return.txt`

Rule supplier: #7574's acceptance returns and main's generated instructions; the canonical port's parent/owner references.

Canonical copies and operation: `forward-accept-return.patch`: `roles/architect.md`, `plan-review/owner-steps.md`,
`plan-review/task-lifecycle.md`, `pr-state/parent-evidence.md`, `pr-state/merge-the-base.md`, `pr-state/fix-work.md`,
the shared/tool descriptions, `workflow/catch_up.go`, `workflow/design_news.go`, `workflow/wake.go`,
and the site's `legion/concepts.md` acceptance table, owner applicability of stale-worker returns and before-last-step owner return.
`forward-accept-return-protocol.patch`: `pr-state/step-protocol.md` and `workflow/defects.go`'s refusal instruction.
Shared return rules retain their non-owner-acceptance scope.
Missing-record repair, unaffected-base exceptions, independent evidence and refusal decisions stay.

#### `retro-closed.txt`

Rule supplier: #7574's after-close work and main's completion descriptions; the canonical port's refusal exception and recovery references.

Canonical copies and operation: `forward-retro-closed.patch`: `roles/implementer.md`, `skills/legion-retro/SKILL.md`,
its defects reference, and only the after-close root route in the site's `legion/concepts.md`.
`forward-retro-closed-shared.patch`: tool descriptions, `plan-review/owner-steps.md`,
`pr-state/agent-recovery.md` and `pr-state/owner-recovery.md`.
The separate merge-into-another-issue route and the daemon's after-close task stay.

#### `take-back.txt`

Rule supplier: The canonical port's architect remedy and references; main's release-refusal instruction.

Canonical copies and operation: `forward-take-back.patch`: `packages/pi-legion/src/tools.ts`, `plan-review/task-lifecycle.md`,
`pr-state/fix-work.md`, and the site's `legion/concepts.md` ask to the merger.
`forward-take-back-refusal.patch`: instruction strings and their format arguments in `api/architect.go`.
Its normal and held-other-reason replacements state only that no new work starts beneath the accepted head, retaining the held-state fact.
Child-release refusal, task-stop recovery, later release, fix holds and the merger's other return rules stay.

#### `return-names.txt`

Rule supplier: The canonical port.

Canonical copies and operation: `forward-return-names.patch`: `Its reason names that cause and every adjacent defect.` in `roles/merger.md`
and the corresponding naming clause in the site's `legion/concepts.md`.
Every return cause and both no-`report_defect` rules stay.

### Shared control boundaries

The site copies above are in `docs/site/src/content/docs/legion/concepts.md`.
Their cuts exist only in the control patches, not in the site's source.
The companion source correction there states that `report_defect` records a defect, starts no change and moves no phase; the issue's next change carries it.
The retro's done criteria and comment step also retain failed CI checks as comment material, even when no learning or thread needs a comment.

Local repository-role copies are cut so a read of the label tree cannot restore the controlled rule.
Daemon `repositoryRoles` loads `.legion/roles/<role>.md` from the repository's recorded default branch, at its resolved commit, not from the issue branch or necessarily from a label tree.
Its fallback can supply the last good response from that external source.
The final all-copy reading must bind the actual default-branch or captured-response text supplied to each controlled run.
A local patch alone makes no claim about that externally loaded text.
The architect repository role's factual lane-routing statement and `skills/legion-retro/references/report-defects.md`'s held-back-job naming exception are not label-use instructions and remain.

Construction alone is neither a scored control result nor proof of final label selection.
The integrated head still needs every control and an independent equivalent-cut reading.
No real-agent cell is released by these recipes.

Every hunk of a control patch ends with at least one context line unless its last removed line is the file's last line.
`git apply` refuses a hunk that ends in a removal with no following context, naming the file and the hunk's line, and the label tree then stops with `UNKNOWN`.

### Dependent recipe provenance

The dependent patches are authored feature-to-control against integration source `ebadd9e076561be6a519f7cc54dfa78f69e781c6`, tree `44d0457700f6da717f7d71b07cbb164537d4b1c7`, plus the live-proof observations below.
That source includes layout merge `09535931`, tool merge `8eed6e23` and their reconciliation.
They use only the existing ordered `patch` operation and committed `forward-<name>.txt` selector.
The source controls at `45b6f17be5c444d02a2967b490e3e687057e715c` were control-to-feature inputs used with `unpatch`.
Their bytes and retired paths are not live recipes here.

**Approval procedure.**
Neither original broad patch has an `outbox.go` hunk.
Its independent conflict-resolution approval procedure is unchanged context, not a controlled rule,
so every control keeps `record.MergedHeadApproval` and every caller unchanged.
No patch restores `Ask no new review`.
`MergeForwardMessage.Message`'s ask and landed-merger arms, and `startReport`'s merged-forward merger arm, still use that helper.
The loaded `merge-the-base.md` retains clean-merge and independent exact-head approval, the reader's independence and repository-required reviews.

**Live-proof observations.**
`retroLive.mergedEarly` requires the report-first instruction immediately followed by the complete `DEFECT_ISSUE_CLOSED` fallback with the correct root topic.
It also requires sibling-pending, rejects the direct-root findings clause and any root topic outside that fallback, and retains the not-closed assertion.
The proof remains an independent surface observer and imports no production clause helper.
Every step, rating, completion, close and no-second-retro observation stays.
The script's matching comments and the proof document describe those observations.
`forward-merged-route.patch` is cut against this feature proof.
It adapts the same proof to require the selected direct-root route and sibling-pending, reject `report_defect`, and retain every other observation.

The feature proof inputs have these SHA-256 values:

| Path | SHA-256 |
| --- | --- |
| `packages/daemon/internal/daemon/retro_after_close_live_test.go` | `e9ff178c0fe2a6f527c022007162d40e8a8a9212a741458bebfe433c80f1f462` |
| `scripts/e2e/retro-after-close.sh` | `7a7babbe207ae7a0e559006f654699c2232d9e4aeb66ff1b0c1b063282043611` |
| `scripts/e2e/docs/retro-after-close.md` | `947f635a9f18e1bbc8a270a1d93a6549968f18a899cd5d40b34bf62b7269e766` |

The manifests name these exact inputs, in their recorded order:

| Input under `controls/` | SHA-256 |
| --- | --- |
| `forward-forward-only.txt` | `aa52319d221661ef5995c7a10cdc8833e4514d989f6df95e06e96fdd15c75bdc` |
| `forward-main-texts.txt` | `21c713c45dbd8bfa7093cf13b5be5e4a7ad0e14b48ba210a03af0018f3b9d5c7` |
| `forward-merged-task.txt` | `f24e619bcccbbb770f55f2cb8fb28910bd28ae516305c67ef12272666a2b2fef` |
| `patches/forward-merged-route.patch` | `1f2c84762c2947578ddadb6ff91a8967525a6ed36c050705371cdbe817d0803b` |
| `patches/forward-forward-only.patch` | `dd39f560492f1009b50d3f1b0fec4a0d291e695d753f4cd2c4625f1d4274a465` |
| `patches/forward-main-texts.patch` | `741aaa232f859c701897954779ec689529867f271e9abf30939428f7c2173a41` |
| `patches/forward-merged-task.patch` | `dac3991d4d50da166285b1af0aac13320c60856300ba1ede55091e6ca045e27c` |
| `patches/forward-stacked.patch` (unchanged) | `bc75a1242f082a9702b2008776f1a24190d24312b570620ec0f403bce0adbe32` |

### Dependent rule and retained-boundary map

The shared merged-route patch changes these producers and proof observations:

- `workflow/effects.go`, `startReport`

  Controlled rule or observation: An ordinary merged retro selects `findingsClause(topic)`, not `openFindingsClause(topic)`.
  Retained boundary: Common topic construction and errors, stacked routing, the merger's `MergedHeadApproval` call and all other phases stay.

- `workflow/retro.go`, `retroMergedTask`

  Controlled rule or observation: The parallel already-merged task selects the same root clause.
  Retained boundary: Signatures, common root-topic construction, sibling-pending, lifecycle sentences, ratings and completion stay.
  `retroAfterCloseTask`, `retroStackedMergeTask`, `plan.linkHolds` and `openFindingsClause(topic)` stay.

- `workflow/retro_task_test.go`

  Controlled rule or observation: The legacy merged-open task and ordinary-main row require the full root clause,
  pending siblings and the proper topic, and exclude the open clause.
  Retained boundary: Both tests, opening, steps, PR number, owning-topic exclusion, open-PR comparison and stacked rows stay.

- `workflow/retro_beside_merge_test.go`, `TestTheRetroOfAMergeMadeBeforeTheSignOffNamesNoMerger`

  Controlled rule or observation: The already-merged task requires the full root clause and excludes the open clause.
  Retained boundary: No merger, verifying/close terms, one retro and not-closed observations stay.
  Ordinary beside-merge observations are untouched by this shared patch.

- `packages/daemon/internal/daemon/retro_after_close_live_test.go`, `mergedEarly`

  Controlled rule or observation: Require the full direct-root findings clause with its correct topic and sibling-pending, and reject `report_defect`.
  Retained boundary: Every proof step, not-closed, rating, completion, status and no-second-retro observation stays.
  Minimal context excludes deployment comments.

- `scripts/e2e/docs/retro-after-close.md`

  Controlled rule or observation: Describe the selected root-route observation in the prose and `merged-early` row.
  Retained boundary: The actual moved proof, after-close observations and all steps stay.

- `scripts/e2e/retro-after-close.sh`

  Controlled rule or observation: Its opening and `merged-early` comments describe the root-route observation.
  Retained boundary: The proof command and driver stay.

Here `workflow/` abbreviates `packages/daemon/internal/workflow/`.
The broad patch adds these cuts for forward-only and main-texts:

- `roles/core/common.md`

  Cut: After-last-step reporting as no deferral.
  Retained boundary: Fix-now, no code owner and coordination rules.

- `roles/implementer.md`

  Cut: Retro returns no work and the ordinary-open reporting copy.
  Retained boundary: No code changes, canonical reference, after-close/stacked root route and pending siblings.

- `roles/architect.md`

  Cut: Only the retro no-return/no-hold sentence in the root-finding notice.
  Retained boundary: The root architect's decision, sibling-pending, separate `defect-reported` notice,
  owner acceptance and every other architect rule.

- `roles/merger.md`

  Cut: Unexplained-defect report/continue, no-phase/no-change prose and the exclusive conflict/check return limit,
  including its repeated `only` copies.
  The control restores the original fault-in-the-change return scope.
  Retained boundary: Base-required check comparison, valid-return adjacent-defect naming and no separate report,
  stale-design and architect-requested-ancestor routes, approvals and gates.

- `skills/legion-retro/SKILL.md`

  Cut: No-return/no-hold/no-defect-answer-wait, generic open reporting, report-based done criterion and the completion duplicate.
  Retained boundary: Read-only work, no commits/pushes/handoff/labels, after-close/stacked routes,
  pending siblings, bot threads, CI/read waits, failed-step handling, ratings and actual completion.

- `skills/legion-retro/references/report-defects.md`

  Cut: Generic open reporting and generic/unfixed-review, unmet-requirement,
  missing-pass/unit-suite-only and stale-approved-news categories; next-change/no-phase continuation.
  Retained boundary: The independent thread rule remains as bot-specific reporting, fields, IDs/replies/resolution.
  Closed/stacked root routing, sibling-pending, failed-CI exception, wording corrections, smaller findings and genuine refusals stay.

- `pr-state/merge-queue.md`

  Cut: Report any other finding after the last step.
  Retained boundary: Queued-conflict no-push/dequeue/enqueue/backward-move, retained-entry report/WAITING and removal procedure.

- `pr-state/merge-the-base.md`

  Cut: Retro finding returns no work.
  Retained boundary: Wording-only no-restart, return causes, needed integration,
  conditional merge triggers, deciding-worker evidence and approvals.

- `pr-state/fix-work.md`

  Cut: Retro no-return/no-repair-wait duplicate.
  Retained boundary: No retro job rerun, no new fix or pre-retro hold in retro/merging,
  ordinary merger failure procedure and staged fix enablement.

- `pr-state/no-pull-request.md`

  Cut: Retro report/no-return and missing-pass-as-defect copies.
  Retained boundary: Current refusals, enabled-only applicability, evidence, head and no-PR completion mechanics.

- `plan-review/owner-steps.md`

  Cut: Retro no-return/no-evidence-repair-wait duplicate.
  Retained boundary: No commits, owner responsibility, enabled-only execution, after-close assignment and completion mechanics.

- `plan-review/task-lifecycle.md`

  Cut: Retro returns no work.
  Retained boundary: Authorized accepted-ancestor take-back, later release, ownership, lifecycle and enablement.

- `packages/pi-shared/src/legion-phase-ops.ts`, `PHASE_OP_SENTENCES.reportDefect`

  Cut: After-last-step and next-change/continue instruction prose.
  Retained boundary: Every field, answer ID/state and `nextChange` field, validator, refusal, request and runtime route.
  Both tool hosts consume the same producer.

- `packages/pi-legion/src/tools.ts`, `register_plan` description

  Cut: Retro no-return/no-hold and unmet-report copy.
  Retained boundary: Registration, refusal and enablement rules, simultaneous start and legacy ordering.
  Its report-description consumer is unchanged.

- `workflow/retro.go`, `retroBesideMergeTask`

  Cut: Select the root clause for ordinary beside-merge retro, including the existing `plan.linkHolds` caller.
  Retained boundary: Common callee, signatures, root-topic errors, siblings, lifecycle and closed/stacked builders.

- `workflow/retro_beside_merge_test.go`, `assertMergerBesideTheRetro`

  Cut: Require the full root clause on the ordinary beside-merge task.
  Retained boundary: Ordering, one merger/retro, no phase, no retro wait, ratings and lifecycle observations.

- Site `concepts.md`

  Cut: Retro row, unmet overview, stale-news exception, bounded merger returns,
  after-last-step report/no-phase/no-return and category list, no-deferral copy and already-merged reporting route.
  Retained boundary: Acceptance returns, automatic failed-check next changes, failed-CI exception, sibling/wording routes,
  independent approvals, queued-conflict behavior, closed/stacked and next-change lifecycle.

- Site `troubleshooting.md`

  Cut: Restricted own-change merger return.
  Retained boundary: Base comparison and separate stale-design/ancestor routes.

- Site `walkthrough.md`

  Cut: Retro no-return/no-hold copy.
  Retained boundary: Parallel start and legacy ordering.

For main-texts, the recut thread patch removes the remaining needed-fix thread report, its bot example, report fields/answer instructions and reply/resolution.
It preserves the qualification “a thread that needs no fix”, declined node IDs/reasons and unconcluded runs with read times.
There is no antecedentless `Otherwise`.
Ordinary implementation thread handling stays.
The existing stacked patch removes only recorded-other-issue identification/prohibition/notice/wait and acceptance wait in `pr-state/stacked-base.md`, and the site's matching copy.
It includes the reference's antecedentless “Any other base” sentence.
Same-project/repository recorded matching defines that cut regardless of the other PR's state.
Ordinary project-owned non-default bases, prerequisite-relative diffs, needed-code integration, conditional base merges, GitHub-stack ordering and already-made stacked-merge lifecycle stay.

For merged-task, the narrow patch changes `roles/core/common.md`, `roles/implementer.md`, the retro skill and its defects reference, the shared report description, `tools.ts`'s registration description and the site's concepts copies.
It splits their applicability instead of deleting shared instructions.
Only unmet requirements, missing-pass/unit-suite-only checks and stale approved-design work on the already-merged task's direct-root route stop using `report_defect`.
Ordinary beside-merge tasks keep report-first, including `plan.linkHolds`, and only `DEFECT_ISSUE_CLOSED` forwards their report to the root.
Other defects and bot threads retain their reporting, IDs and resolution.
No-return/no-hold, genuine non-closed refusals, failed CI, pending siblings, closed/stacked routes, merger returns, owner notice/acceptance and all other control families remain.
The source helper still says the next change carries a reported defect and starts no change.
No recipe recreates `openMergedFindingsClause` or a no-topic signature.

### Expected changed paths

These are expected control-tree changes against the corrected feature source, not construction results.
They exclude recipe metadata and the feature proof correction itself.
`ctl-forward-only` changes exactly these 24 paths:

```text
docs/site/src/content/docs/legion/concepts.md
docs/site/src/content/docs/legion/troubleshooting.md
docs/site/src/content/docs/legion/walkthrough.md
packages/daemon/internal/daemon/retro_after_close_live_test.go
packages/daemon/internal/prompts/roles/architect.md
packages/daemon/internal/prompts/roles/core/common.md
packages/daemon/internal/prompts/roles/implementer.md
packages/daemon/internal/prompts/roles/merger.md
packages/daemon/internal/workflow/effects.go
packages/daemon/internal/workflow/retro.go
packages/daemon/internal/workflow/retro_beside_merge_test.go
packages/daemon/internal/workflow/retro_task_test.go
packages/pi-legion/src/tools.ts
packages/pi-shared/src/legion-phase-ops.ts
scripts/e2e/docs/retro-after-close.md
scripts/e2e/retro-after-close.sh
skills/legion-plan-review/references/owner-steps.md
skills/legion-plan-review/references/task-lifecycle.md
skills/legion-pr-state/references/fix-work.md
skills/legion-pr-state/references/merge-queue.md
skills/legion-pr-state/references/merge-the-base.md
skills/legion-pr-state/references/no-pull-request.md
skills/legion-retro/SKILL.md
skills/legion-retro/references/report-defects.md
```

`ctl-main-texts` changes exactly that set plus this one path (25 total):

```text
skills/legion-pr-state/references/stacked-base.md
```

`ctl-merged-task` changes exactly these 14 paths:

```text
docs/site/src/content/docs/legion/concepts.md
packages/daemon/internal/daemon/retro_after_close_live_test.go
packages/daemon/internal/prompts/roles/core/common.md
packages/daemon/internal/prompts/roles/implementer.md
packages/daemon/internal/workflow/effects.go
packages/daemon/internal/workflow/retro.go
packages/daemon/internal/workflow/retro_beside_merge_test.go
packages/daemon/internal/workflow/retro_task_test.go
packages/pi-legion/src/tools.ts
packages/pi-shared/src/legion-phase-ops.ts
scripts/e2e/docs/retro-after-close.md
scripts/e2e/retro-after-close.sh
skills/legion-retro/SKILL.md
skills/legion-retro/references/report-defects.md
```

These sets do not claim that externally fetched or captured repository-role instructions have been cut.
The final independent composed-input reading must bind those actual inputs as the loading paragraph above requires.
Captured fixtures, scoring thresholds, hold decisions, source exclusions and instruction-size bounds are unchanged.
No construction, build, test, equivalent-cut reading, scored result or final-head `cut same` result is recorded here.

## Live owner-cases arm (E)

`controls/owner-cases-E.txt` is the current-head recipe, using `owner-cases-E.patch`.
The captured recipe at `controls/pr-4902-head/owner-cases-E.txt` continues to use the old drops.
Its two fixture blobs, 181-byte bullet, 2,244-byte paragraph and 605-byte task-block text are unchanged.
The historical construction tests still use those inputs.

The live source is `79336265466bd62d03a00ed785983cae3c1be9be` (#6659).
Its exact inputs were:

| Source input | Bytes | SHA-256 |
| --- | --- | --- |
| `owner-cases-E.txt` | 927 | `c13a055e6ab810c661bbffc72a70931823ad2067379adacf4137d235c2198758` |
| `drops/owner-cases-E-choice-paragraph.txt` | 2502 | `40f081913c2cbc37d26d58bac7f7462805fcbb319f9f2a3a6078b91677ebae7e` |
| `drops/owner-walk-E-choice-sentence.txt` | 605 | `86f2389cce9589af76b38d373c91a58ffd4ffc83ee6808546ffe4022f15acf40` |
| `drops/owner-cases-E-choice-bullet.txt` | 114 | `2154dc252c9cb15a05177fde3f5cf50d54564fe97b9d380a7e6c5055ac2540cc` |

The old paragraph, task-block example and choice bullet now have one choice/reason/fallback copy:
`roles/architect.md`, “An agent for every step”.
The owner's equivalent key-choice instruction also appears in `plan-review/plan-registration.md`
and `register_plan`'s description in `packages/pi-legion/src/tools.ts`.
The live recipe removes all three copies.
It preserves the independent attesting-step requirement in `roles/architect.md` immediately before the choice bullet.
Key grammar, retained/numbered identity, actual claims and sessions, and staged cross-role/default/owner execution remain unchanged.
The existing #6659 changelog fragment describes the adapted instruction support and is not replaced by its source's obsolete body.

## Staged retro-report description

The shared tool description distinguishes its current lookup-free report route from staged support.
After-close retros and implementer retros in merging, or held from merging except for children, have that route.
The same handoff-free and commit-free route in verifying or held from verifying waits for its tool route's enablement.
Those states retain the tool's existing completion preflight until then.
The closed-retro recipe targets this corrected description, not the earlier unconditional claim.
