#!/usr/bin/env bash

production_proof_main() (
  set -euo pipefail
  if (($# != 1)) || [[ $1 != /* ]]; then
    printf 'usage: source production-proof.sh <absolute evidence directory>\n' >&2
    exit 2
  fi
  local out=$1 root=${RT_ROOT:-$PWD} support
  support=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/production-proof" && pwd -P)
  [[ ! -e $out/driver.log ]] || {
    printf 'production proof: %s already holds driver.log; choose a new evidence directory\n' "$out" >&2
    exit 2
  }
  mkdir -p -- "$out"
  out=$(cd -- "$out" && pwd -P)

  note() { printf 'production proof: %s\n' "$*" | tee -a "$out/driver.log"; }
  run_logged() {
    local name=$1 command_text status
    local -a codes
    shift
    printf -v command_text '%q ' "$@"
    note "command [$name]: $command_text"
    if "$@" 2>&1 | tee "$out/$name.log"; then
      codes=(0 0)
    else
      codes=("${PIPESTATUS[@]}")
    fi
    status=${codes[0]}
    if ((status == 0)); then status=${codes[1]}; fi
    note "outcome [$name]: command exit ${codes[0]}, log exit ${codes[1]}"
    return "$status"
  }

  local work pg_bin= pg_started=0
  work=$(mktemp -d "$out/work.XXXXXX")
  cleanup() {
    local status=$? stop_status=0
    trap - EXIT INT TERM
    if ((pg_started)) && [[ -f $work/pgdata/postmaster.pid ]]; then
      if run_logged postgres-stop "$pg_bin/pg_ctl" -D "$work/pgdata" -m fast -w -t 60 stop; then
        :
      else
        stop_status=$?
        ((status != 0)) || status=$stop_status
      fi
    fi
    if ((stop_status == 0)); then
      rm -rf -- "$work"
    else
      note "PostgreSQL stop failed; retained its files at $work"
    fi
    if ((status == 0)); then
      note "PASS; complete command logs and evidence retained at $out"
    else
      note "FAIL; exit $status; complete command logs retained at $out"
    fi
    exit "$status"
  }
  trap cleanup EXIT
  trap 'exit 130' INT
  trap 'exit 143' TERM

  [[ $(id -u) != 0 ]] || { note 'initdb requires a non-root user'; exit 2; }
  [[ $(uname -s) == Linux && $(uname -m) == x86_64 ]] || {
    note 'this pinned PostgreSQL archive requires Linux x86_64; use the remote route with --arch amd64'
    exit 2
  }
  [[ -f $root/packages/envoy/cmd/dispatch-migration-locks/retry_test.go ]] || {
    note 'run at the repository root, or set RT_ROOT to its checkout'
    exit 2
  }

  unset LEGION_DEADLINE_END TEST_TIMEOUT TEST_TARGET TEST_WORKSPACE TEST_SRCDIR
  unset RUNFILES_DIR RUNFILES_MANIFEST_FILE LEGION_TEST_CHECKOUT
  unset ENVOY_TEST_BINARIES ENVOY_TEST_GO_OVERLAY GOFLAGS GOWORK
  unset DISPATCH_TEST_DATABASE_URL DISPATCH_MIGRATION_LOCKS_DATABASE_URL
  unset LEGION_TEST_PG_DSN BROKER_TEST_DATABASE_URL LEGION_E2E_PG_DSN
  unset PGHOST PGHOSTADDR PGPORT PGDATABASE PGUSER PGPASSWORD PGSERVICE PGSERVICEFILE PGOPTIONS
  export TMPDIR="$work/tmp" TZ=UTC
  mkdir -p -- "$TMPDIR" "$work/bin" "$work/server" "$work/socket"
  ((${#work} + 23 < 108)) || { note 'the evidence directory makes the PostgreSQL socket path too long'; exit 2; }

  run_logged commit git -C "$root" rev-parse HEAD
  run_logged go-version go version
  local archive=$work/postgresql.tar.gz
  local archive_url=https://github.com/theseus-rs/postgresql-binaries/releases/download/18.7.0/postgresql-18.7.0-x86_64-unknown-linux-gnu.tar.gz
  local archive_sha256=53ca01952cb581145e4fb16b6b3b675da345a82879f350707b9f65863a0642f4
  run_logged postgres-download curl --fail --location --max-time 180 --output "$archive" "$archive_url"
  printf '%s  %s\n' "$archive_sha256" "$archive" > "$out/postgres-archive.sha256"
  run_logged postgres-archive-check sha256sum --check "$out/postgres-archive.sha256"
  run_logged postgres-extract tar -xzf "$archive" -C "$work/server" --strip-components=1
  pg_bin=$work/server/bin
  run_logged postgres-binary-version "$pg_bin/postgres" --version
  run_logged postgres-init "$pg_bin/initdb" -D "$work/pgdata" -U postgres --auth=trust --no-sync --encoding=UTF8 --locale=C
  pg_started=1
  run_logged postgres-start "$pg_bin/pg_ctl" -D "$work/pgdata" -l "$out/postgres-server.log" -w -t 60 \
    -o "-c listen_addresses='' -c unix_socket_directories='$work/socket' -c dynamic_shared_memory_type=mmap -c jit=off" start
  local socket
  socket=$(python3 -c 'import sys, urllib.parse; print(urllib.parse.quote(sys.argv[1], safe=""))' "$work/socket")
  export DISPATCH_TEST_DATABASE_URL="postgres://postgres@localhost/postgres?host=$socket&sslmode=disable"
  run_logged postgres-version "$pg_bin/psql" --no-psqlrc --dbname="$DISPATCH_TEST_DATABASE_URL" \
    --set=ON_ERROR_STOP=1 --tuples-only --no-align --command='select version();'

  cd -- "$root/packages/envoy"
  run_logged build-apply go build -p=2 -buildvcs=false -o "$work/bin/dispatch-migration-locks" ./cmd/dispatch-migration-locks
  run_logged build-harness go test -p=2 -c -o "$work/bin/migration-locks.test" ./cmd/dispatch-migration-locks
  export TEST_SRCDIR="$work"
  export ENVOY_TEST_BINARIES='[{"command":"dispatch-migration-locks","binaries":[{"flags":[],"path":"bin/dispatch-migration-locks"}]}]'
  export DISPATCH_MIGRATION_LOCKS_PRODUCTION_BUDGET=1
  note 'DISPATCH_MIGRATION_LOCKS_PRODUCTION_BUDGET=1; no nonzero RetryBudget or index-build override; LEGION_DEADLINE_END unset; -test.timeout=6m'
  cd -- "$root/packages/envoy/cmd/dispatch-migration-locks"
  run_logged proof "$work/bin/migration-locks.test" -test.v -test.count=1 -test.parallel=1 -test.timeout=6m \
    '-test.run=^TestTheRunnerExhaustsItsRetryBudgetUnderAHolderThenAFreshRunCompletes$/^transactional_first_lock$'
  run_logged evidence python3 "$support/check-evidence.py" "$out/proof.log" "$out/postgres-version.log"
)

production_proof_main "$@"
