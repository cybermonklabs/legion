# dispatch-browser-timing/drive.sh

`scripts/e2e/dispatch-browser-timing/drive.sh` measures two Dispatch builds against each other in a large document, with the browser rows of `packages/dispatch/e2e/`.
It prints the medians and six `VERDICT` lines, one for each criterion below.
Each case runs in a Kubernetes Job pod of 2 CPU and 8 GiB, as request and limit, so that the readings come from a machine of a fixed size.

## What it measures

Both timings use the 1804-block document of `packages/dispatch/e2e/big-document.ts`, in which another reader types 20 characters at the end of the last paragraph.

- **Selection cost.**
  `selection-in-view-cost.e2e.ts` counts, with Mod+A held, the boxes that y-prosemirror's in-view test reads on each remote change, on both builds.
  Then 12 alternating pairs of the two builds time the reader's busy main thread per remote character, with Mod+A and with a caret (`pairs.sh` puts each build first in half of them).
  The audit verdict passes when the fixed build's audit reads no range wider than the focus's own node.
  The timing verdict passes when the fixed build's Mod+A median is at most the base build's caret median, in the same pairs, plus 20 ms.

- **Block places.**
  `block-places.e2e.ts` profiles each remote change on the fixed build, with a caret and with Mod+A.
  `placement-profile.mjs` maps each profile through that build's source maps to the time of the margin's placement work, with the function bodies read from the fixed commit's `packages/dispatch/web/src` and `packages/proof-editor/src`.
  Those rows wait for the placement reports a build publishes, so they give a reading only on a build that publishes them.
  `placement-timing.e2e.ts` times, with `performance.now`, every placement callback the page runs, both card-stack passes counted, on a timed dashboard of each build.
  Each of the four verdicts passes when its fixed-build median, profiled or timed, with a caret or with Mod+A, is at most 5 ms.

`analyze.mjs` gives each verdict, and prints the base build's audit and timed readings beside the fixed build's.

A commit holds one or both of two readers of the placements, and `READERS` in `placement-profile.mjs` lists the files and functions of each.
In `block-places`, the margin measures the blocks itself with `watchBlockPlaces`.
In `editor-placements`, `LiveDocumentBody.tsx`'s `publishPlacements` calls the editor handle's `readPlacements` in `packages/proof-editor/src/lib.ts`, which runs `createPlacementReader`'s read.
A reader counts when every file and function of it is in the fixed commit, and the profile is mapped through each reader that counts.

A profiled verdict reads `no reading` when the profile was not fully attributed, and a `MISSING` line names each cause: a profile count other than 20, no reader whose files and functions are all there (each missing one is named), no frame that a source map placed, a script with no map, or no sample in a placement region outside `card-stack.ts`, which both readers list.
A build or a source that changed shape then gives no pass on part of the measurement or on none.

The timed dashboard is built for this measurement alone.
`time-card-stack.cjs` rewrites the build checkout's `packages/dispatch/web/src/features/margin/card-stack.ts` so that each card-stack pass records its time in `window.__cardStackWork`, and the build Job builds the timed dashboard from it.
Nothing else is built from that file, and the checkout is deleted after it.
The patcher knows the three forms that file has had, and it refuses a file in another form, so a change to the card stack fails the build Job rather than the reading.
The timed rows find the observer and frame callbacks of the placement work by their source text: a frame callback that calls `.settle()` or `withdrawPlacements`, which covers the editor reader's frame too, and an observer callback that calls `.changed()`.
Each timed row fails when a character timed none of them, so a build that renames all of them gives no reading rather than the card-stack time alone.
`placement-timing.e2e.ts` is not a row of the browser suite: it asserts no bound, and the browser Job copies it into the measured checkout's `packages/dispatch/e2e/` before the cases run.
It runs in the project `chromium`, which shares its configuration with `chromium-alone` (`packages/dispatch/e2e/configurations.ts`): `chromium-alone` selects only the files that the checkout's `clockSpecNames` lists.

## What it needs

- A checkout of this repository whose driver directory holds no uncommitted change, since the driver it runs is the one that commit holds.
  Each commit named must be one this checkout holds or can fetch from `origin` by its full id.

- `git`, `jq`, `kubectl`, `curl`, `tar`, `sha256sum`, `node` and `python3`, which reads the `alone` job's image through `.github/scripts/ci_images.py`, the one normalization of the package's name.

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
    "metadata": {
      "labels": { "owner": "alice", "project": "acme", "<label>": "<value>" },
      "annotations": {}
    },
    "spec": {
      "template": {
        "metadata": { "labels": {}, "annotations": { "<size annotation>": "<value>" } },
        "spec": { "nodeSelector": { "<node label>": "<value>" } }
      }
    }
  },
  "browser_job": {
    "metadata": {
      "labels": { "owner": "alice", "project": "acme", "<label>": "<value>" },
      "annotations": {}
    },
    "spec": {
      "template": {
        "metadata": { "labels": {}, "annotations": { "<size annotation>": "<value>" } },
        "spec": { "nodeSelector": { "<node label>": "<value>" } }
      }
    }
  }
}
```

Each prefix holds only letters, digits, `.`, `_`, `-` and `/`, and ends in `/`, so that it stays one word of the Jobs' input lists, holds no `:`, which separates the fields of every entry, and stays one part of an object's URL.
`build_job` and `browser_job` are merged into `job-build.json` and `job-browser.json` with `jq`'s `*`: objects merge key by key, and a list in the site file replaces the template's, so the site file sets no container.
Both `build_job.metadata.labels` and `browser_job.metadata.labels` must give `owner` as a string; `owner` has no environment fallback.
For each Job, an explicit `metadata.labels.project` wins over `LEGION_PROJECT`; only an absent `project` key uses the environment value.
An explicitly empty or invalid project is refused rather than replaced by the environment.
Each owner and resolved project must match `^[a-z]([a-z0-9_-]{0,61}[a-z0-9])?$`: a lower-case letter first, a lower-case letter or digit last, only lower-case letters, digits, `_` and `-` between, and at most 63 characters.
The driver refuses missing or invalid values before uploads or cluster calls.
For each Job, it writes those resolved labels on the Job's metadata and pod template after merging the site file, replacing any template `owner` or `project` while preserving other labels.
`LEGION_PROJECT` changes only the project labels, not the bucket, input or output prefixes, namespace, image or other settings.

## How to run it

```sh
KUBECONFIG=<kubeconfig> scripts/e2e/dispatch-browser-timing/drive.sh \
  --site <site.json> --out <empty directory> --fixed <commit> --base <commit> [--specs <commit>]
```

- `--fixed` and `--base` are the two builds compared.

- `--specs` is the commit whose browser rows, harness and server binaries run every case (default `--fixed`): it must hold `selection-in-view-cost.e2e.ts`, `block-places.e2e.ts` and `big-document.ts`.
  Both Jobs run in the image that commit's `.github/workflows/dispatch-browser.yaml` gives its `alone` job, one of the CI images of `.github/ci-images.yaml`, named `ghcr.io/…` with the `:443` the workflow writes taken off.

To measure a merged change, `--fixed` and `--specs` are the commit that holds the merge, and `--base` is the merge's first parent.
A `--fixed` build that publishes no placement reports reads `no reading` on the two profiled verdicts.

The driver:

1. asks the cluster for a server dry run of both Jobs, and refuses (exit 2) a manifest it refuses, before anything is staged or created;

2. stages in the bucket a `git archive` of each named commit, and of this directory at the driver's own commit, which `run.json` records; it takes each object's generation from the upload's answer and its SHA-256 from the file, and each Job fetches each object at that generation and checks its SHA-256;

3. creates the build Job (`gcs.sh`, `common.sh`, then `job-build.sh`), which builds the dashboard and the timed dashboard of `--fixed` and `--base`, and the server binaries of `--specs`, and waits for it;

4. creates the browser Job (`gcs.sh`, `common.sh`, then `job-browser.sh`), which runs every case one at a time in its one pod, each in a fresh database and a fresh stack (`run-case.mjs`, `seq.sh`, `pairs.sh`), and waits for it;

5. lists each Job's output and reads its `result.txt` and the browser Job's cases at the generations the list gives, unpacks the cases into `<out>/cases` and runs `analyze.mjs` over them.

The driver waits at most 2 hours for the build Job and 4 hours for the browser Job, queue time included, and deletes a Job that has not finished by then, so that nothing runs on unwatched.

The Jobs install Bun and Go as CI does, with the measured checkout's own scripts.
Bun is the version its `.bun-version` locks, fetched by `ci_tools_fetch_fallback` of its `.github/scripts/ci-tools.sh`, which refuses a binary whose digest is not its `.github/ci-tools.yaml` row's.
Go is the version its `packages/envoy/go.mod` names, `toolchain` line first, installed by its `.github/scripts/go-install-archive.sh`.

## What it writes

Under `--out`:

- `job-build.json` and `job-browser.json`, the manifests as created;

- `run.json`: the driver's commit, the three commits, the Jobs' image, each Job and pod, and each staged object with its generation and SHA-256;

- `cases/`: the browser Job's cases, each case's log under `cases/logs/` and its Playwright output under `cases/results/<the case's label>`, which the case's row names as `results`, the profiles' attribution among them;

- `cases/summary.json` and `summary.txt`: the readings, the verdicts and the retries.

The bucket keeps each Job's step logs, archives and digests under the run's output prefix.

## How to read the answer

`summary.txt` prints the audits, the spread of each timing, the 12 pairs, the profiled and timed block-place medians, the retries, and one `VERDICT` line for each criterion.

| Exit | Meaning |
| --- | --- |
| 0 | every verdict passes |
| 3 | a verdict that has its readings fails |
| 1 | a Job or a step after staging failed, so no verdict was read, or no verdict fails but a reading is missing (`MISSING` lines name each), so no pass stands |
| 2 | an argument, the site file, the checkout or a manifest was refused before anything was staged |

`seq.sh` runs a case again, at most three times in all, only when its page never finished opening the document, and keeps each failed attempt under `cases/attempts/`; any other failed case is that case's result.
`pairs.sh` runs a pair again whole, at most three times in all, when any of its four cases failed, and keeps each failed attempt but the last as `cases/pairs-<p>.attempt<n>.json`; the last attempt stays as `cases/pairs-<p>.json`.
The `retries` line and `retries` in `summary.json` list each of those failed attempts, so a reading that a later attempt gave shows as one.
