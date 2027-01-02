# disk-sizes.sh

The script shows that the size report of a pod's work disk has each path that a sweep can free, when another path is too large to measure in time.
It judges the `volume` of the `volume-near-full` notice that the daemon writes, and never what an agent answers.

Call it as `scripts/e2e/disk-sizes.sh --spec-file FILE --run-dir DIR`, with the settings of [`staging-run.ts`](staging-run.md), which makes and cleans up the issue.
`FILE` only has to give the issue a pod whose architect stays idle, as `scripts/e2e/agent-disk-texts/idle.md` does.

`scripts/e2e/agent-disk.runs` names the case for a copy of the system whose pods have a work disk of their own, which is a small file system.
A copy that gives a pod no such disk cannot run it: the fill would go to a disk that other things share.
The script reads the size of the disk before it writes, and exits 2 where it is more than `DISK_SIZES_MAX_GIB` GiB (16 by default).
For the control, build the daemon and the launcher with `scripts/e2e/controls/disk-sizes/no-path-limit.patch`, which measures the paths in the order of their names without a limit for each.
The run must then fail.

The run puts a file in each of the four paths that hold what a sweep can free, eight more paths, and one path with `DISK_SIZES_DIRS` directories (1000000 by default) of `DISK_SIZES_LINKS` links each (20 by default), whose name comes first.
Each thousand of those directories link to one file, and ext4 gives a file at most 65000 links, so `DISK_SIZES_LINKS` is at most 65.
It then fills the disk to `DISK_SIZES_PERCENT` percent (92 by default), which must be above the project's `high_percent`, and waits for the first report whose sizes were measured after that.
Each of the four paths must show at least the bytes that the run put there and must not be cut short.
The large path must be cut short, with the bytes counted until then, and each of the other eight must have its size or be cut short.
The run does not measure how long the large path takes alone: it shows that the walk did not end it beside the other paths.

The script reaches the issue's pod and reads its notices with `DISK_SIZES_POD`, an absolute executable of the environment; the head of the script has its calls.
Without it, `scripts/e2e/lib/disk-sizes-pod.sh` does both with [`AGENT_STAGING`](agent-staging.md) and `kubectl`.

The script exits 0 when the report is right and 1 when it is not.
It exits 2 when the run did not show the case, for example because no report came, or because the walk measured the large path whole within its minute.
Then give a larger `DISK_SIZES_DIRS`.
It also exits 2, with `NOT REMOVED` and what is left, when the report is right and the script could not remove its files or its issue.
`scripts/e2e/disk-sizes.sh --self-test` gives the judge a good report and one report for each fault that it must name, and `lib/disk-sizes-pod.sh` recorded answers.
Each run starts with the same check.
