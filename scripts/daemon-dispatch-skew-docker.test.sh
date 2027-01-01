#!/usr/bin/env bash
set -euo pipefail

repository=$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)
wrapper=$repository/scripts/e2e/daemon-dispatch-skew-docker.sh
work=$(mktemp -d "${TEST_TMPDIR:-${TMPDIR:-/tmp}}/skew-docker-test.XXXXXXXX")
trap 'rm -rf -- "$work"' EXIT
# shellcheck source=bazel/sh/test-lib.sh
source "$repository/bazel/sh/test-lib.sh"

image=ghcr.io/cybermonklabs/legion/ci@sha256:9521c4ab0b2ae31cd2bcd7463955935f0d0ed836af89895f74ecc708a3314442
id=0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0
image_id=1ac8204f475c5a2bbb22a0a96e7081bff3ddd0c850d94100cf2ec0d9229a71fb
bin=$work/bin
mkdir -p "$bin"
FIXTURE_TIMEOUT=$(command -v timeout)
export FIXTURE_TIMEOUT

cat >"$bin/timeout" <<'SH'
#!/bin/sh
set -eu
printf '%s\n' "$*" >>"$FIXTURE/timeout.log"
if [ "$#" -ge 6 ] && [ "$1 $2" = '--foreground -k' ] && [ -e "$FIXTURE/state/$6-hang" ]; then
  shift 4
  exec "$FIXTURE_TIMEOUT" --foreground -k 1 1 "$@"
fi
exec "$FIXTURE_TIMEOUT" "$@"
SH

cat >"$bin/docker" <<'SH'
#!/bin/sh
set -eu
state=$FIXTURE/state
printf '%s\n' "$*" >>"$FIXTURE/docker.log"
show() { while IFS= read -r line || [ -n "$line" ]; do printf '%s\n' "$line"; done <"$1"; }
hang() { printf '%s\n' "$$" >>"$FIXTURE/hung.pids"; trap '' TERM; exec sleep 30; }
case $1 in
  run)
    shift
    printf '%s\n' "$@" >"$FIXTURE/run.args"
    [ ! -e "$FIXTURE/priv/intended-container" ] || cp "$FIXTURE/priv/intended-container" "$FIXTURE/intended-at-run"
    [ ! -e "$state/run-fail" ] || exit 1
    while [ $# -gt 1 ]; do
      if [ "$1" = --name ]; then printf '%s\n' "$2" >"$FIXTURE/started"; break; fi
      shift
    done
    [ ! -e "$state/run-hang" ] || hang
    [ ! -e "$state/password-lost" ] || rm -f "$FIXTURE/priv/password"
    show "$state/id" ;;
  inspect)
    case $3 in
      '{{.NetworkSettings.Networks.bridge.IPAddress}}')
        [ ! -e "$state/address-hang" ] || hang
        [ ! -e "$state/address-fail" ] || exit 1
        echo 192.0.2.7 ;;
      '{{.HostConfig.NanoCpus}} {{.HostConfig.Memory}} {{.HostConfig.MemorySwap}} {{.HostConfig.ShmSize}} {{.Image}} {{.HostConfig.CgroupnsMode}}')
        [ ! -e "$state/settings-fail" ] || exit 1
        show "$state/settings" ;;
      '{{json .HostConfig.Mounts}}')
        [ ! -e "$state/mounts-fail" ] || exit 1
        show "$state/mounts" ;;
      '{{json .HostConfig.Tmpfs}}')
        [ ! -e "$state/tmpfs-fail" ] || exit 1
        echo null ;;
      *) echo "unexpected inspect: $*" >&2; exit 1 ;;
    esac ;;
  image)
    [ ! -e "$state/image-fail" ] || exit 1
    show "$state/image" ;;
  ps)
    [ ! -e "$state/ps-fail" ] || exit 1
    if [ -e "$state/ps" ]; then show "$state/ps"; elif [ -e "$FIXTURE/started" ]; then show "$FIXTURE/started"; fi ;;
  rm)
    date +%s%6N >"$FIXTURE/rm.time"
    shift
    printf '%s\n' "$@" >"$FIXTURE/rm.args"
    [ ! -e "$state/rm-hang" ] || hang ;;
esac
SH

cat >"$bin/psql" <<'SH'
#!/bin/sh
set -eu
kernel=$FIXTURE/kernel
quote="'"
printf '%s\n' "$*" >>"$FIXTURE/psql.log"
printf '%s\n' "${PGPASSWORD:-}" >>"$FIXTURE/psql.passwords"
show() { while IFS= read -r line || [ -n "$line" ]; do printf '%s\n' "$line"; done <"$1"; }
hang() { printf '%s\n' "$$" >>"$FIXTURE/hung.pids"; trap '' TERM; exec sleep 30; }
sql=''
while [ $# -gt 1 ]; do
  if [ "$1" = -c ]; then sql=$2; fi
  shift
done
[ ! -e "$FIXTURE/state/psql-hang" ] || hang
answer() {
  [ ! -e "$kernel/$1.hang" ] || hang
  if [ -e "$kernel/$1.error" ]; then show "$kernel/$1.error" >&2; exit 2; fi
  if [ -e "$kernel/$1" ]; then show "$kernel/$1"; else echo 'UNKNOWN (no such file in the container)'; fi
}
case $sql in
  'select 1') answer ready ;;
  "select coalesce(pg_read_file($quote"*)
    path=${sql#*pg_read_file("$quote"}
    path=${path%%"$quote"*}
    answer "${path##*/}" ;;
  'show data_directory') answer data_directory ;;
  *pg_stat_database*) answer pg_stat ;;
  *) echo "unexpected query: $sql" >&2; exit 3 ;;
esac
SH
chmod +x "$bin/docker" "$bin/psql" "$bin/timeout"

mountinfo_text() {
  local root='492 400 0:50 / / rw,relatime - overlay overlay rw,lowerdir=x'
  local dev='495 492 0:51 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k'
  local shm='500 495 0:112 / /dev/shm rw,nosuid,nodev,noexec,relatime - tmpfs shm rw,size=1048576k'
  local data='504 492 0:113 / /var/lib/postgresql rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw'
  local self_root='492 492 0:50 / / rw,relatime - overlay overlay rw,lowerdir=x'
  case $1 in
    good) printf '%s\n' "$root" "$dev" "$shm" "$data" ;;
    root-self-parent) printf '%s\n' "$self_root" "$dev" "$shm" "$data" ;;
    dash-source) printf '%s\n' "$root" "$dev" '500 495 0:112 / /dev/shm rw - tmpfs - rw,size=1048576k' "$data" ;;
    stacked-tmpfs-over-ext4-ok)
      printf '%s\n' "$root" "$dev" "$shm" '504 492 8:1 / /var/lib/postgresql rw - ext4 /dev/vda1 rw' '505 504 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw' ;;
    tmpfs-on-the-ancestor-mount-ok)
      printf '%s\n' "$root" "$dev" "$shm" '506 492 8:1 / /var/lib rw - ext4 /dev/vda1 rw' '508 506 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw' ;;
    ancestor-ext4-over-var-lib) printf '%s\n' "$root" "$dev" "$shm" "$data" '506 492 8:1 / /var/lib rw,relatime - ext4 /dev/vda1 rw' ;;
    root-self-parent-ancestor-ext4) printf '%s\n' "$self_root" "$dev" "$shm" "$data" '506 492 8:1 / /var/lib rw,relatime - ext4 /dev/vda1 rw' ;;
    data-not-tmpfs) printf '%s\n' "$root" "$dev" "$shm" '504 492 8:1 / /var/lib/postgresql rw - ext4 /dev/vda1 rw' ;;
    deeper-volume) printf '%s\n' "$root" "$dev" "$shm" "$data" '510 504 8:1 /v /var/lib/postgresql/18 rw - ext4 /dev/vda1 rw' ;;
    deeper-tmpfs) printf '%s\n' "$root" "$dev" "$shm" "$data" '510 504 0:120 / /var/lib/postgresql/18 rw - tmpfs tmpfs rw' ;;
    no-root) printf '%s\n' "$dev" "$shm" "$data" ;;
    two-roots) printf '%s\n' "$root" '493 493 0:52 / / rw - overlay overlay rw' "$dev" "$shm" "$data" ;;
    two-roots-second-complete)
      printf '%s\n' "$root" '493 493 0:52 / / rw - overlay overlay rw' '495 493 0:51 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k' \
        '500 495 0:112 / /dev/shm rw - tmpfs shm rw,size=1048576k' '504 493 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw' ;;
    orphan-data-parent) printf '%s\n' "$root" "$dev" "$shm" '504 777 0:113 / /var/lib/postgresql rw - tmpfs tmpfs rw' ;;
    sibling-mounts-ambiguous) printf '%s\n' "$root" "$dev" "$shm" "$data" '511 492 0:115 / /var/lib/postgresql rw - tmpfs tmpfs rw' ;;
    similar-prefix) printf '%s\n' "$root" "$dev" "$shm" '508 492 0:115 / /var/lib/postgres rw - tmpfs tmpfs rw' ;;
    stacked-ext4-over-data) printf '%s\n' "$root" "$dev" "$shm" "$data" '505 504 8:1 / /var/lib/postgresql rw - ext4 /dev/vda1 rw' ;;
    ancestor-over-dev-hides-shm) printf '%s\n' "$root" "$dev" "$shm" "$data" '507 492 0:60 / /dev rw - tmpfs tmpfs rw' ;;
    stacked-shm-512m) printf '%s\n' "$root" "$dev" "$shm" "$data" '509 500 0:114 / /dev/shm rw - tmpfs shm rw,size=524288k' ;;
    root-self-parent-shm-512m) printf '%s\n' "$self_root" "$dev" "$shm" "$data" '509 500 0:114 / /dev/shm rw - tmpfs shm rw,size=524288k' ;;
    shm-512m) printf '%s\n' "$root" "$dev" '500 495 0:112 / /dev/shm rw - tmpfs shm rw,size=524288k' "$data" ;;
    grade-pod)
      cat <<'MOUNTS'
3931 3405 0:441 / / rw,relatime - overlay overlay rw,lowerdir=/l/1:/l/2,upperdir=/u,workdir=/w
3934 3931 0:503 / /proc rw,nosuid,nodev,noexec,relatime - proc proc rw
3940 3931 0:504 / /dev rw,nosuid - tmpfs tmpfs rw,size=65536k,mode=755,uid=2067333120,gid=2067333120,inode64
3941 3940 0:505 / /dev/pts rw,nosuid,noexec,relatime - devpts devpts rw,gid=2067333125,mode=620,ptmxmode=666
3942 3931 0:507 / /sys ro,nosuid,nodev,noexec,relatime - sysfs sysfs ro
3943 3942 0:28 / /sys/fs/cgroup ro,nosuid,nodev,noexec,relatime - cgroup2 cgroup rw
3958 3940 0:501 / /dev/mqueue rw,nosuid,nodev,noexec,relatime - mqueue mqueue rw
3959 3940 0:509 / /dev/shm rw,nosuid,nodev,noexec,relatime - tmpfs shm rw,size=1048576k,uid=2067333120,gid=2067333120,inode64
3960 3931 9:0 /containers/ID/resolv.conf /etc/resolv.conf rw,relatime,idmapped - ext4 /dev/md0 rw,discard,stripe=1024
3961 3931 9:0 /containers/ID/hostname /etc/hostname rw,relatime,idmapped - ext4 /dev/md0 rw,discard,stripe=1024
3962 3931 9:0 /containers/ID/hosts /etc/hosts rw,relatime,idmapped - ext4 /dev/md0 rw,discard,stripe=1024
3963 3931 0:510 / /var/lib/postgresql rw,nosuid,nodev,noexec,relatime - tmpfs tmpfs rw,uid=2067333120,gid=2067333120,inode64
3964 3940 0:5 /null /dev/null rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3965 3940 0:5 /random /dev/random rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3966 3940 0:5 /full /dev/full rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3967 3940 0:5 /tty /dev/tty rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3968 3940 0:5 /zero /dev/zero rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3969 3940 0:5 /urandom /dev/urandom rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3406 3934 0:503 /bus /proc/bus ro,nosuid,nodev,noexec,relatime - proc proc rw
3407 3934 0:503 /fs /proc/fs ro,nosuid,nodev,noexec,relatime - proc proc rw
3408 3934 0:503 /irq /proc/irq ro,nosuid,nodev,noexec,relatime - proc proc rw
3410 3934 0:503 /sys /proc/sys ro,nosuid,nodev,noexec,relatime - proc proc rw
3411 3934 0:503 /sysrq-trigger /proc/sysrq-trigger ro,nosuid,nodev,noexec,relatime - proc proc rw
3418 3934 0:511 / /proc/acpi ro,relatime - tmpfs tmpfs ro,uid=2067333120,gid=2067333120,inode64
3913 3934 0:5 /null /proc/interrupts rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3914 3934 0:5 /null /proc/kcore rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3915 3934 0:5 /null /proc/keys rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3916 3934 0:5 /null /proc/latency_stats rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3917 3934 0:5 /null /proc/timer_list rw,nosuid,noexec,relatime - devtmpfs devtmpfs rw,size=330193076k,nr_inodes=82548269,mode=755,inode64
3918 3934 0:512 / /proc/scsi ro,relatime - tmpfs tmpfs ro,uid=2067333120,gid=2067333120,inode64
3919 3942 0:513 / /sys/firmware ro,relatime - tmpfs tmpfs ro,uid=2067333120,gid=2067333120,inode64
MOUNTS
      ;;
    *) echo "no mountinfo fixture $1" >&2; return 1 ;;
  esac
}

kernel() { printf '%s\n' "$2" >"$fix/kernel/$1"; }
new_case() {
  case_name=$1
  fix=$work/case-$number
  mkdir -p "$fix/state" "$fix/kernel" "$fix/ev" "$fix/priv" "$fix/tmp/daemon-dispatch-skew.Ab12Cd34"
  envfile=$fix/tmp/daemon-dispatch-skew.Ab12Cd34/postgres.env
  password=$(od -An -N16 -tx1 /dev/urandom | tr -d ' \n')
  (umask 077 && printf 'POSTGRES_PASSWORD=%s\n' "$password" >"$envfile")
  printf '%s\n' "$id" >"$fix/state/id"
  printf '2000000000 2147483648 4294967296 1073741824 sha256:%s private\n' "$image_id" >"$fix/state/settings"
  printf '%s\n' '[{"Type":"tmpfs","Target":"/var/lib/postgresql"}]' >"$fix/state/mounts"
  printf 'sha256:%s\n' "$image_id" >"$fix/state/image"
  kernel ready 1
  kernel cgroup 0::/
  kernel cpu.max '200000 100000'
  kernel memory.max 2147483648
  kernel memory.peak 107757568
  kernel memory.events $'low 0\nhigh 0\nmax 0\noom 0\noom_kill 0\noom_group_kill 0'
  kernel data_directory /var/lib/postgresql/18/docker
  mountinfo_text good >"$fix/kernel/mountinfo"
  printf 'postgres\t1\t23\t0\t2209\ntemplate0\t0\t0\t0\t0\ntemplate1\t0\t905\t17958\t73792\n' >"$fix/kernel/pg_stat"
  arm=pass name=skew-fixture-pass-0a1b2c3d pre=() post=() target=$image
}
wrap() {
  local -a bound=()
  [[ -z ${wrap_seconds:-} ]] || bound=("$FIXTURE_TIMEOUT" -k 1 "$wrap_seconds")
  status=0
  output=$(FIXTURE=$fix SKEW_DOCKER=$bin/docker SKEW_ARM_EVIDENCE=$fix/ev SKEW_ARM_PRIVATE=$fix/priv SKEW_ARM=$arm \
    SKEW_PG_TAG=fixture/postgres:pinned DAEMON_DISPATCH_SKEW_PG_PREFIX=skew-fixture-$arm TMPDIR=$fix/tmp PATH="$bin:$PATH" \
    "${bound[@]}" bash "$wrapper" "$@" 2>"$fix/stderr") || status=$?
  errors=$(<"$fix/stderr")
}
start() {
  wrap run --detach --name "$name" --network bridge --cpus 2 --memory 2g --shm-size=1g \
    --mount type=tmpfs,destination=/var/lib/postgresql --env-file "$envfile" "${pre[@]}" "$target" \
    postgres -c fsync=off -c max_connections=1039 "${post[@]}"
}
remove() { wrap rm --force --volumes "${1:-$name}"; }
file_of() { if [[ -f $fix/$1 ]]; then printf '%s' "$(<"$fix/$1")"; fi; }
has_text() { grep -Fq -- "$2" <<<"$1" && echo true || echo false; }
has_line() { grep -Fxq -- "$2" "$fix/$1" 2>/dev/null && echo true || echo false; }
holds() { grep -lF -e "$1" -- "${@:2}" 2>/dev/null | wc -l; }
started() { grep -q '^run ' "$fix/docker.log" 2>/dev/null && echo true || echo false; }
removed() { is "$(file_of rm.args)" "$(printf '%s\n' --force --volumes "$name")"; }
running() {
  local pid alive=0
  while read -r pid; do
    if kill -0 "$pid" 2>/dev/null; then alive=$((alive + 1)); fi
  done <"$fix/hung.pids"
  echo "$alive"
}

refused() {
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: names the reason" "$(contains "$errors" "$1")"
  check "$case_name: starts no container" "$(is "$(started)" false)"
}

failed_start() {
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: records the failure by name" "$(has_line ev/postgres-limits.txt "verification failed: $1")"
  check "$case_name: prints the failure by name" "$(has_text "$errors" "skew Docker: $1")"
  check "$case_name: does not record the container as verified" "$(is "$(file_of priv/container)" '')"
}

elapsed_ms() {
  local from=${1//[!0-9]/} to
  to=$(file_of rm.time)
  to=${to//[!0-9]/}
  if [ -z "$to" ]; then echo never; else echo $(((to - from) / 1000)); fi
}

case_valid_start() {
  new_case 'a valid start'
  start
  check "$case_name: exits 0" "$(is "$status" 0)"
  check "$case_name: prints the container ID" "$(is "$output" "$id")"
  check "$case_name: starts the declared local image with --pull=never" "$(is "$(sed -n '1p;/^fixture\/postgres:pinned$/p' "$fix/run.args" | paste -sd ' ')" '--pull=never fixture/postgres:pinned')"
  check "$case_name: passes Docker no pinned digest" "$(is "$(holds "$image" "$fix/run.args")" 0)"
  check "$case_name: forwards every argument to docker run, the image as its pinned tag" "$(is "$(<"$fix/run.args")" "$(printf '%s\n' --pull=never --detach --name "$name" --network bridge --cpus 2 --memory 2g --shm-size=1g \
    --mount type=tmpfs,destination=/var/lib/postgresql --env-file "$envfile" fixture/postgres:pinned postgres -c fsync=off -c max_connections=1039)")"
  check "$case_name: records the env file's mode and form" "$(is "$(file_of ev/env-file.txt)" $'env_file_mode=600\nenv_file_form=one line POSTGRES_PASSWORD=<32 hexadecimal digits>')"
  check "$case_name: keeps a private copy of the password" "$(is "$(file_of priv/password)" "$password")"
  check "$case_name: keeps that copy readable by its user alone" "$(is "$(stat -c %a "$fix/priv/password")" 600)"
  check "$case_name: gives psql the password through PGPASSWORD alone" "$(is "$(sort -u "$fix/psql.passwords")" "$password")"
  check "$case_name: puts the password in no Docker or psql argument" "$(is "$(holds "$password" "$fix/docker.log" "$fix/psql.log" "$fix/run.args")" 0)"
  check "$case_name: records the verified container" "$(is "$(file_of priv/container)" "$name")"
  check "$case_name: records the intended container name before docker run" "$(is "$(file_of intended-at-run)" "$name")"
  check "$case_name: records the cleanup filter's live match" "$(is "$(file_of ev/cleanup-control.txt)" "docker ps -a matches while Postgres is running: $name")"
  check "$case_name: records Docker's limits" "$(is "$(grep -E '^(NanoCpus|Memory|MemorySwap|ShmSize|CgroupnsMode|Mounts)=' "$fix/ev/postgres-limits.txt" | paste -sd ' ')" 'NanoCpus=2000000000 Memory=2147483648 MemorySwap=4294967296 ShmSize=1073741824 CgroupnsMode=private Mounts=[{"Type":"tmpfs","Target":"/var/lib/postgresql"}]')"
  check "$case_name: records the kernel's limits" "$(is "$(grep -E '^(cgroup_view|cpu.max|memory.max|memory.peak|data_directory)=' "$fix/ev/postgres-limits.txt" | paste -sd ' ')" 'cgroup_view=0::/ cpu.max=200000 100000 memory.max=2147483648 memory.peak=107757568 data_directory=/var/lib/postgresql/18/docker')"
  check "$case_name: records the mount that serves each path" "$(is "$(grep -E '^(data|shm)_mount_(resolution|chain)=' "$fix/ev/postgres-limits.txt" | paste -sd ' ')" 'data_mount_resolution=ok data_mount_chain=492 504 shm_mount_resolution=ok shm_mount_chain=492 495 500')"
  check "$case_name: keeps the whole mountinfo" "$(is "$(grep -c '^mountinfo=' "$fix/ev/postgres-limits.txt")" 4)"
  check "$case_name: reports no failure" "$(is "$(grep -c 'verification failed' "$fix/ev/postgres-limits.txt" || true)" 0)"
  check "$case_name: records the bridge address it probed" "$(has_line ev/postgres-limits.txt bridge_address=192.0.2.7)"
  check "$case_name: bounds docker run by 120 s" "$(is "$(grep -c "^--foreground -k 5 120 $bin/docker run --pull=never " "$fix/timeout.log")" 1)"

  remove
  check "$case_name, then removal: reaches Docker" "$(removed)"
  check "$case_name, then removal: records the final kernel readings" "$(is "$(sed -n '1,2p' "$fix/ev/postgres-final.txt")" $'memory.peak=107757568\nmemory.events=low 0; high 0; max 0; oom 0; oom_kill 0; oom_group_kill 0')"
  check "$case_name, then removal: records the final pg_stat_database sample" "$(has_line ev/postgres-final.txt 'pg_stat_database=3 rows in pg-stat-final.tsv')"
  check "$case_name, then removal: keeps that sample" "$(is "$(sed -n '2,5p' "$fix/ev/pg-stat-final.tsv")" "$(printf 'datname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\n'; file_of kernel/pg_stat)")"
  check "$case_name, then removal: records the time of the final reads" "$(is "$(grep -Ec '^final_reads_ms=[0-9]+$' "$fix/ev/postgres-final.txt")" 1)"
  check "$case_name, then removal: leaves no psql error file" "$(is "$(compgen -G "$fix/priv/psql-errors.*" || true)" '')"
  check "$case_name, then removal: bounds docker rm by 60 s" "$(is "$(grep -Fxc -- "--foreground -k 5 60 $bin/docker rm --force --volumes $name" "$fix/timeout.log")" 1)"
}

case_run_fails() {
  new_case 'a docker run that fails'
  touch "$fix/state/run-fail"
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: names the failed docker run" "$(contains "$errors" "skew Docker: docker run of $name exited 1$")"
  check "$case_name: writes no limits evidence" "$(is "$(test -e "$fix/ev/postgres-limits.txt" && echo written || echo none)" none)"
  check "$case_name: does not record the container as verified" "$(is "$(file_of priv/container)" '')"
  check "$case_name: records the intended container name before docker run" "$(is "$(file_of intended-at-run)" "$name")"
}

case_run_hangs() {
  local began took observed
  new_case 'a docker run that hangs while SIGTERM is ignored'
  touch "$fix/state/run-hang"
  began=${EPOCHREALTIME//[!0-9]/}
  start
  took=$(((${EPOCHREALTIME//[!0-9]/} - began) / 1000))
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: names the timed-out docker run" "$(contains "$errors" "skew Docker: docker run of $name timed out after 120 s$")"
  check "$case_name: ends it at the shortened bound ($took ms)" "$(is "$( ((took < 8000)) && echo yes)" yes)"
  observed="$(grep -c . "$fix/hung.pids")/$(running)"
  check "$case_name: leaves no docker run running (hung/running $observed)" "$(is "$observed" 1/0)"
  check "$case_name: does not record the container as verified" "$(is "$(file_of priv/container)" '')"
}

case_password_refused() {
  local began took wrap_seconds=20
  new_case 'a private copy of the password that is lost before the readiness probe'
  touch "$fix/state/password-lost"
  began=${EPOCHREALTIME//[!0-9]/}
  start
  took=$(((${EPOCHREALTIME//[!0-9]/} - began) / 1000))
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: names the refusal" "$(has_text "$errors" 'skew Docker: UNKNOWN /proc/self/cgroup: UNKNOWN (not read: no database password in the private copy of the env file)')"
  check "$case_name: records the refusal" "$(has_line ev/postgres-limits.txt 'verification failed: UNKNOWN /proc/self/cgroup: UNKNOWN (not read: no database password in the private copy of the env file)')"
  check "$case_name: runs no psql" "$(is "$(test -e "$fix/psql.log" && echo ran || echo none)" none)"
  check "$case_name: stops at once, without waiting for the server ($took ms)" "$(is "$( ((took < 8000)) && echo yes)" yes)"
  check "$case_name: does not record the container as verified" "$(is "$(file_of priv/container)" '')"
}

case_rm_hangs() {
  local began took observed
  new_case 'a docker rm that hangs while SIGTERM is ignored'
  start
  touch "$fix/state/rm-hang"
  began=$EPOCHREALTIME
  remove
  took=$(elapsed_ms "$began")
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: fails" "$(is "$([ "$status" != 0 ] && echo failed)" failed)"
  observed="$(grep -c . "$fix/hung.pids")/$(running)"
  check "$case_name: leaves no docker rm running (hung/running $observed)" "$(is "$observed" 1/0)"
  check "$case_name: records the final evidence first" "$(has_line ev/postgres-final.txt 'memory.peak=107757568')"
}

case_no_swap_limit() {
  new_case 'a valid start in a Docker that records no swap limit'
  printf '2000000000 2147483648 -1 1073741824 sha256:%s private\n' "$image_id" >"$fix/state/settings"
  start
  check "$case_name: exits 0" "$(is "$status" 0)"
  check "$case_name: records MemorySwap=-1" "$(has_line ev/postgres-limits.txt MemorySwap=-1)"
}

case_another_image() {
  new_case 'another image'
  target=ghcr.io/cybermonklabs/legion/ci@sha256:0000000000000000000000000000000000000000000000000000000000000000
  start
  refused 'expected the script-owned Postgres, its env file and the pinned image'
}

case_name_prefix() {
  new_case 'a name without the arm prefix'
  name=other-0a1b2c3d
  start
  refused 'expected the script-owned Postgres, its env file and the pinned image'
}

case_deeper_env_file() {
  new_case 'an env file below a deeper directory'
  mkdir -p "$fix/tmp/daemon-dispatch-skew.Ab12Cd34/deeper"
  mv "$envfile" "$fix/tmp/daemon-dispatch-skew.Ab12Cd34/deeper/postgres.env"
  envfile=$fix/tmp/daemon-dispatch-skew.Ab12Cd34/deeper/postgres.env
  start
  refused 'expected the script-owned Postgres, its env file and the pinned image'
}

case_env_file_mode() {
  new_case 'an env file that others can read'
  chmod 644 "$envfile"
  start
  refused 'the env file must have mode 0600'
  check "$case_name: records the mode" "$(has_line ev/env-file.txt env_file_mode=644)"
}

case_env_file_form() {
  local form=$1
  new_case "an env file with the form $form"
  case $form in
    second-line) printf 'POSTGRES_PASSWORD=%s\nOTHER=1\n' "$password" >"$envfile" ;;
    uppercase) printf 'POSTGRES_PASSWORD=%s\n' ABCDEF0123456789ABCDEF0123456789 >"$envfile" ;;
    short) printf 'POSTGRES_PASSWORD=%s\n' "${password:1}" >"$envfile" ;;
    other-key) printf 'OTHER=1\nPOSTGRES_PASSWORD=%s\n' "$password" >"$envfile" ;;
    no-newline) printf 'POSTGRES_PASSWORD=%s' "$password" >"$envfile" ;;
    carriage-return) printf 'POSTGRES_PASSWORD=%s\r\n' "$password" >"$envfile" ;;
    nul) printf 'POSTGRES_PASSWORD=%s\n\0OTHER=1\n' "$password" >"$envfile" ;;
  esac
  start
  refused 'the env file must hold one line POSTGRES_PASSWORD=<32 hexadecimal digits>'
  check "$case_name: records the form as UNKNOWN" "$(has_line ev/env-file.txt 'env_file_form=UNKNOWN (not one line POSTGRES_PASSWORD=<32 hexadecimal digits>)')"
}

case_environment_flag() {
  local extra=$1
  new_case "a docker run with $extra"
  case $extra in
    -e | --env) pre=("$extra" OTHER=1) ;;
    --env-file) pre=(--env-file "$envfile") ;;
    *) pre=("$extra") ;;
  esac
  start
  case $extra in
    --env-file) refused 'the script-owned Postgres takes one --env-file' ;;
    *) refused 'the script-owned Postgres takes its environment from one --env-file alone' ;;
  esac
}

case_password_in_flag() {
  new_case 'the password in a docker run flag'
  pre=(--label "note=$password")
  start
  refused 'a docker run argument holds the database password'
}

case_password_in_server_argument() {
  new_case 'the password in an argument of the server'
  post=(-c "application_name=$password")
  start
  refused 'a docker run argument holds the database password'
}

case_env_record_unwritable() {
  new_case 'an unwritable env-file.txt'
  mkdir "$fix/ev/env-file.txt"
  start
  check "$case_name: fails" "$(is "$([ "$status" != 0 ] && echo failed)" failed)"
  check "$case_name: starts no container" "$(is "$(started)" false)"
}

case_docker_record() {
  local fault=$1 settings="2000000000 2147483648 4294967296 1073741824 sha256:$image_id private" want
  new_case "Docker records the wrong $fault"
  case $fault in
    nano) settings=${settings/2000000000/1000000000} want='Docker records NanoCpus=1000000000 Memory=2147483648 ShmSize=1073741824' ;;
    memory) settings=${settings/ 2147483648 / 4294967296 } want='Docker records NanoCpus=2000000000 Memory=4294967296 ShmSize=1073741824' ;;
    shm) settings=${settings/1073741824/536870912} want='Docker records NanoCpus=2000000000 Memory=2147483648 ShmSize=536870912' ;;
    image)
      printf 'sha256:%s\n' "${image_id//1/2}" >"$fix/state/image"
      want="Postgres runs image sha256:$image_id, not sha256:${image_id//1/2}" ;;
    mounts)
      echo '[]' >"$fix/state/mounts"
      want='Docker records the mounts []' ;;
    cgroupns) settings=${settings/private/host} want="Docker records the cgroup namespace mode 'host', not private" ;;
  esac
  printf '%s\n' "$settings" >"$fix/state/settings"
  start
  failed_start "$want"
}

case_docker_reading() {
  local fault=$1 want
  new_case "a failed Docker reading: $fault"
  case $fault in
    short-id)
      echo 0f1e2d3c >"$fix/state/id"
      want='UNKNOWN: Docker did not return a full Postgres container ID' ;;
    settings-fail) want='UNKNOWN: cannot inspect Docker HostConfig and image ID' ;;
    mounts-fail) want='UNKNOWN: cannot inspect Docker HostConfig.Mounts' ;;
    tmpfs-fail) want='UNKNOWN: cannot inspect Docker HostConfig.Tmpfs' ;;
    image-fail) want='UNKNOWN: cannot inspect the pinned Postgres image ID' ;;
  esac
  touch "$fix/state/$fault"
  start
  failed_start "$want"
}

case_no_address() {
  local key
  new_case 'no bridge address for the container'
  touch "$fix/state/address-fail"
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  for key in cgroup_view cpu.max memory.max memory.peak data_directory mountinfo; do
    check "$case_name: records $key as UNKNOWN with the reason" "$(is "$(grep -c "^$key=UNKNOWN (docker inspect of the bridge address of $name exited 1" "$fix/ev/postgres-limits.txt")" 1)"
  done
  check "$case_name: records the bridge address as UNKNOWN with the reason" "$(has_line ev/postgres-limits.txt "bridge_address=UNKNOWN (docker inspect of the bridge address of $name exited 1 with '')")"
  check "$case_name: fails by the first unread name" "$(contains "$errors" "skew Docker: UNKNOWN /proc/self/cgroup: UNKNOWN (docker inspect")"
}

case_kernel_value() {
  local fault=$1 value key want
  new_case "the kernel holds the wrong value: $fault"
  case $fault in
    cpu-one) value='100000 100000' key=cpu.max ;;
    cpu-max) value='max 100000' key=cpu.max ;;
    cpu-leading-zero) value='0200000 100000' key=cpu.max ;;
    period-leading-zero) value='200000 0100000' key=cpu.max ;;
    octal-two-cpus) value='010 4' key=cpu.max ;;
    memory-4g) value=4294967296 key=memory.max ;;
    peak-zero) value=0 key=memory.peak ;;
    cgroup-nested) value=0::/docker/abc key=cgroup ;;
    cgroup-hybrid) value=$'12:memory:/docker/abc\n0::/' key=cgroup ;;
  esac
  kernel "$key" "$value"
  case $key in
    cpu.max) want="the container's kernel cpu.max is $value, not two CPUs" ;;
    memory.max) want="the container's kernel memory.max is $value, not 2 GiB" ;;
    memory.peak) want="the container's kernel memory.peak is $value" ;;
    cgroup) want="Postgres's /proc/self/cgroup is ${value//$'\n'/; }, not the root 0::/ of its private cgroup namespace" ;;
  esac
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: records the failure by name" "$(has_line ev/postgres-limits.txt "verification failed: $want")"
  check "$case_name: does not record the container as verified" "$(is "$(file_of priv/container)" '')"
  if [ "$fault" = cgroup-hybrid ]; then
    check "$case_name: records each cgroup line under its own key" "$(is "$(grep '^cgroup_view=' "$fix/ev/postgres-limits.txt" | paste -sd ' ')" 'cgroup_view=12:memory:/docker/abc cgroup_view=0::/')"
  fi
}

case_kernel_unreadable() {
  local key=$1 label reason
  new_case "an unreadable kernel value: $key"
  case $key in
    cgroup) label=/proc/self/cgroup ;;
    mountinfo) label=/proc/self/mountinfo ;;
    *) label=$key ;;
  esac
  if [ "$key" = memory.max ]; then
    rm "$fix/kernel/memory.max"
    reason='UNKNOWN (no such file in the container)'
  else
    printf 'psql: error: FATAL: password authentication failed for postgres://postgres:%s@192.0.2.7:5432 token %s\n' "$password" "$password" >"$fix/kernel/$key.error"
    r='[redacted]'
    reason="UNKNOWN (psql exited 2: psql: error: FATAL: password authentication failed for postgres://postgres:$r@192.0.2.7:5432 token $r)"
  fi
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: fails by name as UNKNOWN" "$(has_line ev/postgres-limits.txt "verification failed: UNKNOWN $label: $reason")"
  check "$case_name: keeps no copy of the password" "$(is "$(holds "$password" "$fix/ev"/* "$fix/stderr")" 0)"
}

case_kernel_hang() {
  local observed
  new_case 'a kernel reading that hangs'
  touch "$fix/kernel/memory.peak.hang"
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: fails by name as a timeout" "$(has_line ev/postgres-limits.txt 'verification failed: UNKNOWN memory.peak: UNKNOWN (psql timed out after 5 s)')"
  observed="$(grep -c . "$fix/hung.pids")/$(running)"
  check "$case_name: leaves no read running (hung/running $observed)" "$(is "$observed" 1/0)"
}

case_mountinfo() {
  local fixture=$1 want=$2
  new_case "mountinfo $fixture"
  mountinfo_text "$fixture" >"$fix/kernel/mountinfo"
  start
  case $want in
    ok)
      check "$case_name: is accepted" "$(is "$status" 0)"
      check "$case_name: resolves both paths" "$(is "$(grep -cE '^(data|shm)_mount_resolution=ok$' "$fix/ev/postgres-limits.txt")" 2)"
      if [ "$fixture" = grade-pod ]; then
        check "$case_name: walks the grade pod's mount chains" "$(is "$(grep -E '^(data|shm)_mount_chain=' "$fix/ev/postgres-limits.txt" | paste -sd ' ')" 'data_mount_chain=3931 3963 shm_mount_chain=3931 3940 3959')"
      fi ;;
    *)
      check "$case_name: is refused" "$(is "$status" 1)"
      check "$case_name: names the path the wrong mount serves" "$(contains "$(file_of ev/postgres-limits.txt)" "^verification failed: the kernel serves $want from mount ")" ;;
  esac
}

case_limits_unwritable() {
  new_case 'an unwritable postgres-limits.txt'
  mkdir "$fix/ev/postgres-limits.txt"
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: names the file" "$(contains "$errors" 'could not write the evidence postgres-limits.txt')"
  check "$case_name: started the container" "$(is "$(started)" true)"
  check "$case_name: does not record the container as verified" "$(is "$(file_of priv/container)" '')"
  remove
  check "$case_name, then removal: reaches Docker" "$(removed)"
  check "$case_name, then removal: reads no final evidence" "$(is "$(test -e "$fix/ev/postgres-final.txt" && echo read || echo none)" none)"
}

case_filter_sees_nothing() {
  new_case 'a cleanup filter that sees nothing'
  : >"$fix/state/ps"
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: names the failure" "$(contains "$errors" 'the cleanup filter did not identify the live Postgres container')"
  check "$case_name: records the empty match" "$(is "$(file_of ev/cleanup-control.txt)" 'docker ps -a matches while Postgres is running: none')"
}

case_filter_fails() {
  new_case 'a cleanup filter that fails'
  touch "$fix/state/ps-fail"
  start
  check "$case_name: exits 1" "$(is "$status" 1)"
  check "$case_name: records the match as UNKNOWN" "$(is "$(file_of ev/cleanup-control.txt)" 'docker ps -a matches while Postgres is running: UNKNOWN')"
}

case_failure_arm_removal() {
  new_case 'removal in the failure arm'
  arm=failure name=skew-fixture-failure-0a1b2c3d
  start
  remove
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: reads no pg_stat_database sample" "$(has_line ev/postgres-final.txt 'pg_stat_database=not read in this arm')"
  check "$case_name: writes no pg-stat-final.tsv" "$(is "$(test -e "$fix/ev/pg-stat-final.tsv" && echo written || echo none)" none)"
}

case_final_read_fails() {
  new_case 'a final reading that fails'
  start
  printf 'psql: error: connection refused\n' >"$fix/kernel/memory.peak.error"
  printf 'psql: error: connection refused\n' >"$fix/kernel/pg_stat.error"
  remove
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: records memory.peak as UNKNOWN" "$(has_line ev/postgres-final.txt 'memory.peak=UNKNOWN (psql exited 2: psql: error: connection refused)')"
  check "$case_name: records the sample as UNKNOWN" "$(has_line ev/postgres-final.txt 'pg_stat_database=UNKNOWN (psql exited 2: psql: error: connection refused)')"
  check "$case_name: still records memory.events" "$(has_line ev/postgres-final.txt 'memory.events=low 0; high 0; max 0; oom 0; oom_kill 0; oom_group_kill 0')"
}

case_final_reads_hang() {
  local began took
  new_case 'final readings that hang while SIGTERM is ignored'
  start
  : >"$fix/hung.pids"
  touch "$fix/state/psql-hang"
  began=$EPOCHREALTIME
  (
    trap '' TERM
    remove
  )
  took=$(elapsed_ms "$began")
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: reaches Docker within 6 s ($took ms)" "$(is "$([[ $took =~ ^[0-9]+$ ]] && ((took <= 6000)) && echo within)" within)"
  check "$case_name: records memory.peak as a timeout" "$(has_line ev/postgres-final.txt 'memory.peak=UNKNOWN (psql timed out after 1.500 s)')"
  check "$case_name: records memory.events as a timeout" "$(has_line ev/postgres-final.txt 'memory.events=UNKNOWN (psql timed out after 1.000 s)')"
  check "$case_name: records the sample as UNKNOWN" "$(is "$(grep -Ec '^pg_stat_database=UNKNOWN \((psql timed out after [0-9.]+ s|not read: no time left of the 4\.5 s removal budget)\)$' "$fix/ev/postgres-final.txt")" 1)"
  check "$case_name: hung three reads" "$(is "$(grep -c . "$fix/hung.pids")" 3)"
  check "$case_name: leaves none of them running" "$(is "$(running)" 0)"
}

case_address_hang() {
  local began took observed
  new_case 'a bridge address lookup that hangs at removal'
  start
  touch "$fix/state/address-hang"
  began=$EPOCHREALTIME
  remove
  took=$(elapsed_ms "$began")
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: reaches Docker within 6 s ($took ms)" "$(is "$([[ $took =~ ^[0-9]+$ ]] && ((took <= 6000)) && echo within)" within)"
  check "$case_name: records memory.peak as UNKNOWN with the reason" "$(has_line ev/postgres-final.txt "memory.peak=UNKNOWN (docker inspect of the bridge address of $name timed out after 1.500 s with '')")"
  check "$case_name: records the sample as UNKNOWN with the reason" "$(has_line ev/postgres-final.txt "pg_stat_database=UNKNOWN (docker inspect of the bridge address of $name timed out after 1.500 s with '')")"
  observed="$(grep -c . "$fix/hung.pids")/$(running)"
  check "$case_name: leaves no lookup running (hung/running $observed)" "$(is "$observed" 1/0)"
}

case_final_write_blocks() {
  local began took
  new_case 'final evidence whose write blocks while SIGTERM is ignored'
  start
  mkfifo "$fix/ev/postgres-final.txt"
  began=$EPOCHREALTIME
  (
    trap '' TERM
    timeout -k 1 12 bash -c "$(declare -f wrap remove); $(declare -p fix bin wrapper arm name); remove" || true
  )
  took=$(elapsed_ms "$began")
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: reaches Docker within 6 s ($took ms)" "$(is "$([[ $took =~ ^[0-9]+$ ]] && ((took <= 6000)) && echo within)" within)"
}

case_final_unwritable() {
  new_case 'unwritable final evidence'
  start
  mkdir "$fix/ev/postgres-final.txt" "$fix/ev/pg-stat-final.tsv"
  remove
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: reports the failed write" "$(contains "$errors" 'could not write all of the final evidence before removal')"
}

case_no_evidence_full_stderr() {
  new_case 'no evidence directory and a full standard error'
  start
  rm -rf "$fix/ev"
  status=0
  FIXTURE=$fix SKEW_DOCKER=$bin/docker SKEW_ARM_EVIDENCE=$fix/ev SKEW_ARM_PRIVATE=$fix/priv SKEW_ARM=$arm \
    SKEW_PG_TAG=fixture/postgres:pinned DAEMON_DISPATCH_SKEW_PG_PREFIX=skew-fixture-$arm TMPDIR=$fix/tmp PATH="$bin:$PATH" \
    bash "$wrapper" rm --force --volumes "$name" 2>/dev/full || status=$?
  check "$case_name: exits 0" "$(is "$status" 0)"
  check "$case_name: reaches Docker" "$(removed)"
}

case_lost_password() {
  new_case 'a lost private password at removal'
  start
  rm "$fix/priv/password"
  remove
  check "$case_name: reaches Docker" "$(removed)"
  check "$case_name: records memory.peak as UNKNOWN with the reason" "$(has_line ev/postgres-final.txt 'memory.peak=UNKNOWN (not read: no database password in the private copy of the env file)')"
}

case_other_container() {
  new_case 'removal of another container'
  start
  remove skew-fixture-pass-ffffffff
  check "$case_name: reaches Docker" "$(is "$(file_of rm.args)" "$(printf '%s\n' --force --volumes skew-fixture-pass-ffffffff)")"
  check "$case_name: reads no final evidence" "$(is "$(test -e "$fix/ev/postgres-final.txt" && echo read || echo none)" none)"
}

case_sample() {
  new_case 'a database sample'
  start
  wrap --sample "$name"
  check "$case_name: exits 0" "$(is "$status" 0)"
  check "$case_name: prints the time, the header and the rows" "$(is "$(sed 1d <<<"$output")" "$(printf 'datname\tnumbackends\txact_commit\ttup_inserted\ttup_returned\n'; file_of kernel/pg_stat)")"
  check "$case_name: stamps the time" "$(is "$(grep -Ec $'^sample_utc\t[0-9-]+T[0-9:]+Z$' <<<"$output")" 1)"
  printf 'psql: error: connection refused\n' >"$fix/kernel/pg_stat.error"
  wrap --sample "$name"
  check "$case_name, failing: exits 1" "$(is "$status" 1)"
  check "$case_name, failing: prints UNKNOWN with the reason" "$(is "$output" 'UNKNOWN (psql exited 2: psql: error: connection refused)')"
}

case_readiness() {
  new_case 'the readiness probe'
  start
  wrap exec "$name" pg_isready -q -h 127.0.0.1 -U postgres
  check "$case_name: answers with a query" "$(is "$status:$(grep -c '^exec ' "$fix/docker.log" || true)" 0:0)"
  printf 'psql: error: connection refused\n' >"$fix/kernel/ready.error"
  wrap exec "$name" pg_isready -q -h 127.0.0.1 -U postgres
  check "$case_name: reports a server that does not answer as not ready" "$(is "$status" 2)"
  rm "$fix/priv/password"
  : >"$fix/psql.log"
  wrap exec "$name" pg_isready -q -h 127.0.0.1 -U postgres
  check "$case_name, without the private copy of the password: exits 3, as a pg_isready that made no attempt" "$(is "$status" 3)"
  check "$case_name, without the private copy of the password: names the refusal" "$(is "$errors" 'skew Docker: no database password in the private copy of the env file; the readiness probe ran no psql')"
  check "$case_name, without the private copy of the password: runs no psql" "$(is "$(grep -c . "$fix/psql.log" || true)" 0)"
  wrap exec other-container true
  check "$case_name: passes another exec to Docker" "$(is "$(grep -c '^exec other-container true$' "$fix/docker.log")" 1)"
}

case_listing() {
  new_case 'the cleanup listing'
  start
  wrap --list
  check "$case_name: prints the arm's containers" "$(is "$output" "$name")"
  check "$case_name: filters by the arm's name prefix" "$(is "$(grep -Fxc 'ps -a --filter name=^/skew-fixture-pass- --format {{.Names}}' "$fix/docker.log")" 2)"
}

queued=0
max_jobs=$(nproc 2>/dev/null || echo 2)
((max_jobs >= 2)) || max_jobs=2
((max_jobs <= 8)) || max_jobs=8
mkdir -p "$work/out"
run_case() {
  number=$1 PASS=0 FAIL=0
  "${@:2}"
  printf 'COUNTS %s %s\n' "$PASS" "$FAIL"
}
queue() {
  local -a busy
  queued=$((queued + 1))
  while mapfile -t busy < <(jobs -rp) && ((${#busy[@]} >= max_jobs)); do wait -n || true; done
  run_case "$queued" "$@" >"$work/out/$queued" 2>&1 &
}

queue case_final_reads_hang
queue case_kernel_hang
queue case_address_hang
queue case_valid_start
queue case_run_fails
queue case_run_hangs
queue case_password_refused
queue case_rm_hangs
queue case_no_swap_limit
queue case_another_image
queue case_name_prefix
queue case_deeper_env_file
queue case_env_file_mode
for form in second-line uppercase short other-key no-newline carriage-return nul; do queue case_env_file_form "$form"; done
for extra in -e --env --env=OTHER=1 -eOTHER=1 --env-file; do queue case_environment_flag "$extra"; done
queue case_password_in_flag
queue case_password_in_server_argument
queue case_env_record_unwritable
for fault in nano memory shm image mounts cgroupns; do queue case_docker_record "$fault"; done
for fault in settings-fail mounts-fail tmpfs-fail image-fail short-id; do queue case_docker_reading "$fault"; done
queue case_no_address
for fault in cpu-one cpu-max cpu-leading-zero period-leading-zero octal-two-cpus memory-4g peak-zero cgroup-nested cgroup-hybrid; do queue case_kernel_value "$fault"; done
for key in cgroup cpu.max memory.max memory.peak data_directory mountinfo; do queue case_kernel_unreadable "$key"; done
while read -r fixture want; do queue case_mountinfo "$fixture" "$want"; done <<'CASES'
good ok
grade-pod ok
root-self-parent ok
dash-source ok
stacked-tmpfs-over-ext4-ok ok
tmpfs-on-the-ancestor-mount-ok ok
ancestor-ext4-over-var-lib /var/lib/postgresql/18/docker
root-self-parent-ancestor-ext4 /var/lib/postgresql/18/docker
data-not-tmpfs /var/lib/postgresql/18/docker
deeper-volume /var/lib/postgresql/18/docker
deeper-tmpfs /var/lib/postgresql/18/docker
no-root /var/lib/postgresql/18/docker
two-roots /var/lib/postgresql/18/docker
two-roots-second-complete /var/lib/postgresql/18/docker
orphan-data-parent /var/lib/postgresql/18/docker
sibling-mounts-ambiguous /var/lib/postgresql/18/docker
similar-prefix /var/lib/postgresql/18/docker
stacked-ext4-over-data /var/lib/postgresql/18/docker
ancestor-over-dev-hides-shm /dev/shm
stacked-shm-512m /dev/shm
root-self-parent-shm-512m /dev/shm
shm-512m /dev/shm
CASES
queue case_limits_unwritable
queue case_filter_sees_nothing
queue case_filter_fails
queue case_failure_arm_removal
queue case_final_read_fails
queue case_final_unwritable
queue case_final_write_blocks
queue case_no_evidence_full_stderr
queue case_lost_password
queue case_other_container
queue case_sample
queue case_readiness
queue case_listing
wait

for ((n = 1; n <= queued; n++)); do
  counted=false
  if [[ -f $work/out/$n ]]; then
    while IFS= read -r line; do
      if [[ $line =~ ^COUNTS\ ([0-9]+)\ ([0-9]+)$ ]]; then
        PASS=$((PASS + BASH_REMATCH[1])) FAIL=$((FAIL + BASH_REMATCH[2])) counted=true
      else
        printf '%s\n' "$line"
      fi
    done <"$work/out/$n"
  fi
  if [[ $counted != true ]]; then
    echo "  FAIL: case $n stopped before its last check"
    FAIL=$((FAIL + 1))
  fi
done
if ((queued < 90 || PASS < 313)); then
  echo "UNKNOWN: $queued cases and $PASS passing checks; the fixture holds 90 cases and at least 313 checks" >&2
  FAIL=$((FAIL + 1))
fi
summary 'daemon-dispatch-skew-docker.sh limits, evidence and removal'
