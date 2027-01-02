#!/usr/bin/env bash
# c-write-recipients (INFRA-6331): the check arm and each negative control, one after another.
# A control passes only when the driver exits 1 and names the finding the control plants.
set -uo pipefail
W=${W:?}
root=${COMBINED_ROOT:?}
ev=${EV:-/work/out/recipients}
bin=$W/out/bin
old=$W/old/package/bin/dispatch
here=$(cd "$(dirname "$0")" && pwd)
summary=$ev/arms-summary.txt
: >"$summary"

# name | server binary | head CLI dir | help CLI dir | phases | the finding the control must raise ('' = none, the check arm)
arms=(
  "ctl-no-recipients|envoy-dispatch-no-recipients|envoy-client|envoy-client|writes|ANSWER_WITHOUT_RECIPIENTS@7-unfollowed"
  "ctl-cli-silent-nobody|envoy-dispatch|wr-mut-cli-nobody|envoy-client|writes|RECIPIENT_LINE_MISSING@7-unfollowed"
  "ctl-extra-recipient|envoy-dispatch-extra-interest|envoy-client|envoy-client|writes|RECIPIENT_EXTRA@1-comment:session:ses-elsewhere"
  "ctl-omitted-recipient|envoy-dispatch-omit-subscriber|envoy-client|envoy-client|writes|RECIPIENT_OMITTED@1-comment:session:ses-subscriber"
  "ctl-help-without-rule|envoy-dispatch|envoy-client|wr-mut-cli-help|help|HELP_RULE_MISSING@help:comment:--reply-to"
  "ctl-role-without-holder|envoy-dispatch-no-holder|envoy-client|envoy-client|writes|ROLE_HOLDER_NOT_NAMED@2r-mention-role-replay:role:demo-reviewer"
  "ctl-record-without-holder|envoy-dispatch-record-no-holder|envoy-client|envoy-client|writes|ROLE_DELIVERY_WITHOUT_HOLDER@2-mention-role:role:demo-reviewer"
  "ctl-old-cli-misreads|envoy-dispatch-wrap-object|envoy-client|envoy-client|old|OLD_CLI@old-comment"
  "check|envoy-dispatch|envoy-client|envoy-client|writes,old,help|"
)
only=${ARMS:-}
for line in "${arms[@]}"; do
  IFS='|' read -r name server cli help phases want <<<"$line"
  if [ -n "$only" ] && [[ ",$only," != *",$name,"* ]]; then continue; fi
  out=$ev/arm-$name
  rm -rf "$out"
  mkdir -p "$out"
  start=$(date -u +%FT%TZ)
  ROOT=$root DISPATCH_BIN=$bin/$server NATSD_BIN=$bin/natsd OLD_CLI=$old ARM=$name OUT=$out \
    HEAD_CLI_DIR=$root/packages/$cli WR_HELP_CLI_DIR=$root/packages/$help WR_PHASES=$phases \
    timeout 1200 bash "$here/scenario.sh" >"$out/run.log" 2>&1
  rc=$?
  end=$(date -u +%FT%TZ)
  findings=$(awk '/^C_WRITE_RECIPIENTS_SUMMARY /{sub(/^C_WRITE_RECIPIENTS_SUMMARY /, ""); print}' "$out/run.log" | jq -c '.findings' 2>/dev/null)
  [ -n "$findings" ] || findings=UNKNOWN
  if [ -z "$want" ]; then
    verdict=$([ "$rc" = 0 ] && [ "$findings" = "[]" ] && echo PASS || echo FAIL)
  elif [ "$findings" = UNKNOWN ]; then
    verdict="UNKNOWN (no summary line: the driver did not finish)"
  else
    verdict=$(jq -r --arg w "$want" 'if index([$w]) != null then "REJECTED as it must" else "NOT REJECTED" end' <<<"$findings")
  fi
  echo "$name server=$server cli=$cli help=$help phases=$phases rc=$rc start=$start end=$end want=${want:-none} verdict=$verdict findings=$findings" | tee -a "$summary"
  # Every arm runs, so one arm's outcome never hides another's; the exit says whether all held.
  if [ -z "$want" ]; then [[ $verdict == PASS ]] || { printf 'ARM_OUTCOME_BAD candidate findings %s\n' "$findings" | tee -a "$summary"; bad=1; }
  else [[ $rc == 1 && $verdict == 'REJECTED as it must' ]] || { printf 'ARM_OUTCOME_BAD control %s exit %s findings %s\n' "$name" "$rc" "$findings" | tee -a "$summary"; bad=1; }
  fi
done
exit "${bad:-0}"
