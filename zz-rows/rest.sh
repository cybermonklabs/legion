#!/usr/bin/env bash
set -uo pipefail
here=$(cd "$(dirname "$0")/.." && pwd)
processor=$1 runs=$2 set=$3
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
case $set in
  rows)
    part table table change,change-unguarded ''
    part prose-never prose two,list-beside ''
    part prose-rest prose change,list,paragraph ''
    part blocks-empty blocks list-beside ''
    part blocks-filled blocks list-beside filled
    ;;
  bare)
    part table-bare table-no-statistics change,row ''
    part prose-bare prose-no-statistics two,list-beside ''
    part blocks-bare blocks-no-statistics change,two,list-beside ''
    ;;
  spec)
    part spec blocks-spec change,list-beside ''
    part spec-bare blocks-spec-no-statistics list-beside ''
    ;;
  declined)
    part declined blocks,blocks-rule-first,blocks-forced-as-it-stands,blocks-forced-line-break change ''
    ;;
  *) echo "it knows no set '$set'"; exit 2 ;;
esac
exit "$status"
