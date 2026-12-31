#!/usr/bin/env bash
set -euo pipefail
set +x # the wrapper handles the database password below; a trace would print it

real=${SKEW_DOCKER:?}
evidence=${SKEW_ARM_EVIDENCE:?}
image=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442

# The test Docker of a --grade-docker Job cannot start a process in a running container: `docker exec` fails there
# with "error executing setns process". So the wrapper reads Postgres, and the container's own kernel view, only
# over the bridge network with psql, as the skew script's own queries do. The password comes from the script's
# env file through PGPASSWORD, never a command line.
host_psql() {
  local name=$1 address envfile line
  shift
  address=$(timeout --foreground -k 2 10 "$real" inspect -f '{{.NetworkSettings.Networks.bridge.IPAddress}}' "$name") &&
    [[ -n $address ]] || { echo "no address of $name on Docker's bridge network" >&2; return 2; }
  envfile=$(<"$SKEW_ARM_PRIVATE/env-file") && read -r line <"$envfile" && [[ $line == POSTGRES_PASSWORD=?* ]] ||
    { echo "no POSTGRES_PASSWORD line in the env file that the skew script gave Docker" >&2; return 2; }
  PGPASSWORD=${line#POSTGRES_PASSWORD=} PGCONNECT_TIMEOUT=3 timeout --foreground -k 2 5 \
    psql "postgres://postgres@$address:5432/postgres?sslmode=disable" -XAtq "$@"
}

# Prints the rows of one query. When the query fails it prints UNKNOWN with psql's exit status and the first line of
# its error, any 32-digit hexadecimal string (the form of the password) and any URL password removed, and fails.
query() {
  local status=0 value errors reason=''
  errors=$(mktemp "$SKEW_ARM_PRIVATE/psql-errors.XXXXXX") || { printf 'UNKNOWN (no file for psql errors)'; return 1; }
  value=$(host_psql "$1" -c "$2" 2>"$errors") || status=$?
  if ((status != 0)); then
    IFS= read -r reason <"$errors" || true
    reason=$(sed -E 's/[[:xdigit:]]{32}/[redacted]/g; s#(postgres(ql)?://[^/@:]+):[^/@]+@#\1:[redacted]@#g' <<<"$reason")
    value="UNKNOWN (psql exited $status: ${reason:0:200})"
  fi
  rm -f -- "$errors"
  printf '%s' "$value"
  return "$((status != 0))"
}

# A superuser's pg_read_file runs in the Postgres server process, so it reads the file as the kernel shows it inside
# the container's mount and cgroup namespaces.
kernel_read() {
  query "$1" "select coalesce(pg_read_file('$2', true), 'UNKNOWN (no such file in the container)')"
}

sample() {
  local rows
  rows=$(host_psql "$1" -F $'\t' \
    -c 'select datname, numbackends, xact_commit, tup_inserted, tup_returned from pg_stat_database where datname is not null order by datname' 2>/dev/null) || return 1
  [[ -n $rows ]] || return 1
  printf 'sample_utc\t%s\ndatname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\n%s\n' "$(date -u +%FT%TZ)" "$rows"
}

# Resolves path $1 the way the kernel does, from the mountinfo text $2, and prints a status (ok, ambiguous or
# "no root"), a tab, the chain of mount IDs, a tab, and the line of the mount that serves the path. It starts at the
# root mount, the mount at / whose parent is itself or is not listed (proc_pid_mountinfo(5) allows both). Then, for /
# and for each parent directory of the path in turn, it follows the mount at that directory whose parent is the mount
# it holds so far, and again for each mount stacked there. So a mount that covers an ancestor directory hides every
# mount below it that is not its child. Two mounts that could serve one step are ambiguous.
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

# Checks that the mount which serves path $2 in mountinfo $3 is a tmpfs at $4, with the option $5 if given.
# $1 names it in the evidence.
one_tmpfs() {
  local label=$1 path=$2 status chain line point fstype options
  IFS=$'\t' read -r status chain line <<<"$(mount_for "$path" "$3")" || true
  printf '%s_mount_resolution=%s\n%s_mount_chain=%s\n%s_mount=%s\n' "$label" "$status" "$label" "$chain" "$label" "$line"
  read -r _ _ _ _ point _ <<<"$line" || true
  read -r fstype _ options <<<"${line#* - }" || true
  [[ $status == ok && $point == "$4" && $fstype == tmpfs && ( -z ${5:-} || ,$options, == *,"$5",* ) ]] ||
    { failed "the kernel serves $path from mount ${line%% *} at ${point:-UNKNOWN} ($status), not from a tmpfs at $4${5:+ with $5}"; return 1; }
}

failed() {
  printf 'verification failed: %s\n' "$*"
  printf 'skew Docker: %s\n' "$*" >&2
}

limits() {
  local name=$1 id=$2 nano memory swap shm actual_image cgroupns expected_image mounts tmpfs
  local cgroup cpu quota period maximum peak datadir mountinfo deadline ready=false
  read -r nano memory swap shm actual_image cgroupns < <("$real" inspect -f \
    '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.ShmSize}} {{.Image}} {{.HostConfig.CgroupnsMode}}' "$id") || return 1
  [[ -n $actual_image ]] || return 1
  [[ $id =~ ^[0-9a-f]{64}$ ]] || return 1
  mounts=$("$real" inspect -f '{{json .HostConfig.Mounts}}' "$id") || return 1
  tmpfs=$("$real" inspect -f '{{json .HostConfig.Tmpfs}}' "$id") || return 1
  printf 'container=%s\nid=%s\nimage_pin=%s\nimage_id=%s\nNanoCpus=%s\nMemory=%s\nMemorySwap=%s\nShmSize=%s\nCgroupnsMode=%s\nTmpfs=%s\nMounts=%s\n' \
    "$name" "$id" "$image" "$actual_image" "$nano" "$memory" "$swap" "$shm" "$cgroupns" "$tmpfs" "$mounts"
  expected_image=$("$real" image inspect --format '{{.Id}}' "$SKEW_PG_TAG") || return 1
  [[ $actual_image == "$expected_image" ]] || { failed "Postgres runs image $actual_image, not $expected_image"; return 1; }
  [[ $nano == 2000000000 && $memory == 2147483648 && $shm == 1073741824 ]] ||
    { failed "Docker records NanoCpus=$nano Memory=$memory ShmSize=$shm"; return 1; }
  [[ $mounts == '[{"Type":"tmpfs","Target":"/var/lib/postgresql"}]' ]] || { failed "Docker records the mounts $mounts"; return 1; }
  # In a private cgroup namespace, the server's /sys/fs/cgroup is the container's own cgroup.
  [[ $cgroupns == private ]] || { failed "Docker records the cgroup namespace mode '$cgroupns', not private"; return 1; }

  deadline=$((SECONDS + 300))
  while ((SECONDS < deadline)); do
    if host_psql "$name" -c 'select 1' >/dev/null 2>&1; then
      ((SECONDS <= deadline)) && ready=true
      break
    fi
    sleep 1
  done
  [[ $ready == true ]] || { failed 'UNKNOWN kernel limits: Postgres did not answer over the bridge network within 300 s'; return 1; }
  cgroup=$(kernel_read "$name" /proc/self/cgroup) || true
  cpu=$(kernel_read "$name" /sys/fs/cgroup/cpu.max) || true
  maximum=$(kernel_read "$name" /sys/fs/cgroup/memory.max) || true
  peak=$(kernel_read "$name" /sys/fs/cgroup/memory.peak) || true
  datadir=$(query "$name" 'show data_directory') || true
  mountinfo=$(kernel_read "$name" /proc/self/mountinfo) || true
  printf 'kernel_reader=pg_read_file in the Postgres server process\ncgroup_view=%s\ncpu.max=%s\nmemory.max=%s\nmemory.peak=%s\ndata_directory=%s\n' \
    "$cgroup" "$cpu" "$maximum" "$peak" "$datadir"
  printf 'mountinfo=%s\n' "${mountinfo//$'\n'/$'\n'mountinfo=}"
  [[ $cgroup == 0::/ ]] || { failed "Postgres's /proc/self/cgroup is $cgroup, not the root 0::/ of its private cgroup namespace"; return 1; }
  read -r quota period <<<"$cpu" || true
  if ! [[ $quota =~ ^[0-9]+$ && $period =~ ^[1-9][0-9]*$ ]] || ((quota != 2 * period)); then
    failed "the container's kernel cpu.max is $cpu, not two CPUs"
    return 1
  fi
  [[ $maximum == 2147483648 ]] || { failed "the container's kernel memory.max is $maximum, not 2 GiB"; return 1; }
  [[ $peak =~ ^[0-9]+$ ]] || { failed "the container's kernel memory.peak is $peak"; return 1; }
  [[ $datadir == /* ]] || { failed "Postgres's data_directory is $datadir"; return 1; }
  one_tmpfs data "$datadir" "$mountinfo" /var/lib/postgresql || return 1
  one_tmpfs shm /dev/shm "$mountinfo" /dev/shm size=1048576k
}

list_owned() {
  timeout --foreground 5 "$real" ps -a --filter "name=^/${DAEMON_DISPATCH_SKEW_PG_PREFIX}-" --format '{{.Names}}'
}

case $1 in
  --sample) sample "$2" ;;
  --list) list_owned ;;
  exec)
    # The skew script's readiness probe, `docker exec <its Postgres> pg_isready ...`, becomes a query of that server
    # over the bridge network; any other exec goes to Docker unchanged.
    if [[ ${3:-} == pg_isready && -s $SKEW_ARM_PRIVATE/container && $2 == "$(<"$SKEW_ARM_PRIVATE/container")" ]]; then
      host_psql "$2" -c 'select 1' >/dev/null 2>&1
      exit
    fi
    exec "$real" "$@"
    ;;
  run)
    args=() name='' envfile='' matched=false
    shift
    while (($#)); do
      case $1 in
        --name) name=$2 ;;
        --env-file) envfile=$2 ;;
        "$image")
          args+=("$SKEW_PG_TAG" "${@:2}")
          matched=true
          break ;;
      esac
      args+=("$1")
      shift
    done
    if [[ $matched != true || $name != "$DAEMON_DISPATCH_SKEW_PG_PREFIX-"* || $envfile != "$TMPDIR"/daemon-dispatch-skew.*/postgres.env ]]; then
      echo 'skew Docker: expected the script-owned Postgres, its env file and the pinned image' >&2
      exit 1
    fi
    mode=$(stat -c %a -- "$envfile")
    printf '%s\n' "$envfile" >"$SKEW_ARM_PRIVATE/env-file"
    printf 'env_file_mode=%s\n' "$mode" >"$evidence/env-file.txt"
    [[ $mode == 600 ]] || { echo 'skew Docker: the env file must have mode 0600' >&2; exit 1; }
    id=$("$real" run --pull=never "${args[@]}")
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
      # The evidence must not stop the removal: a failed read is recorded as UNKNOWN, a failed write is reported.
      peak=$(kernel_read "$name" /sys/fs/cgroup/memory.peak) || true
      { printf 'memory.peak=%s\n' "$peak" >"$evidence/postgres-final-peak.txt"; } 2>/dev/null ||
        echo 'skew Docker: could not write the evidence postgres-final-peak.txt' >&2 || true
      if [[ $SKEW_ARM == pass ]] && rows=$(sample "$name"); then
        { printf '%s\n' "$rows" >"$evidence/pg-stat-final.tsv"; } 2>/dev/null ||
          echo 'skew Docker: could not write the evidence pg-stat-final.tsv' >&2 || true
      fi
    fi
    exec "$real" "$@"
    ;;
  *) exec "$real" "$@" ;;
esac
