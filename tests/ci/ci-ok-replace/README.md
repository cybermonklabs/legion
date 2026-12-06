# Fixtures of `ci-ok-replace.sh` and the lost-runner reading

Each file was read from cybermonklabs/legion with the command beside it, on 2026-12-05 unless the line says otherwise.
The fixture letters are those of dispatch://INFRA-7845/artifact/plan-md, section "Fixtures".
These files record GitHub's own output, so they stand outside `.github/`, whose every file CI's text checks read as CI text.
Every `.json` file was stored through `jq -c .` and then formatted with the repository's Biome: both change whitespace alone, so `jq -S .` reads each file the same as GitHub's answer.
Every log is stored whole except `base-capture-job-146075747212.base-step.log`, a 23-line excerpt whose row below gives the extraction command.
A file ending `.answer` or `.http` holds what `gh api -i` printed: the status line, the headers and the body.

| Fixture | Files | Command |
| --- | --- | --- |
| F-a, cancelled from outside after its tests passed | `job-144773559520.json` | `gh api repos/cybermonklabs/legion/actions/jobs/144773559520` |
| | `annotations-144773559520.json` | `gh api --paginate repos/cybermonklabs/legion/check-runs/144773559520/annotations` |
| | `job-144773559520.log` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/144773559520/logs` |
| F-b, a lost runner with a log | `job-143030674554.json` with `annotations-143030674554.json` and `job-143030674554.log` | the same three reads for job 143030674554 |
| F-c, a lost runner with no log | `job-140956701409.json` and `annotations-140956701409.json` | the first two reads for job 140956701409 |
| | `job-140956701409.log.answer` (HTTP 404) | `gh api -i --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/140956701409/logs` |
| F-d, its own limit | `job-144727509829.json` with `annotations-144727509829.json`, and `job-143906756850.json` with `annotations-143906756850.json` | the first two reads for jobs 144727509829 and 143906756850 |
| F-e and F-o, a force-cancel of a job that never started | `job-144781054449.json` and `annotations-144781054449.json` | the first two reads for job 144781054449 |
| F-f, a superseded pull-request run | `jobs-47554634390.json` | `gh api repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&status=cancelled&per_page=20` (the list, not stored), then `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47554634390/jobs?filter=latest&per_page=30' --jq '.jobs[]' \| jq -s .` |
| | `job-145783942678.json` and `annotations-145783942678.json` | the first two reads for job 145783942678, whose annotation is "Canceling since a higher priority waiting request" |
| F-g and F-s, a step that wrote `::error::` and exited 1 | `job-145045733165.json` with `annotations-145045733165.json` and `job-145045733165.log` | the three reads for job 145045733165 |
| | `jobs-47334333077.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47334333077/jobs?filter=latest&per_page=30' --jq '.jobs[]' \| jq -s .` |
| F-h, a test failure of a merge group | `job-143634541770.json` with `annotations-143634541770.json` and `job-143634541770.log` | found as the first `test / test` job concluded `failure` in `gh api 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=merge_group&status=failure&per_page=50&page=2'` (run 46929397036; the 30 runs of page 1 at `per_page=30` held none), then the three reads for job 143634541770 |
| F-i, a whole run | `jobs-47251097814.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47251097814/jobs?filter=latest&per_page=30' --jq '.jobs[]' \| jq -s .` |
| | `run-47251097814.json` | `gh api repos/cybermonklabs/legion/actions/runs/47251097814` |
| F-j, dispatch runs | `dispatch-runs.json` | `gh api 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=workflow_dispatch&per_page=5'` |
| | `dispatch-runs-gh-run-list.json` | `gh run list --repo cybermonklabs/legion --workflow ci.yaml --event workflow_dispatch --limit 5 --json databaseId,headBranch,headSha,status,createdAt,displayTitle` |
| F-k, the dispatch answers (2026-12-05T18:56Z) | `dispatch-answer-200.http` (run 47556656231) | `gh api -i --method POST repos/cybermonklabs/legion/actions/workflows/ci-caches-changes.yaml/dispatches -f ref=main -F return_run_details=true` |
| | `dispatch-answer-204.http` | `gh api -i --method POST repos/cybermonklabs/legion/actions/workflows/ci-caches-changes.yaml/dispatches -f ref=main` |
| | `dispatch-answer-422.http` | `gh api -i --method POST repos/cybermonklabs/legion/actions/workflows/ci-caches-changes.yaml/dispatches -f ref=main -f 'inputs[replaces-run]=0'` |
| F-l, an artifact | `artifacts-47251097814-ci-filters.json` | `gh api 'repos/cybermonklabs/legion/actions/runs/47251097814/artifacts?name=ci-filters'` |
| | `artifact-ci-filters-47251097814.zip` | `gh api https://api.github.com/repos/cybermonklabs/legion/actions/artifacts/15801827087/zip` |
| F-m, the raw contents of a file at a commit | `contents-ci-tools-yaml-f3f6e061.txt` | `gh api -H 'Accept: application/vnd.github.raw' 'repos/cybermonklabs/legion/contents/.github/ci-tools.yaml?ref=f3f6e061f920ef824361ed5f8a89dcd0a8d0f435'` |
| | `contents-ci-probe-f3f6e061.answer` (HTTP 404) | `gh api -i -H 'Accept: application/vnd.github.raw' 'repos/cybermonklabs/legion/contents/.github/ci-probe?ref=f3f6e061f920ef824361ed5f8a89dcd0a8d0f435'` |
| F-n, the service's whole-run cancellation prefix | `f-w-annotations-145801023542.json` and `f-w-annotations-145801023745.json` | The controlled F-w cancel below records `The run was canceled by @legion-implementer[bot].`. The earlier search of 50 cancelled runs found no human-cancel example among each run's first three cancelled jobs. |
| F-p, a job displaced by a job-level concurrency group | none | Not found: of the 50 runs of `gh api 'repos/cybermonklabs/legion/actions/workflows/ci.yaml/runs?event=pull_request&status=cancelled&per_page=50'`, no `browser-image / build` job ended `cancelled` with an annotation that names `browser-image-`. Its cases use F-f's annotation with the group name changed, a stated mutation. |
| F-r, a run re-run after its failure | `run-47327695112.json` | `gh api repos/cybermonklabs/legion/actions/runs/47327695112` |
| | `run-47327695112-attempt-1.json` | `gh api repos/cybermonklabs/legion/actions/runs/47327695112/attempts/1` |
| | `jobs-47327695112-attempt-1.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47327695112/attempts/1/jobs?per_page=100' --jq '.jobs[]' \| jq -s .` |
| | `jobs-47327695112.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47327695112/jobs?filter=latest&per_page=100' --jq '.jobs[]' \| jq -s .` |
| F-t, the merge job after a lost shard | `jobs-46755306161.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/46755306161/jobs?filter=latest&per_page=30' --jq '.jobs[]' \| jq -s .` |
| | `job-143039316770.json` with `annotations-143039316770.json` and `job-143039316770.log` | the three reads for job 143039316770 |
| F-u, matrix jobs that ran and were skipped | `jobs-47368667220.json` and `jobs-47376410725.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/<id>/jobs?filter=latest&per_page=30' --jq '.jobs[]' \| jq -s .` for each run |
| F-v, a job whose steps were allowed to fail | `job-131016374047.json` with `annotations-131016374047.json` and `job-131016374047.log` | the three reads for job 131016374047 |
| The live reads of the proof | `jobs-46137393215.json` and `jobs-47238480634.json` | the jobs read above, for runs 46137393215 and 47238480634 |
| F-q, first hosted-runner probe capture | `f-q-run-47558469191.json` | `gh api repos/cybermonklabs/legion/actions/runs/47558469191` |
| | `f-q-job-145794028067.json` | `gh api repos/cybermonklabs/legion/actions/jobs/145794028067` |
| | `f-q-annotations-145794028067.json` | `gh api --paginate repos/cybermonklabs/legion/check-runs/145794028067/annotations` |
| | `f-q-job-145794028067.log` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/145794028067/logs` |
| F-q, corrected hosted-runner probe | `f-q-run-47561861623.json` | `gh api repos/cybermonklabs/legion/actions/runs/47561861623` |
| | `f-q-job-145804728034.json` | `gh api repos/cybermonklabs/legion/actions/jobs/145804728034` |
| | `f-q-annotations-145804728034.json` | `gh api --paginate repos/cybermonklabs/legion/check-runs/145804728034/annotations` |
| | `f-q-job-145804728034.log` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/145804728034/logs` |
| F-w, first controlled pool-wait cancel | `f-w-run-47560694560.json` | `gh api repos/cybermonklabs/legion/actions/runs/47560694560` |
| | `f-w-job-145801023542.json` and `f-w-job-145801023745.json` | `gh api repos/cybermonklabs/legion/actions/jobs/<job id>` for each job |
| | `f-w-annotations-145801023542.json` and `f-w-annotations-145801023745.json` | `gh api --paginate repos/cybermonklabs/legion/check-runs/<job id>/annotations` for each job |
| | `f-w-job-145801023542.log` and `f-w-job-145801023745.log` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<job id>/logs` for each job |

The first F-q capture recorded lost-runner form 2.
Its only failure annotation is `The operation was canceled.`, no step concluded `failure`, and the log contains the runner's shutdown line.
It also exposed a probe race: the script returned after signalling the listener, and the next step printed `after the probe` before shutdown reached the worker.
This capture proves the classifier's input shape, not that the probe leaves subsequent steps undone.
The corrected capture, run 47561861623 and job 145804728034, recorded form 2 again.
The probe stayed in its step after the signal, and `After the probe` was skipped.
The log contains no `after the probe` output.

The first F-w capture used a plain shell call to the pool wait instead of production's `exec` call.
Both jobs were in the wait step when `gh api --method POST repos/cybermonklabs/legion/actions/runs/47560694560/cancel` ran at 2026-12-05T20:02:13Z.
Neither log contains a stopped-harness report or the early failed-count line.
Both annotation lists identify a whole-run cancellation, so these raw jobs are CL4 witnesses, not CL7 positives.

The corrected F-w capture uses `exec .github/scripts/harness-pool.sh wait --allow-none`, as production does.
Run `47563557141` was cancelled at `2026-12-05T20:19:47Z` while both legs waited.
Job `145810107177` had no failed harness, and job `145810107466` had one.
Both logs print the early failed count before the first report group and before the cancellation error.
The step `After the wait` was skipped in both jobs.
The raw annotations still identify a whole-run cancellation; the CL7 cases remove that annotation as a stated mutation, not as captured data.

| Fixture | Files | Command |
| --- | --- | --- |
| F-w, corrected production wait | `f-w-run-47563557141.json` | `gh api repos/cybermonklabs/legion/actions/runs/47563557141` |
| | `f-w-job-145810107177.json` and `f-w-job-145810107466.json` | `gh api repos/cybermonklabs/legion/actions/jobs/<job id>` for each job |
| | `f-w-annotations-145810107177.json` and `f-w-annotations-145810107466.json` | `gh api --paginate repos/cybermonklabs/legion/check-runs/<job id>/annotations` for each job |
| | `f-w-job-145810107177.log` and `f-w-job-145810107466.log` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/<job id>/logs` for each job |

The additional F-q capture tests an explicit `always()` step after the same fixed probe.
Run `47570396746`, job `145831658362`, records the probe as cancelled, the following default step 4 and `always()` step 5 as skipped, checkout post step 10 as skipped, and `Complete job` 11 as successful.
The workflow at `b15caba496d59cb096a0bb1d8e10b151ce4806a4` gives step 5 `if: always()`.
The log records the listener's SIGTERM and the runner shutdown message, with no output from step 5.
The one failure annotation is `The operation was canceled.`, so the capture matches lost-runner form 2.
The always step attempted no self-read because it did not run.

| Fixture | Files | Command |
| --- | --- | --- |
| F-q, explicit always step | `f-q-always-run-47570396746.json` | `gh api repos/cybermonklabs/legion/actions/runs/47570396746` |
| | `f-q-always-job-145831658362.json` | `gh api 'repos/cybermonklabs/legion/actions/runs/47570396746/jobs?per_page=100'`; the response's `.jobs[0]`, kept whole |
| | `f-q-always-annotations-145831658362.json` | `gh api --paginate 'repos/cybermonklabs/legion/check-runs/145831658362/annotations?per_page=100' --jq '.[]'`, joined as one JSON array |
| | `f-q-always-job-145831658362.log` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/145831658362/logs` |

The recorded cancelled run of the base capture (2026-12-06) used the `workflow_dispatch` event.
It ran ci.yaml at commit a46c2914130796759dbf1b065a78bc15bd0eb743 on the scratch branch `tmp/INFRA-7845-base-capture`.
Its capture step runs on a dispatch.
Run 47647512949 was dispatched with `gh workflow run ci.yaml --repo cybermonklabs/legion --ref tmp/INFRA-7845-base-capture`.
Its `changes` job, 146075747212, ended its capture step `Keep the base this run measures against` at 12:27:07Z, and `gh api --method POST repos/cybermonklabs/legion/actions/runs/47647512949/cancel` ran at 12:27:10Z.
The job's step `Compute every filter from what each job reads` concluded `cancelled`, `changes` concluded `cancelled`, and its `changes-outputs` step was skipped.
The run's artifact list then held one artifact, `changes-base`, whose file names bb52199cff82465100dfe1bc49bd1651fd220774: the sha that the base step's line `edited-migrations base: bb52199c…` names.
The scratch branch was deleted after the reads.

| Fixture | Files | Command |
| --- | --- | --- |
| The recorded cancelled run of the base capture | `base-capture-job-146075747212.json` | `gh api repos/cybermonklabs/legion/actions/jobs/146075747212` |
| | `base-capture-artifacts-47647512949.json` | `gh api --paginate 'repos/cybermonklabs/legion/actions/runs/47647512949/artifacts?per_page=100' --jq '.artifacts[]'`, joined as one JSON array |
| | `base-capture-changes-base-47647512949.zip` | `gh api https://api.github.com/repos/cybermonklabs/legion/actions/artifacts/15987302529/zip` |
| | `base-capture-job-146075747212.base-step.log` | `gh api --allow-escape-sequences repos/cybermonklabs/legion/actions/jobs/146075747212/logs \| sed -n '25820,25842p'`: the base step's segment, from its `##[group]Run` line to its `edited-migrations base:` line, with no byte of those lines changed; the whole log is 2.5 MB |
