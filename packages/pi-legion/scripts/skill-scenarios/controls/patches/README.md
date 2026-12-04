# Committed patches and drop texts of the label manifests

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`,
`unpatch`, `drop`; see `scored-runs-contracts.ts`, `parseManifest`). This file names the commits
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

- The change's head: `4194dcfbb3b9191258fcd1a7a32349a71b9a60e5`, the commit of branch
  `legion/INFRA-4115` that merges `main` `5000a58d2225` into `00896ec780b6`.
- The base: `main` `5000a58d22257a0d7c22e037fe3bbca803bf129f`, which
  `4194dcfbb3b9191258fcd1a7a32349a71b9a60e5` merged into the branch, so the merge base of the two
  is `main` itself. Its `architect-common.md` is blob `dd79232c7b36367441beaaa73ea7cfb2d94a03ea`
  and its `plan.md` blob `d010bf7384e9f82fec09f7765011153f3e9b3ffd`.
- The command, from the root of a checkout that holds both commits:

  ```bash
  git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ --abbrev=11 \
    5000a58d22257a0d7c22e037fe3bbca803bf129f 4194dcfbb3b9191258fcd1a7a32349a71b9a60e5 \
    -- packages/daemon/internal/prompts/go/architect-common.md
  ```

- `git apply --numstat` of the patch reads `3 1`, the same as `git diff --numstat` of the two
  commits. Its `index` line names the file's blob at the base and at the head. Its sha256 is
  `a449e8d31e1381e252ea4ff111bb5f1c24df03fb98af72e438147b7b1f3c4d6e`.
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
and `skills/legion-architect/references/plan.md` at the change's head
`4194dcfbb3b9191258fcd1a7a32349a71b9a60e5`, byte for byte: their blobs there are
`e663ffe0dd45a5fd68972e41337ed129e008cd1a` and `cfa0e35f6448f1ed0d49acfd15bf97320ed02759`, and their
sha256 are `7438f0f988c5f61c2f6e2f537630e8daec78f8d143fe919986aae2260f58dda2` and
`3ecac11d1cdaada68abd93a4945233f36afb3245b18b3e8a72a3745da9732f33`. They are the only files the
three manifests (`owner-walk-head.txt`, `owner-walk-D.txt` and `owner-walk-E.txt`) change, and no
manifest names a commit (no `file` or `reverse` line), so rig.test.ts's rows of the manifests ("the
owner-walk manifests apply to #4902's head's two files, committed as fixtures", and "D's tree
differs from form A's tree in the patch's lines alone, at #4902's head's two files") build a
repository of one commit from them and hold each to its blob (`PR_4902_FILES`): the rows read no
network and no ref that moves. The command, in a checkout that holds the commit:

```bash
git archive --format=tar 4194dcfbb3b9191258fcd1a7a32349a71b9a60e5 \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline. Where a text
starts with one or two newlines, those are the end of the line before it and the blank line after
the paragraph above it, so the file keeps one blank line between the paragraphs that stay. Each
text was read with `git show <commit>:<path>` and occurs once in its file at the change's head
`4194dcfbb3b9191258fcd1a7a32349a71b9a60e5`. Each count below was read there and at `main`
`5000a58d22257a0d7c22e037fe3bbca803bf129f`, and each line number is the text's line at the head.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head `4194dcfbb3b9` | Count at `main` `5000a58d2225` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-E-choice-paragraph.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "For every step of every task, your own `acceptance:owner` step included, write in the task's text which agent works it, and why. …" (line 6) | E | 1 | 0 |
| `owner-walk-E-choice-sentence.txt` | `skills/legion-architect/references/plan.md` | the sentences "For every step, `acceptance:owner` included where the task has it, the agent the work needs …" and "Where this release cannot start that agent, …" of the task block's example (lines 18-25) | E | 1 | 0 |

E drops no third text: the skills trim deletes the bullet of `plan.md` that says this
release cannot carry out the choice of a fresh or an earlier agent, "write the choice all the same"
(lines 35-36 at the head), so a drop of it would occur 0 times at a label that carries the trim,
and the Job would stop building E's tree. At the change's head `4194dcfbb3b9`,
`git grep -n -i -E 'fresh agent|agent of an earlier|fresh or an earlier|earlier agent'` over
`packages/daemon/internal/prompts`, `skills`, `packages/pi-legion/src` and `packages/pi-shared/src`
finds five lines, of `architect-common.md` and of three files in
`skills/legion-architect/references/`:

- `architect-common.md:6`, the paragraph E drops ("For each other step, that agent is a fresh
  agent, or the agent of an earlier step that you name, …").
- `plan.md:20`, a line of the task block's sentences E drops ("fresh agent, or the agent of a
  named earlier step of this or an earlier issue)").
- `plan.md:36`, the second line of the bullet that starts "This release gives each role one agent
  for each issue" and says "write the choice all the same", the bullet the trim deletes. E keeps
  it: `../owner-walk-E.txt` says E is the control with every choice text taken out only at a label
  that carries the trim, and a run of E at a label without it measures an owner that was still
  asked.
- `wake-routing-steps.md:7` and `wake-routing.md:33`, which name the fresh agent that runs a role
  after `session-lost` or `session-forgotten`. E keeps them too.

At this checkout's two files, the row "(E) takes out only the owner's sentences on the choice of an agent" of rig.test.ts's "the owner-cases arms (D) and (E) of v-guidance-walk" holds E's two texts, since `owner-cases-E.txt` takes both, and the (D) row holds `owner-walk-E-choice-sentence.txt` too, in D's control with one drop line more.
A change that deletes one of E's two texts fails the (E) row, as it stops the Job's build of E's tree: `label_tree` refuses a drop it finds other than once.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head `4194dcfbb3b9` | Count at `main` `5000a58d2225` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans --project` and ask for its read (lines 90-92) | every form: A, B and C (`owner-walk-head.txt`), D and E | 1 | 0 |

Every form takes `plan.md:90-92` out, so the architect skill an owner loads names the read of
earlier plans in no form, and only the owner's prompt part can name it: D, whose prompt part names
no such read, is then a control of that part alone. The lines are three the change wrote in place
of two of `main`'s, so the text occurs 0 times at the older `main`, and no form's tree builds there.
The manifests leave the Dispatch CLI's `plans` help unchanged. `../pr-4902-head/README.md` names
what else must change with these lines.

## The owner-cases arms of v-guidance-walk (`controls/owner-cases-D.txt`, `controls/owner-cases-E.txt`)

`v-guidance-walk` of INFRA-4115 runs its arms at the head of branch `legion/INFRA-4115`, and two of them take a manifest.
As Verification v15 defines them, (D) is (H), that head's owner prompt with a deployment guidance file, "with the sentence of the owner's prompt part that names the read of earlier plans taken out, and with each heading and sentence of the skill's copy of skills/legion-architect/references/plan.md that names dispatch plans or the read of how finished plans went taken out".
(E) is (N), (H) with no guidance, "with the owner's sentences on the choice of an agent taken out".
(H) and (N) take no manifest.
D also takes `owner-walk-plans-read.txt`, and E takes `owner-walk-E-choice-paragraph.txt` and `owner-walk-E-choice-sentence.txt`, the texts of the tables above: each occurs once at the branch's head `732a9ac0b8d7`, and 0 times at `origin/main` `6fe28d84be4f`.
Each text of the table below was read from the two files at that head, where `architect-common.md` is blob `de69e35ac192` and `plan.md` is blob `cfa0e35f6448`, and each line number is the text's line there.
Of the two blobs, only `plan.md`'s is the same as at the change's head `4194dcfbb3b9`, where `architect-common.md` is blob `e663ffe0dd45`.

| Drop text | Its file | What it takes out | Arms that take it | Count at `legion/INFRA-4115` `732a9ac0b8d7` | Count at `origin/main` `6fe28d84be4f` |
| --- | --- | --- | --- | --- | --- |
| `owner-cases-D-plans-sentence.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "Before you write a plan, read how the earlier plans of this project went: `dispatch plans --project <PROJECT>` prints …" (line 4) and the blank line above it (line 3) | D | 1 | 0 |
| `owner-cases-D-plans-heading.txt` | `skills/legion-architect/references/plan.md` | the heading "Reading how plans went" (line 87) and the blank line above it (line 86) | D | 1 | 1 |
| `owner-cases-E-choice-bullet.txt` | `skills/legion-architect/references/plan.md` | the second line of the bullet "This release gives each role one agent for each issue, …": "It cannot carry out your choice of a fresh or an earlier agent yet; write the choice all the same, …" (line 36) | E | 1 | 1 |

D keeps `plan.md:89`, "`dispatch steps --issue <KEY>` lists each run of each step of an issue and how it ended", because it names neither `dispatch plans` nor the read of how finished plans went; with its heading gone, it ends the section "When to give it".
E keeps the bullet's first sentence, "This release gives each role one agent for each issue, the session that role keeps after the issue leaves the workflow too" (line 35), because it says what Legion does and asks the owner for no choice.
Unlike form E of owner-walk above, E takes the bullet's second line: the bullet stands at the head, and at a label that carries the skills trim (#5564) the drop would occur 0 times, so `label_tree` would build no tree of E there.
At the head, `git grep -n -i -E 'dispatch plans|plans went|earlier plans|fresh agent|agent of an earlier|fresh or an earlier|which agent|agent the work needs'` over the two files finds seven lines, `architect-common.md:4` and `:6` and `plan.md:20`, `:36`, `:87`, `:90` and `:91`, and each is in a text that D or E takes out.

rig.test.ts's rows of "the owner-cases arms (D) and (E) of v-guidance-walk" build a repository of one commit from this checkout's two files, so a change of either that breaks a drop fails them.
They hold each arm's numstat against its commit: D's is `0 2` for `architect-common.md` and `0 5` for `plan.md`, and E's is `0 2` and `1 9`, the one added line being the task block's line that E's sentence drop shortens.
They hold that each non-blank line D takes out matches `PLANS_READ` and no line left in D's tree does, the same of E and `AGENT_CHOICE`, and that each arm's two controls fail: the arm with one drop line more, and the arm with its heading's or its bullet's drop line left out.
