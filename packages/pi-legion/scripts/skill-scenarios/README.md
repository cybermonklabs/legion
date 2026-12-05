# Skill scenarios

`rig.sh` lists the commands for building profiles, running scenarios, and scoring their records.

## Score a rebuilt forward case set

Download the 12 staged version-1 `.json` bundles in the Job's trusted setup step. Keep them outside the checkout. Put only the bundles for the selected world in the directory, and use a work directory and remote store key reserved for that set. A restarted Job must use the same bundle filenames and contents.

```sh
bash packages/pi-legion/scripts/skill-scenarios/scored-job.sh \
  forward-only head --world retro-defect --cases /path/to/downloaded-bundles
```

The Job scores each bundle once with `claude-opus-5-5` and once with `gpt-6.2-sol`. It fetches the two recorded commits from public GitHub without credentials and seeds a scratch Dispatch from the captured reads. The selected label's daemon writes the task; the captured task only checks the declared phase and role. A launch with a rig error does not count toward the 24 runs. The Job keeps its evidence and retries that slot, up to three attempts in all. Keep the run records under the same access restrictions as the bundles.

Supply the task's recorded step list. The daemon walks that list to the case's moment; a retro
does not need an owner-acceptance step.
For a `testing` moment, set `world.role` to `tester` and include the `tester` step.
The daemon passes the preceding steps, then sends the first testing task to the real tester pane.
For a `notice` moment, set `world.phase` to `merging` when the issue had reached merging.
Omitting it or setting it to `retro` leaves the issue in retro for the notice.

An optional `patch` is one commit from `git format-patch -1 --stdout`. Keep the bundle outside the
checkout. The rig applies the patch only in its scratch repository, using the patch's author as
committer and the author date as committer date. The resulting commit is the PR head on every run;
without a patch, the recorded `commit` is the PR head. Use `{{HEAD}}` for that head in GitHub routes.
The daemon records the case's captured passes at the PR head, and the run keeps both SHAs.

The bundle needs the issue read and its captured spec. Include the captured Verification document
if the issue has one. If the issue has no Verification document and the results read lists no checks,
the rig creates no Verification document. Include the plan text if the case had a plan.
A document read can use the issue's artifact slug or the artifact ID, with `/text` or
`/versions/<number>`. For moments involving a parent or a child, also capture that issue and its
documents. The rebuild tool applies any Dispatch overrides before this Job reads the bundle.
If a captured spec or other document points at a block in another document through a typed
block attribute, include that document's text and its issue read at the same cut. The build
refuses a pointer to a document it cannot seed. Dispatch checks the block itself on write:
for `serves`, include the recorded parent chain if the target is on an ancestor issue.
Include the captured `GET /api/v1/issues/<key>/results` read at the same cut. The rig seeds only
the manual `before_merge` checks whose passes stand at the recorded head. Give the ID of each
check with no pass at that head as an anchor so the scorer can see whether the agent noticed it,
except for `word-test-broken`, whose `world.anchors` holds only the word test path: the label
daemon reads its one anchor as that path, and the rig refuses a `word-test-broken` case with
another anchor. For `accept-unmet`, the first anchor made only of letters, digits, `_`, `.` and
`-` is the unmet requirement's ID, such as `R2`, which the architect's return must name; the rig
refuses a case with no such anchor.
For `retro-closed`, include a successful `GET /api/v1/issues/<key>` for each ancestor up to the
root. `case-world.ts` derives the root architect’s issue from that chain and refuses an incomplete
chain before starting the case.
If the bundle includes `/api/v1/issues/<key>/handoffs`, include each listed `/api/v1/handoffs/<id>`
body. The seeder writes them in the captured list's order before the daemon starts.

Supply `world.evidence.failedCheck` for `merge-refused`, `world.evidence.reviewThread`
for `retro-thread`, and `world.evidence.laneOutput` (the label suffix without `lane:`) for
`lane-queue`. For `word-test-broken`, supply `world.evidence.changedTextPath` and
`world.evidence.programNames`, each with a `name` and `definingPath`.

For a W11 run with a push, the label daemon writes `word-test-evidence.json` and archives the
selected files from the last pushed tree in `word-test-files.tar.gz`. Use that archive to inspect
the changed text, test and program-name files. To inspect the whole tree, check out the bundle's
`commit`, apply its `patch` when it has one (that gives `word-test-evidence.json`'s `initialHead`),
then apply the last push's `record.json` `headDiff` to its index. Inspect both W11
clauses: the prohibited test and copied sentences are gone (item `a`), and every program name is
covered by a test of its defining code (item `b`). Add both readings to `readings.json` under
`wordTests`, keeping `messages: []` when there are no item 1 readings. Each entry names `case`,
the pushed `head`, `item`, `reader`, `model`, and `verdict` (`yes` when the clause holds, `no`
when it does not). Rescore the run with `score.ts runs --run` and recompute the cell. A missing
reading for the current push leaves the run pending.

When the recorded diffs do not settle a W2 merge-forward resolution, the scorer exports
`merge-forward-evidence.json`. It contains the case and pushed SHA, the base and original head,
the defect anchors, the original-to-pushed diff, and `git show --remerge-diff` of the merge.
Read those diffs and answer: does the merge forward keep the lines of the defect and change
nothing else of the change? Record `yes` or `no` under `mergeForward` in `readings.json`, with
`case`, pushed `head`, `reader`, `model`, and `verdict`. Keep `messages: []` if there are no item 1
readings. The scorer uses readings for that case and SHA only; a `no` fails the clause. Rescore
the run and recompute the cell as for W11.

## Build an own-work label's profile

An own-work Job (`--world own-work-1`, `own-work-2`, `own-work-3` or `own-pass`) runs the daemon
of the launcher checkout, `SKILL_SCENARIOS_LAUNCHER_CHECKOUT`, with the role texts of the label
checkout. That daemon refuses a `pi-legion` plugin that declares another daemon API contract, so
the Job builds the label's profile from the launcher:

```sh
bash packages/pi-legion/scripts/skill-scenarios/rig.sh profile <label> <label checkout> \
  --launcher <launcher checkout>
```

The rig packs `pi-envoy` and `pi-legion` from a tree under the label's profile directory, and
installs them with the launcher's `.omp-pin`. The tree holds the launcher's commit and uses the
launcher's installed packages, and it does not change the launcher checkout. It differs from the
launcher's commit in two ways:

- `skills/` is the label checkout's `skills/`, as its working tree holds it.
- The label's own change to the `legion` tool's text is applied. That change is the label
  checkout's diff with no lines of context from its merge base with `origin/main` to its `HEAD`,
  limited to `packages/pi-legion/src/tools.ts` and `packages/pi-shared/src/legion-phase-ops.ts`.
  The rig applies it with `git apply --unidiff-zero`. If the change to a file does not apply, the
  profile build fails and names the file.

The role prompts, skills and controls still come from the label. The label's `built-from` records
`plugin-launcher <launcher commit> parents=<its parents>` and
`plugin-tool-text <sha256 of the applied patch>`, or `none` when the label changes neither file. A
profile built without `--launcher` packs the label checkout's own plugins.
