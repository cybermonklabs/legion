# lib/stale-plugin-overlay.sh

The read of a stale-plugin overlay's header.
Sourced, never run: it defines `overlay_target`, sets no variable, and needs nothing of its caller's.

```sh
. "$root/scripts/e2e/lib/stale-plugin-overlay.sh"     # sourced, never run
target=$(overlay_target "$overlay")
[ -n "$target" ] || refuse "$overlay does not open with '// stale-plugin overlay of <path>'"
```

An overlay's first line is `// stale-plugin overlay of <path>`, where `<path>` is the repository path of the Go file the overlay replaces or adds.
`overlay_target FILE` prints that `<path>`.
It prints nothing where the first line is not the header, where `<path>` names no `.go` file, or where it holds `..`, which could climb out of the tree the overlay is laid over.
Each caller refuses an overlay it prints nothing for.

[`stale-plugin-background.sh`](../stale-plugin-background.md#stale-plugin-backgroundsh) reads its `--overlay` with it, and [`stale-plugin-background-controls.sh`](../stale-plugin-background-controls.md#stale-plugin-background-controlssh) reads each arm's overlay with it before the arm's run.
