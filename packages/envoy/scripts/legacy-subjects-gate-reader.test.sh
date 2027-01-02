#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

usage() {
  echo "legacy-subjects-gate-reader.test.sh: $1" >&2
  echo "usage: legacy-subjects-gate-reader.test.sh <lib/legacy-subjects-gate-publishers.jq> <authorization-*.golden>..." >&2
  echo "  runs auth_conf, the legacy-subjects gate's reader of a hub's auth.conf, on each golden of infra/core's render and on goldens changed in one line" >&2
  exit 2
}

[ "$#" -ge 2 ] || usage "it takes the reader and the goldens"
reader=$1
shift
if [ "$(basename -- "$reader")" != legacy-subjects-gate-publishers.jq ] || [ ! -f "$reader" ]; then
  usage "$reader is not the reader legacy-subjects-gate-publishers.jq"
fi
lib=$(dirname -- "$reader")
. "$lib/hub-file.sh"

rows=(
  authorization-callout-before-timeout.golden
  authorization-callout-private-before-timeout.golden
  authorization-callout-private.golden
  authorization-callout.golden
  authorization-containment.golden
  authorization-first-hold-private.golden
  authorization-first-hold.golden
  authorization-login-level-0.golden
  authorization-login-level-1.golden
  authorization-login-level-2.golden
  authorization-login-level-3.golden
  authorization-login-level-4.golden
  authorization-login-level-5.golden
  authorization-login-level-6.golden
  authorization-login-level-6-judge.golden
  authorization-login-level-7.golden
  authorization-login-level-8.golden
  authorization-login-level-8-judge.golden
  authorization-login-level-9.golden
  authorization-login-level-9-judge.golden
  authorization-login-level-none.golden
  authorization-login-level-none-judge.golden
  authorization-login-level-none-queued.golden
  authorization-no-callout-before-timeout.golden
)
declare -A goldens=()
for path; do
  [ -f "$path" ] || usage "$path is no file"
  goldens[$(basename -- "$path")]=$path
done
given=$(printf '%s\n' "${!goldens[@]}" | LC_ALL=C sort)
wanted=$(printf '%s\n' "${rows[@]}" | LC_ALL=C sort)
[ "$given" = "$wanted" ] || usage "the goldens given are not those this test has rows for: given
$given
rows
$wanted"

failed=0
check() {
  if [ "$2" = "$3" ]; then
    echo "PASS: $1"
  else
    printf 'FAIL: %s\n  want: %s\n  got:  %s\n' "$1" "$2" "$3"
    failed=1
  fi
}

auth_conf() {
  local status=0
  jq -c -Rs -L "$lib" 'include "legacy-subjects-gate-publishers"; auth_conf' || status=$?
  [ "$status" = 0 ] || echo "jq exited $status"
}

reading() {
  local out
  out=$(auth_conf)
  jq -c 'if .error then . else {callout, users: [.users[].name]} end' <<<"$out" 2>/dev/null || echo "$out"
}

publishers() {
  local out
  out=$(auth_conf)
  jq -c 'if .error then . else {callout, users: [.users[] | {name, nkey, publish: .permissions.publish}]} end' <<<"$out" 2>/dev/null || echo "$out"
}

leveled() {
  local golden=$1 level=$2 queue=envoy-auth
  [ "$level" = 0 ] || queue=envoy-auth-$level
  PLAIN='{"allow": ["$SYS.REQ.USER.AUTH"]}' QUEUED="{\"allow\": [\"\$SYS.REQ.USER.AUTH $queue\"]}" \
    NAMED=", \"envoy-login-level-$level\"]" METADATA="server_metadata: {\"envoy-login-level\": \"$level\"}" awk '
    (at = index($0, ENVIRON["PLAIN"])) {
      $0 = substr($0, 1, at - 1) ENVIRON["QUEUED"] substr($0, at + length(ENVIRON["PLAIN"])); entries++
    }
    /^    auth_users: \[.*\]$/ { $0 = substr($0, 1, length($0) - 1) ENVIRON["NAMED"]; names++ }
    { print }
    END { print ENVIRON["METADATA"]; exit !(entries == 1 && names == 1) }' "${goldens[$golden]}" ||
    { echo "legacy-subjects-gate-reader.test.sh: $golden holds the login user's entry and auth_users not once each" >&2; exit 1; }
}

refused_at() {
  jq -nc --argjson line "$1" --arg text "$2" --arg why "$3" '{error: {line: $line, text: $text, why: $why}}'
}

varied() {
  local golden=$1 from=$2
  shift 2
  FROM=$from TO=$(printf '%s\n' "$@") awk '
    $0 == ENVIRON["FROM"] { print ENVIRON["TO"]; n++; next }
    { print }
    END { exit n != 1 }' "${goldens[$golden]}" ||
    { echo "legacy-subjects-gate-reader.test.sh: $golden holds the line '$from' not once" >&2; exit 1; }
}

public='{"callout":true,"users":["example-hub","example-dispatch","example-daemon","example-sessions","example-auth"]}'
private='{"callout":true,"users":["example-auth"]}'
layout='{"error":{"line":3,"text":"accounts {","why":"comes before its authorization block"}}'

echo "case: the renders before the timeout line read as they read at the base"
check "authorization-no-callout-before-timeout.golden reads its four users and no callout" \
  '{"callout":false,"users":["example-hub","example-dispatch","example-daemon","example-sessions"]}' \
  "$(reading <"${goldens[authorization-no-callout-before-timeout.golden]}")"
check "authorization-callout-before-timeout.golden reads its five users and a callout" \
  "$public" "$(reading <"${goldens[authorization-callout-before-timeout.golden]}")"

echo "case: a callout render with its timeout line reads with callout: true"
check "authorization-callout.golden reads its five users and a callout" \
  "$public" "$(reading <"${goldens[authorization-callout.golden]}")"
check "authorization-callout.golden reads as authorization-callout-before-timeout.golden does" \
  "$(auth_conf <"${goldens[authorization-callout-before-timeout.golden]}")" \
  "$(auth_conf <"${goldens[authorization-callout.golden]}")"

echo "case: a private-projects callout render with its server_tags line reads with callout: true"
check "authorization-callout-private-before-timeout.golden reads its one user and a callout" \
  "$private" "$(reading <"${goldens[authorization-callout-private-before-timeout.golden]}")"
check "authorization-callout-private.golden reads its one user and a callout" \
  "$private" "$(reading <"${goldens[authorization-callout-private.golden]}")"
check "authorization-callout-private.golden reads as authorization-callout-private-before-timeout.golden does" \
  "$(auth_conf <"${goldens[authorization-callout-private-before-timeout.golden]}")" \
  "$(auth_conf <"${goldens[authorization-callout-private.golden]}")"

echo "case: a layout render, which opens with accounts {, is refused as at the base"
for golden in authorization-containment.golden authorization-first-hold.golden authorization-first-hold-private.golden; do
  check "$golden is refused at its accounts block" "$layout" "$(reading <"${goldens[$golden]}")"
  check "$golden with an envoy-file entry is refused at the same line" "$layout" "$({
    cat "${goldens[$golden]}"
    echo 'server_metadata: {"envoy-file": "example-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}'
  } | reading)"
done

echo "case: a callout render with another line in the timeout line's place is refused there"
check "authorization-callout.golden with timeout: 3 is refused at line 21" \
  '{"error":{"line":21,"text":"  timeout: 3","why":"follows its auth_callout block"}}' \
  "$(varied authorization-callout.golden '  timeout: 2' '  timeout: 3' | reading)"
check "authorization-callout.golden with write_deadline: \"10s\" is refused at line 21" \
  '{"error":{"line":21,"text":"  write_deadline: \"10s\"","why":"follows its auth_callout block"}}' \
  "$(varied authorization-callout.golden '  timeout: 2' '  write_deadline: "10s"' | reading)"
check "authorization-callout.golden with its timeout line twice is refused at line 22" \
  '{"error":{"line":22,"text":"  timeout: 2","why":"follows its authorization timeout"}}' \
  "$(varied authorization-callout.golden '  timeout: 2' '  timeout: 2' '  timeout: 2' | reading)"

echo "case: a render without a callout block is refused at a timeout line"
check "authorization-no-callout-before-timeout.golden with timeout: 2 after its users is refused at line 14" \
  '{"error":{"line":14,"text":"  timeout: 2","why":"follows its users list"}}' \
  "$(varied authorization-no-callout-before-timeout.golden '  ]' '  ]' '  timeout: 2' | reading)"

echo "case: a private-projects callout render whose server_tags line names another tag or list is refused there"
check "authorization-callout-private.golden tagged envoy-layout-first-hold is refused at line 19" \
  '{"error":{"line":19,"text":"server_tags: [\"envoy-layout-first-hold\"]","why":"follows its authorization block"}}' \
  "$(varied authorization-callout-private.golden 'server_tags: ["envoy-private-projects"]' \
    'server_tags: ["envoy-layout-first-hold"]' | reading)"
check "authorization-callout-private.golden tagged with a list of two is refused at line 19" \
  '{"error":{"line":19,"text":"server_tags: [\"envoy-private-projects\", \"envoy-layout-first-hold\"]","why":"follows its authorization block"}}' \
  "$(varied authorization-callout-private.golden 'server_tags: ["envoy-private-projects"]' \
    'server_tags: ["envoy-private-projects", "envoy-layout-first-hold"]' | reading)"

echo "case: a callout render with a login level names the publishers it names without one"
check "authorization-login-level-none.golden reads its three users and a callout" \
  '{"callout":true,"users":["example-host","example-dispatch","example-auth"]}' \
  "$(reading <"${goldens[authorization-login-level-none.golden]}")"
check "authorization-login-level-none-queued.golden names the publishers of authorization-login-level-none.golden" \
  "$(publishers <"${goldens[authorization-login-level-none.golden]}")" \
  "$(publishers <"${goldens[authorization-login-level-none-queued.golden]}")"
for level in none 6 8 9; do
  check "authorization-login-level-$level-judge.golden names the publishers of authorization-login-level-$level.golden" \
    "$(publishers <"${goldens[authorization-login-level-$level.golden]}")" \
    "$(publishers <"${goldens[authorization-login-level-$level-judge.golden]}")"
done
for level in 0 1 2 3 4 5 6 7 8 9; do
  check "authorization-login-level-$level.golden is authorization-login-level-none.golden with the marks of level $level" \
    "$(cat -- "${goldens[authorization-login-level-$level.golden]}")" \
    "$(leveled authorization-login-level-none.golden "$level")"
  check "authorization-login-level-$level.golden names the publishers of authorization-login-level-none.golden" \
    "$(publishers <"${goldens[authorization-login-level-none.golden]}")" \
    "$(publishers <"${goldens[authorization-login-level-$level.golden]}")"
  for golden in authorization-callout.golden authorization-callout-before-timeout.golden \
    authorization-callout-private.golden authorization-callout-private-before-timeout.golden; do
    check "$golden at level $level names the publishers it names without a level" \
      "$(publishers <"${goldens[$golden]}")" "$(leveled "$golden" "$level" | publishers)"
  done
  for golden in authorization-containment.golden authorization-first-hold.golden authorization-first-hold-private.golden; do
    check "$golden at level $level is refused at its accounts block" "$layout" "$(leveled "$golden" "$level" | reading)"
  done
done

echo "case: a render whose auth_users holds anything but its users' keys, one level's name and the judge's is refused there"
keys='"UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ", "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"'
users_line="    auth_users: [$keys, \"envoy-login-level-1\"]"
while IFS= read -r changed; do
  check "authorization-login-level-1.golden with $changed is refused at line 14" \
    "$(refused_at 14 "    auth_users: [$changed]" "is no line of its auth_callout block")" \
    "$(varied authorization-login-level-1.golden "$users_line" "    auth_users: [$changed]" | reading)"
done <<EOF
$keys, "example-login"
$keys, "envoy-login-level-1", "example-login"
$keys, "envoy-login-level-0", "envoy-login-level-1"
$keys, "envoy-login-level-1", "envoy-login-level-1"
"envoy-login-level-1", $keys
$keys, "envoy-login-level-01"
$keys, "envoy-login-level-"
$keys, "envoy-login-level-x"
$keys, envoy-login-level-1
$keys, "envoy-login-level-9223372036854775808"
$keys, "envoy-login-level-1", "envoy-login-judge", "envoy-login-judge"
$keys, "envoy-login-judge", "envoy-login-level-1"
$keys, "envoy-login-level-1", "envoy-login-judge-1"
$keys, "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV", "envoy-login-level-1"
EOF

echo "case: a ConfigMap's name holds the hash of its file without the file's own entry, as infra/hubfile gives it"
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
own_text='server_metadata: {"envoy-login-level": "1"}'
echo "$own_text" >"$work/auth.conf"
own=example-nats-config-c4b0bd5314c975eec30478c1bcade516fafcf57d3a02c44ad460185fc3b1aa96
check "one file has the name that infra/hubfile gives it" "$own" "$(hub_file_name example-nats "$work/auth.conf")"
own_json=$(jq -Rs . <"$work/auth.conf")
named() {
  cat >"$work/auth.conf"
  hub_file_name example-nats "$work/auth.conf"
}
entry='"envoy-file": "example-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"'
check "the entry after its level changes no name" "$own" "$(named <<<"${own_text%\}}, $entry}")"
check "the entry before its level changes no name" "$own" "$(named <<<"server_metadata: {$entry, ${own_text#*\{}")"
check "another level has another name" different "$([ "$(named <<<"${own_text/1/2}")" = "$own" ] || echo different)"
for golden in authorization-first-hold.golden authorization-login-level-1.golden; do
  want="example-nats-config-$(sha256sum <"${goldens[$golden]}" | cut -d' ' -f1)"
  check "$golden without an entry is named by the hash of all of it" "$want" "$(named <"${goldens[$golden]}")"
done
check "a line of the entry alone changes no name" \
  "example-nats-config-$(sha256sum <"${goldens[authorization-first-hold.golden]}" | cut -d' ' -f1)" \
  "$({ cat "${goldens[authorization-first-hold.golden]}"; echo "server_metadata: {$entry}"; } | named)"

mkdir "$work/configmaps"
configmap() { jq -n "$2" >"$work/configmaps/$1.json"; }
kubectl_double() {
  local operands=() namespace="" output=""
  while [ "$#" -gt 0 ]; do
    case "$1" in
      --) shift; operands+=("$@"); break ;;
      -n) namespace=$2; shift 2 ;;
      -o) output=$2; shift 2 ;;
      --output=*) output=${1#--output=}; shift ;;
      -*) echo "kubectl took $1 for an option" >&2; return 1 ;;
      *) operands+=("$1"); shift ;;
    esac
  done
  case "$output" in
    json) ;;
    jsonpath-file=*) echo "error parsing jsonpath $(head -n 1 "${output#*=}")" >&2; return 1 ;;
    *) echo "kubectl was asked for the output $output" >&2; return 1 ;;
  esac
  case "$namespace ${operands[*]}" in
    "example-hub get configmap example-cut") printf '{"data": {"auth.conf": "user EXAMPLE'; printf '\nit stopped half way\nand more\n' >&2; return 1 ;;
    "example-hub get configmap "*)
      [ ! -f "$work/hub-next.json" ] || mv "$work/hub-next.json" "$work/hub-after.json"
      cat "$work/configmaps/${operands[2]}.json" 2>/dev/null || { echo "it is not there" >&2; return 1; }
      ;;
    "example-hub get statefulset example-nats") cat "$work/hub-after.json" 2>/dev/null || { echo "the hub is not there" >&2; return 1; } ;;
    *) echo "kubectl was asked for ${operands[*]} in $namespace" >&2; return 1 ;;
  esac
}
finds() {
  local found status=0
  jq -n "{metadata: {resourceVersion: \"41\"}, spec: {template: {spec: {volumes: $1}}}}" >"$work/hub.json"
  rm -f "$work/hub-after.json" "$work/hub-next.json"
  if [ "${3:-}" = meanwhile ]; then
    cp "$work/hub.json" "$work/hub-after.json"
    jq "$2" "$work/hub.json" >"$work/hub-next.json"
  elif [ "${2:-}" != gone ]; then
    jq "${2:-.}" "$work/hub.json" >"$work/hub-after.json"
  fi
  found=$(hub_auth_conf example-hub example-nats "$work/hub.json" "$work/found.conf" kubectl_double) || status=$?
  if [ "$status" = 0 ]; then
    echo "$found: $(cat "$work/found.conf")"
  else
    echo "refused: $found"
  fi
}
configmap example-nats-config '{data: {"auth.conf": "flat", "nats.conf": "n", live: "served"}}'
configmap "$own" "{data: {\"auth.conf\": $own_json}}"
configmap "${own%?}0" "{data: {\"auth.conf\": $own_json}}"
configmap example-nats-alone '{data: {"nats.conf": "n"}}'
configmap example-binary '{binaryData: {"auth.conf": "YWJj"}}'
configmap example-empty '{data: {"auth.conf": ""}}'
: >"$work/configmaps/example-nothing.json"
annotation='{downwardAPI: {items: [{path: "nats.conf", fieldRef: {fieldPath: "metadata.annotations"}}]}}'
its_own="{configMap: {name: \"$own\", items: [{key: \"auth.conf\", path: \"auth.conf\"}]}}"
the_hub="the StatefulSet example-hub/example-nats"

echo "case: the gate finds the hub's auth.conf in what the volume config or hub-file writes, as infra/hubfile does"
check "a whole ConfigMap" "example-nats-config: flat" \
  "$(finds '[{name: "pid", emptyDir: {}}, {name: "config", configMap: {name: "example-nats-config"}}]')"
check "a ConfigMap of its own beside an annotation" "$own: $own_text" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$its_own, $annotation]}}]")"
check "another volume that mounts the old ConfigMap is no second source" "$own: $own_text" \
  "$(finds "[{name: \"other\", configMap: {name: \"example-nats-config\"}}, {name: \"hub-file\", projected: {sources: [$its_own, $annotation]}}]")"
check "a source that takes nats.conf alone is no second source" "$own: $own_text" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$its_own, {configMap: {name: \"example-nats-config\", items: [{key: \"nats.conf\", path: \"nats.conf\"}]}}]}}]")"
check "a file auth.conf in a directory of the volume is no second source" "$own: $own_text" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$its_own, {configMap: {name: \"example-nats-config\", items: [{key: \"auth.conf\", path: \"old/auth.conf\"}]}}]}}]")"
check "a whole ConfigMap without auth.conf is no second source" "$own: $own_text" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$its_own, {configMap: {name: \"example-nats-alone\"}}]}}]")"
check "the key that the volume writes to auth.conf, not the key of that name" "example-nats-config: served" \
  "$(finds '[{name: "config", configMap: {name: "example-nats-config", items: [{key: "live", path: "./auth.conf"}]}}]')"

echo "case: a volume that does not name one whole auth.conf is refused by the object that is wrong"
check "a name that holds another hash" \
  "refused: the ConfigMap example-hub/${own%?}0 is not named example-nats-config, and its name does not hold the hash of its auth.conf" \
  "$(finds "[{name: \"config\", configMap: {name: \"${own%?}0\"}}]")"
check "two sources, one at a path that the kubelet cleans" \
  "refused: the volume hub-file of $the_hub names two sources of auth.conf: the ConfigMaps $own and example-nats-config" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$its_own, {configMap: {name: \"example-nats-config\", items: [{key: \"live\", path: \"./auth.conf\"}]}}]}}]")"
check "auth.conf as binary data" \
  "refused: the ConfigMap example-hub/example-binary holds its auth.conf as binary data, which no render of a hub does" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$its_own, {configMap: {name: \"example-binary\"}}]}}]")"
check "an empty auth.conf" "refused: the ConfigMap example-hub/example-empty holds an empty auth.conf" \
  "$(finds '[{name: "config", configMap: {name: "example-empty"}}]')"
check "a key that is not there" \
  "refused: the ConfigMap example-hub/example-nats-config holds no gone, which the volume config of $the_hub names" \
  "$(finds '[{name: "config", configMap: {name: "example-nats-config", items: [{key: "gone", path: "auth.conf"}]}}]')"
check "a ConfigMap that is not there" \
  "refused: the ConfigMap example-hub/example-gone of $the_hub could not be read: it is not there" \
  "$(finds '[{name: "config", configMap: {name: "example-gone"}}]')"
check "a read that fails half way, with its first line alone and nothing of the object" \
  "refused: the ConfigMap example-hub/example-cut of $the_hub could not be read: it stopped half way" \
  "$(finds '[{name: "config", configMap: {name: "example-cut"}}]')"
echo "EXAMPLE-LOCAL-TEXT" >"$work/local"
for name in "--output=jsonpath-file=$work/local" "-example" "--"; do
  check "a name $name that kubectl could take for an option" \
    "refused: the ConfigMap example-hub/$name of $the_hub could not be read: it is not there" \
    "$(finds "[{name: \"config\", configMap: {name: \"$name\"}}]")"
done
check "a read that answers nothing" "refused: the ConfigMap example-hub/example-nothing is no JSON object that holds auth.conf" \
  "$(finds '[{name: "config", configMap: {name: "example-nothing"}}]')"
check "auth.conf from an annotation" "refused: the volume hub-file of $the_hub takes auth.conf from an annotation" \
  "$(finds '[{name: "hub-file", projected: {sources: [{downwardAPI: {items: [{path: "auth.conf", fieldRef: {fieldPath: "metadata.annotations"}}]}}]}}]')"
check "a Secret" "refused: the volume hub-file of $the_hub takes a file from something other than a ConfigMap or an annotation" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$its_own, {secret: {name: \"example\"}}]}}]")"
check "no source of auth.conf" "refused: the volume hub-file of $the_hub gives no auth.conf" \
  "$(finds "[{name: \"hub-file\", projected: {sources: [$annotation]}}]")"
check "no volume of the two" "refused: $the_hub has no volume config or hub-file that takes its files from a ConfigMap" \
  "$(finds '[{name: "other", configMap: {name: "example-nats-config"}}]')"
check "a volume config of another kind" "refused: $the_hub has no volume config or hub-file that takes its files from a ConfigMap" \
  "$(finds '[{name: "config", emptyDir: {}}]')"
check "the volume of each form" "refused: $the_hub has both a volume config and a volume hub-file" \
  "$(finds "[{name: \"config\", configMap: {name: \"example-nats-config\"}}, {name: \"hub-file\", projected: {sources: [$its_own, $annotation]}}]")"

echo "case: a StatefulSet that is not the same after its auth.conf was read is refused"
moved="[{name: \"hub-file\", projected: {sources: [$its_own, $annotation]}}]"
changed="refused: $the_hub changed while its auth.conf was read: run the gate again"
check "a later version" "$changed" "$(finds "$moved" '.metadata.resourceVersion = "42"')"
check "a later version from the read of the ConfigMap on" "$changed" "$(finds "$moved" '.metadata.resourceVersion = "42"' meanwhile)"
check "no version" "$changed" "$(finds "$moved" 'del(.metadata.resourceVersion)')"
check "a second read that answers nothing" "$changed" "$(finds "$moved" empty)"
check "a StatefulSet that is not there or cannot be read" \
  "refused: $the_hub could not be read again after its auth.conf: the hub is not there" "$(finds "$moved" gone)"

settles() {
  local servers
  jq -n "{metadata: {name: \"example-nats\", generation: 7}, spec: {replicas: 3},
    status: {observedGeneration: 7, replicas: 3, updatedReplicas: 3, currentRevision: \"b\", updateRevision: \"b\"}} | $1" >"$work/hub.json"
  if servers=$(settled_hub_servers "$work/hub.json"); then paste -sd' ' - <<<"$servers"; else echo unsettled; fi
}
echo "case: a hub's servers are read from a StatefulSet that has settled, and from no other"
check "a settled hub" "example-nats-0 example-nats-1 example-nats-2" "$(settles .)"
check "a hub whose first ordinal is 2" "example-nats-2 example-nats-3 example-nats-4" "$(settles '.spec.ordinals.start = 2')"
check "a hub that names no count" example-nats-0 "$(settles 'del(.spec.replicas) | .status.replicas = 1 | .status.updatedReplicas = 1')"
check "a change that the controller has not seen" unsettled "$(settles '.status.observedGeneration = 6')"
check "a roll that was taken back half way" unsettled "$(settles '.status.updatedReplicas = 2')"
check "a roll" unsettled "$(settles '.status.currentRevision = "a"')"
check "a server too many" unsettled "$(settles '.status.replicas = 4')"
check "a status that is not written yet" unsettled "$(settles 'del(.status)')"

metadata='server_metadata: {"envoy-login-level": "1"}'
echo "case: a render that names its file beside its level reads as it reads without that name"
for level in 0 1; do
  file=$([ "$level" = 0 ] && echo example-config || echo example.config-2)
  check "authorization-login-level-$level.golden with an envoy-file entry of $file reads as without it" \
    "$(reading <"${goldens[authorization-login-level-$level.golden]}")" \
    "$(varied "authorization-login-level-$level.golden" "server_metadata: {\"envoy-login-level\": \"$level\"}" \
      "server_metadata: {\"envoy-login-level\": \"$level\", \"envoy-file\": \"$file e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\"}" | reading)"
done

echo "case: a render whose server_metadata line is not one level's, or one level's and one file's, is refused there"
while IFS= read -r changed; do
  check "authorization-login-level-1.golden with $changed is refused at line 22" \
    "$(refused_at 22 "$changed" "follows its authorization block")" \
    "$(varied authorization-login-level-1.golden "$metadata" "$changed" | reading)"
done <<'EOF'
server_metadata: {"envoy-login-level": 1}
server_metadata: {envoy-login-level: "1"}
server_metadata: {"envoy-login-level": "01"}
server_metadata: {"envoy-login-level": "x"}
server_metadata: {"envoy-login-level": ""}
server_metadata: {"login-level": "1"}
server_metadata: {"envoy-login-level": "1", "region": "example"}
server_metadata: {"envoy-login-level": "1", "region": "example-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "example-config"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "Example-Config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "example..config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "example.-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "example-config E3B0C44298FC1C149AFBF4C8996FB92427AE41E4649B934CA495991B7852B855"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "example-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b8550"}
server_metadata: {"envoy-login-level": "1", "envoy-file": "example-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855", "region": "example"}
server_metadata: {"envoy-login-level": "0", "envoy-file": "example-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}
server_metadata: {"envoy-file": "example-config e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"}
server_metadata: {}
server_metadata: {"envoy-login-level": "1"
EOF
long="server_metadata: {\"envoy-login-level\": \"1\", \"envoy-file\": \"$(printf 'a%.0s' {1..254}) e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855\"}"
check "authorization-login-level-1.golden with a ConfigMap's name of 254 characters is refused at line 22" \
  "$(refused_at 22 "$long" "follows its authorization block")" \
  "$(varied authorization-login-level-1.golden "$metadata" "$long" | reading)"
check "authorization-login-level-1.golden with its server_metadata line twice is refused at line 23" \
  "$(refused_at 23 "$metadata" "follows its authorization block")" \
  "$(varied authorization-login-level-1.golden "$metadata" "$metadata" "$metadata" | reading)"

echo "case: a render that does not name one level in both places is refused"
other='server_metadata: {"envoy-login-level": "0"}'
check "authorization-login-level-1.golden with $other in place of its own is refused at line 22" \
  "$(refused_at 22 "$other" "follows its authorization block")" \
  "$(varied authorization-login-level-1.golden "$metadata" "$other" | reading)"
check "authorization-login-level-1.golden with $other after its own is refused at line 23" \
  "$(refused_at 23 "$other" "follows its authorization block")" \
  "$(varied authorization-login-level-1.golden "$metadata" "$metadata" "$other" | reading)"
check "authorization-login-level-1.golden without its server_metadata line is refused" \
  '{"error":{"why":"its auth_users names login level 1, and no server_metadata line does"}}' \
  "$(varied authorization-login-level-1.golden "$metadata" | reading)"
check "authorization-login-level-1.golden without its level in auth_users is refused at line 22" \
  "$(refused_at 22 "$metadata" "follows its authorization block")" \
  "$(varied authorization-login-level-1.golden "$users_line" "    auth_users: [$keys]" | reading)"
check "authorization-no-callout-before-timeout.golden with a server_metadata line is refused at line 15" \
  "$(refused_at 15 "$metadata" "follows its authorization block")" \
  "$(varied authorization-no-callout-before-timeout.golden '}' '}' "$metadata" | reading)"
largest=9223372036854775807
check "authorization-login-level-1.golden at level $largest, the largest that natslevel.ParseNumber takes, reads as at level 1" \
  "$(reading <"${goldens[authorization-login-level-1.golden]}")" \
  "$(sed "s/envoy-login-level-1\"/envoy-login-level-$largest\"/; s/\"envoy-login-level\": \"1\"/\"envoy-login-level\": \"$largest\"/" \
    "${goldens[authorization-login-level-1.golden]}" | reading)"

[ "$failed" = 0 ] || exit 1
echo "PASS: the legacy-subjects gate reads each render it is given and refuses each other line"
