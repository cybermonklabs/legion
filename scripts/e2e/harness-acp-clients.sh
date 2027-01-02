#!/usr/bin/env bash
set -euo pipefail

usage() {
  cat >&2 <<'EOF'
usage: harness-acp-clients.sh --client NAME[,NAME...] --agent AGENT[,AGENT...] [--out DIR] [--keep] [--expect FILE]
                              [--definitions DIR] [--default-agent NAME]
       harness-acp-clients.sh --rescore --out DIR [--expect FILE]
  NAME:  nori, acp-tui, acpx (a file lib/acp-clients/NAME.sh)
  AGENT: legion, legion-split, sdk-example, omp, claude, broken
  --definitions DIR: the agent definitions the legion agents run (default: the agentdef test fixtures)
  --default-agent NAME: the definition DIR/NAME.md that a session with no agent runs (default: sol)
  --rescore: score every pair of DIR again from its evidence.json, and rebuild the matrix
EOF
  exit 2
}

KIT_LIB=$(cd "$(dirname "${BASH_SOURCE[0]}")/lib/acp-clients" && pwd -P)
repo=$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd -P)
clients=() agents=() out='' keep='' expect='' rescore=''
definitions=$repo/packages/daemon/internal/agentsession/agentdef/testdata/agents
KIT_DEFAULT_AGENT=sol
while [ $# -gt 0 ]; do
  case $1 in
    --client | --agent | --out | --expect | --definitions | --default-agent)
      [ $# -ge 2 ] || { echo "harness-acp-clients: $1 needs a value" >&2 && usage; } ;;&
    --client) IFS=, read -ra clients <<<"$2" && shift 2 ;;
    --agent) IFS=, read -ra agents <<<"$2" && shift 2 ;;
    --out) out=$2 && shift 2 ;;
    --expect) expect=$2 && shift 2 ;;
    --definitions) definitions=$2 && shift 2 ;;
    --default-agent) KIT_DEFAULT_AGENT=$2 && shift 2 ;;
    --keep) keep=1 && shift ;;
    --rescore) rescore=1 && shift ;;
    -h | --help) usage ;;
    *) echo "harness-acp-clients: unknown argument $1" >&2 && usage ;;
  esac
done
if [ -n "$rescore" ]; then
  [ ${#clients[@]} -eq 0 ] && [ ${#agents[@]} -eq 0 ] && [ -n "$out" ] && [ -d "$out" ] || usage
else
  [ ${#clients[@]} -gt 0 ] && [ ${#agents[@]} -gt 0 ] || usage
fi
for c in "${clients[@]}"; do
  [ -f "$KIT_LIB/$c.sh" ] || { echo "harness-acp-clients: no client $c (no $KIT_LIB/$c.sh)" >&2 && exit 2; }
done
legion_agents=''
for a in "${agents[@]}"; do
  case $a in
    sdk-example | omp | claude | broken) ;;
    legion | legion-split) legion_agents=1 ;;
    *) echo "harness-acp-clients: no agent $a" >&2 && exit 2 ;;
  esac
done
[ -z "$expect" ] || [ -f "$expect" ] || { echo "harness-acp-clients: no expect file $expect" >&2 && exit 2; }
KIT_DEFINITIONS=$(cd "$definitions" 2>/dev/null && pwd -P) ||
  { echo "harness-acp-clients: no definitions directory $definitions" >&2 && exit 2; }
[ -f "$KIT_DEFINITIONS/$KIT_DEFAULT_AGENT.md" ] ||
  { echo "harness-acp-clients: no definition $KIT_DEFAULT_AGENT.md in $KIT_DEFINITIONS" >&2 && exit 2; }
if [ -n "${ACP_KIT_CLIENT_DEFINITIONS:-}" ]; then
  ACP_KIT_CLIENT_DEFINITIONS=$(cd "$ACP_KIT_CLIENT_DEFINITIONS" 2>/dev/null && pwd -P) ||
    { echo "harness-acp-clients: no directory ACP_KIT_CLIENT_DEFINITIONS" >&2 && exit 2; }
  export ACP_KIT_CLIENT_DEFINITIONS
fi
for tool in tmux jq; do
  command -v "$tool" >/dev/null || { echo "harness-acp-clients: needs $tool on PATH" >&2 && exit 2; }
done

dropped=()
for name in $(compgen -e); do
  case $name in
    PI_SESSION_FILE | PI_SESSION_ID | PI_TOOL_CALL_ID | OMP_SESSION_* | ENVOY_* | DISPATCH_*) dropped+=("$name") ;;
  esac
done
[ ${#dropped[@]} -eq 0 ] || unset "${dropped[@]}"

cache=${XDG_CACHE_HOME:-$HOME/.cache}/legion-acp-clients
mkdir -p "$cache"
[ -n "$out" ] || out=$(mktemp -d)
mkdir -p "$out"
out=$(cd "$out" && pwd -P)
KIT_ACTOR=${ACP_KIT_ACTOR:-person:terminal-kit@example.com}
KIT_NONCE=$(od -An -N4 -tx1 /dev/urandom | tr -d ' \n')
[ ${#dropped[@]} -eq 0 ] || echo "the run dropped these variables of the caller's environment: ${dropped[*]}" >>"$out/notes.txt"

for lib in kit-agents kit-pane kit-records kit-quit kit-reopen kit-steps kit-legion-steps kit-recovery kit-evidence kit-matrix kit-pair; do
  # shellcheck source=/dev/null
  source "$KIT_LIB/$lib.sh"
done

kit_build() {
  mkdir -p "$out/bin" && go -C "$repo/packages/daemon" build -o "$out/bin/$1" "$2"
}

if [ -z "$rescore" ]; then
  if [ -z "${ACP_KIT_HARNESS_LEGION:-}" ]; then
    [ -x "$out/bin/legion-harness" ] || kit_build legion-harness ./cmd/legion-harness
    [ -x "$out/bin/legion-toolwrap" ] || kit_build legion-toolwrap ./cmd/legion-toolwrap
    ACP_KIT_HARNESS_LEGION=$out/bin/legion-harness
  fi
  [ -x "$ACP_KIT_HARNESS_LEGION" ] || { echo "harness-acp-clients: $ACP_KIT_HARNESS_LEGION is not executable" >&2 && exit 2; }
  if [ -n "$legion_agents" ] && [ -z "${ACP_KIT_MOCKMODEL:-}" ]; then
    [ -x "$out/bin/mockmodel" ] || kit_build mockmodel ./internal/agentsession/e2e/mockmodel
    ACP_KIT_MOCKMODEL=$out/bin/mockmodel
  fi
  export ACP_KIT_HARNESS_LEGION ACP_KIT_MOCKMODEL
fi

run_pair() {
  local client=$1 agent=$2 rc=0
  local pair=$out/$client-$agent
  [ ! -e "$pair" ] || { echo "harness-acp-clients: $pair already holds a run" >&2 && return 1; }
  mkdir -p "$pair"/{panes,steps,pids,client,work,agent-home}
  echo 'set-option -g history-limit 100000' >"$pair/tmux.conf"
  set +e
  (
    set -euo pipefail
    trap pair_cleanup EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM HUP
    # shellcheck source=/dev/null
    source "$KIT_LIB/$client.sh"
    pair_setup
    pair_steps
    pair_cleanup
    write_evidence
    kit_score "$pair/evidence.json" >"$pair/rows.json"
    report_live_input "$pair/rows.json"
    definition_gate
  )
  rc=$?
  set -e
  [ -n "$keep" ] || [ ! -d "$pair/client" ] || rm -rf -- "$pair/client"
  return $rc
}

if [ -n "$legion_agents" ] && [ -z "$rescore" ]; then
  # shellcheck source=lib/acp-clients/legion.sh
  source "$KIT_LIB/legion.sh"
  legion_up "$out" || { legion_down; exit 1; }
  trap 'legion_down' EXIT
fi

failed=()
for c in "${clients[@]}"; do
  for a in "${agents[@]}"; do
    echo "harness-acp-clients: $c with $a into $out/$c-$a" >&2
    set +e
    run_pair "$c" "$a"
    rc=$?
    set -e
    [ "$rc" -eq 0 ] || { [ "$rc" -ne 130 ] || exit 130; failed+=("$c-$a"); }
  done
done
[ -z "$rescore" ] || rescore_all || exit 1
publish_matrix

echo "harness-acp-clients: $(jq length "$out/matrix.json") rows in $out/matrix.json; ranking in $out/ranking.json" >&2
status=0
if [ ${#failed[@]} -gt 0 ]; then
  echo "harness-acp-clients: these pairs did not run to the end: ${failed[*]}" >&2
  status=1
fi
if [ -n "$expect" ]; then
  differences=$(expect_differences "$expect")
  if [ -n "$differences" ]; then
    echo "harness-acp-clients: the matrix differs from $expect:" >&2
    echo "$differences" >&2
    status=1
  fi
fi
exit $status
