package main

const tablesColumnsHelp = `The columns of TABLES.md, table by table. Each column reads name: meaning [unit; source]. The window
is the measured window (-duration). "Cores" means CPU-seconds per second. A cell is "-" when it has
no value, and also when the read that it comes from failed; a failed read also marks the step name
with (commit rows not read), (1 failed read) or (<n> failed reads) (below), so no cell shows a
failed read as a measured 0. A source is a field of the step's summary.json unless it names another
file. When a step is set aside, TABLES.md opens with "SET ASIDE: no pass and no failure.", each
set-aside step and why, before its first table, and the step's name carries the mark (set aside) in
every table.

Events, delivery and requests

  step: The step name, with the mark (set aside) when the step is set aside, (<process> exited) when
      a stack process exited during the step, and (commit rows not read) when the run's commit rows
      could not be read (below). [name; config.step, set_aside, stack_exits, events.commits_error]
  start (UTC): The start of the window. [date and time; meta.json window_start]
  sessions: The simulated sessions. [count; config.sessions]
  events/s target / offered / committed: The target rate, then the offered writes and the committed
      writes, each divided by the window. "0" when the target is 0. The target is --events times the
      schedule's time-weighted mean factor (1 without --schedule). Committed is "-" when the commit
      rows were not read. [writes per second; config.events_per_s, config.schedule,
      events.offered_per_s, events.committed_per_s]
  write errors non-2xx / transport: The offered writes that got a status outside 2xx, then the
      offered writes that ended with no complete response: a connection error, the 30 s client
      timeout, or a failed read of the spec before an upload. A 429 or 503 answer to that read is
      the upload's status outside 2xx, not a transport error (the connection failures, below).
      [count; events.write_errors.non_2xx, events.write_errors.transport]
  write refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL: The offered writes
      whose answer outside 2xx carried each refusal code in its JSON code: 429 OVERLOADED
      (admission), 503 DATABASE_BUSY (a pool's acquire bound), 503 REQUEST_TIMEOUT (a read's
      deadline), 429 EDIT_QUEUE_FULL (a document's writer gate). The other answers outside 2xx are
      events.refusals.other_non_2xx. [count; events.refusals.codes]
  write connect timeout / refused / reset / response timeout: The offered writes with no complete
      response, by connection failure (the connection failures, below). [count;
      events.refusals.connection_failures]
  write refusal ms p50 / p99: The write latency of the writes answered 429 or 503: from arrival to
      the end of the answer. [ms; events.refusals.refusal_ms]
  delivery ms from arrival p50 / p99: Delivery latency from arrival, over every issue-topic receipt
      of a primary event. "-" when the commit rows were not read. [ms;
      events.delivery_ms_from_arrival]
  delivery ms from commit p50 / p99: Delivery latency from commit, over the same receipts. "-" when
      the commit rows were not read. [ms; events.delivery_ms_from_commit]
  issue-topic receipts got / expected: The issue-topic receipts of primary events, then the expected
      number. "-" when the commit rows were not read. [count; events.issue_topic_receipts,
      events.expected_issue_topic_receipts]
  req/s target / sent: The target rate, then the requests sent in the window divided by the window.
      "0" when the target is 0. The target is --requests times the schedule's time-weighted mean
      factor (1 without --schedule). The mark (below 95%) follows when the sent rate is below 95% of
      the target. [requests per second; config.requests_per_s, config.schedule,
      requests.target_per_s, requests.sent_per_s, requests.below_target]
  req 2xx: The share of sent requests that got a 2xx status. [percent; requests.ok_2xx ÷
      requests.sent]
  req ms p50 / p99: Request latency, from arrival (as for a write) to the end of the response body,
      over every sent request, failures included. A failed request counts with the time it took to
      fail: about 30,000 for the client timeout, and about 5,000 for the 5 s connect timeout. A
      request that never connected has no arrival, so its time starts when the client began the
      request. [ms; requests.latency_ms]
  req refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL: The same as for
      writes, over the sent requests. [count; requests.refusals.codes]
  req connect timeout / refused / reset / response timeout: The same as for writes, over the sent
      requests. [count; requests.refusals.connection_failures]
  req refusal ms p50 / p99: The request latency of the requests answered 429 or 503. [ms;
      requests.refusals.refusal_ms]
  requests dropped at the in-flight cap: The requests scheduled in the window that the generator did
      not send, because 25,000 were in flight. [count; requests.dropped_inflight_cap]

A refusal column reads "-" for a summary.json from before refusals were counted.

Connection failures. The request trace records whether the request got a connection (httptrace
GotConn). A request that did not:

  * connect refused: the dial was refused (ECONNREFUSED).
  * connect timeout: the dial timed out (the error that ConnectDone reports, after the client's 5 s
    dial timeout), or the client's 30 s timeout ran out while it waited for a connection.
  * reset: any other failure.

A request that got a connection: response timeout when the client's 30 s timeout ran out while it
waited for or read the response, reset otherwise (a reset or an EOF on the connection). A failed
read of the spec before an upload with no connection failure, such as an answer without the revision
token, counts in write errors … transport but in none of these columns. A 429 or 503 answer to
that read is Dispatch refusing the upload: it counts as a refusal of the write, with the read's code
and latency (write errors non-2xx, the write refusal columns and write refusal ms), not as a
transport error.

Each write also records the connection it rode, from the same trace (GotConnInfo): whether the
transport dialled it or took it from its idle pool, and how long it had been idle. run.log names it
on every failed write, after the error: a new connection, a reused connection idle for 412ms, or no
connection. An EOF with no answer is a connection the server closed without telling the client. The
trace says whether a failed write took a pooled connection and how long that connection had sat
there.

The below-target mark. (below 95%) in req/s target / sent means that the step sent fewer than 95% of
its target requests per second. Its request columns then describe a lighter load than its name says.
TABLES.md repeats this under the table when a row has the mark.

The stack-exit mark. (dispatch exited) after the step name, in every table, means that the named
stack process (dispatch, listener, nats, proxy or postgres) exited during the step (stack_exits in
summary.json). The step failed, and its row does not measure the load: its numbers show a stack
without that process. TABLES.md repeats this under the first table when a row has the mark.

The commit-rows mark. (commit rows not read) after the step name, in this table, the
write-latency-by-kind table, the resources table, the delivery-from-sending table and the two
recovery tables, means that loadgen could not read the run's rows of public.loadtest_event_commits:
the database has no commit-trigger.sql, or Postgres did not answer. events.commits_error says why.
Every cell that depends on those rows shows "-", not a measured 0: here the committed rate, both
delivery latencies and the receipts; per kind the committed count; in the resources table the
Dispatch CPU-s per operation; the delivery from sent and the live frame latency from write response;
and in the recovery tables the recovery seconds, each window's committed events and whether it
recovered. The step failed. TABLES.md repeats this under each table where a row has the mark.

Generator pacing and accept backlog

What the generators sent against their schedule, how late their latest arrival was, and the API
listener's accept backlog and the box's TCP opens over the window. A summary.json from before these
readings shows "-" in their cells. Under the table, Not measured names each step whose backlog,
limit or opens were not read, with why (accept.backlog_error, limit_error, opens_error).

  step: The step name, with its marks. [name; config.step]
  requests sent / scheduled: The requests the generators let go in the window, then those the
      schedule put in it; an arrival counts in its scheduled second unless sent more than 100 ms
      late. [count; pacing.requests.sent, pacing.requests.scheduled]
  requests most over schedule: The window's second furthest over its schedule, sent / max(scheduled,
      10), and that second, counted from the window's start: 1.04x (s 17). "-" with nothing
      scheduled or sent. [ratio, then second; pacing.requests.max_over,
      pacing.requests.max_over_second]
  requests max lateness ms: The most any request the window's schedule held was sent after its
      scheduled time. "-" with none. [ms; pacing.requests.max_lateness_ms]
  events sent / scheduled: The same for the event writes. [count; pacing.events.sent,
      pacing.events.scheduled]
  events most over schedule: The same for the event writes. [ratio, then second;
      pacing.events.max_over, pacing.events.max_over_second]
  events max lateness ms: The same for the event writes. [ms; pacing.events.max_lateness_ms]
  set aside: "yes:" when the step is set aside, with <n> seconds, the seconds of the window that
      broke the rule, and no <kind> recorded for each kind the step was to send that recorded
      nothing scheduled; "no" otherwise. [yes or no; set_aside.seconds, set_aside.unrecorded]
  accept backlog max / limit: The window's highest rx_queue of the API listener's LISTEN socket,
      then the queue's limit (somaxconn). [connections; accept.backlog_max, accept.backlog_limit]
  seconds above half the limit: The window's readings, one a second, whose rx_queue was above half
      the limit. [count; accept.seconds_above_half]
  opens max/s active / passive: The most Tcp: ActiveOpens, then PassiveOpens, that /proc/net/snmp
      gained in one second of the window. [per second; accept.active_opens_max_per_s,
      accept.passive_opens_max_per_s]

Each population of a two-population step

The table is there only when a step drove two populations at once (loadgen run -seed with
-loop-seed). It has one row for each population of such a step: baseline is production's own load,
drawn from seed.json with -event-mix and the production routes loadgen holds embedded, and loop is
the spec loop's load, drawn from the loop seed with -loop-event-mix and -route-mix. The step's row
in the first table counts the two together. Each source below is a field of the population's entry
in populations.

  step: The step name, with the mark (commit rows not read) as in the first table. [name;
      config.step, .events.commits_error]
  population: baseline or loop. [name; .name]
  seed: The seed file that the population draws from. [path; .seed]
  event mix: The name of the population's write mix. [name; .event_mix.name]
  events/s target / offered / committed: As in the first table, for the population's own writes. Its
      target is its portion of --events: -baseline-events for baseline and the rest for loop, times
      the schedule's time-weighted mean factor. "0" when the target is 0. [writes per second;
      .events_per_s, config.schedule, .events.offered_per_s, .events.committed_per_s]
  write errors non-2xx / transport: As in the first table, for the population's own writes. [count;
      .events.write_errors]
  delivery ms from arrival p50 / p99: As in the first table, over the receipts of the population's
      own primary events. [ms; .events.delivery_ms_from_arrival]
  issue-topic receipts got / expected: As in the first table, for the population's own primary
      events. [count; .events.issue_topic_receipts, .events.expected_issue_topic_receipts]
  req/s target / sent: The population's portion of --requests (-baseline-requests, or the rest)
      times the schedule's mean factor, then its requests sent in the window divided by the window.
      "0" when the target is 0. [requests per second; .requests_per_s, config.schedule,
      .requests.sent_per_s]
  req 2xx: The share of the population's sent requests that got a 2xx status. "-" when it sent none.
      [percent; .requests.ok_2xx ÷ .requests.sent]
  req ms p50 / p99: As in the first table, over the population's own requests. [ms;
      .requests.latency_ms]

Write latency by kind

There is one column per kind, in this order: comment, anchored, reply, edit, upload, then the three
kinds of the spec loop: verdict, requirement, status.

  step: The step name, with the mark (commit rows not read) when the run's commit rows could not be
      read (the commit-rows mark, above). [name; config.step, events.commits_error]
  comment ms p50 / p99 (committed / offered): Write latency of the kind's writes that got a 2xx
      status: from arrival to the end of the response body. Then the committed and offered writes of
      the kind. "-" alone when the step offered no write of the kind. "-" before the counts when no
      write of the kind got a 2xx status. "-" for committed when the commit rows were not read. [ms,
      then count; events.by_kind.comment.write_ms, .committed, .offered]
  anchored ms p50 / p99 (committed / offered): The same for anchored. [ms, then count;
      events.by_kind.anchored]
  reply ms p50 / p99 (committed / offered): The same for reply. [ms, then count;
      events.by_kind.reply]
  edit ms p50 / p99 (committed / offered): The same for edit. [ms, then count; events.by_kind.edit]
  upload ms p50 / p99 (committed / offered): The same for upload. The write latency covers the POST
      only, not the GET before it. [ms, then count; events.by_kind.upload]
  verdict ms p50 / p99 (committed / offered): The same for verdict, an edit that replaces the text
      of a proposal's review page. [ms, then count; events.by_kind.verdict]
  requirement ms p50 / p99 (committed / offered): The same for requirement, a comment anchored on a
      quote of a proposal's part document. The write latency leaves out the write that opens a new
      part document. [ms, then count; events.by_kind.requirement]
  status ms p50 / p99 (committed / offered): The same for status, a reply that resolves or reopens a
      requirement thread. [ms, then count; events.by_kind.status]

events.by_kind.<kind> also holds primary_type and the kind's delivery latencies.

Resources

The sampler reads every 5 s. It uses the samples from the window start to 5 s after the window end.
A process's cores are its CPU ticks at the last of those samples minus the ticks at the first,
divided by 100 ticks per second and by the seconds between the two samples.

  step: The step name, with the mark (commit rows not read) when the run's commit rows could not be
      read (the commit-rows mark, above), then (1 failed read) or (<n> failed reads) when n of the
      sampler's Postgres and pprof reads in the window failed (below). [name; config.step,
      events.commits_error, resources.pg_read_errors, resources.pprof_read_errors]
  Dispatch cores mean / peak 5 s: Dispatch's mean cores in the window, then its highest cores in one
      5 s sample interval. [cores; resources.cpu_cores_mean.dispatch,
      resources.cpu_cores_peak_5s.dispatch]
  Postgres cores: Mean cores of the stack's Postgres: the postmaster, its live children and the
      postmaster's time for children that exited. [cores; resources.cpu_cores_mean.postgres]
  listener cores: Mean cores of the listener. [cores; resources.cpu_cores_mean.listener]
  NATS cores: Mean cores of nats-server. [cores; resources.cpu_cores_mean.nats]
  loadgen cores: Mean cores of the loadgen run process: the generators, the sessions and the
      samplers. [cores; resources.cpu_cores_mean.loadgen]
  proxy cores: Mean cores of the latency proxy. [cores; resources.cpu_cores_mean.proxy]
  box busy: The share of the box's total CPU time (all CPUs) that was not idle or I/O wait, from
      /proc/stat. [percent; resources.sys_busy_frac]
  box busy before / gate: The same share over 5 s just before the step, read by run-step.sh before
      its reset, while Dispatch is stopped: the other work on the machine, other roles' processes in
      the pod included. Above 10%, the step shared the box (run.log warns); after the slash, the
      reading of the quiet-box gate the step started on, at or under LOADTEST_MAX_BUSY_BEFORE, and
      "-" for a step run without the gate. [percent; meta.json box_busy_before / box_busy_gate]
  Dispatch RSS max MiB: Dispatch's highest resident memory (VmRSS) in a sample. [MiB;
      resources.rss_mib_max.dispatch]
  Dispatch working set max MiB: The highest working set of Dispatch's container in the window:
      memory.current less inactive_file. The column is there only when a step's directory holds
      cgroup.json (loadgen cgroup-merge of a cluster sampler's reads). Such a step's Dispatch,
      Postgres, listener, NATS (the sum of the nats-* pods) and loadgen cores come from cgroup.json
      too. "-" with the mark (cgroup failed) when cgroup.json marks the step failed. [MiB;
      cgroup.json roles.dispatch.working_set_bytes_max]
  heap live MiB p50 / max: Dispatch's live heap, read every 15 s under -heap-samples: the in-use
      bytes of its heap profile (/debug/pprof/heap, the sum of inuse_space), a sampled estimate, not
      runtime.MemStats HeapInuse. "-" for a step run without that flag, which is the default: it
      read no heap (below). A step of an older run, whose summary.json holds
      resources.heap_inuse_mib (runtime.MemStats HeapInuse from ?debug=1) in its place, shows that
      with the mark (MemStats HeapInuse, older run), and a note under the table says it is a
      different metric. [MiB; resources.heap_live_mib, or an older run's resources.heap_inuse_mib]
  goroutines p50 / max: Dispatch's goroutines, from /debug/pprof/goroutine?debug=1. [count;
      resources.goroutines]
  goroutines waiting for a pool connection p50 / max: Dispatch's goroutines with a pgx pool Acquire
      frame (puddle) in their stack. [count; resources.pool_acquire_goroutines]
  Postgres connections max: The highest number of pg_stat_activity rows for database dispatch. It
      includes up to 5 connections of loadgen: the sampler, the lock probe, the ungranted-lock
      sampler, the transaction-id hold sampler and the transaction-id probe; a step with editors
      adds 2 (the room sampler and the durable probe), and the window's two readings of
      artifact_versions hold 1 for a moment each. [count; resources.pg_conns_total.max]
  connections waiting on a lock p50: The p50 of dispatch connections with state active and wait
      event type Lock, over the samples that saw at least one. "0" when no sample saw one. An
      advisory lock wait has this type. [count; resources.pg_conns_by_state["active|Lock"]]
  Dispatch CPU-s per operation: Dispatch's mean cores divided by the operation rate. An operation is
      a committed write or a sent request in the window. "-" when the commit rows were not read.
      [CPU-seconds; resources.dispatch_cpu_s_per_op]
  pod CPU throttled periods / ms: How often and how long CFS stopped the processes of the pod
      loadgen run runs in over the window for passing that pod's CPU quota, from its cpu.stat at the
      window's start and end: on the local stack that pod is the server's too, so a cell other than
      "0 / 0" means the pinned server was stopped with the rest of the pod for part of the window;
      on a cluster copy it is the runner pod alone, and Dispatch's throttling is cgroup.json's
      throttled_s; "-" means cpu.stat was not read (null, never 0). [count / ms;
      resources.cpu_throttled_periods, resources.cpu_throttled_ms]

resources also holds every process's RSS, Postgres connections by state, and NATS messages in and
out per second and slow consumers. The NATS rates are over the first and last in-window /varz reads
that worked, null when fewer than two worked; slow consumers are the last such read's, null when
none worked. Under -allow-foreign, loadgen has no stack pids, so only the loadgen cores have a
value, and no stack process is checked for an exit.

A sample's read of pg_stat_activity fails when the query fails or the sampler cannot connect; its
read of Dispatch's goroutine or heap profile fails when the GET fails, answers other than 200, or
holds no goroutine total (for the heap: does not parse as a profile, or has no inuse_space or
inuse_objects); its read of NATS /varz fails when the GET fails, answers other than 200 or holds no
JSON. resources.pg_read_errors counts the in-window samples whose Postgres read failed,
resources.pprof_read_errors the in-window goroutine and heap reads that failed, and
resources.nats_read_errors the in-window NATS reads that failed. The row carries the mark (1 failed
read) or (<n> failed reads) with the sum of the first two; no column shows the NATS reads. run.log
shows the first three of each kind and their total; its totals count every sample from the warm-up
to the end of the grace period, while pg_read_errors, pprof_read_errors and nats_read_errors count
in-window samples only, so the two totals can differ. A failed read enters no statistic, so the
Postgres, goroutine, pool-waiter and heap columns are over the reads that worked, and a column with
no read that worked shows "-", not 0. TABLES.md repeats this under the table when a row has the
mark.

Why the harness reads no heap profile in the window. By default the sampler takes no heap profile
from Dispatch while the window runs: it sends no request to /debug/pprof/heap at all, heap live MiB
p50 / max shows "-", and Dispatch's resident memory (Dispatch RSS max MiB, read from /proc) is the
memory the tables show. Dispatch writes any heap profile itself, inside its own process, so every
profile read inside the window is charged to the CPU this harness measures for Dispatch. The
goroutine profile is far cheaper to render and stays. The binary profiles at the window's edges stay
too (heap-start.pprof, heap-end.pprof, and heap.pprof and heap.txt after the CPU profile): they are
taken before the window's measured work, or once it has ended.

Reading the heap in the window: -heap-samples. A run given -heap-samples (run-step.sh
--heap-samples, and every cluster.sh step, whose curves show the heap series) reads Dispatch's live
heap every 15 s inside the window, as the heap live MiB p50 / max column describes. That read takes
the binary profile (/debug/pprof/heap, no ?debug=1). It is not free, though: Dispatch writes the
binary profile itself, inside the process, so those writes are charged to the CPU this harness
measures for Dispatch. Use the flag where the heap is the question (a capacity curve, a leak hunt),
and leave it off where Dispatch's CPU is (a replay that compares one build against another).

Pools and admission

The 5 s sampler tries to scrape Dispatch's Prometheus endpoint (GET <metrics>/metrics). The legacy
startup path sets that port via DISPATCH_METRICS_ADDR. The sampler keeps every dispatch_* series it
reads in samples.json under metrics. The table uses the in-window samples (as in Resources, above).
A maximum is over the samples whose scrape worked; a delta is the last such sample minus the first,
and needs two. A series that the first sample lacks counts from 0 there: a pool that opens on first
use has no series until it opens. A scrape that fails (the GET fails or answers other than 200, the
text does not parse, or it holds no dispatch_* series) counts as a failed read and a skipped metrics
sample. This tree's Dispatch does not listen on that separate metrics port, so the table shows zero
scraped samples and "-" in the columns for the metrics themselves. A skipped scrape is not one of
the failed reads of the Resources mark. run.log shows the first three failed scrapes and their
total. Under -allow-foreign without -metrics, every sample is skipped.

  step: The step name. [name; config.step]
  metrics samples scraped / skipped: The in-window samples whose scrape worked, then those whose
      scrape failed. [count; metrics.scraped, metrics.skipped]
  pool waiting max: Per pool (requests first, then by name), the highest dispatch_db_pool_waiting:
      acquires waiting for a connection. [count; metrics.pools.<pool>.waiting_max]
  pool in use max: Per pool, the highest dispatch_db_pool_in_use_conns. [count;
      metrics.pools.<pool>.in_use_max]
  pool acquire p99 ms: Per pool, the 99th percentile of the acquires in the window, from the deltas
      of the dispatch_db_pool_acquire_seconds buckets: the upper bound of the bucket that holds it
      (the lower nearest rank, as every percentile here). ">30,000" when it is in the +Inf bucket,
      past the last bound. "-" with no acquire. [ms; metrics.pools.<pool>.acquire_p99_ms,
      .acquire_p99_above_ms]
  checkouts per request: The requests pool's checkouts (the delta of
      dispatch_db_pool_acquire_seconds_count) divided by the in-window requests and offered writes
      that got an HTTP status, whatever it was. [ratio; metrics.checkouts_per_request,
      metrics.pools.requests.checkouts, requests.answered, events.answered]
  HTTP queued max read / write: The highest dispatch_http_queued of each class: requests waiting for
      admission. [count; metrics.http_queued_max]
  HTTP in flight max read / write: The highest dispatch_http_in_flight of each class: admission
      units that admitted requests hold. [count; metrics.http_in_flight_max]
  HTTP refused queue_full / wait_exceeded: The delta of dispatch_http_refused_total by reason, both
      classes summed: the requests that Dispatch refused 429 OVERLOADED. [count;
      metrics.http_refused]
  doc writer queued max: The highest dispatch_doc_writer_queued: writers waiting for a document's
      writer gate. [count; metrics.doc_writer_queued_max]
  settlements running / waiting max: The highest dispatch_settlements_running, then the highest
      dispatch_settlements_waiting. [count; metrics.settlements_running_max,
      metrics.settlements_waiting_max]
  log records dropped: The delta of dispatch_log_dropped_total, every level summed: log records that
      Dispatch dropped because its log writer fell behind. [count; metrics.log_dropped]

metrics.pools.<pool>.checkouts holds every pool's checkouts.

Session delivery, listener and NATS

  step: The step name, with the mark (commit rows not read) as in the first table. [name;
      config.step, events.commits_error]
  sessions on consumer / without one: The sessions whose last registration answered consumer, then
      those whose answer named no consumer or that got none. "-" when the step wrote no delivery
      summary. [count; sessions.delivery]
  delivery ms from publish p50 / p99: Delivery latency from publish, over the issue-topic receipts
      of primary events that carry the store time. "-" when the commit rows were not read. [ms;
      events.delivery_ms_from_publish]
  delivery ms from arrival p50 / p99: As in the first table. [ms; events.delivery_ms_from_arrival]
  issue-topic receipts lost: Expected minus got. [count; events.missing]
  relay frames / duplicates / redelivered: The relay frames, those of a sequence already received,
      and those with Envoy-Delivered above 1. [count; sessions.delivery]
  listener cores first / last third: The listener's cores over the first and the last third of the
      window's samples. [cores; resources.trends.listener]
  listener RSS MiB first / last third (max): Its mean RSS in each third, then its highest.
      resources.trends.listener.rss_slope_mib_per_min holds the least-squares slope. [MiB;
      resources.trends.listener, resources.rss_mib_max.listener]
  NATS cores first / last third: The same as the listener's, for nats-server. [cores;
      resources.trends.nats]
  NATS RSS MiB first / last third (max): The same as the listener's, for nats-server. [MiB;
      resources.trends.nats, resources.rss_mib_max.nats]
  ENVOY_NOTIFICATIONS consumers start / end (sessions registered): That stream's own consumer_count
      before the sessions register and after the load, then the sessions the step registered. "?" is
      a count the read did not get. A step whose end count stands more than twice those sessions
      above its start count fails. [count; sessions.stream_consumers, sessions.registered]
  JetStream consumers max (server-wide): The most JetStream consumers in a sample (/jsz): every
      consumer the server holds, the key-value buckets' watchers included. [count;
      resources.js_consumers_max]
  pull requests/s all / session: The pull requests on the stream's consumers, then those on session
      consumers. [per second; resources.pull_requests_per_s, resources.session_pull_requests_per_s]
  JetStream API requests/s: The JetStream API requests (/jsz api.total). [per second;
      resources.js_api_per_s]

Commit-order lock

The lock probe reads once a second from 20 s after the window start to the window end. When the
window is shorter than 20 s, it starts at the window start. The lock is Dispatch's database-wide
advisory lock 0x4449535041544348 (internal/dispatch/events/broker.go), which orders event commits.

  step: The step name, with the mark (1 failed read) or (<n> failed reads) when the probe had failed
      reads. [name; config.step, commit_order_lock.errors]
  time held: The share of samples in which a backend held the lock. [percent;
      commit_order_lock.held_fraction]
  waiters p50 / max: The backends that wait for the lock, per sample. [count;
      commit_order_lock.waiters]
  hold ms p50 / p90 / p99: Hold durations. One hold is a run of samples with the same holder pid and
      transaction start. It lasts from its first sample to the sample that ends it. A hold that is
      open at the last sample is not counted. The resolution is the sample interval. [ms;
      commit_order_lock.hold_ms]
  holds seen: The holds counted for hold ms. [count; commit_order_lock.holds_observed]
  what the holder was doing (share of held samples): Up to four holder states, most frequent first,
      each with its share of held samples. A state is <state> (<wait event type>:<wait event>), or
      active: <query> with the query cut to 70 characters. idle in transaction (Client:ClientRead)
      means that Postgres waits for Dispatch to send the next statement. [text, percent;
      commit_order_lock.holder_doing (up to 12 entries)]

The failed-reads mark. (<n> failed reads), or (1 failed read), after the step name, in this table,
the ungranted-locks table and the transaction-id holds table, means that n of that probe's reads (of
pg_locks; of pg_stat_activity for the transaction-id hold sampler) failed: a failed query, or a
failed connect, which counts as one and leaves the probe with no sample. commit_order_lock.errors,
ungranted_locks.errors and xid_holds.errors count them, and run.log shows the first three of each
probe and their total. The probe's samples miss those reads, so its shares are over the reads that
worked, and a row with no sample reads "-", not 0: a probe that failed is never shown as a lock
nobody held. TABLES.md repeats this under the table when a row has the mark. The transaction-ids
table uses the mark (1 failed read) for its probe. None of these probes feeds the committed, receipt
or delivery columns, so a failed read marks its own table and does not fail the step.

Against a Dispatch that takes no commit-order lock, this table reads 0 by construction. No backend
can hold or wait for a lock that Dispatch does not take. The ungranted-locks table (below) is then
the measure of lock waits.

Delivery from sending, and live socket frames

Each dashboard stream (--live) follows the event feed on the stream the build under test serves,
probed before the step started: the dashboard live socket, or the SSE endpoint of a Dispatch that
serves no such socket. The frames, the bytes and every column here are the same on either one.

On the live socket, each stream opens GET /ws/live as viewer-<i> and sends the frame a dashboard tab
sends for the event feed, {"type":"subscribe","sub":"events","view":{"kind":"events"}}, with no
resume, so it follows the feed from its head. Dispatch answers events_start, then one event frame
per event: {"type":"event","sub":"events","id":"<n>","event":<the event's JSON>}. Only event frames
count as frames; events_start, heartbeat and every other frame type are read and not counted. The
frame time is when its message arrives. Only the frames that arrive in the window count. A frame's
event id is its id. An ended frame (the subscription fell behind) is answered with the same
subscribe frame on the same socket, as a tab does. When the socket ends (Dispatch closes each at a
random 30-60 min age with 4001, and at shutdown with 1012), or its subscription is refused or ends
before its events_start, the socket is dialed again a second later. Each socket offers
permessage-deflate, as a browser does. live_bytes is the bytes of every message the sockets read,
after decompression.

Against a build that serves no /ws/live, each stream is instead GET /api/v1/events as viewer-<i>,
with Accept: text/event-stream, asked again a second after the stream ends. Dispatch writes each
event there as id: <n>, event: <type> and data: <the event's JSON>, closed by a blank line; a frame
counts on that blank line, and ": open" and ": heartbeat" comments do not. The frame time is when
the blank line arrives, and a frame's event id is its data's id, else its id: field. live_bytes is
then the bytes of every stream read. The columns below are the same for either stream;
config.dashboard names which one ran.

  step: The step name, with the mark (commit rows not read) when the run's commit rows could not be
      read (the commit-rows mark, above). [name; config.step, events.commits_error]
  NATS delivery ms from sent p50 / p99: Delivery latency from sent, over every issue-topic receipt
      of a primary event. "-" when the commit rows were not read. [ms; events.delivery_ms_from_sent]
  live frame ms from created_at p50 / p99: The frame time minus the created_at of the frame's event,
      over every frame with a created_at that a reconnect did not replay. [ms;
      live.live_frame_ms_from_created_at]
  live frame ms from write response p50 / p99: The frame time minus the time when the client read
      the write's response. Only the frame of a primary event counts, and not a replayed one. Its
      write must be in the window, have a 2xx status and be committed. A write with no complete
      response has no response time, so its frames do not count. "-" when the commit rows were not
      read. [ms; live.live_frame_ms_from_write_response]
  live frames: The event frames of all dashboard streams that arrived in the window, replayed ones
      included. [count; live.live_frames]
  live order violations: The frames whose event id is not more than the event id of the previous
      frame on the same connection. The check starts again on each new connection. A value above 0
      means that a stream sent events out of id order. [count; live.live_order_violations]
  transport: The dashboard stream the step's streams ran on: live (GET /ws/live) or sse (GET
      /api/v1/events). The column is there only when a step used something other than live. A step
      whose summary.json has no config.dashboard is read from the older live.transport (sse there is
      sse here, ws and none are live), and one with neither field, from a run before either, reads
      live. [name; config.dashboard, else live.transport]

Ungranted locks

The ungranted-lock sampler reads pg_locks once a second, from the same start to the same end as the
lock probe (the commit-order lock table, above). It reads over a direct Postgres connection, not
through the proxy. Each sample lists every heavyweight lock that a backend waits for (granted is
false). The sampler groups these waits by lock type, target and mode.

The target names the lock:

  * commit_order_lock: Dispatch's commit-order advisory lock (the commit-order lock table, above).
  * notify_commit_lock: the commit lock of Postgres's NOTIFY. It is the object lock on database 0
    that PreCommit_Notify takes.
  * A relation name, for a relation or tuple lock. For a relation in another database, loadgen reads
    the name after the step, with one short connection to that database. When that read fails, the
    target is <database>:<oid>.
  * row_wait, for a transactionid lock: a wait for a row that another transaction locked.
  * <classid>:<objid>, for another advisory lock.
  * The ids of the lock, joined by :, for any other lock.

For each wait, the sampler records the waiter's statement and the statement of its first blocker.
The first blocker is the backend with the lowest pid that holds the same lock, granted, in the same
pg_locks read. For a relation lock, that holder can hold a mode that does not conflict with the
wait. Each statement is the query of pg_stat_activity, cut to 80 characters.

The sampler reads once a second because each read costs Postgres CPU on the box it measures. It
never calls pg_blocking_pids, which takes exclusive access to Postgres's lock manager.

  step: The step name, with the mark (1 failed read) or (<n> failed reads) when the sampler had
      failed reads (the failed-reads mark, above). [name; config.step, ungranted_locks.errors]
  samples with an ungranted lock: The share of samples that saw at least one ungranted lock.
      [percent; ungranted_locks.share_of_samples_with_any_ungranted]
  locks waited for: type target mode, samples with a waiter, waiters p50 / max: Up to four groups.
      The group with a waiter in the most samples comes first. Each group shows its lock type,
      target and mode. Then it shows the share of samples with at least one waiter in the group.
      Then it shows the waiters per sample, p50 / max. A sample with no waiter in the group counts
      as 0. [text, percent, count; ungranted_locks.groups[]: locktype, target, mode,
      share_of_samples_with_waiter, waiters_p50, waiters_max]
  top waiter query → first blocker query (count), per lock: One entry for each group of the column
      before, in the same order. The entry is the most frequent pair of waiter statement and
      first-blocker statement, then the number of waits with that pair. "(none)" is an empty
      statement: the sampler found no blocker, or the backend had no statement text. [text, count;
      ungranted_locks.groups[].top_pairs[0]: waiter_query, blocker_query, count]

ungranted_locks.samples is the number of samples and ungranted_locks.errors the failed reads. groups
holds every group, and top_pairs holds up to 3 pairs per group, most frequent first. A step whose
sampler took no sample has "-" in every cell.

Transaction ids

  step: The step name, with the mark (1 failed read) when the transaction-id probe's connect or one
      of its two reads failed (the failed-reads mark, above). [name; config.step,
      resources.xid_read_error]
  transaction ids per s: The transaction ids that Postgres assigned per second in the window, in all
      databases of the server. The probe reads the next transaction id
      (pg_snapshot_xmax(pg_current_snapshot())) at the window start and at the window end, and
      divides the difference by the seconds between the two reads. It assigns no transaction id
      itself. "-" with the mark when a read failed (resources.xid_read_error holds the error, and
      run.log shows it); "-" alone when resources is null. [transaction ids per second;
      resources.xids_per_s]

Transaction-id holds

The transaction-id hold sampler reads pg_stat_activity every --xact-interval (10 ms by default) from
the window start to the window end, over a direct Postgres connection, not through the proxy. Each
read lists the client backends of database dispatch that are in a transaction (xact_start set), the
sampler's own backend excluded: the pid, xact_start, whether backend_xid is set, the state and the
first 80 characters of the statement. It reads no pg_locks. --xact-interval 0 turns the sampler off,
for a control step against a step with it on; the row then reads "off".

One transaction is one pid and xact_start. It ends at the first read that does not show it. A
transaction counts when a read showed it with a transaction id (backend_xid set) and it ended in the
window: one still open at the last read has no known end and is not counted. A transaction gets its
id at its first write and keeps it to its end, so the hold leaves out the reads before the first
write, which transaction ms and the idle time without an id include.

A read sees a transaction only while it is open. A hold shorter than the interval is seen with a
chance of about its length over the interval, so the sampler misses many short holds: xid holders /
committed events falls as holds shorten, and the percentiles are over the holds that a read saw.

  step: The step name, with the mark (1 failed read) or (<n> failed reads) when the sampler had
      failed reads (the failed-reads mark, above). [name; config.step, xid_holds.errors]
  interval ms (samples/s): The interval, then the reads per second that the sampler made: the reads
      minus one, divided by the seconds from the first read to the last. Below 1,000 / interval,
      slow reads made it skip reads. "off" when --xact-interval 0 turned the sampler off. [ms, reads
      per second; xid_holds.interval_ms, xid_holds.samples_per_s]
  xid holders / committed events: The transactions counted (above), then the committed writes of the
      window. [count; xid_holds.xid_holders, xid_holds.committed_events (events.committed)]
  xid hold ms: p50 / p99 / max, from the transaction's first read with a transaction id to its last,
      plus one interval. A hold that one read saw is one interval. [ms; xid_holds.xid_hold_ms]
  transaction ms: p50 / p99 / max, from xact_start to the transaction's last read. [ms;
      xid_holds.xact_ms]
  idle in transaction with xid ms: p50 / p99 / max of the transaction's reads in state idle in
      transaction with a transaction id, times the interval: Postgres waited for Dispatch's next
      statement while the transaction held its id. [ms; xid_holds.idle_in_xact_with_xid_ms]
  idle in transaction without xid ms: The same, without a transaction id: before the transaction's
      first write. [ms; xid_holds.idle_in_xact_without_xid_ms]
  longest xid holders: hold ms, last statement: The five longest holds, longest first, each with the
      transaction's statement at its last read, whitespace collapsed. "(none)" is an empty
      statement. [ms, text; xid_holds.longest_xid_holders[]: xid_hold_ms, xact_ms, last_query]

Each value of the four ms columns is one transaction counted. xid_holds.samples is the number of
reads and xid_holds.errors the failed reads; each statistic also has its p90. A step whose sampler
made no read, and a summary.json from before the sampler, have "-" in every cell.

Live reconnects

The reconnects of the resuming live sockets (--live-resume) whose dial started in the window. There
is one row per step for all reconnects, then one per kind that occurred: last_id (since the last
event id received), stale (since the event 12,600 rows below the newest, at the restart) and no_id
(no resume). A step without --live-resume has one row of "-". "Per reconnect" columns hold one value
for each reconnect, a reconnect that replayed nothing as 0. Each source below is a field of the
kind's entry in live_reconnects.groups.

  step: The step name. [name; config.step]
  kind: all, or the kind of reconnect. [name; the keys of live_reconnects.groups]
  reconnects (complete): The reconnects, then those whose events_start said replay_complete: true.
      [count; .reconnects, .complete]
  after restart: The reconnects whose dial started after stack.sh restart-dispatch began. [count;
      .after_restart]
  failed attempts: The attempts before these reconnects whose dial was refused, or whose
      subscription Dispatch would not start (Dispatch down or starting). [count; .failed_attempts]
  gap s p50 / max: From the end of the previous socket to the reconnect's events_start frame: how
      long the socket had no feed. [s; .gap_ms]
  events_start ms p50 / max: From the reconnect's dial start to its events_start frame. [ms;
      .start_ms]
  replayed frames per reconnect p50 / max: The frames whose event id is at or below the event log's
      max(id) read just before the dial. [count; .replay_frames]
  replayed KiB per reconnect p50 / max: The bytes of those frames' messages. [KiB; .replay_bytes]
  replayed KiB total: The bytes of every replayed frame. [KiB; .replay_bytes_total]
  replay ms p50 / max: From the dial start to the last replayed frame, over the reconnects that
      replayed a frame. [ms; .replay_ms]
  refetches: The reconnects whose subscription did not replay in full and that refetched the
      dashboard's routes. [count; .refetches]
  refetch requests (failures): The refetch's GETs, each dashboard route once per refetch, then those
      with a status outside 2xx or a transport error. [count; .refetch_requests, .refetch_failures]
  refetch KiB: The response bodies of the refetch's GETs. [KiB; .refetch_bytes]
  refetch ms p50 / p99: Each refetch GET from arrival to the end of its response body. [ms;
      .refetch_ms]

live_reconnects also holds stale_sockets and refetch_routes, and each group holds
replay_frames_total. Every value of each reconnect is in reconnects.json.

Restart

The restart of --restart-at. A step without it has one row of "-".

  step: The step name. [name; config.step]
  restart at s: --restart-at: when into the window the restart was due. [s; restart.at_s]
  restart s (stop to /healthz): From the start of stack.sh restart-dispatch (it stops Dispatch at
      once) to its end, when the new Dispatch reported /healthz ok and nats or the restart failed.
      [s; restart.duration_s (restart.at, restart.done)]
  pid old → new: Dispatch's pid before and after. [pid; restart.old_pid, restart.new_pid]
  Dispatch CPU-s in 60 s: Dispatch's CPU from the restart's start to 60 s after it: the old
      process's shutdown, the new one's start and its load, the old pid's ticks up to its exit plus
      the new pid's. The sampler's cumulative ticks are interpolated linearly at each end. "-" when
      the samples do not reach 60 s after the restart. [CPU-seconds; restart.dispatch_cpu_s_60s]
  Dispatch CPU-s per 5 s: The same per 5 s from the restart's start, up to the last 5 s the samples
      cover. [CPU-seconds; restart.dispatch_cpu_s_per_5s]
  Postgres CPU-s in 60 s: The CPU of the stack's Postgres (Resources, above) over the same 60 s.
      [CPU-seconds; restart.postgres_cpu_s_60s]
  Postgres CPU-s per 5 s: The same per 5 s. [CPU-seconds; restart.postgres_cpu_s_per_5s]
  error: Why the restart failed, when it did. [text; restart.error]

Comment mentions

The comment writes (comment, anchored, reply) of --mention-frac, split by whether they mention
sessions. A step without it has one row of "-". Each cell after the second is the write latency p50
/ p99 of the 2xx writes (as in Write latency by kind), then (2xx / offered). "-" when there was no
such write.

  step: The step name. [name; config.step]
  mention share / sessions per comment: --mention-frac and --mentions. [percent, count;
      comment_mentions.mention_frac, .mentions_per_comment]
  window with mentions: The comment writes scheduled in the window that mention sessions. [ms, then
      count; comment_mentions.window.with_mentions: write_ms, ok_2xx, offered]
  window without mentions: Those that mention none. [ms, then count;
      comment_mentions.window.without_mentions]
  after restart with mentions: The comment writes sent from the restart's start to 60 s after it
      that mention sessions. "-" without --restart-at. [ms, then count;
      comment_mentions.after_restart_60s.with_mentions]
  after restart without mentions: Those that mention none. [ms, then count;
      comment_mentions.after_restart_60s.without_mentions]

Editors

The browser editors of --editors: Yjs peers that type into the seeded specs over Dispatch's document
websocket. A step without editors, and a summary.json from before them, has no editors (null), and
its cells are "-". Updates, latencies and markers count the updates scheduled in the window;
connects, connect failures and closes count the whole step, warm-up and grace included.

Every 50th update of an editor is a marker: it inserts a word unique in the step, so that the row of
doc_updates that stores it can be found. The latencies and deliveries that this table and the hold
check read are:

  * Relay latency: from just before an editor writes an update to its socket, to when another editor
    of the same document reads the frame after which its copy holds the update. Each other editor of
    the document that was connected and synced at the send counts one receipt. Both times are
    loadgen's clock. A document with one editor has none.
  * Durable latency, the marker's own store wait: from the same send to the commit of the
    transaction that stored the marker's row. The durable probe finds the row over its own direct
    Postgres connection every 10 ms and reads the commit's time with pg_xact_commit_timestamp, so it
    needs track_commit_timestamp and commit-trigger.sql, and loadgen and Postgres on one clock. It
    gives a marker up 60 s after its send.
  * Delivery beyond the store: each relay latency of a marker minus that marker's durable latency. A
    paired marker has both. A value below 0 is a delivery before the commit.
  * Marker delivery: delivered when another editor received the marker; not delivered when it had a
    receiver and no receiver's connection ended early without a close frame; unknown when it had no
    receiver, or a receiver's connection ended with no close frame, on a read error or on a frame it
    could not read before it received the marker.

  step: The step name. [name; config.step]
  editors on documents (with one editor): The editors, the documents they edit, then how many of
      those documents have one editor. A note under the table names those documents per step.
      [count; editors.editors, editors.docs, editors.single_editor_docs]
  updates/s target / sent: Editors × --editor-rate, then the updates sent in the window divided by
      the window. [updates per second; editors.target_per_s, editors.sent_per_s]
  updates sent / acknowledged / refused: The updates sent, then those the room answered with
      SyncStatus 1 (stored), then with 0 (not taken whole). The rest had no answer by the end of the
      grace. [count; editors.sent, editors.acknowledged, editors.refused]
  updates not sent: The updates scheduled in the window that were not sent, then the count per
      reason: disconnected (the editor was not connected and synced), no paragraph (its copy held no
      paragraph it may edit) or write failed (the socket refused the frame). [count;
      editors.not_sent]
  relay ms p50 / p95 / p99: Relay latency over every receipt. [ms; editors.relay_ms]
  durable ms p50 / p99 / max (found / markers): Durable latency, then the markers found and the
      markers sent. "-" when the probe could not connect, found track_commit_timestamp off or
      commit-trigger.sql missing, or could not read the documents' heads; a note names why. The max
      is "-" too where no marker was measured. [ms, then count; editors.durable_ms,
      editors.markers_found, editors.markers, editors.durable_note]
  connects / connect failures: The connections opened, then the connection attempts that failed,
      with the count per reason: http <status> for a refused upgrade, dial for any other failure.
      [count; editors.connects, editors.connect_failures]
  closes by code: The connections the room ended, per WebSocket close code (1006: no close frame),
      most first; read error and unreadable frame for the other ends. "0" when the room ended none.
      [count; editors.closes]

editors also holds readonly_connections (the room admitted the editor read-only, so it refused its
updates), auth_denied (the room refused the token frame), and paired_markers and
delivery_over_store_ms, which the hold check reads.

Document rooms

The database work of Dispatch's document rooms. A summary.json from before this table has no rooms,
and its cells are "-". A note under the table says why a step has no value for a column.

Round trips. The latency proxy reads the Postgres wire protocol of each connection through it, which
are Dispatch's alone, and loadgen run reads its counts (GET /stats on ports.proxy_stats) at the
window's start and end; the columns are the differences. A round trip is each Sync, each simple
Query, each function call, and each Flush that awaits an answer: what a client waits on. It is room
work when the SQL of one of its statements names doc_updates, doc_checkpoints, doc_pending_authors
or doc_settlements_pending, or takes, tries or frees the document's advisory lock (pg_advisory_lock,
pg_advisory_xact_lock, pg_try_advisory_lock or pg_advisory_unlock on hashtext($n)). A connection
whose stream the proxy cannot follow is not counted from then on; unparsed_connections counts them,
and a note names the step. The columns are "-", with a note, when Dispatch reaches Postgres directly
(LOADTEST_PG_DIRECT=1), when stack.json names no proxy_stats, when the proxy serves no /stats, or
under -allow-foreign.

Connections held by rooms. In a step with editors only, the room sampler reads every 100 ms, over
its own direct connection, the backends of database dispatch that hold or wait for a single-key
advisory lock other than the commit-order lock, together with the backends that are not idle and
whose statement names doc_updates. loadgen's own backends are left out.

Batches. loadgen run reads Dispatch's dispatch_rooms from the profiler's /debug/vars at the window's
start and end. A build that serves none reads "not served by this build", with the profiler's answer
when it answered an error.

Versions. At the window's start and end loadgen run reads
pg_total_relation_size('artifact_versions') (heap, TOAST and indexes) and the table's rows. The
proxy times each round trip that runs an insert into artifact_versions, from its Sync or Query
reaching Postgres to Postgres's ReadyForQuery reaching the proxy: Postgres's time for the insert and
its triggers, without the added round trip.

  step: The step name, with the mark (1 failed read) or (<n> failed reads) when the room sampler had
      failed reads. [name; config.step, rooms.connections.errors]
  round trips room / all: The room-work round trips, then all round trips, in the window. [count;
      rooms.round_trips.room, .all]
  room round trips per update: Room-work round trips divided by the editor updates sent in the
      window. The numerator includes room work that is not the editors' (a REST edit's write to a
      room, a settlement, a room's load). "-" without editors. [round trips;
      rooms.round_trips.room_per_update]
  connections held by rooms p50 / p99 / max: The backends counted per sample. [count;
      rooms.connections.held]
  shared-pool share: Over every sample, the counted backends whose pool is not
      dispatch-room-appends, dispatch-rooms or dispatch-compaction, divided by all counted backends.
      The pool is application_name, or its part after the last /. A build whose room appends use the
      shared pool reads 100%. [percent; rooms.connections.shared_pool_share]
  append batches / updates / round trips: The append_batches, appended_updates and
      append_round_trips of dispatch_rooms in the window. [count; rooms.batches]
  batch sizes (updates: batches): The batch_sizes of dispatch_rooms in the window: for each bucket
      of updates per batch that holds a batch, its batches. [count; rooms.batches.batch_sizes]
  artifact_versions KiB/s: The growth of artifact_versions divided by the seconds between the two
      reads. Postgres grows a relation by 8 KiB pages, so the growth is exact to a few pages per
      relation. [KiB per second; rooms.versions.bytes_per_s]
  versions written: The rows artifact_versions gained. [count; rooms.versions.written]
  version insert ms p50 / p99 (count, total ms): The timed version inserts: p50 / p99 over those
      that the proxy's ring of the latest 16,384 still held (insert_samples_missing counts the
      rest), then their count and their time in all, which are exact. [ms, then count and ms;
      rooms.versions.insert_ms, .insert_count, .insert_total_ms]

Store wait parts

The table is there only for a build that serves dispatch_rooms.hold_ms, Dispatch's store hold: each
part of a browser update's wait for its store, as the window's difference of five histograms whose
buckets end at 1, 2, 5, 10, 20, 50, 100, 200, 500, 1,000, 2,000, 5,000 and 10,000 ms. Each cell is
p50 / p95 / p99, each the upper bound of the bucket it falls in ("> 10,000" past the last), then the
count. "-" with none. Each source below is a histogram of rooms.batches.hold_ms.

  step: The step name. [name; config.step]
  queued: Each stored update, from its classification to the start of the room append that stores
      it: the wait for the room's appender. [ms, then count; .queued]
  locked: From that start, or its classification if later, to the answer of the append's opening
      pipeline: a room-appends connection, the document's advisory lock, begin and the gate's read.
      [ms, then count; .locked]
  committed: From there to the commit's answer. [ms, then count; .committed]
  released: Once per releaser wait that ends in a release, for the oldest held commit position it
      waited for: from the last commit of that position's updates that the room's own append stamped
      to the end of the wait. The positions let go with it add none, and a wait whose updates a
      joined writer stored, so carrying no stamp, adds none. This is the hold's own lag. [ms, then
      count; .released]
  held: Once per held commit position let go, from the offer of its first message to its release:
      the whole wait that position saw. The messages offered at one position share one wait, so a
      position counts once, however many messages and sockets it held. [ms, then count; .held]

Hold check

The store hold's delivery judgments, one row for each step with editors; the table is absent when no
step has any. Each judgment reads PASS, FAIL or UNKNOWN with what it measured, and one with nothing
measured is UNKNOWN. Which step each judgment binds at is the measurement's (10x for 1 and 2, 5x for
3), not the table's.

A floor keeps a judgment from passing on too little. Under a floor, a judgment that would pass is
UNKNOWN, naming the floor, and one that fails on what was measured is FAIL. The floors are:

  * every judgment: the editors sent under 90% of their target rate. A FAIL then ends with the share
    sent.
  * judgment 2: under 1,000 paired markers.
  * judgment 3: no store wait measured.
  * judgments 2 and 3: a marker that the probe never found and whose delivery is unknown, or that a
    summary.json from before deliveries were recorded gives no delivery; and a summary.json from
    before statistics held a p95 (p95 not recorded, delivery p95 not recorded).

A marker that the probe never found and that an editor received fails judgments 2 and 3: "<n>
markers delivered, never stored". A marker neither found nor delivered floors nothing, and the cell
counts it after the verdict: "neither stored nor delivered".

  step: The step name. [name; config.step]
  editors sent of target: The share of their target rate that the editors sent. [percent;
      editors.sent_per_s ÷ editors.target_per_s]
  1: hold's own part p95 ≤ 50, p99 ≤ 200 ms: The released part (Store wait parts, above): p95 at
      most 50 ms and p99 at most 200 ms, each by its bucket's upper bound. UNKNOWN on a build that
      serves no parts, or with no held message. [ms; rooms.batches.hold_ms.released]
  2: delivery − own store wait p95 ≤ 50, p99 ≤ 200 ms: Delivery beyond the store (Editors, above):
      p95 at most 50 ms and p99 at most 200 ms, then the paired markers. UNKNOWN with no paired
      marker. [ms, then count; editors.delivery_over_store_ms, editors.paired_markers,
      editors.markers_found, editors.markers, editors.markers_delivered_not_found,
      editors.markers_delivery_unknown_not_found, editors.markers_neither_stored_nor_delivered]
  3: delivery p95 ≤ 500 ms, p99 ≤ 2 s, longest store wait < 10 s: Relay latency p95 at most 500 ms
      and p99 at most 2 s, and the longest durable latency under 10 s. With no relay latency
      measured, a longest store wait at or over 10 s is FAIL and anything else UNKNOWN. [ms;
      editors.relay_ms, editors.durable_ms.max, and the marker counts of judgment 2]

Requests by route

There is one row per route and one column per step.

  route: The route name, <caller> <method> <path template>; under -source replay, <method> <pattern>
      [<kind>]. [name; the keys of requests.routes]
  <step name>: Request latency p50 / p99 of the route in that step, then (failures/count). A failure
      is a status outside 2xx, a transport error, or an issue-list form's body that ended before its
      last byte (early_ends); an answer that a replayed action expected (tolerated) is none. The
      count is the sent requests of the route. When some failures carried a refusal code, the codes
      and their counts follow, as (10/100; OVERLOADED 8, REQUEST_TIMEOUT 2). "-" when the step sent
      no request on the route. [ms, then count; requests.routes.<route>.latency_ms, .failures,
      .count, .refusals]

Recovery

The recovery after the last drop of --schedule: the start of the last segment whose factor is lower
than the one before it. The time after the drop is split into whole 10 s windows, up to the end of
that segment. A window is recovered when at least 99% of its requests got a 2xx status, at least 95%
of its offered events committed, and its request p99 is at most 2 times the reference. A criterion
with nothing to measure is met.

  step: The step name, with the mark (commit rows not read) when the step has a recovery and the
      run's commit rows could not be read (the commit-rows mark, above). [name; config.step,
      events.commits_error]
  schedule: The schedule, each duration in seconds. "-" without one. [text; recovery.schedule,
      config.schedule]
  drop s into the window (factor before -> after): The drop, in seconds after the window start, then
      the factors on either side of it. "-" without a drop. [s, then factors; recovery.drop_s,
      .factor_before, .factor_after]
  reference p99 ms (source): The reference request p99, from -recovery-ref-p99 or from the last
      three recovery windows ("last 3 windows"). "-" before the source when those windows hold no
      request. [ms, then text; recovery.ref_p99_ms, .ref_source]
  recovery s: The time from the drop to the start of the first window from which every window is
      recovered. "not recovered" when the last window is not. "-" when there was no whole window or
      the commit rows were not read. [s; recovery.recovery_seconds]

Recovery windows

There is one row per window of the recovery (above). A step without any has one row of "-" after the
step name. Requests count by their start, events by their scheduled arrival.

  step: The step name, with the mark (commit rows not read) as in the table above. [name;
      config.step, events.commits_error]
  s after the drop: The start and end of the window, in seconds after the drop. [s;
      recovery.windows[].start_s, recovery.window_s]
  req success: The share of the requests that started in the window that got a 2xx status. "-" with
      no request. [percent; recovery.windows[].requests_2xx ÷ .requests]
  events committed / offered: The writes scheduled in the window that committed, then those offered.
      Committed is "-" when the commit rows were not read. [count; recovery.windows[].committed,
      .offered]
  req p99 ms: The p99 latency of the requests that started in the window, failures included. "-"
      with no request. [ms; recovery.windows[].req_ms.p99]
  recovered: Whether the window met every criterion. "-" when the commit rows were not read. [yes or
      no; recovery.windows[].recovered]

Replay

One row per step that replayed (-source replay); the table is absent when none did.

  step: The step name. [name; config.step]
  F: The rate factor: the share of the bundle's issues that the run replays. [factor;
      replay.inputs.rate_factor]
  rho: The read actions per write. [count; replay.inputs.reads_per_write]
  U: The share of the versions stored as a diff that the run sends again as uploads. [share;
      replay.inputs.upload_share]
  window s: The window between the two reads of Dispatch's CPU. [s; replay.window_s]
  Dispatch CPU s: Dispatch's CPU over the window. [CPU-seconds; replay.dispatch_cpu_s]
  cores at full rate: Dispatch's CPU-seconds divided by the window and by F. [cores;
      replay.cores_full_rate]
  idle-corrected: The same, with Dispatch's cores over the 30 s before the window taken off first.
      [cores; replay.cores_full_rate_idle_corrected]
  saturated: "yes" with each reason, or "no": dispatch_cpu, Dispatch's 5 s cores reached 0.9 ×
      saturation_cores (the least of its GOMAXPROCS, the CPUs it may run on and its CPU quota) in at
      least 10% of the window's samples; timeouts, an action timed out; inflight_at_end, more than
      20 actions were in flight at the end. A saturated run measures the machine's limit. [yes
      (reasons) or no; replay.saturated, .saturated_reasons]
  writes sent / planned: The writes sent, then those planned, over every write kind. [count;
      replay.writes]
  failures: The writes that failed, over every write kind. [count; replay.writes]
  substitutes quote / edit: The anchored quotes, then the version contents, that the client could
      not take from the log and substituted. [count; replay.substitutes]`
