#!/usr/bin/env bash
set -euo pipefail
set +x

real=${SKEW_DOCKER:?}
evidence=${SKEW_ARM_EVIDENCE:?}
image=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442
env_form=$'^POSTGRES_PASSWORD=[0-9a-f]{32}\n$'
inspect_seconds=10 psql_seconds=5 pg_address='' address_error='' budget_end=0 limit_seconds=''
no_attempt=3 refusal='no database password in the private copy of the env file'
errors=${SKEW_ARM_PRIVATE:?}/psql-errors.$$

failed() {
  printf 'verification failed: %s\n' "$*"
  printf 'skew Docker: %s\n' "$*" >&2
}

outcome() {
  case $1 in
    124 | 137) printf 'timed out after %s s' "$2" ;;
    *) printf 'exited %s' "$1" ;;
  esac
}

redact() {
  LC_ALL=C sed -E 's/[[:xdigit:]]{32}/[redacted]/g; s#(postgres(ql)?://[^/@:]+):[^/@]+@#\1:[redacted]@#g'
}

lookup_address() {
  local status=0
  pg_address=$(timeout --foreground -k 0.2 "$inspect_seconds" "$real" inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' "$1") || status=$?
  if ((status == 0)) && [[ $pg_address =~ ^[0-9a-f.:]+$ ]]; then return 0; fi
  address_error="docker inspect of the bridge address of $1 $(outcome "$status" "$inspect_seconds") with '${pg_address:0:80}'"
  pg_address=''
  return 1
}

host_psql() {
  local name=$1 password
  shift
  if [[ -z $pg_address ]] && ! lookup_address "$name"; then
    echo "$address_error" >&2
    return 2
  fi
  { IFS= read -r password <"$SKEW_ARM_PRIVATE/password"; } 2>/dev/null && [[ $password =~ ^[0-9a-f]{32}$ ]] ||
    { echo "$refusal" >&2; return "$no_attempt"; }
  PGPASSWORD=$password PGCONNECT_TIMEOUT=3 timeout --foreground -k 0.2 "$psql_seconds" \
    psql "postgres://postgres@$pg_address:5432/postgres?sslmode=disable" -XAtq "$@"
}

query() {
  local status=0 value reason=''
  value=$(host_psql "$1" "${@:3}" -c "$2" 2>"$errors") || status=$?
  if ((status == no_attempt)); then
    value="UNKNOWN (not read: $refusal)"
  elif ((status != 0)); then
    { IFS= read -r reason <"$errors"; } 2>/dev/null || true
    reason=$(redact <<<"$reason")
    value="UNKNOWN (psql $(outcome "$status" "$psql_seconds")${reason:+: ${reason:0:200}})"
  fi
  printf '%s' "$value"
  ((status == 0))
}

kernel_read() {
  query "$1" "select coalesce(pg_read_file('$2', true), 'UNKNOWN (no such file in the container)')"
}

sample() {
  local rows
  rows=$(query "$1" 'select datname, numbackends, xact_commit, tup_inserted, tup_returned from pg_stat_database where datname is not null order by datname' -F $'\t') ||
    { printf '%s' "$rows"; return 1; }
  [[ -n $rows ]] || { printf 'UNKNOWN (pg_stat_database returned no rows)'; return 1; }
  printf 'sample_utc\t%s\ndatname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\n%s\n' "$(date -u +%FT%TZ)" "$rows"
}

mount_for() {
  local path=$1 line id parent point current='' chain='' found='' prefix='' part i n next steps
  local -a ids=() parents=() points=() lines=() parts=()
  while IFS= read -r line; do
    read -r id parent _ _ point _ <<<"$line" || continue
    [[ $id =~ ^[0-9]+$ && $parent =~ ^[0-9]+$ ]] || continue
    ids+=("$id") parents+=("$parent") points+=("$point") lines+=("$line")
  done <<<"$2"
  n=0
  for i in "${!ids[@]}"; do
    [[ ${points[i]} == / && (${parents[i]} == "${ids[i]}" || " ${ids[*]} " != *" ${parents[i]} "*) ]] && { n=$((n + 1)) next=$i; }
  done
  ((n == 1)) || { printf 'no root\t\t'; return 0; }
  current=${ids[next]} chain=$current found=${lines[next]}
  IFS=/ read -r -a parts <<<"${path#/}" || true
  for part in '' "${parts[@]}"; do
    [[ -z $part && -n $prefix ]] && continue
    prefix=${prefix%/}/$part
    for ((steps = 0; steps <= ${#ids[@]}; steps++)); do
      n=0
      for i in "${!ids[@]}"; do
        [[ ${ids[i]} != "$current" && ${points[i]} == "$prefix" && ${parents[i]} == "$current" ]] && { n=$((n + 1)) next=$i; }
      done
      ((n == 0)) && break
      ((n == 1)) || { printf 'ambiguous\t%s\t%s' "$chain" "$found"; return 0; }
      current=${ids[next]} chain="$chain $current" found=${lines[next]}
    done
  done
  printf 'ok\t%s\t%s' "$chain" "$found"
}

one_tmpfs() {
  local label=$1 path=$2 status chain line point fstype options
  IFS=$'\t' read -r status chain line <<<"$(mount_for "$path" "$3")" || true
  printf '%s_mount_resolution=%s\n%s_mount_chain=%s\n%s_mount=%s\n' "$label" "$status" "$label" "$chain" "$label" "$line"
  read -r _ _ _ _ point _ <<<"$line" || true
  read -r fstype _ options <<<"${line#* - }" || true
  [[ $status == ok && $point == "$4" && $fstype == tmpfs && (-z ${5:-} || ,$options, == *,"$5",*) ]] ||
    { failed "the kernel serves $path from mount ${line%% *} at ${point:-UNKNOWN} ($status), not from a tmpfs at $4${5:+ with $5}"; return 1; }
}

readable() {
  [[ $2 != UNKNOWN* ]] || { failed "UNKNOWN $1: $2"; return 1; }
}

limits() {
  local name=$1 id=$2 settings nano memory swap shm actual_image cgroupns expected_image mounts tmpfs
  local cgroup cpu quota period maximum peak datadir mountinfo ready=false unread status
  [[ $id =~ ^[0-9a-f]{64}$ ]] || { failed 'UNKNOWN: Docker did not return a full Postgres container ID'; return 1; }
  settings=$(timeout --foreground -k 2 10 "$real" inspect -f \
    '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.ShmSize}} {{.Image}} {{.HostConfig.CgroupnsMode}}' "$id") ||
    { failed 'UNKNOWN: cannot inspect Docker HostConfig and image ID'; return 1; }
  read -r nano memory swap shm actual_image cgroupns <<<"$settings"
  [[ -n $actual_image ]] || { failed 'UNKNOWN: Docker did not report a Postgres image ID'; return 1; }
  mounts=$(timeout --foreground -k 2 10 "$real" inspect -f '{{json .HostConfig.Mounts}}' "$id") ||
    { failed 'UNKNOWN: cannot inspect Docker HostConfig.Mounts'; return 1; }
  tmpfs=$(timeout --foreground -k 2 10 "$real" inspect -f '{{json .HostConfig.Tmpfs}}' "$id") ||
    { failed 'UNKNOWN: cannot inspect Docker HostConfig.Tmpfs'; return 1; }
  printf 'container=%s\nid=%s\nimage_pin=%s\nimage_id=%s\nNanoCpus=%s\nMemory=%s\nMemorySwap=%s\nShmSize=%s\nCgroupnsMode=%s\nTmpfs=%s\nMounts=%s\n' \
    "$name" "$id" "$image" "$actual_image" "$nano" "$memory" "$swap" "$shm" "$cgroupns" "$tmpfs" "$mounts"
  expected_image=$(timeout --foreground -k 2 10 "$real" image inspect --format '{{.Id}}' "$SKEW_PG_TAG") ||
    { failed 'UNKNOWN: cannot inspect the pinned Postgres image ID'; return 1; }
  [[ $actual_image == "$expected_image" ]] || { failed "Postgres runs image $actual_image, not $expected_image"; return 1; }
  [[ $nano == 2000000000 && $memory == 2147483648 && $shm == 1073741824 ]] ||
    { failed "Docker records NanoCpus=$nano Memory=$memory ShmSize=$shm"; return 1; }
  [[ $mounts == '[{"Type":"tmpfs","Target":"/var/lib/postgresql"}]' ]] || { failed "Docker records the mounts $mounts"; return 1; }
  [[ $cgroupns == private ]] || { failed "Docker records the cgroup namespace mode '$cgroupns', not private"; return 1; }

  if lookup_address "$name"; then
    budget_end=$(($(now_ms) + 300000))
    unread='UNKNOWN (Postgres did not answer over the bridge network within 300 s)'
    while budget 5000; do
      psql_seconds=$limit_seconds
      status=0
      host_psql "$name" -c 'select 1' >/dev/null 2>&1 || status=$?
      if ((status == 0)); then ready=true; break; fi
      if ((status == no_attempt)); then unread="UNKNOWN (not read: $refusal)"; break; fi
      sleep 1
    done
    psql_seconds=5
  else
    unread="UNKNOWN ($address_error)"
  fi
  printf 'bridge_address=%s\n' "${pg_address:-UNKNOWN ($address_error)}"
  if [[ $ready == true ]]; then
    cgroup=$(kernel_read "$name" /proc/self/cgroup) || true
    cpu=$(kernel_read "$name" /sys/fs/cgroup/cpu.max) || true
    maximum=$(kernel_read "$name" /sys/fs/cgroup/memory.max) || true
    peak=$(kernel_read "$name" /sys/fs/cgroup/memory.peak) || true
    datadir=$(query "$name" 'show data_directory') || true
    mountinfo=$(kernel_read "$name" /proc/self/mountinfo) || true
  else
    cgroup=$unread cpu=$unread maximum=$unread peak=$unread datadir=$unread mountinfo=$unread
  fi
  printf 'kernel_reader=pg_read_file in the Postgres server process\n'
  printf 'cgroup_view=%s\n' "${cgroup//$'\n'/$'\n'cgroup_view=}"
  printf 'cpu.max=%s\nmemory.max=%s\nmemory.peak=%s\ndata_directory=%s\n' "$cpu" "$maximum" "$peak" "$datadir"
  printf 'mountinfo=%s\n' "${mountinfo//$'\n'/$'\n'mountinfo=}"
  readable /proc/self/cgroup "$cgroup" || return 1
  readable cpu.max "$cpu" || return 1
  readable memory.max "$maximum" || return 1
  readable memory.peak "$peak" || return 1
  readable data_directory "$datadir" || return 1
  readable /proc/self/mountinfo "$mountinfo" || return 1
  [[ $cgroup == 0::/ ]] || { failed "Postgres's /proc/self/cgroup is ${cgroup//$'\n'/; }, not the root 0::/ of its private cgroup namespace"; return 1; }
  read -r quota period <<<"$cpu" || true
  if ! [[ $quota =~ ^[1-9][0-9]*$ && $period =~ ^[1-9][0-9]*$ ]] || ((quota != 2 * period)); then
    failed "the container's kernel cpu.max is $cpu, not two CPUs"
    return 1
  fi
  [[ $maximum == 2147483648 ]] || { failed "the container's kernel memory.max is $maximum, not 2 GiB"; return 1; }
  [[ $peak =~ ^[1-9][0-9]*$ ]] || { failed "the container's kernel memory.peak is $peak"; return 1; }
  [[ $datadir == /* ]] || { failed "Postgres's data_directory is $datadir"; return 1; }
  one_tmpfs data "$datadir" "$mountinfo" /var/lib/postgresql || return 1
  one_tmpfs shm /dev/shm "$mountinfo" /dev/shm size=1048576k
}

list_owned() {
  timeout --foreground -k 1 5 "$real" ps -a --filter "name=^/${DAEMON_DISPATCH_SKEW_PG_PREFIX}-" --format '{{.Names}}'
}

now_ms() {
  local now=${EPOCHREALTIME//[!0-9]/}
  printf '%s' "$((10#$now / 1000))"
}

budget() {
  local left
  left=$((budget_end - $(now_ms) - 200))
  ((left <= $1)) || left=$1
  ((left >= 100)) || return 1
  printf -v limit_seconds '%d.%03d' "$((left / 1000))" "$((left % 1000))"
}

final_read() {
  if ! budget "$2"; then
    printf 'UNKNOWN (not read: no time left of the 4.5 s removal budget)'
    return 1
  fi
  psql_seconds=$limit_seconds
  case $1 in
    sample) sample "$name" ;;
    *) kernel_read "$name" "$1" ;;
  esac
}

final_evidence() {
  local start peak events rows='' state warn=0
  name=$1 start=$(now_ms)
  budget_end=$((start + 4500))
  if budget 1500; then
    inspect_seconds=$limit_seconds
    lookup_address "$name" || true
  else
    address_error='no time left of the 4.5 s removal budget'
  fi
  if [[ -n $pg_address ]]; then
    peak=$(final_read /sys/fs/cgroup/memory.peak 1500) || true
    events=$(final_read /sys/fs/cgroup/memory.events 1000) || true
  else
    peak="UNKNOWN ($address_error)" events=$peak
  fi
  printf 'memory.peak=%s\nmemory.events=%s\n' "$peak" "${events//$'\n'/; }" >"$evidence/postgres-final.txt" || warn=1
  if [[ $SKEW_ARM != pass ]]; then
    state='not read in this arm'
  elif [[ -z $pg_address ]]; then
    state="UNKNOWN ($address_error)"
  elif rows=$(final_read sample 4500); then
    if printf '%s\n' "$rows" >"$evidence/pg-stat-final.tsv"; then
      state="$(($(grep -c . <<<"$rows") - 2)) rows in pg-stat-final.tsv"
    else
      state='UNKNOWN (could not write pg-stat-final.tsv)' warn=1
    fi
  else
    state=$rows
  fi
  printf 'pg_stat_database=%s\nfinal_reads_ms=%s\n' "$state" "$(($(now_ms) - start))" >>"$evidence/postgres-final.txt" || warn=1
  if ((warn)); then echo 'skew Docker: could not write all of the final evidence before removal' >&2 || true; fi
}

trap '[[ ! -e $errors ]] || rm -f -- "$errors"' EXIT
case $1 in
  --sample) sample "$2" ;;
  --list) list_owned ;;
  --final-evidence) final_evidence "$2" ;;
  exec)
    if [[ ${3:-} == pg_isready && -s $SKEW_ARM_PRIVATE/container && $2 == "$(<"$SKEW_ARM_PRIVATE/container")" ]]; then
      status=0
      host_psql "$2" -c 'select 1' >/dev/null 2>&1 || status=$?
      ((status != no_attempt)) || echo "skew Docker: $refusal; the readiness probe ran no psql" >&2
      exit "$status"
    fi
    exec "$real" "$@"
    ;;
  run)
    args=() name='' envfile='' matched=false
    shift
    while (($#)); do
      case $1 in
        --name) name=$2 ;;
        --env-file)
          [[ -z $envfile ]] || { echo 'skew Docker: the script-owned Postgres takes one --env-file' >&2; exit 1; }
          envfile=$2 ;;
        -e | -e?* | --env | --env=* | --env-file=*)
          echo 'skew Docker: the script-owned Postgres takes its environment from one --env-file alone' >&2
          exit 1 ;;
        "$image")
          args+=("$SKEW_PG_TAG" "${@:2}")
          matched=true
          break ;;
      esac
      args+=("$1")
      shift
    done
    if [[ $matched != true || $name != "$DAEMON_DISPATCH_SKEW_PG_PREFIX-"* ||
      ! $envfile =~ ^"$TMPDIR"/daemon-dispatch-skew\.[A-Za-z0-9]{8}/postgres\.env$ ]]; then
      echo 'skew Docker: expected the script-owned Postgres, its env file and the pinned image' >&2
      exit 1
    fi
    mode=$(stat -c %a -- "$envfile") || { echo "skew Docker: cannot read the mode of the env file $envfile" >&2; exit 1; }
    printf '%s\n' "$envfile" >"$SKEW_ARM_PRIVATE/env-file"
    content=''
    if IFS= read -r -d '' content <"$envfile"; then content=''; fi
    if [[ $content =~ $env_form ]]; then
      password=${content:18:32} form='one line POSTGRES_PASSWORD=<32 hexadecimal digits>'
    else
      password='' form='UNKNOWN (not one line POSTGRES_PASSWORD=<32 hexadecimal digits>)'
    fi
    printf 'env_file_mode=%s\nenv_file_form=%s\n' "$mode" "$form" >"$evidence/env-file.txt"
    [[ $mode == 600 ]] || { echo 'skew Docker: the env file must have mode 0600' >&2; exit 1; }
    [[ -n $password ]] || { echo 'skew Docker: the env file must hold one line POSTGRES_PASSWORD=<32 hexadecimal digits>' >&2; exit 1; }
    for arg in "${args[@]}"; do
      [[ $arg != *"$password"* ]] || { echo 'skew Docker: a docker run argument holds the database password' >&2; exit 1; }
    done
    (umask 077 && printf '%s\n' "$password" >"$SKEW_ARM_PRIVATE/password") ||
      { echo 'skew Docker: could not write the private copy of the database password' >&2; exit 1; }
    (umask 077 && printf '%s\n' "$name" >"$SKEW_ARM_PRIVATE/intended-container") ||
      { echo "skew Docker: could not record the intended container name $name" >&2; exit 1; }
    id=$(timeout --foreground -k 5 120 "$real" run --pull=never "${args[@]}") ||
      { rc=$?; echo "skew Docker: docker run of $name $(outcome "$rc" 120)" >&2; exit 1; }
    verified=true
    report=$(limits "$name" "$id") || verified=false
    printf '%s\n' "$report" >"$evidence/postgres-limits.txt" ||
      { echo 'skew Docker: could not write the evidence postgres-limits.txt' >&2; exit 1; }
    if [[ $verified != true ]]; then
      echo 'skew Docker: the running Postgres image, mounts or effective cgroup limits failed verification' >&2
      exit 1
    fi
    listed=$(list_owned) || listed=UNKNOWN
    printf 'docker ps -a matches while Postgres is running: %s\n' "${listed:-none}" >"$evidence/cleanup-control.txt"
    [[ $listed == "$name" ]] || { echo 'skew Docker: the cleanup filter did not identify the live Postgres container' >&2; exit 1; }
    printf '%s\n' "$name" >"$SKEW_ARM_PRIVATE/container"
    printf '%s\n' "$id"
    ;;
  rm)
    name=${!#}
    if [[ -s $SKEW_ARM_PRIVATE/container && $name == "$(<"$SKEW_ARM_PRIVATE/container")" ]]; then
      timeout --foreground -k 0.5 5 "$BASH" "${BASH_SOURCE[0]}" --final-evidence "$name" || true
    fi
    exec timeout --foreground -k 5 60 "$real" "$@"
    ;;
  *) exec "$real" "$@" ;;
esac
