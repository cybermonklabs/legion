# Captured CI inputs

Every time below is UTC on **2026-12-08**.
An HTTP status is the response status, not the command's exit code.
All GitHub captures first saved the complete `gh api -i` stdout in scratch outside the checkout, including non-2xx responses.
Private and production captures passed through `ci-jobs scrub` before entering this directory.
Public API answers were also scrubbed because their actors and linked accounts extend beyond the fixture allow-list.
The pinned public octokit examples retain their source bytes and use the explicit public-example allow-list in `privacy_test.go`.
No credential or raw private capture is kept here.

## GitHub captures

For each path in this table, the command was `gh api -i "repos/cybermonklabs/legion/<path>"`, run from scratch outside a checkout.
The scrub kind was `github`, except `environments-branch-policy.json` (`environments`) and `deployment-statuses-job-url.json` (`deployment-statuses`).
The time is when the read started.

| File | Path after `repos/cybermonklabs/legion/` | UTC | Status |
| --- | --- | --- | --- |
| `runs-hour.json` | `actions/runs?created=2026-12-05T10:00:00Z..2026-12-05T10:59:59Z&per_page=100` | 00:45:23Z | 200 |
| `runs-saturated.json` | `actions/runs?created=2026-12-05&per_page=100` | 00:45:26Z | 200 |
| `runs-past-limit.json` | `actions/runs?created=2026-12-05&per_page=100&page=11` | 00:45:30Z | 200 |
| `jobs-all-p1.json` | `actions/runs/47717952337/jobs?filter=all&per_page=100&page=1` | 00:45:30Z | 200 |
| `jobs-all-p2.json` | `actions/runs/47717952337/jobs?filter=all&per_page=100&page=2` | 00:45:34Z | 200 |
| `attempt-jobs.json` | `actions/runs/47717952337/attempts/1/jobs?per_page=100` | 00:45:40Z | 200 |
| `approvals-empty.json` | `actions/runs/47717952337/approvals` | 00:45:43Z | 200, empty array |
| `environments-branch-policy.json` | `environments?per_page=100` | 00:45:44Z | 200 |
| `run-jobs-not-found.json` | `actions/runs/1/jobs?per_page=100` | 00:45:45Z | 404; gh exit 1 |
| `run.json` | `actions/runs/47717952337` | 00:45:45Z | 200 |
| `run-not-found.json` | `actions/runs/1` | 00:45:46Z | 404; gh exit 1 |
| `check-runs-no-commit.json` | `commits/0000000000000000000000000000000000000000/check-runs?per_page=100` | 00:45:47Z | 422; gh exit 1 |
| `run-attempt-1.json` | `actions/runs/47717952337/attempts/1` | 00:45:48Z | 200 |
| `run-attempt-2.json` | `actions/runs/47717952337/attempts/2` | 00:45:48Z | 200 |
| `runs-empty.json` | `actions/runs?created=2020-01-01..2020-01-02&per_page=100` | 00:57:16Z | 200 |
| `commits-window.json` | `commits?since=2026-12-05T10:00:00Z&until=2026-12-05T10:59:59Z&per_page=100` | 00:57:17Z | 200 |
| `pulls-updated.json` | `pulls?state=all&sort=updated&direction=desc&per_page=100` | 00:57:17Z | 200 |
| `deployment-statuses-job-url.json` | `deployments/8364741979/statuses?per_page=100` | 00:57:18Z | 200 |
| `check-runs-p1.json` | `commits/e2b16ec464ba0f05a1fa8b772d847f693581d37f/check-runs?filter=all&per_page=100&page=1` | 00:57:19Z | 200 |
| `check-runs-p2.json` | `commits/e2b16ec464ba0f05a1fa8b772d847f693581d37f/check-runs?filter=all&per_page=100&page=2` | 00:57:20Z | 200 |
| `check-runs.json` | Same read as `check-runs-p2.json`; the second page is the compact multi-App capture | 00:57:20Z | 200 |

The chosen head came from `runs-hour.json`.
Its two pages hold 178 check runs: 177 of `github-actions` and one of `app-35d9100c` (the other App's scrubbed slug).
Page 1 holds 100 Actions checks; page 2 holds 77 Actions checks and the other App's one check.
Several sampled heads exceeded 100 checks, contrary to the planning assumption that a two-page head could not be captured.
Twelve sampled heads supplied at most one non-Actions check each; two of those heads were also read with `filter=all`.
The requested two-non-Actions positive case is therefore derived below, rather than mislabelled as a live capture.
The selected captures and derived pagination links explicitly use `filter=all`, not GitHub's default `latest`.

These further reads use private values only as inputs:

| File | Command | UTC | Status and scrub |
| --- | --- | --- | --- |
| `installation-repositories.json` | `GH_CONFIG_DIR="$LEGION_GH_OWNERS_DIR/cybermonklabs" gh api -i '/installation/repositories?per_page=100'`, from scratch outside a checkout | 00:49:37Z | 200; `installation-repositories` |
| `environments-reviewers.json` | `gh api -i 'repos/<private-owner>/<private-repo>/environments?per_page=100'` | 00:49:37Z | 200; `environments` |
| `deployments-refused.json` | `gh api -i 'repos/<private-owner>/<private-repo>/deployments?environment=<environment>&per_page=100'` | 00:49:39Z | 403, `Resource not accessible by integration`; `github` |
| `approvals-repository-200.json` | `gh api -i 'repos/<private-owner>/<private-repo>/actions/runs/<run-id>/approvals'` | 00:57:33Z | 200, empty array; `approvals` |

`deployments-refused.json` retains `X-Accepted-Github-Permissions: deployments=read`, the rate headers and the error message.
The same deployment read through the broker's primary read profile at 00:50:17Z and fallback read profile also returned 403.
The observation does not establish that the App installation lacks the permission: it establishes that these routes refused this repository's deployment read.
The public repository's deployment-status read above succeeded.
A five-call approval search (one runs-list call and four approval calls at 00:57:30Z, 00:57:31Z, 00:57:32Z and 00:57:33Z) returned four empty arrays.
Only the last identical-shape empty answer is retained here; the non-empty approval shape is derived below.
Its filename is opaque rather than naming the private repository.

## Production captures

`<project>`, `<app-id>`, `<relay-service-prefix>`, `<private-owner>`, `<private-repo>` and other angle-bracket inputs must be supplied by the operator.
They are never their production values here.
The Prometheus and Monitoring commands consumed `gcloud auth print-access-token` in memory and supplied the Authorization header on curl's standard input (`-H @-`), never in argv or an output file.

The daemon routes were:

```sh
kubectl -n legion logs -l app=legion-infra-daemon -c legion --tail=-1 | grep github_rate_reading
gcloud logging read 'jsonPayload.msg="github_rate_reading" AND jsonPayload.app_id="<app-id>" AND labels."k8s-pod/app"="legion-infra-daemon"' --project <project> --freshness=30m --format json
```

| File | Command or route | UTC | Status and scrub |
| --- | --- | --- | --- |
| `legacy-rate-readings.log` | kubectl route above | 00:54:11Z | kubectl exit 0, six matching lines: three installations for each of two Apps; `daemon-log`; provisional names only, never a complete-list proof |
| `daemon-rate-readings-logging.json` | Cloud Logging route above | 00:54:11Z | exit 0, 15 JSON entries; `logging-json` |
| `daemon-rate-readings.log` | **derived**: each captured Cloud Logging entry's `jsonPayload`, encoded as one JSON line, then `ci-jobs scrub -kind daemon-log` | 00:59:43Z | 15 lines; provisional names only, with no inferred pass boundary |
| `sweep-summary.log` | `gcloud logging read 'resource.labels.container_name="envoy-dispatch" AND textPayload:"webhook redelivery sweep"' --project <project> --format json --limit 5` | 00:54:14Z | exit 0; `logging-json` |
| `sweep-failed.log` | `gcloud logging read 'resource.labels.container_name="envoy-dispatch" AND textPayload:"webhook redelivery sweep failed"' --project <project> --format json --limit 1` | 00:54:17Z | exit 0; `logging-json` |
| `sweep-summary-empty.log` | `gcloud logging read 'resource.labels.container_name="envoy-dispatch" AND textPayload:"webhook redelivery sweep" AND timestamp>="2026-11-01T00:00:00Z" AND timestamp<"2026-11-01T01:00:00Z"' --project <project> --format json` | 00:54:18Z | exit 0, empty array; `logging-json` |

For each Prometheus file the authenticated command was `curl -sS -G -H @- 'https://monitoring.googleapis.com/v1/projects/<project>/location/global/prometheus/api/v1/query' --data-urlencode 'query=<query below>' --data-urlencode 'time=<time below>'`.

| File | Query | Query time | Read UTC | Status |
| --- | --- | --- | --- | --- |
| `prometheus-sweep-writes.json` | `max by (pod) (nats_stream_last_seq{namespace="envoy",stream_name="KV_envoy_webhook_redelivery"})` | `2026-12-07T21:00:00Z` | 00:54:24Z | HTTP 200; `prometheus` |
| `prometheus-stream-limit.json` | `max by (pod) (nats_stream_limit_bytes{namespace="envoy",stream_name="ENVOY_NOTIFICATIONS"})` | `2026-12-07T21:00:00Z` | 00:54:24Z | HTTP 200; `prometheus` |
| `prometheus-sweep-writes-series.json` | `nats_stream_last_seq{namespace="envoy",stream_name="KV_envoy_webhook_redelivery"}[2h]` | Unix second `1796569200` | 00:54:58Z | HTTP 200; `prometheus` |

The initial two-hour series read at `2026-12-07T21:00:00Z` held only one series per pod, so it was not used.
A single `query_range` read of `count by (pod) (count_over_time(nats_stream_last_seq{namespace="envoy",stream_name="KV_envoy_webhook_redelivery"}[2h]))`, from `2026-11-30T21:00:00Z` to `2026-12-07T21:00:00Z`, step 3600 seconds, found times with more than one series.
The retained file uses the latest such sampled time.
The scrub dropped every label except `pod` and `stream_name`, including `is_meta_leader`, `is_stream_leader`, `meta_leader`, `stream_leader`, `server_id`, `exported_cluster` and `stream_raft_group`.
Those label changes split one server's sequence across series; after the scrub, multiple series deliberately have identical labels.
The file holds three series for `server-0`, three for `server-1` and five for `server-2`.
It must not be treated as one series per server.

| File | Command | UTC | Status |
| --- | --- | --- | --- |
| `relay-request-count.json` | `curl -sS -G -H @- 'https://monitoring.googleapis.com/v3/projects/<project>/timeSeries' --data-urlencode 'filter=metric.type="run.googleapis.com/request_count" AND resource.labels.service_name=starts_with("<relay-service-prefix>")' --data-urlencode 'interval.startTime=2026-12-07T21:00:00Z' --data-urlencode 'interval.endTime=2026-12-07T22:00:00Z' --data-urlencode 'pageSize=1000'` | 00:54:59Z | HTTP 200, nine series and no next page; `monitoring` |

Cloud Run service listing was refused.
A Monitoring request-count read for the same hour without a service-name filter supplied the service-name inputs instead.
The retained relay read filters the common prefix of the two relay services; it does not assume that there is only one service.

The CI sweep reader exercises these Logging, Prometheus and Monitoring captures without importing the package-main readers under `loadtest/`.
Its page-token tests derive multiple pages from the documented response envelopes, including an empty Logging page that still has a next-page token.
The tests retain exact summary and failed messages, ignore the derived resuming message, and reject malformed logfmt.
The Prometheus reader accepts the captured vector and matrix query-JSON forms and takes the maximum sequence for each pod.
The sequence fixture above keeps leadership-split series separate rather than adding them.
Monitoring's integer and double point forms both contribute to the relay delivery count.
The live sweep command saves its raw answers and result outside the checkout; these fixtures are response-shape evidence, not the live reading's result.

## Derived answers

Each file below is explicitly **derived**, not a recorded occurrence of its response.
The rate-limit and refusal shapes follow GitHub's REST [rate-limit guidance](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api) and [troubleshooting guidance](https://docs.github.com/en/rest/using-the-rest-api/troubleshooting-the-rest-api).
They are hand-written `gh api -i`-shape answers at a fixed reset, without issuing requests intended to trigger a real limit.

| File | Writer or basis | UTC | Status and reason |
| --- | --- | --- | --- |
| `secondary-retry-after.http` | Rate-limit guidance: secondary-limit message and `Retry-After: 60` | 00:59:43Z | derived 403 |
| `secondary-403.http` | Same message, remaining above zero, no `Retry-After` | 00:59:43Z | derived 403 |
| `secondary-429.http` | Same message, remaining above zero, no `Retry-After` | 00:59:43Z | derived 429 |
| `primary-exhausted.http` | Primary-limit guidance, remaining zero | 00:59:43Z | derived 403 |
| `integration-refused.http` | Troubleshooting: `Resource not accessible by integration`, remaining above zero, no `Retry-After` | 00:59:43Z | derived 403 |
| `saml-refused.http` | Authentication refusal naming SAML enforcement, remaining above zero, no `Retry-After` | 00:59:43Z | derived 403 |
| `server-error.http` | HTTP Bad Gateway answer in the same transport shape | 00:59:43Z | derived 502, covers transient-server backoff |
| `transport-eof.json` | `curl -sS -i --noproxy '*' --max-time 0.2 'http://127.0.0.1:<port>/'` against a local socket that reads the request and closes without a response | 00:59:43Z | derived local EOF/empty reply, exit 52; actual stdout/stderr/exit retained |
| `transport-timeout.json` | Same command against a local socket held open without a response until curl exits | 00:59:43Z | derived local timeout, exit 28; actual stdout/stderr/exit retained |
| `deployments.json` | GitHub's [List deployments response schema](https://docs.github.com/en/rest/deployments/deployments#list-deployments), then `scrub -kind deployments` | 00:59:43Z | derived 200 because the real private-repository read returned 403 at 00:49:39Z through the routes above |
| `deployment-statuses.json` | GitHub's [List deployment statuses response schema](https://docs.github.com/en/rest/deployments/statuses#list-deployment-statuses), with placeholder Actions run/job URLs, then `scrub -kind deployment-statuses` | 00:59:43Z | derived 200; same access refusal prevents selecting a real deployment |
| `approvals.json` | GitHub's [Get the review history response schema](https://docs.github.com/en/rest/actions/workflow-runs#get-the-review-history-for-a-workflow-run), then `scrub -kind approvals` | 00:59:43Z | derived 200 non-empty history because all four captured reads were empty |
| `check-runs-two-pages.json` | Clone records of `check-runs.json` into 101 unique placeholder IDs, 99 Actions and two other-App checks for one head; split 100/1 and add `filter=all` pagination links | 01:04:57Z | derived two 200 responses; a JSON array of two raw HTTP response strings; supplies the two-non-Actions counterexample |
| `sweep-resuming.log` | `packages/envoy/internal/dispatch/redeliver/sweep.go`, `Sweeper.Sweep`: the exact message `webhook redelivery sweep resuming after a gap` and its `cursor` and `since` attributes, wrapped like the captured Logging entries, then `scrub -kind logging-json` | 00:59:44Z | derived log entry; this is not a sweep summary or a failed sweep |
| `daemon-rate-reading-error.log` | `githubrate.Write` through a fixed-time `slog.NewJSONHandler`, from the daemon's empty-list Reading | 00:59:51Z | derived JSON line, no installation |
| `daemon-rate-reading-refused.log` | Same writer, the three Readings of the daemon's `refusedList`, one per held installation, all with `list the implement App's installations: request refused` | 00:59:51Z | derived three error lines, not an answered installation list |
| `daemon-rate-reading-own-error.log` | Same writer, an answered three-installation list with an error on only the second installation's own token read | 00:59:51Z | derived three lines, still an answered installation list |

The writer fixtures use placeholder owners, IDs, App slug, project and process, and fixed record time `2026-12-08T00:00:00Z`.
They were emitted by a temporary capture branch of `TestTheDerivedReadingFixturesAreTheWritersBytes` and its `readingFixtureBytes` helper, run with `CIJOBS_CAPTURE_DERIVED=1 go test ./loadtest/cijobs/ ./loadtest/cmd/ci-jobs/ -count=1 -run '^TestTheDerivedReadingFixturesAreTheWritersBytes$' -v`.
That capture branch was removed; the test now only recreates the writer's bytes and compares them with these files.
The approval schema gives creation dates on environments, not a top-level review creation date; the derived history does not invent a top-level timestamp.
The scrub can retain one if a writer supplies it.

## Pinned public webhook payloads

The command frame was:

```sh
s=$(mktemp -d "$TMPDIR/webhooks.XXXXXX")
git clone -q --filter=blob:none --no-checkout https://github.com/octokit/webhooks.git "$s/webhooks"
git -C "$s/webhooks" ls-tree -r --name-only aa80c24a3f55354465b8b1438d33dd5602956d0d payload-examples/api.github.com/workflow_job payload-examples/api.github.com/workflow_run payload-examples/api.github.com/check_run
git -C "$s/webhooks" show aa80c24a3f55354465b8b1438d33dd5602956d0d:payload-examples/api.github.com/<event>/<file>
```

For each row, `<event>/<file>` is the path after `octokit/` in its filename.
Every `git show` exited 0; every file is the source payload's bytes, not an HTTP answer or a derived example.
The UTC time records the extraction.

| File | UTC | Status |
| --- | --- | --- |
| `octokit/check_run/completed.1.payload.json` | 00:54:54Z | git exit 0 |
| `octokit/check_run/completed.payload.json` | 00:54:54Z | git exit 0 |
| `octokit/check_run/completed.with-organization.payload.json` | 00:54:55Z | git exit 0 |
| `octokit/check_run/created.payload.json` | 00:54:55Z | git exit 0 |
| `octokit/check_run/created.with-organization.payload.json` | 00:54:56Z | git exit 0 |
| `octokit/check_run/requested_action.payload.json` | 00:54:57Z | git exit 0 |
| `octokit/check_run/rerequested.payload.json` | 00:54:57Z | git exit 0 |
| `octokit/check_run/rerequested.with-organization.payload.json` | 00:54:59Z | git exit 0 |
| `octokit/workflow_job/completed.failure.with-organization.payload.json` | 00:55:00Z | git exit 0 |
| `octokit/workflow_job/completed.success.with-organization.payload.json` | 00:55:00Z | git exit 0 |
| `octokit/workflow_job/in_progress.payload.json` | 00:55:01Z | git exit 0 |
| `octokit/workflow_job/in_progress.with-queued-steps.payload.json` | 00:55:01Z | git exit 0 |
| `octokit/workflow_job/queued.payload.json` | 00:55:02Z | git exit 0 |
| `octokit/workflow_job/queued.with-deployment.payload.json` | 00:55:02Z | git exit 0 |
| `octokit/workflow_job/waiting.payload.json` | 00:55:03Z | git exit 0 |
| `octokit/workflow_run/completed.payload.json` | 00:55:03Z | git exit 0 |
| `octokit/workflow_run/completed.with-pull-requests.payload.json` | 00:55:04Z | git exit 0 |
| `octokit/workflow_run/requested.payload.json` | 00:55:04Z | git exit 0 |
| `octokit/workflow_run/requested.with-conclusion.payload.json` | 00:55:05Z | git exit 0 |

## Retained histories and per-suite reads

These four responses were captured through the `GITHUB_READ` broker route.
The granted value was read into a shell variable and unset before curl ran.
The Authorization header reached curl through standard input with `-H @-`.
Each command used `curl -sS -i`, the GitHub JSON Accept header and API version `2022-11-28`, and saved its response outside the checkout.
Every file then passed through `ci-jobs scrub -kind github`.
The times below are the response's Date header, not an inferred request start.
These are response-page fixtures, not assertions that a single page enumerates all branches or history.

| File | Path after `repos/cybermonklabs/legion/` | UTC | Status |
| --- | --- | --- | --- |
| `branches.json` | `branches?per_page=100` | 01:53:34Z | 200; 100 branch tips and a next-page link |
| `branch-commits.json` | `commits?sha=044d78a547e372dda26165a115bbe68ae2475eca&per_page=100` | 01:54:01Z | 200; a non-default retained tip's history, without a date cutoff, with its next-page link |
| `check-suites.json` | `commits/044d78a547e372dda26165a115bbe68ae2475eca/check-suites?per_page=100` | 01:54:01Z | 200; two suites |
| `suite-check-runs.json` | `check-suites/64321241139/check-runs?filter=all&per_page=100` | 01:54:09Z | 200; the selected suite has no check runs |

The scrub retains `parents`, `check_suites` and `check_suite` for the history and suite readers.
All branch names, actors, App identities, SHAs and identifiers in these files are scrubbed placeholders.

## Further derived collection inputs

These fixtures are derived, not evidence of a deployed installation-list producer or a real proxy failure.

| File | Basis and construction | Meaning |
| --- | --- | --- |
| `installation-list.log` | The daemon installation-list producer's approved `installation_list` field contract, in the captured slog JSON envelope, with three placeholder installation ids and owners at a fixed time | One atomic complete-list answer |
| `installation-list-logging.json` | The same derived line wrapped in the captured Cloud Logging `jsonPayload` and `timestamp` envelope | The same atomic answer through the fallback route |
| `many-check-suites.json` | Clone the scrubbed suite shape into 1,001 distinct placeholder suite ids on one head, split 100 per page and one on page 11, with next-page links | A JSON array of 11 raw HTTP answers; suite enumeration must continue beyond the commit check-runs endpoint's 1,000-suite cap |
| `superseded-check-runs.json` | Clone the scrubbed non-Actions record from `check-runs.json` into two distinct ids with the same App and name, with fixed in-window start/completion times | Both superseded records remain available to the later action counter |
| `broker-grant-ended.http` | `skill://agent-secrets`, “A secret behind the airlock”: proxy 407 means the grant ended | End the batch with its read pending; do not renew a grant in that batch |
| `broker-grant-read-failed.http` | The same broker contract: proxy 503 means the broker could not read the grant | Retryable transport backoff, not a repository refusal |

Population tests derive empty, partial replacement, added/removed installation, wrong-App and refused-latest-list rows from the complete snapshot's field contract.
They never infer boundaries between legacy rate lines.
The retained legacy rate captures and writer error variants test provisional or rejected source evidence only.
Only the deployed producer's actual output, with its separate build and producer-proof records, can establish the live population.
The positive deployment/status/approval variants above remain derived.
The real `deployments-refused.json` capture retains its status, permission header, rate headers and body unchanged.
The proxy tests serve the two proxy failures through a local CONNECT proxy and the real HTTP transport, rather than presenting them as GitHub repository answers.

