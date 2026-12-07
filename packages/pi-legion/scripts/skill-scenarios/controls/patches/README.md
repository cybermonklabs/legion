# Committed patches, drop texts and replacement texts

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`,
`unpatch`, `drop`, `replace`; see `scored-runs-contracts.ts`, `parseManifest`). This file names the commits
each committed patch and each drop text was read from. A path in a manifest is relative to the
label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

## `owner-walk-D.patch` (`controls/owner-walk-D.txt`)

The plan guidance change's whole change of
`packages/daemon/internal/prompts/go/architect-common.md`, from the base to the change's head: the
paragraph that names the read of earlier plans (`dispatch plans`) and its blank line, and the
owner's paragraph on the choice of an agent, which the change wrote in place of the base's. Form D
takes it out with `unpatch`, so D's tree is the head with the base's `architect-common.md`: the
owner's prompt part as it was before the change, as `v-guidance-judge` and `v-guidance-walk` say.
It names no read of earlier plans, and it holds the base's paragraph on the choice of an agent.

The pull request of branch `legion/INFRA-4115` carries the change, and the patch and the fixtures
below were read at the change's head there:

- The change's head: the commit of branch `legion/INFRA-4115` that merges `main` `8e961beb11c1`
  into `caac8d029844`, whose parents are `caac8d029844e36606399a596777672cc8ffb007` and
  `8e961beb11c11a026ebb7451afc514909a70033c` (`<head>` below). Its `architect-common.md` is blob
  `6dcedf8bc437d82345910f38fb7d0c7c1f774a4d` and its `plan.md` blob
  `99757a9cb97969c68da51b7f2af444bffe1f0d0c`.
- The base: `main` `8e961beb11c11a026ebb7451afc514909a70033c`, which the change's head merged into
  the branch, so the merge base of the two is `main` itself. Its `architect-common.md` is blob
  `e737b7519e875073428b13fceb11121eba76c65b` and its `plan.md` blob
  `3db8c93e300d66c2b6de55d6344d8368950104a2`.
- The command, from the root of a checkout that holds both commits:

  ```bash
  git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ --abbrev=11 \
    8e961beb11c11a026ebb7451afc514909a70033c <head> \
    -- packages/daemon/internal/prompts/go/architect-common.md
  ```

- `git apply --numstat` of the patch reads `3 1`, the same as `git diff --numstat` of the two
  commits. Its `index` line names the file's blob at the base and at the head. Its sha256 is
  `778a0e46b78cd9d5539cc30d746b8d0cfdc478818f2ef0bfeb1107b557e6f2d6`.
- `git apply --cached -R --check` of the patch passes on an index of the change's head, where the
  reverse leaves the base's file byte for byte, and fails on an index of the base (`patch does not
  apply`), which holds the base's file already.

The rig holds D's tree against form A's (`head`, the tree of `controls/owner-walk-head.txt`) of the
same commit when it builds D's (scored-job.sh builds both and runs `rig.sh unpatch-holds ctl-d head`
on them): D's tree differs from A's in the lines of D's patch alone. Its numstat against A's is the
patch's own reversed, the lines it takes out are the patch's added lines, in order, and the lines
it puts back are the patch's removed lines, in order. Both take out the plans-read lines below, so
D's tree differs from its commit in those lines too.

## The change's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at the change's head, byte for byte: their blobs
there are `6dcedf8bc437d82345910f38fb7d0c7c1f774a4d` and `99757a9cb97969c68da51b7f2af444bffe1f0d0c`,
and their sha256 are `ac4703e980a384adb1b99176aaa609072295b3eae2e86654e7cb09aa8ff6d59a` and
`e3c124fa893f5fea2f9af4afeb617145a909f7a5acfb9496b0397a482cf3f9ec`. They are the only files the
three manifests (`owner-walk-head.txt`, `owner-walk-D.txt` and `owner-walk-E.txt`) change, and no
manifest names a commit (no `file` or `reverse` line), so rig.test.ts's rows of the manifests ("the
owner-walk manifests apply to #4902's head's two files, committed as fixtures", and "D's tree
differs from form A's tree in the patch's lines alone, at #4902's head's two files") build a
repository of one commit from them and hold each to its blob (`PR_4902_FILES`): the rows read no
network and no ref that moves. The command, in a checkout that holds the commit:

```bash
git archive --format=tar <head> \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline. Where a text
starts with one or two newlines, those are the end of the line before it and the blank line after
the paragraph above it, so the file keeps one blank line between the paragraphs that stay. Each
text was read with `git show <commit>:<path>` and occurs once in its file at the change's head.
Each count below was read there and at `main` `8e961beb11c11a026ebb7451afc514909a70033c`, and each
line number is the text's line at the head.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at `main` `8e961beb11c1` |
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

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head | Count at `main` `8e961beb11c1` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans --project` and ask for its read (lines 95-97) | every form: A, B and C (`owner-walk-head.txt`), D and E | 1 | 0 |

Every form takes `plan.md:95-97` out, so the architect skill an owner loads names the read of
earlier plans in no form, and only the owner's prompt part can name it: D, whose prompt part names
no such read, is then a control of that part alone. The lines are three the change wrote in place
of two of `main`'s, so the text occurs 0 times at the older `main`, and no form's tree builds there.
The manifests leave the Dispatch CLI's `plans` help unchanged. `../pr-4902-head/README.md` names
what else must change with these lines.

## The owner-cases arms of v-guidance-walk (`controls/owner-cases-D.txt`, `controls/owner-cases-E.txt`)

`v-guidance-walk` runs its arms at the head of branch `legion/INFRA-4115`, and two of them take a manifest.
(D) is (H), that head's owner prompt with a deployment guidance file, "with the sentence of the owner's prompt part that names the read of earlier plans taken out, and with each heading and sentence of the skill's copy of skills/legion-architect/references/plan.md that names dispatch plans or the read of how finished plans went taken out".
(E) is (N), (H) with no guidance, "with the owner's sentences on the choice of an agent taken out".
(H) and (N) take no manifest.
D also takes `owner-walk-plans-read.txt`, and E takes `owner-walk-E-choice-paragraph.txt` and `owner-walk-E-choice-sentence.txt`, the texts of the tables above: each occurs once at the branch's head, the change's head above, and 0 times at `main` `8e961beb11c1`.
Each text of the table below was read from the two files at that head, where `architect-common.md` is blob `6dcedf8bc437` and `plan.md` is blob `99757a9cb979`, and each line number is the text's line there.
Those are the blobs `controls/pr-4902-head/` copies.

| Drop text | Its file | What it takes out | Arms that take it | Count at the change's head | Count at `main` `8e961beb11c1` |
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

`base-step3` replaces only step 3 of `skills/legion-controller/references/backlog-stewardship.md` in
the `head` label's checkout. `replace` requires the #6622 text to occur exactly once; a checkout
without that text cannot produce the control. The rest of the skill and the daemon launch are the
same in both labels.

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

In a repository holding those commits, read the full files and extract step 3 up to, but not
including, step 4. Keep the final newline of step 3.

```bash
file=skills/legion-controller/references/backlog-stewardship.md
git show "ce99be98dcbd2ceae36e76297026805755e6283b:$file"
git show "1862d4ccadf1c47abff48f41908be40651582d89:$file"
```

| Replacement text under `controls/replaces/` | SHA-256 |
| --- | --- |
| `controller-p0-step3-6622.md` | `83f9e6c5bacdf801b11698a1a224275000e188a7ce3f5d7bf4e125cab3652fa6` |
| `controller-p0-step3-base.md` | `b12e9eb772b9d38335ed79711631a30e5bb91563026fdd1e74d712aeb2cdb6ad` |

The controller manifest test builds a repository from the frozen head file. It checks that the
manifest produces the frozen base file byte for byte and changes only that path.
