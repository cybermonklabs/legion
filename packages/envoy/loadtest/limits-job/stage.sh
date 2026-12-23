#!/usr/bin/env bash
# stage.sh <run> <file>...: in the issue pod, each file to gs://theorem-build-io/in/infra/infra-7290/<run>/<its name>
# through the Cloud Storage JSON API with the pod's metadata-server token (theorem-labs/agent-infra
# legion/references/heavy-work.md, "Staging by a rewrite, not by gcloud storage cp": the pod has no
# gsutil), refused if the object exists (ifGenerationMatch=0). Prints one INPUTS line per file,
# "<name> <run>/<name> <generation> <sha256>", which the Job's lib.sh stage_in reads the object by.
#
# Every build account reads in/, and a Dispatch file can be an agent transcript, so only the run's
# placeholder inputs go there: the shapes, writes.json, the skeletons and a workload file. The map
# from production names to placeholders (map.json), the census and the ranking name production and
# stay on Dispatch; this refuses them by name.
set -uo pipefail
run=${1:?usage: stage.sh <run> <file>...}
shift
[ "$#" -gt 0 ] || { echo "usage: stage.sh <run> <file>..." >&2; exit 2; }
[[ $run =~ ^[A-Za-z0-9._-]+$ ]] || { echo "stage.sh: run '$run' must be letters, digits, '.', '_' or '-'" >&2; exit 2; }

gcs_curl() {
  bash -s -- "$@" <<'GCS_CURL'
set -o pipefail
tok=$(curl -fsS -H 'Metadata-Flavor: Google' http://metadata.google.internal/computeMetadata/v1/instance/service-accounts/default/token | jq -r .access_token) || exit 1
curl -fsS --retry 5 --retry-all-errors -H @/dev/fd/3 "$@" 3<<EOF
Authorization: Bearer $tok
EOF
GCS_CURL
}

for file in "$@"; do
  name=$(basename "$file")
  case $name in
    map.json | census*.jsonl | census*.json | ranking*.json)
      echo "stage.sh: $name names production keys, sessions or callers; it stays on Dispatch, never in the build bucket" >&2
      exit 2 ;;
  esac
  [ -s "$file" ] || { echo "stage.sh: $file is empty or missing" >&2; exit 2; }
  object="in/infra/infra-7290/$run/$name"
  answer=$(gcs_curl -X POST -H 'Content-Type: application/octet-stream' -T "$file" \
    "https://storage.googleapis.com/upload/storage/v1/b/theorem-build-io/o?uploadType=media&ifGenerationMatch=0&name=$(jq -rn --arg s "$object" '$s | @uri')") ||
    { echo "stage.sh: upload of $object failed (an existing object is refused: name a new run)" >&2; exit 1; }
  generation=$(jq -r .generation <<< "$answer")
  sha=$(sha256sum "$file" | cut -d' ' -f1)
  printf '%s %s %s %s\n' "$name" "$run/$name" "$generation" "$sha"
done
