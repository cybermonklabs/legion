#!/usr/bin/env bash
set -euo pipefail
shopt -s inherit_errexit

while read -r name; do
  unset "$name"
done < <(compgen -e GIT_)

script_dir=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
judge="$script_dir/listener-floor-census-judge.sh"
capture="$script_dir/lib/legacy-subjects-gate-census.sh"

# shellcheck source=bazel/sh/test-lib.sh
source "$script_dir/../../../bazel/sh/test-lib.sh"

work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
mkdir "$work/census" "$work/bin" "$work/plain"

git_fixture() {
  GIT_CONFIG_GLOBAL=/dev/null GIT_CONFIG_NOSYSTEM=1 \
    GIT_AUTHOR_DATE='2026-01-01T00:00:00Z' GIT_COMMITTER_DATE='2026-01-01T00:00:00Z' \
    git -c user.name='CI test' -c user.email=ci-test@example.com "$@"
}

repo="$work/repo"
git_fixture init -q "$repo"
tree=$(git_fixture -C "$repo" write-tree)
commit() { git_fixture -C "$repo" commit-tree -m "$1" ${2:+-p "$2"} "$tree"; }
older=$(commit older)
below=$(commit below "$older")
floor=$(commit floor "$below")
above=$(commit above "$floor")
branch=$(commit branch "$below")
unrelated=$(commit unrelated)
missing=deadbeefdeadbeefdeadbeefdeadbeefdeadbeef

callout_user=UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN
static_user=UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV

cat >"$work/fixture.jq" <<'JQ'
def conn($cid; $name; $user):
  {cid: $cid, name: (if $name == "" then null else $name end), account: "$G", lang: "go", version: "1.47.0", authorized_user: $user};

def answers($offset; $limit):
  to_entries[]
  | {server: {name: .key, id: "id-\(.key)"}, error: null,
     data: {total: (.value | length), offset: $offset, limit: $limit, connections: .value[$offset:$offset + $limit]}};

def end_line: {leg: "end", arg: "-", rc: 0, out: "", err: ""};

def lines($limit):
  . as $hub
  | ([$hub[] | length] | max) as $most
  | [(0, (range(1; $most) | select((. - 1) * ($limit - 1) + $limit < $most) * ($limit - 1))) as $offset
     | {leg: "census", arg: ($offset | tostring), rc: 0, err: "", out: ([$hub | answers($offset; $limit) | tojson] | join("\n"))}]
    + [end_line];

def record($stage; $lines):
  {stage: $stage, timestamp: "2026-12-27T11:00:00Z",
   hub: {name: "example-hub", servers: ["example-hub-0", "example-hub-1"]}, census: {error: null, lines: $lines}};

def reply($page; $server; f):
  .census.lines[$page].out |= (split("\n") | map(fromjson | if .server.name == $server then f else . end | tojson) | join("\n"));
JQ

census() {
  local to=$1 stage=$2 build=$3 cid=${4:-0} name=${5:-} user=${6:-}
  jq -n -L "$work" --arg stage "$stage" --arg build "$build" --arg below "$below" --arg above "$above" \
    --arg callout "$callout_user" --arg static "$static_user" \
    --argjson cid "$cid" --arg name "$name" --arg user "$user" '
    include "fixture";
    {"example-hub-0": ([
        conn(101; "envoy-broker-callout legion@\($build)"; $callout),
        conn(102; "envoy-listener host-a listener-protocol@1 legion@\($below)"; "listener/host-a"),
        conn(103; "envoy-listener hook-a listener-protocol@2 legion@\($above) privacy-required"; "webhook-listener/hook-a"),
        conn(104; "envoy-listener edge-a listener-protocol@10 legion@\($above)"; "edge-listener/edge-a"),
        conn(105; "envoy-listener host-c listener-protocol@9223372036854775807"; "listener/host-c")]
        + (if $cid == 0 then [] else [conn($cid; $name; $user)] end)),
     "example-hub-1": [
        conn(201; "envoy-broker-callout legion@\($build) privacy-required"; $callout),
        conn(202; "envoy-listener host-b listener-protocol@1 privacy-required"; "listener/host-b"),
        conn(203; "dispatch legion@\($above)"; "dispatch/example-dispatch"),
        conn(204; ""; "dispatch/example-dispatch"),
        conn(205; "dispatch-floor-probe listener-protocol@0 legion@\($below)"; "dispatch/example-dispatch"),
        conn(206; "legion-daemon legion@\($below)"; "daemon/example-daemon"),
        conn(207; "omp-ses_1 @sjawhar/pi-envoy@21.0.0"; "session/ses_1"),
        conn(208; "envoy-listener host-s legion@\($below)"; $static),
        conn(209; "envoy-listener host-t listener-protocol@0"; $static),
        conn(210; "clickhouse"; "clickhouse/\($static)")]}
    | record($stage; lines(4))' >"$to"
}

edited() {
  local from=$1 to=$2 edit=$3
  jq -L "$work" "include \"fixture\"; $edit" "$from" >"$to"
}

has() { [[ $1 == *"$2"* ]] && echo true || echo false; }

run() {
  set +e
  out=$("$judge" "$@" 2>&1)
  status=$?
  set -e
}

simulate_deploy() {
  rm -f "$work/deployed"
  run --mode pre --floor-commit "$floor" --repo "$repo" "$1"
  if [ "$status" = 0 ]; then touch "$work/deployed"; fi
}

deployed() { [ -e "$work/deployed" ] && echo true || echo false; }

deploys() {
  local label=$1 record=$2
  simulate_deploy "$record"
  check "$label: the census exits 0" "$(is "$status" 0)"
  check "$label: it says the hub and the mode that passed" "$(has "$out" "PASS: hub=example-hub mode=pre")"
  check "$label: the callout deploys" "$(deployed)"
}

holds() {
  local label=$1 record=$2 fragment
  shift 2
  simulate_deploy "$record"
  check "$label: the census exits 1" "$(is "$status" 1)"
  for fragment in "$@"; do
    check "$label: it prints $fragment" "$(has "$out" "$fragment")"
  done
  check "$label: the callout does not deploy" "$(is "$(deployed)" false)"
}

only_line() { check "$1: it prints that one line and no other" "$(is "$(wc -l <<<"$out")" 1)"; }

post() { run --mode post --floor-commit "$floor" --repo "$repo" "$1"; }

post_holds() {
  local label=$1 record=$2 fragment
  shift 2
  post "$record"
  check "$label: the census exits 1" "$(is "$status" 1)"
  for fragment in "$@"; do
    check "$label: it prints $fragment" "$(has "$out" "$fragment")"
  done
}

pre="$work/census/pre.json"
after="$work/census/post.json"
census "$pre" pre "$below"
census "$after" post "$above"

echo "case: a scratch upgrade from a callout below the floor to one above it gives a qualifying census before and after"
deploys "before the upgrade" "$pre"
census "$work/census/pre-older.json" pre "$older"
deploys "from an earlier ancestor below the floor" "$work/census/pre-older.json"
post "$after"
check "after the upgrade: the census exits 0" "$(is "$status" 0)"
check "after the upgrade: it says the hub and the mode that passed" "$(has "$out" "PASS: hub=example-hub mode=post")"
census "$work/census/post-floor.json" post "$floor"
post "$work/census/post-floor.json"
check "after an upgrade to the floor commit itself: the census exits 0" "$(is "$status" 0)"

echo "case: a pre-deploy census holds for each callout connection that is not below the floor, a valid one beside it"
while IFS='|' read -r label name build reason; do
  record="$work/census/pre-callout-$label.json"
  census "$record" pre "$below" 199 "$name" "$callout_user"
  holds "callout $label" "$record" "HOLD: hub=example-hub server=example-hub-0 cid=199 " \
    "kind=envoy-broker-callout" "build=$build" "$reason"
  only_line "callout $label"
done <<EOF
at-floor|envoy-broker-callout legion@$floor|legion@$floor|is the floor commit
above-floor|envoy-broker-callout legion@$above|legion@$above|is above the floor commit
no-build|envoy-broker-callout|none|names no build
short-build|envoy-broker-callout legion@${below:0:12}|none|names no build
uppercase-build|envoy-broker-callout legion@DEADBEEFDEADBEEFDEADBEEFDEADBEEFDEADBEEF|none|names no build
build-not-last|envoy-broker-callout legion@$below extra|none|names no build
plugin-build|envoy-broker-callout @sjawhar/pi-envoy@21.0.0|none|names no build
missing-commit|envoy-broker-callout legion@$missing|legion@$missing|is no commit of the repository
branch|envoy-broker-callout legion@$branch|legion@$branch|is neither an ancestor nor a descendant
unrelated|envoy-broker-callout legion@$unrelated|legion@$unrelated|is neither an ancestor nor a descendant
unreadable-name|envoy-broker-callout $(printf '\357\277\275') legion@$below|none|name cannot be read
EOF
record="$work/census/pre-callout-control.json"
census "$record" pre "$below" 199 $'envoy-broker-callout\tlegion@'"$below" "$callout_user"
holds "callout control character" "$record" "cid=199 " "kind=envoy-broker-callout" "name cannot be read"
only_line "callout control character"

echo "case: a census with no callout connection holds"
edited "$pre" "$work/census/pre-no-callout.json" '
  .hub.servers = ["example-hub-0"]
  | .census.lines = ({"example-hub-0": [conn(102; "envoy-listener host-a listener-protocol@1"; "listener/host-a")]} | lines(4))'
holds "no callout connection" "$work/census/pre-no-callout.json" "HOLD: hub=example-hub" "no envoy-broker-callout connection"
edited "$pre" "$work/census/pre-listener-named-callout.json" "
  .hub.servers = [\"example-hub-0\"]
  | .census.lines = ({\"example-hub-0\": [conn(102; \"envoy-broker-callout listener-protocol@1 legion@$below\"; \"listener/host-a\")]} | lines(4))"
holds "a listener that takes the callout's name" "$work/census/pre-listener-named-callout.json" "no envoy-broker-callout connection"

echo "case: a post-deploy census does not stand in for the pre-deploy one, nor the reverse"
holds "the census taken after the upgrade" "$after" "stage"
edited "$after" "$work/census/post-relabelled.json" '.stage = "pre"'
holds "that census relabelled pre" "$work/census/post-relabelled.json" "cid=101 " "is above the floor commit"
edited "$pre" "$work/census/pre-staged-post.json" '.stage = "post"'
holds "a census staged post whose callout is below the floor" "$work/census/pre-staged-post.json" "stage"
edited "$pre" "$work/census/pre-unstaged.json" 'del(.stage)'
holds "a census that names no stage" "$work/census/pre-unstaged.json" "stage"
post_holds "the census taken before the upgrade, given as post" "$pre" "stage"

echo "case: an unmarked or below-floor connection of each listener kind holds, before and after the deploy"
for kind in listener webhook-listener edge-listener; do
  while IFS='|' read -r label words reason; do
    name="envoy-listener old ${words}legion@$below"
    census "$work/census/pre-$label-$kind.json" pre "$below" 301 "$name" "$kind/old"
    holds "$label $kind" "$work/census/pre-$label-$kind.json" \
      "HOLD: hub=example-hub server=example-hub-0 cid=301 " "kind=$kind " "build=legion@$below" "$reason"
    only_line "$label $kind"
    census "$work/census/post-$label-$kind.json" post "$above" 301 "$name" "$kind/old"
    post_holds "$label $kind after the deploy" "$work/census/post-$label-$kind.json" "cid=301 " "kind=$kind " "$reason"
    only_line "$label $kind after the deploy"
  done <<'EOF'
unmarked||names no listener-protocol marker
below-floor|listener-protocol@0 |is below listener-protocol@1
EOF
done

echo "case: a listener marker that cannot be read holds"
while IFS='|' read -r label name reason; do
  record="$work/census/pre-marker-$label.json"
  census "$record" pre "$below" 302 "$name" listener/odd
  holds "marker $label" "$record" "cid=302 " "kind=listener " "$reason"
  only_line "marker $label"
done <<EOF
no-name||names no listener-protocol marker
empty|envoy-listener odd listener-protocol@ legion@$below|marker cannot be read
word|envoy-listener odd listener-protocol@abc legion@$below|marker cannot be read
negative|envoy-listener odd listener-protocol@-1 legion@$below|marker cannot be read
plus|envoy-listener odd listener-protocol@+1 legion@$below|marker cannot be read
leading-zero|envoy-listener odd listener-protocol@01 legion@$below|marker cannot be read
overflow|envoy-listener odd listener-protocol@9223372036854775808 legion@$below|marker cannot be read
two-versions|envoy-listener odd listener-protocol@0 listener-protocol@1 legion@$below|more than one listener-protocol marker
twice|envoy-listener odd listener-protocol@1 listener-protocol@1 legion@$below|more than one listener-protocol marker
behind-build|envoy-listener odd legion@$below listener-protocol@1|behind its build
replacement-rune|envoy-listener $(printf '\357\277\275') listener-protocol@1 legion@$below|name cannot be read
EOF
for control in $'\t' $'\n' $'\177'; do
  label=$(printf '%q' "$control")
  record="$work/census/pre-marker-control-$(printf '%s' "$control" | od -An -tx1 | tr -d ' \n').json"
  census "$record" pre "$below" 302 "envoy-listener odd listener-protocol@1${control}PASS: hub=example-hub mode=pre" listener/odd
  holds "marker beside the control character $label" "$record" "cid=302 " "name cannot be read"
  only_line "marker beside the control character $label"
done
edited "$pre" "$work/plain/marked.json" 'reply(0; "example-hub-0"; .data.connections[1].name |= sub("host-a"; "RAWBYTE"))'
raw=$(cat "$work/plain/marked.json")
printf '%s\xff%s\n' "${raw%%RAWBYTE*}" "${raw#*RAWBYTE}" >"$work/census/pre-invalid-utf8.json"
holds "a listener name of invalid UTF-8" "$work/census/pre-invalid-utf8.json" "cid=102 " "name cannot be read"

echo "case: a post-deploy census holds while a callout connection is not at or above the floor"
while IFS='|' read -r label name reason; do
  record="$work/census/post-callout-$label.json"
  census "$record" post "$above" 401 "$name" "$callout_user"
  post_holds "callout $label after the deploy" "$record" "cid=401 " "kind=envoy-broker-callout" "$reason"
  only_line "callout $label after the deploy"
done <<EOF
below-floor|envoy-broker-callout legion@$below|is below the floor commit
no-build|envoy-broker-callout|names no build
branch|envoy-broker-callout legion@$branch|is neither an ancestor nor a descendant
missing-commit|envoy-broker-callout legion@$missing|is no commit of the repository
EOF
edited "$work/census/pre-no-callout.json" "$work/census/post-no-callout.json" '.stage = "post"'
post_holds "no callout connection after the deploy" "$work/census/post-no-callout.json" "no envoy-broker-callout connection"

echo "case: a census that is not whole holds"
while IFS='|' read -r label reason edit; do
  record="$work/census/pre-partial-$label.json"
  edited "$pre" "$record" "$edit"
  holds "$label" "$record" "HOLD: " "$reason"
done <<'EOF'
no timestamp|timestamp|del(.timestamp)
a timestamp with a space|timestamp|.timestamp = "2026-12-27 11:00:00Z"
a timestamp with no zone|timestamp|.timestamp = "2026-12-27T11:00:00"
a timestamp at hour 24|timestamp|.timestamp = "2026-12-27T24:00:00Z"
a timestamp on 29 February of a common year|timestamp|.timestamp = "2026-02-29T11:00:00Z"
a timestamp on 29 February of 2100|timestamp|.timestamp = "2100-02-29T11:00:00Z"
a timestamp on 31 April|timestamp|.timestamp = "2026-04-31T11:00:00Z"
a timestamp before a newline|timestamp|.timestamp += "\n"
no hub name|hub.name|del(.hub.name)
no server list|hub.servers|del(.hub.servers)
an empty server list|hub.servers|.hub.servers = []
a server listed twice|hub.servers|.hub.servers += ["example-hub-0"]
a server list that could not be read|the pods could not be listed|.hub.error = "the pods could not be listed"
a census that failed|the Job did not finish|.census.error = "the Job did not finish"
no page|no page|.census.lines = [end_line]
no end line|ends before its last read|.census.lines |= .[:-1]
a failed request|no responders|.census.lines[1] |= (.rc = 1 | .err = "nats: error: no responders")
a refused request|Permissions Violation|.census.lines[1].err = "Permissions Violation for Publish"
an answer that is no JSON|is no JSON object|.census.lines[1].out += "\n\"no JSON\""
an answer that is an error|example failure|reply(1; "example-hub-1"; .error = {code: 500, description: "example failure"})
an answer with no total|no census of connections|reply(1; "example-hub-1"; del(.data.total))
an answer with no connection id|no census of connections|reply(1; "example-hub-1"; del(.data.connections[1].cid))
an answer to another offset|offset 0, not 3|reply(1; "example-hub-1"; .data.offset = 0)
a server silent on the first page|"example-hub-1" did not answer|.census.lines[0].out |= (split("\n") | .[0])
a server silent on a later page|"example-hub-1" did not answer|.census.lines[1].out |= (split("\n") | .[0])
a listed server that never answers|"example-hub-2" did not answer|.hub.servers += ["example-hub-2"]
an answer from a server not listed|"example-hub-1", which hub.servers does not name|.hub.servers = ["example-hub-0"]
a server that answers twice|answered twice|.census.lines[0].out |= (split("\n") | . + [.[0]] | join("\n"))
a total that changes between pages|counted 10 then 11|reply(1; "example-hub-1"; .data.total = 11)
a server that restarted between pages|restarted|reply(1; "example-hub-1"; .server.id = "id-restarted")
no first page|offset 0|.census.lines |= .[1:]
a page left out between two|does not start at|.census.lines |= .[:1] + .[2:]
a boundary connection that moved|begins with connection 999|reply(1; "example-hub-1"; .data.connections[0].cid = 999)
a last page left out|was not read to its end|.census.lines |= .[:2] + .[3:]
a last page cut short|was not read to its end|reply(2; "example-hub-1"; .data.connections |= .[:-1])
a connection counted twice in place of another|9 distinct of the 10|reply(2; "example-hub-1"; .data.connections[2] = .data.connections[1])
a connection with no user|cid=203 |reply(0; "example-hub-1"; .data.connections[2].authorized_user = null)
EOF
printf '{"stage": "pre"' >"$work/census/pre-cut.json"
holds "a record cut short" "$work/census/pre-cut.json" "HOLD: " "is not one JSON object"
cat "$pre" "$pre" >"$work/census/pre-two-records.json"
holds "two records in one file" "$work/census/pre-two-records.json" "HOLD: " "is not one JSON object"
: >"$work/census/pre-empty.json"
holds "an empty record" "$work/census/pre-empty.json" "HOLD: " "is not one JSON object"

echo "case: each form of an RFC 3339 time is read"
for timestamp in 2028-02-29T23:59:59Z 2000-02-29T00:00:00Z 2026-12-27T11:00:00.123456-07:30; do
  edited "$pre" "$work/census/pre-time.json" ".timestamp = \"$timestamp\""
  deploys "taken at $timestamp" "$work/census/pre-time.json"
done

echo "case: a census that legacy-subjects-gate-census.sh took over two full pages is read whole"
cat >"$work/bin/nats" <<'STUB'
#!/usr/bin/env bash
jq -c -L "$FIXTURE" --argjson request "${!#}" 'include "fixture"; answers($request.offset; $request.limit)
  | if $request.auth then . else del(.data.connections[].authorized_user) end' "$FIXTURE/hub.json"
STUB
chmod +x "$work/bin/nats"
captured() {
  local to=$1 last=$2
  jq -n -L "$work" --arg below "$below" --arg callout "$callout_user" --arg last "$last" 'include "fixture";
    {"example-hub-0": ([conn(1; "envoy-broker-callout legion@\($below)"; $callout)]
        + [range(2; 1100) | conn(.; "dispatch legion@\($below)"; "dispatch/example-dispatch")]
        + [conn(1100; $last; "listener/host-a")]),
     "example-hub-1": [conn(1; "envoy-broker-callout legion@\($below)"; $callout)]}' >"$work/hub.json"
  FIXTURE="$work" PATH="$work/bin:$PATH" WORK_DIR="$work" sh "$capture" >"$work/census.log"
  jq -R -c 'split("\t") | select(length == 5)
    | {leg: .[0], arg: .[1], rc: (.[2] | tonumber), out: (.[3] | @base64d), err: (.[4] | @base64d)}' \
    "$work/census.log" >"$work/lines.jsonl"
  jq -n -L "$work" --slurpfile lines "$work/lines.jsonl" 'include "fixture"; record("pre"; $lines)' >"$to"
}
captured "$work/census/pre-captured.json" "envoy-listener host-a listener-protocol@1 legion@$below"
check "the capture read two pages" "$(is "$(jq '[.census.lines[] | select(.leg == "census")] | length' "$work/census/pre-captured.json")" 2)"
deploys "a captured census" "$work/census/pre-captured.json"
captured "$work/census/pre-captured-unmarked.json" "envoy-listener host-a legion@$below"
holds "a captured census whose last connection is unmarked" "$work/census/pre-captured-unmarked.json" \
  "server=example-hub-0 cid=1100 " "names no listener-protocol marker"
only_line "a captured census whose last connection is unmarked"

echo "case: a call the judge cannot carry out exits 2 and passes nothing"
refuses() {
  local label=$1 reason=$2
  shift 2
  run "$@"
  check "$label: it exits 2" "$(is "$status" 2)"
  check "$label: it says why" "$(has "$out" "$reason")"
  check "$label: it prints no PASS" "$(is "$(has "$out" "PASS:")" false)"
}
refuses "no argument" "usage: listener-floor-census-judge.sh"
refuses "no mode" "--mode" --floor-commit "$floor" --repo "$repo" "$pre"
refuses "an unknown mode" "--mode" --mode during --floor-commit "$floor" --repo "$repo" "$pre"
refuses "a floor that is a ref" "--floor-commit" --mode pre --floor-commit HEAD --repo "$repo" "$pre"
refuses "a floor the repository lacks" "$missing" --mode pre --floor-commit "$missing" --repo "$repo" "$pre"
refuses "a directory that is no repository" "$work/plain" --mode pre --floor-commit "$floor" --repo "$work/plain" "$pre"
refuses "a census file that is not there" "$work/none.json" --mode pre --floor-commit "$floor" --repo "$repo" "$work/none.json"
refuses "two census files" "usage: listener-floor-census-judge.sh" --mode pre --floor-commit "$floor" --repo "$repo" "$pre" "$after"

echo
echo "floor commit (stand-in): $floor, below it $below, above it $above"
echo "census fixtures: $(LC_ALL=C cat "$work"/census/*.json | sha256sum | cut -d' ' -f1)"

summary "the listener-floor census judge holds a callout deploy on every census that does not qualify"
