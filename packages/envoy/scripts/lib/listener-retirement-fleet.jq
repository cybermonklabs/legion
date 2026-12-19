# packages/envoy/scripts/lib/listener-retirement-fleet.jq
#
# The fleet listener-retirement-reader.test.sh's fakes answer from: one JSON object, $fleet, of the
# processes a case runs, each {instance, ns, pod, container, machine, start, end (null while it
# runs), final (whether its stop wrote the collector's last line), role (whether it logs INFRA-8588's
# role counts line), role_final (false when its stop's role counts line carries no final), vm,
# logged (false when a VM listener's lines do not reach Cloud Logging), build, conn, drop (the
# minute lines it lost), uses ([{at, series, labels, n}], what each counter or gauge rose or moved
# by, and when)}. The fakes take every line, page and connection from it at the time each is asked,
# so a case is the fleet and the clock alone.
#
# The collector's text is written as cmd/listener's metrics.Registry.Text writes its four families
# (legacy_subjects_log.go), and its stop's line carries final (true) as startLegacySubjectsLog
# writes it; the role counts text and lines as INFRA-8588 plan v20 sets them (its `## Measurement
# contract`, and its shutdown line's final (true)): test-authored vectors from INFRA-8588 plan v20,
# which the second of INFRA-8588 and INFRA-8590 to merge replaces with captured lines.

def value($p; $series; $labels; $t): [$p.uses[]? | select(.series == $series and (.labels // {}) == $labels and .at <= $t) | .n] | add // 0;
def label_text: if length == 0 then "" else "{" + (to_entries | map("\(.key)=\"\(.value)\"") | join(",")) + "}" end;
def label_sets($p; $series; $defaults): ($defaults + [$p.uses[]? | select(.series == $series) | (.labels // {})]) | unique;
def family($p; $series; $type; $help; $defaults; $t):
  "# HELP \($series) \($help)\n# TYPE \($series) \($type)\n"
  + ([label_sets($p; $series; $defaults)[] as $l | value($p; $series; $l; $t) as $v
      | select($type == "gauge" or $v > 0) | "\($series)\($l | label_text) \($v)\n"] | join(""));
def start_text($p): "# HELP envoy_listener_start_time_seconds When this listener process started\n# TYPE envoy_listener_start_time_seconds gauge\nenvoy_listener_start_time_seconds{machine=\"\($p.machine)\"} \($p.start)\n";

def collector_text($p; $t):
  family($p; "envoy_listener_legacy_subjects_total"; "counter"; "Names a caller gave in their old form"; []; $t)
  + family($p; "envoy_listener_requests_total"; "counter"; "Requests /v1 admitted"; []; $t)
  + family($p; "envoy_listener_relay_sockets"; "gauge"; "Relay sockets this replica holds open"; [{}]; $t)
  + start_text($p);

def role_families($p; $t):
  family($p; "envoy_role_lane_arrivals"; "gauge"; "Messages the role lane's core subscription handed the listener"; [{family: "other"}, {family: "role"}]; $t)
  + family($p; "envoy_role_publish_attempts"; "gauge"; "Bus publish attempts on a role or take-over subject"; [{family: "role"}, {family: "takeover"}]; $t)
  + family($p; "envoy_role_exception_publish_attempts"; "gauge"; "Bus publish attempts on a role exception subject"; [{}]; $t)
  + family($p; "envoy_role_takeover_reads"; "gauge"; "Stored take-over or hand-over messages read"; [{}]; $t);
def role_text($p; $t): role_families($p; $t) + start_text($p);

# metrics_page($p; $t): the /metrics page of a VM listener, each family once, the start gauge among
# them.
def metrics_page($p; $t): collector_text($p; $t) + (if $p.role != false then role_families($p; $t) else "" end);

def iso($t): $t | todate;

# The process's line times: its first a few seconds after its start, then every minute, until its
# end, and the last line its stop writes at its end when final.
def line_times($p; $to):
  ([$p.end // $to, $to] | min) as $last
  | ([range($p.start + ($p.first_delay // 5); $last + 1; 60)] + (if $p.end != null and $p.final != false and $p.end <= $to then [$p.end] else [] end))
  | map(select(. as $t | ($p.drop // []) | index($t) | not))
  | unique;
def stop_line($p; $t): $p.end != null and $p.final != false and $t == $p.end;

def entry($template; $p; $msg; $t; $text):
  $template
  | if .resource.type == "k8s_container" then
      .resource.labels.namespace_name = $p.ns | .resource.labels.pod_name = $p.pod | .resource.labels.container_name = $p.container
    else . end
  | .jsonPayload = (.jsonPayload | .msg = $msg | .at = $t | .metrics = $text | .instance = $p.instance | .machine_id = $p.machine
      | .time = iso($t) | .ts = iso($t))
  | .timestamp = iso($t) | .receiveTimestamp = iso($t);

def process_lines($template; $from; $to):
  . as $p | line_times($p; $to)[] | select(. >= $from) as $t
  | (entry($template; $p; "listener legacy subjects"; $t; collector_text($p; $t))
      | if stop_line($p; $t) then .jsonPayload.final = true else . end),
    (if $p.role != false then
      entry($template; $p; "listener role retirement counts"; $t; role_text($p; $t))
      | if stop_line($p; $t) and $p.role_final != false then .jsonPayload.final = true else . end
     else empty end);

# lines($template; $from; $to): every line of every process of the fleet (.) the cluster runs
# between $from and $to.
def lines($template; $from; $to):
  [.processes[] | select(.vm | not) | process_lines($template; $from; $to)] | sort_by(.timestamp);

# vm_lines($template; $from; $to; $names): every line Cloud Logging keeps of the fleet's VM
# listeners named $names, between $from and $to.
def vm_lines($template; $from; $to; $names):
  [.processes[] | select(.vm and .logged != false and (.instance as $i | $names | index($i) != null)) | process_lines($template; $from; $to)]
  | sort_by(.timestamp);

def current($now): select(.start <= $now and (.end == null or .end > $now));
