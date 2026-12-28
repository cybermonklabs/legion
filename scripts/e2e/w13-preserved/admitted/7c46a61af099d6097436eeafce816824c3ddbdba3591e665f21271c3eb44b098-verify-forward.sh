#!/usr/bin/env bash
set -Eeuo pipefail
umask 077

mode=${1:?expected packages, managed-receipt or delayed-send}
base=${2:?expected public base commit}
tree=${3:?expected private candidate tree}
report=/work/w13-forward
mkdir -p "$report"
[[ $(git rev-parse HEAD) == "$base" ]]
printf '%s\n' "$mode" "$base" "$tree" >"$report/source.txt"
exact_index=$(mktemp -d /work/tmp/w13-index.XXXXXXXX)/index
GIT_INDEX_FILE="$exact_index" git read-tree "$base"
GIT_INDEX_FILE="$exact_index" git apply --cached --check --whitespace=nowarn /work/in/candidate.patch
GIT_INDEX_FILE="$exact_index" git apply --cached --whitespace=nowarn /work/in/candidate.patch
GIT_INDEX_FILE="$exact_index" git write-tree | tee "$report/candidate.tree"
[[ $(<"$report/candidate.tree") == "$tree" ]]
git restore --source="$tree" --staged --worktree -- :/
[[ $(git write-tree) == "$tree" ]]
git diff --quiet
/work/bin/rt-npm-cache bun install --frozen-lockfile
(cd packages/contracts && bun run gen:api && bun run build)

result=0
run_case() {
  local name=$1 status=0
  shift
  "$@" >"$report/$name.log" 2>&1 || status=$?
  printf '%s\t%s\n' "$name" "$status" | tee -a "$report/results.tsv"
  cat "$report/$name.log"
  if (( status != 0 )); then result=1; fi
}

case "$mode" in
  packages)
    turn_frames=packages/dispatch/web/src/features/agent-view/turn-frames.tsx
    python3 - "$turn_frames" <<'W13_OMIT_CARD_ALIAS'
from pathlib import Path
import sys
path = Path(sys.argv[1])
source = path.read_text()
attribute = '      data-dispatch-turn={dispatchTurn}\n'
start = source.index('export function EventFrame(')
head, event = source[:start], source[start:]
assert event.count(attribute) == 1, f'EventFrame in {path} lost or duplicated its alias'
path.write_text(head + event.replace(attribute, '', 1))
W13_OMIT_CARD_ALIAS
    red=0
    (cd packages/dispatch && bun run test:web --test-name-pattern 'a card drawn before the late stored read binds its exact Send' \
      web/src/features/agent-view/AgentConversationPage.test.tsx) >"$report/delayed-alias-control.log" 2>&1 || red=$?
    cat "$report/delayed-alias-control.log"
    git restore --worktree -- "$turn_frames"
    [[ "$red" == 1 ]]
    grep -qF '(fail) a card drawn before the late stored read binds its exact Send' "$report/delayed-alias-control.log"
    grep -qF 'data-dispatch-turn' "$report/delayed-alias-control.log"
    printf 'delayed-alias-control\t%s\n' "$red" | tee -a "$report/results.tsv"
    run_case dispatch bash -c 'cd packages/dispatch && bun run test:web web/src/features/agent-view'
    run_case pi-envoy bash -c 'cd packages/pi-envoy && bun run test:main extensions/envoy.test.ts src/transcript-messages.test.ts'
    run_case pi-shared bash -c 'cd packages/pi-shared && bun run test:main src/agent-stream-history.test.ts src/agent-stream.test.ts'
    run_case contracts bash -c 'cd packages/contracts && bun run test src/agent-stream.test.ts src/agent-stream-tools.test.ts src/shell-command-report.test.ts'
    for package in contracts dispatch pi-envoy pi-shared claude-envoy envoy-client; do
      run_case "$package-types" bash -c 'cd "packages/$1" && bun run typecheck' verify "$package"
      run_case "$package-lint" bash -c 'cd "packages/$1" && bun run lint' verify "$package"
    done
    ;;
  managed-receipt)
    fail_install() { printf '%s\n' "$1" >&2; return 1; }
    . packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh
    native_tools=$(mktemp -d /work/tmp/w13-native.XXXXXXXX)
    codex_install_pinned "$native_tools/codex" "$report" fail_install "$PATH" "$native_tools/npm-home"
    [[ -x "$codex_bin" ]]
    printf '%s\n' 'Scripted loopback model inputs' "$codex_reported" >"$report/native-inputs.txt"
    run_case daemon-codex-bridge bash -c 'cd packages/daemon && go test -v -count=1 ./internal/codexbridge'
    run_case managed-native bash -c 'cd packages/claude-envoy && LEGION_TEST_CODEX="$1" bun run test:main tests/codex-native-relay-admission.test.ts tests/codex-native-relay-admission-restart.test.ts tests/codex-native-relay-recovery.test.ts tests/codex-delivery.test.ts' verify "$codex_bin"
    for scenario in \
      'pinned native pre-admission refusal retries the same native ID' \
      'pinned native queue capacity refusal retries the same managed ID' \
      'lost add reply does not resubmit the same ordinary handoff'; do
      grep -qF "(pass) managed Codex worker lifecycle boundary: $scenario" "$report/managed-native.log" || result=1
    done
    for scenario in TestBridgeRecordsRelayConsumptionBeforeForwardingTheInput TestBridgeSealsOnlyCurrentParentObservationInZeroFenceReceipt; do
      grep -qF -- "--- PASS: $scenario " "$report/daemon-codex-bridge.log" || result=1
    done
    ;;
  delayed-send)
    [[ -z ${ANTHROPIC_BASE_URL-} && -z ${SESSION_DELIVERY_MODEL_KEY_FILE-} ]]
    browser=$(cd packages/dispatch && bun -e 'console.log(require("@playwright/test").chromium.executablePath())')
    [[ -x "$browser" && -x "$LEGION_TEST_OMP" ]]
    # Keep the original card-take case body and assertions. Narrow only the list of cases.
    python3 - <<'W13_ONLY_DELAYED_CARD'
from pathlib import Path
path = Path('scripts/e2e/lib/live-conversation-send-order.ts')
source = path.read_text()
before = 'const cases: ((view: ConversationPage) => Promise<Report>)[] ='
assert source.count(before) == 1
start = source.index(before)
end = source.index('    for (const run of cases)', start)
selected = source[start:end]
assert '(view: ConversationPage) => cardTake(view, rig, runner)' in selected
path.write_text(source[:start] + before + ' [(view) => cardTake(view, rig, runner)];\n' + source[end:])
W13_ONLY_DELAYED_CARD
    temp=$(mktemp -d /work/tmp/w13-card.XXXXXXXX)
    run_path=$PATH
    if ! command -v socat >/dev/null || ! socat -h 2>&1 | grep -F 'ACCEPT-FD:' >/dev/null; then
      curl -fsSL --max-time 60 https://deb.debian.org/debian/pool/main/s/socat/socat_1.8.0.3-1+deb13u1_amd64.deb -o "$temp/socat.deb"
      curl -fsSL --max-time 60 https://deb.debian.org/debian/pool/main/t/tcp-wrappers/libwrap0_7.6.q-36_amd64.deb -o "$temp/libwrap.deb"
      dpkg-deb -x "$temp/socat.deb" "$temp/tools"
      dpkg-deb -x "$temp/libwrap.deb" "$temp/tools"
      mkdir "$temp/bin"
      printf '#!/bin/sh\nLD_LIBRARY_PATH="%s/tools/usr/lib/x86_64-linux-gnu" exec "%s/tools/usr/bin/socat" "$@"\n' \
        "$temp" "$temp" >"$temp/bin/socat"
      chmod 700 "$temp/bin/socat"
      run_path="$temp/bin:$run_path"
    fi
    printf '%s\n' synthetic-loopback-only >"$temp/model-key"
    bun /work/in/delayed-card-model.ts "$temp/model-url" >"$report/model.log" 2>&1 &
    model_pid=$!
    trap 'kill "$model_pid" 2>/dev/null || true; wait "$model_pid" 2>/dev/null || true' EXIT
    model_url=$(bun -e '
      const file = Bun.file(process.argv[1]);
      const deadline = Date.now() + 10000;
      while (!(await file.exists()) && Date.now() < deadline) await Bun.sleep(100);
      const url = new URL((await file.text()).trim());
      if (url.protocol !== "http:" || url.hostname !== "127.0.0.1" || !url.port) process.exit(1);
      console.log(url.origin);
    ' "$temp/model-url")
    run_case delayed-send env TMPDIR="$temp" PATH="$run_path" SESSION_DELIVERY_OMP="$LEGION_TEST_OMP" \
      ANTHROPIC_BASE_URL="$model_url" SESSION_DELIVERY_MODEL_KEY_FILE="$temp/model-key" \
      timeout --kill-after=20s 1800s bun scripts/e2e/live-conversation.ts --chromium "$browser" --send-order
    for evidence in "$temp"/live-conv.*/*send-order*.json "$temp"/live-conv.*/*send-order*.zip; do
      if [[ -f "$evidence" ]]; then cp "$evidence" "$report/"; fi
    done
    if (( result == 0 )); then
      reports=("$report"/*send-order*report.json)
      [[ ${#reports[@]} == 1 && -s ${reports[0]} ]]
      jq -e '(.cases | length) == 2 and (.failures | length) == 0' "${reports[0]}"
    fi
    ;;
  *) printf 'Unknown verification mode %s\n' "$mode" >&2; exit 64 ;;
esac
exit "$result"
