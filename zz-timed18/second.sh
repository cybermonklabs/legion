#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
processor=$1 runs=$2
status=0
part() {
  echo "PART $1 $2"
  bash "$here/packages/envoy/scripts/edit-time.sh" "$processor" "$1" "$runs" "$2"
  local code=$?
  [[ ! -f /work/out/edit-time.log ]] || mv /work/out/edit-time.log "/work/out/edit-time-$1.log"
  ((code != 4)) || exit 4
  ((code == 0)) || status=$code
}
part table change,change-unguarded
part blocks change,list-beside,often
part prose change,two,list,list-beside,paragraph
exit "$status"
