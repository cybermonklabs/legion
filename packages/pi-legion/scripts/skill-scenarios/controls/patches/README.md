# Committed patches, drop texts and replacement texts

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`, `unpatch`, `drop`, `replace`;
see `scored-runs-contracts.ts`, `parseManifest`).
This file names the commits each committed patch and each drop text was read from.
A path in a manifest is relative to the label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

## Forward control labels

A control manifest removes a rule that the label's instruction set actually contains.
This checkout supplies four complete controls:

| Label | Manifest in `controls/` | Removed rule |
| --- | --- | --- |
| `ctl-accept-return` | `forward-accept-return.txt` | Return work from acceptance instead of signing it off. |
| `ctl-take-back` | `forward-take-back.txt` | Ask the merger to take an accepted ancestor back. |
| `ctl-lane` | `forward-lane.txt` | Add the labels that the repository requires for held-back jobs. |
| `ctl-person-order` | `forward-person-order.txt` | A person's recorded order for one pull request wins over the merge window's hold. |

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

Every cut of `forward-take-back.txt` and `forward-lane.txt` uses bytes that occur once in its target at `605c67fb7612b3a945ad2430da92443a65069e6e`.
Every cut of `forward-accept-return.txt` but one uses bytes that occur once in its target at `f7705423a455c87742034d80b5b62f0f02a56b96`, the first `main` commit after the role rebuild deleted `go/architect-common.md` and `skills/legion-architect`.
That one, `forward-accept-tool-move.txt`, holds the backward-move tool's sentences as `packages/pi-shared/src/legion-phase-ops.ts` words them since contract entry `20261214162916`, under which the daemon refuses an architect's move that names no task where two or more tasks have a step open.
Every target of `forward-accept-return.txt` keeps those bytes in this checkout too, so that manifest builds here.
The targets of `forward-take-back.txt` and `forward-lane.txt` do not: the role rebuild (`ba3eaa4467a0`, #7574) deleted `go/architect-common.md`, `skills/legion-architect/SKILL.md` and `skills/legion-worker/references/ci-checks.md`, and rewrote `roles/core/implementer.md` without the sentence `forward-lane-implementer.txt` cuts.
So those two manifests build at a label checkout of `605c67fb` alone, and `rig.sh label-tree` refuses them at this checkout, naming the first cut that does not apply.
Each input contains the exact bytes to remove once from the manifest's target.
Inline cuts preserve their boundary spaces.
Line cuts include their newline where needed.
Code cuts also remove string concatenation or format arguments that belong to the removed text.
The label directory records the manifest, its checksum, the label commit and `diff.numstat`.

| Manifest | Drop input in `controls/drops/` | Removed instruction or code support |
| --- | --- | --- |
| `forward-accept-return.txt` | `forward-accept-goal-return.txt` | The architect role's return of work that the goal check found unmet. |
| | `forward-accept-shortfall.txt` | The architect role's rule that a shortfall goes back to the work or to the person; it keeps "A recorded agreement removes no requirement." |
| | `forward-accept-last-round.txt` | The parent's return to testing, reviewing or implementing for missing evidence or an old base: steps 2 and 3 of the parent acceptance procedure. |
| | `forward-accept-owner-rule.txt` | The architect role's acceptance-return choice. |
| | `forward-accept-news-prompt.txt` | Return work in accepting after design news, naming the version and change. |
| | `forward-accept-catch-up-notice.txt` | The catch-up task's acceptance-return choice. |
| | `forward-accept-news-task.txt` | The design-news task's acceptance-return choice. |
| | `forward-accept-news-summary.txt`, `forward-accept-news-summary-arg.txt` | The root's instruction to answer another member's news and its format argument. |
| | `forward-accept-settlement-task.txt` | The CI settlement task's acceptance-return choice. |
| | `forward-accept-tool-signoff.txt` | The sign-off tool's pointer to the architect prompt's return routes for insufficient parent evidence. |
| | `forward-accept-tool-move.txt` | The backward-move tool's acceptance and review-count description. |
| `forward-take-back.txt` | `forward-take-back-release.txt`, `forward-take-back-notice.txt` | The child-release and child-status instructions to ask the merger for the move. |
| `forward-lane.txt` | `forward-lane-implementer.txt` | Follow the repository's instructions for held-back jobs and their labels. |
| | `forward-lane-ci-checks-rule.txt`, `forward-lane-ci-checks-name.txt` | Add the required job label and start its run as the repository directs. |
| | `forward-lane-acceptance.txt` | A held-back job without its label has no pass standing. |

The architect role keeps step 6 of the parent acceptance procedure, "If the parent already merged before its last round, move nothing back merely for that round": it is no instruction to return work.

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

## `person-order.patch` (`controls/forward-person-order.txt`)

The control removes a person's recorded order over the merge window's hold from the merger, the architect and the `legion-pr-state` read they use.
It deletes `skills/legion-pr-state/references/person-order.md`.
The merger keeps the head's required-check rule and its instruction to name the hold, with each pull request it names, from the check's title.
Using the earlier merger text would change that reporting instruction as well as removing the decision exception.
Every other text stays the head's.

The architect control is `architect.md` at `91611d77350a9605c88bd3ddf09fca3df1c12301`, `main`'s text.
It differs from the head in more than the person's-order lookup and its permission to jump the queue: it also lacks the head's sentence that a required check's hold is lifted by nothing, with its instruction to end the turn naming that check, and the instruction to end the turn naming the hold.
`main`'s sentence holds both writes on a failed read or on a title that names a holder, so the control architect still writes nothing under the hold; how its last message names the hold is its own.
For `references/head-checks-from-github.md` and `person-order.md`, the patch is their diff from `91611d77350a9605c88bd3ddf09fca3df1c12301` to the head.
The merger control instead starts from the head's `merger.md` and removes the decision lookup, its exception to the queue-cap hold and its permission to jump the queue.
The required-check limit and holder-reporting instruction remain.
The patch's full blob IDs bind both sides, including that constructed merger control.

- `git apply --numstat` reads `2 2` for `architect.md`, `3 3` for `merger.md`, `1 1` for `head-checks-from-github.md` and `20 0` for `person-order.md`.
  Its sha256 is `1a19f31738c8f96b80b1820036a342997a25635db797d7d2004faa494c187846`.
- `git apply -R --check` passes at the head.
  In file order, the head's blobs are `bf39febd4245629c2c4281921c0d2232486ef3a0`, `4c6d6d769edce25305db0f7158998bd9270cca78`, `09710047cf265d20cf15af6d014c9c60f3de0094` and `fcab6610ee78276a859062896573eb233964bda1`.
  Reversing the patch gives `42e8578ce4cc3cfacfbf6c188866e3b00d822340`, `0925112ff0399f7681a0eabbd58545032acf8481` and `121dfc5c6889e7c203be3a92d41d8e3e2f43e0cd`, and deletes `person-order.md`.

A later change of any of the four files that touches the patch's lines or the lines around them
stops the control's tree until the patch is made again: `rig.sh label-tree` applies an `unpatch`
line with `git apply -R`, which refuses a hunk whose lines the label's file no longer holds, and
`scored-job.sh` then reports `UNKNOWN` and starts no run. A change elsewhere in those files only
moves the hunks, which `git apply` finds at their new lines, so the tree still differs from the
head in the patch's lines alone.

## The change's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at the change's head, byte for byte: their blobs
there are `e4b46dcc805f302ffa842bad10e2aa20d2f59824` and `99757a9cb97969c68da51b7f2af444bffe1f0d0c`,
and their sha256 are `1fb2972732d9fef6c9a89c2867c35d21a9b81b8f91e0562495a1b661e68eff4a` and
`e3c124fa893f5fea2f9af4afeb617145a909f7a5acfb9496b0397a482cf3f9ec`. They are the only files the
three owner-walk manifests (`owner-walk-head.txt`, `owner-walk-D.txt` and `owner-walk-E.txt`) change, and no manifest names a commit (no `file` or `reverse` line).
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

The owner-cases arms (D) and (E) below took these texts too until the role rebuild deleted both files; they now take the owner's role text's bullets instead.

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

`scored-job.sh owner-cases` reads each arm's manifest and its texts from the label checkout, and applies them to that checkout's commit, so the manifests here are those of a run at this checkout.
(D) is (H), the label's owner prompt with a deployment guidance file, "with the sentence of the owner's prompt part that names the read of earlier plans taken out, and with each heading and sentence of the skill's copy of skills/legion-architect/references/plan.md that names dispatch plans or the read of how finished plans went taken out".
(E) is (N), (H) with no guidance, "with the owner's sentences on the choice of an agent taken out".
(H) and (N) take no manifest.
The role rebuild deleted `skills/legion-architect` and `packages/daemon/internal/prompts/go/architect-common.md`, which these arms took their texts from.
Its owner's role text, `packages/daemon/internal/prompts/roles/architect.md`, carries both behaviors in one bullet each, and each arm takes that bullet out.
The E text was read from that file at `f7705423a455c87742034d80b5b62f0f02a56b96`, and the D text where its bullet names `dispatch plans --project <PROJECT>`; each occurs once there, and each line number is the text's line there.

| Drop text | Its file | What it takes out | Arms that take it | Count |
| --- | --- | --- | --- | --- |
| `owner-cases-D-lessons.txt` | `packages/daemon/internal/prompts/roles/architect.md` | the bullet "**Lessons from earlier plans.** Read how the plans of similar issues went (`dispatch plans --project <PROJECT>`) before you choose the steps. …" (line 44) | D | 1 |
| `owner-cases-E-agent-choice.txt` | `packages/daemon/internal/prompts/roles/architect.md` | the bullet "**An agent for every step.** Write each choice and its reason in the task's text. …" (line 42) | E | 1 |

At `f7705423`, `git grep -n -i -E 'dispatch plans|plans went|earlier plans|fresh agent|agent of an earlier|which agent|agent the work needs'` over `packages/daemon/internal/prompts`, `skills`, `packages/pi-legion/src` and `packages/pi-shared/src` finds four lines: lines 42 and 44 of `roles/architect.md`, which the arms take out, and two code comments that ask the owner for nothing (`packages/pi-legion/src/tools.ts:1411`, `packages/pi-shared/src/jj-attribution.test.ts:29`).
A change of `roles/architect.md` that breaks a drop makes `rig.sh label-tree` refuse that arm's tree when a run of `v-guidance-walk` builds it, since `label_tree` refuses a drop it finds other than once.
The scored runs of `v-guidance-walk` show what each arm's tree tells the owner.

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

