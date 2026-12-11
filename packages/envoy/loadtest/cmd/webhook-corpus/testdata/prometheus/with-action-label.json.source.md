# with-action-label.json

This is a real Prometheus HTTP API response captured from a fresh session listener, not hand-written counts and not production traffic.
The raw API answer, query, tool versions, scrape output and replay logs were recorded alongside the capture run.
The committed JSON preserves the API response's values and labels; repository formatting may change its whitespace.
The raw API response has SHA256 `ff5c447e682efb472816c025575b521922b619f795b463ecb4090c163d0bfbaf` before formatting.

## Source and method

- Listener source: `cybermonklabs/legion` commit `da67df11d1d53b299ca696c978749a0efdb5b539`.
- Corpus generator source: the same repository at commit `abcfd65888d7671b9c1fb4bb2b2afa87e33d3f0c`.
- Corpus: `mix/provisional-2026-12-07.json` at that generator commit, seed 1, with only its 10,000 mixed deliveries replayed, not supplemental bodies.
- Runtime: Go `go1.27.3 linux/amd64` and Prometheus `3.16.0`, revision `e2e28adeee2c5883d000fc82aca6008cfbf7e96d`.
- Replay: 2026-12-11T08:46:05Z through 2026-12-11T08:46:15Z.
- Query evaluation: Unix time 1796978781, 2026-12-11T08:46:21Z.

The capture started a fresh listener and Prometheus, replayed signed corpus deliveries and queried `GET /api/v1/query` after Prometheus scraped their series.
It used cumulative counters, not `increase()`, because a fresh listener's counts give the exact replay totals:

```promql
sum by (route, event, action, hook) (envoy_webhook_deliveries_total)
or
sum by (route, le) (envoy_webhook_body_bytes_bucket)
```

All 9,997 GitHub deliveries and 3 Slack deliveries returned HTTP 200, with no send errors.
For each route, the sum of delivery-count samples equals that route's histogram `+Inf`: GitHub 9,997 and Slack 3.
The response contains 80 samples, including 26 positive delivery pairs, zero-valued delivery cells and 18 route bucket samples.
GitHub uses hook `1000001`; Slack's positive pair is `event="message", action="none", hook="none"`.
Buckets carry only `route` and `le`, with the eight finite bounds in `packages/envoy/internal/webhook/series.go` at the listener commit, followed by `+Inf`.
Prometheus 3 normalizes their `le` strings to decimal or scientific notation, such as `1024.0` and `1.048576e+06`.
The listener's zero-valued action cells are not deliveries and must not create zero-share pairs or exclusions.

`TestAMixFileIsBuiltFromAReading` computes expected mapped pair counts, exclusions, normalized shares and route histograms from this file itself.
It then builds a corpus from the mix and checks that corpus against the mix's shares and size quantiles.
A production reading and the corpus regenerated from it remain separate work; this session capture does not replace them.

## Redactions

None: the replay used the generator's scrubbed GitHub bodies, Slack's published body and test signing secret.
The hook ID and delivery IDs are generated test values.
The answer contains no deployment addresses or private project or bucket names.
