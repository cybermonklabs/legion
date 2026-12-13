#!/usr/bin/env bash
# Isolated synthetic proof for classify-owed-docs.sh wrapper timeout/kill, allowlist withholding,
# and original nonzero exit status preservation (zero seed, zero Postgres, zero network, zero Job).
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
allowlist=$here/classify-output-allowlist.jq
# shellcheck source=packages/envoy/loadtest/jobs/classify-owed-docs.sh
source "$here/classify-owed-docs.sh"

tmp=$(mktemp -d "${TMPDIR:?}/classify-wrapper-test.XXXXXX")
trap 'rm -rf -- "$tmp"' EXIT

secret=$(printf '%s_%s_%s' SYNTH WRAPPER SECRET42)

# Case 1: Hung classifier process is killed by outer timeout -k 2, fixed safe timeout frame is emitted,
# nonzero status is preserved, and raw secret printed by the hung process is withheld.
hang_script=$tmp/hang.sh
cat >"$hang_script" <<EOF
#!/usr/bin/env bash
printf 'raw pg_restore or body leakage: %s\n' "$secret"
trap '' TERM
printf '%s\n' "\$\$" >"$tmp/hung.pid"
while :; do :; done
EOF
chmod +x "$hang_script"

rc=0
run_bounded_classify_stage 3 "$allowlist" "$tmp/raw.json" "$tmp/stdio.jsonl" "$tmp/safe.json" bash "$hang_script" || rc=$?
if ((rc != 137)); then
  printf 'expected SIGKILL exit 137 after ignored TERM, got %d\n' "$rc" >&2
  exit 1
fi
if [[ ! -s $tmp/hung.pid ]]; then
  printf 'hung worker did not record its pid\n' >&2
  exit 1
fi
hung_pid=$(cat "$tmp/hung.pid")
if kill -0 "$hung_pid" 2>/dev/null; then
  printf 'hung child pid %s is still alive after timeout kill\n' "$hung_pid" >&2
  exit 1
fi
if grep -q "$secret" "$tmp/stdio.jsonl" "$tmp/safe.json"; then
  printf 'synthetic secret leaked into wrapper output\n' >&2
  exit 1
fi
jq -e '.record == "owed-document-classifier-error" and .status == "process_deadline_exceeded" and .stderr_detail == "withheld-by-policy"' "$tmp/safe.json" >/dev/null
jq -es 'length >= 1 and all(.[]; .record_withheld == true and .reason == "unexpected-output-withheld")' "$tmp/stdio.jsonl" >/dev/null

# Case 2: Stage status JSON passes classify-output-allowlist.jq and preserves first nonzero exit status.
empty_timing='{"step_elapsed_ms":{"copy_database":null,"fixup_person":null,"fixup_legacy":null,"migrate_copy":null},"interrupted_step":null}'
write_stages_json "$tmp/stages.json" 124 0 0 0 0 0 0 0 124 0 0 "$empty_timing"
jq -Rc -f "$allowlist" "$tmp/stages.json" | jq -e '.record_withheld == false and .payload.exit_status == 124 and .payload.classify.status == "timed-out"' >/dev/null
jq -c '.copy_fixup = 5' "$tmp/stages.json" | jq -Rc -f "$allowlist" |
  jq -e '.record_withheld == true and .reason == "unexpected-output-withheld"' >/dev/null
jq -c '.step_elapsed_ms.fixup_person = -1' "$tmp/stages.json" | jq -Rc -f "$allowlist" |
  jq -e '.record_withheld == true and .reason == "unexpected-output-withheld"' >/dev/null

bash "$here/classify-copy-stage.test.sh"

printf 'classify-owed-docs.test.sh: PASS (timeout-kill, pid-dead, secret-withheld, stage-status-allowlisted)\n'
