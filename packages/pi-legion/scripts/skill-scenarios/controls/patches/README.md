# Committed patches, drop texts and replacement texts

`rig.sh label-tree` applies a manifest's lines to a fresh tree of the label's commit (`patch`,
`unpatch`, `drop`, `replace`; see `scored-runs-contracts.ts`, `parseManifest`). This file names the commits
each committed patch and each drop text was read from. A path in a manifest is relative to the
label's tree; a patch or a text file is relative to `packages/pi-legion/scripts/skill-scenarios/`.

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
  commits. The command writes abbreviated blob ids on the patch's `index` line (`bdfc54c2153` and
  `f77cd71515f` in the committed patch), and git picks their length from the number of objects the
  checkout holds, so in another checkout it can give other bytes. The sha256 here is that of the
  committed patch: `402486ac9f917acfb3d586a9c829502e6460d31c5b6fae27172ff9e29d66bf58`. Form D's
  controls and their scored runs use those bytes, so the patch is not made again.
- `git apply --cached -R --check` of the patch passes on an index of #4902's head, and fails on an
  index of `main` (`patch does not apply`), which holds no such paragraph.

The rig holds the patch against the label's own commit when it builds D's tree (scored-job.sh runs
`rig.sh unpatch-holds` on it): D differs from that commit in #4902's lines alone.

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
