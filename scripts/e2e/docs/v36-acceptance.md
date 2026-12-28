# v36-acceptance.sh

The integrated acceptance of the v36 forward repair: it runs every case of the repair's acceptance on one combined revision and pinned commits, and writes one verdict per case.

```sh
bash scripts/e2e/v36-acceptance.sh --repair-commit <combined revision> --compat-commit <compatibility image commit> \
  [--fixtures <directory of dumps>] [--cite <leg>=<file>]... [--lineage <name>=<commit>]... \
  [--old-commit <predecessor>] [--release-commit <published release>] [--pg-bin /usr/lib/postgresql/18/bin] \
  [--gh <path of the real gh>] [--evidence <new or empty directory>] [--cases <case>,...]
```

Tools: `bash`, `git`, `go`, `jq`, `setsid`, `sha256sum`, `tar`, `curl`, `python3`, `tmux`, `psql`, `pg_restore`, `unshare`, `od`, `rev`, `awk`, `find`, `bun`, `basename`, `cat`, `chmod`, `cp`, `cut`, `date`, `dirname`, `env`, `grep`, `head`, `id`, `mkdir`, `mktemp`, `mv`, `paste`, `pgrep`, `ps`, `rm`, `sed`, `seq`, `sh`, `sleep`, `sort`, `stat`, `tail`, `tee`, `touch`, `tr`, `wc`, `xargs`.
Cases: `contracts`, `normal-start`, `released-control`, `preserve`, `stopped-claim`, `census`, `precheck`, `precheck-late-old-write`, `already-applied`, `old-writer`, `interrupt`, `downgrade-refused`, `rollback-compat`, `rollback-old`, `reports`, `old-clients`, `plans`, `snapshot-recovery`.
`Tools:` holds the entry's own commands and those of the two scripts it runs, [`v36-forward-repair.sh`](v36-forward-repair.md) and [`store-precheck.sh`](store-precheck.md), so that a build Job looks for each before the entry starts; `ip` is not among them, as the entry can give the rig `busybox ip` (below).

It runs no container.
The run exits 0 only when every selected case is PASS.

## Inputs

Each input can come from the environment instead of a flag, because a [`daemon-go-job.sh`](daemon-go-job.md#script-steps) script step passes no argument: `V36_ACCEPTANCE_REPAIR`, `V36_ACCEPTANCE_COMPAT`, `V36_ACCEPTANCE_OLD`, `V36_ACCEPTANCE_RELEASE`, `V36_ACCEPTANCE_FIXTURES`, `V36_ACCEPTANCE_CITE` and `V36_ACCEPTANCE_LINEAGE` (entries separated by `;`), `V36_ACCEPTANCE_PG_BIN`, `V36_ACCEPTANCE_GH`, `V36_ACCEPTANCE_EVIDENCE` and `V36_ACCEPTANCE_CASES`.

- `--repair-commit` and `--compat-commit` — required

  the combined revision under test, and the commit of the compatibility image it rolls back to.

- `--old-commit` and `--release-commit` — optional

  the predecessor, `6ca8f1c4c98f4547a9dddac43fe78d7b6ea19865` by default, and the published `legion-v36.0.0`, `6f5b53e5f8139697421cbaee3fdd6047d515b40d` by default.

- `--fixtures` — optional

  the `<name>.dump` stores that old daemons left through their own paths, which [`store-precheck.sh`](store-precheck.md) reads as its `fixture-<name>` cases.
  Without it, those legs are UNKNOWN.

- `--cite <leg>=<file>` — optional, repeatable, for the legs `v34-physical-inverse`, `v35-compat-boot` and `v35-downgrade-refused`

  the verdict of a real-writer rollback run that another run executes once for every slice.
  The file is a JSON object with `verdict` (`PASS`, `FAIL` or `UNKNOWN`), `reason`, `commit` (the repair commit that run used), `evidence` (the paths of the artifacts it rests on) and optionally `firstFailingLine`.
  The entry copies it into the evidence and records its SHA-256; it does not run the case again.
  The leg takes the cited verdict only when the file names evidence and a commit whose `packages/daemon` tree is the repair commit's; otherwise, and without `--cite`, the leg is UNKNOWN.

- `--lineage <name>=<commit>` — optional, repeatable

  a commit that the combined revision carries a part of, recorded in `pins.json` with whether it is an ancestor of the repair commit, for a part taken by cherry-pick.

- `--gh` — optional

  the real GitHub CLI, which [`v36-forward-repair.sh`](v36-forward-repair.md) gives the old daemon under `--workflow`: `/usr/local/libexec/gh-real` where it exists, else the `gh` on `PATH`.

- `--evidence` — optional

  an absent or empty directory, `$TMPDIR/v36-acceptance-evidence` by default, so that a build Job archives it.

- `--cases` — optional

  a comma-separated subset; every other case is reported UNKNOWN, as not run.

Each commit that does not resolve in the checkout is fetched from `origin` by its name.

## The legs of each case

A case is made of legs.
Each leg is one result of one instrument:

- `driver <case>` — the case of that name in one run of [`v36-forward-repair.sh`](v36-forward-repair.md) with `--repair-expects convert --workflow`, the bare candidate `8b17ae04` and the release as control commits, and the contracts `2f32bb827b3b2=396`, `6ca8f1c4=411`, `8b17ae04=428` and `16bde522=428`

- `rig <case>` — the case of that name in one run of [`store-precheck.sh`](store-precheck.md), with a clean worktree of the combined revision as its candidate tree and, with `--fixtures`, one `fixture-<name>` case per dump

- `go <package> <test>` — one Go test of the combined revision, run with `go test -run` against a PostgreSQL cluster of the entry's own, in process on the real server

- `cited <leg>` — the verdict that `--cite` names, counted only on the repair commit's `packages/daemon` tree

- `not run` — a leg the design asks for that no instrument runs yet, which is always UNKNOWN, with its reason and the slice that owns it

| Case | Legs |
| --- | --- |
| `contracts`, `normal-start`, `released-control`, `preserve`, `stopped-claim` | `driver` of the same name |
| `census` | `driver census`, `rig second-project`, `rig boot-late-finding` |
| `precheck` | `rig clean`, `loopback-proxy`, `iam-proxy`, `unreachable-proxy`, `wrong-password`, `missing-file`, `invocation`, `unknown-before-refusal`, `server-error-filter`, `leak-scan` and each `fixture-<name>`; not run: the obsolete-holds recovery on a real finding |
| `precheck-late-old-write` | `rig boot-late-writer`; not run: the late hold of a joined tester and reviewer |
| `already-applied` | `rig already-applied`; not run: the repair booted on an already-applied copy |
| `old-writer` | four `go` store tests of a write beside the conversion, the leader admission test; not run: a gated write of the old binary held at the fence |
| `interrupt` | six `go` store tests of a conversion or downgrade killed or with its commit reply lost; not run: the repair binary killed at each point |
| `downgrade-refused` | `cited v35-downgrade-refused`; five `go` store tests and one `legion store downgrade` test of a refused downgrade; not run: the downgrade on a daemon-produced store with an open operator pause |
| `rollback-compat` | `cited v35-compat-boot`; the `go` tests of the embedded versions and of a rollback from a conversion killed after its commit |
| `rollback-old` | `cited v34-physical-inverse`; five `go` store tests of the downgrade to the predecessor and of an upgrade after it, and the `legion store downgrade` test |
| `reports`, `old-clients` | not run |
| `plans` | not run: the driver produces two of the four plan stores with the old daemon, and no case boots the repair on them |
| `snapshot-recovery` | not run: a private job this entry cannot reach |

`case_table` in the script holds the exact list.

## How a case is judged

A leg is PASS or FAIL only when its instrument wrote a result for it that says so; a receipt that is missing or does not parse, a test that skipped or reported nothing, and a leg nobody runs are UNKNOWN.
A case is FAIL when any leg fails, UNKNOWN when any other leg is not PASS or it has no leg, and PASS only when every leg passed.
A case the run did not select is UNKNOWN.
A Go package that failed before a test reported a result fails that test's leg.
A cited verdict counts only when it names its evidence and ran on a commit whose `packages/daemon` tree is the repair commit's; a run on another tree is UNKNOWN, and its reason names both trees and says what it read there.
`lib/v36-acceptance-verdicts.test.sh` feeds each of these rules a result that must pass and one that must not.

## What it keeps

The evidence directory holds:

- `cases/<case>.json`: the verdict (`format` `v36-acceptance/1`), its reason, the owner, the first failing line, each leg with its verdict, reason, first failing line and evidence paths relative to the directory, and the pins

- `pins.json`: each commit, the contracts, whether the compatibility commit is an ancestor of the combined revision, each `--lineage` commit, the commit of the checkout that ran the entry, the SHA-256 of the three scripts, of each fixture and of each cited verdict

- `summary.json`: each case's verdict and reason, the exit status and how each run ended

- `driver/` and `driver.log`, `rig/` and `rig.log`, `go/<package>.json` and `go/<package>.log`, and `cited/`

Where `ip` is missing and `busybox` is there, the rig runs with an `ip` that runs `busybox ip`, and `rig-ip.txt` says so.
Each run writes the name of every case to `LEGION_E2E_CASE_RECEIPTS` when that is set.
The entry removes its worktree, its PostgreSQL cluster and its work directories at every exit.

## As a build Job

From a checkout of the combined revision, with the fixtures added by `--patch` under a path of the tested tree:

```sh
LEGION_BUILD_JOB_SETTINGS=<settings> bash scripts/e2e/daemon-go-job.sh --ref <combined revision> --patch <patch> --no-nats \
  --step 'script:scripts/e2e/v36-acceptance.sh' \
  --env V36_ACCEPTANCE_REPAIR=<combined revision> --env V36_ACCEPTANCE_COMPAT=<compatibility image commit> \
  --env V36_ACCEPTANCE_FIXTURES=<path of the dumps in the tested tree> \
  --deadline 14400 --disk 60Gi --out <new directory>
```
