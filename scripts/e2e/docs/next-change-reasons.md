# next-change-reasons.sh

- `next-change-reasons.sh`

  A supplied normal daemon executable reads real Dispatch check results through a request gate.
  The proof snapshots the first committed read before it permits another.
  Baseline and candidate columns cover immediate carriage, repeated results, the normal no-PR ending, an own PR and the accepted boundary.
  Run it only in an isolated external Job, never in an issue pod.
  See [next-change-reasons.sh](#next-change-reasonssh) for process and released-image commands.

Run this proof only in an isolated external Job.
It starts, stops and waits for owned processes.
It must not run in an issue pod.
No workflow runs it automatically.

The Job supplies these inputs:

- `LEGION_TEST_PG_DSN`: loopback PostgreSQL 18 with `pgvector` and permission to create and drop databases.

- `LEGION_TEST_NATS_URL` and `LEGION_TEST_NATS_MONITOR_URL`: both endpoints of a separate real JetStream broker.
  No other test binary may use that broker during the run.

- Go, Bun, git, jj 0.38 or later, compiled gh, tmux, python3, curl, psql and awk.
  Run `bun install --frozen-lockfile` in the candidate checkout first.

- `TMPDIR`: writable external scratch storage for builds, caches and temporary files.

- The supplied ordinary `legion` binary, or a second container with the exact released daemon image.
  Give each container CPU and memory limits.
  Start no session-store database.
  The fixture seeds each case's database with its own checkout's schema.
  The supplied or released binary must read and write that schema compatibly.

Use the same candidate fixture checkout for both binaries.
The driver builds scratch Dispatch from that checkout, with its own file-copy database and events enabled.
It also builds the Envoy listener from that checkout and runs it on the case's broker to take the check run of the boundary read.
Each case uses another daemon database and resets the broker after the daemon, Dispatch and the listener stop.
GitHub, the listener the daemon publishes its notices to, the OMP boot probe and the plugin package manifests are stand-ins.
The GitHub App token commands print fixture placeholders.
The tool probe answers the boot's plugin read, `config get retry.modelFallback --json` (disabled), and the boot gate's `--help` (which defines `--resume-in-cwd`) and `--version`.
It records the argv of every other call, and any such call fails the case as an attempted agent launch.
No deployed service, live issue or caller credential is an input.

```sh
NEXT_CHANGE_REASONS_EXTERNAL=1 bash /scratch/head/scripts/e2e/next-change-reasons.sh \
  --daemon-bin /scratch/bin/legion-base --expect missed --cases all --evidence /scratch/out/base
NEXT_CHANGE_REASONS_EXTERNAL=1 bash /scratch/head/scripts/e2e/next-change-reasons.sh \
  --daemon-bin /scratch/bin/legion-candidate --expect joined --cases all --evidence /scratch/out/candidate
NEXT_CHANGE_REASONS_EXTERNAL=1 bash /scratch/head/scripts/e2e/next-change-reasons.sh \
  --daemon-bin /scratch/bin/legion-mutant --expect missed --cases decisive --evidence /scratch/out/mutant
```

`--expect` accepts only `joined` or `missed`.
`--cases` accepts `all`, or a comma-separated subset of the table below.
Every case has a separate seed.
Repeated-result starts with the persistent case's first read on its own seed.
Unknown options, missing inputs, duplicate cases, skips and missing PASS lines fail the run.
A boot error, timeout or failed read never counts as a baseline miss.

| Case | `missed` first transition | `joined` first transition | Later reads |
| --- | --- | --- | --- |
| `decisive` | A passes, B fails, B is recorded uncarried, the change ends and one generation-2 production check opens. | B joins generation 2 immediately, the change stays open and no production check opens. | The baseline stops, while the candidate repeats the result without another reason or notice, then passes B and ends once with one check at M. |
| `persistent` | A still fails, B is recorded uncarried, no join notice is queued. | A and B are carried, the stored wait names both and one join notice names B. | The repeated result joins B on baseline and changes no identity, count or notice total on candidate. |
| `repeated-result` | Same first transition as persistent. | Same first transition as persistent. | Repeat the result with B's ID and one notice total, then pass A and B to end once with one check at M. |
| `resolved` | A passes, no check fails, the change ends once. | Same as baseline. | Another passing read adds no ending, production check, reason or generation. |
| `own-PR` | A passes, B fails, B remains uncarried and the own open PR keeps the change open. | B joins and the change stays open. | After both checks pass, the merging task's own PR still prevents a no-PR ending. |
| `accepted` | Held from retro, A still fails and B is recorded uncarried without a new generation. | Same as baseline. | None. |

After daemon readiness, the fixture arms the request gate for the measurement period.
From then on, the gate stops each daemon results GET **before** forwarding it to real Dispatch.
The proxy requests `Accept-Encoding: identity` for results GETs so the captured response is plain JSON.
It requires no response coding other than identity and forwards Dispatch's bytes, headers and status unchanged.
Direct fixture reads bypass the gate.
The fixture records A at C1, waits for the gated request, then records B.
It releases one exchange and reads that lease's exact `outbox` applied-event mark.
It saves the response, ordinal, committed close read, generation, carriage, stored wait, tasks, notices, production rows and ending log.
No second results exchange is admitted before that snapshot.
The held exchange must finish within the product client's ten-second timeout.

After stopping the case's daemon, separate scratch inputs at a head of their own exercise a real pass/fail conflict and a check that a CI job proves, `c-failed`, whose results the fixture reads twice.
`boundary-response.json` keeps Dispatch's actual computed `unknown/pass_and_fail` answer, and `c-failed` `unknown/read_failed` with its CI unread because Dispatch's CI record holds no row of the head.
The fixture then starts the real Envoy listener on the case's NATS and posts it the job's terminal check run, signed as GitHub signs a webhook, without the run's check suite or workflow run.
Once Dispatch's CI intake has applied the listener's copy, `boundary-gap-response.json` keeps `c-failed` `unknown/read_failed` again, its CI detail naming the run's check suite, which the record lacks.
The fixture never fabricates a results response or injects a `CloseChecksRead` fact.
`requests.txt` records its HTTP commands and bodies, without authentication headers.
Each case directory also keeps result responses, applied result events and snapshots.
The top-level evidence keeps versions, contracts, the driver's exact argv, `proof.log` and the transcript.
Protect these files as fixture credentials while the Job runs.

## Released-image mode

The fixture container and image container share one absolute directory and loopback networking.
Use a fresh directory for each run.
Stage only the wrapper there before the image container starts:

```sh
mkdir -p /scratch/fixture
cp /scratch/head/scripts/e2e/lib/next-change-reasons-image.py /scratch/fixture/image.py
```

In the released-image container, run its own daemon binary:

```sh
python3 /scratch/fixture/image.py \
  --fixture-dir /scratch/fixture --daemon-bin /opt/legion/bin/legion
```

In the fixture container, run:

```sh
NEXT_CHANGE_REASONS_EXTERNAL=1 bash /scratch/head/scripts/e2e/next-change-reasons.sh \
  --external-daemon-dir /scratch/fixture --expect joined --cases decisive,resolved \
  --evidence /scratch/out/deployed
```

The wrapper publishes its binary's `version.txt`, `contracts.txt` and `preflight-ready` before it waits for a case.
The driver uses that contract for the plugin manifests.
If the wrapper fails after it takes the fixture directory, in its preflight or in a case, it writes the reason to `wrapper-failed`.
A driver wait for a missing or empty ordinary output file then fails at once with that reason.
A readable non-empty file still passes that wait.
In process mode, the driver runs this wrapper itself.
In process mode, a wait for such a missing or empty file also fails at once if the wrapper or port keeper exits.
The driver writes all config-referenced paths beneath the shared directory.
It writes each case's `config-ready` last, then atomically names that case in `active-case`.
The wrapper transfers the held API socket through the shared Unix socket, using `held-port.py`.
It runs its own ordinary `legion start --config <case>/legion.yaml` without building or replacing that daemon.
It writes `started`, and the driver requires `/healthz`, `/readyz` and the seeded issue's API state.
The driver writes `stop` before teardown.
The wrapper signals and waits for its exact child, then writes `exit-status` and `stopped`.
Only then does the fixture stop dependencies and advance to another case.
If `stopped` does not arrive within 40 seconds, the driver aborts without dropping databases beneath a possibly running daemon.
Before this abort, the driver copies any readable `daemon.log`, `argv.json`, `started` and `exit-status` into the case's evidence directory.
`wrapper-failed` never stands for `stopped`: a wrapper whose stop failed may leave its daemon running.
A failed run keeps its work directory and prints its path.
Only a passing run removes it.
The Job must then stop both containers.
The final `finished` marker ends the wrapper, which writes `wrapper-stopped`.

Record the Job's exact image digest, actual container imageID and the image binary's version beside its results.
The script cannot establish which digest production runs.
No source-built daemon result substitutes for this exact-image check.
