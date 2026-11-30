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

The change was #4902's. Since #4902 closed, the pull request of branch `legion/INFRA-4115` carries
it, and the patch and the fixtures below were read at the change's head there:

- The change's head: `e22f8494dbf6cd00adf30ab0162320322575e434`, the commit of branch
  `legion/INFRA-4115` that merges `main` `cafc84bebac1` into `58823cf99b2a`. `main`'s #6426
  ("docs: the words of #5611 that are still false on main"), which this merge brought in, changed
  one sentence of each of the two files. In `architect-common.md` it changed a sentence of the
  base's paragraph on the choice of an agent (line 4 at the base): "kept until the issue leaves
  the workflow or later for its retro" became "kept after the issue leaves the workflow too". The
  change writes its own paragraph in place of that one, so the merge's one conflict was there: the
  resolution keeps the change's paragraph (line 6 at the head) with #6426's words in its sentence
  "This release gives each role one agent per issue, kept after the issue leaves the workflow too,
  so it cannot carry that choice out yet; …" (`git show --remerge-diff e22f8494dbf6`). So the
  patch's removed line and its added line both carry #6426's words, and E's drop text of that
  paragraph takes them too. In `plan.md` it changed the bullet "This release gives each role one
  agent for each issue, …", outside the change's lines (line 25 at the base, 32 at the head): "the
  session that role keeps until the issue leaves the workflow" became "the session that role
  keeps after the issue leaves the workflow too", and `plan.md` merged with no conflict. The merge
  `58823cf99b2a` merges `main` `535f64ce5325` into `4bc38640de74`: `main`'s #6297 and #6410,
  which it brought in, change neither file. The merge `42755fbd74db` before `4bc38640de74` merges
  `main` `8d354c25fb1e` into `bdb4587cce42`. `main`'s #6386, which this merge brought in, changes
  no prompt or skill. The merge `f9c72136be0f` before
  `bdb4587cce42` merges `main` `36267ca7f326` into `55f7449e7400`. `main`'s #6133 changed the
  `phase-finished` paragraph of `architect-common.md` outside the change's lines (line 41 at the
  base, 43 at the head) and added the `owner-step` paragraph after it (line 44 at the base, 46 at
  the head), and this merge brought them in. The merge `f199155b05f9` before `55f7449e7400`
  merges `main` `9504b010a246` into `da4b657fc9a2`. Six of `main`'s commits changed
  `architect-common.md` outside the change's lines, and this merge brought them in: #6207 changed
  the `phase-finished` paragraph (lines 41-42 at the base, 43-44 at the head), #6233 wrote three
  paragraphs in place of the `checks-red` paragraph (lines 54-86 at the base, 56-88 at the head),
  #6192 changed four sentences of the second of them (lines 73-76 at the base, 75-78 at the
  head), #6353 changed the paragraph "The remedy on that third case, …" (line 98 at the base, 100
  at the head) and added the paragraph "Never wait for, watch or poll CI or a pull request …"
  (line 102 at the base, 104 at the head), #6244 added the `merge-window` paragraph (line 104 at
  the base, 106 at the head), and #5879 added the `claim-write-refused` paragraph (line 132 at the
  base, 134 at the head). The merge `3d4007105cbe` before `da4b657fc9a2` merges `main`
  `3201a5781bc9` into `02c271b83abe`. `main`'s #6198 changed the `children-first` paragraph of
  `architect-common.md` outside the change's lines (line 118 at the base, 120 at the head), and
  this merge brought it in. Commit `639918356d03`, the commit
  after `99526a60ac79`, changes one sentence of the owner's paragraph on the choice of an agent
  (line 6 of `architect-common.md`) and the parenthesis of the `plan_task` example of `plan.md`
  (lines 19-20 at the head), and the commit after it, `02c271b83abe`, takes them into E's two drop
  texts and into the copies of `controls/pr-4902-head/`. The merge `c56e8876f4e3` before
  `639918356d03` merges `main` `b32d942f993b` into `faae0adc9683`. `main`'s #6153 changed two
  paragraphs of `architect-common.md` outside the change's lines, the `checks-red` notice and the
  waits that wake a released role (lines 54 and 112 at the base, 56 and 114 at the head), and this
  merge brought them in. Commit `ef2a447ab588` changes two of the three sentences that commit
  `c1dc35d990d1` added to the owner's paragraph on the choice of an agent (line 6 of
  `architect-common.md`); `b700abb20d11`, the commit before `ef2a447ab588`, added the three
  sentences to form E's drop text of that paragraph. `main`'s #5630 changed a sentence of the
  base's paragraph on the choice of an agent: the merge `f96bc2eccdcb` before the head takes its
  words into the change's paragraph, and commit `6bb0f621ae9a` takes them into E's drop text.
  Commit `bda048a7780f` wrote the text of `plan.md` that `ef2a447ab588` changes (blob
  `ad404ad4518604d99c0f0fe21cb3a6c88b2bc017`): commit `c5b3a64f983a` changed it, and commit
  `083436dbb740` reverted that change. `ef2a447ab588` changes the `plan_task` example (lines
  16-24) and no other line of `plan.md`.
  Commit `faae0adc9683`, the commit after `ef2a447ab588`, takes those two sentences and that
  `plan_task` example into E's two drop texts and into the copies of `controls/pr-4902-head/`.
- The base: `main` `cafc84bebac127bad948eebda632e842ba4353d6`, which
  `e22f8494dbf6cd00adf30ab0162320322575e434` merged into the branch, so the merge base of the two
  is `main` itself. Its `architect-common.md` is blob `c9ad88f071398b26a6b3f34d45757bcf21518e3c`
  and its `plan.md` blob `f28b76bd8fe85e948b0c90593b7e9f6bd285f9d0`: #6426 wrote them over blobs
  `931f30a75eb5fffc696fd1eaad8dd1b7cbdb6027` and `6fc5cb4645b6879c45ffe6550c5dbb4f369204ac` of
  `main` `535f64ce5325`, the base that `58823cf99b2a` merged before, and of `main` `8d354c25fb1e`,
  the base that `42755fbd74db` merged before. `architect-common.md` is blob `931f30a75eb5` at
  `main` `36267ca7f326` too, the base that `f9c72136be0f` merged before. #6133 wrote that blob
  over blob `fe33f9a96a63b00100b717c0b56cfe44941b9924` of `main` `9504b010a246`, the base that
  `f199155b05f9` merged before. The six commits that `f199155b05f9` brought in wrote that blob over
  blob `37007fab1193f9e6146d5d35989be16f744cfa38` of `main` `3201a5781bc9`, the base that
  `3d4007105cbe` merged before. #6198 wrote that blob over blob
  `6c6da3398c08aaddf31669e535369479945fd1c4` of `main` `b32d942f993b`, the base that
  `c56e8876f4e3` merged before. #6153 wrote that blob over blob
  `8a67f50221fa92b7159c58a8b73c4437620d1457` of `main` `7ee66be15a9b`, the base that
  `71073f8fc339` merged before.
- The command, from the root of a checkout that holds both commits:

  ```bash
  git diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ --abbrev=11 \
    cafc84bebac127bad948eebda632e842ba4353d6 e22f8494dbf6cd00adf30ab0162320322575e434 \
    -- packages/daemon/internal/prompts/go/architect-common.md
  ```

- `git apply --numstat` of the patch reads `3 1`, the same as `git diff --numstat` of the two
  commits. Its `index` line names the file's blob at the base and at the head. Its sha256 is
  `617fe3849955ac4105ef74fbdb921c396266a8c47a8dce746e5226901ec973b3`.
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
`e22f8494dbf6cd00adf30ab0162320322575e434`, byte for byte: their blobs there are
`84a240273999a9dd91d9536167ca88eee4c7ea3d` and `cff1f8882b468679ff7cee8390f7b0cccd504c4a`, and
their sha256 are `430b091f58e01cac9387facc2b5c5d3ca02afff78933f20686877d6db0339e99` and
`efa6ce446a241b50d0639fac1caf913705dbc9cab43a1d97067af84a1c003c63`. The directory keeps the name
of #4902, whose change the files hold. They are the only files the three manifests
(`owner-walk-head.txt`, `owner-walk-D.txt` and `owner-walk-E.txt`) change, and no manifest names a
commit (no `file` or `reverse` line), so rig.test.ts's rows of the manifests ("the owner-walk
manifests apply to #4902's head's two files, committed as fixtures", and "D's tree differs from
form A's tree in the patch's lines alone, at #4902's head's two files") build a repository of one
commit from them and hold each to its blob (`PR_4902_FILES`): the rows read no network and no ref
that moves. The command, in a checkout that holds the commit:

```bash
git archive --format=tar e22f8494dbf6cd00adf30ab0162320322575e434 \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The drop texts (`controls/drops/`)

Each file holds the exact bytes a `drop` line takes out, with no final newline. Where a text
starts with one or two newlines, those are the end of the line before it and the blank line after
the paragraph above it, so the file keeps one blank line between the paragraphs that stay. Each
text was read with `git show <commit>:<path>` and occurs once in its file at the change's head
`e22f8494dbf6cd00adf30ab0162320322575e434`. Each count below was read there and at `main`
`cafc84bebac127bad948eebda632e842ba4353d6`, and each line number is the text's line at the head.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head `e22f8494dbf6` | Count at `main` `cafc84bebac1` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-E-choice-paragraph.txt` | `packages/daemon/internal/prompts/go/architect-common.md` | the paragraph "For every step of every task, your own `acceptance:owner` step included, write in the task's text which agent works it, and why. …" (line 6) | E | 1 | 0 |
| `owner-walk-E-choice-sentence.txt` | `skills/legion-architect/references/plan.md` | the sentences "For every step, `acceptance:owner` included where the task has it, the agent the work needs …" and "Where this release cannot start that agent, …" of the task block's example (lines 18-25) | E | 1 | 0 |

E took out a third text until the skills trim (#5564): the bullet of `plan.md` that said this
release cannot carry out the choice of a fresh or an earlier agent, "write the choice all the same"
(lines 32-33 at the head). The trim deletes that bullet, so a drop of it occurs 0 times at any
label that carries the trim, and the Job stops building E's tree. Its drop is gone, and nothing
replaces it: at #5564's head `e42a6ceaf799`, `git grep -n -i -E 'fresh agent|agent of an
earlier|fresh or an earlier|earlier agent'` over `packages/daemon/internal/prompts`, `skills`,
`packages/pi-legion/src` and `packages/pi-shared/src` finds one line of each of the two texts E
then dropped, and no other: `architect-common.md:4`, "For each step, decide whether a fresh agent
works it or the agent of an earlier step, …", and `plan.md:11`, "For each step, a fresh agent or
the agent of an earlier step, and why.". Commit `16eba363aa98` rewrote both texts in place, commit
`25463ff115d3` rewrote them again, and E's two drop texts with them, commit `bda048a7780f` added a
sentence to each, and to E's two drop texts, commit `c1dc35d990d1` added three sentences to the
paragraph of `architect-common.md`, and the commit after it, `b700abb20d11`, added them to E's
drop text of it. Commit `ef2a447ab588` changed two of those sentences and the `plan_task` example
of `plan.md`, and the commit after it, `faae0adc9683`, takes them into E's two drop texts. Commit
`639918356d03`, the commit after `99526a60ac79`, changed one sentence of that paragraph and the
parenthesis of that example, and the commit after it, `02c271b83abe`, takes them into E's two
drop texts. `main`'s #6426 changed a sentence of the base's paragraph on the choice of an agent,
the merge `e22f8494dbf6` takes its words into the change's paragraph, and E's drop text of it
takes them too. At the change's head `e22f8494dbf6` the same grep over the same paths finds five
lines, of `architect-common.md` and of three files in `skills/legion-architect/references/`:

- `architect-common.md:6`, the paragraph E drops ("For each other step, that agent is a fresh
  agent, or the agent of an earlier step that you name, …").
- `plan.md:20`, a line of the task block's sentences E drops ("fresh agent, or the agent of a
  named earlier step of this or an earlier issue)").
- `plan.md:33`, the second line of the bullet that starts "This release gives each role one agent
  for each issue" and says "write the choice all the same", the bullet the trim deletes. E keeps
  it: `../owner-walk-E.txt` says E is the control with every choice text taken out only at a label
  that carries the trim, and a run of E at a label without it measures an owner that was still
  asked.
- `wake-routing-steps.md:7` and `wake-routing.md:32`, which name the fresh agent that runs a role
  after `session-lost` or `session-forgotten`. E keeps them too.

No unit test holds E to the texts a label of this checkout carries: a change that deletes one of
E's two texts stops the Job's build of E's tree, since `label_tree` refuses a drop it finds other
than once.

| Drop text | Its file | What it takes out | Forms that take it | Count at the change's head `e22f8494dbf6` | Count at `main` `cafc84bebac1` |
| --- | --- | --- | --- | --- | --- |
| `owner-walk-plans-read.txt` | `skills/legion-architect/references/plan.md` | the three lines of "Reading how plans went" that name `dispatch plans --project` and ask for its read (lines 87-89) | every form: A, B and C (`owner-walk-head.txt`), D and E | 1 | 0 |

Every form takes `plan.md:87-89` out, so the architect skill an owner loads names the read of
earlier plans in no form, and only the owner's prompt part can name it: D, whose prompt part names
no such read, is then a control of that part alone. The lines are three the change wrote in place
of two of `main`'s, so the text occurs 0 times at the older `main`, and no form's tree builds there.
The manifests leave the Dispatch CLI's `plans` help unchanged. `../pr-4902-head/README.md` names
what else must change with these lines.
