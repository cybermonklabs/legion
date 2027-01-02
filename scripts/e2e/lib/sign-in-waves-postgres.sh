# shellcheck shell=bash

waves_postgres='' waves_other_processors=''

_waves_processors() {
  python3 - "$1" <<'PY'
import os
import pathlib
import sys

want, cores, limit = int(sys.argv[1]), {}, pathlib.Path("/sys/fs/cgroup/cpu.max")
for processor in sorted(os.sched_getaffinity(0)):
    siblings = pathlib.Path(f"/sys/devices/system/cpu/cpu{processor}/topology/thread_siblings_list")
    cores.setdefault(siblings.read_text() if siblings.exists() else processor, []).append(processor)
own, others = [], []
for core in sorted(cores.values(), key=len, reverse=True):
    (own if len(own) + len(core) <= want else others).extend(core)
quota, period = limit.read_text().split() if limit.exists() else ("max", "")
every = len(own) + len(others) if quota == "max" else min(len(own) + len(others), int(quota) // int(period))
others = others[:max(every - want, 0)]
if len(own) < want or not others:
    sys.exit(f"sign-in-waves: PostgreSQL takes {want} whole processors, and {every} are not enough for it and the sides")
print(",".join(map(str, own)), ",".join(map(str, others)))
PY
}

_waves_postgres_programs() {
  local root=$1 work=$2 pinned
  if [ -n "${PGBIN:-}" ]; then printf '%s\n' "$PGBIN"; return; fi
  pinned=$(python3 - "$root/bazel/postgres/extensions.bzl" "$(uname -m)" <<'PY'
import pathlib
import re
import sys

text, processor = pathlib.Path(sys.argv[1]).read_text(), sys.argv[2]
url = re.search(r'^_POSTGRESQL = "(.+)"$', text, re.M)[1]
version = re.search(r'_POSTGRESQL\.format\(version = "(18\.[0-9.]+)"', text)[1]
checksum = re.search(rf'^    "{processor}": struct\(\n +postgresql_sha256 = "([0-9a-f]{{64}})"', text, re.M)[1]
print(url.format(version=version, cpu=processor), checksum)
PY
  ) || return 1
  curl -fsSL --retry 3 -o "$work/postgres.tar.gz" "${pinned% *}" || return 1
  printf '%s  %s\n' "${pinned#* }" "$work/postgres.tar.gz" | sha256sum --check --quiet >&2 || return 1
  mkdir "$work/postgres-18" && tar -xzf "$work/postgres.tar.gz" -C "$work/postgres-18" --strip-components=1 || return 1
  printf '%s\n' "$work/postgres-18/bin"
}

waves_postgres_start() {
  local root=$1 work=$2 evidence=$3 processors=$4 bin own port settings=()
  bin=$(_waves_postgres_programs "$root" "$work") || { printf 'sign-in-waves: no programs of PostgreSQL 18: set PGBIN to their directory\n' >&2; return 1; }
  own=$(_waves_processors "$processors") || return 1
  waves_other_processors=${own#* } own=${own% *}
  cc -shared -fPIC -O2 -Wall -Wextra -o "$work/sync-floor.so" "$root/scripts/e2e/lib/sync-floor.c" || return 1
  head -c 8 /dev/zero >"$work/floor"
  "$bin/initdb" -D "$work/postgres" -U postgres --auth=trust --encoding=UTF8 --locale=C.UTF-8 >"$evidence/postgres.log" 2>&1 || { cat "$evidence/postgres.log" >&2; return 1; }
  port=$(python3 -c 'import socket; s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1])')
  read -ra settings <<<"$(bash "$root/.github/scripts/postgres-service-settings.sh" --command)"
  settings+=(-c fsync=on -c full_page_writes=on -c synchronous_commit=on -c wal_sync_method=fdatasync -c track_wal_io_timing=on
    -c log_checkpoints=on -c log_lock_waits=on -c 'log_line_prefix=%m [%p] %d '
    -c dynamic_shared_memory_type=sysv
    -c listen_addresses=127.0.0.1 -c "port=$port" -c unix_socket_directories=)
  SYNC_FLOOR_FILE=$work/floor LD_PRELOAD=$work/sync-floor.so taskset -c "$own" "$bin/postgres" -D "$work/postgres" "${settings[@]:1}" >>"$evidence/postgres.log" 2>&1 &
  waves_postgres=$!
  for _ in {1..120}; do
    if "$bin/pg_isready" -q -h 127.0.0.1 -p "$port" -U postgres; then
      grep -qF "$work/sync-floor.so" "/proc/$waves_postgres/maps" || { printf 'sign-in-waves: PostgreSQL did not load sync-floor.so\n' >&2; return 1; }
      export LEGION_TEST_PG_DSN="postgres://postgres@127.0.0.1:$port/postgres?sslmode=disable"
      export LEGION_WAVES_POSTGRES=$waves_postgres LEGION_WAVES_POSTGRES_PROCESSORS=$processors LEGION_WAVES_FLOOR=$work/floor
      printf 'PostgreSQL has the processors %s, and all else %s\n' "$own" "$waves_other_processors"
      return 0
    fi
    kill -0 "$waves_postgres" 2>/dev/null || break
    sleep 0.5
  done
  tail -n 20 "$evidence/postgres.log" >&2
  return 1
}

waves_postgres_stop() {
  [ -n "$waves_postgres" ] || return 0
  kill -INT "$waves_postgres" 2>/dev/null || true
  wait "$waves_postgres" 2>/dev/null || true
  waves_postgres=''
}
