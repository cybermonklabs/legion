#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
processor=$1 runs=$2
status=0
part() {
  local name=$1 shape=$2 operations=$3 filled=$4 code
  echo "PART $name shape=$shape operations=$operations key-columns=${filled:-empty}"
  EDIT_TIME_FILLED_KEYS=$filled bash "$here/packages/envoy/scripts/edit-time.sh" "$processor" "$shape" "$runs" "$operations"
  code=$?
  [[ ! -f /work/out/edit-time.log ]] || mv /work/out/edit-time.log "/work/out/edit-time-$name.log"
  echo "PART $name ended, exit=$code"
  ((code != 4)) || exit 4
  ((code == 0)) || status=$code
}
part table table change,change-unguarded ''
part prose-never prose two,list-beside ''
part prose-rest prose change,list,paragraph ''
part blocks-empty blocks list-beside ''
part blocks-filled blocks list-beside filled
exit "$status"
