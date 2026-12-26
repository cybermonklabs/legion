# lib.sh: what poller.sh and submitter.sh share. A run directory holds every piece of state, so
# either process can stop and start again and go on from its files:
#   run.conf          LABEL, CAP and the rest (submitter.sh's header names each)
#   manifest.jsonl    every part of the frozen set, one JSON object a line (manifest.md)
#   submitted.jsonl   one line a created Job, appended by the submitter at its create
#   ends/<job>.json   the poller's end file, written once the Job's manager record and whole log
#                     are kept in keep/<job>/; the Job is deleted on the manager only after it
#   nodes/<job>.jsonl the submitter's samples of the Job's node and the other pods on that node
#   requests/<id>.json a re-run an analyzer asks for; requests/<id>.submitted once it is created
# Lines of the logs start with the time.
set -uo pipefail
# The tools' root, whose inputs/ the params and the renderers read ($FROZEN/inputs/...).
FROZEN=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
export FROZEN
# shellcheck source=runtime/copy-bucket.sh
. "$FROZEN/runtime/copy-bucket.sh"
manager() { env KUBECONFIG="${MANAGER_KUBECONFIG:-$TMPDIR/multikueue-kubeconfig}" kubectl -n builds "$@"; }
worker() { env -u KUBECONFIG kubectl -n builds "$@"; }
now() { date -u +%FT%TZ; }
epoch() { date -u -d "$1" +%s; }
say() { echo "$(now) $*" >> "$LOG"; }
# load_run <run dir>: RUN, the run's configuration and the paths.
load_run() {
  frozen_copy_bucket_require || exit 64
  export COPY_BUCKET
  readonly COPY_BUCKET
  RUN=$(cd "${1:?usage: <run dir>}" && pwd) || exit 64
  [ -f "$RUN/run.conf" ] && [ -f "$RUN/manifest.jsonl" ] || { echo "$RUN holds no run.conf or manifest.jsonl" >&2; exit 64; }
  # shellcheck disable=SC1091
  . "$RUN/run.conf" || exit 64
  [ -f "$RUN/copy-bucket.sha256" ] &&
    [ "$(cat "$RUN/copy-bucket.sha256")" = "$(frozen_copy_bucket_identity)" ] ||
    { echo 'COPY_BUCKET differs from the run input or the run has no bucket identity' >&2; exit 64; }
  : "${LABEL:?run.conf names no LABEL}"
  mkdir -p "$RUN/ends" "$RUN/keep" "$RUN/nodes" "$RUN/requests" "$RUN/specs"
  touch "$RUN/submitted.jsonl"
}
# write_atomic <path>: stdin to path, whole or not at all.
write_atomic() { cat > "$1.tmp" && mv "$1.tmp" "$1"; }
# submitted_jobs: each created Job, one compact JSON object a line, the last line of a name winning.
submitted_jobs() { jq -c -s 'map({(.job): .}) | add // {} | .[]' "$RUN/submitted.jsonl"; }
