# disk-sizes.sh

The script shows on staging that the size report of a pod's work disk has each path that a sweep can free, when another path is too large to measure in time.
It judges the `volume` of the `volume-near-full` notice that the daemon writes, and never what an agent answers.

Call it as `scripts/e2e/disk-sizes.sh --spec-file FILE --run-dir DIR`, with the settings of `staging-run.ts`, which makes and cleans up the issue.
Set `STAGING_RUN_DISPATCH_URL`, `STAGING_RUN_PROJECT`, `STAGING_RUN_REPOSITORY`, and `STAGING_RUN_BROKER_URL` to the approved staging target and run with the staging pod's identity.
`FILE` only has to give the issue a pod whose architect stays idle.

The run puts a file in each of the four paths that hold what a sweep can free, eight more paths, and one path with `DISK_SIZES_DIRS` directories (1000000 by default) of 20 links each, whose name comes first.
It then fills the disk to `DISK_SIZES_PERCENT` percent (92 by default), which must be above the project's `high_percent`, and waits for the first report whose sizes were measured after that.
Each of the four paths must show at least the bytes that the run put there and must not be cut short.
The large path must be cut short, with the bytes counted until then, and each of the other eight must have its size or be cut short.
The run does not measure how long the large path takes alone: it shows that the walk did not end it beside the other paths.

`DISK_SIZES_POD` is an absolute executable of the staging environment.
It runs a script in the issue's pod as a user that may write in `/legion`, and it reads the issue's notices; the head of the script has its calls.

The script exits 0 when the report is right and 1 when it is not.
It exits 2 when the run did not show the case, for example because no report came, or because the walk measured the large path whole within its minute.
Then give a larger `DISK_SIZES_DIRS`.
It also exits 2, with `NOT REMOVED` and what is left, when the report is right and the script could not remove its files or its issue.
`scripts/e2e/disk-sizes.sh --self-test` gives the judge a good report and one report for each fault that it must name.
Each run starts with the same check.
