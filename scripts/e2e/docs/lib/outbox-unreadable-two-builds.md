# lib/outbox-unreadable-two-builds.sh

Source this helper to copy a daemon driver into another source tree before building it.

```sh
. "$root/scripts/e2e/lib/outbox-unreadable-two-builds.sh"
lay_over_base "$head" "$base" internal/daemon/outbox_unreadable_live_test.go
```

`daemon_dir TREE` prints the directory containing `internal/record/outbox.go` and refuses a tree without exactly one such file.
`import_prefix TREE` finds the closest `go.mod` between that directory and the tree root and appends the directory's relative path to its module name.
`lay_over_base HEAD BASE PATH` copies the named file between those daemon directories and rewrites its daemon imports to the base tree's prefix.
It uses [`outbox-unreadable-overlay.go`](outbox-unreadable-overlay.md) to parse Go imports and preserve the rest of the file.
It leaves the source file and unrelated imports unchanged.
The helper needs Bash, `find`, `mktemp`, Go and Python 3.
