#!/usr/bin/env bash
# shellcheck disable=SC2016,SC2317 # JetStream subjects begin with a literal $; cleanup is trap-invoked
# topology-surface.sh — the surface proof of the topology commands (check rev-v-surface of the
# topology change's verification), run on the upstream nats-server binary it is given.
#
# Usage: topology-surface.sh <nats-server binary> <work dir> [--control <word>]
#        topology-surface.sh pins
#
# It builds envoy-infra (packages/envoy/infra), calloutd and hubconf (internal/testnats/cmd) at this
# checkout with the host's go, and downloads natscli (`nats`) at the version and SHA-256 it pins,
# refusing any other bytes. The nats-server binary must report the version it pins; `pins` prints
# both pins, `<name> <version> <URL> <SHA-256>`, so a caller downloads and checks the server's
# tarball against the same value. For each cluster a step needs, hubconf writes the configuration of
# three members, which run the given binary, with the auth callout and three static users (admin,
# every subject; revisions, the CI revisions writer and reader; topology, natsgrant.Topology()), and
# calloutd admits one -services entry of each of the kinds topology, jsread, listener,
# webhook-listener, dispatch and daemon, each an account of its own whose token -service-tokens
# holds. Each cluster is waited for until every member is ready, one JetStream meta leader counts
# every member current, a JetStream request through each member is answered, and each member's
# routes hold every other member's JetStream reply wildcard; calloutd until its ready line and its
# subscription reach every member.
#
# With no --control it runs steps (1) to (11) of rev-v-surface in order: steps 1 to 7 on one
# cluster, 8 to 10 on a second, 11 on a third. Step 10 runs only where calloutd takes
# -streams-operator-made, which only the head that holds #6707's change has; elsewhere it prints
# that it was skipped and counts as not run. --control <word> runs one negative control of the check
# instead, on a cluster of its own: no-topology-entry, admin-reads, direct-get, no-consumer,
# admin-delete, seed-without-consumer-create, no-operator-made (step 10's, skipped as step 10 is) or
# fixed-mode; --control all runs each in turn.
#
# Before each command it prints the command, and after it the command's whole stdout, stderr and
# exit status; a token is never on a command line, so none is printed. After each step or control it
# prints `step <n>: pass`, `step <n>: FAIL: <what differed>` or `step <n>: skipped: <why>` (and
# `control <word>: ...` alike), and at the end every verdict again. It exits 0 when every step or
# control it ran passed, 1 when one failed or the run stopped early (each failure named at the end),
# 2 on a usage error and 3 when a tool, a pin or the server's version is not what it needs.
#
# Everything it writes is under the work directory: the download in downloads/, which a later run
# reuses once its SHA-256 matches, and each run in a run.* directory of its own (binaries, each
# cluster's configuration, stores, logs and every command's output). It deletes nothing, and stops
# every process it started, by the pid it recorded, on any exit.
set -euo pipefail

# Every setting natscli or envoy-infra reads from the environment is this run's own: an operator's
# NATS_URL, credential or context would point a step at another hub, and an inherited
# ENVOY_CONSUMER_NAMES would run each fixed-mode step in the mode it names.
unset NATS_URL NATS_USER NATS_PASSWORD NATS_TOKEN NATS_CREDS NATS_NKEY NATS_JWT NATS_SEED \
  NATS_CONTEXT NATS_TIMEOUT NATS_CERT NATS_KEY NATS_CA NATS_SOCKS_PROXY ENVOY_CONSUMER_NAMES

readonly natscli_version=0.5.2
readonly natscli_url="https://github.com/nats-io/natscli/releases/download/v${natscli_version}/nats-${natscli_version}-linux-amd64.zip"
readonly natscli_sha256=9dddf92072bba154c11a08165718fb6ee42af1f25ce4f1bb284d2fc141abcff2
readonly natscli_member="nats-${natscli_version}-linux-amd64/nats"
readonly server_version=2.15.3
readonly server_url="https://github.com/nats-io/nats-server/releases/download/v${server_version}/nats-server-v${server_version}-linux-amd64.tar.gz"
readonly server_sha256=32e18c1e78d7ef4f86e483070eef3abb2647c3d4d67e29668077c7ad81da0797

readonly control_words=(no-topology-entry admin-reads direct-get no-consumer admin-delete seed-without-consumer-create no-operator-made fixed-mode)

usage() {
  cat <<'EOF'
Usage: topology-surface.sh <nats-server binary> <work dir> [--control <word>]
       topology-surface.sh pins

Runs check rev-v-surface of the topology commands on the given nats-server binary
(it must report 2.15.3): steps (1) to (11) with no --control, or one negative
control: no-topology-entry, admin-reads, direct-get, no-consumer, admin-delete,
seed-without-consumer-create, no-operator-made, fixed-mode, or all of them.
`pins` prints the natscli and nats-server downloads this script pins.
EOF
}

case "${1:-}" in
  pins)
    if (($# != 1)); then
      usage >&2
      exit 2
    fi
    printf 'natscli %s %s %s\n' "$natscli_version" "$natscli_url" "$natscli_sha256"
    printf 'nats-server %s %s %s\n' "$server_version" "$server_url" "$server_sha256"
    exit 0
    ;;
  -h | --help)
    usage
    exit 0
    ;;
esac
if (($# != 2 && $# != 4)) || [[ -z "$1" || -z "$2" ]]; then
  usage >&2
  exit 2
fi
control=""
if (($# == 4)); then
  if [[ "$3" != --control ]]; then
    printf 'ERR: unknown option: %s\n' "$3" >&2
    usage >&2
    exit 2
  fi
  control=$4
  if [[ "$control" != all && " ${control_words[*]} " != *" $control "* ]]; then
    printf 'ERR: no control is named %s; the controls are %s and all\n' "$control" "${control_words[*]}" >&2
    exit 2
  fi
fi

for command in curl go jq sha256sum unzip; do
  command -v "$command" >/dev/null || {
    printf 'ERR: required command is unavailable: %s\n' "$command" >&2
    exit 3
  }
done
if [[ "$(uname -s)-$(uname -m)" != Linux-x86_64 ]]; then
  printf 'ERR: the pinned natscli is the linux-amd64 build, and this machine is %s-%s\n' "$(uname -s)" "$(uname -m)" >&2
  exit 3
fi
if [[ ! -x "$1" ]]; then
  printf 'ERR: %s is no executable nats-server binary\n' "$1" >&2
  exit 2
fi
server_bin="$(cd "$(dirname "$1")" && pwd)/$(basename "$1")"
readonly server_bin
server_reports="$("$server_bin" --version 2>&1 || true)"
if [[ "$server_reports" != "nats-server: v${server_version}" ]]; then
  printf 'ERR: %s reports %q; this proof runs nats-server v%s\n' "$server_bin" "$server_reports" "$server_version" >&2
  exit 3
fi

script_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
readonly script_dir
envoy_dir="$(cd "${script_dir}/.." && pwd)"
readonly envoy_dir
mkdir -p "$2"
work="$(cd "$2" && pwd)"
readonly work
run_dir="$(mktemp -d "$work/run.XXXXXX")"
readonly run_dir
readonly bin_dir="$run_dir/bin"
mkdir -p "$bin_dir" "$run_dir/commands" "$run_dir/home" "$work/downloads"

# The processes this run started, by pid, each removed once stopped, so no pid the kernel has given
# to another process since is ever signalled.
declare -A running=()
started_pid=""

# start_process starts a command in the background with its stdout and stderr in log, and records
# its pid in started_pid and running.
start_process() {
  local log=$1
  shift
  : >"$log"
  "$@" >"$log" 2>&1 </dev/null &
  started_pid=$!
  running[$started_pid]=1
}

# stop_process stops the process pid names, which this run started, and waits for it; its exit
# status after the signal is in stopped_rc.
stop_process() {
  local pid=$1
  stopped_rc=0
  if [[ -n "$pid" && -n "${running[$pid]:-}" ]]; then
    kill "$pid" 2>/dev/null || true
    wait "$pid" 2>/dev/null || stopped_rc=$?
    unset "running[$pid]"
  fi
}

# cleanup stops every process this run started and keeps the exit status: inside a signal's trap,
# $? is the status of the last command that finished, not the signal's.
cleanup() {
  local rc=$1 pid
  trap - EXIT INT TERM
  set +e
  for pid in "${!running[@]}"; do
    kill "$pid" 2>/dev/null
  done
  for pid in "${!running[@]}"; do
    wait "$pid" 2>/dev/null
  done
  exit "$rc"
}
trap 'cleanup "$?"' EXIT
trap 'cleanup 130' INT
trap 'cleanup 143' TERM

# --- Output, commands and judgements

verdicts=()
failed=()
problems=()

# show_file prints a file under label, or that it is empty.
show_file() {
  if [[ -s "$2" ]]; then
    printf '%s:\n' "$1"
    cat "$2"
    if [[ -n "$(tail -c1 "$2")" ]]; then printf '\n'; fi
  else
    printf '%s: (empty)\n' "$1"
  fi
}

# shown is a command as this run prints it: each word quoted for a shell, and this run's own
# binaries by their names.
shown() {
  local word line=""
  for word in "$@"; do
    line+="${line:+ }$(printf '%q' "$word")"
  done
  printf '%s' "${line//"$bin_dir"\//}"
}

cmd_seq=0
out=""
err=""
rc=0
elapsed=0

# run prints the command described as shown, runs the rest of its arguments, and prints the
# command's whole stdout and stderr and its exit status; out, err, rc and elapsed (in seconds) hold
# them for the judgement that follows.
run() {
  local shown_as=$1 t0 t1
  shift
  cmd_seq=$((cmd_seq + 1))
  out="$run_dir/commands/$cmd_seq.out"
  err="$run_dir/commands/$cmd_seq.err"
  printf '\n$ %s\n' "$shown_as"
  rc=0
  t0=$(date +%s.%N)
  "$@" >"$out" 2>"$err" </dev/null || rc=$?
  t1=$(date +%s.%N)
  elapsed=$(awk -v a="$t0" -v b="$t1" 'BEGIN { printf "%.3f", b - a }')
  show_file stdout "$out"
  show_file stderr "$err"
  printf 'exit status: %s\n' "$rc"
}

# fault records one way the step being judged differs from its pass.
fault() {
  problems+=("$*")
}

want_rc() {
  if [[ "$rc" != "$2" ]]; then fault "$1 exited $rc, not $2"; fi
}

# want_lines: stdout is exactly the lines given, in their order; with none, it is empty.
want_lines() {
  local what=$1 want got
  shift
  want=""
  if (($# > 0)); then want=$(printf '%s\n' "$@"); fi
  got=$(cat "$out")
  if [[ "$got" != "$want" ]]; then
    fault "$what printed $(grep -c '' "$out" || true) line(s) other than the $# wanted"
  fi
}

want_err_has() {
  if ! grep -qF -- "$2" "$err"; then fault "$1: stderr does not hold \"$2\""; fi
}

# want_json: the filter, given the jq arguments after it, is true of stdout.
want_json() {
  local what=$1 filter=$2
  shift 2
  if ! jq -e "$@" "$filter" "$out" >/dev/null 2>&1; then fault "$what"; fi
}

# want_refused: the request on subject was refused by the server, as nats-server words a
# permission refusal, and nothing answered it. natscli can exit 0 on such a refusal, with the
# violation on stderr alone, so the exit status decides nothing here.
want_refused() {
  if ! grep -qF -- "Permissions Violation for Publish to \"$2\"" "$err"; then
    fault "$1 was not refused with a permission violation for $2"
  fi
  if [[ -s "$out" ]]; then fault "$1 was answered"; fi
}

# want_between: elapsed is from low to high seconds.
want_between() {
  if ! awk -v e="$elapsed" -v lo="$2" -v hi="$3" 'BEGIN { exit !(e >= lo && e <= hi) }'; then
    fault "$1 took ${elapsed} s, not ${2} to ${3} s"
  fi
}

# verdict prints the verdict of the step or control name from the faults recorded since the last.
verdict() {
  local name=$1 line joined
  if ((${#problems[@]} == 0)); then
    line="$name: pass"
  else
    joined=$(printf '%s; ' "${problems[@]}")
    line="$name: FAIL: ${joined%; }"
    failed+=("$name")
  fi
  problems=()
  verdicts+=("$line")
  printf '\n%s\n' "$line"
}

# skipped prints that name was not run, and why.
skipped() {
  local line="$1: skipped: $2"
  verdicts+=("$line")
  printf '\n%s\n' "$line"
}

# summary prints every verdict again and exits: 1 when one failed, 0 otherwise.
summary() {
  printf '\n=== summary\n'
  printf '%s\n' "${verdicts[@]}"
  if ((${#failed[@]} > 0)); then
    printf 'failed: %s\n' "${failed[*]}"
    exit 1
  fi
  exit 0
}

# abort ends the run where a cluster or a process it needs could not be had, naming what, after the
# verdicts so far.
abort() {
  local line="run stopped: $*"
  verdicts+=("$line")
  failed+=("the run")
  printf '\nERR: %s\n' "$*"
  summary
}

# await waits up to seconds for the command after it to succeed, quietly, and aborts the run naming
# what when it does not.
await() {
  local what=$1 seconds=$2 deadline
  shift 2
  deadline=$((SECONDS + seconds))
  until "$@"; do
    if ((SECONDS >= deadline)); then abort "$what did not happen within ${seconds} s"; fi
    sleep 0.2
  done
  printf 'ready: %s\n' "$what"
}

# --- Tools

printf 'topology-surface: run directory %s\n' "$run_dir"
printf 'topology-surface: nats-server %s, %s\n' "$server_bin" "$server_reports"

natscli_zip="$work/downloads/$(basename "$natscli_url")"
if [[ ! -e "$natscli_zip" ]]; then
  # The download lands under a .part name and moves into place only once curl ends well, so an
  # interrupted download is fetched again by the next run rather than refused by its SHA-256.
  run "$(shown curl -fsSL -o "$natscli_zip.part" "$natscli_url")" curl -fsSL -o "$natscli_zip.part" "$natscli_url"
  if ((rc != 0)); then
    printf 'ERR: natscli %s could not be downloaded\n' "$natscli_version" >&2
    exit 3
  fi
  mv -- "$natscli_zip.part" "$natscli_zip"
fi
run "$(shown sha256sum "$natscli_zip")" sha256sum "$natscli_zip"
if [[ "$(cut -d' ' -f1 "$out")" != "$natscli_sha256" ]]; then
  printf 'ERR: %s does not hold the pinned natscli %s (SHA-256 %s); this run uses no other bytes\n' "$natscli_zip" "$natscli_version" "$natscli_sha256" >&2
  exit 3
fi
run "$(shown unzip -l "$natscli_zip")" unzip -l "$natscli_zip"
if ! grep -qE "[[:space:]]${natscli_member}\$" "$out"; then
  printf 'ERR: %s holds no %s\n' "$natscli_zip" "$natscli_member" >&2
  exit 3
fi
run "$(shown unzip -o -j "$natscli_zip" "$natscli_member" -d "$bin_dir")" unzip -o -j "$natscli_zip" "$natscli_member" -d "$bin_dir"
readonly nats_bin="$bin_dir/nats"
run "$(shown "$nats_bin" --version)" "$nats_bin" --version
if [[ "$(cat "$out")" != "$natscli_version" ]]; then
  printf 'ERR: the extracted natscli reports %s, not %s\n' "$(cat "$out")" "$natscli_version" >&2
  exit 3
fi

readonly infra_bin="$bin_dir/envoy-infra"
readonly calloutd_bin="$bin_dir/calloutd"
readonly hubconf_bin="$bin_dir/hubconf"
run "$(shown go version)" go version
run "$(shown go -C "$envoy_dir/infra" build -o "$infra_bin" ./cmd/envoy-infra)" \
  go -C "$envoy_dir/infra" build -o "$infra_bin" ./cmd/envoy-infra
if ((rc != 0)); then abort "envoy-infra did not build"; fi
run "$(shown go -C "$envoy_dir" build -o "$calloutd_bin" ./internal/testnats/cmd/calloutd)" \
  go -C "$envoy_dir" build -o "$calloutd_bin" ./internal/testnats/cmd/calloutd
if ((rc != 0)); then abort "calloutd did not build"; fi
run "$(shown go -C "$envoy_dir" build -o "$hubconf_bin" ./internal/testnats/cmd/hubconf)" \
  go -C "$envoy_dir" build -o "$hubconf_bin" ./internal/testnats/cmd/hubconf
if ((rc != 0)); then abort "hubconf did not build"; fi

# calloutd takes -streams-operator-made only where the head holds #6707's change, which step 10
# and its control need.
run "$(shown "$calloutd_bin" -h)" "$calloutd_bin" -h
operator_made=false
if grep -qF -- '-streams-operator-made' "$err"; then operator_made=true; fi
readonly operator_made
readonly no_operator_made="the head's calloutd has no -streams-operator-made (#6707's change is not in the head)"

# --- Identities

# The services calloutd lists, each an account of its own, as BROKER_NATS_SERVICES writes an entry
# (config.ParseNATSServices): the listener, webhook listener and Dispatch kinds name a machine.
readonly service_kinds=(topology jsread listener webhook-listener dispatch daemon)
declare -A service_machine=([topology]=- [jsread]=- [listener]=surface-listener
  [webhook-listener]=surface-webhook-listener [dispatch]=surface-dispatch [daemon]=-)
# Each service's inbox prefix, the one its grant subscribes: natsgrant.TopologyInbox,
# natsgrant.JSReadInbox, and nats.go's own _INBOX, which the listener, webhook listener, Dispatch and
# daemon grants subscribe.
declare -A service_inbox=([topology]=_INBOX_envoy._topology [jsread]=_INBOX_legion_jsread
  [listener]=_INBOX [webhook-listener]=_INBOX [dispatch]=_INBOX [daemon]=_INBOX)

# account is the account of a service kind, or of the unlisted account no entry names.
account() {
  printf 'system:serviceaccount:surface:%s' "$1"
}

# token_file is the -service-tokens file of a kind's account (or the unlisted one) on this cluster.
token_file() {
  printf '%s/tokens/%s' "$cluster_dir" "$(account "$1")"
}

# natscli_argv sets argv to natscli as the identity, through server: a static user (user <grant>)
# by its seed file, or a listed service (service <kind>) as the CONNECT user service with its
# account's token as password, which env_password holds for NATS_PASSWORD, never a word of argv.
natscli_argv() {
  local how=$1 who=$2 server=$3
  argv=("$nats_bin" --no-context --server "$server" --timeout "$nats_timeout")
  env_password=""
  if [[ "$how" == user ]]; then
    argv+=(--nkey "${user_seed[$who]}" --inbox-prefix "${user_inbox[$who]}")
  else
    argv+=(--user service --inbox-prefix "${service_inbox[$who]}")
    env_password=$(<"$(token_file "$who")")
  fi
}

nats_timeout=10s

# nats_as runs natscli as the identity (user <grant> or service <kind>), through the first member,
# where every natscli client of a step connects, so a later publish on that member follows an
# earlier one to each of its subscribers.
nats_as() {
  local how=$1 who=$2 note=""
  shift 2
  natscli_argv "$how" "$who" "${member_url[0]}"
  argv+=("$@")
  local -a envs=("HOME=$run_dir/home")
  if [[ -n "$env_password" ]]; then
    envs+=("NATS_PASSWORD=$env_password")
    note="  # as $who; NATS_PASSWORD holds the token of $(account "$who")"
  else
    note="  # as the static user $who"
  fi
  run "$(shown "${argv[@]}")$note" env "${envs[@]}" "${argv[@]}"
}

# nats_quiet runs natscli as the identity through server and prints its stdout alone, for a wait.
nats_quiet() {
  local how=$1 who=$2 server=$3
  shift 3
  natscli_argv "$how" "$who" "$server"
  argv+=("$@")
  if [[ -n "$env_password" ]]; then
    env HOME="$run_dir/home" NATS_PASSWORD="$env_password" "${argv[@]}" 2>/dev/null </dev/null
  else
    env HOME="$run_dir/home" "${argv[@]}" 2>/dev/null </dev/null
  fi
}

consumer_names=""

# topology runs envoy-infra topology <word> against every member as the identity: service <kind>
# (--token-file of the kind's account), unlisted (--token-file of an account no entry names) or
# user <grant> (--seed-file), with ENVOY_CONSUMER_NAMES set to consumer_names when that is set.
topology() {
  local word=$1 how=$2 who=""
  shift 2
  local -a argv=("$infra_bin" topology "$word" --servers "$servers")
  case "$how" in
    service) who=$1 && shift && argv+=(--token-file "$(token_file "$who")") ;;
    unlisted) argv+=(--token-file "$(token_file unlisted)") ;;
    user) who=$1 && shift && argv+=(--seed-file "${user_seed[$who]}") ;;
  esac
  argv+=("$@")
  local -a envs=()
  if [[ -n "$consumer_names" ]]; then envs=("ENVOY_CONSUMER_NAMES=$consumer_names"); fi
  run "${envs[*]}${envs[*]:+ }$(shown "${argv[@]}")" env "${envs[@]}" "${argv[@]}"
}

# --- Clusters

cluster_dir=""
cluster_keys=""
servers=""
dispatch_pulls=""
calloutd_pid=""
members=()
member_url=()
member_monitor=()
member_conf=()
member_pid=()
declared_streams=()
declare -A user_seed=() user_inbox=() declared_bytes=()

# read_hubconf reads the lines hubconf printed (its package comment lists them).
read_hubconf() {
  local word a b c d
  members=() member_url=() member_monitor=() member_conf=() member_pid=() declared_streams=()
  user_seed=() user_inbox=() declared_bytes=()
  while read -r word a b c d; do
    case "$word" in
      keys) cluster_keys=$a ;;
      user) user_seed[$a]=$b user_inbox[$a]=$c ;;
      member) members+=("$a") member_url+=("$b") member_monitor+=("$c") member_conf+=("$d") ;;
      declared) declared_streams+=("$a") declared_bytes[$a]=$b ;;
      dispatch-pulls-revisions) dispatch_pulls=$a ;;
      *) abort "hubconf printed a line this script does not read: $word $a $b $c $d" ;;
    esac
  done <"$1"
  servers=$(
    IFS=,
    printf '%s' "${member_url[*]}"
  )
}

# await_members waits for each member's ready line; it returns 1 when a member could not bind a port
# hubconf chose, which another program took after hubconf freed it, and aborts on any other end.
await_members() {
  local deadline=$((SECONDS + 60)) i ready log
  while :; do
    ready=0
    for i in "${!members[@]}"; do
      log="$cluster_dir/${members[$i]}.log"
      if grep -q 'address already in use' "$log"; then
        printf 'member %s could not bind a port:\n' "${members[$i]}"
        cat "$log"
        return 1
      fi
      if [[ -z "${running[${member_pid[$i]}]:-}" ]] || ! kill -0 "${member_pid[$i]}" 2>/dev/null; then
        cat "$log"
        abort "member ${members[$i]} ended before it was ready"
      fi
      if grep -q 'Server is ready' "$log"; then ready=$((ready + 1)); fi
    done
    if ((ready == ${#members[@]})); then return 0; fi
    if ((SECONDS >= deadline)); then abort "the members did not log their ready lines within 60 s"; fi
    sleep 0.2
  done
}

# meta_ready: every member names one JetStream meta leader, and that leader counts every other
# member current.
meta_ready() {
  local i leader="" named
  for i in "${!members[@]}"; do
    named=$(curl -fsS --max-time 2 "${member_monitor[$i]}/jsz" | jq -r '.meta_cluster.leader // ""') || return 1
    if [[ -z "$named" || (-n "$leader" && "$named" != "$leader") ]]; then return 1; fi
    leader=$named
  done
  for i in "${!members[@]}"; do
    if [[ "${members[$i]}" == "$leader" ]]; then
      curl -fsS --max-time 2 "${member_monitor[$i]}/jsz" |
        jq -e --argjson n "${#members[@]}" '[.meta_cluster.replicas[]? | select(.current)] | length == $n - 1' >/dev/null
      return
    fi
  done
  return 1
}

# jetstream_answers: a JetStream account info request through member i is answered.
jetstream_answers() {
  nats_quiet user admin "${member_url[$1]}" request '$JS.API.INFO' '' --raw |
    jq -e '.type == "io.nats.jetstream.api.v1.account_info_response"' >/dev/null
}

# reply_routes_ready: every member's routes hold every other member's JetStream reply wildcard,
# _R_.<prefix>.>, which a member makes and sends its routes only at the first JetStream request a
# client sends through it, while that request goes on at once: until a member has heard another's
# wildcard, an answer it sends for a request that entered there can be dropped
# (docs/solutions/testing/a-fresh-nats-cluster-member-drops-the-answer-to-its-first-jetstream-request-until-its-reply-wildcard-is-routed.md,
# testnats' replyRoutesReady).
reply_routes_ready() {
  local i j wildcards routed wildcard
  for i in "${!members[@]}"; do
    wildcards=$(curl -fsS --max-time 2 "${member_monitor[$i]}/subsz?subs=1&acc=%24SYS&limit=100000" |
      jq -r '.subscriptions_list[]?.subject | select(test("^_R_\\.[^.]+\\.>$"))') || return 1
    if [[ -z "$wildcards" ]]; then return 1; fi
    for j in "${!members[@]}"; do
      if ((j == i)); then continue; fi
      routed=$(curl -fsS --max-time 2 "${member_monitor[$j]}/routez?subs=1" | jq -r '.routes[]?.subscriptions_list[]?') || return 1
      while read -r wildcard; do
        if ! grep -qxF -- "$wildcard" <<<"$routed"; then return 1; fi
      done <<<"$wildcards"
    done
  done
}

# write_tokens writes each service kind's token, and the unlisted account's, into this cluster's
# -service-tokens directory: a file named by the account, holding a token of its own.
write_tokens() {
  local kind
  mkdir -p "$cluster_dir/tokens"
  for kind in "${service_kinds[@]}" unlisted; do
    printf 'surface-%s-%s\n' "$kind" "$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')" >"$(token_file "$kind")"
    chmod 600 "$(token_file "$kind")"
  done
}

# start_cluster starts a new cluster called name with the static users of the grants after it, on a
# configuration hubconf writes, and waits until it is ready. A member that could not bind its port
# starts the cluster again on a configuration written anew, at most three times.
start_cluster() {
  local name=$1 attempt i
  shift
  for attempt in 1 2 3; do
    stop_cluster
    cluster_dir="$run_dir/$name-$attempt"
    printf '\n--- cluster %s, attempt %s\n' "$name" "$attempt"
    run "$(shown "$hubconf_bin" -dir "$cluster_dir" "$@")" "$hubconf_bin" -dir "$cluster_dir" "$@"
    if ((rc != 0)); then abort "hubconf could not write cluster $name's configuration"; fi
    read_hubconf "$out"
    for i in "${!members[@]}"; do
      start_process "$cluster_dir/${members[$i]}.log" "$server_bin" -c "${member_conf[$i]}"
      member_pid[i]=$started_pid
      printf '$ %s &  # pid %s, log %s\n' "$(shown "$server_bin" -c "${member_conf[$i]}")" "$started_pid" "$cluster_dir/${members[$i]}.log"
    done
    if await_members; then
      printf 'ready: every member logged its ready line\n'
      await "one JetStream meta leader, which counts every member current" 60 meta_ready
      for i in "${!members[@]}"; do
        await "a JetStream request through ${members[$i]} answered" 30 jetstream_answers "$i"
      done
      await "every member's routes holding every other member's JetStream reply wildcard" 30 reply_routes_ready
      write_tokens
      return 0
    fi
  done
  abort "cluster $name could not bind its ports in three attempts"
}

# stop_cluster stops calloutd and every member of the cluster, printing each one's log.
stop_cluster() {
  local i
  stop_calloutd
  for i in "${!member_pid[@]}"; do
    if [[ -n "${running[${member_pid[$i]}]:-}" ]]; then
      stop_process "${member_pid[$i]}"
      printf 'stopped member %s (pid %s); its log is %s\n' "${members[$i]}" "${member_pid[$i]}" "$cluster_dir/${members[$i]}.log"
    fi
  done
  member_pid=()
}

# callout_reaches_every_member: calloutd's subscription to the authorization subject is on the
# first member and in every other member's routes, so a client that connects to any member is
# answered by it.
callout_reaches_every_member() {
  local j
  curl -fsS --max-time 2 "${member_monitor[0]}/subsz?subs=1&test=%24SYS.REQ.USER.AUTH" | jq -e '.total >= 1' >/dev/null || return 1
  for j in "${!members[@]}"; do
    if ((j == 0)); then continue; fi
    curl -fsS --max-time 2 "${member_monitor[$j]}/routez?subs=1" |
      jq -e --arg s '$SYS.REQ.USER.AUTH' '[.routes[]?.subscriptions_list[]?] | map(select(. == $s)) | length > 0' >/dev/null || return 1
  done
}

calloutd_ready() {
  if [[ -z "${running[$calloutd_pid]:-}" ]] || ! kill -0 "$calloutd_pid" 2>/dev/null; then
    cat "$cluster_dir/calloutd.log"
    abort "calloutd ended before its ready line"
  fi
  grep -qx 'calloutd: ready' "$cluster_dir/calloutd.log"
}

# start_calloutd starts calloutd on the first member, listing the service kinds before -- and taking
# the flags after it, and waits for its ready line and for its subscription to reach every member.
start_calloutd() {
  local -a entries=() flags=()
  while (($# > 0)) && [[ "$1" != -- ]]; do
    entries+=("$1/${service_machine[$1]}/*=$(account "$1")")
    shift
  done
  if (($# > 0)); then
    shift
    flags=("$@")
  fi
  local -a argv=("$calloutd_bin" -keys "$cluster_keys" -nats "${member_url[0]}" -services "${entries[*]}" -service-tokens "$cluster_dir/tokens" "${flags[@]}")
  start_process "$cluster_dir/calloutd.log" "${argv[@]}"
  calloutd_pid=$started_pid
  printf '\n$ %s &  # pid %s, log %s\n' "$(shown "${argv[@]}")" "$calloutd_pid" "$cluster_dir/calloutd.log"
  await "calloutd's ready line" 60 calloutd_ready
  await "calloutd's subscription on every member" 30 callout_reaches_every_member
}

# stop_calloutd stops calloutd and prints its log.
stop_calloutd() {
  if [[ -n "$calloutd_pid" && -n "${running[$calloutd_pid]:-}" ]]; then
    stop_process "$calloutd_pid"
    printf '\nstopped calloutd (pid %s); its log:\n' "$calloutd_pid"
    cat "$cluster_dir/calloutd.log"
  fi
  calloutd_pid=""
}

# stream_settled: the admin reads stream $1 at 3 replicas with a leader and 2 current followers.
stream_settled() {
  nats_quiet user admin "${member_url[0]}" stream info "$1" --json |
    jq -e '.config.num_replicas == 3 and .cluster.leader != null and ([.cluster.replicas[]? | select(.current)] | length) == 2' >/dev/null
}

# consumer_settled: the admin reads the durable with a leader and 2 current followers.
consumer_settled() {
  nats_quiet user admin "${member_url[0]}" consumer info ENVOY_CI_REVISIONS dispatch-ci-revisions --json |
    jq -e '.cluster.leader != null and ([.cluster.replicas[]? | select(.current)] | length) == 2' >/dev/null
}

# settle waits for every declared stream's copies, and in the fixed mode the durable's, as the
# topology tests do after an apply, before a step reads them.
settle() {
  local stream
  for stream in "${declared_streams[@]}"; do
    await "stream $stream holding 3 settled copies" 30 stream_settled "$stream"
  done
  if [[ "$1" == fixed ]]; then
    await "consumer dispatch-ci-revisions holding 3 settled copies" 30 consumer_settled
  fi
}

# --- Requests the steps share

# The lines an apply prints for the five items of the table, in its order.
readonly made_lines=(
  "made stream ENVOY_CI_REVISIONS"
  "made consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS"
  "made stream KV_envoy_listener"
  "made stream ENVOY_MEASURE"
  "made stream KV_legion_tasks"
)
readonly owed_line="consumer dispatch-ci-revisions on stream ENVOY_CI_REVISIONS is owed to its fresh-mode creator, Dispatch"

# The five fixed-mode requests of R7 on the revisions stream, by their subjects.
readonly create_subject='$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.dispatch-ci-revisions.envoy.ci.revisions.>'
readonly pull_subject='$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_REVISIONS.dispatch-ci-revisions'
readonly direct_subject='$JS.API.DIRECT.GET.ENVOY_CI_REVISIONS'
readonly get_subject='$JS.API.STREAM.MSG.GET.ENVOY_CI_REVISIONS'
readonly delete_subject='$JS.API.CONSUMER.DELETE.ENVOY_CI_REVISIONS.dispatch-ci-revisions'

# admin_update sets, as the admin, the stream's configuration to what the jq filter makes of the
# configuration the hub holds, with a raw STREAM.UPDATE: natscli's own edit asks for a confirmation.
admin_update() {
  local what=$1 stream=$2 filter=$3 config
  nats_as user admin stream info "$stream" --json
  config=$(jq -c ".config | $filter" "$out") || {
    fault "$what: the admin could not read $stream"
    return
  }
  nats_as user admin request "\$JS.API.STREAM.UPDATE.$stream" "$config" --raw
  want_json "$what: the admin's update of $stream was not taken" '.type == "io.nats.jetstream.api.v1.stream_update_response" and .error == null'
}

# jsread_bytes: the jsread service reads the stream's byte limit as bytes.
jsread_bytes() {
  nats_as service jsread stream info "$2" --json
  want_rc "$1: jsread's info of $2" 0
  want_json "$1: $2's byte limit reads other than $3" '.config.max_bytes == $b' --argjson b "$3"
}

# revision_sha is a 40-hex commit of revision n.
revision_sha() {
  printf 'surface revision %s' "$1" | sha256sum | cut -c1-40
}

# publish_revision publishes a revision as the revisions user with a JetStream publish (a request
# whose answer is the stream's acknowledgement), and sets published_seq to its stream sequence.
publish_revision() {
  local what=$1 subject=$2 payload=$3
  nats_as user revisions request "$subject" "$payload" --raw
  published_seq=$(jq -r 'select(.stream == "ENVOY_CI_REVISIONS" and .error == null) | .seq' "$out" 2>/dev/null || true)
  if ((rc != 0)) || [[ ! "$published_seq" =~ ^[0-9]+$ ]]; then
    fault "$what: the stream did not acknowledge $subject"
  fi
}

# stored_count sets count to the revisions stream's message count as the jsread service reads it.
stored_count() {
  nats_as service jsread stream info ENVOY_CI_REVISIONS --json
  count=$(jq -r '.state.messages' "$out" 2>/dev/null || true)
}

# await_count reads the count as the jsread service until it is want, at most 20 times half a second
# apart: an acknowledgement or a consumer's delete leaves the stream a moment after it is sent.
await_count() {
  local want=$1 try
  for try in $(seq 20); do
    stored_count
    if [[ "$count" == "$want" ]]; then return 0; fi
    sleep 0.5
  done
  return 1
}

# background_sub starts natscli's subscribe of subject as the identity through the first member, in
# the background, with its output in log; bg_pid is its pid.
background_sub() {
  local how=$1 who=$2 log=$3
  shift 3
  natscli_argv "$how" "$who" "${member_url[0]}"
  argv+=(subscribe "$@")
  local -a envs=("HOME=$run_dir/home")
  if [[ -n "$env_password" ]]; then envs+=("NATS_PASSWORD=$env_password"); fi
  start_process "$log" env "${envs[@]}" "${argv[@]}"
  bg_pid=$started_pid
  printf '\n$ %s &  # as %s, pid %s\n' "$(shown "${argv[@]}")" "$who" "$bg_pid"
}

# await_marker publishes subject as the admin until the subscription whose output log holds
# receives it, at most 20 times: proof the subscription reached the server before what follows.
await_marker() {
  local subject=$1 log=$2 try
  for try in $(seq 20); do
    nats_as user admin publish "$subject" "surface marker"
    sleep 0.25
    if grep -qF -- "Received on \"$subject\"" "$log"; then return 0; fi
  done
  return 1
}

# stop_sub stops a background subscription and prints its whole output.
stop_sub() {
  local name=$1 pid=$2 log=$3
  stop_process "$pid"
  printf '\nstopped %s (pid %s, exit status %s after the signal); its output:\n' "$name" "$pid" "$stopped_rc"
  cat "$log"
}

# consumer_body is a valid create of the durable as the hub holds it, read by the jsread service: a
# create that names the existing durable with its own configuration, which interest retention also
# takes, as it refuses a second consumer with an overlapping filter.
consumer_body() {
  nats_as service jsread consumer info ENVOY_CI_REVISIONS dispatch-ci-revisions --json
  body=$(jq -c '{stream_name: "ENVOY_CI_REVISIONS", config: .config}' "$out" 2>/dev/null || true)
  if [[ -z "$body" ]]; then fault "the jsread service could not read the durable's configuration"; fi
}

# apply_as_topology applies as the topology service, requires the five lines, and settles.
apply_as_topology() {
  topology apply service topology
  want_rc "$1: apply" 0
  want_lines "$1: apply" "${made_lines[@]}"
  settle fixed
}

# --- Steps

step_1() {
  printf '\n=== step 1: as the topology service, apply, then check, then apply again\n'
  topology apply service topology
  want_rc "the first apply" 0
  want_lines "the first apply" "${made_lines[@]}"
  settle fixed
  topology check service topology
  want_rc "check" 0
  want_lines "check"
  topology apply service topology
  want_rc "the second apply" 0
  want_lines "the second apply"
  verdict "step 1"
}

step_2() {
  printf '\n=== step 2: as the jsread service, read the info of the four stores and of the durable\n'
  local copies='.config.num_replicas == 3 and .config.storage == "file" and .cluster.leader != null and (.cluster.replicas | length) == 2'
  nats_as service jsread stream info ENVOY_CI_REVISIONS --json
  want_rc "ENVOY_CI_REVISIONS's info" 0
  want_json "ENVOY_CI_REVISIONS is not on 3 copies on file storage" "$copies"
  want_json "ENVOY_CI_REVISIONS's subjects are not envoy.ci.revisions.>" '.config.subjects == ["envoy.ci.revisions.>"]'
  want_json "ENVOY_CI_REVISIONS's retention is not interest" '.config.retention == "interest"'
  want_json "ENVOY_CI_REVISIONS does not discard new" '.config.discard == "new"'
  want_json "ENVOY_CI_REVISIONS has an age limit" '.config.max_age == 0'
  want_json "ENVOY_CI_REVISIONS's duplicate window is not 2 minutes" '.config.duplicate_window == 120000000000'
  want_json "ENVOY_CI_REVISIONS's byte limit is not the head's ${declared_bytes[ENVOY_CI_REVISIONS]}" '.config.max_bytes == $b' --argjson b "${declared_bytes[ENVOY_CI_REVISIONS]}"
  want_json "ENVOY_CI_REVISIONS lacks the metadata key envoy.topology.version" '(.config.metadata["envoy.topology.version"] // "") != ""'
  want_json "ENVOY_CI_REVISIONS lacks the metadata key envoy.topology.inputs" '(.config.metadata["envoy.topology.inputs"] // "") != ""'
  nats_as service jsread stream info KV_envoy_listener --json
  want_rc "KV_envoy_listener's info" 0
  want_json "KV_envoy_listener is not on 3 copies on file storage" "$copies"
  want_json "KV_envoy_listener's history is not 1" '.config.max_msgs_per_subject == 1'
  want_json "KV_envoy_listener's age is not 20 minutes" '.config.max_age == 1200000000000'
  nats_as service jsread stream info ENVOY_MEASURE --json
  want_rc "ENVOY_MEASURE's info" 0
  want_json "ENVOY_MEASURE is not on 3 copies on file storage" "$copies"
  want_json "ENVOY_MEASURE's subjects are not envoy-measure.>" '.config.subjects == ["envoy-measure.>"]'
  want_json "ENVOY_MEASURE's retention is not limits" '.config.retention == "limits"'
  want_json "ENVOY_MEASURE's byte limit is not 1 MiB" '.config.max_bytes == 1048576'
  nats_as service jsread stream info KV_legion_tasks --json
  want_rc "KV_legion_tasks's info" 0
  want_json "KV_legion_tasks is not on 3 copies on file storage" "$copies"
  want_json "KV_legion_tasks's history is not 1" '.config.max_msgs_per_subject == 1'
  want_json "KV_legion_tasks has a byte limit" '.config.max_bytes <= 0'
  nats_as service jsread consumer info ENVOY_CI_REVISIONS dispatch-ci-revisions --json
  want_rc "the durable's info" 0
  want_json "dispatch-ci-revisions is no durable pull consumer" '.config.durable_name == "dispatch-ci-revisions" and (.config.deliver_subject // "") == ""'
  want_json "dispatch-ci-revisions does not acknowledge explicitly" '.config.ack_policy == "explicit"'
  want_json "dispatch-ci-revisions's filter is not envoy.ci.revisions.>" '(.config.filter_subject // "") == "envoy.ci.revisions.>" or (.config.filter_subjects // []) == ["envoy.ci.revisions.>"]'
  want_json "dispatch-ci-revisions's acknowledgement wait is not 2 minutes" '.config.ack_wait == 120000000000'
  want_json "dispatch-ci-revisions has a redelivery limit" '(.config.max_deliver // -1) <= 0'
  want_json "dispatch-ci-revisions is not on 3 copies on file storage" '.config.num_replicas == 3 and (.config.mem_storage // false) == false and (.cluster.replicas | length) == 2'
  verdict "step 2"
}

step_3() {
  printf '\n=== step 3: drift of ENVOY_MEASURE, as the admin, and what check and apply do about it\n'
  local lowered="stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576"
  local raised="stream ENVOY_MEASURE: max_bytes is 2097152, declared 1048576"
  admin_update "the 512 KiB limit and the source" ENVOY_MEASURE '.max_bytes = 524288 | .sources = [{name: "KV_legion_tasks"}]'
  topology check service topology
  want_rc "the first check" 1
  if [[ "$(grep -c '' "$out" || true)" != 2 ]] ||
    ! grep -qxF -- "$lowered" "$out" ||
    ! grep -qxE -- '^stream ENVOY_MEASURE: sources is .*KV_legion_tasks.*, declared none$' "$out"; then
    fault "the first check did not print exactly the byte-limit line and the source line"
  fi
  topology apply service topology
  want_rc "the apply" 0
  if [[ "$(grep -c '' "$out" || true)" != 2 ]] ||
    ! grep -qxF -- "stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576" "$out" ||
    ! grep -qxE -- '^stream ENVOY_MEASURE: set sources from .*KV_legion_tasks.* to none$' "$out"; then
    fault "the apply did not print exactly the two changes"
  fi
  topology check service topology
  want_rc "the check after the apply" 0
  want_lines "the check after the apply"
  admin_update "the 2 MiB limit" ENVOY_MEASURE '.max_bytes = 2097152'
  topology apply service topology
  want_rc "the apply after the raise" 1
  want_lines "the apply after the raise"
  want_err_has "the apply after the raise" "$raised"
  topology check service topology
  want_rc "the check after the raise" 1
  want_lines "the check after the raise" "$raised"
  jsread_bytes "after the raise" ENVOY_MEASURE 2097152
  admin_update "the restored 1 MiB limit" ENVOY_MEASURE '.max_bytes = 1048576'
  topology check service topology
  want_rc "the check after the restore" 0
  want_lines "the check after the restore"
  verdict "step 3"
}

step_4() {
  printf '\n=== %s\n' "step 4: 10 revisions kept with no reader, then pulled and acknowledged on the revisions user's own inbox"
  local n subject pull_inbox listener_log reader_log listener_pid reader_pid
  local -a subjects=()
  for n in $(seq 10); do
    subject="envoy.ci.revisions.rig.repo.$(revision_sha "$n")"
    subjects+=("$subject")
    publish_revision "revision $n" "$subject" "{\"revision\":$n}"
  done
  stored_count
  if [[ "$count" != 10 ]]; then fault "the count with no reader connected is ${count:-unread}, not 10"; fi

  listener_log="$run_dir/commands/step4-listener-sub.log"
  background_sub service listener "$listener_log" '_INBOX.>'
  listener_pid=$bg_pid
  if ! await_marker _INBOX.surface-ready "$listener_log"; then fault "the listener's _INBOX.> subscription never received the admin's marker"; fi

  pull_inbox="${user_inbox[revisions]}.surface-pull"
  reader_log="$run_dir/commands/step4-reader-sub.log"
  background_sub user revisions "$reader_log" "$pull_inbox" --ack
  reader_pid=$bg_pid
  if ! await_marker "$pull_inbox" "$reader_log"; then fault "the revisions user's subscription of $pull_inbox never received the admin's marker"; fi
  nats_as user revisions publish "$pull_subject" '{"batch":10,"expires":30000000000}' --reply "$pull_inbox"
  want_rc "the pull" 0
  local try received=0
  for try in $(seq 60); do
    received=$(grep -c 'Received on "envoy\.ci\.revisions\.' "$reader_log" || true)
    if ((received >= 10)); then break; fi
    sleep 0.5
  done
  sleep 1
  stop_sub "the revisions user's subscription" "$reader_pid" "$reader_log"
  local got want
  got=$(grep -o 'Received on "envoy\.ci\.revisions\.[^"]*"' "$reader_log" | sed 's/^Received on "//; s/"$//' | sort || true)
  want=$(printf '%s\n' "${subjects[@]}" | sort)
  if [[ "$got" != "$want" ]]; then
    fault "the revisions user received $(grep -c . <<<"$got" || true) revision(s), not exactly the 10 published"
  fi
  if ! await_count 0; then fault "the count after the acknowledgements is ${count:-unread}, not 0"; fi

  if ! await_marker _INBOX.surface-done "$listener_log"; then fault "the listener's subscription never received the closing marker"; fi
  stop_sub "the listener's _INBOX.> subscription" "$listener_pid" "$listener_log"
  local seen
  seen=$(grep 'Received on "' "$listener_log" | grep -cvF -e 'Received on "_INBOX.surface-ready"' -e 'Received on "_INBOX.surface-done"' || true)
  if [[ "$seen" != 0 ]]; then fault "the listener's _INBOX.> subscription received $seen message(s) besides the admin's markers"; fi
  verdict "step 4"
}

step_5() {
  printf '\n=== step 5: four serving services send the five fixed-mode requests of R7\n'
  local payload kind
  payload="surface-known-revision-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  publish_revision "the known revision" "envoy.ci.revisions.rig.repo.$(revision_sha known)" "$payload"
  local seq=$published_seq
  printf 'the known revision is stream sequence %s\n' "$seq"
  consumer_body
  printf 'natsgrant.Dispatch at the head %s the pull of dispatch-ci-revisions (hubconf: dispatch-pulls-revisions %s)\n' \
    "$([[ "$dispatch_pulls" == true ]] && printf holds || printf 'holds no')" "$dispatch_pulls"
  nats_timeout=2s
  for kind in listener webhook-listener dispatch daemon; do
    nats_as service "$kind" request "$create_subject" "$body" --raw
    want_refused "$kind's consumer create" "$create_subject"
    nats_as service "$kind" request "$pull_subject" '{"batch":1,"expires":1000000000}' --raw
    if [[ "$kind" == dispatch && "$dispatch_pulls" == true ]]; then
      if [[ "$(cat "$out")" != "$payload" ]]; then fault "the dispatch service's pull did not return the known payload"; fi
    else
      want_refused "$kind's pull" "$pull_subject"
    fi
    nats_as service "$kind" request "$direct_subject" "{\"seq\":$seq}" --raw
    want_refused "$kind's direct get" "$direct_subject"
    nats_as service "$kind" request "$get_subject" "{\"seq\":$seq}" --raw
    want_refused "$kind's stored-message get" "$get_subject"
    nats_as service "$kind" request "$delete_subject" '' --raw
    want_refused "$kind's consumer delete" "$delete_subject"
  done
  nats_timeout=10s
  verdict "step 5"
}

step_6() {
  printf '\n=== step 6: as an unlisted account, apply --admit-wait 1m, timed\n'
  topology apply unlisted --admit-wait 1m
  printf 'measured: %s s\n' "$elapsed"
  want_rc "the apply" 1
  want_between "the apply" 60 75
  want_err_has "the apply" "Authorization Violation"
  verdict "step 6"
}

step_7() {
  printf '\n=== step 7: calloutd restarted with -refuse-services-for 25s; check --admit-wait 1m at once, timed\n'
  stop_calloutd
  start_calloutd "${service_kinds[@]}" -- -refuse-services-for 25s
  topology check service topology --admit-wait 1m
  printf 'measured: %s s\n' "$elapsed"
  local -a stamps=()
  local line
  while read -r line; do
    stamps+=("$(date -d "${line%% *}" +%s.%N)")
  done < <(grep -E '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9:.]+Z refused: ' "$err" || true)
  printf 'refusals logged: %s\n' "${#stamps[@]}"
  if ((${#stamps[@]} < 2 || ${#stamps[@]} > 3)); then fault "the log shows ${#stamps[@]} refusal(s), not 2 or 3"; fi
  local i gap
  for ((i = 1; i < ${#stamps[@]}; i++)); do
    gap=$(awk -v a="${stamps[i - 1]}" -v b="${stamps[i]}" 'BEGIN { printf "%.3f", b - a }')
    printf 'refusal %s came %s s after refusal %s\n' "$((i + 1))" "$gap" "$i"
    if ! awk -v g="$gap" 'BEGIN { exit !(g >= 9 && g <= 11) }'; then fault "refusals $i and $((i + 1)) are $gap s apart, not about 10"; fi
  done
  want_rc "the check" 0
  want_between "the check" 0 40
  verdict "step 7"
}

step_8() {
  printf '\n=== step 8: on a new cluster with no store, as the seeded user, apply, then check\n'
  topology apply user topology
  want_rc "the apply" 0
  want_lines "the apply" "${made_lines[@]}"
  settle fixed
  topology check user topology
  want_rc "the check" 0
  want_lines "the check"
  verdict "step 8"
}

step_9() {
  printf '\n=== step 9: the topology service sends a STREAM.UPDATE of ENVOY_NOTIFICATIONS\n'
  nats_as user admin request '$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS' \
    '{"name":"ENVOY_NOTIFICATIONS","subjects":["notifications.>"],"storage":"file","num_replicas":3}' --raw
  want_json "the admin could not make ENVOY_NOTIFICATIONS" '.type == "io.nats.jetstream.api.v1.stream_create_response" and .error == null'
  local update
  update=$(jq -c '.config | .max_msgs = 1' "$out" 2>/dev/null || true)
  if [[ -z "$update" ]]; then update='{"name":"ENVOY_NOTIFICATIONS","subjects":["notifications.>"],"max_msgs":1}'; fi
  nats_timeout=2s
  nats_as service topology request '$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS' "$update" --raw
  nats_timeout=10s
  want_refused "the topology service's update" '$JS.API.STREAM.UPDATE.ENVOY_NOTIFICATIONS'
  verdict "step 9"
}

step_10() {
  printf '\n=== step 10: calloutd with -streams-operator-made\n'
  if [[ "$operator_made" != true ]]; then
    skipped "step 10" "$no_operator_made"
    return
  fi
  stop_calloutd
  start_calloutd "${service_kinds[@]}" -- -streams-operator-made
  admin_update "the 512 KiB limit" ENVOY_MEASURE '.max_bytes = 524288'
  topology check service topology
  want_rc "the check" 1
  want_lines "the check" "stream ENVOY_MEASURE: max_bytes is 524288, declared 1048576"
  topology apply service topology
  want_rc "the apply" 1
  want_err_has "the apply" 'Permissions Violation for Publish to "$JS.API.STREAM.UPDATE.ENVOY_MEASURE"'
  jsread_bytes "after the apply" ENVOY_MEASURE 524288
  admin_update "the restored 1 MiB limit" ENVOY_MEASURE '.max_bytes = 1048576'
  verdict "step 10"
}

step_11() {
  printf '\n=== step 11: on a new cluster, as the topology service with ENVOY_CONSUMER_NAMES=fresh\n'
  consumer_names=fresh
  topology apply service topology
  want_rc "the apply" 0
  want_lines "the apply" "made stream ENVOY_CI_REVISIONS" "made stream KV_envoy_listener" "made stream ENVOY_MEASURE" "made stream KV_legion_tasks"
  settle fresh
  topology check service topology
  want_rc "the check" 0
  want_lines "the check" "$owed_line"
  consumer_names=""
  nats_as service jsread consumer ls ENVOY_CI_REVISIONS --json
  want_rc "jsread's consumer list" 0
  want_json "ENVOY_CI_REVISIONS's consumer list is not empty" 'length == 0'
  consumer_names=Fresh
  topology check service topology
  consumer_names=""
  want_rc "the check with Fresh" 2
  want_err_has "the check with Fresh" "ENVOY_CONSUMER_NAMES"
  want_err_has "the check with Fresh" '"Fresh"'
  verdict "step 11"
}

# --- Controls, each on a cluster of its own

control_no_topology_entry() {
  printf '\n=== control no-topology-entry: step 1 on a cluster whose calloutd lists no topology entry\n'
  start_cluster no-topology-entry admin
  start_calloutd jsread listener webhook-listener dispatch daemon
  topology apply service topology --admit-wait 30s
  printf 'measured: %s s\n' "$elapsed"
  want_rc "the apply" 1
  want_between "the apply" 30 45
  want_err_has "the apply" "Authorization Violation"
  nats_as user admin request '$JS.API.STREAM.NAMES' '' --raw
  want_json "a store exists after the refused apply" '(.total == 0) and ((.streams // []) | length == 0)'
  verdict "control no-topology-entry"
}

control_admin_reads() {
  printf '\n=== control admin-reads: step 5 as the admin, with the known revision unacknowledged\n'
  start_cluster admin-reads admin revisions
  start_calloutd "${service_kinds[@]}"
  apply_as_topology "setup"
  local payload
  payload="surface-known-revision-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  publish_revision "the known revision" "envoy.ci.revisions.rig.repo.$(revision_sha known)" "$payload"
  local seq=$published_seq
  consumer_body
  nats_as user admin request "$create_subject" "$body" --raw
  want_json "the admin's consumer create returned no valid consumer information" \
    '.type == "io.nats.jetstream.api.v1.consumer_create_response" and .error == null and .config.durable_name == "dispatch-ci-revisions"'
  nats_as user admin request "$pull_subject" '{"batch":1,"expires":5000000000}' --raw
  if [[ "$(cat "$out")" != "$payload" ]]; then fault "the admin's pull did not return the known payload"; fi
  nats_as user admin request "$get_subject" "{\"seq\":$seq}" --raw
  want_json "the admin's stored-message get did not return the known payload" \
    '.error == null and .message.seq == $s and (.message.data | @base64d) == $p' --argjson s "${seq:-0}" --arg p "$payload"
  verdict "control admin-reads"
}

control_direct_get() {
  printf '\n=== %s\n' "control direct-get: with direct gets allowed on ENVOY_CI_REVISIONS, the admin's direct get and the listener's"
  start_cluster direct-get admin
  start_calloutd "${service_kinds[@]}"
  apply_as_topology "setup"
  admin_update "direct gets allowed" ENVOY_CI_REVISIONS '.allow_direct = true'
  local payload try
  payload="surface-known-revision-$(od -An -N8 -tx1 /dev/urandom | tr -d ' \n')"
  nats_as user admin request "envoy.ci.revisions.rig.repo.$(revision_sha known)" "$payload" --raw
  local seq
  seq=$(jq -r '.seq' "$out" 2>/dev/null || true)
  if [[ ! "$seq" =~ ^[0-9]+$ ]]; then fault "the stream did not acknowledge the admin's revision"; fi
  # Each copy subscribes the direct get subject once it applies the update.
  for _ in $(seq 10); do
    nats_as user admin request "$direct_subject" "{\"seq\":${seq:-0}}" --raw
    if [[ "$(cat "$out")" == "$payload" ]]; then break; fi
    sleep 0.5
  done
  if [[ "$(cat "$out")" != "$payload" ]]; then fault "the admin's direct get did not return the known payload"; fi
  nats_timeout=2s
  nats_as service listener request "$direct_subject" "{\"seq\":${seq:-0}}" --raw
  nats_timeout=10s
  want_refused "the listener's direct get" "$direct_subject"
  verdict "control direct-get"
}

control_no_consumer() {
  printf '\n=== control no-consumer: step 4 with the durable deleted before the publish\n'
  start_cluster no-consumer admin revisions
  start_calloutd "${service_kinds[@]}"
  apply_as_topology "setup"
  nats_as user admin request "$delete_subject" '' --raw
  want_json "the admin's delete of the durable did not succeed" '.success == true'
  local n
  for n in $(seq 10); do
    publish_revision "revision $n" "envoy.ci.revisions.rig.repo.$(revision_sha "$n")" "{\"revision\":$n}"
  done
  stored_count
  if [[ "$count" != 0 ]]; then fault "the first count is ${count:-unread}, not 0"; fi
  verdict "control no-consumer"
}

control_admin_delete() {
  printf '\n=== control admin-delete: the admin deletes the durable that holds an unacknowledged revision\n'
  start_cluster admin-delete admin revisions
  start_calloutd "${service_kinds[@]}"
  apply_as_topology "setup"
  publish_revision "the revision" "envoy.ci.revisions.rig.repo.$(revision_sha known)" '{"revision":"known"}'
  local pending=""
  # The server raises a consumer's pending count a moment after it acknowledges the publish.
  for _ in $(seq 20); do
    nats_as service jsread consumer info ENVOY_CI_REVISIONS dispatch-ci-revisions --json
    pending=$(jq -r '.num_pending' "$out" 2>/dev/null || true)
    if [[ "$pending" == 1 ]]; then break; fi
    sleep 0.5
  done
  if [[ "$pending" != 1 ]]; then fault "the durable's pending count is ${pending:-unread}, not 1"; fi
  nats_as user admin request "$delete_subject" '' --raw
  want_json "the admin's delete of the durable did not answer success" '.type == "io.nats.jetstream.api.v1.consumer_delete_response" and .success == true and .error == null'
  if ! await_count 0; then fault "the stored-message count after the delete is ${count:-unread}, not 0"; fi
  verdict "control admin-delete"
}

control_seed_without_consumer_create() {
  printf '\n=== control seed-without-consumer-create: step 8 as a user holding Topology() less CONSUMER.CREATE\n'
  start_cluster seed-without-consumer-create admin topology-without-consumer-create
  topology apply user topology-without-consumer-create
  want_rc "the apply" 1
  want_err_has "the apply" 'Permissions Violation for Publish to "$JS.API.CONSUMER.CREATE.ENVOY_CI_REVISIONS.dispatch-ci-revisions'
  verdict "control seed-without-consumer-create"
}

control_no_operator_made() {
  printf '\n=== control no-operator-made: step 10 without -streams-operator-made\n'
  if [[ "$operator_made" != true ]]; then
    skipped "control no-operator-made" "$no_operator_made"
    return
  fi
  start_cluster no-operator-made admin
  start_calloutd "${service_kinds[@]}"
  apply_as_topology "setup"
  admin_update "the 512 KiB limit" ENVOY_MEASURE '.max_bytes = 524288'
  topology apply service topology
  want_rc "the apply" 0
  want_lines "the apply" "stream ENVOY_MEASURE: set max_bytes from 524288 to 1048576"
  jsread_bytes "after the apply" ENVOY_MEASURE 1048576
  verdict "control no-operator-made"
}

control_fixed_mode() {
  printf '\n=== control fixed-mode: step 11 with ENVOY_CONSUMER_NAMES unset\n'
  start_cluster fixed-mode admin
  start_calloutd "${service_kinds[@]}"
  topology apply service topology
  want_rc "the apply" 0
  want_lines "the apply" "${made_lines[@]}"
  settle fixed
  nats_as service jsread consumer ls ENVOY_CI_REVISIONS --json
  want_rc "jsread's consumer list" 0
  want_json "ENVOY_CI_REVISIONS's consumer list does not hold dispatch-ci-revisions" \
    '[.[]? | if type == "string" then . else (.name // .config.durable_name // empty) end] | map(select(. == "dispatch-ci-revisions")) | length == 1'
  verdict "control fixed-mode"
}

# --- The run

if [[ -n "$control" ]]; then
  if [[ "$control" == all ]]; then
    words=("${control_words[@]}")
  else
    words=("$control")
  fi
  for word in "${words[@]}"; do
    "control_${word//-/_}"
    stop_cluster
  done
  summary
fi

start_cluster surface admin revisions topology
start_calloutd "${service_kinds[@]}"
step_1
step_2
step_3
step_4
step_5
step_6
step_7
start_cluster seeded admin revisions topology
start_calloutd "${service_kinds[@]}"
step_8
step_9
step_10
start_cluster fresh admin revisions topology
start_calloutd "${service_kinds[@]}"
step_11
stop_cluster
summary
