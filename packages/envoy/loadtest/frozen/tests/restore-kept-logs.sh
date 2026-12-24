#!/usr/bin/env bash
# tests/restore-kept-logs.sh --bucket <bucket> <dir>: downloads each object tests/kept-logs.tsv names,
# gs://<bucket>/<object> at its generation, into <dir> at its path, and checks its sha256. Prints
# MISSING or MISMATCH for each failure; exits 1 on any, 2 on a bad argument.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
usage() {
  echo "usage: restore-kept-logs.sh --bucket <bucket> <dir>" >&2
  exit 2
}
bucket=
while [ $# -gt 0 ]; do
  case $1 in
    --bucket)
      [ $# -ge 2 ] || usage
      bucket=$2
      shift 2
      ;;
    -*) usage ;;
    *) break ;;
  esac
done
[ -n "$bucket" ] && [ $# = 1 ] || usage
bucket=${bucket#gs://}
bucket=${bucket%/}
dir=$1
status=0
while IFS=$'\t' read -r path object _ generation sha256; do
  mkdir -p "$dir/$(dirname "$path")"
  if ! err=$(gcloud storage cp "gs://$bucket/$object#$generation" "$dir/$path" < /dev/null 2>&1); then
    echo "MISSING $path: gs://$bucket/$object#$generation: $(tail -n 1 <<< "$err")"
    status=1
    continue
  fi
  got=$(sha256sum "$dir/$path" | cut -d' ' -f1)
  [ "$got" = "$sha256" ] || {
    echo "MISMATCH $path: sha256 $got, want $sha256"
    status=1
  }
done < <(grep -v '^#' "$here/kept-logs.tsv")
exit $status
