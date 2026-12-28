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

Write latency by kind

There is one column per kind, in this order: comment, anchored, reply, edit, upload.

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
  NATS cores first / last third, NATS RSS MiB first / last third (max): The same for nats-server.
      [cores, MiB; resources.trends.nats]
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
sampler took no sample has "-" in every cell.`
