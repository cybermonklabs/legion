#!/usr/bin/env bash
# Restores the newest nightly Dispatch dump into a local Postgres container and prints its
# DATABASE_URL, so a search change can be measured on the real corpus (cmd/dispatch/README.md,
# "Search"). The dump is production data: it stays on this machine, the downloaded file is deleted
# once it is restored, and the container is the copy (`docker rm -f -v <container>` deletes it with its data volume).
# Re-running while the container holds the database skips the download and the restore.
set -euo pipefail

if (($# != 0)); then
  printf 'usage: DISPATCH_BACKUP_BUCKET=<bucket> %s\n' "$0" >&2
  exit 2
fi
# The bucket is the deployment's, so it is an input and never a literal here.
readonly bucket="${DISPATCH_BACKUP_BUCKET:?DISPATCH_BACKUP_BUCKET must name the bucket the nightly Dispatch dumps land in}"
readonly container="${DISPATCH_CORPUS_CONTAINER:-dispatch-corpus-pg}"
readonly port="${DISPATCH_CORPUS_PORT:-55433}"
readonly database="${DISPATCH_CORPUS_DATABASE:-dispatch_corpus}"
readonly workdir="${DISPATCH_CORPUS_DIR:-${TMPDIR:-/tmp}}"

for command in aws docker psql pg_restore; do
  command -v "$command" >/dev/null || {
    printf '%s is required\n' "$command" >&2
    exit 1
  }
done
# psql is given a URL without its password, and the password in PGPASSWORD.
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$(dirname "$0")/lib/pg-url.sh"
# shellcheck source-path=SCRIPTDIR source=lib/pg-compression.sh
. "$(dirname "$0")/lib/pg-compression.sh"

# The container's fixed dev password, which the printed DATABASE_URL keeps: it is a literal of
# this script, and a reader pastes that line to reach the copy.
readonly admin_url="postgres://postgres:dispatch@127.0.0.1:${port}/postgres?sslmode=disable"
readonly database_url="postgres://postgres:dispatch@127.0.0.1:${port}/${database}?sslmode=disable"

# wait_for_server waits up to 120 seconds for the server on the port to answer, and says whether
# it did.
wait_for_server() {
  local _
  for _ in $(seq 1 120); do
    if pg_url_run "$admin_url" psql --quiet -c 'select 1' >/dev/null 2>&1; then
      return 0
    fi
    sleep 1
  done
  return 1
}

if docker container inspect "$container" >/dev/null 2>&1; then
  running="$(docker container inspect --format '{{.State.Running}}' "$container")"
  if [ "$running" = true ]; then
    # A running container's server may still be starting; its setting is read once it answers.
    wait_for_server || true
    # psql exits 1 where the server answered the read with an error, which the refusal prints, and
    # 2 where it could not reach the server or lost it. Its error is kept apart from its answer, so
    # a warning on a read that succeeds is not taken for the setting.
    show_error="$(mktemp)"
    show_status=0
    compression="$(pg_url_run "$admin_url" psql --quiet --tuples-only --no-align -c 'show pg_textsearch.compress_segments' 2>"$show_error")" || show_status=$?
    show_message="$(<"$show_error")"
    rm -f "$show_error"
    if ((show_status == 1)); then
      printf '%s on port %s answered show pg_textsearch.compress_segments with an error; retain its data and create another corpus container with DISPATCH_CORPUS_CONTAINER and DISPATCH_CORPUS_PORT: %s\n' "$container" "$port" "$show_message" >&2
      exit 1
    fi
    if ((show_status != 0)); then
      printf '%s on port %s did not answer show pg_textsearch.compress_segments; start it again or create another corpus container with DISPATCH_CORPUS_CONTAINER and DISPATCH_CORPUS_PORT\n' "$container" "$port" >&2
      exit 1
    fi
    if [ "$compression" != off ]; then
      printf '%s runs with pg_textsearch.compress_segments %s, not off; retain its data and create another corpus container with DISPATCH_CORPUS_CONTAINER and DISPATCH_CORPUS_PORT\n' "$container" "$compression" >&2
      exit 1
    fi
    if [[ "$(pg_url_run "$admin_url" psql --quiet --tuples-only --no-align -c "select 1 from pg_database where datname = '${database}'" 2>/dev/null)" == 1 ]]; then
      printf '%s already holds %s; remove it with docker rm -f -v %s to restore a newer dump\n' "$container" "$database" "$container" >&2
      printf 'DATABASE_URL=%s\n' "$database_url"
      exit 0
    fi
  elif ! pg_container_compression_off "$container"; then
    printf '%s was created without pg_textsearch.compress_segments=off; retain its data and create another corpus container with DISPATCH_CORPUS_CONTAINER and DISPATCH_CORPUS_PORT\n' "$container" >&2
    exit 1
  fi
fi

# Each dump is named for the UTC second it was taken (dispatch/dispatch_<time>.dump), so the
# names sort in the order the dumps were taken.
newest="$(aws s3 ls "s3://${bucket}/dispatch/" | awk '$4 ~ /\.dump$/ { print $4 }' | sort | tail -n 1)"
if [[ -z "$newest" ]]; then
  printf 'no dump under s3://%s/dispatch/\n' "$bucket" >&2
  exit 1
fi
readonly newest
readonly dump="${workdir}/${newest}"
trap 'rm -f "$dump"' EXIT
printf 'fetching %s\n' "$newest" >&2
aws s3 cp --only-show-errors "s3://${bucket}/dispatch/${newest}" "$dump"

if ! docker container inspect "$container" >/dev/null 2>&1; then
  # Two CPUs and 2 GiB, as every container on a shared devbox carries limits; the corpus lives on
  # the container's volume, outside that memory.
  docker run -d --name "$container" --cpus 2 --memory 2g -e POSTGRES_PASSWORD=dispatch -p "127.0.0.1:${port}:5432" ghcr.io/cybermonklabs/legion/ci@sha256:769c2693efe456e6c27ad4f1a587a09b0bb921263051fbab0bfacced217425e7 -c pg_textsearch.compress_segments=off >/dev/null
else
  # Existing containers passed the stopped-command or running-server check above.
  docker start "$container" >/dev/null
fi
if ! wait_for_server; then
  printf '%s on port %s did not answer within 120 seconds\n' "$container" "$port" >&2
  exit 1
fi

DISPATCH_ADMIN_URL="$admin_url" bash "$(dirname "$0")/restore-dispatch-dump.sh" "$dump" "$database" >/dev/null
printf 'restored %s into %s; the downloaded dump is deleted\n' "$newest" "$container" >&2
printf 'DATABASE_URL=%s\n' "$database_url"
