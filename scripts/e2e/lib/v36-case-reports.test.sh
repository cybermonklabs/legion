#!/usr/bin/env bash
set -euo pipefail

lib=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd -P)
# shellcheck source-path=SCRIPTDIR source=v36-forward-repair-judges-harness.sh
. "$lib/v36-forward-repair-judges-harness.sh"
# shellcheck source-path=SCRIPTDIR source=v36-case-reports.sh
. "$lib/v36-case-reports.sh"

one='[{"id":"h1","phase":"implement","version":1}]'
two='[{"id":"h1","phase":"implement","version":1},{"id":"h1","phase":"implement","version":2}]'
resend() {
  jq -cn --arg code "$1" --argjson processed "$2" --argjson staged "$3" --argjson before "$4" --argjson after "$5" \
    '{sent: true, credential: "relaunched", code: $code, answer: {}, before: {record: {processed: []}, dispatch: $before},
      after: {record: {processed: $processed, staged: $staged}, dispatch: $after}}'
}
missing() {
  jq -cn --argjson reported "$1" --argjson processed "$2" --argjson staged "$3" --argjson after "$4" \
    '{issue: "REPORT-2", watchedSeconds: 30, reported: $reported, baseline: 0, after: {record: {processed: $processed, staged: $staged}, dispatch: $after}}'
}

expect 'a resend the old daemon applies once, with no new Dispatch record, holds' \
  "$(judge_report_resend "$(resend 200 '["handoff:REPORT-1:e"]' '[]' "$one" "$one")")" true
expect 'a resend the repair stages once and forwards, with no new Dispatch record, holds' \
  "$(judge_report_resend "$(resend 200 '[]' '[{"forwarded":true}]' "$one" "$one")")" true
expect 'a resend that makes a second Dispatch record fails' \
  "$(judge_report_resend "$(resend 200 '[]' '[{"forwarded":true}]' "$one" "$two")")" false
expect 'a resend that applies the local fact twice fails' \
  "$(judge_report_resend "$(resend 200 '["handoff:REPORT-1:e","handoff:REPORT-1:f"]' '[]' "$one" "$one")")" false
expect 'a resend answered 2xx that applies nothing fails' "$(judge_report_resend "$(resend 200 '[]' '[]' "$one" "$one")")" false
expect 'a resend the daemon refuses with a 409 fails' \
  "$(judge_report_resend "$(resend 409 '[]' '[]' "$one" "$one")")" false
expect 'a resend staged but not yet forwarded decides nothing' \
  "$(judge_report_resend "$(resend 200 '[]' '[{"forwarded":false}]' "$one" "$one")")" null
expect 'a grant refused to every credential of the claim fails' "$(judge_report_resend '{"sent":false,"refused":true}')" false
expect 'no credential to send with decides nothing' "$(judge_report_resend '{"sent":false}')" null
expect 'a grant refused to the captured generation of the claim fails' \
  "$(judge_report_resend '{"sent":false,"refused":true,"capturedGeneration":1,"resendGeneration":1}')" false
expect 'a grant refused after the rig relaunched the worker decides nothing' \
  "$(judge_report_resend '{"sent":false,"refused":true,"capturedGeneration":1,"resendGeneration":2}')" null
expect 'HANDOFF_NO_RUN to a worker the rig relaunched decides nothing' \
  "$(judge_report_resend "$(resend 409 '[]' '[]' "$one" "$one" | jq -c '. + {answer: {code: "HANDOFF_NO_RUN"}, capturedGeneration: 1, resendGeneration: 2}')")" null
expect 'HANDOFF_NO_RUN to the captured generation fails' \
  "$(judge_report_resend "$(resend 409 '[]' '[]' "$one" "$one" | jq -c '. + {answer: {code: "HANDOFF_NO_RUN"}, capturedGeneration: 1, resendGeneration: 1}')")" false
expect 'HANDOFF_RETRY_CHANGED fails even after a relaunch' \
  "$(judge_report_resend "$(resend 409 '[]' '[]' "$one" "$one" | jq -c '. + {answer: {code: "HANDOFF_RETRY_CHANGED"}, capturedGeneration: 1, resendGeneration: 2}')")" false
expect 'an unread Dispatch decides nothing' "$(judge_report_resend "$(resend 200 '["e"]' '[]' "$one" null)")" null
expect 'no observation decides nothing about the resend' "$(judge_report_resend null)" null

expect 'an open attempt that the log names holds' "$(judge_report_missing "$(missing true '[]' '[]' "$one")")" true
expect 'an open attempt the log does not name fails' "$(judge_report_missing "$(missing false '[]' '[]' "$one")")" false
expect 'a completion applied from the Dispatch record alone fails' \
  "$(judge_report_missing "$(missing true '["handoff:REPORT-2:e"]' '[]' "$one")")" false
expect 'a report staged with no resend fails' "$(judge_report_missing "$(missing true '[]' '[{"forwarded":true}]' "$one")")" false
expect 'a second Dispatch record with no resend fails' "$(judge_report_missing "$(missing true '[]' '[]' "$two")")" false
expect 'an unread log decides nothing' "$(judge_report_missing "$(missing null '[]' '[]' "$one")")" null
expect 'no observation decides nothing about the missing resend' "$(judge_report_missing null)" null

judges_wrong
