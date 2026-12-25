# lib/stale-plugin-baseline.sh

`stale-plugin-background.sh`, `stale-plugin-background-controls.sh` and `stale-plugin-background-limit-controls.sh` source this helper to select the same old commit before building either side, and `stale-plugin-no-install-kind.sh` sources it for its refusal of an explicit older commit and for its older commit's store migrations.
Both control scripts use that commit for their shared old tree, and `stale-plugin-background-controls.sh` also for the unfixed tree onto which it copies `HEAD`'s added contract entries.
The helper runs no fetch of its own and changes no tree, index, ref or process lifecycle; a read of a blob the partial clone lacks fetches it, as Git does, and `stale_plugin_migrations` alone writes, into the directory its caller names.
The selector's callers first fetch the complete history of `HEAD` and main with `fetch_head_and_main` from [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh); `stale-plugin-no-install-kind.sh` fetches the same history itself, and the release-pair mode fetches only the old release's commit.

```sh
stale_plugin_baseline ROOT [OLD_REV]
```

On success it sets `head_sha`, `old_sha`, `stamp` and `old_stamp` in its caller and prints nothing.
On failure it returns 1 and writes a reason prefixed `stale-plugin baseline:` to stderr; the entry scripts refuse the run with exit 2.
No output variable is assigned until selection, numeric contract reads and both stamp reads succeed.
`ROOT` must name the checkout containing `scripts/daemon-contract.sh` and `scripts/daemon-contract-order.sh`.
An empty root, empty explicit revision or wrong argument count is refused.

The repair's daemon API contract entry, the stale-plugin-drain entry, is found by its slug: a file of `packages/daemon/internal/api` named `contract_<id>_stale-plugin-drain.go`, whatever its id, so a merge that gives the entry a new id needs no change to the helper and selects the same old side.
The default selection's history read takes that name as a Git `:(glob)` pathspec, whose `*` stops at `/`; a tree's read matches it as a bash pattern, whose `*` does not.
Both take the same files because the tree read lists only the directory's direct children (`git ls-tree` without `-r`).
`HEAD`, the fixed side, must hold exactly one; the helper refuses a `HEAD` that holds none, which has no repair to prove, or several, a new id whose merge kept the old entry, naming each it found, before it selects an old side.
A kept old entry counts the repair twice in `HEAD`'s contract.

## Default selection

The helper resolves `HEAD`, `origin/main` and their merge base.
As `scripts/daemon-contract-order.sh` does, it finds the newest commit of main's first-parent history held by `HEAD`.
Only that held history supplies the repair boundary: main may have advanced beyond a pull request's head.
The boundary is the first parent of the commit that first introduces a stale-plugin-drain entry, under any id, onto that history.
For a two-parent merge, it is main's parent, not the entry commit's parent on the feature branch, which may already contain the implementation.
Later unrelated API entries do not move this boundary.

| Case | Selected old commit |
| :--- | :--- |
| Distinct merge base, contract at least 48 and below `HEAD`, before the repair | Keep the merge base |
| `HEAD` equals main | The pre-repair boundary |
| Ordinary PR with its merge base's numeric contract | The pre-repair boundary |
| Distinct lower-contract merge base that already contains the repair | The pre-repair boundary |
| Later API entries after the repair | The same pre-repair boundary, never the latest unrelated entry's parent |
| No main introduction held by `HEAD`, but a suitable pre-repair merge base | Keep that merge base |
| No suitable merge base or supported lower-contract boundary | Refuse before any build |

A merge base precedes the repair when it is an ancestor of the boundary.
Where the held main history has no introduction yet, it must instead be an ancestor of the held main commit.
The fallback is itself an ancestor of `HEAD`.
The helper refuses a root introduction with no parent, shallow or missing history, an unreadable Git result and a failed numeric contract or stamp read.

Both numeric contracts come from `scripts/daemon-contract.sh`: the greatest released contract plus the number of entry fixtures, or the earlier constant form that script supports.
Each is the number plugin packing writes into the packed `pi-legion` manifest's `legion.daemonApiVersion` ([`lib/pack-plugin.sh`](./pack-plugin.md#libpack-pluginsh)).
Stamp-string inequality is not a numeric contract difference.
Both stamps come from `scripts/daemon-contract-order.sh --stamp` and are read before any daemon, driver or plugin build.
The built binaries and installed plugin manifests still pass the entry script's separate preflight.

## Explicit commits and releases

With `OLD_REV`, the helper resolves exactly that revision and never substitutes a default.
It refuses a revision that names no commit, `HEAD` itself, a contract below 48 or the same numeric contract as `HEAD`.
Unlike default selection, the explicit path does not require a lower numeric contract or impose the default's boundary.
Once the revision resolves and is not `HEAD`, it refuses one whose tree already holds a stale-plugin-drain entry, under any id (`stale_plugin_before_repair`), since the unfixed tree and the old plugin client both stand for code from before the repair.
Both stamp reads still must succeed, and then it refuses a revision that `HEAD`'s history does not hold (`stale_plugin_ancestor`): the fixed side's boot migrates the old side's store as an upgrade does, so an old side `HEAD` did not grow from would give it a store that `HEAD`'s history never made.

```sh
stale_plugin_before_repair ROOT REV
stale_plugin_ancestor ROOT REV
```

The first returns 1, writing the same prefixed reason and naming each entry it found, where `REV`'s tree holds a stale-plugin-drain entry under any id or Git cannot read whether it does.
The second returns 1, writing the same prefixed reason, where `REV` is not an ancestor of `HEAD` or Git cannot read whether it is.
`stale-plugin-no-install-kind.sh` refuses its own `--old-commit` with both.

Published release-pair mode calls no selector.
It retains the release downloads, integrity checks, main-only run and published-build preflight of [`stale-plugin-background.sh`](../stale-plugin-background.md#stale-plugin-backgroundsh), and calls `stale_plugin_migrations` alone, on the commit the old release's `legion version` names.

## The old side's store migrations

```sh
stale_plugin_migrations ROOT REV DIR
```

takes `REV`'s `packages/daemon/internal/store/migrations` directory into `DIR`, which it makes, with `git archive`, so the partial clone fetches the blobs it lacks.
Those files, by name, are the migrations a daemon built from `REV` applies at its boot, and the drivers apply them before that daemon boots, with the few `HEAD` migrations their seed needs that only create functions of `legion_` names no other `HEAD` migration creates, which the old daemon never calls, or add a column with a constant default and no constraint but not null that it never names (`seedMigrations`, `internal/daemon/older_side_store_test.go`).
`TestEachSeedMigrationAddsOnlyWhatTheOlderDaemonNeverReads` holds each entry to those two forms by reading `HEAD`'s SQL alone, so that every supported older side never calls such a function, and reads and writes a table that gains such a column only by named columns, is checked by hand for each new entry.
An older side works only if its store then holds every column the `HEAD` seed writes or reads: one from before the `HEAD` migrations that add such a column, which `seedMigrations` cannot take, fails at the drivers' seed with SQLSTATE 42703.
A migration's version names when it was written, not when it merged, so `HEAD` can hold one numbered below `REV`'s newest that `REV`'s tree lacks; the fixed side's boot applies each migration its build embeds that the store does not record.
It returns 1, naming why, where `REV`'s tree holds no store migration or the archive fails.
