# dispatch-browser-timing

`drive.sh` measures two Dispatch builds against each other in a large document, with the browser rows of `packages/dispatch/e2e/`, and prints the medians and a verdict for each of two timings.
Each case runs in a Kubernetes Job pod of 2 CPU and 8 GiB, as request and limit, so that the readings come from a machine of a fixed size.

## What it measures

Both timings use the 1804-block document of `packages/dispatch/e2e/big-document.ts`, in which another reader types 20 characters at the end of the last paragraph.

- **Selection cost.**
  `selection-in-view-cost.e2e.ts` counts, with Mod+A held, the boxes that y-prosemirror's in-view test reads on each remote change, on both builds.
  Then 12 alternating pairs of the two builds time the reader's busy main thread per remote character, with Mod+A and with a caret (`pairs.sh` puts each build first in half of them).
  The verdict passes when the fixed build's audit reads no range wider than the focus's own node, and the fixed build's Mod+A median is at most the base build's caret median, in the same pairs, plus 20 ms.

- **Block places.**
  `block-places.e2e.ts` profiles each remote change on the fixed build, with a caret and with Mod+A, and `placement-profile.mjs` maps each profile through that build's source maps to the time of the margin's placement work.
  Those rows wait for the placement reports a build publishes, so they run only on a build that publishes them.
  `placement-timing.e2e.ts` times, with `performance.now`, every placement callback the page runs, both card-stack passes counted, on a timed dashboard of each build.
  The verdict passes when each fixed-build median, profiled and timed, with a caret and with Mod+A, is at most 5 ms.

`analyze.mjs` gives each verdict, and prints the base build's audit and timed readings beside the fixed build's.

The timed dashboard is built for this measurement alone.
`time-card-stack.cjs` rewrites the build checkout's `packages/dispatch/web/src/features/margin/card-stack.ts` so that each card-stack pass records its time in `window.__cardStackWork`, and the build Job builds the timed dashboard from it; nothing else is built from that file, and the checkout is deleted after it.
The patcher knows the three forms that file has had, and it refuses a file in another form, so a change to the card stack fails the build Job rather than the reading.
`placement-timing.e2e.ts` is not a row of the browser suite: it asserts no bound, and the browser Job copies it into the measured checkout's `packages/dispatch/e2e/` before the cases run.
It runs in the project `chromium`, which shares its configuration with `chromium-alone` (`packages/dispatch/e2e/configurations.ts`): `chromium-alone` selects only the files that the checkout's `clockSpecNames` lists.

## What it needs

- A checkout of this repository whose driver directory holds no uncommitted change, since the driver it runs is the one that commit holds.
  Each commit named must be one this checkout holds or can fetch from `origin` by its full id.
- `git`, `jq`, `kubectl`, `curl`, `tar`, `sha256sum` and `node`.
- `KUBECONFIG` naming the cluster where the Jobs are created.
  Under MultiKueue that is the manager: the driver reads each Job's status there and each pod's output from the bucket, never a pod's log.
- A Google identity on the metadata server that writes the bucket, and pods whose own identity reads and writes it.
- A site file, which names what this public repository must not: the namespace, the bucket, the prefixes and what the cluster's admission asks of a Job.

```json
{
  "namespace": "<namespace>",
  "bucket": "<bucket>",
  "input_prefix": "in/<project>/<run name>/",
  "output_prefix": "out/<project>/<run name>/",
  "name_prefix": "<job name prefix>-",
  "build_job": {
    "metadata": { "labels": { "<label>": "<value>" }, "annotations": {} },
    "spec": {
      "template": {
        "metadata": { "labels": {}, "annotations": { "<size annotation>": "<value>" } },
        "spec": { "nodeSelector": { "<node label>": "<value>" } }
      }
    }
  },
  "browser_job": { "the same shape": "for the browser Job" }
}
```

`build_job` and `browser_job` are merged into `job-build.json` and `job-browser.json` with `jq`'s `*`: objects merge key by key, and a list in the site file replaces the template's, so the site file sets no container.

## How to run it

```sh
KUBECONFIG=<kubeconfig> scripts/e2e/dispatch-browser-timing/drive.sh \
  --site <site.json> --out <empty directory> --fixed <commit> --base <commit> [--specs <commit>]
```

- `--fixed` and `--base` are the two builds compared.
- `--specs` is the commit whose browser rows, harness and server binaries run every case (default `--fixed`): it must hold `selection-in-view-cost.e2e.ts`, `block-places.e2e.ts` and `big-document.ts`.
  Both Jobs run in the image that commit's `.github/workflows/dispatch-browser.yaml` gives its `alone` job, one of the CI images of `.github/ci-images.yaml`.

The driver:

1. asks the cluster for a server dry run of both Jobs, and refuses (exit 2) a manifest it refuses, before anything is staged or created;
2. stages a `git archive` of each named commit and of this directory in the bucket, each object read back by its generation and SHA-256;
3. creates the build Job (`job-build.sh` after `common.sh`), which builds the dashboard and the timed dashboard of `--fixed` and `--base`, and the server binaries of `--specs`, and waits for it;
4. creates the browser Job (`job-browser.sh` after `common.sh`), which runs every case one at a time in its one pod, each in a fresh database and a fresh stack (`run-case.mjs`, `seq.sh`, `pairs.sh`), and waits for it;
5. unpacks the cases into `<out>/cases` and runs `analyze.mjs` over them.

Bun is the version the measured checkout's `.bun-version` locks, checked against the digest its `.github/ci-tools.yaml` holds; Go is the version `packages/envoy/go.mod` names, checked against the digest go.dev publishes.

### The production check of LINUX-3135

That check runs this driver at the commit that production's `/healthz` names: `--specs` and `--fixed` are that commit, and `--base` is the first parent of the commit that merged the cost change (#7902) into `main`.
Its site file is the Dispatch artifact dispatch://LINUX-3135/artifact/dispatch-browser-timing-site-json.
Its negative control runs the same command with `--fixed 5f38fc74b966fd82f7a4f125c4661574a24e112e`, which production served on 2026-12-08, and `--specs` still the commit `/healthz` names, since `5f38fc74` holds none of the timing rows.
It must exit 3, with the selection-cost timing and the timed block-place verdicts failed.
`5f38fc74` publishes no placement reports, so the profiled rows give no reading there and their verdicts read `no reading`; the timed rows measure its placement work.

## What it writes

Under `--out`:

- `job-build.json` and `job-browser.json`, the manifests as created;
- `run.json`: the driver's commit, the three commits, the Jobs' image, each Job and pod, and each staged object with its generation and SHA-256;
- `cases/`: the browser Job's cases, each case's log under `cases/logs/` and its Playwright output under `cases/results/`, the profiles' attribution among them;
- `cases/summary.json` and `summary.txt`: the readings and the verdicts.

The bucket keeps each Job's step logs, archives and digests under the run's output prefix.

## How to read the answer

`summary.txt` prints the audits, the spread of each timing, the 12 pairs, the profiled and timed block-place medians, and one `VERDICT` line for each criterion.

| Exit | Meaning |
| --- | --- |
| 0 | every verdict passes |
| 3 | a verdict that has its readings fails |
| 1 | no verdict fails, but a Job failed or a reading is missing (`MISSING` lines name each), so no pass stands |
| 2 | an argument, the site file, the checkout or a manifest was refused before anything was staged |

`seq.sh` runs a case again, at most three times in all, only when its page never finished opening the document, and keeps each failed attempt under `cases/attempts/`; any other failed case is that case's result.
`pairs.sh` runs a pair again whole, at most three times in all, when any of its four cases failed, and keeps each failed attempt but the last as `cases/pairs-<p>.attempt<n>.json`; the last attempt stays as `cases/pairs-<p>.json`.
