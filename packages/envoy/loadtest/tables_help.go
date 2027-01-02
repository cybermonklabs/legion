package main

const tablesColumnsHelp = `The columns of TABLES.md, table by table. Each column reads name: meaning [unit; source]. The window
is the measured window (-duration). "Cores" means CPU-seconds per second. A cell is "-" when it has
no value, and also when the read that it comes from failed. A failed commit-row read can show 0
(see its mark below). For box busy, a failed last read can show 0, and a failed first read can
show the share since boot. A failed read of the commit rows, or of the
probes that the table names, also marks the step name with (commit rows not read), (1 failed read)
or (<n> failed reads) (below). A failed read of the accept backlog, of the TCP opens, of cpu.stat
or of the box's busy share puts no mark on the step name. A source is a field of the step's
summary.json unless it names another file.
When a step is set aside, TABLES.md opens with "SET ASIDE: no pass and no failure.", each set-aside
step and why, before its first table, and the step's name carries the mark (set aside) in every
table.

Events, delivery and requests

  step: The step name, with the mark (set aside) when the step is set aside, (<process> exited) when
      a stack process exited during the step, (failed: <kinds>) when its directory holds
      step-failed.json, and (commit rows not read) when the run's commit rows could not be read
      (below). [name; config.step, set_aside, stack_exits, step-failed.json reasons[].kind,
      events.commits_error]
  start (UTC): The start of the window. [date and time; meta.json window_start]
  sessions: The simulated sessions of -sessions. With -unit-starts, the unit sessions and the driver
      session of the spec loop run beside them: they are in loop_sessions and not in this count.
      [count; config.sessions]
  events/s target / offered / committed: The target rate, then the offered writes and the committed
      writes, each divided by the window. "0" when the target is 0. The target is --events times the
      schedule's time-weighted mean factor (1 without --schedule). Committed is "-" when the commit
      rows were not read. [writes per second; config.events_per_s, config.schedule,
      events.offered_per_s, events.committed_per_s]
  write errors non-2xx / transport: The offered writes that got a status outside 2xx, then the
      offered writes that ended with no complete response (a connection error or the 30 s client
      timeout) or could not be sent, because the read of the spec before an upload failed or the
      write that opens a requirement's part document did. A 429 or 503 answer to that read is the
      upload's status outside 2xx, not a transport error; any failed answer to that open is a
      transport error (the connection failures, below). [count; events.write_errors.non_2xx,
      events.write_errors.transport]
  write refusals OVERLOADED / DATABASE_BUSY / REQUEST_TIMEOUT / EDIT_QUEUE_FULL: The offered writes
      whose answer outside 2xx carried each refusal code in its JSON code: 429 OVERLOADED
      (admission), 503 DATABASE_BUSY (a pool's acquire bound), 503 REQUEST_TIMEOUT (a read's
      deadline), 429 EDIT_QUEUE_FULL (a write's wait for its turn on an issue, a document or a
      project). The other answers outside 2xx are events.refusals.other_non_2xx.
      [count; events.refusals.codes]
  write connect timeout / refused / reset / response timeout: The offered writes with no complete
      response, by connection failure (the connection failures, below). [count;
      events.refusals.connection_failures]
  write refusal ms p50 / p99: The write latency of the writes answered 429 or 503: from arrival to
      the end of the answer. [ms; events.refusals.refusal_ms]
  delivery ms from arrival p50 / p99: Delivery latency from arrival, over every issue-topic receipt
      of a primary event. "-" when the commit rows were not read. [ms;
      events.delivery_ms_from_arrival]
  delivery ms from commit p50 / p99: Delivery latency from commit, over the same receipts, less
      those of an event whose commit time is not known (events.commit_times_missing). "-" when the
      commit rows were not read. [ms; events.delivery_ms_from_commit]
  issue-topic receipts got / expected: The issue-topic receipts of primary events, then the expected
      number: one per primary event for each session that watches its issue. A session of the spec
      loop subscribes and unsubscribes during the step (events.by_class): it is expected to receive
      an event only when the commit came after the subscription was acknowledged and more than the
      receipt deadline before the unsubscribe was. Its receipt of an event nearer to either counts
      as got and not as expected, and a second receipt of one event does not count. "-" when the
      commit rows were not read. [count; events.issue_topic_receipts,
      events.expected_issue_topic_receipts]
  req/s target / sent: The target rate, then the requests scheduled in the window that were sent,
      divided by the window. The reads of a mix's slow readers (readers=<n>) count as sent too, and
      they have no schedule. "0" when the target is 0. The target is --requests times the schedule's
      time-weighted mean factor (1 without --schedule). Of a route mix whose rows run in groups
      (group=<n>), sent counts the judged part of each group's span alone, so it is below the target
      by design. The mark (below 95%) follows when the sent rate is below 95% of
      requests.target_per_s: the target, or for a mix in groups its judged part. [requests per
      second; config.requests_per_s, config.schedule, requests.target_per_s, requests.sent_per_s,
      requests.below_target]
  req 2xx: The share of sent requests that got a 2xx status and its whole body, so neither an
      issue-list form's body that ended early (early_ends; Requests by route, below) nor a tolerated
      304 counts. "-" when none was sent. [percent; requests.ok_2xx ÷ requests.sent]
  req ms p50 / p99: Request latency, from arrival (as for a write) to the end of the response body,
      over every sent request, failures included. A failed request counts with the time it took to
      fail: about 30,000 for the 30 s client timeout (some requests have another, below), and about
      5,000 for the 5 s connect timeout. A request that never connected has no arrival, so its time
      starts when the client began the request. A replay can start it earlier (Requests by route,
      below). [ms; requests.latency_ms]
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
    dial timeout), or the request's timeout (below) ran out while it waited for a connection.
  * reset: any other failure.

A request that got a connection: response timeout when the request's timeout ran out while it waited
for or read the response, reset otherwise (a reset or an EOF on the connection). The timeout is the
client's 30 s, but 140 s for a route-mix row that names a form of the issue list, and in a replay
the deadline that all requests of one action share, 60 s after the action's scheduled time. An
issue-list form that got its status and then lost its body, to the timeout or to a reset, is in none
of these columns: it is an early end (early_ends; Requests by route, below). A failed read of the
spec before an upload with no connection failure, such as an answer without the revision token,
counts in write errors … transport but in none of these columns, and so does every failed open of a
requirement's part document. A 429 or 503 answer to that read is Dispatch refusing the
upload: it counts as a refusal of the write, with the read's code and latency (write errors non-2xx,
the write refusal columns and write refusal ms), not as a transport error.

Each write also records the connection it rode, from the same trace (GotConnInfo): whether the
transport dialled it or took it from its idle pool, and how long it had been idle. run.log names it
on a failed write, after the error: a new connection, a reused connection idle for 412ms, or no
connection. It names none for a 429 or 503 answer to the read of the spec before an upload, nor for
a requirement's part document that failed to open. An EOF with no answer is a connection the server
closed without telling the client. The trace says whether a failed write took a pooled connection
and how long that connection had sat there.

The below-target mark. (below 95%) in req/s target / sent means that the step sent fewer than 95% of
requests.target_per_s. Its request columns then describe a lighter load than its name says.
TABLES.md repeats this under the table when a row has the mark.

The stack-exit mark. (dispatch exited) after the step name, in every table, means that the named
stack process (dispatch, listener, nats, proxy or postgres) exited during the step (stack_exits in
summary.json). The step failed, and its row does not measure the load: its numbers show a stack
without that process. TABLES.md repeats this under the first table when a row has the mark.

The step-failed mark. (failed: <kinds>) after the step name, in every table, means that the step's
directory holds step-failed.json, whose reasons[].kind say why the step failed: restart (a container
of the cluster copy restarted during the step), loadgen_exit (loadgen run exited non-zero),
copy_back (the step's files could not be copied back from the runner, so they are missing here),
pg_disk (the Postgres data volume had less free space than the step needs), open_docs (the
open-documents drive beside the load did not hold its documents before the load, which was then not
sent, or it failed, missed a limit or has no verdict once the load had run) or sampler_gap (loadgen
cgroup-merge found a role over 30 s without a good cgroup sample in the window). The row of a failed
step is no result. After open_docs or sampler_gap alone, the load itself can have run whole. TABLES.md
repeats this under the first table when a row has the mark.

The commit-rows mark. (commit rows not read) after the step name, in this table, the table of each
population, the write-latency-by-kind table, the resources table, the session-delivery table, the
delivery-from-sending table and the two recovery tables, means that loadgen could not read the run's
rows of public.loadtest_event_commits: the database has no commit-trigger.sql, or Postgres did not
answer. events.commits_error says why. Every cell of these tables that depends on those rows shows
"-", not a measured 0: here and for each population the committed rate, the delivery latencies and
the receipts; per kind the committed count; in the resources table the Dispatch CPU-s per operation;
in the session-delivery table both delivery latencies and the receipts lost; the delivery from sent
and the live frame latency from write response; and in the recovery tables the recovery seconds,
each window's committed events and whether it recovered. One cell elsewhere does not follow this
rule: xid holders / committed events of the transaction-id holds table then reads 0 committed
events, with no mark. The step failed. TABLES.md repeats this under each of these tables where a row
has the mark, except the table of each population.

Generator pacing and accept backlog

What the generators sent against their schedule, how late their latest arrival was, and the API
listener's accept backlog and the box's TCP opens over the window. A summary.json from before these
readings shows "-" in their cells. Under the table, Not measured names each step whose backlog,
limit or opens were not read, with why (accept.backlog_error, limit_error, opens_error).

  step: The step name, with its marks. [name; config.step]
  requests sent / scheduled: The requests the generators let go in the window, then those the
      schedule put in it; an arrival counts in its scheduled second unless sent more than 100 ms
      late. An arrival that the in-flight cap then dropped counts as sent here. In a replay both
      count actions, each of one or more requests. [count; pacing.requests.sent,
      pacing.requests.scheduled]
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
  set aside: "yes:" when the step is set aside, with <n> seconds, the seconds of the window in which
      the generator sent more than 10% over max(scheduled, 10), a second counted twice when both the
      requests and the event writes did, and no <kind> recorded for each kind the step was to send
      that recorded nothing scheduled, in the warm-up or the window; "no" otherwise. [yes or no;
      set_aside.seconds, set_aside.unrecorded]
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
in the first table counts the two together. A source below that starts with a dot is a field of the
population's entry in populations; any other is a field of the step's summary.json, as elsewhere.

  step: The step name, with the mark (commit rows not read) as in the first table. The step has one
      read of the commit rows for both populations, so its error is at the root of summary.json, not
      in the population's entry. [name; config.step, events.commits_error]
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
      times the schedule's mean factor, then its requests sent, counted as in the first table,
      divided by the window. "0" when the target is 0. [requests per second; .requests_per_s,
      config.schedule, .requests.sent_per_s]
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
      of a proposal's review page. The write latency covers the edit only, not a read of the page
      before it. [ms, then count; events.by_kind.verdict]
  requirement ms p50 / p99 (committed / offered): The same for requirement, a comment anchored on a
      quote of a proposal's part document. The write latency leaves out the write that opens a new
      part document. [ms, then count; events.by_kind.requirement]
  status ms p50 / p99 (committed / offered): The same for status, a reply on a requirement thread.
      The column measures the reply alone. On a resolved thread that reply is the whole write. On an
      open thread the generator then resolves the thread with a separate PUT
      /api/v2/comments/{id}/state, sent only after a 2xx reply. Its latency and its failures are
      in no column: they are in the entry of loop.requests whose class is status-resolve. [ms, then
      count; events.by_kind.status]

events.by_kind.<kind> also holds primary_type and the kind's delivery latencies.

Resources

The sampler reads every 5 s. It uses the samples from the window start to 5 s after the window end.
A /metrics scrape is dated by its answer instead (Pools and admission, below).
A process's cores are its CPU ticks at the last of those samples minus the ticks at the first,
divided by 100 ticks per second and by the seconds between the two samples. A step with fewer than
two of those samples has no resources (null), and its cells from resources are "-".

A step of a cluster copy whose directory holds cgroup.json (loadgen cgroup-merge of the cluster
sampler's cgroup v2 reads) takes its cores from there: Dispatch, Postgres, listener, NATS (the sum
of the nats-* pods) and loadgen (the runner pod), as each role's cores_mean, and Dispatch's peak as
its cores_peak_5s. It takes the working set from there too, and the Dispatch CPU-s per operation
when summary.json has none.

  step: The step name, with the mark (commit rows not read) when the run's commit rows could not be
      read (the commit-rows mark, above), then (1 failed read) or (<n> failed reads) when n of the
      sampler's Postgres and pprof reads in the window failed (below), then (cgroup failed) when
      cgroup.json marks the step failed, so that every cell taken from it is "-", or (no cgroup
      cores: <roles>) when it has no good sample of those roles at one edge of the window, so that
      their cores are "-". [name; config.step, events.commits_error, resources.pg_read_errors,
      resources.pprof_read_errors, cgroup.json failed, roles.<role>.cores_mean]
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
      /proc/stat. "0%" also when the read at the window's last sample failed. [percent;
      resources.sys_busy_frac]
  box busy before / gate: The same share over 5 s just before the step, read by run-step.sh before
      its reset, while Dispatch is stopped, or, for a step that run-step.sh does not run (every
      cluster.sh step), by loadgen run itself after the reset: the other work on the machine, other
      roles' processes in the pod included. Above 10%, the step shared the box (run.log warns);
      after the slash, the reading of the quiet-box gate the step started on, at or under
      LOADTEST_MAX_BUSY_BEFORE, and "-" for a step run without the gate. [percent; meta.json
      box_busy_before / box_busy_gate]
  Dispatch RSS max MiB: Dispatch's highest resident memory (VmRSS) in a sample. [MiB;
      resources.rss_mib_max.dispatch]
  Dispatch working set max MiB: The highest working set of Dispatch's container in the window:
      memory.current less inactive_file. The column is there only when a step's directory holds
      cgroup.json. "-" for a step without that file, for one that it marks failed, and when it has
      no value for it. [MiB; cgroup.json roles.dispatch.working_set_bytes_max]
  heap live MiB p50 / max: Dispatch's live heap, read every 15 s under -heap-samples, of which the
      reads inside the window count: the in-use bytes of its heap profile (/debug/pprof/heap, the
      sum of inuse_space), a sampled estimate, not runtime.MemStats HeapInuse. "-" for a step run
      without that flag, which is the default: it read no heap (below). A step of an older run,
      whose summary.json holds resources.heap_inuse_mib (runtime.MemStats HeapInuse from ?debug=1)
      in its place, shows that with the mark (MemStats HeapInuse, older run), and a note under the
      table says it is a different metric. [MiB; resources.heap_live_mib, or an older run's
      resources.heap_inuse_mib]
  goroutines p50 / max: Dispatch's goroutines, from /debug/pprof/goroutine?debug=1. [count;
      resources.goroutines]
  goroutines waiting for a pool connection p50 / max: Dispatch's goroutines with a pgx pool Acquire
      frame (puddle) in their stack. [count; resources.pool_acquire_goroutines]
  Postgres connections max: The highest number of pg_stat_activity rows for database dispatch. It
      includes up to 4 connections of loadgen: the sampler, the ungranted-lock sampler, the
      transaction-id hold sampler and the transaction-id probe; a step with editors adds 2 (the room
      sampler and the durable probe), --live-resume adds 1 (its reads of the event log's newest
      ids), and the window's two readings of artifact_versions hold 1 for a moment each. [count;
      resources.pg_conns_total.max]
  connections waiting on a lock p50: The p50 of dispatch connections with state active and wait
      event type Lock, over the samples that saw at least one. "0" when no sample saw one. An
      advisory lock wait has this type. [count; resources.pg_conns_by_state["active|Lock"]]
  Dispatch CPU-s per operation: Dispatch's mean cores divided by the operation rate. An operation is
      a committed write or a sent request in the window. When summary.json has no value and
      cgroup.json has Dispatch's CPU over the window, that CPU divided by the operations. "-" when
      the commit rows were not read. [CPU-seconds; resources.dispatch_cpu_s_per_op, else cgroup.json
      roles.dispatch.cpu_s]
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
none worked. Under -allow-foreign, loadgen has no stack pids, so the cores and RSS in resources are
the loadgen process's alone, and no stack process is checked for an exit. The goroutines, Postgres
connections and NATS values still come from the endpoints that the run was given.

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
goroutine profile is far cheaper to render and stays. heap.pprof and heap.txt stay too: they are
read after the CPU profile, once the window has ended. A replay also reads the binary profile at
each edge of its window (heap-start.pprof and heap-end.pprof). On the local stack
replay.dispatch_cpu_s includes the cost of both: it is counted from just before the first read to
just after the second. On a cluster copy loadgen cgroup-merge takes it from the cgroup over the
window, which holds the first read and not the second.

Reading the heap in the window: -heap-samples. A run given -heap-samples (run-step.sh
--heap-samples, and every cluster.sh step, whose curves show the heap series) reads Dispatch's live
heap every 15 s from the warm-up to the end of the grace, as the heap live MiB p50 / max column
describes. That read takes the binary profile (/debug/pprof/heap, no ?debug=1). It is not free,
though: Dispatch writes the binary profile itself, inside the process, so those writes are charged
to the CPU this harness measures for Dispatch. Use the flag where the heap is the question (a
capacity curve, a leak hunt), and leave it off where Dispatch's CPU is (a replay that compares one
build against another).

Pools and admission

The 5 s sampler scrapes Dispatch's Prometheus endpoint (GET <metrics>/metrics), by default on the
stack's Dispatch API port, where the server serves it, and dates each scrape when /metrics answers
(samples.json metrics_at). A window scrape is one that answered from the window start to the window
end (metrics_in_window): a scrape that answered after the window end is not one, though its sample
is in the Resources window. The sampler keeps every dispatch_* series it reads and
envoy_dispatch_db_pool_acquire_seconds in samples.json under metrics, and keeps the
envoy_dispatch_advisory_lock_* lock timers apart for the Advisory locks table (below). A maximum
(waiting, in use, HTTP queued and in flight, the doc writer's queue, settlements) is over the window
scrapes that worked. A count (checkouts, the acquire buckets, HTTP refused, log lines dropped) is
the counter's increase over the window scrapes that worked, with the rule of the Advisory locks
table: the sum of each counter's increase from one such scrape to the next, with a restarted
Dispatch's counters counted from 0. So the counts cover the span from the first window scrape that
worked to the last one, which answered at or before the window end, the span the lock counts
cover too, and they need two such scrapes, or one after a restart. A series that one scrape lacks
and a later one holds counts from 0 there: a pool that opens on first use has no series until it
opens. A scrape that fails (the GET fails or answers other than 200, the text does not parse, or it
holds none of those series) counts as a failed read and a skipped metrics sample. Of the series
this table reads, this tree's Dispatch serves dispatch_db_pool_in_use_conns and
envoy_dispatch_db_pool_acquire_seconds, so it can fill "pool in use max", "pool acquire p99 ms" and
"checkouts per request"; columns that need the other series show "-". A skipped scrape is not one
of the failed reads of the Resources mark. run.log shows the first three failed scrapes and their
total. Under -allow-foreign without -metrics, every sample is skipped.

  step: The step name. [name; config.step]
  metrics samples scraped / skipped: The window scrapes that worked, then the window scrapes that
      failed. [count; metrics.scraped, metrics.skipped]
  pool waiting max: Per pool (requests first, then by name), the highest dispatch_db_pool_waiting:
      acquires waiting for a connection. [count; metrics.pools.<pool>.waiting_max]
  pool in use max: Per pool, the highest dispatch_db_pool_in_use_conns. [count;
      metrics.pools.<pool>.in_use_max]
  pool acquire p99 ms: Per pool, the 99th percentile of the acquires in the window, from the
      increase of the envoy_dispatch_db_pool_acquire_seconds buckets: the upper bound of the
      bucket that holds the acquire of rank ⌈0.99 × n⌉ of the window's n acquires (the nearest
      rank, as every percentile of a histogram here). ">60,000" when it is in the +Inf bucket,
      past the last bound. "-" with no acquire. [ms; metrics.pools.<pool>.acquire_p99_ms,
      .acquire_p99_above_ms]
  checkouts per request: The checkouts of the requests pool and of the request-role pool beside it
      (the increase of envoy_dispatch_db_pool_acquire_seconds_count) divided by the in-window
      requests and offered writes that got an HTTP status, whatever it was. [ratio;
      metrics.checkouts_per_request, metrics.pools.requests.checkouts,
      metrics.pools.request-role.checkouts, requests.answered, events.answered]
  HTTP queued max read / write: The highest dispatch_http_queued of each class: requests waiting for
      admission. [count; metrics.http_queued_max]
  HTTP in flight max read / write: The highest dispatch_http_in_flight of each class: admission
      units that admitted requests hold. [count; metrics.http_in_flight_max]
  HTTP refused queue_full / wait_exceeded: The increase of dispatch_http_refused_total by reason,
      both classes summed: the requests that Dispatch refused 429 OVERLOADED. [count;
      metrics.http_refused]
  doc writer queued max: The highest dispatch_doc_writer_queued: writers waiting for a document's
      writer gate. [count; metrics.doc_writer_queued_max]
  settlements running / waiting max: The highest dispatch_settlements_running, then the highest
      dispatch_settlements_waiting. [count; metrics.settlements_running_max,
      metrics.settlements_waiting_max]
  log records dropped: The increase of dispatch_log_dropped_total, every level summed: log records
      that Dispatch dropped because its log writer fell behind. [count; metrics.log_dropped]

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
  issue-topic receipts lost: Expected minus got. "-" when the commit rows were not read. [count;
      events.missing]
  relay frames / duplicates / redelivered: The relay frames, those of a sequence already received,
      and those with Envoy-Delivered above 1. [count; sessions.delivery]
  listener cores first / last third: The listener's cores over the first and the last third of the
      window's samples. "-" when the window has fewer than six samples. [cores;
      resources.trends.listener]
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

Advisory locks

Dispatch's advisory-lock registry (internal/dispatch/store/advisorystore) times each lock that its
Go code takes through the registry, and serves two histograms on /metrics, labelled by the lock's
registry row alone: envoy_dispatch_advisory_lock_wait_seconds, from the take's start to its answer
(its grant, a lone try's refusal or the take's failure), as the registry times it
(internal/dispatch/store/advisorystore/README.md), and
envoy_dispatch_advisory_lock_hold_seconds, from the grant to the end of its transaction, to the
rollback of the savepoint it was taken under, to the unlock of a session lock, or to the close of
its connection. A lock taken in SQL (in a database function or trigger), by a Go caller that
still sends pg_advisory_* itself, or through store's helpers (store.LockAdvisory, ExecLockWait,
QueueLockWait) has no series. For each lock whose waits or holds moved, the table reads the
increase of the two histograms over the window scrapes that worked (Pools and admission, above,
says which scrapes those are): the sum of each bucket's increase from one such scrape to the next,
which needs two such scrapes, or one after a restart. So the counts cover the span from the first
window scrape that worked to the last one, which answered at or before the window end: the span of
Pools and admission's counts, which one pass over the same scrapes gives. A restarted Dispatch's
counters count from 0: each counter, a lock timer's or one of Pools and admission's, counts whole
in the first scrape that answered after --restart-at's restart ended, and in any scrape in which
one of them fell or that lacks one the scrape before held. A scrape that answered while the restart
ran, or that was sent before the restart started or ended and answered after, counts nothing. The
restart's state counts as it stood when /metrics answered: a scrape that answered before the
restart started keeps its increase, however late the sampler's other reads end. A restart that the
run does not flag (one outside --restart-at, or a failed restart whose reads of stack.json show no
new pid) and in which no counter fell or vanished subtracts the old process's totals. A step with
no lock series in its scrapes (a Dispatch build before the registry, or every scrape skipped) has
one row of "-". A summary.json that a loadgen before the registry wrote holds commit_order_lock:
loadgen reads the step and warns, naming the key and advisory_locks, with would_refuse=true, and no
table shows that key.

  step: The step name. [name; config.step]
  lock: The registry row's name, one row per lock, by name. [name; the key of advisory_locks]
  waits: The waits observed in the window: the increase of the wait histogram's +Inf bucket.
      [count; advisory_locks.<lock>.wait.count]
  wait ms p50 / p99: The upper bounds of the wait buckets that hold the 50th and the 99th
      percentile: the wait of rank ⌈p/100 × n⌉ of the window's n waits. ">3,600,000" when one is
      in the +Inf bucket. "-" with no wait. [ms; advisory_locks.<lock>.wait.p50_ms, .p99_ms,
      .above_ms]
  holds: The holds that ended in the window. [count; advisory_locks.<lock>.hold.count]
  hold ms p50 / p99: The same for the hold buckets. [ms; advisory_locks.<lock>.hold.p50_ms,
      .p99_ms, .above_ms]

The buckets are 1, 2, 5, 10, 20, 50, 100, 200 and 500 ms, 1, 2, 5, 10, 30 and 60 s, and 5, 30 and
60 minutes. A label is a row's name, never a key, so a lock that several writes take (a project's
owner lock) counts all of them in one row.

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

With --live-resume a socket that is dialed again asks to resume since the last event id it received,
and an ended frame on such a socket is answered with a resume since the last id. The wait before the
dial is then random: 0-2 s for the first, 1-2 s for the second, and more for each further dial that
starts no subscription, up to 15-30 s (Live reconnects, below).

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

The ungranted-lock sampler reads pg_locks once a second from 20 s after the window start to the
window end; when the window is shorter than 20 s, it starts at the window start. It reads over a
direct Postgres connection, not through the proxy. Each sample lists every heavyweight lock that a
backend waits for (granted is false). The sampler groups these waits by lock type, target and mode.

The target names the lock:

  * notify_commit_lock: the commit lock of Postgres's NOTIFY. It is the object lock on database 0
    that PreCommit_Notify takes.
  * A relation name, for a relation or tuple lock. For a relation in another database, loadgen reads
    the name after the step, with one short connection to that database. When that read fails, the
    target is <database>:<oid>.
  * row_wait, for a transactionid lock: a wait for a row that another transaction locked.
  * <classid>:<objid>, for an advisory lock. The locks that Dispatch's Go code takes through the
    registry are named, with their waits and holds, in the Advisory locks table (above); a lock
    taken in SQL, by a Go caller that still sends pg_advisory_* itself, or through store's helpers
    (store.LockAdvisory, ExecLockWait, QueueLockWait) is not.
  * The ids of the lock, joined by :, for any other lock.

For each wait, the sampler records the waiter's statement and the statement of its first blocker.
The first blocker is the backend with the lowest pid that holds the same lock, granted, in the same
pg_locks read. For a relation lock, that holder can hold a mode that does not conflict with the
wait. Each statement is the query of pg_stat_activity, cut to 80 characters.

The sampler reads once a second because each read costs Postgres CPU on the box it measures. It
never calls pg_blocking_pids, which takes exclusive access to Postgres's lock manager.

The failed-reads mark. (<n> failed reads), or (1 failed read), after the step name, in this table
and the transaction-id holds table, means that n of that probe's reads (of pg_locks; of
pg_stat_activity for the transaction-id hold sampler) failed: a failed query, or a failed connect,
which counts as one and leaves the probe with no sample. ungranted_locks.errors and
xid_holds.errors count them, and run.log shows the first three of each probe and their total. The
probe's samples miss those reads, so its shares are over the reads that worked, and a row with no
sample reads "-", not 0: a probe that failed is never shown as a lock nobody waited for. TABLES.md
repeats this under the table when a row has the mark. The transaction-ids table uses the mark
(1 failed read) for its probe. None of these probes feeds the committed, receipt or delivery
columns, so a failed read marks its own table and does not fail the step.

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
      window. That second count reads 0, with no mark, when the run's commit rows could not be read
      (events.commits_error). [count; xid_holds.xid_holders, xid_holds.committed_events
      (events.committed)]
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
  after restart: The reconnects whose events_start came after stack.sh restart-dispatch began.
      [count; .after_restart]
  failed attempts: The attempts before these reconnects that got no events_start, those before the
      socket's first open included: the read of the event log's max(id) from Postgres failed, the
      dial failed, or the subscription ended or was refused before it started. [count;
      .failed_attempts]
  gap s p50 / max: From the end of the socket's last connection to the reconnect's events_start
      frame. A connection whose subscription never started counts as that last one too, so the gap
      can be shorter than the time without a feed. [s; .gap_ms]
  events_start ms p50 / max: From the reconnect's dial start to its events_start frame. [ms;
      .start_ms]
  replayed frames per reconnect p50 / max: The frames whose event id is at or below the event log's
      max(id) read just before the dial. [count; .replay_frames]
  replayed KiB per reconnect p50 / max: The bytes of those frames' messages. [KiB; .replay_bytes]
  replayed KiB total: The bytes of every replayed frame. [KiB; .replay_bytes_total]
  replay ms p50 / max: From the dial start to the last replayed frame, over the reconnects that
      replayed a frame. [ms; .replay_ms]
  refetches: The reconnects that refetched the dashboard's routes, once each: those whose
      events_start said replay_complete: false, when the route mix has a browser route that is not
      conditional. The spec loop's mixes have none, so there "0" does not show that every replay was
      complete; reconnects (complete) does. [count; .refetches]
  refetch requests (failures): The refetch's GETs, each browser route of the mix that is not
      conditional once per refetch, then those with a status outside 2xx or a transport error.
      [count; .refetch_requests, .refetch_failures]
  refetch KiB: The response bodies of the refetch's GETs. [KiB; .refetch_bytes]
  refetch ms p50 / p99: Each refetch GET from arrival to the end of its response body. [ms;
      .refetch_ms]

live_reconnects also holds stale_sockets and refetch_routes, and each group holds
replay_frames_total. Every value of each reconnect is in reconnects.json.

Restart

The restart of --restart-at. A step without it has one row of "-".

  step: The step name. [name; config.step]
  restart at s: --restart-at: when into the window the restart was due. [s; restart.at_s]
  restart s (stop to /healthz): From the start of stack.sh restart-dispatch to its end: its own
      checks, the stop of Dispatch, and the new Dispatch's start until it reports /healthz ok and
      nats, or until the restart fails. [s; restart.duration_s (restart.at, restart.done)]
  pid old → new: The Dispatch pid that stack.json records before the restart command, or the
      sampler's pid when that read fails; then the positive pid that stack.json records after the
      command, or the old pid when that read fails or records none. [pid; restart.old_pid,
      restart.new_pid]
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
    gives a marker up 60 s after its send, or at the end of the step if that is sooner.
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
      commit-trigger.sql missing, or could not read the documents' heads; a note names why. A
      lookup error leaves the marker pending without a note. It counts as missing only if no lookup
      succeeds before the probe stops trying. The max is "-" too where no
      marker was measured. [ms, then count; editors.durable_ms,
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
and its cells are "-". A note under the table says why a step has no round trips or no reading of
artifact_versions. A cell of the batches says itself why it has none. The connections held by rooms
are measured only in a step with editors. In any other step their cells are "-", even when browser
typing (cluster.sh --typing) or another client holds rooms open, and no note under the table says so
(rooms.connections_note does).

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
advisory lock, together with the backends that are not idle and whose statement names doc_updates.
loadgen's own backends are left out.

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
      room, a settlement, a room's load). "-" when the editors sent none. [round trips;
      rooms.round_trips.room_per_update]
  connections held by rooms p50 / p99 / max: The backends counted per sample. [count;
      rooms.connections.held]
  shared-pool share: Over every sample, the counted backends whose pool is not
      dispatch-room-appends, dispatch-rooms, dispatch-document-checks or dispatch-compaction,
      divided by all counted backends. The pool is application_name without the process identity at
      its end, or the part of that after the last /. A build whose room appends use the shared pool
      reads 100%. [percent; rooms.connections.shared_pool_share]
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
      marker, unless a marker was delivered and never stored, which is FAIL. [ms, then count;
      editors.delivery_over_store_ms, editors.paired_markers, editors.markers_found,
      editors.markers, editors.markers_delivered_not_found,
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
      last byte (early_ends), and no tolerated answer is one (tolerated): a 304 to a conditional
      read (a GET-IF row of the route mix), or an answer that a replayed action expected. The count
      is the sent requests of the route, tolerated ones included. In a replay, a request that waited
      for its document's turn is timed from its action's scheduled time, so its latency includes
      that wait and the action's earlier requests: a slow edit route can then be a queue in the
      generator and not Dispatch. When some answers carried a refusal code, the codes and their
      counts follow, as (10/100; OVERLOADED 8, REQUEST_TIMEOUT 2). "-" when the step's summary has
      no such route: it is not in the mix, or no request of it was drawn in the window. "- (0/0)"
      when requests of it were drawn and each was dropped at the in-flight cap. For a row with
      {later_page}, "later pages <n>" follows: the pages after the first that the step's issues had
      before the load, from which each request drew one. At 0 the row read first pages, so compare
      it with no row that read later ones. In a step of two populations the count is the baseline's:
      the loop's requests of the row read first pages, and populations in summary.json has each
      population's own count.
      [ms, then count; requests.routes.<route>.latency_ms, .failures, .count, .tolerated, .refusals,
      .later_pages]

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

One row per step that replayed (-source replay); the table is absent when none did. On the local
stack Dispatch's CPU comes from /proc (replay.cpu_source is proc). A cluster copy's run cannot read
it, so loadgen cgroup-merge fills it in from the dispatch role's cgroup samples (cpu_source is
cgroup). A CPU cell is "-" when there was no such reading.

  step: The step name. [name; config.step]
  F: The configured probability of selecting each whole issue, not the observed share replayed.
      A -replay-keys-file further restricts the selection. [probability; replay.inputs.rate_factor]
  rho: The read actions per write. [count; replay.inputs.reads_per_write]
  U: The configured probability of sending each named version event with a diff as a whole-document
      upload, not the observed share uploaded. [probability; replay.inputs.upload_share]
  window s: The seconds between the two reads of Dispatch's CPU on the local stack; the measured
      window when loadgen cgroup-merge filled the CPU in or nothing read it. [s; replay.window_s]
  Dispatch CPU s: Dispatch's CPU over the window. [CPU-seconds; replay.dispatch_cpu_s]
  cores at full rate: Dispatch's CPU-seconds divided by the window and by F. With a key filter this
      extrapolates only the restricted workload. [cores; replay.cores_full_rate]
  idle-corrected: The same, with Dispatch's cores over the 30 s before the window taken off first.
      On the local stack a warm-up shorter than 30 s is read whole instead. [cores;
      replay.cores_full_rate_idle_corrected]
  saturated: "yes" with each reason, or "no". A saturated run measures the machine's limit. The
      reasons: dispatch_cpu, Dispatch used at least 0.9 × its CPU limit in at least 10% of the
      window's 5 s sample intervals; timeouts, an action timed out; inflight_at_end, more than 20
      actions were in flight at the end. The limit of dispatch_cpu depends on where the run was. On
      the local stack it is replay.saturation_cores, against the cores that /proc gives: the least
      of Dispatch's GOMAXPROCS, the CPUs it may run on and the CPU quota that it shares with loadgen
      (replay.saturation_cores_from says which). On a cluster copy it is the dispatch role's
      limit_cores in cgroup.json, against that role's cgroup samples in the window: loadgen
      cgroup-merge judges dispatch_cpu again and keeps the other two reasons.
      replay.saturation_cores is then the runner's own limit, and nothing is judged by it. [yes
      (reasons) or no; replay.saturated, .saturated_reasons]
  writes sent / planned: The writes sent, then those planned, over every write kind. [count;
      replay.writes]
  failures: The writes that failed, over every write kind. [count; replay.writes]
  substitutes quote / edit: The anchored quotes, then the version contents, that the client could
      not take from the log and substituted. [count; replay.substitutes]

The replay block of summary.json also holds, in no column: idle_cores_before, the cores that
idle-corrected takes off; drain_cpu_s, Dispatch's CPU-seconds from the window's end: on the local
stack until every action returned, at most 300 s of it; from loadgen cgroup-merge until the run's
end (meta.json end) or 300 s after the window, whichever is earlier, so the grace and the run's
cleanup can be in it; skipped_missing_dep, the actions not sent because an object that they need is
missing, by kind; roster_skipped, the bundle's session ids that the listener refuses, which the
roster leaves out; doc_order_waits, the times that an action waited for the one
before it on the same document, and doc_order_wait_s, those waits in seconds; and base_docs, the
check of the documents that the plan took from the bundle: read and unread (Dispatch served the
current text, or did not), differed (served otherwise than the bundle holds it; documents names each
by its logged id) and replanned (the plan was made again from the served texts). base_docs is null
when the plan took no document.`
