# shellcheck shell=bash

PROJECT_KEY_PATTERN='[A-Z][A-Z0-9]{1,9}'
ISSUE_KEY_PATTERN="$PROJECT_KEY_PATTERN-[1-9][0-9]*"

die() {
  printf '%s: %s\n' "${0##*/}" "$*" >&2
  if declare -F die_context >/dev/null; then die_context "$*"; fi
  if [ -n "${LOADTEST_DIE_FILE:-}" ]; then
    { printf '%s: %s\n' "${0##*/}" "$*" >"$LOADTEST_DIE_FILE"; } 2>/dev/null || true
  fi
  exit 1
}

note() { printf '%s: %s\n' "${0##*/}" "$*" >&2 || :; }

abs_file() {
  [ -f "$2" ] || die "$1 names $2, which is not a file"
  printf '%s/%s\n' "$(cd -- "$(dirname -- "$2")" && pwd -P)" "$(basename -- "$2")"
}

sha256_of() { sha256sum -- "$1" | cut -d' ' -f1; }

joined_sha256() { cat -- "$@" | sha256sum | cut -d' ' -f1; }

print_header() {
  sed -n '2,/^set -euo/p' "$0" | sed '$d; s/^# \{0,1\}//'
}

help_text() {
  print_header
  exit 0
}

usage() {
  print_header >&2
  exit 2
}

resolve_paths() {
  SRC=${LOADTEST_SRC:-$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../../.." && pwd -P)}
  ROOT=${LOADTEST_ROOT:-${TMPDIR:-/tmp}/dispatch-loadtest}
  mkdir -p -- "$ROOT"
  ROOT=$(cd -- "$ROOT" && pwd -P)
  export LOADTEST_SRC=$SRC LOADTEST_ROOT=$ROOT
  DISPATCH_SRC=${LOADTEST_DISPATCH_SRC:-$SRC}
}

recorded_pg_bindir() {
  jq -r '.pg_bindir // empty' "$ROOT/stack.json" || die "cannot read $ROOT/stack.json"
}

is_pg18_version() {
  [[ $1 =~ PostgreSQL\)?[[:space:]]+18([.[:space:]]|$) ]]
}

pg_bindir() {
  local bin=${LOADTEST_PG_BINDIR:-}
  if [ -z "$bin" ] && [ -f "$ROOT/stack.json" ]; then
    bin=$(recorded_pg_bindir) || exit 1
  fi
  bin=${bin:-/usr/lib/postgresql/18/bin}
  if [ -d "$bin" ]; then
    (cd -- "$bin" && pwd -P)
  else
    printf '%s\n' "$bin"
  fi
}

check_pg_data() {
  local bin=$1 data=$ROOT/pg/data recorded="" version="" major
  local transition="Keep this root unchanged. Use a fresh LOADTEST_ROOT with stack.sh setup, start and seed, or perform a logical dump/restore upgrade into a separate PostgreSQL 18 root. Do not reuse this data directory."
  if [ -f "$data/PG_VERSION" ]; then
    major=$(cat -- "$data/PG_VERSION")
    [ "$major" = 18 ] ||
      die "$data holds PostgreSQL $major data, but this stack requires PostgreSQL 18. $transition"
  fi
  [ -f "$ROOT/stack.json" ] || return 0
  recorded=$(recorded_pg_bindir) || exit 1
  version=$(jq -r '.postgres_version // empty' "$ROOT/stack.json") || die "cannot read $ROOT/stack.json"
  if [ -n "$version" ] && ! is_pg18_version "$version"; then
    die "$ROOT/stack.json records $version, not PostgreSQL 18. $transition"
  fi
  if [ -z "$recorded" ]; then
    [ ! -f "$data/PG_VERSION" ] ||
      die "$ROOT/stack.json records no native Postgres installation for $data. $transition"
    return 0
  fi
  if [ -d "$recorded" ]; then recorded=$(cd -- "$recorded" && pwd -P); fi
  [ "$recorded" = "$bin" ] ||
    die "$ROOT/stack.json records pg_bindir=$recorded, but LOADTEST_PG_BINDIR selects $bin. Unset the override to use the recorded installation."
}

pg_tool() {
  local bin=$1 tool=$2 version
  [ -x "$bin/$tool" ] ||
    die "no executable $bin/$tool. Install native PostgreSQL 18 with its clients, vector, btree_gin and pg_textsearch 1.5.1, or set LOADTEST_PG_BINDIR before setup. No system-client fallback is used."
  version=$("$bin/$tool" --version) || die "cannot read the version of $bin/$tool"
  is_pg18_version "$version" ||
    die "$bin/$tool reports '$version', not PostgreSQL 18. Select one PostgreSQL 18 installation for the server and all clients."
  printf '%s\n' "$bin/$tool"
}

# make_request_roles WRITER... makes the roles of Dispatch's migrations (request-roles.sql) in the
# server that WRITER, a command that takes one SQL text as its last argument, writes to. Without them
# pg_restore fails at the dump's first row policy, and a later migration at its first grant.
make_request_roles() {
  local text
  text=$(cat -- "$(dirname -- "${BASH_SOURCE[0]}")/request-roles.sql") || die "reading request-roles.sql failed"
  "$@" "$text" >/dev/null || die "making the roles of Dispatch's migrations failed"
}

sql_dispatch() {
  local bin psql port
  bin=$(pg_bindir) || return 1
  check_pg_data "$bin"
  psql=$(pg_tool "$bin" psql) || return 1
  port=$(jq -er .ports.postgres "$ROOT/stack.json") || die "$ROOT/stack.json names no .ports.postgres"
  env -i PATH=/usr/local/bin:/usr/bin:/bin HOME="$ROOT/home" TMPDIR="$ROOT/tmp" PGOPTIONS=--client-min-messages=warning \
    "$psql" -X -q -v ON_ERROR_STOP=1 -h 127.0.0.1 -p "$port" -U postgres -d dispatch "$@"
}


PORT_KEYS=(postgres proxy proxy_stats nats nats_monitor listener dispatch pprof metrics envoy_proxy)
declare -A PORT_VAR=(
  [postgres]=LOADTEST_PG_PORT [proxy]=LOADTEST_PROXY_PORT [proxy_stats]=LOADTEST_PROXY_STATS_PORT
  [nats]=LOADTEST_NATS_PORT [nats_monitor]=LOADTEST_NATS_MONITOR_PORT
  [listener]=LOADTEST_LISTENER_PORT [dispatch]=LOADTEST_DISPATCH_PORT
  [pprof]=LOADTEST_PPROF_PORT [metrics]=LOADTEST_METRICS_PORT
  [envoy_proxy]=LOADTEST_ENVOY_PROXY_PORT
)
declare -A PORT_OFFSET=(
  [postgres]=0 [proxy]=1 [nats]=2 [nats_monitor]=3 [listener]=4 [dispatch]=5 [pprof]=6 [metrics]=7
  [proxy_stats]=8 [envoy_proxy]=9
)
PORT_BASE_DEFAULT=10000
PORT_STRIDE=10
PORT_BLOCKS=200

port_block() {
  local hex
  hex=$(printf '%s' "$1" | sha256sum | cut -c1-8)
  printf '%s\n' "$((16#$hex % PORT_BLOCKS))"
}

EPHEMERAL_RANGE_FILE=${LOADTEST_PORT_RANGE_FILE:-/proc/sys/net/ipv4/ip_local_port_range}

ephemeral_range() {
  local low="" high="" rest=""
  [ -r "$EPHEMERAL_RANGE_FILE" ] || return 0
  read -r low high rest <"$EPHEMERAL_RANGE_FILE" || true
  [[ $low =~ ^[0-9]+$ && $high =~ ^[0-9]+$ && -z $rest ]] || return 0
  ((low <= high)) || return 0
  printf '%s %s\n' "$low" "$high"
}

port_base() {
  local span=$((PORT_BLOCKS * PORT_STRIDE)) range low high base
  range=$(ephemeral_range)
  if [ -z "$range" ]; then
    printf '%s\n' "$PORT_BASE_DEFAULT"
    return 0
  fi
  read -r low high <<<"$range"
  if ((PORT_BASE_DEFAULT + span <= low)); then
    printf '%s\n' "$PORT_BASE_DEFAULT"
    return 0
  fi
  base=$((low - span))
  if ((base < 1024)); then
    printf 'loadtest: the stack needs %d ports below the ephemeral range %d-%d (ip_local_port_range) and above 1023, and the range starts too low for them; set every LOADTEST_*_PORT to a port outside %d-%d\n' \
      "$span" "$low" "$high" "$low" "$high" >&2
    return 1
  fi
  printf '%s\n' "$base"
}

port_in_ephemeral() {
  local range low high
  range=$(ephemeral_range)
  [ -n "$range" ] || return 1
  read -r low high <<<"$range"
  (($1 >= low && $1 <= high))
}

default_port() {
  local base=${3:-}
  if [ -z "$base" ]; then
    base=$(port_base) || return 1
  fi
  printf '%s\n' "$((base + $2 * PORT_STRIDE + PORT_OFFSET[$1]))"
}

check_ephemeral_ports() {
  local range low high key p inside=""
  range=$(ephemeral_range)
  [ -n "$range" ] || return 0
  read -r low high <<<"$range"
  while read -r key p; do
    [ -n "$key" ] || continue
    if ((p >= low && p <= high)); then
      inside+="${inside:+, }$key $p (${PORT_VAR[$key]:-no LOADTEST_*_PORT variable})"
    fi
  done <<<"$1"
  [ -z "$inside" ] ||
    die "these stack ports lie inside this machine's ephemeral port range $low-$high ($EPHEMERAL_RANGE_FILE): $inside. The kernel gives ports in that range to outbound connections, so one of them is taken while the stack runs and the next start fails with 'bind: address already in use'. Set each port's LOADTEST_*_PORT variable to a free port below $low and rerun stack.sh setup with them set"
}


AFFINITY_MIN_SLOWDOWN=1.6
AFFINITY_LOOP_ITERATIONS=1000000

AFFINITY_TRIES=3

BOOT_ID_FILE=${LOADTEST_BOOT_ID_FILE:-/proc/sys/kernel/random/boot_id}

PROC_VERSION_FILE=${LOADTEST_PROC_VERSION_FILE:-/proc/version}

CGROUP_ROOT=${LOADTEST_CGROUP_ROOT:-/sys/fs/cgroup}

cpu_list_cpus() {
  local item n lo hi step
  local -a items
  IFS=, read -ra items <<<"$1"
  for item in "${items[@]}"; do
    if [[ $item =~ ^([0-9]+)$ ]]; then
      printf '%s\n' "$((10#${BASH_REMATCH[1]}))"
    elif [[ $item =~ ^([0-9]+)-([0-9]+)(:([1-9][0-9]*))?$ ]]; then
      lo=$((10#${BASH_REMATCH[1]})) hi=$((10#${BASH_REMATCH[2]})) step=$((10#${BASH_REMATCH[4]:-1}))
      for ((n = lo; n <= hi; n += step)); do printf '%s\n' "$n"; done
    else
      return 1
    fi
  done
}

cpu_count() {
  local cpus cpu
  local -A distinct=()
  cpus=$(cpu_list_cpus "$1") || return 1
  for cpu in $cpus; do distinct[$cpu]=1; done
  printf '%s\n' "${#distinct[@]}"
}

cpus_text() { if [ "$1" = 1 ]; then printf '1 CPU\n'; else printf '%s CPUs\n' "$1"; fi; }

check_cpu_list() {
  local var=$1 list=${!1:-} err
  [ -n "$list" ] || return 0
  command -v taskset >/dev/null || die "$var='$list' is set, and taskset (util-linux) is required to pin to it"
  err=$(taskset -c "$list" true 2>&1) || die "$var='$list' is a CPU list taskset refuses: ${err:-taskset exited non-zero}"
  cpu_list_cpus "$list" >/dev/null ||
    die "$var='$list' is a list taskset takes but this script cannot read; write it as N, N-M or N-M:S items separated by commas"
}

check_cpu_lists() {
  local list
  check_cpu_list LOADTEST_SERVER_CPUS
  list=$(generator_cpus) || exit 1
  [ "$list" = "${LOADTEST_GENERATOR_CPUS:-}" ] || export LOADTEST_GENERATOR_CPUS=$list
  check_cpu_list LOADTEST_GENERATOR_CPUS
  [ -n "${LOADTEST_SERVER_CPUS:-}" ] && [ -n "${LOADTEST_GENERATOR_CPUS:-}" ] || return 0
  local shared
  shared=$(comm -12 <(cpu_list_cpus "$LOADTEST_SERVER_CPUS" | sort -u) <(cpu_list_cpus "$LOADTEST_GENERATOR_CPUS" | sort -u) |
    sort -n | paste -sd, -)
  [ -z "$shared" ] ||
    die "LOADTEST_SERVER_CPUS='$LOADTEST_SERVER_CPUS' and LOADTEST_GENERATOR_CPUS='$LOADTEST_GENERATOR_CPUS' overlap on CPU $shared: the generator must have CPUs of its own, apart from the server side's"
}

server_cpu_count() {
  [ -n "${LOADTEST_SERVER_CPUS:-}" ] || return 0
  cpu_count "$LOADTEST_SERVER_CPUS"
}

cpu_quota() {
  local q="" p="" rest=""
  if [ -e "$CGROUP_ROOT/cpu.max" ]; then
    { read -r q p rest <"$CGROUP_ROOT/cpu.max"; } 2>/dev/null || true
  else
    { read -r q <"$CGROUP_ROOT/cpu/cpu.cfs_quota_us"; } 2>/dev/null || true
    { read -r p <"$CGROUP_ROOT/cpu/cpu.cfs_period_us"; } 2>/dev/null || true
  fi
  [[ $q =~ ^(max|-1|[1-9][0-9]*)$ && $p =~ ^[1-9][0-9]*$ && -z $rest ]] || return 0
  printf '%s %s\n' "$q" "$p"
}

quota_cpus() {
  local q p
  read -r q p <<<"$(cpu_quota)"
  [[ $q =~ ^[1-9][0-9]*$ ]] || return 0
  printf '%s\n' "$((q / p))"
}

pod_cpus() {
  local list=""
  { read -r list <"$CGROUP_ROOT/cpuset.cpus.effective"; } 2>/dev/null || true
  [ -n "$list" ] || list=$(taskset -cp $$ 2>/dev/null) || return 1
  cpu_list_cpus "${list##*: }"
}

auto_generator_cpus() {
  local want=${1:-} cpu out="" n=0
  local -A server=()
  for cpu in $(cpu_list_cpus "$LOADTEST_SERVER_CPUS"); do server[$cpu]=1; done
  for cpu in $(pod_cpus | sort -nu); do
    [ -z "${server[$cpu]:-}" ] || continue
    out+="${out:+,}$cpu"
    n=$((n + 1))
    [ -z "$want" ] || ((n < want)) || break
  done
  [ -n "$out" ] || return 1
  printf '%s\n' "$out"
}

quota_text() { printf "the pod's CPU quota of %s ('%s' under %s)\n" "$(cpus_text "$1")" "$(cpu_quota)" "$CGROUP_ROOT"; }

generator_cpus() {
  local gen=${LOADTEST_GENERATOR_CPUS:-} server=${LOADTEST_SERVER_CPUS:-} quota="" servers room="" auto n what
  [ -n "$server" ] || [ "$gen" != auto ] ||
    die "LOADTEST_GENERATOR_CPUS=auto gives the generator the pod's CPUs outside LOADTEST_SERVER_CPUS, which is unset: set the server list too, or give the generator a list of its own"
  [ -z "$server" ] || quota=$(quota_cpus)
  if [ -z "$quota" ] && [ "$gen" != auto ]; then
    [ -z "$gen" ] || printf '%s\n' "$gen"
    return 0
  fi
  if [ -n "$quota" ]; then
    servers=$(server_cpu_count)
    room=$((quota - servers))
    ((room >= 1)) || room=1
  fi
  if [ -n "$gen" ] && [ "$gen" != auto ]; then
    n=$(cpu_count "$gen") || { printf '%s\n' "$gen" && return 0; }
    if ((n > room)); then
      auto=$(auto_generator_cpus "$room") || auto=""
      die "LOADTEST_GENERATOR_CPUS='$gen', $(cpus_text "$n"), and LOADTEST_SERVER_CPUS='$server', $(cpus_text "$servers"), ask for $((n + servers)) CPUs, more than $(quota_text "$quota"): CFS throttles every process of the pod once together they pass the quota, the pinned server side with them, since taskset reserves no CPU inside it. Set LOADTEST_GENERATOR_CPUS=auto, which is '${auto}' here, or leave it unset"
    fi
    printf '%s\n' "$gen"
    return 0
  fi
  auto=$(auto_generator_cpus "$room") ||
    die "the pod's CPUs ($(pod_cpus | paste -sd, -)) hold none outside LOADTEST_SERVER_CPUS='$server', so the generator would have no CPU of its own"
  what="LOADTEST_GENERATOR_CPUS=auto"
  [ -n "$gen" ] || what="LOADTEST_GENERATOR_CPUS is unset, which beside LOADTEST_SERVER_CPUS under a CPU quota is auto"
  if [ -n "$quota" ]; then
    n=$(cpu_count "$auto")
    note "$what: the generator runs on $auto, $(cpus_text "$n") of the pod outside LOADTEST_SERVER_CPUS='$server', $(cpus_text "$servers"), so the two lists ask for $((n + servers)) CPUs against $(quota_text "$quota")"
  else
    note "$what: the generator runs on $auto, every CPU of the pod outside LOADTEST_SERVER_CPUS='$server'; the pod has no CPU quota (under $CGROUP_ROOT)"
  fi
  printf '%s\n' "$auto"
}

gomaxprocs() {
  local cpus n
  cpus=$(server_cpu_count) ||
    die "LOADTEST_SERVER_CPUS='$LOADTEST_SERVER_CPUS' is a list this script cannot read; write it as N, N-M or N-M:S items separated by commas"
  n=${LOADTEST_GOMAXPROCS:-${cpus:-$(nproc)}}
  [[ $n =~ ^[1-9][0-9]*$ ]] || die "LOADTEST_GOMAXPROCS='$n' is not a positive integer"
  [ -z "$cpus" ] || [ "$n" = "$cpus" ] ||
    die "LOADTEST_GOMAXPROCS=$n (run-step.sh --gomaxprocs) differs from LOADTEST_SERVER_CPUS='$LOADTEST_SERVER_CPUS', $(cpus_text "$cpus"): a Dispatch pinned to $(cpus_text "$cpus") with GOMAXPROCS $n is not the bed any reading names. Leave LOADTEST_GOMAXPROCS unset, and GOMAXPROCS follows the list, or set it to $cpus"
  printf '%s\n' "$n"
}

gomaxprocs_refusal() {
  jq -er 'select(.server_cpu_count != null and .gomaxprocs != (.server_cpu_count | tostring)) |
    (if .server_cpu_count == 1 then "CPU" else "CPUs" end) as $what |
    (if .gomaxprocs == "" then "unread (\(.gomaxprocs_error))" else .gomaxprocs end) as $procs |
    "Dispatch ran with GOMAXPROCS \($procs) (meta.json gomaxprocs) pinned to LOADTEST_SERVER_CPUS='"'"'\(.server_cpus)'"'"', \(.server_cpu_count) \($what): a Dispatch pinned to \(.server_cpu_count) \($what) with GOMAXPROCS \($procs) is not the bed any reading names"' \
    "$1" 2>/dev/null
}

pin_words() { [ -z "$1" ] || printf '%s\n' taskset -c "$1"; }

busy_pair_seconds() {
  local start end a b loop="i=0; while ((i < $AFFINITY_LOOP_ITERATIONS)); do ((i++)); done"
  start=$EPOCHREALTIME
  "$@" bash -c "$loop" &
  a=$!
  "$@" bash -c "$loop" &
  b=$!
  wait "$a" "$b"
  end=$EPOCHREALTIME
  awk -v s="$start" -v e="$end" 'BEGIN { printf "%.2f\n", e - s }'
}

affinity_verdict() {
  awk -v u="$1" -v p="$2" -v m="$AFFINITY_MIN_SLOWDOWN" \
    'BEGIN { r = (u > 0) ? p / u : 0; printf "%.2f\n", r; exit !(u > 0 && r >= m) }'
}

affinity_runtime() {
  local v
  v=$(cat -- "$PROC_VERSION_FILE" 2>/dev/null || true)
  if grep -qi gvisor <<<"$v"; then
    printf 'gVisor (%s: %s)\n' "$PROC_VERSION_FILE" "$v"
    return 0
  fi
  v=$({ dmesg 2>/dev/null || true; } | grep -i -m1 gvisor || true)
  [ -z "$v" ] || printf 'gVisor (dmesg: %s)\n' "$v"
}

affinity_refusal() {
  local cpu=$1 runtime msg tries=1
  shift
  msg="this runtime ignores CPU affinity: two busy loops pinned to CPU $cpu with taskset took $2 s against $1 s for the same two unpinned (${3}x)"
  shift 3
  while [ $# -ge 3 ]; do
    msg+=", then $2 s against $1 s (${3}x)"
    tries=$((tries + 1))
    shift 3
  done
  ((tries == 1)) || msg+=" in $tries tries"
  msg+=", where a pin that binds holds both on one CPU and makes them at least ${AFFINITY_MIN_SLOWDOWN}x slower"
  runtime=$(affinity_runtime)
  [ -z "$runtime" ] || msg+="; this is $runtime, which records the mask and does not enforce it"
  printf '%s. LOADTEST_SERVER_CPUS and LOADTEST_GENERATOR_CPUS would pin nothing here: unset them, or run where the pin binds (runc)\n' "$msg"
}

affinity_boot_id() {
  local id=""
  { read -r id <"$BOOT_ID_FILE"; } 2>/dev/null || true
  [[ ! $id =~ ^[0-9A-Fa-f-]+$ ]] || printf '%s\n' "$id"
}

check_cpu_affinity() {
  local list=${LOADTEST_SERVER_CPUS:-${LOADTEST_GENERATOR_CPUS:-}}
  [ -n "$list" ] || return 0
  local -a cpus tries=()
  mapfile -t cpus < <(cpu_list_cpus "$list")
  local file=$ROOT/affinity.json boot kept at cpu unpinned pinned ratio binds try earlier="" json="" said
  boot=$(affinity_boot_id)
  if [ -n "$boot" ] &&
    kept=$(jq -er --arg b "$boot" 'select(.boot_id == $b) | "\(.at) \(.cpu) \(.unpinned_s) \(.pinned_s)"' "$file" 2>/dev/null); then
    read -r at cpu unpinned pinned < <(awk '{ printf "%s %s %.2f %.2f\n", $1, $2, $3, $4 }' <<<"$kept")
    if ratio=$(affinity_verdict "$unpinned" "$pinned"); then
      note "CPU affinity binds, as a step measured at $at on this boot ($BOOT_ID_FILE $boot, kept in $file): two busy loops pinned to CPU $cpu took $pinned s against $unpinned s unpinned (${ratio}x); not measured again"
      return 0
    fi
  fi
  for ((try = 1; try <= AFFINITY_TRIES; try++)); do
    unpinned=$(busy_pair_seconds)
    pinned=$(busy_pair_seconds taskset -c "${cpus[0]}")
    binds=true
    ratio=$(affinity_verdict "$unpinned" "$pinned") || binds=false
    json+="${json:+,}{\"unpinned_s\":$unpinned,\"pinned_s\":$pinned,\"ratio\":$ratio}"
    if $binds; then
      said="CPU affinity binds: two busy loops pinned to CPU ${cpus[0]} took $pinned s against $unpinned s unpinned (${ratio}x)"
      ((try == 1)) || said+=" on try $try of $AFFINITY_TRIES, after $earlier"
      if [ -z "$boot" ]; then
        said+="; not kept for later steps: $BOOT_ID_FILE holds no boot id"
      elif jq -n --arg b "$boot" --arg at "$(date -u +%Y-%m-%dT%H:%M:%SZ)" --argjson cpu "${cpus[0]}" \
        --argjson u "$unpinned" --argjson p "$pinned" --argjson r "$ratio" --argjson tries "[$json]" \
        '{boot_id: $b, at: $at, cpu: $cpu, unpinned_s: $u, pinned_s: $p, ratio: $r, tries: $tries}' \
        >"$file.$$.tmp" 2>/dev/null && mv -f -- "$file.$$.tmp" "$file"; then
        said+="; kept in $file for the later steps of this boot ($BOOT_ID_FILE $boot)"
      else
        rm -f -- "$file.$$.tmp"
        said+="; not kept for later steps: $file could not be written"
      fi
      note "$said"
      return 0
    fi
    earlier+="${earlier:+, }$pinned s against $unpinned s (${ratio}x)"
    tries+=("$unpinned" "$pinned" "$ratio")
  done
  die "$(affinity_refusal "${cpus[0]}" "${tries[@]}")"
}

check_cpu_pinning() {
  check_cpu_lists
  gomaxprocs >/dev/null
  check_cpu_affinity
}

stack_ports() {
  local block key var base="" out=""
  block=$(port_block "$1")
  for key in "${PORT_KEYS[@]}"; do
    var=${PORT_VAR[$key]}
    if [ -z "${!var:-}" ] && [ -z "$base" ]; then
      base=$(port_base) || return 1
    fi
    out+="$key ${!var:-$(default_port "$key" "$block" "$base")}"$'\n'
  done
  printf '%s' "$out"
}

LOCK_WAIT_TRIES=${LOADTEST_LOCK_WAIT_TRIES:-30}

lock_field() { sed -n "s/^$1=//p" <<<"$2"; }

lock_pidns() { readlink /proc/self/ns/pid 2>/dev/null || true; }

lock_pid_alive() {
  local stat
  [[ $1 =~ ^[0-9]+$ ]] || return 1
  { read -r stat <"/proc/$1/stat"; } 2>/dev/null || return 1
  [[ ${stat##*) } != Z* ]]
}

lock_record_ns() {
  local ns
  ns=$(lock_field pidns "$1")
  if [ -z "$ns" ]; then
    echo unknown
  elif [ "$ns" = "$(lock_pidns)" ]; then
    echo here
  else
    echo elsewhere
  fi
}

lock_record_runs() {
  [ "$(lock_record_ns "$1")" = here ] && lock_pid_alive "$(lock_field pid "$1")"
}

printable() { escape_bytes "$1" "\\\\"; }

printable_field() { escape_bytes "$1" "\\"; }

escape_bytes() {
  local LC_ALL=C
  local text=$1 backslash=$2 out="" char i
  for ((i = 0; i < ${#text}; i++)); do
    char=${text:i:1}
    case $char in
      $'\n') out+='\n' ;;
      $'\r') out+='\r' ;;
      $'\t') out+='\t' ;;
      \\) out+=$backslash ;;
      [[:print:]]) out+=$char ;;
      *)
        printf -v char '\\x%02x' "'$char"
        out+=$char
        ;;
    esac
  done
  printf '%s' "$out"
}

now_ms() { printf '%s\n' "$((${EPOCHREALTIME/[.,]/} / 1000))"; }

ms_seconds() { printf '%d.%03d' "$(($1 / 1000))" "$(($1 % 1000))"; }

LOCK_LOOK_SECONDS=3

bounded_list() {
  local seconds=$1 found status=0
  shift
  found=$(proc_root=${proc_root:-} timeout -k 1 "$seconds" bash -c "$(declare -f printable escape_bytes "$1"); \"\$@\"" bounded_list "$@") || status=$?
  found=${found//$'\n'/, }
  [ -z "$found" ] || printf '%s\n' "$found"
  case $status in
    124 | 137) return 3 ;;
  esac
  return "$status"
}

lock_holders() {
  bounded_list "$2" lock_holders_walk "$1"
}

lock_holders_walk() {
  local file=$1 dir cmd last=''
  for dir in "${proc_root:-/proc}"/[0-9]*; do
    [ "$dir" != "$last" ] || continue
    last=$dir
    [ "$dir/fd/9" -ef "$file" ] 2>/dev/null || continue
    cmd=$(tr '\0' ' ' <"$dir/cmdline" 2>/dev/null) || continue
    printf 'pid %s (%s)\n' "${dir##*/}" "$(printable "${cmd% }")"
  done
}

lock_take() {
  local file=$1 command token
  : >"$file"
  command=$(tr '\0' ' ' <"/proc/$$/cmdline")
  token=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
  printf 'pid=%s\npidns=%s\ncommand=%s\nstarted=%s\ntoken=%s\n' "$$" "$(lock_pidns)" "$(printable "${command% }")" \
    "$(date -u +%Y-%m-%dT%H:%M:%SZ)" "$token" >"$file"
  export LOADTEST_LOCK_TOKEN=$token
}

lock_try() {
  local file=$1
  exec 8<>"$file"
  if flock -n 8; then
    exec 9<&8 8<&-
    lock_take "$file"
    LOCK_TAKEN=1
    return 0
  fi
  exec 8<&-
  LOCK_TAKEN=0
}

lock_root() {
  local root=$1
  local file=$root/.run.lock
  command -v flock >/dev/null || die "flock (util-linux) is required"
  [[ $LOCK_WAIT_TRIES =~ ^[1-9][0-9]{0,4}$ ]] && ((LOCK_WAIT_TRIES <= 36000)) ||
    die "LOADTEST_LOCK_WAIT_TRIES must be a whole number of tries from 1 to 36000 (a tenth of a second each), not '$LOCK_WAIT_TRIES'"
  mkdir -p -- "$root"
  LOCK_INHERITED=false
  if [ -n "${LOADTEST_LOCK_TOKEN:-}" ] && [ /dev/fd/9 -ef "$file" ] &&
    [ "$(lock_field token "$(cat -- "$file" 2>/dev/null)")" = "$LOADTEST_LOCK_TOKEN" ] && flock -n 9; then
    LOCK_INHERITED=true
    return 0
  fi
  exec 9>&-
  local record="" holders="" runs=false cut="" deadline left look
  deadline=$(($(now_ms) + LOCK_WAIT_TRIES * 100))
  while :; do
    lock_try "$file"
    ((LOCK_TAKEN)) && return 0
    record=$(cat -- "$file" 2>/dev/null || true)
    if [[ $(lock_field token "$record") =~ ^[0-9a-f]{32}$ ]]; then
      if lock_record_runs "$record"; then
        runs=true
        break
      fi
      left=$((deadline - $(now_ms)))
      ((left > 0)) || break
      look=0 cut=""
      holders=$(lock_holders "$file" "$(ms_seconds "$left")") || look=$?
      case $look in
        0) ;;
        3) cut=$(ms_seconds "$left") ;;
        *) return "$look" ;;
      esac
      [ -n "$holders" ] && break
    fi
    (($(now_ms) + 100 < deadline)) || break
    sleep 0.1
  done
  local pid ns run held
  pid=$(lock_field pid "$record")
  ns=$(lock_record_ns "$record")
  if [ "$ns" = elsewhere ]; then
    run="pid=$pid in PID namespace $(lock_field pidns "$record")"
  else
    run="pid $pid"
  fi
  run+=", started $(lock_field started "$record"): $(lock_field command "$record")"
  run=$(printable_field "$run")
  if ! $runs && [ -z "$holders" ]; then
    look=0 cut=""
    holders=$(lock_holders "$file" "$LOCK_LOOK_SECONDS") || look=$?
    case $look in
      0) ;;
      3) cut=$LOCK_LOOK_SECONDS ;;
      *) return "$look" ;;
    esac
  fi
  lock_try "$file"
  ((LOCK_TAKEN)) && return 0
  if $runs; then
    held="LOADTEST_ROOT $root is in use by another run ($run)"
  elif [ -n "$holders" ]; then
    local taker="left no record in the lock file"
    if [ -n "$pid" ]; then
      case $ns in
        here) taker="($run) has exited" ;;
        elsewhere) taker="($run) wrote its record in another PID namespace" ;;
        *) taker="($run) wrote no PID namespace in its record, so its pid is not trusted" ;;
      esac
    fi
    held="LOADTEST_ROOT $root is in use by another run: $holders holds its lock"
    [ -z "$cut" ] ||
      held+=" (the look for the processes with descriptor 9 on it stopped at its $cut s bound, so others may hold it too)"
    held+="; the run that took it $taker"
  else
    local named="the lock file holds no record of that run" missed=""
    if [ -n "$pid" ]; then
      case $ns in
        here) named="the lock file names that run as $run, which has exited" ;;
        elsewhere) named="the lock file names that run as $run, written in another PID namespace" ;;
        *) named="the lock file names that run as $run, in a record without its PID namespace" ;;
      esac
    fi
    [ -z "$cut" ] ||
      missed="; the look for the processes with descriptor 9 on it stopped at its $cut s bound before it found one, so one may run here unseen"
    held="LOADTEST_ROOT $root is locked by a process that is not visible in this PID namespace, such as a run in another PID namespace (another Legion role in this pod on a shared LOADTEST_ROOT); $named$missed. Do not remove $file: that run still holds it, and a run that locked a new lock file would reset the stack under it"
  fi
  die "$held. One run at a time per root ($file): wait for that run to end, or use another LOADTEST_ROOT"
}

in_tree_go_module() {
  local root=$1 commit=$2 mod=$1/go.mod sum resolved_root resolved_mod resolved_sum
  if [ -e "$root/packages/envoy/go.mod" ] || [ -L "$root/packages/envoy/go.mod" ]; then
    mod=$root/packages/envoy/go.mod
  fi
  if ! resolved_root=$(readlink -f -- "$root") || ! resolved_mod=$(readlink -f -- "$mod") ||
    [ ! -f "$resolved_mod" ] || [[ $resolved_mod != "$resolved_root/"* ]]; then
    printf 'selected commit %s has no in-tree Go module for packages/envoy\n' "$commit" >&2
    return 1
  fi
  sum=${mod%.mod}.sum
  if [ -e "$sum" ] || [ -L "$sum" ]; then
    if ! resolved_sum=$(readlink -f -- "$sum") || [ ! -f "$resolved_sum" ] || [[ $resolved_sum != "$resolved_root/"* ]]; then
      printf 'selected commit %s has no in-tree Go module for packages/envoy: its %s is no regular file inside the export\n' \
        "$commit" "${sum#"$root"/}" >&2
      return 1
    fi
  fi
}

covered_versions() { sed -n 's/^-- pgmigrate:covers 0*\([0-9][0-9]*\)_.*/\1/p'; }

build_migration_versions() {
  local file
  for file in "$1"/[0-9]*.up.sql; do
    [ -f "$file" ] || continue
    [[ ${file##*/} =~ ^([0-9]+)_.+\.up\.sql$ ]] || continue
    printf '%s\n' "$((10#${BASH_REMATCH[1]}))"
    [[ $file != *_baseline.up.sql ]] || covered_versions <"$file"
  done | sort -nu
}

commit_migration_versions() {
  local repo=$1 commit=$2 files file
  files=$(git -C "$repo" ls-tree --name-only "$commit:packages/envoy/internal/dispatch/store/migrations") ||
    die "cannot read Dispatch $commit's migrations in $repo; make that commit available before making or reusing a seed"
  while IFS= read -r file; do
    [[ $file =~ ^([0-9]+)_.+\.up\.sql$ ]] || continue
    printf '%s\n' "$((10#${BASH_REMATCH[1]}))"
    [[ $file != *_baseline.up.sql ]] ||
      git -C "$repo" cat-file -p "$commit:packages/envoy/internal/dispatch/store/migrations/$file" | covered_versions ||
      die "cannot read the versions that Dispatch $commit's $file covers in $repo"
  done <<<"$files" | sort -nu
}

migration_set() {
  jq -rs 'if length == 1 and (.[0] | type == "array" and length > 0 and all(.[]; type == "number" and . > 0 and . == floor)) then .[0][] else error("not one array of migration versions") end'
}

check_build_record() {
  local record=$1 binary=${1%.json} digest
  jq -es 'length == 1 and (.[0] | type == "object")' "$record" >/dev/null ||
    die "cannot read the Dispatch build record $record; run stack.sh setup again"
  jq -e 'has("dispatch_binary_sha256")' "$record" >/dev/null || return 0
  digest=$(jq -r .dispatch_binary_sha256 "$record")
  [[ $digest =~ ^[0-9a-f]{64}$ && $digest == "$(sha256_of "$binary")" ]] ||
    die "$record does not describe $binary: its dispatch_binary_sha256 '$digest' is not that file's sha256, so it may be another build's. Run stack.sh setup again before seeding or reusing a seed"
}

stack_build_migration_versions() {
  local record=$ROOT/bin/envoy-dispatch.json
  if [ ! -f "$record" ]; then
    build_migration_versions "$DISPATCH_SRC/packages/envoy/internal/dispatch/store/migrations"
    return
  fi
  check_build_record "$record"
  if jq -e 'has("migrations")' "$record" >/dev/null; then
    jq .migrations "$record" | migration_set ||
      die "cannot read the migrations in $record; run stack.sh setup again"
  else
    local commit
    commit=$(jq -er .dispatch_commit "$record") || die "cannot read Dispatch's commit from $record; run stack.sh setup again"
    commit_migration_versions "$SRC" "$commit"
  fi
}

RETIRED_FILL_CREATORS=(20261101182501 20261109120100 20261117100016 20261124011834 20261201082431
  20261203101734 20261204124952 20261205103102 20261206010102 20261206095644)

require_build_versions() {
  [[ $1 =~ ^[0-9]+($'\n'[0-9]+)*$ ]] ||
    die "cannot read the build under test's migration set, so no seed can be made or reused with it; on the local stack, run stack.sh setup again"
}

seed_reuse_check() {
  local build=$1 seed=$2 what=$3 mode=${4:-ledger} creator
  require_build_versions "$build"
  for creator in "${RETIRED_FILL_CREATORS[@]}"; do
    [[ $'\n'$build$'\n' == *$'\n'"$creator"$'\n'* ]] || continue
    if [ "$mode" = manifest ]; then
      [[ $seed =~ ^[0-9]+$ ]] || die "$what records no seed migration; seed again and record its migration"
      ((creator <= seed)) && continue
    elif [[ $'\n'$seed$'\n' == *$'\n'"$creator"$'\n'* ]]; then
      continue
    fi
    die "cannot reuse $what: the build under test holds migration $creator, which creates the progress table of a one-time fill that Dispatch no longer runs, and the seed lacks it, so nothing would fill the seed's rows. Seed again with this build: on the local stack, stack.sh seed --force, with the seed's own --corpus if it has one; on a cluster copy, seed one that holds no template. An old replay dump needs its fills finished first (README.md, Replay)"
  done
}

seed_template_check() {
  local query=$1 db=$2 build=$3 ledger seed
  ledger=$("$query" "$db" "select coalesce(json_agg(version order by version), '[]'::json) from public.schema_migrations") ||
    die "cannot read database $db's schema_migrations; refusing seed reuse"
  seed=$(migration_set <<<"$ledger") ||
    die "database $db returned an invalid schema_migrations ledger; refusing seed reuse"
  seed_reuse_check "$build" "$seed" "database $db"
}

UPKEEP_MIGRATION=20261224030000

# A server embeds nothing before the search upkeep has counted every window and issue once, which
# can take hours on a large copy. So that count is part of a saved database, never of a run on it.
upkeep_counted_check() {
  local query=$1 db=$2 build=$3 present counted
  local save="save it again: loadgen seed-finish waits for that count before a database is saved"
  present=$("$query" "$db" "select to_regclass('public.search_upkeep_state') is not null") ||
    die "cannot read whether database $db holds search_upkeep_state; refusing its reuse"
  if [ "$present" != t ]; then
    [[ $'\n'$build$'\n' != *$'\n'"$UPKEEP_MIGRATION"$'\n'* ]] ||
      die "database $db was made before migration $UPKEEP_MIGRATION, which the build under test holds, so the first count of its search upkeep would run inside the measured time; seed again with this build, and $save"
    return 0
  fi
  counted=$("$query" "$db" "select marking and activated_at is not null from public.search_upkeep_state") ||
    die "cannot read database $db's search_upkeep_state; refusing its reuse"
  [ "$counted" = t ] ||
    die "database $db owes the first count of the search upkeep (search_upkeep_state answers '$counted'), so that count would run inside the measured time; $save"
}

stack_seed_sql() { sql_dispatch -d "$1" -Atc "$2"; }

seed_migration_check() {
  local meta=$1 build=$2 what=$3 only_highest=${4:-}
  local seed behind ahead seed_max build_max reseed
  reseed="reseed with this build (stack.sh seed --force)"
  seed_template_check stack_seed_sql dispatch_seed "$(stack_build_migration_versions)"
  if [[ -n "$only_highest" ]] || ! jq -e 'has("migrations")' "$meta" >/dev/null; then
    seed_max=$(jq -er .migration "$meta")
    build_max=$(printf '%s\n' "$build" | sort -n | tail -n1)
    if ((build_max < seed_max)); then
      die "this build's ($what) highest migration is $build_max, older than the seed's $seed_max (seed made by $(jq -r .build_commit "$meta")); $reseed or run a newer one"
    fi
    note "only the highest migrations are compared, the seed's $seed_max and this build's ($what) $build_max, since one of the two records only its highest; $reseed to compare the whole set"
    return 0
  fi
  seed=$(jq -r '.migrations[]' "$meta")
  behind=$(grep -Fxv -f <(printf '%s\n' "$build") <<<"$seed" || true)
  ahead=$(grep -Fxv -f <(printf '%s\n' "$seed") <<<"$build" || true)
  if [[ -n "$behind" ]]; then
    die "the seed holds $(wc -l <<<"$behind") migration(s) this build ($what) does not have, the highest $(sort -n <<<"$behind" | tail -n1), so a newer build made it (seed made by $(jq -r .build_commit "$meta")); $reseed or run a newer one"
  fi
  if [[ -n "$ahead" ]]; then
    note "this build ($what) holds $(wc -l <<<"$ahead") migration(s) the seed lacks, the highest $(sort -n <<<"$ahead" | tail -n1). The migrate step before each start brings that start's copy forward, but does not run retired one-time fills; $reseed to measure it alone"
  fi
}

prepare_stack() {
  local stack
  stack=$(dirname -- "${BASH_SOURCE[0]}")/stack.sh
  "$stack" setup
  "$stack" start
  "$stack" seed "$@"
  local build_json=$ROOT/bin/envoy-dispatch.json build_versions build_what only_highest=""
  if [ -f "$build_json" ]; then
    build_what="Dispatch $(jq -r .dispatch_commit "$build_json")"
    if jq -e 'has("migrations")' "$build_json" >/dev/null; then
      build_versions=$(jq -r '.migrations[]' "$build_json")
    else
      build_versions=$(jq -er .newest_migration "$build_json")
      only_highest=1
    fi
  else
    build_versions=$(build_migration_versions "$DISPATCH_SRC/packages/envoy/internal/dispatch/store/migrations")
    build_what="the Dispatch checkout's migrations"
  fi
  seed_migration_check "$ROOT/seed.meta.json" "$build_versions" "$build_what" "$only_highest"
  BUILD=$("$stack" build-info)
}


QUIET_READ_EVERY=30

QUIET_READINGS=()
QUIET_BAR=""
QUIET_WAIT=""

box_busy_reading() { "$(dirname -- "${BASH_SOURCE[0]}")/stack.sh" loadgen box-busy; }

quiet_pause() { sleep "$1"; }

quiet_fraction() { [[ $1 =~ ^(0(\.[0-9]+)?|1(\.0+)?)$ ]]; }

quiet_readings() {
  local separator=${1:-, } text="" reading
  for reading in "${QUIET_READINGS[@]}"; do
    text+=$reading$separator
  done
  printf '%s\n' "${text%"$separator"}"
}

wait_for_quiet_box() {
  local bar=${LOADTEST_MAX_BUSY_BEFORE:-0.10} wait_s=${LOADTEST_QUIET_WAIT:-900} reading waited=0 pause
  local n what=readings
  quiet_fraction "$bar" ||
    die "LOADTEST_MAX_BUSY_BEFORE='$bar' is not a fraction between 0 and 1 written like 0.10: it is the busiest the box may read (loadgen box-busy) for a step to start"
  [[ $wait_s =~ ^[0-9]+$ ]] ||
    die "LOADTEST_QUIET_WAIT='$wait_s' is not a whole number of seconds like 900: it is how long a step's pauses may add up to while it waits for a busy box to go quiet, each reading taking 5 s besides"
  QUIET_READINGS=()
  QUIET_BAR=$bar
  QUIET_WAIT=$((10#$wait_s))
  while :; do
    reading=$(box_busy_reading) ||
      die "the quiet-box gate could not read how busy the box is: loadgen box-busy failed (its message above says why)"
    quiet_fraction "$reading" ||
      die "the quiet-box gate read '$reading' from loadgen box-busy, which is not a fraction between 0 and 1"
    QUIET_READINGS+=("$reading")
    if awk -v r="$reading" -v b="$bar" 'BEGIN { exit !(r + 0 <= b + 0) }'; then
      if ((waited == 0)); then
        note "the box is $reading busy (loadgen box-busy), at or under LOADTEST_MAX_BUSY_BEFORE=$bar: the step starts"
      else
        note "the box is $reading busy (loadgen box-busy), at or under LOADTEST_MAX_BUSY_BEFORE=$bar, after $waited s of waiting: the step starts, its readings $(quiet_readings)"
      fi
      return 0
    fi
    ((waited < QUIET_WAIT)) || break
    pause=$((QUIET_WAIT - waited < QUIET_READ_EVERY ? QUIET_WAIT - waited : QUIET_READ_EVERY))
    note "the box is $reading busy (loadgen box-busy), above LOADTEST_MAX_BUSY_BEFORE=$bar: the step waits for it to go quiet, reading again in $pause s ($waited of LOADTEST_QUIET_WAIT=$QUIET_WAIT s waited)"
    quiet_pause "$pause"
    waited=$((waited + pause))
  done
  n=${#QUIET_READINGS[@]}
  ((n > 1)) || what=reading
  die "the box stayed busier than LOADTEST_MAX_BUSY_BEFORE=$bar through LOADTEST_QUIET_WAIT=$QUIET_WAIT s, so the step is not run: $n $what of loadgen box-busy, $(quiet_readings). The box's other work (on a shared node, its other pods) would be in every reading the step takes, making them the box's and not Dispatch's; run the step again once the box is quiet, or on another node"
}


not_run_record() { printf '%s.not-run.json\n' "${1%/}"; }

window_start() {
  local start at
  start=$(jq -er '.window_start | select(type == "string" and (startswith("0001") | not))' "$1/meta.json" 2>/dev/null) ||
    return 1
  if [ -n "${2:-}" ]; then
    at=$(date -d "$start" +%s 2>/dev/null) || return 1
    ((at >= $2)) || return 1
  fi
  printf '%s\n' "$start"
}

pid_started_at() {
  local stat btime ticks
  local -a fields
  [[ $1 =~ ^[0-9]+$ ]] || return 1
  { read -r stat <"/proc/$1/stat"; } 2>/dev/null || return 1
  read -ra fields <<<"${stat##*) }"
  btime=$(awk '$1 == "btime" { print $2 }' /proc/stat 2>/dev/null) || return 1
  ticks=$(getconf CLK_TCK 2>/dev/null) || return 1
  [[ ${fields[19]:-} =~ ^[0-9]+$ && $btime =~ ^[0-9]+$ && $ticks =~ ^[1-9][0-9]*$ ]] || return 1
  printf '%s\n' "$((btime + fields[19] / ticks))"
}

wait_for_window() {
  local dir=$1 pid=$2 started start record why tick=0
  case $dir in
    */*) dir=${dir%/} ;;
    *) dir=$ROOT/runs/$dir ;;
  esac
  started=$(pid_started_at "$pid") || started=""
  while lock_pid_alive "$pid"; do
    if ((tick++ % 5 == 0)) && [ -s "$dir/meta.json" ] && start=$(window_start "$dir" "$started"); then
      printf '%s\n' "$start"
      return 0
    fi
    sleep 0.1
  done
  record=$(not_run_record "$dir")
  if [ -f "$record" ]; then
    why=$(jq -r '"run-step.sh exited \(.exit_status // "on a signal") at \(.at): \(.reason)"' "$record" 2>/dev/null) ||
      why="its record cannot be read"
    note "step $dir did not open its window: $why (see $record)"
    return 1
  fi
  if start=$(window_start "$dir" "$started"); then
    printf '%s\n' "$start"
    return 0
  fi
  note "step $dir did not open its window: pid $pid ended before it and left no not-run record ($record), so it was killed (SIGKILL) or not run by run-step.sh"
  return 1
}

random_hex() { od -An -N"$1" -tx1 /dev/urandom | tr -d ' \n'; }

SEED_COUNTS_SQL="select json_build_object(
  'projects', (select count(*) from public.projects),
  'issues', (select count(*) from public.issues),
  'comments', (select count(*) from public.comments),
  'artifacts', (select count(*) from public.artifacts),
  'artifact_versions', (select count(*) from public.artifact_versions),
  'ref_targets', (select count(*) from public.artifacts where name like 'ref-target-%'),
  'ref_target_versions', (select count(*) from public.artifact_versions v join public.artifacts a on a.id = v.artifact_id where a.name like 'ref-target-%'),
  'ref_sources', (select count(*) from public.artifacts where name = 'references.md'),
  'artifact_refs', (select count(*) from public.refs where to_kind = 'artifact'),
  'events', (select count(*) from public.events))"
export SEED_COUNTS_SQL

# shellcheck disable=SC2034 # stack.sh's cmd_seed reads it
SEED_CORPORA=(dispatch-seed issue-lists issue-list-scale)

dispatch_seed_tree() {
  local tree
  [ -f "$1" ] || die "no Dispatch build record at $1; run stack.sh setup first"
  tree=$(jq -r '.dispatch_src // empty' "$1") || die "$1 cannot be read"
  [ -n "$tree" ] || die "$1 names no dispatch_src, the tree its Dispatch was built from; run stack.sh setup again with this stack.sh"
  [ -d "$tree/cmd/dispatch-seed" ] || die "the tree the Dispatch build was made from, $tree, holds no cmd/dispatch-seed"
  printf '%s\n' "$tree"
}

run_dispatch_seed() {
  local tree=$1 url=$2 log=$3
  local -a env=()
  case $tree in "$ROOT"/dispatch-src/*) env=(GOWORK=off GOTOOLCHAIN=local) ;; esac
  (set -o pipefail; cd -- "$tree" && env "${env[@]}" go run ./cmd/dispatch-seed --database-url "$url" --scale 1 --no-migrate 2>&1 | tee "$log" >&2)
}

seed_writes() {
  local corpus=$1 polls=$2 asks_census=$3 tree issues boot dump_in=${LOADTEST_CORPUS_DUMP_IN:-} dump_out=${LOADTEST_CORPUS_DUMP_OUT:-}
  if [ "$corpus" = issue-list-scale ]; then
    issues=$(issue_list_scale_issues) || exit 1
  fi
  if [ -n "$dump_in" ]; then
    boot=$(corpus_boot_seconds) || exit 1
    seed_step restore-corpus "$dump_in"
    corpus_boot "$boot"
  else
    seed_step start-dispatch
  fi
  if [ "$corpus" = dispatch-seed ] && [ -z "$dump_in" ]; then
    tree=$(dispatch_seed_tree "$ROOT/bin/envoy-dispatch.json") || exit 1
    boot=$(corpus_boot_seconds) || exit 1
    seed_step stop-dispatch
    note "filling the database with cmd/dispatch-seed --scale 1 --no-migrate from $tree (about 80 minutes, docs/site/src/content/docs/dispatch/server/large-test-database.md); log $ROOT/logs/dispatch-seed-corpus.log"
    run_dispatch_seed "$tree" "$(seed_database_url)" "$ROOT/logs/dispatch-seed-corpus.log" ||
      die "cmd/dispatch-seed failed; see $ROOT/logs/dispatch-seed-corpus.log"
    [ -z "$dump_out" ] || seed_step dump-corpus "$dump_out"
    corpus_boot "$boot"
    if [ -n "$dump_out" ]; then
      seed_step stop-dispatch
      seed_step dump-corpus "$dump_out" after-boot
      seed_step start-dispatch
    fi
  fi
  if [ "$corpus" = issue-list-scale ]; then
    seed_step seed-issue-lists --issues "$issues"
    seed_step seed-tokens
    seed_step seed-finish
    seed_step stop-dispatch
    return
  fi
  [ "$corpus" != issue-lists ] || seed_step seed-issue-lists
  seed_step seed
  seed_step seed-refs
  [ "$polls" != true ] || seed_step seed-polls
  [ -z "$asks_census" ] || seed_step seed-asks "$asks_census"
  if [ "$corpus" = dispatch-seed ]; then
    seed_step seed-lists
    list_seed_boot "$boot"
  fi
  [ "$corpus" != issue-lists ] || seed_step seed-tokens
  seed_step seed-finish
  seed_step stop-dispatch
}

corpus_boot() {
  local began=$SECONDS
  seed_step start-dispatch "$1"
  note "the first boot on the corpus reported /healthz ok after $((SECONDS - began)) s"
}

list_seed_boot() {
  local began=$SECONDS
  seed_step stop-dispatch
  seed_step start-dispatch "$1"
  note "the boot after the list seed reported /healthz ok after $((SECONDS - began)) s"
}

corpus_options_check() {
  local corpus=$1 dump_in=${LOADTEST_CORPUS_DUMP_IN:-} dump_out=${LOADTEST_CORPUS_DUMP_OUT:-}
  if [ "$corpus" != dispatch-seed ] && [ -n "$dump_in$dump_out" ]; then
    die "LOADTEST_CORPUS_DUMP_IN and LOADTEST_CORPUS_DUMP_OUT are a corpus's; seed --corpus dispatch-seed takes them"
  fi
  [ -z "$dump_in" ] || [ -z "$dump_out" ] ||
    die "LOADTEST_CORPUS_DUMP_IN restores a corpus and LOADTEST_CORPUS_DUMP_OUT keeps one cmd/dispatch-seed made; set one"
  if [ -n "$dump_in" ]; then
    [[ $dump_in != */ ]] || die "LOADTEST_CORPUS_DUMP_IN must not end with '/': $dump_in"
    [ -d "$dump_in" ] || die "LOADTEST_CORPUS_DUMP_IN directory $dump_in does not exist"
    [ -f "$dump_in/toc.dat" ] || die "LOADTEST_CORPUS_DUMP_IN requires $dump_in/toc.dat from pg_dump -Fd"
    [ -f "$dump_in.json" ] && jq -es 'length == 1' "$dump_in.json" >/dev/null ||
      die "LOADTEST_CORPUS_DUMP_IN requires valid JSON in $dump_in.json"
  fi
  if [ -n "$dump_out" ]; then
    [[ $dump_out != */ ]] || die "LOADTEST_CORPUS_DUMP_OUT must not end with '/': $dump_out"
    local parent target
    parent=$(dirname -- "$dump_out")
    [ -d "$parent" ] || die "LOADTEST_CORPUS_DUMP_OUT parent directory $parent does not exist"
    [ -w "$parent" ] || die "LOADTEST_CORPUS_DUMP_OUT parent directory $parent is not writable"
    for target in "$dump_out" "$dump_out.json" "$dump_out.booted" "$dump_out.booted.json"; do
      [ ! -e "$target" ] && [ ! -L "$target" ] ||
        die "corpus output path $target is occupied. Set LOADTEST_CORPUS_DUMP_OUT to an unused path."
    done
  fi
  if [ "$corpus" = dispatch-seed ]; then
    corpus_boot_seconds >/dev/null
  fi
}

corpus_boot_seconds() {
  local seconds=${LOADTEST_CORPUS_BOOT_SECONDS:-10800}
  if ! [[ $seconds =~ ^[1-9][0-9]{0,4}$ ]] || ((seconds > 86400)); then
    die "LOADTEST_CORPUS_BOOT_SECONDS must be a whole number of seconds from 1 to 86400, not '$seconds'"
  fi
  printf '%s\n' "$seconds"
}

issue_list_scale_options_check() {
  local min_events=$1 polls=$2 asks_census=$3 option=""
  [ -z "$min_events" ] || option=--min-events
  [ "$polls" != true ] || option=--polls
  [ -z "$asks_census" ] || option=--asks-census
  [ -z "${LOADTEST_ISSUE_LIST_PROFILE:-}" ] || option=LOADTEST_ISSUE_LIST_PROFILE
  [ -z "$option" ] ||
    die "the corpus issue-list-scale is the issue list's alone, at LOADTEST_ISSUE_LIST_ISSUES issues: seed does not take $option with it"
}

issue_list_scale_issues() {
  [[ ${LOADTEST_ISSUE_LIST_ISSUES:-} =~ ^[1-9][0-9]*$ ]] ||
    die "--corpus issue-list-scale needs LOADTEST_ISSUE_LIST_ISSUES, the issues of its corpus, a positive whole number, not '${LOADTEST_ISSUE_LIST_ISSUES:-}'"
  printf '%s\n' "$LOADTEST_ISSUE_LIST_ISSUES"
}

replay_download() {
  if [ -z "${DISPATCH_TOKEN_FILE:-}" ] && command -v dispatch >/dev/null; then
    note "downloading dispatch://$2/artifact/$3 version $4 (dispatch api)"
    dispatch api --path "/api/v1/issues/$2/artifacts/$3/versions/$4" >"$1"
    return
  fi
  [ -n "${DISPATCH_URL:-}" ] || die "DISPATCH_URL is not set: set it and DISPATCH_TOKEN_FILE to download the replay's parts, or pass --from-dir"
  [ -r "${DISPATCH_TOKEN_FILE:-}" ] || die "DISPATCH_TOKEN_FILE does not name a readable file: set it to download the replay's parts, or pass --from-dir"
  local token artifact api=${DISPATCH_URL%/}/api/v2
  token=$(<"$DISPATCH_TOKEN_FILE")
  token=${token//[$'\r\n\t ']/}
  note "downloading dispatch://$2/artifact/$3 version $4"
  artifact=$(printf 'Authorization: Bearer %s\n' "$token" |
    curl -q -fsSL --retry 3 --max-time 900 -H @- "$api/issues/$2/artifacts?slug=$3" |
    jq -er --arg slug "$3" '.items[] | select(.slug == $slug) | .id') || return 1
  printf 'Authorization: Bearer %s\n' "$token" |
    curl -q -fsSL --retry 3 --max-time 900 -H @- -o "$1" "$api/artifacts/$artifact/versions/$4"
}

replay_fetch_part() {
  local entry=$1 issue=$2 from_dir=$3 parts_dir=$4 file slug version want
  file=$(jq -er .file <<<"$entry")
  slug=$(jq -er .slug <<<"$entry")
  version=$(jq -er .version <<<"$entry")
  want=$(jq -er .sha256 <<<"$entry")
  [[ $file =~ ^[A-Za-z0-9._-]+$ ]] || die "the manifest's part file '$file' is not a plain file name"
  local dst=$parts_dir/$file
  if [ -f "$dst" ] && [ "$(sha256_of "$dst")" = "$want" ]; then
    note "part $file: kept (sha256 matches)"
    return 0
  fi
  local tmp=$dst.tmp
  rm -f -- "$tmp"
  if [ -n "$from_dir" ]; then
    [ -f "$from_dir/$file" ] || die "part $file: not in --from-dir $from_dir"
    cp -- "$from_dir/$file" "$tmp"
  elif ! replay_download "$tmp" "$issue" "$slug" "$version"; then
    rm -f -- "$tmp"
    die "part $file: the download of dispatch://$issue/artifact/$slug version $version failed"
  fi
  local got
  got=$(sha256_of "$tmp")
  if [ "$got" != "$want" ]; then
    rm -f -- "$tmp" "$dst"
    die "part $file: sha256 $got, the manifest says $want; deleted it"
  fi
  mv -f -- "$tmp" "$dst"
  note "part $file: $(stat -c %s -- "$dst") bytes, sha256 matches"
}

REPLAY_UNINDEXABLE_SEED_SHA256=9b0349e48790a80eafe98e3698f999024579020d3cc54289f5d83af037fd6ca0
REPLAY_UNINDEXABLE_ARTIFACTS=(
  6d24d231-20c9-41b1-9d43-8ac68d79b843
  8d394b39-3288-41c8-b7c9-b3ddd3374ae6
  ab484197-58f4-4279-bcbb-ec453dbb47ac
  ec571e3c-d70e-4ea1-abdb-997dc40d3321
)
replay_unindexable_ids_sql() {
  [ "$1" = "$REPLAY_UNINDEXABLE_SEED_SHA256" ] || return 0
  local ids
  ids=$(printf "'%s'," "${REPLAY_UNINDEXABLE_ARTIFACTS[@]}")
  printf '%s\n' "${ids%,}"
}
replay_block_index_skip() {
  local ids
  ids=$(replay_unindexable_ids_sql "$1")
  [ -z "$ids" ] || printf ' and artifact_id not in (%s)\n' "$ids"
}

replay_fetch_parts() {
  local manifest=$1 which=$2 parts_dir=$3 from_dir=$4 key issue entry want got
  case $which in
    bundle) key=tar_zst_sha256 ;;
    seed) key=dump_sha256 ;;
    *) die "replay_fetch_parts: no part list $which" ;;
  esac
  [ -n "${LOADTEST_REPLAY_ISSUE:-}" ] ||
    die "LOADTEST_REPLAY_ISSUE is not set: set it to the issue the replay's parts are file artifacts of (the manifest names none)"
  issue=$LOADTEST_REPLAY_ISSUE
  mkdir -p -- "$parts_dir"
  REPLAY_PARTS=()
  while IFS= read -r entry; do
    replay_fetch_part "$entry" "$issue" "$from_dir" "$parts_dir"
    REPLAY_PARTS+=("$parts_dir/$(jq -r .file <<<"$entry")")
  done < <(jq -c --arg w "$which" '.[$w].parts[]' "$manifest")
  ((${#REPLAY_PARTS[@]} > 0)) || die "$manifest lists no $which parts"
  want=$(jq -er --arg w "$which" --arg k "$key" '.[$w][$k]' "$manifest")
  got=$(joined_sha256 "${REPLAY_PARTS[@]}")
  [ "$got" = "$want" ] || die "the joined $which parts' sha256 is $got, the manifest's $key $want"
}

replay_get_bundle() {
  local manifest=$1 dir=$2 from_dir=$3 loadgen_cmd=$4 want
  replay_fetch_parts "$manifest" bundle "$dir/parts" "$from_dir"
  want=$(jq -er .bundle.tar_zst_sha256 "$manifest")
  local bundle=$dir/bundle marker=$dir/bundle.unpacked.json meta=bundle.meta.json
  if [ -f "$marker" ] && [ "$(jq -r .tar_zst_sha256 "$marker")" = "$want" ] && [ -f "$bundle/$meta" ] &&
    [ "$(jq -r .bundle_meta_sha256 "$marker")" = "$(sha256_of "$bundle/$meta")" ]; then
    note "bundle at $bundle is already unpacked from these parts; kept"
  else
    rm -f -- "$marker"
    rm -rf -- "$bundle.tmp"
    note "unpacking the bundle into $bundle"
    "$loadgen_cmd" replay-unpack -out "$bundle.tmp" "${REPLAY_PARTS[@]}" || die "loadgen replay-unpack of the bundle's parts failed"
    rm -rf -- "$bundle"
    mv -- "$bundle.tmp" "$bundle"
    jq -n --arg tar "$want" --arg meta "$(sha256_of "$bundle/$meta")" \
      '{tar_zst_sha256: $tar, bundle_meta_sha256: $meta}' >"$marker"
  fi
  REPLAY_BUNDLE_VERIFIED=$("$loadgen_cmd" replay-verify-bundle -dir "$bundle") || die "the bundle at $bundle does not verify (above)"
  note "bundle verified: $REPLAY_BUNDLE_VERIFIED"
}
