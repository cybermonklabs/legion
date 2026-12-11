# no-action-label.json

This file is hand-written in the Prometheus HTTP API's instant-query response form, not captured from a listener or a deployment.
It models a listener before the delivery counter gained its `action` label, while body-size buckets remain per route.
Its counts and evaluation time are independent of the captured positive fixture beside it.

## Form and model

The response has `status: success`, `data.resultType: vector`, and samples with a `metric` label set and a `[time, "value"]` pair, as documented at https://prometheus.io/docs/prometheus/latest/querying/api/.
An aggregation drops `__name__` from its answer.
The modeled query is:

```promql
sum by (route, event, hook) (increase(envoy_webhook_deliveries_total[7d]))
or
sum by (route, le) (increase(envoy_webhook_body_bytes_bucket[7d]))
```

Delivery samples carry `route`, `event` and `hook`, but no `action`, including `push` and Slack deliveries.
The two `check_run` hooks count 6,800.5 and 999.5 deliveries; fractional counts model `increase()` extrapolation.
The remaining GitHub counts are `check_suite` 700, `workflow_run` 120, `pull_request` 60, `push` 80, `issues` 20 and `security_and_analysis` 10.
Slack counts are `message` 3 and `mention` 7, both with hook `none`.
GitHub's total is 8,790 and Slack's is 10.
The route-only histograms use the listener's finite bounds: 1024, 4096, 16384, 65536, 262144, 1048576, 4194304 and 16777216 bytes, followed by `+Inf`.
GitHub's bounds are written as decimals (`1024.0`) and Slack's as integers (`1024`); the captured read beside this file also holds Prometheus 3's scientific form (`1.048576e+06`).
The listener's metric definitions and bucket bounds are in `packages/envoy/internal/webhook/series.go` at commit `da67df11d1d53b299ca696c978749a0efdb5b539`.
The evaluation time 1796601600 is 2026-12-07T00:00:00Z and is an invented test value.

`TestTheMixBuilderRefusesAReadWithNoActionLabel` requires a refusal naming the missing label and a delivery series, with no mix written.
Its control adds an action label to each delivery sample without changing any bucket: `completed` for checks, `in_progress` for workflow runs, `edited` for pull requests, `other` for issues, and `none` for the remaining events.
That control excludes `issues/other`, the schema-less `security_and_analysis` pair and Slack `mention`, then checks retained normalization and the unchanged route histogram.

## Redactions

None: nothing in this file was read from a deployment.
Hook IDs `1000001` and `1000002` are test values.
