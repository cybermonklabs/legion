# Committed patches and drop texts of the label manifests

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`file`,
`reverse`, `patch`, `unpatch`, `drop`, `replace` and `tree`; see `scored-runs-contracts.ts`,
`parseManifest`). This file names the commits each committed patch and each drop text was read
from. A path in a manifest is relative to the label's tree; a patch or a text file is relative to
`packages/pi-legion/scripts/skill-scenarios/`.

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

## `fix-judge-red.patch` (`controls/fix-judge-red.txt`)

The rule that a fix writes a red down before it runs the failed job once more, as the role texts of
#6129's head hold it. The patch was built at the issue branch's commit
`bab26ae9147d1b494652dd1bc1948592f93370ac` ("INFRA-5392: carry the pull request to a run of the
envoy Go lanes"), an empty commit over `994bb2a01244df2aea33a1a57616c4588120abf7`, so the two have
one tree. It stands in five files:

- `skills/legion-worker/references/red-at-the-head.md`: the page of the rule, whole.
- `skills/legion-worker/SKILL.md`: the link to that page.
- `skills/legion-worker/references/results.md`: the line that sends a red check at the head to that
  page.
- `packages/daemon/internal/prompts/go/implementer.md`: the sentences that
  `084f5441bf43575cf1e4ab0caf39afcb7f8d4800` ("feat(legion): a fix writes a red down before it runs
  the failed job once more") wrote in three paragraphs. Line 7 has the read of the failed log and
  whose failure it is, and the fix that commits nothing. Line 9 has that page's waits, which are
  the exception to never waiting for CI. Line 10 has what a failure outside the change gets in a
  step's own work.
- `packages/daemon/internal/prompts/roles/implementer.md`: the two parts that the head wrote. Line
  54 has the wait for the re-run at a fix's end. Line 58 has the `redAtTheHead` key of the
  `implement` body.

The patch is the change from the control's copy of each file to the head's. The control of
v-fix-judge, the label `ctl-red`, takes it out of the head with `unpatch`. Each control copy is the
head's text with exactly those parts put back to the text they replaced, and every other byte is
the head's:

- The three paragraphs of `go/implementer.md` are as they were at that commit's parent,
  `3b68ee53253ed5500ed5fd8d8412bde0cc486910`, except for the take-command words on line 7. The
  head's text fix changed those words, and they are not part of the rule.
- The two parts of `roles/implementer.md` are as they were before the head changed them. The
  take-command words on line 54 stay the head's.
- `SKILL.md` and `results.md` are as they were at that commit's parent. At the head, the commit's
  text is the only change in either.
- There is no `red-at-the-head.md`.

So `ctl-red`'s tree is the head with the rule taken out of the role texts, and nothing else.
Changelog fragments are not role texts, so the patch leaves them out.

Two patches came before this one. The first was the commit's own change of four files. It left the
two parts of `roles/implementer.md` in, and it stopped applying in reverse at the head
`e0cb4baac7722308cc500435f1ba34d89fcb16e3`, because that head's text fix ("docs: the texts of the
fix say what the code does") changed line 7 of `go/implementer.md`. The second was built at
`e0cb4baac772` from that head's files and the parent's text, as the list above says. It stopped
applying in reverse after the forward merge of INFRA-4843 at `a5340581f7f1` (`0b1c50a9acfb`), which
brought #5630's words on an issue's close and its retro (`86e5919d3027`). They changed lines 5 and
15 of `go/implementer.md`, and line 5 is a context line of the patch's hunk; they changed lines 26
and 32 of `roles/implementer.md` too. None of those lines is the rule's. So this patch adds and
removes the same lines as the second, byte for byte; only that context line and the two `index`
lines of the `implementer.md` files differ.

- How it was made: in a scratch directory, each head file came from
  `git show bab26ae9147d1b494652dd1bc1948592f93370ac:<file>`. Each control copy was the second
  patch's control copy (`git show e0cb4baac7722308cc500435f1ba34d89fcb16e3:<file>` with the second
  patch taken out by `git apply -R`) with the merge's lines put in: `git diff -U0` of the five files
  from `e0cb4baac772` to `bab26ae9147d`, applied with `git apply --unidiff-zero`. Then, in a scratch
  repository with one commit of the control copies and a second commit of the head's files:

  ```bash
  git -c core.abbrev=11 diff --no-color --no-ext-diff --src-prefix=a/ --dst-prefix=b/ HEAD~1 HEAD
  ```

- `git apply --numstat` of the patch reads `3 3`, `2 2`, `2 0`, `121 0` and `1 1`, in the order
  `go/implementer.md`, `roles/implementer.md`, `SKILL.md`, `red-at-the-head.md`, `results.md`. This
  is the same as `git diff --numstat` of the two scratch commits. Its sha256 is
  `a30c1d7cebba43276806311faae6b6d9cefaf356dfcf663c48266fffc9db15f7`.
- `git apply --cached -R --check` of the patch passes on an index of `bab26ae9147d` and of
  `994bb2a01244`. It fails on an index of `e0cb4baac772`, which lacks the merge's line 5 of
  `go/implementer.md`, and on an index of `084f5441bf43`, which holds neither the head's text fix
  nor its parts of `roles/implementer.md` (`patch does not apply` for both `implementer.md` files).
- At `bab26ae9147d`, `rig.sh label-tree ctl-red bab26ae9147d1b494652dd1bc1948592f93370ac
  controls/fix-judge-red.txt` and then `rig.sh unpatch-holds ctl-red
  controls/patches/fix-judge-red.patch` both pass. Each of the four files left in the tree equals
  its control copy byte for byte, and the tree has no `red-at-the-head.md`.
- Against `084f5441bf43^`, the tree's `SKILL.md` and `results.md` are the same, byte for byte. Its
  `go/implementer.md` differs on line 7 in the take-command words alone (the head's text fix), and
  on lines 5 and 15 (the merge's). Its `roles/implementer.md` differs on line 54 in the
  take-command words alone (the head's text fix), and on lines 26 and 32 (the merge's). No other
  line differs.

The rig holds the patch against the label's own commit when it builds the control's tree
(scored-job.sh runs `rig.sh unpatch-holds` on it), so `ctl-red` differs from that commit in the
patch's lines alone. If a later commit of the label changes one of those lines, the patch no longer
applies in reverse, and the Job stops before any run.

## #4902's head's two files (`controls/pr-4902-head/`)

`architect-common.md` and `plan.md` are `packages/daemon/internal/prompts/go/architect-common.md`
and `skills/legion-architect/references/plan.md` at #4902's head
`6b0ece5c101b1d63bec807f90417a6c75bb0870f`, byte for byte: their blobs there are
`f77cd71515fd18717867424b23ab9994cd725504` and `15df444d14aa31cdfc192f83a047fc93164550d7`, and
their sha256 are `f3326fd35d71d2653b68c7c8ebb84dc06e4d0854506578db7989874b4a615c92` and
`d8b2e5e0ef4eb9930dd263f8512ab9297b3145c37ae760e08ec3417d16d4c93a`. They are the only files the
three owner-walk control manifests change, and none of the three names a commit (no `file`,
`reverse` or `tree` line), so rig.test.ts's rows of the manifests ("the owner-walk manifests apply
to #4902's head's two files, committed as fixtures", and the D row after it) build a repository of
one commit from them and hold each to its blob: the rows read no network and no ref that moves.
The command, in a checkout that holds the commit:

```bash
git archive --format=tar 6b0ece5c101b1d63bec807f90417a6c75bb0870f \
  packages/daemon/internal/prompts/go/architect-common.md \
  skills/legion-architect/references/plan.md | tar -x -C <dir>
```

## The drop texts (`controls/drops/`)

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
