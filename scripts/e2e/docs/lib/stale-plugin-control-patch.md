# lib/stale-plugin-control-patch.sh

The rule a control patch of [`stale-plugin-background.sh`](../stale-plugin-background.md#stale-plugin-backgroundsh) is held to: a unified diff of the repository that `git apply` reads, of files under `packages/daemon/` alone, renaming and copying none.
A control arm changes the daemon alone, and the fixed side's plugins are packed from the checkout, not from the patched tree, so a hunk anywhere else would never reach the run.
Sourced, never run: it defines `control_patch_paths`, sets no variable, and needs nothing of its caller's.

```sh
. "$root/scripts/e2e/lib/stale-plugin-control-patch.sh"     # sourced, never run
paths=$(control_patch_paths "$patch") || refuse "the control patch $patch $paths"
```

`control_patch_paths PATCH` prints the paths the patch changes, one a line, in the order `git apply --numstat` names them, and returns 0.
Where PATCH breaks the rule it prints one line on stdout, why, worded to follow the patch's name, and returns 1, so each caller refuses in its own words.
It refuses:

- a PATCH that names no file (`names no file`)

- one `git apply` reads no patch in, prose or an empty file (`holds no patch git apply reads: <git's words>`)

- one that changes no file (`changes no file`)

- one that changes a path outside `packages/daemon/` (`changes <paths>, outside packages/daemon/: …`); a path git quotes, for a character it does not print bare, opens with a quote and so lies outside

- one that renames or copies a file (`renames or copies a file (<git's summary>): …`): `--numstat` names a rename's or a copy's new name alone, so a file moved into `packages/daemon/` from elsewhere would read as the daemon's, and `git apply --summary`, which names both, is read for them

git runs at `/`, outside any repository.
Run in a subdirectory of one, `git apply` leaves out of `--numstat` and `--summary` every path outside that directory and answers 0, so a caller there would read a patch of the daemon as one that changes no file, and miss a rename.

[`stale-plugin-background.sh`](../stale-plugin-background.md#for-the-control-arms) reads it of its `--control-patch` in its argument check, and [`stale-plugin-background-controls.sh`](../stale-plugin-background-controls.md#the-control-patches) and [`stale-plugin-background-limit-controls.sh`](../stale-plugin-background-limit-controls.md#the-control-patches) of each arm's patch in their `inputs` check, before anything is built.
[`lib/stale-plugin-control-patch.test.ts`](../../lib/stale-plugin-control-patch.test.ts) (`bun test scripts/e2e/lib`) drives the function over each committed control patch, a patch of two daemon files, one with a path outside the daemon, one with a path git quotes, a rename and a copy into the daemon and a rename inside it, an empty file, prose, a directory and an absent path, and a patch of the daemon and a rename read from a subdirectory of a repository that holds neither.
