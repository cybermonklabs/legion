# lib/outbox-unreadable-overlay.go

This program is called by [`lib/outbox-unreadable-two-builds.sh`](outbox-unreadable-two-builds.md).
It parses a Go source file's imports, rewrites imports under the head daemon's prefix to the base daemon's prefix, and writes a copy.
Other source bytes stay unchanged.
