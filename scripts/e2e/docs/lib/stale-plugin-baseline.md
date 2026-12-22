# lib/stale-plugin-baseline.sh

`stale-plugin-background.sh`, `stale-plugin-background-controls.sh` and `stale-plugin-background-limit-controls.sh` source this helper to select the same old commit before building either side.
Both control scripts use that commit for their shared old tree, and `stale-plugin-background-controls.sh` also for the unfixed tree onto which it copies `HEAD`'s added contract entries.
The helper fetches nothing and changes no tree, index, ref or process lifecycle.
Its callers first fetch the complete history of `HEAD` and main with `fetch_head_and_main` from [`lib/live-daemon-proof.sh`](./live-daemon-proof.md#liblive-daemon-proofsh).

```sh
stale_plugin_baseline ROOT [OLD_REV]
```

On success it sets `head_sha`, `old_sha`, `stamp` and `old_stamp` in its caller and prints nothing.
On failure it returns 1 and writes a reason prefixed `stale-plugin baseline:` to stderr; the entry scripts refuse the run with exit 2.
No output variable is assigned until selection, numeric contract reads and both stamp reads succeed.
`ROOT` must name the checkout containing `scripts/daemon-contract.sh` and `scripts/daemon-contract-order.sh`.
An empty root, empty explicit revision or wrong argument count is refused.

## Default selection

The helper resolves `HEAD`, `origin/main` and their merge base.
As `scripts/daemon-contract-order.sh` does, it finds the newest commit of main's first-parent history held by `HEAD`.
Only that held history supplies the repair boundary: main may have advanced beyond a pull request's head.
The boundary is the first parent of the commit that first introduces `packages/daemon/internal/api/contract_20261222033858_stale-plugin-drain.go` onto that history.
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
Stamp-string inequality is not a numeric contract difference.
Both stamps come from `scripts/daemon-contract-order.sh --stamp` and are read before any daemon, driver or plugin build.
The built binaries and installed plugin manifests still pass the entry script's separate preflight.

## Explicit commits and releases

With `OLD_REV`, the helper resolves exactly that revision and never substitutes a default.
It refuses a revision that names no commit, `HEAD` itself, a contract below 48 or the same numeric contract as `HEAD`.
Unlike default selection, the explicit path does not impose the repair boundary or require a lower numeric contract.
Both stamp reads still must succeed.

Published release-pair mode calls no selector.
It retains the release downloads, integrity checks, main-only run and published-build preflight of [`stale-plugin-background.sh`](../stale-plugin-background.md#stale-plugin-backgroundsh).

## Regression fixtures

`scripts/e2e/lib/stale-plugin-baseline.test.ts` sources the real helper in scratch Git repositories and runs copies of the actual numeric-contract and stamp scripts.
Its children use `@legion/test-fixtures`' isolated home, real Git binary and PATH of host programs, without the caller's Git configuration or live workspace environment.
The cases assert the selected commit, its unrepaired fixture content and the actual stamps, not selector source text.
They cover nightly main, same-contract PRs, retained pre-repair merge bases, later contracts, a two-parent main introduction, numeric fixture counts, exact overrides and named failure boundaries.
No fixture builds a daemon or starts a live proof.
