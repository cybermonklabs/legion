The three plant commits are direct children of `e0d4e12d`. The race run packed eight shards and ran two copies per arm. The unplanted exact-head timing runs exercised the corresponding PostgreSQL cases. [race](https://github.com/cybermonklabs/legion/commit/bbb264ea5fdd5660c427f8829c4bd07078fa4616) · [p1a](https://github.com/cybermonklabs/legion/commit/259cb670434f726d4f1af46cb10a974f34d4a38f) · [p1b](https://github.com/cybermonklabs/legion/commit/b1b5e61d4e7641748222da250d0aa66a48b642df)

| Plant | What the failing assertion observed |
|---|---|
| `never-lands` | All six case, mode and shard combinations recorded a matching `IN_DELETE` event suppressed at `volumedelete_test.go:963`, with 24 events in all. The assertion at `:1007` failed for `/system/tmp`. Go reported the callers at `:1078` and `:1213` because the function registers as a test helper. |
| `follows-one` | The uncovered `/system/tmp/notes.md` bait was missing. All six combinations failed at `volumedelete_test.go:1040`. |
| `no-deletions` | The mutation withheld sweep reports of 4 deletions while the accumulated count stayed zero. All six combinations failed the zero-count assertion at `volumedelete_test.go:1081` or `:1215`. |
| `entries-stay` | All four ordinary entries remained in the racing fixture. All six combinations failed at `volumedelete_test.go:1084` or `:1218`. |
| `protected-gone` | `lstat` failed for the protected `go.mod`. All six combinations failed at `volumedelete_test.go:1086` or `:1220`. |
| `swap-late` | Both replicas verified 17 uncredited links in each of three case and mode combinations. Each corresponding “landed in none” assertion at `volumedelete_test.go:1007` failed. Go reported the callers at `:1078` and `:1213`. |
| `swap-late-nocheck` | Both replicas verified 17 credited links in each of the same three combinations and passed. |
| `holders-none` | The same process held the same cluster inode as its cwd changed from `data` to `data.reset`. The witness is `testpg_disk_test.go:656`. The reset invariant failed at `:660`. |
| `no-signal-grant` | The PostgreSQL login lacked `pg_signal_backend` at `testpg_disk_test.go:423`. The reset line at `:427` named the databases. |
| `holders-anyns` | The reset diagnostic named the live holder in another mount namespace, where a bind mount exposed the same directory inode. The witness is `testpg_disk_test.go:670`. The assertion failed at `:675`. |

Both unplanted race controls passed. All packed hosted plant runs recorded zero cache hits across eight shards. [Race](https://github.com/cybermonklabs/legion/actions/runs/52615956381) · [P1a](https://github.com/cybermonklabs/legion/actions/runs/52615956315) · [P1b](https://github.com/cybermonklabs/legion/actions/runs/52615956239)
