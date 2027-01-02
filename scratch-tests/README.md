# Scripts of the tests of INFRA-10504

These scripts test the copies `text_links` and `text_editions` on real servers.
They belong to no pull request, and nothing merges them.
Each run on the cluster goes through `$LEGION_REMOTE_TEST`.
The scripts keep their logs under `$TMPDIR/t10504`, so copy this directory there first.

| Script | What it does |
| --- | --- |
| `drive/go-cluster.sh <log> <head> <build before> "<ENV=…>" [runner flags]` | Packs `drive/`, builds both commits on the cluster and runs `drive.ts`, or the script that `DRIVE` names. `NOBASE=1` builds the head alone. |
| `drive/drive.ts` | The check c-moved-over with its negative control. `SCHEMA=1` also compares the schemas, and `FUZZ=<n>` also runs `fuzz.ts` and its control. |
| `drive/both.ts` | How long a save waits while both jobs copy one issue. |
| `drive/precise.ts` | The cost of the triggers alone for the largest message, and beside a running job. |
| `drive/sizes.ts`, `drive/cmpsize.ts` | Which number of links in one text the copy and the comparison get through. |
| `drive/thrash.ts`, `drive/large.ts`, `drive/large2.ts`, `drive/start.ts` | The slow commit, the largest saves, and the waits while a build starts. |
| `mut/go-mut.sh <log> <ref> mutants3.py [names]` | Breaks the code one place at a time and runs the tests. |
| `run-reads2.sh <log> <ref> <deadline> ""` | Compares the reads of two builds. It names the base commit itself. |
| `move.sql` | A link that moves between two texts in one transaction. |

The full run of the check was:

```
bash go-cluster.sh final-drive.log <head> <build before> "SCHEMA=1 FUZZ=1500 SEED=2027 SCALE=3 LOAD_SECONDS=40 WORKERS=8 ORACLE_TEXTS=600" --deadline 3500
```
