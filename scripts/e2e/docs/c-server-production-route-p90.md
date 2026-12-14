# c-server-production-route-p90.py

- `c-server-production-route-p90.py`

  c-server-production's read of Dispatch's request log: for one window, how many requests each of six routes served, the handler's server time at the 50th, 90th and 99th percentile, and the database time, connection wait and calls at the 90th percentile.
  It reads and prints, and starts nothing.
  Needs `python3`, and a `gcloud` signed in to an account that may read the deployment's container logs

```sh
LOGGING_PROJECT=<project of the container logs> \
  python3 scripts/e2e/c-server-production-route-p90.py <START> <END>     # → the window's line, then one line for each route
```

`START` and `END` are RFC 3339 times, and `END` is exclusive;
a full UTC day is the check's unit.
A run without exactly these two arguments is refused before it reads anything:
the script prints `usage: LOGGING_PROJECT=<project of the container logs> python3 c-server-production-route-p90.py START END` on stderr and exits 2.
`LOGGING_PROJECT` names the Google Cloud project that holds the deployment's container logs.
This public repository names no such project, so the script refuses an unset or empty `LOGGING_PROJECT` before it reads anything:
it prints `required environment variable LOGGING_PROJECT is unset or empty` on stderr and exits 2.

For each route the script runs one `gcloud logging read` of the containers of the `dispatch` namespace in the window, for the log lines that hold `method=<method> route=<route> `, with `--limit=200000` and `--format=value(textPayload)`, so `gcloud` prints one log line for each entry.
The first five routes read the web app's requests alone, the lines that carry `web_build=` (the page's own build), which are the check's cohort;
the sixth reads the ask read for every caller.

| label | cohort | request |
| :--- | :--- | :--- |
| `open an ask` | `web app` | `GET /api/v1/asks/{id}` |
| `answer an ask` | `web app` | `POST /api/v1/asks/{id}/answer` |
| `read comments` | `web app` | `GET /api/v1/issues/{key}/comments` |
| `post a comment` | `web app` | `POST /api/v1/issues/{key}/comments` |
| `Send` | `web app` | `POST /api/v1/agents/{session_id}/messages` |
| `open an ask, all callers` | `all callers` | `GET /api/v1/asks/{id}` |

## Its output

The first line is `window <START> to <END> (end exclusive)`.
Each route's line then begins with the label padded to 26 characters, the cohort padded to 11, the method, the route and a colon, and goes on in one of three ways:

- `n=<count> p50=<ms> p90=<ms> p99=<ms> | db_ms p90=<ms> db_wait_ms p90=<ms> db_calls p90=<calls> | over 100 ms: <count>`

  `n` counts the lines that carry a number in `elapsed_ms`, and the three percentiles of `elapsed_ms` and the count over 100 ms are of those lines.
  A percentile is the value at index round(p × (n − 1)) of the sorted values, with a half rounded to the even index, as Python's `round` does.

- `n=<count>, fewer than 20: pending`

  fewer than 20 lines carry a number in `elapsed_ms`.

- `incomplete, the read reached the 200000-entry limit`

  `gcloud` printed 200000 entries, as many as `--limit` allows, so the read may have been cut short and the route gives no percentiles.
  The count is of every line `gcloud` printed, before the `elapsed_ms` filter.
  The script still reads and prints every other route, and then exits 1.

A line that carries no number for `db_ms`, `db_wait_ms` or `db_calls` is left out of that column, and the column then names how many lines it left out, as in `db_ms p90=23 (5 left out)`;
counted as 0, such a line can only lower the column's 90th percentile.
A column that no line carries prints `n/a`, as in `db_wait_ms p90=n/a (25 left out)`.
A route whose read is under the limit and whose lines all carry every key prints its line in the format earlier readings were printed in, byte for byte, so a reading compares with them.

The script exits 0 when every route's read was under the limit, 1 when one reached it, and 2 when it refused a run without exactly two arguments or an unset or empty `LOGGING_PROJECT`.
A `gcloud` that fails prints its own error on stderr, and the script then stops with Python's traceback, which names the command, and exit 1.

## Its test

`scripts/e2e/lib/c-server-production-route-p90.test.ts` runs the script with `python3` and a stand-in `gcloud` first on `PATH`, which prints the log lines a row gives each route's query and records the arguments it was given.
Its rows hold the limit, the left-out lines, `n/a`, the pending count, the refusals of a wrong argument count and of `LOGGING_PROJECT`, and the line of a route whose lines carry every key, which the row builds from the format earlier readings were printed in rather than from the script.
`bun test scripts/e2e/lib/c-server-production-route-p90.test.ts` runs it, and CI runs it in `//scripts/e2e/lib:bun_test` with the rest of `scripts/e2e/lib`.
