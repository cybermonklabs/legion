include "legacy-subjects-gate-forms";

# listener-retirement-judge.jq: the judgement of listener-retirement-reader.sh, run as
# `jq -L lib -f lib/listener-retirement-judge.jq input.json` on what the reader read (its input,
# described in the reader). It judges two series apart, role and session, each over its own window
# from the end of its previous record to the run's until, and prints the run's lines and each
# series' record, its state for the next run among it.

# The longest two lines of one process's collector may lie apart: it writes one every minute
# (cmd/listener legacySubjectsLogInterval), and a reader takes a line it did not get as a minute
# it did not see.
def minute_bound: 90;
# A process's start (its start gauge, set as the binary's packages initialize) and its container's
# start, as Kubernetes records it, lie this close at most; a container that restarts again later
# than this is another process.
def start_bound: 30;
# How long a series must hold no use and nothing unseen to read clean.
def series_bound: 7 * 86400;
# The longest the take-over records may go unread between two scans.
def scan_bound: 86400;

def when: if . == null then "never" else todate end;
def span($a; $b): "\($a | when) to \($b | when)";
def hours: (. / 360 | floor) / 10;

# --- the metrics text of a line or a /metrics page -----------------------------------------------
def unescape_label: gsub("\\\\(?<c>.)"; if .c == "n" then "\n" else .c end);
def labels_of: [scan("([a-zA-Z_][a-zA-Z0-9_]*)=\"((?:[^\"\\\\]|\\\\.)*)\"") | {key: .[0], value: (.[1] | unescape_label)}] | from_entries;
def parse_metrics:
  (if type == "string" then . else "" end | split("\n")) as $lines
  | {types: [$lines[] | capture("^# TYPE (?<n>[a-zA-Z_:][a-zA-Z0-9_:]*) ") | .n],
     samples: [$lines[] | select(length > 0 and (startswith("#") | not))
       | capture("^(?<name>[a-zA-Z_:][a-zA-Z0-9_:]*)(?<labels>\\{.*\\})? (?<value>[-+0-9.eE]+)$")
       | {name, labels: ((.labels // "{}") | labels_of), value: (.value | tonumber)}]}
  | .start = ([.samples[] | select(.name == "envoy_listener_start_time_seconds") | .value] | if length == 1 then .[0] else null end);

def sample_matches($s): . as $x | $x.name == $s.series and all($s.label | to_entries[]; $x.labels[.key] == .value);
def value_of($s): [.samples[] | select(sample_matches($s)) | .value] | add // 0;
# Role series and relay gauges register zero samples; TYPE headers alone are not coverage.
def has_required_samples($s):
  . as $ob
  | all(($s.required_labels // [{}])[]; . as $labels
      | any($ob.samples[]; sample_matches($s + {label: $labels})));
def serves($s):
  .start_line or ((.types | index($s.series)) != null
    and (if $s.source == "role_counts" or $s.use == "above_zero" then has_required_samples($s) else true end));
def label_text: if (.label | length) == 0 then "" else "{" + ([.label | to_entries[] | "\(.key)=\(.value)"] | join(",")) + "}" end;

# --- the census of connections (lib/legacy-subjects-gate-census.sh) ------------------------------
def census_read($census; $servers):
  [$census.lines[]? | select(.leg == "census")] as $pages
  | [$pages[] | .arg as $arg | .rc as $rc | (.out | split("\n")[] | select(length > 0) | (try fromjson catch "no JSON")) | {arg: $arg, rc: $rc, answer: .}] as $answers
  | ($census.error // (if ($census.lines | last | .leg?) != "end" then "the census Job's log ends before its last read" else null end)) as $job_error
  | [ (if $job_error != null then "the census of connections could not be read: \($job_error)" else empty end),
      ($pages[] | select(.rc != 0) | "the census page at offset \(.arg) failed: the nats CLI exited \(.rc): \((.err | split("\n") | map(select(length > 0)) | last) // "no error text" | printable)"),
      ($answers[] | select(.answer | type != "object") | "the census page at offset \(.arg) answered no JSON object"),
      (if ($servers | length) == 0 then "no hub server is named (--hub-statefulset, --hub-server), so a census no server answered cannot be told from a whole one" else empty end),
      (([$answers[] | select(.answer | type == "object") | .answer.server.name] | unique) as $answered
        | (($servers - $answered)[] | "the hub server \(. | printable) did not answer the census"),
          (($answered - $servers)[] | "the server \(. | printable), which no --hub-statefulset or --hub-server names, answered the census")),
      ($answers | map(select(.answer | type == "object")) | group_by(.answer.server.name)[]
        | sort_by(.answer.data.offset) as $p
        | (if ([$p[].answer.data.total] | unique | length) > 1 then "the census of \($p[0].answer.server.name | printable) moved between its pages: its count of connections changed" else empty end),
          (range(1; $p | length) as $i
            | if ($p[$i].answer.data.connections[0].cid // null) != ($p[$i - 1].answer.data.connections | last | .cid // null)
              then "the census of \($p[0].answer.server.name | printable) moved between its pages: the page at offset \($p[$i].arg) does not begin with the connection the page before ended on" else empty end))
    ] as $problems
  | {problems: $problems,
     connections: ([$answers[] | select(.answer | type == "object") | .answer.server.name as $server
       | .answer.data.connections[]? | . + {server: $server}] | unique_by([.server, .cid]))};

# The listener's own connections name the process they belong to: "envoy-listener <instance>
# <build>" (cmd/listener connectListenerBus); its other connections name no process
# (internal/bus: envoy-role-lane, envoy-session-consumers; an edge listener's envoy-relay-sockets).
def listener_instance: (.name // "") | split(" ") | if .[0] == "envoy-listener" and length >= 2 then .[1] else null end;
def listener_aux: (.name // "") | split(" ")[0] | . as $k | if (["envoy-role-lane", "envoy-session-consumers", "envoy-relay-sockets"] | index($k)) != null then $k else null end;

# --- the scan's reads (lib/listener-retirement-scan.sh) -------------------------------------------
def scan_answer($leg): [.lines[]? | select(.leg == $leg)] | map(. + {answer: (try (.out | fromjson) catch null)});

# --- one series --------------------------------------------------------------------------------
# judge_series judges one series ($series, role or session) over its window and returns its events,
# reports and sources, and the state the next run of it reads.
def judge_series($in; $series):
  $in.windows[$series] as $w
  | $w.from as $from
  | $in.until as $until
  | $in.now as $now
  | ($w.previous.state // {}) as $prev
  | (if $series == "role" then ["collector", "role_counts"] else ["collector"] end) as $kinds
  | [$in.manifest.surfaces[] | select(.family == $series or ($series == "session" and .family == "legion"))
      | select(.use == "rise" or .use == "above_zero" or .use == "report")] as $surfaces
  | ({collector: $in.manifest.lines.collector, role_counts: $in.manifest.lines.role_counts}) as $line_names

  # The independent inventory: each listener the cluster runs on the bus, each VM listener read,
  # and what the deployment repository declares; the reconciliation's findings cover the window.
  | ($in.kube.running // []) as $running
  | [$in.vms[]? | select(.read.ok) | (.read.text | parse_metrics) as $m | {instance, start: $m.start, at: .read.at, m: $m}] as $vm_reads
  | ([$running[].instance] + [$in.vms[]?.instance]) as $inventory
  | census_read($in.census; $in.kube.hub.servers // []) as $census
  | [$census.connections[] | select(.name != $in.census.name)] as $connections
  | [$connections[] | select(listener_instance != null) | {instance: listener_instance, build: (.name | build_token), name, server}] as $listener_conns
  | [ (if $in.kube.deployment_error != null then $in.kube.deployment_error else empty end),
      (if $in.kube.list_error != null then $in.kube.list_error else empty end),
      ($in.kube.controllers[]? | select(.running < .replicas)
        | "the \(.kind) \(.ns)/\(.name) wants \(.replicas) listener(s) and runs \(.running)"),
      ($in.declared.lines[]? | select(startswith("UNKNOWN: ")) | "the deployment's inventory: " + ltrimstr("UNKNOWN: ")),
      ($in.declared.pins[]? | select(.kind == "cluster") | . as $d
        | if any($in.kube.controllers[]?; .image == $d.pin) then empty
          else "the deployment declares the listener \($d.key) (\($d.stack)/Pulumi.prod.yaml \($d.setting): \($d.pin | printable)), which no listener Deployment or StatefulSet on the bus runs" end),
      ($in.kube.controllers[]? | select(.replicas > 0) | . as $c
        | if any($in.declared.pins[]?; .kind == "cluster" and .pin == $c.image) then empty
          else "the \($c.kind) \($c.ns)/\($c.name) runs the listener image \($c.image | printable), which no stack of the deployment declares" end),
      (if $in.declared.vm_hub == "yes" and ([$in.vms[]? | select(.read.ok)] | length) == 0
        then "the deployment declares the VM hub, whose listener serves, and no --vm-listener's /metrics was read" else empty end),
      ($in.vms[]? | select(.read.ok | not) | "the VM listener \(.instance) at \(.url): \(.read.error | printable)"),
      (if $in.declared.vm_hub == "no" and ($in.vms | length) > 0 then "--vm-listener names a VM listener the deployment does not declare: it declares no VM hub" else empty end),
      ($census.problems[]),
      ($listener_conns[] | . as $c | select(($inventory | index($c.instance)) == null)
        | "the census lists the listener connection \(.name | printable) on \(.server | printable), which no listener of the cluster or the deployment's inventory names"),
      (($connections | map(listener_aux) | map(select(. != null)) | group_by(.)[]) | select(length > ($inventory | length))
        | "the census lists \(length) \(.[0]) connections, more than the \($inventory | length) listener process(es) the inventory names")
    ] as $reconcile

  # The builds each listener process runs, by its connection's name, and earlier runs' for a process
  # that is gone; each held to the measurement release and every caller release.
  | (($prev.builds // {}) + ([$listener_conns[] | {key: .instance, value: .build}] | from_entries)) as $builds
  | ($inventory - [$listener_conns[].instance]) as $unnamed

  # Every process's observations: its collector lines, its role counts lines and its VM reads. A
  # VM listener's process is the one --vm-listener names, seen at its lines in Cloud Logging and at
  # each /metrics read.
  | [$in.vms[]?.instance] as $vm_names
  | [$in.logs.entries[]? | select(.kind as $k | $kinds | index($k)) | . as $e
      | (.metrics | parse_metrics) as $m
      | {instance, kind, start: $m.start, i: (.i // 0), ob: {at, samples: $m.samples, types: $m.types, start_line: false, final: (.final == true)}}] as $observed
  | [$observed[] | select(.start == null)] as $nostart
  | ([$observed[] | select(.start != null)]
     + [$vm_reads[] | select(.start != null) | . as $v | $kinds[] | {instance: $v.instance, kind: ., start: $v.start, i: 0,
         ob: {at: $v.at, samples: $v.m.samples, types: $v.m.types, start_line: false, final: false}}]) as $obs
  | ([$obs[] | {instance, start, kind}]
     + [($prev.lifetimes // [])[] | select(.ended | not) | select(.kind as $k | $kinds | index($k)) | {instance, start, kind}]
     | unique_by([.instance, .start, .kind]) | map(. + {vm: (.instance as $i | $vm_names | index($i) != null)})) as $keys
  | [$keys[] | . as $k
      | ([($prev.lifetimes // [])[] | select(.instance == $k.instance and .start == $k.start and .kind == $k.kind)] | first) as $p
      | ([$obs[] | select(.instance == $k.instance and .start == $k.start and .kind == $k.kind)] | sort_by([.ob.at, .i]) | map(.ob)) as $mine
      | ([$keys[] | select(.instance == $k.instance and .kind == $k.kind and .start > $k.start) | .start] | min) as $next
      | (if $k.vm then any($vm_reads[]; .instance == $k.instance and .start == $k.start)
         else any($running[]; .instance == $k.instance and ((.started - $k.start) | fabs) <= start_bound) end) as $current
      | $k + {prev: $p, obs: $mine, next: $next, current: $current}
      | select(.prev == null or (.prev.ended | not))
      | select(.prev != null or .current or any(.obs[]; .at > $from))] as $lives

  # Each lifetime, judged from the observation before the window to its last.
  | [$lives[] | . as $l
      | (if $l.prev != null then ({final: false} + $l.prev.last + {start_line: false})
         elif $l.start >= $from then {at: $l.start, samples: [], types: [], start_line: true, final: false}
         else ([$l.obs[] | select(.at <= $from)] | last) end) as $base
      | (if $base == null then ($l.obs[0] // null) else $base end) as $from_ob
      | [$l.obs[] | select($from_ob != null and
          (.at > $from_ob.at or ($from_ob.start_line and .at == $from_ob.at)))] as $later
      | ([$from_ob] + $later | map(select(. != null))) as $chain
      | ($l.instance + (if $l.kind == "role_counts" then " (\($line_names.role_counts))" else "" end)) as $who
      | ($chain | last) as $last
      # A process's end is covered by the line its stop writes, which says so (final: true; cmd/listener
      # startLegacySubjectsLog), never by when a line came.
      | ($last != null and $last.final) as $final
      | [ (if $base == null and ($l.obs | length) > 0 then
            {kind: "unknown", from: $from, to: $l.obs[0].at, what: "\($who) started at \($l.start | when) and has no line at or before \($from | when) to count from"} else empty end),
          (range(1; $chain | length) as $i | $chain[$i - 1] as $a | $chain[$i] as $b
            | (if $b.at - $a.at <= minute_bound then empty
               elif $l.vm then
                {kind: "unknown", from: $a.at, to: $b.at, what: "\($who) \(if $a.start_line then "started" else "was seen" end) at \($a.at | when) and was next seen at \($b.at | when): the minutes between are unseen (a VM listener is seen between runs only at its lines in Cloud Logging, --logging-project, or at a /metrics read of a run made every minute)"}
               elif $a.start_line then
                {kind: "unknown", from: $a.at, to: $b.at, what: "\($who) started at \($a.at | when) and logged its first line at \($b.at | when): the minutes between are unseen"}
               else
                {kind: "unknown", from: $a.at, to: $b.at, what: "\($who) logged no line from \($a.at | when) to \($b.at | when): the minutes between are unseen"} end),
              ($surfaces[] | select(.source == $l.kind) | . as $s
                | if ($b | serves($s)) | not then
                    {kind: "unknown", from: $a.at, to: $b.at, what: "the line of \($who) at \($b.at | when) carries no \($s.series): its build does not count \($s.surface)"}
                  elif $s.use == "above_zero" then
                    ($b | value_of($s)) as $v | if $v > 0 then {kind: "use", from: $a.at, to: $b.at, what: "\($s.surface): \($s.series)\($s | label_text) reads \($v) at \($who)"} else empty end
                  else
                    (($b | value_of($s)) - ($a | value_of($s))) as $d
                    | if $d < 0 then {kind: "unknown", from: $a.at, to: $b.at, what: "\($s.series)\($s | label_text) of \($who) fell by \(-$d) within one process"}
                      elif $d == 0 then empty
                      elif $s.use == "report" then {kind: "report", from: $a.at, to: $b.at, what: "\($s.surface): \($s.series)\($s | label_text) rose by \($d) at \($who)", surface: $s.surface, count: $d}
                      else {kind: "use", from: $a.at, to: $b.at, what: "\($s.surface): \($s.series)\($s | label_text) rose by \($d) at \($who)"} end
                  end)),
          (if $l.current then
            (if $last != null and $until - $last.at > minute_bound then
              {kind: "unknown", from: $last.at, to: $until, what: "\($who) has logged no line since \($last.at | when)"} else empty end)
          elif $final or $last == null then empty
          else
            {kind: "unknown", from: $last.at, to: ($l.next // $until), what: "\($who) ended with no last line after \($last.at | when): the time after it is unseen"}
          end)
        ] as $events
      | $l + {events: $events, last: $last, final: $final, ended: ($l.current | not)}]
    as $judged

  # A process judged by its build: one behind a release counts for nothing until it is gone, and
  # one whose build is not known gives the series no clean start while it serves.
  | [$judged[] | select(.kind == "collector") | . as $l
      | ([$l.start, $from] | max) as $lo
      | (if $l.current then $until elif $l.last != null then $l.last.at else $until end) as $hi
      | $builds[$l.instance] as $build
      | (if $build == null then {kind: "unknown", from: $lo, to: $hi, what: "\($l.instance)'s build is unknown: no connection of the census names it, and no earlier run read it"}
         else ($in.builds[$build] // null) as $v
           | if $v == null then {kind: "unknown", from: $lo, to: $hi, what: "\($l.instance) runs \($build | printable), which no comparison judged"}
             else ([$v.releases[] | select(.verdict == "behind")] | first) as $behind
               | ([$v.releases[] | select(.verdict != "at" and .verdict != "behind")] | first) as $unread
               | if $behind != null then {kind: "release", from: $lo, to: $hi, what: "\($l.instance) runs \($build), \($behind.detail): its minutes do not count, and the clean interval starts after it is gone"}
                 elif $unread != null then {kind: "unknown", from: $lo, to: $hi, what: "\($l.instance) runs \($build), \($unread.detail)"}
                 else empty end
             end
         end)] as $release_events

  | [ ($reconcile[] | {kind: "unknown", from: $from, to: $until, what: .}),
      ($unnamed[] | {kind: "unknown", from: $from, to: $until, what: "\(.) serves, and no connection of the census names it with its build"}),
      ($nostart[] | {kind: "unknown", from: .ob.at, to: .ob.at, what: "a line of \(.instance) at \(.ob.at | when) names no process start"}),
      ($vm_reads[] | select(.start == null) | {kind: "unknown", from: $from, to: $until, what: "the /metrics of the VM listener \(.instance) read at \(.at | when) names no one process start"}),
      ($running[] | . as $r | select(any($judged[]; .instance == $r.instance and .kind == "collector" and .current) | not)
        | {kind: "unknown", from: $from, to: $until, what: "\($r.instance) serves in \($r.ns) (its container started \($r.started | when)) and reports no \($line_names.collector) line: its coverage is UNKNOWN"}),
      (if $series == "role" then
        ($running[] | . as $r | select(any($judged[]; .instance == $r.instance and .kind == "role_counts" and .current) | not)
          | {kind: "unknown", from: $from, to: $until, what: "\($r.instance) logs no \($line_names.role_counts) line (\($in.manifest.role_counts_contract)): the production input is absent"})
       else empty end),
      (if $in.logs.error != null then {kind: "unknown", from: $from, to: $until, what: "the collector lines could not be read: \($in.logs.error)"} else empty end),
      (if $in.logs.source == "kubectl" and (($w.previous == null) or (([$running[].instance] | sort) != (($prev.running // []) | sort)))
        then {kind: "unknown", from: $from, to: $until, what: "kubectl logs reads the running containers alone, so a process that came or went since the last run is unseen; give --logging-project to read Cloud Logging"} else empty end),
      ($judged[] | .events[]),
      ($release_events[]),
      (if $w.read == "failed" then {kind: "unknown", from: $from, to: $until, what: "the previous record could not be read: \($w.error)"} else empty end)
    ] as $common

  # The series' own NATS reads: the role series' take-over scan, the session series' consumers.
  | (if $series == "role" then
      ($in.scan | scan_answer("takeover_info") | first) as $info
      | ($info.answer.ts // null) as $ts
      | (if $ts == null then null else ($ts | sub("\\.[0-9]+"; "") | sub("(?<z>[+-]00:00|Z)$"; "Z") | try fromdateiso8601 catch null) end) as $scan_at
      | ($prev.scan_at // null) as $prev_scan
      | ($in.scan | scan_answer("takeover")) as $records
      | ($in.scan | scan_answer("takeover_read") | first) as $read
      | ($info.answer.state.first_ts // null) as $first_ts
      | {scan_at: $scan_at,
         events: [
           (if $in.scan.error != null then {kind: "unknown", from: $from, to: $until, what: "the take-over scan could not be read: \($in.scan.error)"}
            elif $info == null or $info.rc != 0 or ($info.answer | type) != "object" or $info.answer.error != null then
              {kind: "unknown", from: $from, to: $until, what: "the take-over scan's stream info failed: \(($info.answer.error.description // ($info.err // "no answer")) | printable)"}
            elif $scan_at == null then
              {kind: "unknown", from: $from, to: $until, what: "the take-over scan's answer carries no server time (ts); the scan's time is the server's, never the reader's clock"}
            else
              (($prev_scan // $from) as $scan_from
                | if $scan_at - $scan_from > scan_bound then
                  {kind: "unknown", from: $scan_from, to: $scan_at, what: "no take-over scan read the records from \($scan_from | when) to \($scan_at | when), \(($scan_at - $scan_from) | hours) hours, past 24"} else empty end),
              (if $read == null or $read.rc != 0 then {kind: "unknown", from: $from, to: $scan_at, what: "the take-over scan stopped before the last record (at most \($read.arg // "?") read)"} else empty end),
              ($records[] | select(.answer.error != null and .answer.error.code != 404) | {kind: "unknown", from: $from, to: $scan_at, what: "a take-over record read failed: \(.answer.error.description // "no description" | printable)"}),
              ($records[] | .answer.message // empty | (.time | sub("\\.[0-9]+"; "") | sub("(?<z>[+-]00:00|Z)$"; "Z") | try fromdateiso8601 catch null) as $t
                | select($t != null and $t > ($prev_scan // $from) and $t <= $scan_at)
                | {kind: "use", from: $t, to: $t, what: "take-over records: \(.subject | printable) (stream sequence \(.seq)) was stored at \(.time)"})
            end)
         ]}
     else
      ($in.scan | scan_answer("consumers")) as $pages
      | {events: [
          (if $in.scan.error != null then {kind: "unknown", from: $from, to: $until, what: "the consumer list could not be read: \($in.scan.error)"}
           elif ($pages | length) == 0 or any($pages[]; .rc != 0 or (.answer | type) != "object" or .answer.error != null) then
             {kind: "unknown", from: $from, to: $until, what: "the consumer list could not be read: \(([$pages[] | .answer.error.description? // .err // empty] | first // "no answer") | printable)"}
           else
             ([$pages[].answer.consumers[]?] | unique_by(.name)) as $consumers
             | (if ($consumers | length) != ($pages | last | .answer.total) then
                 {kind: "unknown", from: $from, to: $until, what: "the consumer list moved between its pages: \($consumers | length) consumers read, the server counts \($pages | last | .answer.total)"} else empty end),
               ($consumers[] | select(.name | startswith("s-") or startswith("session~"))
                 | {kind: "use", from: $until, to: $until, what: "session consumers: \(.name | printable) remains on ENVOY_NOTIFICATIONS"})
           end)]}
     end) as $own

  | ($common + $own.events) as $all
  | [$all[] | select(.kind != "report") | .to |= ([., $until] | min)] as $restarts
  | (if $w.read == "found" and $w.previous.clean_since != null then $w.previous.clean_since else $from end) as $base
  | ([$base] + [$restarts[].to] | max) as $clean_since
  | (if any($restarts[]; .kind == "use") then "USE"
     elif any($restarts[]; .kind == "unknown") then "UNKNOWN"
     elif $until - $clean_since >= series_bound then "CLEAN"
     else "NOT YET" end) as $verdict
  | {series: $series, from: $from, until: $until, verdict: $verdict, clean_since: $clean_since,
     events: ($all | sort_by([.from, .what])),
     sources: [
       {source: "Kubernetes pods and controllers", covered: [$now, $now], detail: "\($running | length) listener(s) on the bus, \(($in.kube.controllers // []) | length) controller(s), \(($in.kube.other // []) | length) on another bus"},
       {source: "the deployment repository", covered: [$now, $now], detail: (($in.declared.lines // []) | join("; "))},
       {source: "the census of connections", covered: [$now, $now], detail: "\($connections | length) connection(s), \($listener_conns | length) of listeners"},
       {source: "collector lines (\($in.logs.source))", covered: [$from, $until], detail: "\($observed | length) line(s) of \($lives | length) process(es)"},
       ($in.vms[]? | {source: "VM listener \(.instance) /metrics", covered: [(.read.at // $now), (.read.at // $now)], detail: (if .read.ok then "read" else .read.error end)}),
       (if $series == "role" then {source: "take-over scan", covered: [($prev.scan_at // $from), $own.scan_at], detail: "server time \($own.scan_at | when)"}
        else {source: "consumers of ENVOY_NOTIFICATIONS", covered: [$until, $until], detail: "read by the scan Job"} end)
     ],
     # The session series is judged against every client of the bus, so the run's evidence holds
     # the census's every connection, as each hub server listed it.
     census: (if $series == "session" then $census.connections else null end),
     state: {builds: $builds,
       running: [$running[].instance],
       scan_at: (if $series == "role" then ($own.scan_at // $prev.scan_at // null) else null end),
       # A lifetime's last observation is what the next run counts each rise from, and an absent
       # sample counts as zero (value_of), so the state keeps its surfaces' samples above zero alone.
       lifetimes: [$judged[] | select(.last != null) | select((.ended | not) or .last.at >= $until - 3600)
         | {instance, start, kind, vm, ended,
            last: {at: .last.at, final: .last.final,
              samples: [.last.samples[] | select(.value != 0) | select(.name as $n | any($in.manifest.surfaces[]; .series == $n))]}}]}};

# --- the run ------------------------------------------------------------------------------------
. as $in
| [judge_series($in; "role"), judge_series($in; "session")] as $both
| [ ($in.kube.other[]? | "SKIP: the listener \(.ns)/\(.pod) dials another bus (\(.urls // "no NATS_URLS" | printable))"),
    ($both[] | . as $s | .sources[] | "SOURCE: \($s.series): \(.source): \(span(.covered[0]; .covered[1])): \(.detail | printable)"),
    ($both[] | . as $s | .events[] | select(.kind == "report") | "REPORT: \($s.series): \(.what | printable) (\(span(.from; .to)), for INFRA-8597)"),
    ($both[] | . as $s | .events[] | select(.kind == "use") | "USE: \($s.series): \(.what | printable) (\(span(.from; .to)))"),
    ($both[] | . as $s | .events[] | select(.kind == "release") | "RELEASE: \($s.series): \(.what | printable) (\(span(.from; .to)))"),
    ($both[] | . as $s | .events[] | select(.kind == "unknown") | "UNKNOWN: \($s.series): \(.what | printable) (\(span(.from; .to)))")
  ] as $lines
| ($both | map({key: .series, value: ("\(.series | ascii_upcase): \(.verdict): " + (
      if .verdict == "CLEAN" then "seven clean days, from \(.clean_since | when) to \(.until | when)"
      elif .verdict == "NOT YET" then "clean from \(.clean_since | when) to \(.until | when), \((.until - .clean_since) | hours) of 168 hours"
      else "the clean interval restarts at \(.clean_since | when)" end))}) | from_entries) as $verdicts
| {lines: $lines, verdicts: $verdicts,
   series: ($both | map({key: .series, value: (. + {output: ($lines + [$verdicts.role, $verdicts.session])})}) | from_entries)}
