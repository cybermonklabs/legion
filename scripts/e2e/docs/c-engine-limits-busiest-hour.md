# c-engine-limits-busiest-hour.py

Read the busiest complete UTC hour of Dispatch requests within the default log bucket's retention window.
The command prints counts and times, never request text.
It reads as the caller's Google identity, with no impersonation.

```sh
LOGGING_PROJECT=<project of the container logs> \
  python3 scripts/e2e/c-engine-limits-busiest-hour.py <checkpoint-directory> [--days 30]
```

The caller needs Cloud Monitoring reads and Cloud Logging reads of the server containers.
`LOGGING_PROJECT` is required; the public repository names no deployment project.
The checkpoint directory must be under the caller's scratch directory.

## Checkpoints

`hours.json` holds each complete UTC hour's container log-entry total from Cloud Monitoring's `logging.googleapis.com/log_entry_count`.
The filter is namespace `dispatch`, container `envoy-dispatch`.
The first run fixes the window; later runs reuse it.
Each `hour-<UTC-start>.json` holds only that hour's request counts, keyed by method and route pattern.
It is written atomically when the entire hour has been read.
A resumed run skips each complete hour checkpoint.
It never writes a log entry's text or an access token.

The access token is refreshed at least every ten minutes and immediately after a 401.
A 429 or 503 pauses and retries the same page, without changing its counts.

## Maximum proof

Read hours in descending container-entry total.
A request line is one container log entry, so that total bounds the hour's request count.
Once the next unread hour's entry total is below the best request count already read, every unread hour is bounded by a smaller number.
The command prints that comparison, then the busiest hour and every route's count.
If that comparison never holds, it reads every hour.

This proves the maximum only for the fixed window recorded in `hours.json`, not for dates outside it.
The hourly container-entry totals and request-line filter must cover the same deployment and containers.
It is a count of requests, not their CPU cost.
