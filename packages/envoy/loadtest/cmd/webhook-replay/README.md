# webhook-replay

`webhook-replay` sends signed GitHub webhook deliveries to a listener's `/webhook/github` at fixed
rates. It is the replay half of the CI lane's combined load proof, which sets `ENVOY_CI_EVENTS`'
byte limit at ten times the stored bytes it measures with the event store's writer running: signed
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
then each send that failed, then for each class (`corpus`, `workflow_job`) its requested rate, the
sends its schedule asked for over `-duration`, those it issued, those it missed and the rate it
achieved. An arrival that finds all `-concurrency` slots taken, or that the replay reaches more
than 100 ms after it came due, is missed, not waited for or sent late, so a slow listener or a
stalled replay shows as missed load rather than as a burst. It exits 0 only when every class
issued its whole schedule at an achieved rate within 1% of the requested one and every delivery
was answered 2xx; 1 when a class sent nothing, fell short of its schedule (an interrupt included)
or of its rate, when a delivery was not answered 2xx, or when a send failed; and 2 on a usage
error or an input it cannot read. Size `-concurrency` above the rate times the answer time.

## The staging run

From `packages/envoy`, against the staging listener, with its webhook secret in a file only the
operator reads:

```sh
W=$(mktemp -d)
go run ./loadtest/cmd/webhook-corpus -mix loadtest/cmd/webhook-corpus/mix/provisional-2026-12-07.json -seed 1 -out "$W/corpus"
# Today's rate: workflow_job 29/s (the census of workflow_job deliveries, 7,518,671 in 72 hours); the corpus at the mix's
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
