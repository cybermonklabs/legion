# Scratch of the uploads task, for a new pod

Set up in a new pod, in `$TMPDIR/up`:

1. `git init lean`, then in it `git remote add origin https://github.com/cybermonklabs/legion` and a shallow, filtered fetch of `infra-8402/uploads-real`. Check with `git rev-parse --absolute-git-dir` first that the directory is `lean`, not the clone that all roles share.
2. Copy this directory's files to `$TMPDIR/up`. Write the head of the branch to `base`. Make the empty directories `new2` and `root` and the empty file `deleted`.
3. `new2` holds edited files of `packages/envoy/internal/dispatch/`, `root` those of the repository. `wip.sh '<message>'` commits and pushes both.

Runs:

- `start.sh <dir> <minutes> [quick.sh]` starts a Job that runs each new commit of the branch. Without `quick.sh` it runs the scripts that `../what` names.
- `small.sh <dir> '<command>'` runs one command.
- `rd.py <log> <commit> '<section>'` prints one section of a log, `wake.sh <log> <commit> '<section>'` ends when it begins.
- Each run copies its log to `gs://theorem-build-io/out/legion/<run>/pod.log`.

Drafts: `c2.md` (comment for the edits), `body2.md` (pull request), `m_edits.txt` (message for the edits task).

## State when the pod was replaced at 14:08 UTC on 2 January

- Full round of `8e28369812`, run `20270102T133139Z-8e28369812e4-3eeb`, pod `legion-rt-f7fx4` in the build cluster: every section up to `docs, go` passes but the count in `TestTheGoCopyCountsWhatTheEditorsCodeReadsOfAnUpload`, repaired since. `docs as the editor`, `api`, `large` and `stretch` were not read yet.
- `bb421b5bdd` and the commit after it have not run: the edge of a comment in `engine-host.ts`, `upload_marks_test.go`, the counter's test, `withMarks` in `limits_scratch_test.go`, and the sections `q docs` and `q docs as the editor` of `quick.sh`. First: `bash start.sh quick 180 quick.sh` (no limit on the runner).
- The rough number with comments: `bash small.sh lim-marks 'LIMITS_ONLY="commented|^308 KB$|a paragraph of 15 KB$|one paragraph of 640 KB$|places of a paragraph of 15 KB$" LIMITS_COUNT=60 bash internal/dispatch/docupload/scratch_engine/limits.sh'`.

## The twins with marks (not begun on a branch)

A scratch branch from `infra-10564/measure` at `a3a038d79c`, in `packages/envoy/internal/dispatch/enginespeed`:

- `realedits.go`, `run`: after `changes := own.changes(found)`, and only with a new flag `-marks`, put marks on `ch.stored.tree.Children[ch.block]` for each change, on copies of the nodes: `proofAuthored` on each sentence by another person each time, a comment over the changed words, a suggestion beside them, five comments on a long paragraph, one suggestion over the end of the block and the start of the next. Pair the text blocks of `ch.was` and `ch.is`, and take the changed words from `textChanges` of their texts.
- `uploads.go`, `uploadParts`, for the engine's reader alone: once the changes are found, a copy of the subject whose changed blocks are `pmdoc.StripAnchorMarks` of the stored ones, timed as `take the marks off`. The server does the same (`bare` in `docupload/words.go`).
- `packages/proof-editor/src/engine-host.ts`: `#upload` and `#editBlock` take `withoutUnwrittenMarks` of the block that they are given. Build the bundle again in the Job (`bun run build-engine-bundle`) into `internal/dispatch/mdengine/engine.js`.
- The commands of the twins stand in the line `running in .` of `runs/v-twin-10.log` and `runs/w4-twin.log` of the archive on INFRA-10564 (`dispatch api --path /api/v1/artifacts/7722cfe6-e8f7-4d18-b748-6d2360dde552/versions/5`). They describe real documents: they go into a Job's command and never onto a branch.
- Four values first: all uploads, and those with 25 or more changed places, each without and with marks.
