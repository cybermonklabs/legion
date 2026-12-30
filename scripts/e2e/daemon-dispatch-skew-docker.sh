#!/usr/bin/env bash
set -euo pipefail

real=${SKEW_DOCKER:?}
evidence=${SKEW_ARM_EVIDENCE:?}
image=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442

sample() {
  local rows
  rows=$(timeout --foreground 4 "$real" exec --user postgres "$1" psql -XAtq -F $'\t' -U postgres -d postgres \
    -c 'select datname, numbackends, xact_commit, tup_inserted, tup_returned from pg_stat_database where datname is not null order by datname' 2>/dev/null) || return 1
  [[ -n $rows ]] || return 1
  printf 'sample_utc\t%s\ndatname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\n%s\n' "$(date -u +%FT%TZ)" "$rows"
}

limits() {
  local name=$1 id=$2 nano memory swap shm actual_image expected_image mounts tmpfs path cpu quota period maximum peak
  read -r nano memory swap shm actual_image < <("$real" inspect -f \
    '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.ShmSize}} {{.Image}}' "$id") || return 1
  [[ -n $actual_image ]] || return 1
  [[ $id =~ ^[0-9a-f]{64}$ ]] || return 1
  mounts=$("$real" inspect -f '{{json .HostConfig.Mounts}}' "$id") || return 1
  tmpfs=$("$real" inspect -f '{{json .HostConfig.Tmpfs}}' "$id") || return 1
  printf 'container=%s\nid=%s\nimage_pin=%s\nimage_id=%s\nNanoCpus=%s\nMemory=%s\nMemorySwap=%s\nShmSize=%s\nTmpfs=%s\nMounts=%s\n' \
    "$name" "$id" "$image" "$actual_image" "$nano" "$memory" "$swap" "$shm" "$tmpfs" "$mounts"
  expected_image=$("$real" image inspect --format '{{.Id}}' "$SKEW_PG_TAG") || return 1
  [[ $actual_image == "$expected_image" ]] || return 1
  [[ $nano == 2000000000 && $memory == 2147483648 && $shm == 1073741824 ]] || return 1
  # shellcheck disable=SC2016
  timeout --foreground 5 "$real" exec "$id" awk '$5 == "/var/lib/postgresql" && $(NF-2) == "tmpfs" {print; found=1} END {exit !found}' /proc/self/mountinfo || return 1
  path=/sys/fs/cgroup/legion-test-containers/$id
  printf 'cgroup=%s\n' "$path"
  cpu=$(cat "$path/cpu.max" 2>/dev/null) || cpu=UNKNOWN
  maximum=$(cat "$path/memory.max" 2>/dev/null) || maximum=UNKNOWN
  peak=$(cat "$path/memory.peak" 2>/dev/null) || peak=UNKNOWN
  printf 'cpu.max=%s\nmemory.max=%s\nmemory.peak=%s\n' "$cpu" "$maximum" "$peak"
  read -r quota period <<<"$cpu" || return 1
  [[ $quota =~ ^[0-9]+$ && $period =~ ^[1-9][0-9]*$ && $maximum == 2147483648 && $peak =~ ^[0-9]+$ ]] || return 1
  ((quota == 2 * period))
}

list_owned() {
  timeout --foreground 5 "$real" ps -a --filter "name=^/${DAEMON_DISPATCH_SKEW_PG_PREFIX}-" --format '{{.Names}}'
}

case $1 in
  --sample) sample "$2" ;;
  --list) list_owned ;;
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
    if ! limits "$name" "$id" >"$evidence/postgres-limits.txt"; then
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
      id=$("$real" inspect -f '{{.Id}}' "$name") || id=''
      if [[ $id =~ ^[0-9a-f]{64}$ ]] && read -r peak <"/sys/fs/cgroup/legion-test-containers/$id/memory.peak"; then
        printf 'memory.peak=%s\n' "$peak" >"$evidence/postgres-final-peak.txt"
      fi
      if [[ $SKEW_ARM == pass ]] && rows=$(sample "$name"); then
        printf '%s\n' "$rows" >"$evidence/pg-stat-final.tsv"
      fi
    fi
    exec "$real" "$@"
    ;;
  *) exec "$real" "$@" ;;
esac
