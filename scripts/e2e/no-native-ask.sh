#!/usr/bin/env bash
set -euo pipefail
umask 077

usage() { printf 'Usage: %s [pi|claude|codex]\n' "${0##*/}"; }
fail() { printf 'FAIL setup %s\n' "$*" >&2; exit 1; }
(($# <= 1)) || { usage >&2; exit 2; }
case ${1:-} in
  -h|--help) usage; exit 0 ;;
  ''|pi|claude|codex) runtime=${1:-} ;;
  *) usage >&2; exit 2 ;;
esac

if [[ -z "$runtime" || "$runtime" == codex ]]; then
  export NO_NATIVE_ASK_CODEX_DEADLINE_S=$((EPOCHSECONDS + 1650))
fi

root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/../.." && pwd -P)
: "${LEGION_TEST_PG_DSN:?Set LEGION_TEST_PG_DSN to an isolated loopback PostgreSQL server with pgvector}"
[[ -d "$root/scripts/node_modules" ]] || fail 'run bun install --frozen-lockfile first'
work=$(mktemp -d "${NO_NATIVE_ASK_OUT:-${TMPDIR:-/tmp}}/no-native-ask.XXXXXXXX")
mkdir -p "$work/logs" "$work/bin" "$work/cli" "$work/services-bin"
codex_tmp=''
agent_stack_pid=''
cleanup() {
  local status=$? stack_status=0
  if [[ -n "$agent_stack_pid" ]]; then
    kill -TERM "$agent_stack_pid" 2>/dev/null || true
    wait "$agent_stack_pid" || stack_status=$?
    if [[ "$stack_status" != 143 ]]; then
      printf 'FAIL stack-teardown exited %s\n' "$stack_status" >&2
      status=1
    fi
  fi
  if [[ -n "$codex_tmp" ]]; then
    rm -rf -- "$codex_tmp"
  fi
  if ((status != 0)) && [[ -r "$work/logs/stack.log" ]]; then cat "$work/logs/stack.log" >&2; fi
  printf 'Native ask evidence %s\n' "$work"
  exit "$status"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM

printf 'Native ask checkout %s\n' "$(git -C "$root" rev-parse HEAD)"

if [[ -z "$runtime" || "$runtime" == pi ]]; then
  [[ -x ${LEGION_TEST_OMP:-} ]] || fail 'LEGION_TEST_OMP must name the pinned executable'
  "$LEGION_TEST_OMP" --version
  tarball=$(bash "$root/scripts/e2e/lib/pack-plugin.sh" pi-envoy "$work/pack-pi" 2>"$work/logs/pack-pi.log") || {
    cat "$work/logs/pack-pi.log" >&2
    fail 'could not pack pi-envoy'
  }
  mkdir "$work/pi-envoy"
  tar xzf "$tarball" -C "$work/pi-envoy" --strip-components=1
fi

if [[ -z "$runtime" || "$runtime" == claude ]]; then
  claude_release=$(<"$root/.claude-code-pin")
  [[ "$claude_release" == 2.1.311 ]] || fail "expected Claude Code pin 2.1.311, got $claude_release"
  if [[ -z ${LEGION_TEST_CLAUDE:-} ]]; then
    mkdir "$work/claude"
    bun add --cwd "$work/claude" --exact --no-save "@anthropic-ai/claude-code@$claude_release" >"$work/logs/install-claude.log" 2>&1 || {
      cat "$work/logs/install-claude.log" >&2
      fail 'could not install Claude Code'
    }
    LEGION_TEST_CLAUDE="$work/claude/node_modules/.bin/claude"
  fi
  [[ $("$LEGION_TEST_CLAUDE" --version) == "$claude_release (Claude Code)" ]] || fail 'Claude Code version mismatch'
  export LEGION_TEST_CLAUDE
  (cd "$root/packages/daemon" && go build -o "$work/bin/legion" ./cmd/legion) >"$work/logs/build-legion.log" 2>&1 || {
    cat "$work/logs/build-legion.log" >&2
    fail 'could not build the Claude bridge'
  }
  bun "$root/packages/claude-envoy/scripts/build.ts" --out "$work/claude-envoy" >"$work/logs/build-claude-envoy.log" 2>&1 || {
    cat "$work/logs/build-claude-envoy.log" >&2
    fail 'could not build claude-envoy'
  }
fi

if [[ -z "$runtime" || "$runtime" == codex ]]; then
  # shellcheck source=../../packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh
  . "$root/packages/dispatch/e2e/acceptance/outside-agent-codex-install.sh"
  # shellcheck source=lib/codex-host.sh
  . "$root/scripts/e2e/lib/codex-host.sh"
  read -r codex_version _ <"$root/.codex-pin"
  [[ "$codex_version" == "$codex_release" ]] || fail 'Codex pin does not match the installed release'
  codex_install_pinned "$work/codex" "$work/logs" fail "$PATH" "$work/npm-home"
  export LEGION_TEST_CODEX="$codex_bin"
  codex_build_market "$root"
  : "${PROOF_JOB_NAME:?Run the Codex cases on the build service}"
  mkdir -p /work/tmp "$work/proot"
  codex_tmp=$(mktemp -d /work/tmp/na.XXXXXX)
  export NO_NATIVE_ASK_CODEX_TMP="$codex_tmp"
  extract_codex_package() {
    local path=$1 digest=$2 archive="$codex_tmp/${1##*/}"
    curl -fsSL "https://deb.debian.org/debian/pool/main/$path" -o "$archive"
    printf '%s  %s\n' "$digest" "$archive" | sha256sum --check --status
    dpkg-deb -x "$archive" "$work/proot"
  }
  extract_codex_package p/proot/proot_5.1.0-1.3_amd64.deb ba51946d76c0a681c034b93266d870db7e21b0d3230a4d2dea3bffb556271aeb
  extract_codex_package t/talloc/libtalloc2_2.3.1-2+b1_amd64.deb 9a870146bfb43e8104a8fe4b2e395c65c8ca2fe30bc617e3a2ec51968b2255da
fi

bash "$root/packages/envoy-client/scripts/build-dispatch-cli.sh" "$work/cli" >/dev/null
printf '#!/bin/sh\nexec bun "%s/cli/dispatch.js" "$@"\n' "$work" >"$work/bin/dispatch"
chmod 700 "$work/bin/dispatch"
printf 'Building the local services\n'
(
  cd "$root/packages/envoy"
  go build -o "$work/services-bin/" \
    ./internal/testnats/cmd/natsd ./internal/testnats/cmd/fixturebuckets ./cmd/dev-oidc-issuer ./cmd/listener &&
    go build -tags testhooks -o "$work/services-bin/dispatch" ./cmd/dispatch
) >"$work/logs/build-services.log" 2>&1 || {
  cat "$work/logs/build-services.log" >&2
  fail 'could not build the local services'
}
SESSION_DELIVERY_EVIDENCE_DIR="$work/stack" \
  SESSION_DELIVERY_NATSD_BIN="$work/services-bin/natsd" \
  SESSION_DELIVERY_FIXTUREBUCKETS_BIN="$work/services-bin/fixturebuckets" \
  SESSION_DELIVERY_DISPATCH_BIN="$work/services-bin/dispatch" \
  SESSION_DELIVERY_OIDC_ISSUER_BIN="$work/services-bin/dev-oidc-issuer" \
  SESSION_DELIVERY_LISTENER_BIN="$work/services-bin/listener" \
  bash "$root/scripts/e2e/envoy-session-delivery.sh" --services-only >"$work/logs/stack.log" 2>&1 &
agent_stack_pid=$!
if [[ -z "$runtime" || "$runtime" == codex ]]; then
  bun "$root/scripts/e2e/lib/no-native-ask-codex-report.ts" "$work" "$agent_stack_pid" "$runtime"
else
  bun "$root/scripts/e2e/lib/no-native-ask.ts" "$work" "$agent_stack_pid" "$runtime"
fi
