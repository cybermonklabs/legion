# session-capture.json

This is a real Prometheus HTTP API answer from a fresh session listener in builds Job `infra8775-capture-precise-dfq6b`.
It records a signed bootstrap replay, not production traffic or hand-written counts.
The raw answer's SHA256 is `c69abe7c57fb011ca1065364c0c3c30e8668c786624a06c0c1a074e592eca804`, and its stored object generation is `1796984925558643`.
The committed Biome-formatted JSON has SHA256 `27ac8215a3d569d8f4f3ce4064393f38da6ba585d7c933c42d151339367875e6`.
Formatting changes whitespace alone: the committed JSON must decode to the same answer as the raw source, including every label, value and timestamp.

## Source and repeatable method

- Listener source: `cybermonklabs/legion` commit `da67df11d1d53b299ca696c978749a0efdb5b539`.
- Generator and README procedure source: the same repository at commit `b69764d4679d90305cc0b8dac153b082e724a808`.
- Runtime: Go `go1.27.3 linux/amd64` and Prometheus `3.16.0`, revision `e2e28adeee2c5883d000fc82aca6008cfbf7e96d`.
- Query evaluation: Unix time `1796984916.336`, `2026-12-11T10:28:36.336Z`.
- Repeatable procedure: [Capturing a session read](../../README.md#capturing-a-session-read).
  The Job extracted and executed that README's `capture-procedure` bash block, whose SHA256 was `11d273c2a1d878e086c551e56c305be6081a98a34ba5d8e384d3747a18b23ec2` at the procedure source commit.

The listener, NATS and Prometheus ran together in one pod over loopback.
The generator used seed 1 and a bootstrap copy of `mix/provisional-2026-12-07.json`: its GitHub pairs were rescaled to a combined 90%, Slack `message` / `none` received 5%, and the generated Slack `mention` / `none` received 5%.
This bootstrap copy changes no share in the committed provisional mix.
Only the 10,000 mixed deliveries were replayed; none of the 291 supplemental bodies were sent.
The generated bootstrap manifest's SHA256 was `5dad583d311c62ea7dc79cf284058e23aefa5b18e274c4da4c2c4b05e6d7e9f7`.

After Prometheus scraped the replay's counters, `GET /api/v1/query` evaluated this single vector query at the fixed time above:

```promql
sum by (route, event, action, hook) (envoy_webhook_deliveries_total) or sum by (route, le) (envoy_webhook_body_bytes_bucket)
```

The fresh listener's cumulative counters give the replay's exact totals, without `increase()`.
The raw answer, `run.log`, `replay.txt`, `bootstrap-mix.json`, `bootstrap-manifest.json`, `mention-controls.json`, and the listener, NATS and Prometheus logs were saved as the Job's evidence.

## Replay and listener controls

Every mixed delivery returned HTTP 200, with no send errors:

| Route | Event | Deliveries |
| --- | --- | --- |
| `github` | `check_run` | 7,665 |
| `github` | `check_suite` | 714 |
| `github` | `issue_comment` | 25 |
| `github` | `merge_group` | 8 |
| `github` | `pull_request` | 99 |
| `github` | `pull_request_review` | 45 |
| `github` | `pull_request_review_comment` | 50 |
| `github` | `push` | 71 |
| `github` | `workflow_run` | 323 |
| `slack` | `message` | 500 |
| `slack` | `mention` | 500 |

The delivery counters total 9,000 for GitHub and 1,000 for Slack, equal to each route's histogram `+Inf` count.
The answer holds 82 samples: 27 positive delivery pairs, 37 zero-valued delivery cells and 18 route histogram buckets.
GitHub's hook is `1000001`; both Slack kinds have action `none` and hook `none`.
The listener's zero-valued cells, including Slack's action `other`, count no deliveries and create no pair.
Histogram samples carry only `route` and `le`, never event, action or hook.
Prometheus 3 writes finite bounds in decimal or scientific notation, such as `1024.0` and `1.048576e+06`.

The real-listener controls ran only after the baseline raw answer was saved, so neither control changes this fixture:

- A generated mention with inner `event.type` changed to `reaction_added`, then signed again, returned HTTP 200.
  The `message` counter rose from 500 to 501, while `mention` stayed at 500.
- A generated mention whose bytes changed after signing returned HTTP 401.

These controls test the listener's Slack classification and signature checks.
No octokit/webhooks schema validation is claimed for Slack.
`TestAMixFileIsBuiltFromAReading` derives pair and histogram expectations from this answer, then generates a corpus from its mix.
The adjacent negative-control copy tests refusal of one missing action label and acceptance after that label is restored.
A production reading and its regenerated corpus remain separate work.

## Redactions

None: the replay used scrubbed GitHub bodies, Slack's published callback, test-value derivations, padding and a test signing secret.
The hook and delivery IDs are generated test values.
The answer contains no deployment addresses or private project or bucket names.
