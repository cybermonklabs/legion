#!/usr/bin/env bash
# packages/envoy/scripts/store-forms-check.test.sh
#
# Tests store-forms-check.sh with stand-ins first on PATH, so no stack starts: a dev-broker.sh that
# prints a banner (or one without its exports), a dev-airlock-stands whose enroll-pod enrolls the
# session the rereads are signed with, and an agent-secrets that keeps its secrets in the memory
# secrets file the banner's DEV_BROKER_DIR names and answers each form as the real one does, `show
# --json` among them, answering a reread with what it serves only where it is signed. Each control
# must fail as it states, beside a run that must pass:
#
#   1. every form answering as it should passes: `7 rows ran, 7 passed`, exit 0, and a write's PASS
#      line says the broker answered its reread;
#   2. a show that fails (STUB_FAIL=show) prints `FAIL show`, fails each row that reads its effect
#      back through show, `7 rows ran, 1 passed`, and exits 1;
#   3. a stack that exits after its ready line alone runs no form: `0 rows ran`, exit 1;
#   4. --control vanished, which removes the secret from the memory file after create, fails on
#      show;
#   5. set, retag, delete and restore that change nothing (STUB_NOOP=1) and print only the line of
#      a reread the broker took: each of the four fails, `7 rows ran, 3 passed`, exit 1;
#   6. writes that take effect while the broker only accepts each reread (STUB_ACCEPTED=1): each of
#      the five write rows fails, naming the acceptance, `7 rows ran, 2 passed`, exit 1;
#   7. a stack the session cannot be enrolled in (STUB_NO_ENROLL=1) runs no form: `0 rows ran`,
#      exit 1;
#   8. a machine without setsid (a PATH that holds none) is refused naming it, exit 2, before any
#      stack starts;
#   9. a banner published in stages after ready waits for its connection, enrollment and PATH
#      exports despite inherited settings, then passes all seven forms.
#
# It prints a PASS: or FAIL: line per property and then `store-forms-check.test.sh: passed` or
# `store-forms-check.test.sh: failed (<n> of <m>)`, and exits 0 or 1.
#
# Usage: packages/envoy/scripts/store-forms-check.test.sh
#
# Needs jq.
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
CHECK="$SCRIPT_DIR/store-forms-check.sh"
WORK="$(mktemp -d)"
trap 'rm -rf "$WORK"' EXIT

PASSED=0
FAILED=0
judge() { # <0 for a pass> <property> <what was seen>
  if [ "$1" = 0 ]; then
    PASSED=$((PASSED + 1))
    echo "PASS: $2"
  else
    FAILED=$((FAILED + 1))
    echo "FAIL: $2 ($3)"
  fi
}

mkdir -p "$WORK/bin"
# The stand-in stack: its banner names a broker URL, DEV_BROKER_DIR, where the stand-in
# agent-secrets keeps the memory secrets file and the registrar's and pod's token files lie, and
# the service and pod uid a pod session enrolls under; then it waits to be stopped.
# STUB_NO_EXPORTS exits after the ready line alone: there will be no later exports to wait for.
# STUB_SPLIT_BANNER holds each incomplete stage until the consumer has polled it.
cat >"$WORK/bin/dev-broker.sh" <<'EOF'
#!/usr/bin/env bash
dir="$(mktemp -d)"
trap 'rm -rf "$dir"' EXIT
trap 'exit 0' TERM
if [ -n "${STUB_SPLIT_BANNER:-}" ]; then
  exec 3<>"$STUB_SPLIT_BANNER/published" 4<>"$STUB_SPLIT_BANNER/advance"
fi
pause_banner() {
  [ -n "${STUB_SPLIT_BANNER:-}" ] || return 0
  printf '%s\n' "$1" >&3
  if ! IFS= read -r -t 30 _ <&4; then
    echo "dev-broker stand-in: no release after $1" >&2
    exit 1
  fi
}
echo '{"secrets": []}' >"$dir/memory-secrets.json"
echo registrar >"$dir/registrar-token"
echo pod >"$dir/pod-token"
echo "dev-broker: ready."
[ -z "${STUB_NO_EXPORTS:-}" ] || exit 0
pause_banner ready
echo "  export AGENT_SECRETS_URL=http://127.0.0.1:9"
echo "  export AGENT_SECRETS_APPROVER=ada@example.com"
echo "  export DEV_BROKER_DIR=$dir"
pause_banner connection
echo "  export DEV_BROKER_SERVICE=legion-daemon"
echo "  export DEV_BROKER_POD_UID=00000000-0000-0000-0000-000000000001"
pause_banner enrollment
echo "  export PATH=$dir/bin:\$PATH"
if [ -n "${STUB_SPLIT_BANNER:-}" ]; then printf 'complete\n' >&3; fi
while :; do sleep 0.1; done
EOF
cat >"$WORK/bin/dev-airlock-stands" <<'EOF'
#!/usr/bin/env bash
[ "$1" = enroll-pod ] || exit 2
[ -z "${STUB_NO_ENROLL:-}" ] || { echo "enroll-pod: refused" >&2; exit 1; }
grep -q -- "--token-file $DEV_BROKER_DIR/registrar-token" <<<"$*" && grep -q -- "--pod-token-file $DEV_BROKER_DIR/pod-token" <<<"$*" || exit 1
echo '{"enrollment_id": "11111111-1111-1111-1111-111111111111"}'
EOF
# The stand-in agent-secrets: keygen writes a key into --out and prints its thumbprint; each form
# reads and writes the memory file as the memory store would, under the slug of the name, and
# prints the real form's lines; `show --json` answers the fields the check reads. As the broker
# does, it answers a reread with what it serves only where the reread is signed, here a key
# directory holding an enrollment, and otherwise prints the line of a reread the broker only
# accepted (HTTP 202). STUB_FAIL names a form that exits 1. STUB_NOOP=1 makes set, retag, delete
# and restore change nothing and print that 202 line. STUB_ACCEPTED=1 makes every write take
# effect and print the 202 line although its reread is signed.
cat >"$WORK/bin/agent-secrets" <<'EOF'
#!/usr/bin/env bash
if [ "$1" = keygen ]; then
  touch "$3/key.pem"
  echo stub-thumbprint
  exit 0
fi
shift
form="$1" name="$2"
file="$DEV_BROKER_DIR/memory-secrets.json"
id="example/agent-secrets/$(echo "$name" | tr '[:upper:]_' '[:lower:]-')"
held() { jq -e --arg id "$id" 'any(.secrets[]; .name == $id)' "$file" >/dev/null; }
change() { jq --arg id "$id" "$1" "$file" >"$file.new" && mv "$file.new" "$file"; }
answer() {
  if [ -z "${STUB_ACCEPTED:-}" ] && [ -s "${AGENT_SECRETS_KEY_DIR:-/nonexistent}/enrollment" ] && [ -f "$AGENT_SECRETS_KEY_DIR/key.pem" ]; then
    echo "$1"
  else
    echo "broker: rereading $name from the memory store"
  fi
}
if [ "${STUB_FAIL:-}" = "$form" ]; then echo "agent-secrets secret $form: failed" >&2; exit 1; fi
if [ -n "${STUB_NOOP:-}" ]; then
  case "$form" in
  set | retag | delete | restore) held || exit 1; echo "broker: rereading $name from the memory store"; exit 0 ;;
  esac
fi
case "$form" in
create)
  value="$(head -n1)"
  jq --arg id "$id" --arg v "$value" '.secrets += [{name: $id, value: $v, tags: {tier: "agent"}}]' "$file" >"$file.new" && mv "$file.new" "$file"
  answer "broker: serving $name from the memory store" ;;
show)
  held || { echo "agent-secrets secret show: $name: not found" >&2; exit 1; }
  if [ "${3:-}" = --json ]; then
    jq --arg id "$id" --arg n "$name" '.secrets[] | select(.name == $id) | {name: $n, secret_name: .name, tier: .tags.tier, has_value: (.value != ""), deleted: .deleted_at}' "$file"
  else
    echo "name: $name"
  fi ;;
list) jq -c '[.secrets[] | {name: (.name | ltrimstr("example/agent-secrets/") | ascii_upcase | gsub("-"; "_"))}]' "$file" ;;
set)
  held || exit 1
  value="$(head -n1)"
  jq --arg id "$id" --arg v "$value" '.secrets |= map(if .name == $id then .value = $v else . end)' "$file" >"$file.new" && mv "$file.new" "$file"
  answer "broker: serving $name from the memory store" ;;
retag) held || exit 1; change '.secrets |= map(if .name == $id then .tags.tier = "human" else . end)'; answer "broker: serving $name from the memory store" ;;
delete) held || exit 1; change '.secrets |= map(if .name == $id then .deleted_at = "2026-11-28T00:00:00Z" else . end)'; answer "broker: $name is deleted in the memory store" ;;
restore) held || exit 1; change '.secrets |= map(if .name == $id then del(.deleted_at) else . end)'; answer "broker: serving $name from the memory store" ;;
esac
EOF
chmod +x "$WORK/bin/dev-broker.sh" "$WORK/bin/dev-airlock-stands" "$WORK/bin/agent-secrets"

# run NAME ENV... -- ARGS...: the check with the stand-ins, keeping its output and exit status.
run() {
  local name="$1"
  shift
  local env=()
  while [ "$1" != -- ]; do
    env+=("$1")
    shift
  done
  shift
  set +e
  env PATH="$WORK/bin:$PATH" "${env[@]}" bash "$CHECK" "$@" >"$WORK/$name.out" 2>"$WORK/$name.err"
  echo "$?" >"$WORK/$name.exit"
  set -e
}
seen() { printf 'exit %s, stdout %s, stderr %s' "$(cat "$WORK/$1.exit")" "$(tr '\n' '|' <"$WORK/$1.out")" "$(tr '\n' '|' <"$WORK/$1.err")"; }
has() { grep -qxF -- "$2" "$WORK/$1.out"; }

run full -- --store memory
judge "$([ "$(cat "$WORK/full.exit")" = 0 ] && has full 'store-forms-check: 7 rows ran, 7 passed' &&
  has full 'PASS set: the broker answered its reread; the store holds the write' && echo 0 || echo 1)" \
  "control 1: every form answering as it should passes, each write naming the broker's answer" "$(seen full)"

run failed STUB_FAIL=show -- --store memory
judge "$([ "$(cat "$WORK/failed.exit")" = 1 ] && grep -q '^FAIL show: ' "$WORK/failed.out" && has failed 'store-forms-check: 7 rows ran, 1 passed' && echo 0 || echo 1)" \
  "control 2: a show that fails fails the check, naming show, and every write row that reads its effect back through it" "$(seen failed)"

run no-exports STUB_NO_EXPORTS=1 -- --store memory
judge "$([ "$(cat "$WORK/no-exports.exit")" = 1 ] && has no-exports 'store-forms-check: 0 rows ran, 0 passed' && echo 0 || echo 1)" \
  "control 3: a stack that exits after its ready line alone runs no form and fails" "$(seen no-exports)"

run vanished -- --store memory --control vanished
judge "$([ "$(cat "$WORK/vanished.exit")" = 1 ] && grep -q '^PASS create: ' "$WORK/vanished.out" && grep -q '^FAIL show: ' "$WORK/vanished.out" && echo 0 || echo 1)" \
  "control 4: a secret removed behind the CLI's back fails the check on show" "$(seen vanished)"

run noop STUB_NOOP=1 -- --store memory
judge "$([ "$(cat "$WORK/noop.exit")" = 1 ] && grep -q '^PASS create: ' "$WORK/noop.out" && has noop 'PASS show' && has noop 'PASS list' &&
  grep -q '^FAIL set: ' "$WORK/noop.out" && grep -q '^FAIL retag: ' "$WORK/noop.out" && grep -q '^FAIL delete: ' "$WORK/noop.out" &&
  grep -q '^FAIL restore: ' "$WORK/noop.out" && has noop 'store-forms-check: 7 rows ran, 3 passed' && echo 0 || echo 1)" \
  "control 5: writes that change nothing fail their rows, though each prints a reread the broker took" "$(seen noop)"

run accepted STUB_ACCEPTED=1 -- --store memory
judge "$([ "$(cat "$WORK/accepted.exit")" = 1 ] && has accepted 'PASS show' && has accepted 'PASS list' &&
  [ "$(grep -c '^FAIL [a-z]*: the broker only accepted its reread (HTTP 202) and said nothing of what it serves' "$WORK/accepted.out")" = 5 ] &&
  has accepted 'store-forms-check: 7 rows ran, 2 passed' && echo 0 || echo 1)" \
  "control 6: a broker that only accepts each reread fails every write row, though each write takes effect in the store" "$(seen accepted)"

run no-enroll STUB_NO_ENROLL=1 -- --store memory
judge "$([ "$(cat "$WORK/no-enroll.exit")" = 1 ] && has no-enroll 'store-forms-check: 0 rows ran, 0 passed' &&
  grep -q 'could not enroll the session' "$WORK/no-enroll.err" && echo 0 || echo 1)" \
  "control 7: a stack the session cannot be enrolled in runs no form and fails" "$(seen no-enroll)"

# A machine without setsid (macOS, by default): a PATH holding only what the check runs before its
# stack, setsid not among it, so the refusal comes before any stack starts and names the tool.
mkdir -p "$WORK/no-setsid"
for tool in bash dirname jq; do
  ln -s "$(command -v "$tool")" "$WORK/no-setsid/$tool"
done
set +e
env PATH="$WORK/no-setsid" bash "$CHECK" --store memory >"$WORK/no-setsid.out" 2>"$WORK/no-setsid.err"
echo "$?" >"$WORK/no-setsid.exit"
set -e
judge "$([ "$(cat "$WORK/no-setsid.exit")" = 2 ] && grep -qxF 'store-forms-check: setsid is required on PATH' "$WORK/no-setsid.err" && echo 0 || echo 1)" \
  "control 8: a machine without setsid is refused naming it, before any stack starts" "exit $(cat "$WORK/no-setsid.exit"), stderr $(tr '\n' '|' <"$WORK/no-setsid.err")"

# Each polling sleep first waits for a published stage, then returns with the next stage held.
# Only a subsequent poll releases it. So, whether or not the check's first poll precedes the
# stand-in's ready line, its polls find, in this order: the ready line with no exports; the
# connection exports without the enrollment ones; the enrollment exports without PATH. PATH
# appears only after all three. The 30-second reads are hang guards, not delays.
mkdir -p "$WORK/split-bin" "$WORK/split-banner"
mkfifo "$WORK/split-banner/published" "$WORK/split-banner/advance"
: >"$WORK/split-banner/observed"
cat >"$WORK/split-bin/sleep" <<'EOF'
#!/usr/bin/env bash
if [ "$1" != 0.5 ]; then exec "$STUB_REAL_SLEEP" "$@"; fi
exec 3<>"$STUB_SPLIT_BANNER/published" 4<>"$STUB_SPLIT_BANNER/advance"
if [ -f "$STUB_SPLIT_BANNER/polled" ]; then
  printf 'continue\n' >&4
fi
: >"$STUB_SPLIT_BANNER/polled"
if ! IFS= read -r -t 30 stage <&3; then
  echo "polling stand-in: no next banner stage" >&2
  exit 1
fi
printf '%s\n' "$stage" >>"$STUB_SPLIT_BANNER/observed"
EOF
chmod +x "$WORK/split-bin/sleep"
run split-banner PATH="$WORK/split-bin:$WORK/bin:$PATH" STUB_REAL_SLEEP="$(command -v sleep)" \
  STUB_SPLIT_BANNER="$WORK/split-banner" AGENT_SECRETS_URL=http://inherited.invalid \
  DEV_BROKER_DIR="$WORK/inherited" DEV_BROKER_SERVICE=inherited DEV_BROKER_POD_UID=inherited -- --store memory
judge "$([ "$(cat "$WORK/split-banner.exit")" = 0 ] &&
  [ "$(cat "$WORK/split-banner/observed")" = $'ready\nconnection\nenrollment\ncomplete' ] &&
  has split-banner 'store-forms-check: 7 rows ran, 7 passed' &&
  has split-banner 'PASS set: the broker answered its reread; the store holds the write' && echo 0 || echo 1)" \
  "control 9: split banner publication waits for this stack's required exports, then all seven forms pass" \
  "$(seen split-banner), publication stages $(tr '\n' '|' <"$WORK/split-banner/observed")"

if [ "$FAILED" -ne 0 ]; then
  echo "store-forms-check.test.sh: failed ($FAILED of $((PASSED + FAILED)))"
  exit 1
fi
echo "store-forms-check.test.sh: passed"
