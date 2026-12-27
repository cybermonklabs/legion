# results-many-heads-history.sh

- `results-many-heads-history.sh`

  the history cells, the never-answering cells and the cold-read cells of [`results-many-heads.sh`](./results-many-heads.md) alone: the default results read and Delivery read a pull request's whole history where GitHub lists its newest 250 commits alone, inside the client's 60 s bound at a measured history latency, with the cause of each check whose answer rests on a read that did not answer (by its pass, a result, a subject of its pass or its CI) written at Info on its own request, beside a prior build that counts the cut list whole and a build before that walks the history one page at a time; Delivery's intake reads a history of 9,999 commits whole inside its own 40 s deadline at that latency, two compare pages at a time, beside the build before, which asks them one at a time and leaves the row incomplete; a GitHub that never answers one route of the read, at production's timeouts, leaves the read not known with its cause inside 50 s, beside the build before, which waits out a commit's pull requests, a pull request's read, the compares and the repositories' reads past the client's bound; and a cold read of the large issue at production's latency, on each GitHub route `productionLatency` names and, through the delay proxy by default, on its database, ends 10 s inside that bound, beside the prior build's, which does not

```sh
# On any Linux host with the tools results-many-heads.sh names, after `bun install --frozen-lockfile` at the checkout's root:
DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
  [RESULTS_MANY_HEADS_BASELINE=<commit>] [RESULTS_MANY_HEADS_PRIOR=<commit>] \
  [RESULTS_MANY_HEADS_BEFORE=<commit>] [RESULTS_MANY_HEADS_EVIDENCE_DIR=<dir>] \
  bash scripts/e2e/results-many-heads-history.sh     # → "results many heads e2e: PASS in <n>s (evidence: <dir>)", exit 0
```

It runs `results-many-heads.sh` with `RESULTS_MANY_HEADS_CELLS=c9*`: every cell of ["The history cells"](./results-many-heads.md#the-history-cells), the never-answering cells among them, and of ["The cold-read cells"](./results-many-heads.md#the-cold-read-cells), beside the cells each one is judged against, so a host runs them apart from the whole matrix.
It takes every other input of `results-many-heads.sh` ([Inputs](./results-many-heads.md#inputs)), needs what that script needs, and prints, keeps and exits as that script does.
Every invocation builds the four required servers and supporting binaries and packs the checkout's client into its fresh work directory; no server binary or head tarball is reused from another invocation, including when `RESULTS_MANY_HEADS_CACHE_DIR` is inherited.
Its Go builds use Go's build and module caches as the caller's environment sets them, or Go's defaults, and the run never empties them.
A run takes about 40 minutes: four builds and the packed client, about 8 minutes, three seeds, the third the head's cold read, about 2, and 63 cells (the 62 `c9` cells and `c1-json`, which the 9j cells are judged against) of 5 to 100 seconds each, the never-answering ones about 60 to 100, about 30.
The run prints how long the builds, the client preparation, each seed and each cell took as each ends, and its `timings.txt` records the same times.
It reads no released client, so it downloads none.
