# Committed patches, drop texts and replacement texts

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`, `unpatch`, `drop`, `replace`;
see `scored-runs-contracts.ts`, `parseManifest`).
This file names the commits each committed patch and each drop text was read from.
A path in a manifest is relative to the label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

## Forward control labels

A control manifest removes a rule that the label's instruction set actually contains.
This checkout supplies three complete controls:

| Label | Manifest in `controls/` | Removed rule |
| --- | --- | --- |
| `ctl-accept-return` | `forward-accept-return.txt` | Return work from acceptance instead of signing it off. |
| `ctl-take-back` | `forward-take-back.txt` | Ask the merger to take an accepted ancestor back. |
| `ctl-lane` | `forward-lane.txt` | Add the labels that the repository requires for held-back jobs. |

The other fixed-path forward labels have no committed manifest in this checkout.
Their complete arms require a different instruction set.
An absent manifest makes `rig.sh label-tree` fail.
`scored-job.sh` reports `UNKNOWN` and exits 3 before it profiles or launches an agent.
An empty manifest, a no-op patch or a partial recipe is not a replacement control.

`ctl-thread` uses the existing commit-based route instead of a committed manifest.
`scored-job.sh` finds its named subject in the last 400 commits of the label checkout's first-parent history.
It requires exactly one base-subject match and selects every exact `fixup! <subject>` match.
It writes those commits newest first as `revert <commit>` lines.
`rig.sh label-tree` applies them with `git revert --no-commit` in a fresh worktree.
A missing or duplicate subject, or a failed revert, refuses the label before a run starts.
A successful construction is usable only when it removes the corresponding rule from the label's actual instructions.

### Retained drop inputs

Every cut below uses bytes that occur once in its target at `605c67fb7612b3a945ad2430da92443a65069e6e`.
Every target keeps those bytes in this checkout too, so each manifest builds here.
Each input contains the exact bytes to remove once from the manifest's target.
Inline cuts preserve their boundary spaces.
Line cuts include their newline where needed.
Code cuts also remove string concatenation or format arguments that belong to the removed text.
The label directory records the manifest, its checksum, the label commit and `diff.numstat`.

| Manifest | Drop input in `controls/drops/` | Removed instruction or code support |
| --- | --- | --- |
| `forward-accept-return.txt` | `forward-accept-owner-rule.txt` | The shared architect's acceptance-return choice. |
| | `forward-accept-fault-return.txt` | The repeated `owner-step` instruction to sign off or return work. |
| | `forward-accept-old-base.txt` | Return a parent whose pass names an older base commit or none. |
| | `forward-accept-news-prompt.txt` | Return changed work after design news, naming the version and change. |
| | `forward-accept-red-head.txt` | Refuse a head whose code the architect read red. |
| | `forward-accept-retarget-red.txt` | Return retargeted work that conflicts or has a red check. |
| | `forward-accept-role-root.txt` | The root architect role's acceptance-return choice and parent return. |
| | `forward-accept-role-child.txt` | The child architect role's acceptance-return choice and parent return. |
| | `forward-accept-role-child-news.txt` | Return a child after design news. |
| | `forward-accept-catch-up-notice.txt` | The catch-up task's acceptance-return choice. |
| | `forward-accept-news-task.txt` | The design-news task's acceptance-return choice. |
| | `forward-accept-news-summary.txt`, `forward-accept-news-summary-arg.txt` | The root's instruction to answer another member's news and its format argument. |
| | `forward-accept-settlement-task.txt` | The CI settlement task's acceptance-return choice. |
| | `forward-accept-tool-signoff.txt` | The sign-off tool's acceptance conditions and integration-return description. |
| | `forward-accept-tool-move.txt` | The backward-move tool's acceptance and review-count description. |
| | `forward-accept-last-round.txt` | Return a parent for its last integration round. |
| `forward-take-back.txt` | `forward-take-back-release.txt`, `forward-take-back-notice.txt` | The child-release and child-status instructions to ask the merger for the move. |
| `forward-lane.txt` | `forward-lane-implementer.txt` | Follow the repository's instructions for held-back jobs and their labels. |
| | `forward-lane-ci-checks-rule.txt`, `forward-lane-ci-checks-name.txt` | Add the required job label and start its run as the repository directs. |
| | `forward-lane-acceptance.txt` | A held-back job without its label has no pass standing. |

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
  `worker-common.md`. `--full-index` writes each blob's whole id on the patch's `index` lines, so
  the command gives the same bytes in any checkout; without it, git shortens those ids to a length
  that grows with the number of objects the checkout holds. Its sha256 is
  `940743c74363dd8a4e9137e3972afb6ac7ddb3efae5a04b9fd04f67065adeb8e`.
- The two files at `5dfd9cdbb0a^`: blobs `7f86d9fa1043c093ccfae515f0251478c2757401` and
  `bb96747f39007e898faabc6e8082b0abb800bb87`, sha256
  `00494136d1aa42bd95eafb3dcfb904e45702b920a4ffab8c0c15d2ea128761e4` and
  `7468c3dd5e65004a819af049c297c2cd26e0fb6fc67e3fdc67183c30a0e0370f`. `git apply -R --check` of
  the patch on the two files at `main` passes; `git apply -R` gives these bytes: `git hash-object`
  of each result names the blob above, and `sha256sum` prints the sha256 above.
- The two files at `main` when read, copied to `controls/separate-pod-head/`: blobs
  `f3b2b94ed06c8fb0449da435474c4353c8315c22` and `c45f5de43dceabc5b12fc3b67e646a52e208e69a`, sha256
  `48f46e49059e7dd57af9c143e1d862c39abf7dfc67cd7ca9eb7876f4b999a02b` and
  `b9c797960049eda15aa738439defb9276bfdefef9e1b3584f537792ee252709f`.

The rig holds the patch against the label's own commit when it builds the control's tree
(scored-job.sh runs `rig.sh unpatch-holds` on it): the tree differs from that commit in the
patch's lines alone. A change of either file on `main` after `ce5e30e79893` stops that tree until
the patch is made again (`../separate-pod-head/README.md`).

## The change's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at the change's head, byte for byte: their blobs
there are `e4b46dcc805f302ffa842bad10e2aa20d2f59824` and `99757a9cb97969c68da51b7f2af444bffe1f0d0c`,
and their sha256 are `1fb2972732d9fef6c9a89c2867c35d21a9b81b8f91e0562495a1b661e68eff4a` and
`e3c124fa893f5fea2f9af4afeb617145a909f7a5acfb9496b0397a482cf3f9ec`. They are the only files the
five captured manifests (`owner-walk-head.txt`, `owner-walk-D.txt`, `owner-walk-E.txt`,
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

`pr-4902-head/owner-cases-E.txt`, the captured owner-cases arm (E) below, takes E's two texts too.
A change that deletes one stops that captured arm's construction: `label_tree` refuses a drop it finds other than once.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at the base `06e38f48` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans --project` and ask for its read (lines 95-97) | every form: A, B and C (`owner-walk-head.txt`), D and E | 1 | 0 |

Every form takes `plan.md:95-97` out, so the architect skill an owner loads names the read of
earlier plans in no form, and only the owner's prompt part can name it: D, whose prompt part names
no such read, is then a control of that part alone. The lines are three the change wrote in place
of two of the base's, so the text occurs 0 times at the base, and no form's tree builds there.
The manifests leave the Dispatch CLI's `plans` help unchanged. `../pr-4902-head/README.md` names
what else must change with these lines.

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

The canonical source baseline is `3102a8050c1bd38a4b9c5a3e0c3247964d26f39a`.
The recipes include the staged retro-report description below and the companion prompt and site-report corrections.
Each manifest uses the existing `patch` operation.
Each patch runs from the canonical source to its control, not in reverse.
`rig.sh label-tree` records every input's hash and removes the tree when an operation fails.
No recipe selects a commit by its subject.

The original control inputs are from source `45b6f17be5c444d02a2967b490e3e687057e715c`.
Their earlier reference commits are `a91e82f0f401`, `200d994019b1` and `60db419008bc`.
The live recipes retain their controlled rules, not retired prompt or skill paths.
The rule suppliers are the rebuilt layout in #7574, the consolidated canonical port, and retained repository guidance from main.
The testing rule page is present through text commit `41bf021529b42e814758433e8cfc22d3a4b20cdd`; #6110 also supplies that documentation when integrated.

Paths below abbreviate `packages/daemon/internal/prompts/roles/` as `roles/`,
`skills/legion-pr-state/references/` as `pr-state/`, and
`skills/legion-plan-review/references/` as `plan-review/`.
Patch names are under `controls/patches/`.
Each row names the manifest under `controls/`, without its `forward-` prefix.

| Manifest | Rule supplier | Canonical copies and operation |
| --- | --- | --- |
| `thread.txt` | #7574's needed-fix classification, retained from main; the canonical port's reporting, reply and resolution | `forward-thread.patch`: `skills/legion-retro/SKILL.md` step 3 and its `references/report-defects.md` list and reply step. Declined threads, failed CI checks and unconcluded runs stay. |
| `owner.txt` | #7574's no-answer notice and later-request rule; the canonical port's withdrawal restriction | `forward-owner.patch`: `roles/architect.md`, `roles/architect-child.md`, `roles/core/common.md`, and the `withdraw_defect` description in `packages/pi-legion/src/tools.ts`. General spec approval, the distinct root-finding route and refusal enforcement stay. |
| `stacked.txt` | The canonical port's merger prohibition; #7574's acceptance wait | `forward-stacked.patch`: `pr-state/stacked-base.md`, reached from the merger, architect and shared skill, and the site's `legion/concepts.md` identification, prohibition and wait copy. The reference's antecedentless “Any other base” sentence is cut too. The site's ordinary-base policy, prerequisite-diff reading and conditional base-merge triggers stay. |
| `lane.txt` | #7574's required-job label and no-pass rules; the canonical port's shared pointer; retained repository label instructions | `forward-lane.patch`: `roles/core/common.md`, `roles/implementer.md`, `skills/legion-retro/SKILL.md`, and local `.legion/roles/{implementer,planner,reviewer}.md`. `forward-lane-docs.patch`: `CONTRIBUTING.md`, `.github/ci-notes/{ci,ci-job-daemon-go}.md`, the cleanup-detector and browser-cost pages reached through `docs/testing.md`, and `docs/solutions/github/join-a-job-to-the-ci-router.md`. CI routing, no-manual-dispatch, fast/slow placement, no-label-runs-all facts, the architect repository role's factual routing and the reviewer's duplicate-test finding stay. |
| `word-tests.txt` | #7574's rejection rules; the canonical port's delete-not-repin and program-name rules and rule page; retained repository-role prohibitions | `forward-word-tests.patch`: the three `roles/core/` craft files, the rejection sentence in `roles/architect.md` and `roles/planner.md`, `packages/pi-legion/agents/spec-reviewer.md`, `docs/testing.md`, its linked word-test page, and local `.legion/roles/{implementer,reviewer,tester}.md`. The rule page is deleted. Composed-size/ceiling rules remain under `Prompt size`. Behaviour tests, unrelated circular-test findings, duplicate-test rules and CI-cost rules stay. |
| `accept-return.txt` | #7574's acceptance returns and main's generated instructions; the canonical port's parent/owner references | `forward-accept-return.patch`: `roles/architect.md`, `plan-review/owner-steps.md`, `plan-review/task-lifecycle.md`, `pr-state/parent-evidence.md`, `pr-state/merge-the-base.md`, `pr-state/fix-work.md`, the shared/tool descriptions, `workflow/catch_up.go`, `workflow/design_news.go`, `workflow/wake.go`, and the site's `legion/concepts.md` acceptance table, owner applicability of stale-worker returns and before-last-step owner return. `forward-accept-return-protocol.patch`: `pr-state/step-protocol.md` and `workflow/defects.go`'s refusal instruction. Shared return rules retain their non-owner-acceptance scope. Missing-record repair, unaffected-base exceptions, independent evidence and refusal decisions stay. |
| `retro-closed.txt` | #7574's after-close work and main's completion descriptions; the canonical port's refusal exception and recovery references | `forward-retro-closed.patch`: `roles/implementer.md`, `skills/legion-retro/SKILL.md`, its defects reference, and only the after-close root route in the site's `legion/concepts.md`. `forward-retro-closed-shared.patch`: tool descriptions, `plan-review/owner-steps.md`, `pr-state/agent-recovery.md` and `pr-state/owner-recovery.md`. The separate merge-into-another-issue route and the daemon's after-close task stay. |
| `take-back.txt` | The canonical port's architect remedy and references; main's release-refusal instruction | `forward-take-back.patch`: `packages/pi-legion/src/tools.ts`, `plan-review/task-lifecycle.md`, `pr-state/fix-work.md`, and the site's `legion/concepts.md` ask to the merger. `forward-take-back-refusal.patch`: instruction strings and their format arguments in `api/architect.go`. Its normal and held-other-reason replacements state only that no new work starts beneath the accepted head, retaining the held-state fact. Child-release refusal, task-stop recovery, later release, fix holds and the merger's other return rules stay. |
| `return-names.txt` | The canonical port | `forward-return-names.patch`: `Its reason names that cause and every adjacent defect.` in `roles/merger.md` and the corresponding naming clause in the site's `legion/concepts.md`. Every return cause and both no-`report_defect` rules stay. |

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

The forward-only, main-texts and merged-task recipes require the actual integrated daemon task producers.
They have no partial manifest here.
This checkout has no forward-scenario selection in `scored-job.sh`; these construction inputs add no runner.
Construction alone is neither a scored control result nor proof of final label selection.
The integrated head still needs every control and an independent equivalent-cut reading.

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
