# Dispatch `/metrics` fixtures

`head.txt` and `head-2.txt` are two real captures of a Dispatch server's `/metrics`, built at the
head (commit f728f553), carrying the server's `envoy_dispatch_` series, among them the ones the judge reads
(`envoy_dispatch_http_request_duration_seconds`, `envoy_dispatch_db_pool_acquire_seconds`,
`envoy_dispatch_outbox_oldest_unsent_seconds` and `envoy_dispatch_live_delivery_seconds`) with their buckets. They were read with

    curl -fsS "$base/metrics"

from `stack.sh` (a `builds` Job: `stack.sh setup`, `start`, `seed --force`, `reset`), the first
after 100 reads of `GET /api/v1/issues/LGA-1`, 10 reads of a missing key and one comment with a live
socket open; the second after 50 more reads, 5 more misses and one more comment (so the route reads
150 under 2xx and 15 under 4xx across the two). The judge's per-process sampler
(`metrics.go`, `scrapeEnvoyMetrics`/`parseMetrics`) reads this exposition format.
