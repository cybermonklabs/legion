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

For each route the script runs one `gcloud logging read` of the containers of the `dispatch` namespace in the window, for the access lines (`dispatch: request`) whose method and route are the route's, with `--limit=200000` and `--format=json`, so `gcloud` prints each entry whole.
It reads each line in either form the server wrote it, by its members' names: the JSON object the server writes now (`logging.NewCloudHandler`), which Logging keeps as the entry's `jsonPayload`, or the text line of slog's text handler, which a build before it wrote and a rollback writes again, kept as the entry's `textPayload`.
The filter matches each member in both forms, and the script then keeps only the lines whose own `method` and `route` are the route's, so a line the filter matched inside another field, such as a quoted user agent, counts for nothing.
The first five routes read the web app's requests alone, the lines that carry `web_build` (the page's own build), which are the check's cohort;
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
Each route's line then begins with the label padded to 26 characters, the cohort padded to 11, the method, the route and a colon, and goes on in one of four ways:

- `n=<count> p50=<ms> p90=<ms> p99=<ms> | db_ms p90=<ms> db_wait_ms p90=<ms> db_calls p90=<calls> | over 100 ms: <count>`

  `n` counts the lines that carry a number in `elapsed_ms`, and the three percentiles of `elapsed_ms` and the count over 100 ms are of those lines.
  A percentile p is the value at rank ⌈p × n⌉ of the n values in ascending order, counting from 1, as the tree's press record and `p90_rank` in `packages/dispatch/e2e/acceptance/lib.sh` define it: the 90th percentile of 26 values is the 24th.

- `n=<count>, fewer than 20: pending`

  fewer than 20 lines carry a number in `elapsed_ms`.

- `incomplete, the read reached the 200000-entry limit`

  `gcloud` printed 200000 entries, as many as `--limit` allows, so the read may have been cut short and the route gives no percentiles.
  The count is of every line `gcloud` printed, before the `elapsed_ms` filter.
  The script still reads and prints every other route, and then exits 2.

- `not read, gcloud exited <status>: <gcloud's error>`, `not read, gcloud could not start: <the error>`, or `not read, gcloud printed no JSON: <the error>`

  the `gcloud` read failed, no `gcloud` could be started, or it printed no list of entries, so the route gives no figures.
  `gcloud`'s error output is printed on the route's line, its whitespace folded to single spaces.
  The script still reads and prints every other route, and then exits 2.

A line that carries no number for `db_ms`, `db_wait_ms` or `db_calls` is left out of that column, and the column then names how many lines it left out, as in `db_ms p90=23 (5 left out)`;
counted as 0, such a line can only lower the column's 90th percentile.
A column that no line carries prints `n/a`, as in `db_wait_ms p90=n/a (25 left out)`.
A route whose read is under the limit and whose lines all carry every key prints its line in the format earlier readings were printed in, byte for byte, so a reading compares with them.

The script exits 0 when it measured every route or found it pending, and 2 when it could not measure a route: a read that reached the limit, a `gcloud` read that failed, or one that printed no JSON list of entries.
It exits 2 too, before it reads anything, for a run without exactly two arguments or with an unset or empty `LOGGING_PROJECT`.
It judges no bound: the check compares each route's 90th percentile with 100 ms.
A `gcloud` read that succeeds passes its error output, such as a warning, through to stderr.

## Its test

`scripts/e2e/lib/c-server-production-route-p90.test.ts` runs the script with `python3` and a stand-in `gcloud` first on `PATH`, which prints the entries Logging makes of the log lines a row gives each route's query, text or JSON, and records the arguments it was given.
Its rows hold the nearest rank, for each percentile and for a database column, at sizes where an index of round(p × (n − 1)) picks another value (one rank low for the 90th percentile of 26, 28 and 29 values and the 99th of 70, one rank high for the 50th of 28); the limit; a `gcloud` that fails and one that cannot start; the left-out lines, `n/a`, the pending count, the refusals of a wrong argument count and of `LOGGING_PROJECT`; the line of a route whose lines carry every key, which the row builds from the format earlier readings were printed in rather than from the script, read from text lines, from JSON lines and from a window that holds both; and the lines that count for nothing: another route's, method's or message's, a web app line without `web_build`, and a field inside a quoted user agent.
`bun test scripts/e2e/lib/c-server-production-route-p90.test.ts` runs it, and CI runs it in `//scripts/e2e/lib:bun_test` with the rest of `scripts/e2e/lib`.
