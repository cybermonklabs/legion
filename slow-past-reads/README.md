# The slow reads at a past time: how they were measured

INFRA-7377. The numbers are in dispatch://INFRA-7377/comment/2d173b28-d0bc-424f-b974-c61664e7a782.

- `zz_readers_test.go.txt` is a test of `packages/envoy/internal/dispatch/api` at `d60a27bcee571d0f5fb159b1aa359014a2927247`, the last commit that holds both readers.
  It makes the event log with `newAsOfSyntheticCorpus` at production's size, gives one issue 4,620 comments and about 61,000 events, sets the payload sizes, writes the delivery attempts, derives the present tables and lifts the 30 s statement limit.
  All data is generated.
- `run.sh` is the script of the build Job. Put the test's text at the marked line.
  The Job had 14 CPUs and 40 GiB for the test, and 8 CPUs, 24 GiB and an 80 GiB disk for PostgreSQL, with `shared_buffers=4GB` and `max_wal_size=16GB`.
- `comments-large-recent.plan.json.gz` is the plan of the lookup that takes 41.7 s. `comments-large-index.plan.json.gz` is the same lookup with the scratch index, 4.3 s.
- `zz_split_test.go.txt` and `run-split.sh` split a small read into binding, describing, planning, execution and the server's own work.
  They run on `main` and on `1d21dcb558ed3475ffd1dc250610c21fb2683e3c`, on the same generated database.
