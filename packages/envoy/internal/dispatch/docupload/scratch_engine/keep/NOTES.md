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
