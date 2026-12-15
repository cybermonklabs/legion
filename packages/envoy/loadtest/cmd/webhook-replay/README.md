# webhook-replay

`webhook-replay` sends signed GitHub webhook deliveries to a listener's `/webhook/github` at fixed
rates. It is the replay half of the CI lane's combined load proof
(dispatch://INFRA-3663/artifact/plan-md, "GitHub events and recovery", items 4 and 7): signed
fixtures of the combined mix sent to a staging listener, never the App's subscription.

Two inputs, either or both:

- `-corpus <dir>`: a `webhook-corpus` directory. Its GitHub deliveries (`deliveries.jsonl`, the
  large ones left out) are the measured mix of every other GitHub event, sent in turn at
  `-corpus-rate` a second.
- `-jobs <dir>`: recorded `workflow_job-*.json` bodies (`scripts/fixtures/github/recorded`), each
  compacted as GitHub sends a body, sent in turn at `-job-rate` a second.

Each send is a new delivery: a fresh `X-GitHub-Delivery` and the body signed again with the secret
in `-secret-file`, the staging listener's webhook secret, which the command never prints. With
`-redeliver-every n`, every n-th `workflow_job` is sent a second time right after its first answer,
under the same delivery id, as a redelivery is. Each send waits at most GitHub's 10 seconds for its
answer.

It prints, for each event and answer status, the count and the p50, p99 and largest answer time,
then each send that failed. It exits 0 when every delivery was answered 2xx, 1 when one was not or
a send failed, and 2 on a usage error or an input it cannot read.

## The staging run

Set `ENVOY_GITHUB_CI_COPIES=on` on the staging listener.
Use a corpus that includes both `workflow_run` and `check_run`, including PR-associated runs.
Check that each kind reaches `ENVOY_CI_EVENTS` before interpreting the storage measurements.
The copy counts are in `envoy_webhook_ci_copy_total` by `event` and `result`.
The job counter is separate so a busy workflow cannot hide a missing job subscription.
Check the listener's side of repairing the gap that turning copies off leaves (`deploy/README.md`, `ENVOY_GITHUB_CI_COPIES`).
Send a `workflow_run` of a pull request while its copy fails (503, no copy), again under the same delivery id with copies `off` (200, no copy), then again with copies `on` (200, one copy).

From `packages/envoy`, against the staging listener, with its webhook secret in a file only the
operator reads:

```sh
W=$(mktemp -d)
go run ./loadtest/cmd/webhook-corpus -mix loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json -seed 1 -out "$W/corpus"
# Today's rate: workflow_job 29/s (INFRA-8514's census, 7,518,671 a 72 hours); the corpus at the mix's
# measured GitHub rate (the mix file's deliveries over its reading's window).
go run ./loadtest/cmd/webhook-replay -url https://<staging listener>/webhook/github -secret-file "$SECRET_FILE" \
  -corpus "$W/corpus" -corpus-rate <mix rate> -jobs scripts/fixtures/github/recorded -job-rate 29 \
  -redeliver-every 100 -duration 1h
# Ten times: both rates times ten.
go run ./loadtest/cmd/webhook-replay -url https://<staging listener>/webhook/github -secret-file "$SECRET_FILE" \
  -corpus "$W/corpus" -corpus-rate <10 x mix rate> -jobs scripts/fixtures/github/recorded -job-rate 290 \
  -redeliver-every 100 -duration 1h
```

Read beside each run: `envoy_webhook_ci_lane_total` by result, `ENVOY_CI_EVENTS`' stored bytes per
replica (`nats_stream_total_bytes`), the event store writer's lag, and each NATS server's memory and
disk.
