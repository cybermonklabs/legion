#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"

env_pg=$scratch/env-pg-bin
env_gh=$scratch/env-gh/gh
mkdir -p "$env_pg" "${env_gh%/*}" "$scratch/env-fx-1" "$scratch/env-fx-2" "$scratch/env-tmp" "$scratch/env-full-s3cr3t"
: >"$scratch/env-full-s3cr3t/left"
for each in initdb pg_ctl postgres psql pg_dump pg_restore "$env_gh"; do
  case $each in /*) printf '#!/bin/sh\nexit 0\n' >"$each"; chmod +x "$each" ;; *) printf '#!/bin/sh\nexit 0\n' >"$env_pg/$each"; chmod +x "$env_pg/$each" ;; esac
done
env_full=(V36_FORWARD_REPAIR_OLD=env-old V36_FORWARD_REPAIR_REPAIR=env-repair V36_FORWARD_REPAIR_REPAIR_EXPECTS=convert
  "V36_FORWARD_REPAIR_CONTROL=env-c1;env-c2" "V36_FORWARD_REPAIR_CONTRACT=env-r=411;env-s=428" V36_FORWARD_REPAIR_CLASS=env-class
  V36_FORWARD_REPAIR_WORKFLOW=true "V36_FORWARD_REPAIR_GH=$env_gh" "V36_FORWARD_REPAIR_PG_BIN=$env_pg"
  "V36_FORWARD_REPAIR_FIXTURES=$scratch/env-fx-1;$scratch/env-fx-2" 'V36_FORWARD_REPAIR_CASES=census,contracts')
parsed_from() {
  (
    while read -r each; do unset "$each"; done < <(compgen -e | awk '/^V36_FORWARD_REPAIR_/')
    export TMPDIR=$scratch/env-tmp
    while [ "$1" != -- ]; do export "${1?}"; shift; done
    shift
    old_ref='' repair_ref='' pg_bin='' evidence='' cases_arg='' keep='' repair_expects='' workflow='' gh_bin='' class_ref=''
    control_refs=() contract_args=() fixture_dirs=() selected=()
    parse_args "$@"
    jq -cn --arg old "$old_ref" --arg repair "$repair_ref" --arg expects "$repair_expects" --arg class "$class_ref" \
      --arg workflow "$workflow" --arg keep "$keep" --arg gh "$gh_bin" --arg pg "$pg_bin" --arg evidence "$evidence" \
      --args '{old: $old, repair: $repair, expects: $expects, class: $class, workflow: $workflow, keep: $keep, gh: $gh,
        pg: $pg, evidence: $evidence, lists: $ARGS.positional}' \
      "$(IFS=';'; echo "${control_refs[*]}")" "$(IFS=';'; echo "${contract_args[*]}")" \
      "$(IFS=';'; echo "${fixture_dirs[*]}")" "$(IFS=','; echo "${selected[*]}")"
  ) 2>"$scratch/env-said" || printf 'exit %s: %s\n' "$?" "$(sed -n 1p "$scratch/env-said")"
}
expect 'an environment value is used when its flag is absent' "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_EVIDENCE="$scratch/env-ev" --)" \
  "$(jq -cn --arg gh "$env_gh" --arg pg "$env_pg" --arg ev "$scratch/env-ev" --arg fx "$scratch/env-fx-1;$scratch/env-fx-2" \
    '{old: "env-old", repair: "env-repair", expects: "convert", class: "env-class", workflow: "1", keep: "", gh: $gh, pg: $pg,
      evidence: $ev, lists: ["env-c1;env-c2", "env-r=411;env-s=428", $fx, "census,contracts"]}')"
expect 'the evidence directory defaults to v36-forward-repair-evidence under TMPDIR' \
  "$(parsed_from "${env_full[@]}" -- | jq -r .evidence)" "$scratch/env-tmp/v36-forward-repair-evidence"
expect 'a flag given wins over its environment value' \
  "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_EVIDENCE="$scratch/env-ev" -- --old-commit flag-old --repair-commit flag-repair \
    --repair-expects refuse --control-commit flag-c --contract flag-r=7 --class-commit flag-class --fixtures "$scratch/env-fx-2" \
    --cases preserve --evidence "$scratch/flag-ev" --pg-bin "$env_pg" --gh "$env_gh" --workflow)" \
  "$(jq -cn --arg gh "$env_gh" --arg pg "$env_pg" --arg ev "$scratch/flag-ev" --arg fx "$scratch/env-fx-2" \
    '{old: "flag-old", repair: "flag-repair", expects: "refuse", class: "flag-class", workflow: "1", keep: "", gh: $gh, pg: $pg,
      evidence: $ev, lists: ["flag-c", "flag-r=7", $fx, "preserve"]}')"
expect 'a false V36_FORWARD_REPAIR_WORKFLOW leaves --workflow off' \
  "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_WORKFLOW=false V36_FORWARD_REPAIR_GH= V36_FORWARD_REPAIR_CLASS= -- |
    jq -c '[.workflow, .class]')" '["","env-repair"]'
expect 'a run with --repair-expects from neither source is a usage error that names both' \
  "$(parsed_from "${env_full[@]}" V36_FORWARD_REPAIR_REPAIR_EXPECTS= --)" \
  'exit 2: v36-forward-repair: --repair-expects is required, or V36_FORWARD_REPAIR_REPAIR_EXPECTS: refuse, convert or loss'
withheld() {
  local said
  said=$(parsed_from "${env_full[@]}" "$1" --)
  printf '%s %s %s' "${said%%:*}" "$([[ $said == *"${1%%=*}"* ]] && echo named || echo unnamed)" \
    "$(if [[ $said == *s3cr3t* ]] || grep -q s3cr3t "$scratch/env-said"; then echo repeated; else echo withheld; fi)"
}
for each in V36_FORWARD_REPAIR_REPAIR_EXPECTS=s3cr3t "V36_FORWARD_REPAIR_CONTRACT=env-r=411;s3cr3t" V36_FORWARD_REPAIR_WORKFLOW=s3cr3t \
  V36_FORWARD_REPAIR_KEEP=s3cr3t V36_FORWARD_REPAIR_CASES=census,s3cr3t "V36_FORWARD_REPAIR_FIXTURES=$scratch/no-s3cr3t" \
  "V36_FORWARD_REPAIR_PG_BIN=$scratch/no-s3cr3t" "V36_FORWARD_REPAIR_GH=$scratch/no-s3cr3t" \
  "V36_FORWARD_REPAIR_EVIDENCE=$scratch/env-full-s3cr3t" "V36_FORWARD_REPAIR_CONTROL=env-c1;;s3cr3t" \
  $'V36_FORWARD_REPAIR_OLD=env-old\ns3cr3t' $'V36_FORWARD_REPAIR_CONTRACT=env-r=411\ns3cr3t=1'; do
  expect "a usage error over ${each%%=*}$([[ $each != *$'\n'* ]] || echo ' holding a newline') names it and does not repeat its value" \
    "$(withheld "$each")" 'exit 2 named withheld'
done
expect 'a variable whose flag is given is not read, even one holding a newline' \
  "$(parsed_from "${env_full[@]}" $'V36_FORWARD_REPAIR_OLD=env-old\ns3cr3t' -- --old-commit flag-old | jq -r .old)" flag-old

judges_wrong
