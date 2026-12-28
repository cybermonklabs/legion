# index-build-times.sh

Times each concurrent index build of the checkout on `check_results` and `events` at production's sizes, with the settings of the server's start. It prints main's builds (`main`) beside those of this checkout (`new`), and one build that waits for an open transaction.

Needs about 10 GB of disk for the database and 1 GB of `maintenance_work_mem`.
Sizes: `CHECK_RESULTS_ROWS` (597000), `EVENTS_ROWS` (2870703), `HELD_SECONDS` (20).

Tools: `psql`, `git`, `python3`, `awk`.
Cases: `built`.
