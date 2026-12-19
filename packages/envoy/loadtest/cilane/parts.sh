#!/usr/bin/env bash
# The parts of surface.sh, one function each, part_<name>, which surface.sh's PARTS table names and
# runs in its order. A part reads the set file (SETFILE) and the globals common.sh and surface.sh
# set; the parts on hub a (PARTS' fourth column) run on one hub and one listener under test that
# surface.sh starts before the first of them (hub_a_start) and stops after the last.
# shellcheck disable=SC2154 # SET, SETFILE, LANE_KINDS and KINDS are surface.sh's

# c NAME RESULT DETAIL: check, its name prefixed with the set's.
c() { check "$SET-$1" "${@:2}"; }

# verify_answers NAME ANSWERS BODIES KINDS [MORE FLAGS]: cilanehub verify over the whole CI stream
# and the notification stream, judging KINDS, into $OUT/$SET-NAME-verify.json and its lines, printed
# and kept in $OUT/$SET-NAME-verify.txt.
verify_answers() {
  local name=$1 answers=$2 bodies=$3 kinds=$4
  shift 4
  "$BIN/hub" verify -dir "$H/cfg" -sent "$answers" -bodies "$bodies" -from-seq 1 -kinds "$kinds" \
    -out "$OUT/$SET-$name-verify.json" -lines "$OUT/$SET-$name-lines.jsonl" "$@" | tee "$OUT/$SET-$name-verify.txt"
}

# lane_kinds_json: the set's lane kinds as a JSON array.
lane_kinds_json() { jq -c '.surface.lane_kinds' "$SETFILE"; }

part_list() {
  log "==== list: envoy-infra topology list --json, head against base"
  local rc rcb want fs_head fs_base rise consumers
  "$BIN/envoy-infra-head" topology list --json > "$OUT/$SET-list-head.json"
  rc=$?
  "$BIN/envoy-infra-base" topology list --json > "$OUT/$SET-list-base.json"
  rcb=$?
  jq -c '.stores[] | select(.name == "ENVOY_CI_EVENTS")' "$OUT/$SET-list-head.json" "$OUT/$SET-list-base.json"
  want=$(jq '.surface.ci_events_max_bytes' "$SETFILE")
  rise=$(jq '.surface.file_store_rise' "$SETFILE")
  consumers=$(jq -c '.surface.ci_events_consumers' "$SETFILE")
  c list-ci-row-limit "$([ "$rc" = 0 ] && jq -e --argjson want "$want" --argjson consumers "$consumers" '.stores[] | select(.name == "ENVOY_CI_EVENTS") | .maxBytes == $want and (.consumers | sort) == ($consumers | sort) and .maxAge == "72h0m0s" and .replicas == 3' "$OUT/$SET-list-head.json" > /dev/null; echo $?)" "head lists ENVOY_CI_EVENTS at $want B, 72 h, 3 copies, with the durables $consumers"
  # Each list must have answered and given a whole number, or the difference is no reading.
  fs_head=$(jq -e '.fileStore | numbers' "$OUT/$SET-list-head.json" 2> /dev/null)
  fs_base=$(jq -e '.fileStore | numbers' "$OUT/$SET-list-base.json" 2> /dev/null)
  if [ "$rc" != 0 ] || [ "$rcb" != 0 ] || [ -z "$fs_head" ] || [ -z "$fs_base" ]; then
    c list-filestore-rise 1 "no fileStore reading: head list exit $rc fileStore '${fs_head}', base list exit $rcb fileStore '${fs_base}'"
  else
    c list-filestore-rise "$([ "$((fs_head - fs_base))" = "$rise" ]; echo $?)" "fileStore head $fs_head - base $fs_base = $((fs_head - fs_base)), want $rise"
  fi
}

# hub_a_start: the hub of the parts on hub a, its API and lane watch, and the listener under test
# started on it with ENVOY_CI_LANE=on (LNAME). It fails, having reported why, when either does not
# start.
hub_a_start() {
  if ! start_hub "${SET}a"; then
    c hub-a-setup 1 "the hub of the parts on hub a did not start"
    return 1
  fi
  "$BIN/hub" apiwatch -dir "$H/cfg" -out "$OUT/$SET-a-apiwatch.tsv" -lanes > "$OUT/$SET-a-apiwatch.log" 2>&1 &
  WATCH=$!
  sleep 2
  LNAME=${SET}a1
  if ! start_listener "$BIN/listener-head" "$LNAME" ENVOY_CI_LANE=on; then
    c listener-a-setup 1 "the listener under test did not open its webhooks on an empty hub"
    hub_a_stop
    return 1
  fi
  grep 'github ci lane' "$DATA/$LNAME-listener.log" | cut -c1-400
}

hub_a_stop() {
  "$BIN/hub" streams -dir "$H/cfg" | cut -c1-300
  [ -n "$LPID" ] && stop_listener "$LNAME"
  kill "$WATCH"
  wait "$WATCH" 2> /dev/null
  stop_hub
}

part_lane_on() {
  log "==== lane-on: the listener makes the stream and the durable on an empty hub"
  local want durable made missing=""
  want=$(jq '.surface.ci_events_max_bytes' "$SETFILE")
  c listener-made-stream "$(grep -q 'github ci lane: made stream ENVOY_CI_EVENTS as its topology row declares it' "$DATA/$LNAME-listener.log"; echo $?)"
  while read -r durable; do
    grep -qF "github ci lane: made consumer $durable on stream ENVOY_CI_EVENTS as its topology row declares it" "$DATA/$LNAME-listener.log" || missing+=" $durable"
  done < <(jq -r '.surface.ci_events_consumers[]' "$SETFILE")
  made=1
  [ -z "$missing" ] && made=0
  c listener-made-durable "$made" "made each of $(jq -c '.surface.ci_events_consumers' "$SETFILE") as its row declares it${missing:+; not made:$missing}"
  sleep 3
  natsc consumer info ENVOY_CI_EVENTS clickhouse-ci --json > "$OUT/$SET-a-clickhouse-ci.json"
  jq -c '.config' "$OUT/$SET-a-clickhouse-ci.json"
  c durable-settings "$(jq -e '(.config | .durable_name == "clickhouse-ci" and .ack_policy == "explicit" and .deliver_policy == "all" and .replay_policy == "instant" and .max_deliver == -1 and .max_ack_pending == 10000 and .ack_wait == 60000000000 and .filter_subject == "notifications.ci.>" and ((.num_replicas // 0) == 0) and ((.deliver_subject // "") == "")) and (1 + ((.cluster.replicas // []) | length)) == 3' "$OUT/$SET-a-clickhouse-ci.json" > /dev/null; echo $?)" "pull, explicit ack, deliver all, instant replay, max_deliver -1, max_ack_pending 10000, ack_wait 60s, filter notifications.ci.>, no replica count of its own, 3 copies (its stream's)"
  natsc stream info ENVOY_CI_EVENTS --json > "$OUT/$SET-a-ci-events.json"
  jq -c '.config' "$OUT/$SET-a-ci-events.json"
  c stream-settings "$(jq -e --argjson want "$want" '.config | .max_bytes == $want and .subjects == ["notifications.ci.>"] and .retention == "limits" and .discard == "old" and .storage == "file" and .num_replicas == 3 and .max_age == 259200000000000 and .duplicate_window == 120000000000' "$OUT/$SET-a-ci-events.json" > /dev/null; echo $?)" "ENVOY_CI_EVENTS at $want B, 72 h, discard old, file, R3, 2 min duplicates"
}

part_topology() {
  log "==== topology: envoy-infra topology check and apply on the hub the listener made the lane on"
  local rc rc2 seen clean first infos added
  topo "$BIN/envoy-infra-head" check > "$OUT/$SET-a-check1.txt" 2>&1
  rc=$?
  cut -c1-300 "$OUT/$SET-a-check1.txt"
  # A check that answered (exit 1, the rows nobody made reported missing) is the reading both
  # checks below stand on: a refused admission or an error exits 1 too, and names no row.
  seen=1
  [ "$rc" = 1 ] && grep -q ' is missing' "$OUT/$SET-a-check1.txt" && seen=0
  c topology-check-sees-missing-rows "$seen" "the control: the check reports the rows no one made yet as missing (exit $rc)"
  c topology-check-ci-row-clean "$([ "$seen" = 0 ] && ! grep -q 'ENVOY_CI_EVENTS' "$OUT/$SET-a-check1.txt"; echo $?)" "the check answered, and no difference it reports names ENVOY_CI_EVENTS or clickhouse-ci on the listener-made stream and durable"
  topo "$BIN/envoy-infra-head" apply > "$OUT/$SET-a-apply1.txt" 2>&1
  rc=$?
  cut -c1-300 "$OUT/$SET-a-apply1.txt"
  topo "$BIN/envoy-infra-head" check > "$OUT/$SET-a-check2.txt" 2>&1
  rc2=$?
  cut -c1-300 "$OUT/$SET-a-check2.txt"
  clean=1
  [ "$rc" = 0 ] && [ "$rc2" = 0 ] && clean=0
  c topology-apply-then-check-clean "$clean" "apply exit $rc, check exit $rc2"
  log "---- the listener started again on the stream and durable it and the topology made"
  # The CI stream's create, update and consumer-create calls the API watch has seen: the first
  # start's are the control that the watch sees them, and the second start must add none.
  first=$(ci_calls)
  infos=$(ci_infos)
  stop_listener "$LNAME"
  LNAME=${SET}a2
  if start_listener "$BIN/listener-head" "$LNAME" ENVOY_CI_LANE=on; then
    sleep 2
    added=$(($(ci_calls) - first))
    grep 'github ci lane' "$DATA/$LNAME-listener.log" | cut -c1-400
    # The watch is live through the restart: it is still running, and it saw the restarted
    # listener read the stream (CreateOnly always reads first).
    if [ "$first" -gt 0 ] && kill -0 "$WATCH" 2> /dev/null && [ "$(ci_infos)" -gt "$infos" ]; then
      c restart-no-create-no-difference "$([ "$added" = 0 ] && ! grep -qE 'github ci lane: made|the listener uses it as the hub holds it' "$DATA/$LNAME-listener.log"; echo $?)" "the restart sent $added create or update calls for ENVOY_CI_EVENTS (the first start $first), read the stream, and logged no make or difference"
    else
      c restart-no-create-no-difference UNKNOWN "the API watch saw no create at the first start or no stream read at the restart, so it cannot see a create at the restart"
    fi
  else
    c restart-no-create-no-difference 1 "the listener did not open its webhooks again"
  fi
}

ci_calls() { grep -cE '\$JS\.API\.(STREAM\.(CREATE|UPDATE)\.ENVOY_CI_EVENTS|CONSUMER\.(DURABLE\.)?CREATE\.ENVOY_CI_EVENTS)' "$OUT/$SET-a-apiwatch.tsv"; }
ci_infos() { grep -c '\$JS\.API\.STREAM\.INFO\.ENVOY_CI_EVENTS' "$OUT/$SET-a-apiwatch.tsv"; }

part_deliveries() {
  [ -n "$LPID" ] || {
    c deliveries-listener 1 "the listener under test is not running"
    return
  }
  log "==== deliveries: each body once, then each again as GitHub's redelivery"
  local v kind subject sent both first rows missing event action n result
  "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/bodies" -prefix first -out "$OUT/$SET-a-answers1.jsonl"
  "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/bodies" -prefix first -redelivery -out "$OUT/$SET-a-answers2.jsonl"
  cat "$OUT/$SET-a-answers1.jsonl" "$OUT/$SET-a-answers2.jsonl" > "$OUT/$SET-a-answers.jsonl"
  c every-delivery-200 "$(jq -e -s 'length > 0 and all(.status == 200)' "$OUT/$SET-a-answers.jsonl" > /dev/null; echo $?)" "$(jq -r -s 'map(.status)|group_by(.)|map("\(.[0])x\(length)")|join(" ")' "$OUT/$SET-a-answers.jsonl")"
  sleep 3
  verify_answers a "$OUT/$SET-a-answers.jsonl" "$DATA/bodies" "$KINDS" -notif-from-seq 1
  v=$OUT/$SET-a-verify.json
  for kind in "${LANE_KINDS[@]}"; do
    c "$kind-stored-once" "$(jq -r --arg k "$kind" '.kinds[$k].verdict // "UNKNOWN"' "$v")" "$(grep "^verify: $kind: " "$OUT/$SET-a-verify.txt")"
  done
  # Every lane kind passes, its envelopes the ones contracts.GithubCIEnvelope gives, and no message
  # on the lane is one no delivery sent.
  c ci-lane-envelopes "$(jq -e --argjson kinds "$(lane_kinds_json)" '. as $r | ($kinds | length) > 0 and all($kinds[]; $r.kinds[.].verdict == "PASS" and $r.kinds[.].envelope_mismatch == 0) and .stream.stored_id_not_sent == 0 and .stream.stored_id_not_a_delivery == 0' "$v" > /dev/null; echo $?)" "each lane delivery's message is the envelope contracts.GithubCIEnvelope gives it, and none is a stray: $(jq -c --argjson kinds "$(lane_kinds_json)" '{envelope_mismatch: [$kinds[] as $k | .kinds[$k].envelope_mismatch], stray: [.stream.stored_id_not_sent, .stream.stored_id_not_a_delivery]}' "$v")"
  for kind in "${LANE_KINDS[@]}"; do
    subject=$(jq -r --arg k "$kind" '.surface.lane_subjects[$k]' "$SETFILE")
    sent=$(jq -s --arg k "$kind" 'map(select(.event == $k)) | length' "$OUT/$SET-a-answers1.jsonl")
    c "ci-lane-$kind-subject" "$([ -s "$v" ] && jq -e -s --arg k "$kind" --arg s "$subject" --argjson n "$sent" 'map(select(.event == $k)) | length == $n and $n > 0 and all(.subject == $s and .msg_id == .source_event_id and .dedupe_key == "github." + .msg_id and .source == "github" and .payload_equals_body)' "$OUT/$SET-a-lines.jsonl" > /dev/null; echo $?)" "each of the $sent $kind deliveries on $subject, keyed by its GUID, dedupe key github.<GUID>, the body byte for byte"
  done
  c github-lane-as-given "$(jq -e --argjson kinds "$(lane_kinds_json)" '. as $r | ($kinds | length) > 0 and all($kinds[]; $r.kinds[.].github_lane == "PASS")' "$v" > /dev/null; echo $?)" "each delivery's ENVOY_NOTIFICATIONS messages are the envelopes GithubEnvelopes gives, once: $(grep -h ' github lane: ' "$OUT/$SET-a-verify.txt" | tr '\n' ';')"
  "$BIN/hub" notif -dir "$H/cfg" -bodies "$DATA/bodies" -answers "$OUT/$SET-a-answers1.jsonl" -out "$OUT/$SET-a-notif.jsonl" | tee "$OUT/$SET-a-notif.txt"
  c github-lane-payload-kinds "$(jq -e -s --argjson kinds "$(jq -c '.surface.github_lane_payload_kinds' "$SETFILE")" 'map(select(.msg_id|test("^github\\.")))|length > 0 and all(.envelope.payload|fromjson|.kind as $k | $kinds | index($k) != null)' "$OUT/$SET-a-notif.jsonl" > /dev/null; echo $?)" "$(jq -r -s 'map(.envelope.payload|fromjson|.kind)|unique|join(",")' "$OUT/$SET-a-notif.jsonl")"
  "$BIN/hub" order -watch "$OUT/$SET-a-apiwatch.tsv" -answers "$OUT/$SET-a-answers1.jsonl" | tee "$OUT/$SET-a-order.txt"
  both=$(jq '[.kinds[].github_lane_as_given] | add // 0' "$v")
  first=1
  [ "$both" -gt 0 ] && [ "$(total "$OUT/$SET-a-order.txt" both_lanes)" = "$both" ] && [ "$(total "$OUT/$SET-a-order.txt" github_first)" = "$both" ] && [ "$(total "$OUT/$SET-a-order.txt" problems)" = 0 ] && first=0
  c github-lane-first "$first" "the $both lane deliveries with GitHub-lane envelopes, in each attempt published there before the CI lane: $(grep '^order: TOTAL' "$OUT/$SET-a-order.txt")"
  metrics "$SET-a"
  grep envoy_webhook_ci_lane_total "$OUT/$SET-a-metrics.txt"
  read -r rows missing <<< "$(counter_missing "$OUT/$SET-a-answers1.jsonl" "$OUT/$SET-a-metrics.txt")"
  if [ "$rows" = 0 ]; then
    c counter-by-event UNKNOWN "no delivery of a lane kind was sent, so no counter could be read"
  else
    c counter-by-event "$([ -z "$missing" ]; echo $?)" "each of $rows lane events and actions counted stored once and duplicate once per delivery${missing:+; missing:$missing}"
  fi
}

# counter_missing ANSWERS METRICS: prints the count of lane events and actions among the first
# sends of ANSWERS, then each whose envoy_webhook_ci_lane_total line in METRICS is not the whole
# line "<series> n" for result stored and for result duplicate, n being its deliveries. A whole-line
# match: a count of 10 is not a count of 1.
counter_missing() {
  local rows=0 missing="" event action n result
  while read -r event action n; do
    rows=$((rows + 1))
    for result in stored duplicate; do
      grep -qxF "envoy_webhook_ci_lane_total{event=\"$event\",action=\"$action\",result=\"$result\"} $n" "$2" || missing+=" $event/$action/$result=$n"
    done
  done < <(jq -r -s --argjson kinds "$(lane_kinds_json)" 'map(select(.event as $e | $kinds | index($e) != null)) | group_by([.event, .action]) | map("\(.[0].event) \(.[0].action) \(length)") | .[]' "$1")
  echo "$rows$missing"
}

part_failed_publish() {
  [ -n "$LPID" ] || {
    c failed-publish-listener 1 "the listener under test is not running"
    return
  }
  log "==== failed-publish: the stream deleted under the running listener"
  local kind g
  kind=$(jq -r '.surface.fail_body | split("-") | first' "$SETFILE")
  natsc stream rm ENVOY_CI_EVENTS -f
  sleep 2
  "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/fail" -prefix fail -out "$OUT/$SET-a-fail1.jsonl"
  c failed-publish-non-2xx "$(jq -e -s 'length > 0 and all(.status >= 500)' "$OUT/$SET-a-fail1.jsonl" > /dev/null; echo $?)" "$(jq -r '.status' "$OUT/$SET-a-fail1.jsonl" | tr '\n' ' ')"
  # verify judges only deliveries answered 2xx, so the GitHub lane of one answered 5xx is notif's.
  "$BIN/hub" notif -dir "$H/cfg" -bodies "$DATA/fail" -answers "$OUT/$SET-a-fail1.jsonl" -out "$OUT/$SET-a-fail-notif1.jsonl" | tee "$OUT/$SET-a-fail-notif1.txt"
  c failed-publish-github-lane-stored "$(notif_clean "$OUT/$SET-a-fail-notif1.txt"; echo $?)" "the GitHub lane's envelopes are stored before the CI lane's failure"
  topo "$BIN/envoy-infra-head" apply > "$OUT/$SET-a-apply2.txt" 2>&1
  echo "apply exit $?"
  "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/fail" -prefix fail -redelivery -out "$OUT/$SET-a-fail2.jsonl"
  c redelivery-stored "$(jq -e -s 'length > 0 and all(.status == 200)' "$OUT/$SET-a-fail2.jsonl" > /dev/null; echo $?)" "$(jq -r '.status' "$OUT/$SET-a-fail2.jsonl" | tr '\n' ' ')"
  cat "$OUT/$SET-a-fail1.jsonl" "$OUT/$SET-a-fail2.jsonl" > "$OUT/$SET-a-fail.jsonl"
  sleep 2
  verify_answers fail "$OUT/$SET-a-fail.jsonl" "$DATA/fail" "$kind" -notif-from-seq 0
  c redelivery-once-on-lane "$(jq -e --arg k "$kind" '.kinds[$k].verdict == "PASS" and .kinds[$k].stored_once == 1 and .stream.stored_id_not_sent == 0 and .stream.stored_id_not_a_delivery == 0' "$OUT/$SET-fail-verify.json" > /dev/null; echo $?)" "$(grep "^verify: $kind: " "$OUT/$SET-fail-verify.txt")"
  "$BIN/hub" notif -dir "$H/cfg" -bodies "$DATA/fail" -answers "$OUT/$SET-a-fail.jsonl" -out "$OUT/$SET-a-fail-notif2.jsonl" | tee "$OUT/$SET-a-fail-notif2.txt"
  c redelivery-github-lane-one-copy "$(notif_clean "$OUT/$SET-a-fail-notif2.txt"; echo $?)"
  g=$(jq -r '.guid' "$OUT/$SET-a-fail1.jsonl")
  grep -F "$g" "$DATA/$LNAME-listener.log" | grep -v 'delivery identity' | cut -c1-400
}

# notif_clean FILE: notif's TOTAL line in FILE counts one delivery or more, each as given.
notif_clean() {
  local d
  d=$(total "$1" deliveries)
  [ "${d:-0}" -gt 0 ] && [ "$(total "$1" as_given)" = "$d" ] && [ "$(total "$1" problems)" = 0 ]
}

part_fresh_mode() {
  log "==== fresh-mode: clickhouse-ci is made by apply and reported missing by check"
  local rc rcl rcba base_limit before_limit
  natsc consumer rm ENVOY_CI_EVENTS clickhouse-ci -f
  natsc consumer rm ENVOY_CI_REVISIONS dispatch-ci-revisions -f
  ENVOY_CONSUMER_NAMES=fresh topo "$BIN/envoy-infra-head" check > "$OUT/$SET-a-fresh-check1.txt" 2>&1
  rc=$?
  cat "$OUT/$SET-a-fresh-check1.txt"
  c fresh-check-missing-is-difference "$([ "$rc" = 1 ] && grep -q 'consumer clickhouse-ci on stream ENVOY_CI_EVENTS is missing' "$OUT/$SET-a-fresh-check1.txt" && ! grep -q 'clickhouse-ci on stream ENVOY_CI_EVENTS is owed' "$OUT/$SET-a-fresh-check1.txt" && grep -q 'dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed' "$OUT/$SET-a-fresh-check1.txt"; echo $?)" "a missing clickhouse-ci is a difference; only dispatch-ci-revisions is owed"
  # A base that declares ENVOY_CI_EVENTS at a lower limit than the head made it stops its apply at
  # that stream (apply never lowers a byte limit) before it reaches the consumers, and the control
  # below would never run. So the stream is set to the base's own limit for the base's check and
  # apply, and back to the limit it had before after.
  base_limit=$("$BIN/envoy-infra-base" topology list --json 2> /dev/null | jq -e '.stores[] | select(.name == "ENVOY_CI_EVENTS") | .maxBytes | numbers' 2> /dev/null)
  if [ -n "$base_limit" ]; then
    before_limit=$("$BIN/hub" limit -dir "$H/cfg" -stream ENVOY_CI_EVENTS | jq -e '.max_bytes | numbers')
    "$BIN/hub" limit -dir "$H/cfg" -stream ENVOY_CI_EVENTS -set-max-bytes "$base_limit" | jq -c '{max_bytes}'
  fi
  ENVOY_CONSUMER_NAMES=fresh topo "$BIN/envoy-infra-base" check > "$OUT/$SET-a-fresh-check-base.txt" 2>&1
  echo "base fresh check exit $? (control)"
  ENVOY_CONSUMER_NAMES=fresh topo "$BIN/envoy-infra-base" apply > "$OUT/$SET-a-fresh-apply-base.txt" 2>&1
  rcba=$?
  echo "base fresh apply exit $rcba (control; ENVOY_CI_EVENTS at ${base_limit:-unchanged})"
  cut -c1-300 "$OUT/$SET-a-fresh-apply-base.txt"
  natsc consumer ls ENVOY_CI_EVENTS --names > "$OUT/$SET-a-after-base-apply.txt" 2>&1
  rcl=$?
  cat "$OUT/$SET-a-after-base-apply.txt"
  # The control ran only if the base's apply ran to its end and the consumer list answered.
  c control-base-fresh-apply-makes-none "$([ "$rcba" = 0 ] && [ "$rcl" = 0 ] && ! grep -q clickhouse-ci "$OUT/$SET-a-after-base-apply.txt"; echo $?)" "the base's fresh-mode apply (exit $rcba) makes no clickhouse-ci (consumer list exit $rcl)"
  [ -n "$base_limit" ] && [ -n "${before_limit:-}" ] && "$BIN/hub" limit -dir "$H/cfg" -stream ENVOY_CI_EVENTS -set-max-bytes "$before_limit" | jq -c '{max_bytes}'
  ENVOY_CONSUMER_NAMES=fresh topo "$BIN/envoy-infra-head" apply > "$OUT/$SET-a-fresh-apply.txt" 2>&1
  rc=$?
  natsc consumer info ENVOY_CI_EVENTS clickhouse-ci --json > "$OUT/$SET-a-fresh-clickhouse-ci.json"
  jq -c '.config' "$OUT/$SET-a-fresh-clickhouse-ci.json"
  natsc consumer ls ENVOY_CI_REVISIONS --names > "$OUT/$SET-a-fresh-revisions.txt" 2>&1
  rcl=$?
  c fresh-apply-makes-clickhouse-ci "$([ "$rc" = 0 ] && [ "$rcl" = 0 ] && jq -e '(.config | .durable_name == "clickhouse-ci" and .max_ack_pending == 10000 and .ack_wait == 60000000000 and .max_deliver == -1 and .filter_subject == "notifications.ci.>" and ((.num_replicas // 0) == 0)) and (1 + ((.cluster.replicas // []) | length)) == 3' "$OUT/$SET-a-fresh-clickhouse-ci.json" > /dev/null && ! grep -q dispatch-ci-revisions "$OUT/$SET-a-fresh-revisions.txt"; echo $?)" "made clickhouse-ci as declared, left dispatch-ci-revisions to Dispatch"
  ENVOY_CONSUMER_NAMES=fresh topo "$BIN/envoy-infra-head" check > "$OUT/$SET-a-fresh-check2.txt" 2>&1
  rc=$?
  cat "$OUT/$SET-a-fresh-check2.txt"
  c fresh-check-after-apply "$([ "$rc" = 0 ] && ! grep -q clickhouse-ci "$OUT/$SET-a-fresh-check2.txt"; echo $?)"
}

part_order_control() {
  log "==== order-control: the head's listener with its CI-lane publish moved before its GitHub lane"
  # The set's order_control names the edit: in file, the block taken out and put back after the
  # line after, each of which must occur exactly once. The mutant is built through go build's
  # -overlay from a copy, so the tree under test is never written.
  local file path before edited=1 built=1
  file=$(jq -r '.surface.order_control.file' "$SETFILE")
  path=$HEAD_ROOT/packages/envoy/$file
  before=$(sha256sum < "$path")
  python3 - "$path" "$SETFILE" "$DATA/order-mutant.go" "$DATA/order-overlay.json" << 'PY' && edited=0
import json, sys
path, edit, mutant, overlay = sys.argv[1], json.load(open(sys.argv[2]))["surface"]["order_control"], sys.argv[3], sys.argv[4]
block, after = edit["block"], edit["after"]
text = open(path).read()
assert text.count(block) == 1 and text.count(after) == 1, "the mutant's edit does not match once in " + path
open(mutant, "w").write(text.replace(block, "").replace(after, after + block))
json.dump({"Replace": {path: mutant}}, open(overlay, "w"))
print("mutant: the CI-lane publish moved before the GitHub lane in a copy of", path)
PY
  [ "$edited" = 0 ] && (cd "$HEAD_ROOT/packages/envoy" && go build -overlay "$DATA/order-overlay.json" -o "$BIN/listener-cifirst" ./cmd/listener) && built=0
  c control-tree-restored "$([ "$(sha256sum < "$path")" = "$before" ]; echo $?)" "$file is byte for byte what it was before the part"
  if [ "$built" != 0 ]; then
    c control-order-sees-ci-lane-first 1 "the mutant listener could not be made (edit exit $edited)"
    return
  fi
  if ! start_hub "${SET}b"; then
    c control-order-sees-ci-lane-first 1 "the hub of order-control did not start"
    return
  fi
  "$BIN/hub" apiwatch -dir "$H/cfg" -out "$OUT/$SET-b-apiwatch.tsv" -lanes > "$OUT/$SET-b-apiwatch.log" 2>&1 &
  WATCH=$!
  sleep 2
  if start_listener "$BIN/listener-cifirst" "${SET}b" ENVOY_CI_LANE=on; then
    "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/bodies" -prefix first -out "$OUT/$SET-b-answers1.jsonl"
    "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/bodies" -prefix first -redelivery -out "$OUT/$SET-b-answers2.jsonl"
    sleep 2
    "$BIN/hub" order -watch "$OUT/$SET-b-apiwatch.tsv" -answers "$OUT/$SET-b-answers1.jsonl" | tee "$OUT/$SET-b-order.txt"
    local both seen=1
    both=$(total "$OUT/$SET-b-order.txt" both_lanes)
    [ "${both:-0}" -gt 0 ] && [ "$(total "$OUT/$SET-b-order.txt" problems)" = "$both" ] && seen=0
    c control-order-sees-ci-lane-first "$seen" "the same check reports each lane delivery with GitHub-lane envelopes when the CI lane goes first: $(grep '^order: TOTAL' "$OUT/$SET-b-order.txt")"
    stop_listener "${SET}b"
  else
    c control-order-sees-ci-lane-first 1 "the mutant listener did not open its webhooks"
  fi
  kill "$WATCH"
  wait "$WATCH" 2> /dev/null
  stop_hub
}

part_base_control() {
  log "==== base-control: the base's listener ($(git -C "$BASE_ROOT" rev-parse --short HEAD)), ENVOY_CI_LANE=on, the same deliveries under the same GUIDs"
  local want got
  if ! start_hub "${SET}c"; then
    c base-c-setup 1 "the hub of base-control did not start"
    return
  fi
  if ! start_listener "$BIN/listener-base" "${SET}c" ENVOY_CI_LANE=on; then
    c base-c-setup 1 "the base's listener did not open its webhooks"
    stop_hub
    return
  fi
  grep 'github ci lane' "$DATA/${SET}c-listener.log" | cut -c1-400
  "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/bodies" -prefix first -out "$OUT/$SET-c-answers1.jsonl"
  "$BIN/hub" postset -url "$URL" -secret "$SECRET" -bodies "$DATA/bodies" -prefix first -redelivery -out "$OUT/$SET-c-answers2.jsonl"
  cat "$OUT/$SET-c-answers1.jsonl" "$OUT/$SET-c-answers2.jsonl" > "$OUT/$SET-c-answers.jsonl"
  sleep 3
  # Judging no kind, verify counts what the base stored on the lane, by kind.
  verify_answers c "$OUT/$SET-c-answers.jsonl" "$DATA/bodies" "" -notif-from-seq 0
  want=$(jq -c -s --argjson kinds "$(jq -c '.surface.base_lane_kinds' "$SETFILE")" 'map(select(.event as $e | $kinds | index($e) != null)) | group_by(.event) | map({(.[0].event): length}) | add // {}' "$OUT/$SET-c-answers1.jsonl")
  got=$(jq -c '.kinds | map_values(.msgs - .flood_msgs) | with_entries(select(.value > 0))' "$OUT/$SET-c-verify.json" 2> /dev/null)
  c control-base-stores-lane-kinds "$([ -n "$got" ] && [ "$(jq -S -c . <<< "$want")" = "$(jq -S -c . <<< "$got")" ] && [ "$want" != "{}" ]; echo $?)" "the base stores on the CI lane ${got:-nothing it could read}, want $want"
  "$BIN/hub" notif -dir "$H/cfg" -bodies "$DATA/bodies" -answers "$OUT/$SET-c-answers1.jsonl" -out "$OUT/$SET-c-notif.jsonl" | tee "$OUT/$SET-c-notif.txt"
  compare_against_head
  natsc consumer ls ENVOY_CI_EVENTS --names > "$OUT/$SET-c-consumers.txt" 2>&1
  cat "$OUT/$SET-c-consumers.txt"
  stop_listener "${SET}c"
  stop_hub
}

# compare_against_head: the base's GitHub-lane lines and answers against the head's, which only the
# part deliveries of this run can have written (surface.sh empties the set's own output directory
# first, own_outputs); without them both checks are UNKNOWN.
compare_against_head() {
  if [ -s "$OUT/$SET-a-notif.jsonl" ]; then
    c github-lane-unchanged-against-base "$(cmp -s "$OUT/$SET-a-notif.jsonl" "$OUT/$SET-c-notif.jsonl"; echo $?)" "$(wc -l < "$OUT/$SET-a-notif.jsonl") head and $(wc -l < "$OUT/$SET-c-notif.jsonl") base GitHub-lane messages, subject, message id and envelope (volatile fields left out)"
    diff "$OUT/$SET-a-notif.jsonl" "$OUT/$SET-c-notif.jsonl" | head -10 | cut -c1-400
    c answers-equal-against-base "$(cmp -s <(jq -c '{file,status,answer}' "$OUT/$SET-a-answers.jsonl") <(jq -c '{file,status,answer}' "$OUT/$SET-c-answers.jsonl"); echo $?)"
  else
    c github-lane-unchanged-against-base UNKNOWN "the part deliveries wrote no head lines in this run to compare with"
    c answers-equal-against-base UNKNOWN "the part deliveries wrote no head answers in this run to compare with"
  fi
}

# raise_updates FILE: the count of updates of ENVOY_CI_EVENTS the API watch file FILE holds.
raise_updates() { awk -F'\t' '$2 == "$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS"' "$1" | wc -l; }

# raise_limit_is FILE BYTES: whether the limit reading FILE (cilanehub limit) holds max_bytes BYTES
# and the 3-minute duplicate window part_raise set.
raise_limit_is() { jq -e --argjson want "$2" '.max_bytes == $want and .config.duplicate_window == 180000000000' "$1" > /dev/null; }

# raise_answered FILE EXIT: whether the envoy-infra topology check that wrote FILE and exited EXIT
# answered: exit 1 with a row this hub never holds reported missing. A refused admission or an
# error exits 1 too and names no row, so each check of the part stands on this reading.
raise_answered() { [ "$2" = 1 ] && grep -q 'stream ENVOY_CI_REVISIONS is missing' "$1"; }

# raise_violations HUB SUBJECT: the count of publishes to SUBJECT the servers of hub HUB refused,
# from their logs (nats-server 2.15.4 logs each as Publish Violation - Subject "<subject>").
raise_violations() { cat "$OUT/$1"-nats-*.log 2> /dev/null | grep -cF "Publish Violation - Subject \"$2\""; }

# part_raise: ENVOY_CI_EVENTS made by the base's listener at the base row's byte limit, with a
# duplicate window of 3 minutes, which no row declares, set on it; the head's listener started on
# it raises the limit to the head's row with one update that changes max_bytes alone, so the
# 3-minute window stays; the base's listener started again sends no update and logs the
# difference; and the head's envoy-infra topology check names nothing of the stream but that
# window. Then its control (raise_control).
part_raise() {
  local base_mb head_mb updates_before_head updates_after_head updates_after_base rc
  base_mb=$(jq '.surface.raise.base_max_bytes' "$SETFILE")
  head_mb=$(jq '.surface.raise.head_max_bytes' "$SETFILE")
  log "==== raise: ENVOY_CI_EVENTS made by the base's listener at $base_mb B, then the head's listener started on it (row $head_mb B)"
  if ! start_hub "${SET}r"; then
    c raise-setup 1 "the hub of raise did not start"
    return
  fi
  "$BIN/hub" apiwatch -dir "$H/cfg" -out "$OUT/$SET-r-apiwatch.tsv" > "$OUT/$SET-r-apiwatch.log" 2>&1 &
  WATCH=$!
  sleep 2
  if ! start_listener "$BIN/listener-base" "${SET}r1" ENVOY_CI_LANE=on; then
    c raise-base-makes-its-limit 1 "the base's listener did not open its webhooks on an empty hub"
  else
    stop_listener "${SET}r1"
    natsc stream edit ENVOY_CI_EVENTS --dupe-window 3m -f > "$OUT/$SET-r-edit.txt" 2>&1
    "$BIN/hub" limit -dir "$H/cfg" > "$OUT/$SET-r-before.json"
    jq -c . "$OUT/$SET-r-before.json"
    c raise-base-makes-its-limit "$(raise_limit_is "$OUT/$SET-r-before.json" "$base_mb"; echo $?)" "the base's listener made ENVOY_CI_EVENTS at $(jq .max_bytes "$OUT/$SET-r-before.json") B, want $base_mb, and the window set to 3 minutes"
    topo "$BIN/envoy-infra-head" check > "$OUT/$SET-r-check0.txt" 2>&1
    rc=$?
    cut -c1-300 "$OUT/$SET-r-check0.txt"
    c raise-check-sees-the-held-limit "$(raise_answered "$OUT/$SET-r-check0.txt" "$rc" && grep -qF "stream ENVOY_CI_EVENTS: max_bytes is $base_mb, declared $head_mb" "$OUT/$SET-r-check0.txt"; echo $?)" "the control: the head's envoy-infra topology check answered and names the held limit before the raise (exit $rc)"
    updates_before_head=$(raise_updates "$OUT/$SET-r-apiwatch.tsv")
    if ! start_listener "$BIN/listener-head" "${SET}r2" ENVOY_CI_LANE=on; then
      c raise-head-raises-to-its-row 1 "the head's listener did not open its webhooks on the held stream"
    else
      sleep 2
      updates_after_head=$(raise_updates "$OUT/$SET-r-apiwatch.tsv")
      "$BIN/hub" limit -dir "$H/cfg" > "$OUT/$SET-r-after.json"
      grep 'github ci lane' "$DATA/${SET}r2-listener.log" | cut -c1-400
      c raise-head-raises-to-its-row "$(raise_limit_is "$OUT/$SET-r-after.json" "$head_mb"; echo $?)" "ENVOY_CI_EVENTS at $(jq .max_bytes "$OUT/$SET-r-after.json") B with a duplicate window of $(jq .config.duplicate_window "$OUT/$SET-r-after.json") ns after the head's start, want $head_mb and the 3 minutes set"
      c raise-one-update "$([ "$((updates_after_head - updates_before_head))" = 1 ]; echo $?)" "$((updates_after_head - updates_before_head)) updates of ENVOY_CI_EVENTS on the API watch during the head's start (the window's edit before it: $updates_before_head), want 1"
      if [ -s "$OUT/$SET-r-before.json" ] && [ -s "$OUT/$SET-r-after.json" ]; then
        diff <(jq -S '.config | del(.max_bytes)' "$OUT/$SET-r-before.json") <(jq -S '.config | del(.max_bytes)' "$OUT/$SET-r-after.json") | head -20
        c raise-changes-max-bytes-alone "$(cmp -s <(jq -S '.config | del(.max_bytes)' "$OUT/$SET-r-before.json") <(jq -S '.config | del(.max_bytes)' "$OUT/$SET-r-after.json"); echo $?)" "the hub's configuration before and after the raise, max_bytes left out; the 3-minute window would differ had the raise sent the row's"
      else
        c raise-changes-max-bytes-alone UNKNOWN "a limit reading is empty"
      fi
      c raise-head-logs-the-raise "$(grep -F "$(jq -r '.surface.raise.head_log' "$SETFILE")" "$DATA/${SET}r2-listener.log" | grep -q '"level":"INFO"'; echo $?)"
      c raise-head-logs-no-limit-difference "$(! grep -q 'stream ENVOY_CI_EVENTS: max_bytes is' "$DATA/${SET}r2-listener.log"; echo $?)"
      stop_listener "${SET}r2"
      log "---- the base's listener started again on the raised stream"
      if ! start_listener "$BIN/listener-base" "${SET}r3" ENVOY_CI_LANE=on; then
        c raise-older-row-sends-no-update 1 "the base's listener did not open its webhooks on the raised stream"
      else
        sleep 2
        updates_after_base=$(raise_updates "$OUT/$SET-r-apiwatch.tsv")
        "$BIN/hub" limit -dir "$H/cfg" > "$OUT/$SET-r-older.json"
        grep 'github ci lane' "$DATA/${SET}r3-listener.log" | cut -c1-400
        if [ "$updates_after_head" -gt "$updates_before_head" ]; then
          c raise-older-row-sends-no-update "$([ "$updates_after_base" = "$updates_after_head" ]; echo $?)" "$((updates_after_base - updates_after_head)) updates of ENVOY_CI_EVENTS during the base's start, want 0"
        else
          c raise-older-row-sends-no-update UNKNOWN "the API watch saw no update at the head's start, so it cannot see one now"
        fi
        c raise-older-row-keeps-the-raise "$(raise_limit_is "$OUT/$SET-r-older.json" "$head_mb"; echo $?)" "ENVOY_CI_EVENTS at $(jq .max_bytes "$OUT/$SET-r-older.json") B with a duplicate window of $(jq .config.duplicate_window "$OUT/$SET-r-older.json") ns, want $head_mb and the 3 minutes set"
        c raise-older-row-logs-the-difference "$(grep -qF "$(jq -r '.surface.raise.base_log' "$SETFILE")" "$DATA/${SET}r3-listener.log"; echo $?)"
        stop_listener "${SET}r3"
      fi
      topo "$BIN/envoy-infra-head" check > "$OUT/$SET-r-check1.txt" 2>&1
      rc=$?
      cut -c1-300 "$OUT/$SET-r-check1.txt"
      c raise-check-ci-row-clean "$(raise_answered "$OUT/$SET-r-check1.txt" "$rc" && grep -qF 'stream ENVOY_CI_EVENTS: duplicate_window is 3m0s, declared 2m0s' "$OUT/$SET-r-check1.txt" && ! grep 'ENVOY_CI_EVENTS' "$OUT/$SET-r-check1.txt" | grep -qvF 'duplicate_window is 3m0s, declared 2m0s'; echo $?)" "the head's envoy-infra topology check answered (exit $rc), names the 3-minute window it can see and no other difference of ENVOY_CI_EVENTS or its durables"
    fi
  fi
  kill "$WATCH" 2> /dev/null
  wait "$WATCH" 2> /dev/null
  stop_hub
  raise_control "$base_mb"
}

# raise_control BASE_MB: part_raise's control. The head's listener on a hub whose callout grants
# the base's natsgrant (build_all's hub-base) ends its start at the refused read of dispatch-ci,
# sends no update, and leaves ENVOY_CI_EVENTS at BASE_MB, the base's listener's limit.
raise_control() {
  local base_mb=$1 ne nv refused
  log "==== raise control: the head's listener under the base's grant (hub-base's callout)"
  if ! HUB_CALLOUT=$BIN/hub-base start_hub "${SET}e"; then
    c raise-control-setup 1 "the hub of the raise control did not start"
    return
  fi
  "$BIN/hub" apiwatch -dir "$H/cfg" -out "$OUT/$SET-e-apiwatch.tsv" > "$OUT/$SET-e-apiwatch.log" 2>&1 &
  WATCH=$!
  sleep 2
  if ! start_listener "$BIN/listener-base" "${SET}e1" ENVOY_CI_LANE=on; then
    c raise-control-setup 1 "the base's listener did not open its webhooks under the base's grant"
  else
    stop_listener "${SET}e1"
    if start_listener "$BIN/listener-head" "${SET}e2" ENVOY_CI_LANE=on; then
      c raise-control-start-ends-naming-dispatch-ci 1 "the head's listener opened its webhooks under the base's grant"
      stop_listener "${SET}e2"
    else
      refused=$(grep '"level":"ERROR"' "$DATA/${SET}e2-listener.log" | grep -F 'ENVOY_CI_LANE=on: the CI events stream cannot be read or made: read consumer dispatch-ci on stream ENVOY_CI_EVENTS' | cut -c1-600)
      echo "$refused"
      c raise-control-start-ends-naming-dispatch-ci "$([ -n "$refused" ]; echo $?)" "the start ended at ERROR naming the refused read of dispatch-ci"
    fi
    "$BIN/hub" limit -dir "$H/cfg" > "$OUT/$SET-e-after.json"
    ne=$(raise_updates "$OUT/$SET-e-apiwatch.tsv")
    # The servers drop a refused publish before any subscriber sees it, so the watch alone cannot
    # see an update the grant refused: the servers' logs can, and their refused read of dispatch-ci
    # is the control that they log what they refuse.
    if [ "$(raise_violations "${SET}e" '$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.dispatch-ci')" -gt 0 ]; then
      nv=$(raise_violations "${SET}e" '$JS.API.STREAM.UPDATE.ENVOY_CI_EVENTS')
      c raise-control-sends-no-update "$([ "$ne" = 0 ] && [ "$nv" = 0 ]; echo $?)" "$ne updates on the API watch and $nv refused by the servers, want 0 and 0"
    else
      c raise-control-sends-no-update UNKNOWN "the servers' logs hold no refused read of dispatch-ci, so they cannot show a refused update either"
    fi
    c raise-control-limit-stays "$(jq -e --argjson want "$base_mb" '.max_bytes == $want' "$OUT/$SET-e-after.json" > /dev/null; echo $?)" "ENVOY_CI_EVENTS at $(jq .max_bytes "$OUT/$SET-e-after.json") B, want the held $base_mb"
  fi
  kill "$WATCH" 2> /dev/null
  wait "$WATCH" 2> /dev/null
  stop_hub
}
