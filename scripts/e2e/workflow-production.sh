#!/usr/bin/env bash
{
  workflow_traced=
  case $- in
    *[xv]*) set +vx; workflow_traced=1 ;;
  esac
} >/dev/null 2>&1

refuse() {
  printf '%s\n' '{"ok":false,"code":2}'
  exit 2
}

[[ -z $workflow_traced ]] && command -v python3 >/dev/null 2>&1 || refuse
[[ $# == 10 ]] || refuse
declare -A inputs=()
while (($#)); do
  case $1 in
    --ref|--driver|--capture-parent|--test-person-checkout|--test-person-ref) ;;
    *) refuse ;;
  esac
  [[ -z ${inputs[$1]+set} ]] || refuse
  inputs[$1]=$2
  shift 2
done
ref=${inputs[--ref]}
driver=${inputs[--driver]}
capture_parent=${inputs[--capture-parent]}
test_person_checkout=${inputs[--test-person-checkout]}
test_person_ref=${inputs[--test-person-ref]}
[[ $ref =~ ^[0-9a-f]{40}$ && $driver =~ ^/[a-zA-Z0-9_./-]+$ &&
   $capture_parent =~ ^/[a-zA-Z0-9_./-]+$ && $test_person_checkout == /* &&
   $test_person_ref =~ ^[0-9a-f]{40}$ ]] || refuse

case ${BASH_SOURCE[0]} in
  */*) script_dir=${BASH_SOURCE[0]%/*} ;;
  *) script_dir=. ;;
esac
exec python3 -I -S -B "$script_dir/lib/workflow-production.py" \
  "$ref" "$driver" "$capture_parent" "$test_person_checkout" "$test_person_ref" 2>/dev/null
