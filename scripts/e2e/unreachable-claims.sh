#!/usr/bin/env bash
# Real unreachable-claim proofs on the daemon's rig. Each hosted entrypoint selects one part of
# this dispatcher; no part uses a model credential. See docs/unreachable-claims.md.
set -euo pipefail
root=$(cd "$(dirname "$0")/../.." && pwd)
part=main
while [ "$#" -gt 0 ]; do
  case "$1" in
    --part) [ "$#" -ge 2 ] || { echo '--part requires a name' >&2; exit 2; }; part=$2; shift 2 ;;
    *) echo "unknown argument: $1" >&2; exit 2 ;;
  esac
done
MODEL=standin
export MODEL
export LEGION_E2E_REPO_ROOT=$root
# shellcheck source-path=SCRIPTDIR source=lib/live-rig.sh
. "$root/scripts/e2e/lib/live-rig.sh"
# shellcheck source-path=SCRIPTDIR source=lib/merge-base.sh
. "$root/scripts/e2e/lib/merge-base.sh"

case "$part" in
  main) test_name=TestW5UnreachableClaimsLive; bound=330m ;;
  list-silence) test_name=TestW5SessionListSilenceLive; bound=330m ;;
  controller-job) test_name=TestW5ControllerBackgroundJobLive; bound=160m ;;
  controller-launcher) test_name=TestW5ControllerLauncherLive; bound=160m ;;
  rig-teardown) test_name=TestW5RigEndsARolesProcessesWithIt; bound=30m ;;
  base) test_name=TestW5UnreachableClaimsLive; bound=70m ;;
  claude-smoke) test_name=TestW5ClaudeNativeFixtureLive; bound=10m ;;
  claude|claude-control) test_name=TestW5ClaudeOpenTurnLive; bound=45m ;;
  identity-control) test_name=TestW5RigEndsARolesProcessesWithIt/registered-activity-identities; bound=30m ;;
  rollback) test_name=''; bound=70m ;;
  *) echo "unknown part: $part" >&2; exit 2 ;;
esac
export LIVE_RIG_TEST_TIMEOUT=$bound
if [[ $part == claude* ]] && [ -z "${LEGION_TEST_CLAUDE:-}" ]; then
  for program in npm jq; do
    command -v "$program" >/dev/null || { echo "$program is required for the locked native Claude Code install" >&2; exit 2; }
  done
fi
case "$part" in
  base|claude-control|identity-control|rollback) ;;
  *) live_rig_proof "unreachable claims ($part)" "unreachable-claims-$part" "^$test_name\$" "${UNREACHABLE_CLAIMS_EVIDENCE_DIR:-}" pass "$MODEL"; exit ;;
esac

control_evidence=${UNREACHABLE_CLAIMS_EVIDENCE_DIR:-$(mktemp -d "${TMPDIR:?}/unreachable-claims-$part-evidence.XXXXXXXX")}
mkdir -p "$control_evidence"
control_work=$(mktemp -d "${TMPDIR:?}/unreachable-claims-$part.XXXXXXXX")
control_head=$(git -C "$root" rev-parse HEAD)
printf '%s\n' "$control_head" >"$control_evidence/head.sha"
control_cleanup() { rm -rf -- "$control_work"; }
trap control_cleanup EXIT

# The compare call is anonymous and runs exactly once. Its saved answer is the authority even
# where the source checkout is shallow; the base is fetched only into the run's own repository.
resolve_base() {
  local status base
  status=$(curl -q --noproxy '*' --connect-timeout 10 --max-time 60 -sS \
    -H 'Accept: application/vnd.github+json' -o "$control_evidence/compare.json" -w '%{http_code}' \
    "https://api.github.com/repos/cybermonklabs/legion/compare/main...$control_head") || {
      echo 'VOID: the anonymous public-base compare failed' >&2; return 2;
    }
  printf '%s\n' "$status" >"$control_evidence/compare-status.txt"
  base=$(merge_base_sha "$status" "$control_evidence/compare.json") || {
    echo 'VOID: the anonymous public-base compare gave no validated merge base' >&2; return 2;
  }
  [ "$base" != "$control_head" ] || { echo 'VOID: the public base equals the checkout head' >&2; return 2; }
  printf '%s\n' "$base" >"$control_evidence/base.sha"
  control_base=$base
}

if [ "$part" = rollback ]; then
  resolve_base
  export ROLLBACK_NOTICES_EVIDENCE_DIR=$control_evidence
  bash "$root/scripts/e2e/rollback-notices.sh" --base-commit "$control_base"
  exit
fi

if [ "$part" = base ]; then
  resolve_base
  tree=$control_work/base
  git init -q "$tree"
  git -C "$tree" -c credential.helper= -c core.askPass= -c maintenance.auto=false -c gc.auto=0 \
    fetch --depth=1 https://github.com/cybermonklabs/legion.git "$control_base" >"$control_evidence/base-fetch.log" 2>&1 || {
      echo 'VOID: could not fetch the validated public base' >&2; exit 2;
    }
  git -C "$tree" checkout -q --detach FETCH_HEAD
  rig_files=(
    packages/daemon/internal/testenvoy
    packages/daemon/internal/daemon/localruntime_live_test.go
    packages/daemon/internal/daemon/rig_live_test.go
    packages/daemon/internal/daemon/rig_nats_live_test.go
    packages/daemon/internal/daemon/rig_runtime_live_test.go
    packages/daemon/internal/daemon/rig_model_test.go
    packages/daemon/internal/daemon/rig_notices_test.go
    packages/daemon/internal/daemon/w5_rig_live_test.go
    packages/daemon/internal/daemon/w5_unreachable_live_test.go
    packages/daemon/internal/daemon/w5_twelfth_refusal_test.go
    packages/daemon/internal/daemon/w5_stamp_test.go
  )
  printf '%s\n' "${rig_files[@]}" >"$control_evidence/rig-overlay.txt"
  for file in "${rig_files[@]}"; do
    rm -rf -- "${tree:?}/$file"
    mkdir -p "$(dirname "$tree/$file")"
    cp -R -- "$root/$file" "$tree/$file"
  done
  # The head-only adapter must not give the base an InPlaceRelauncher implementation.
  rm -f -- "$tree/packages/daemon/internal/daemon/w5_inplace_live_test.go"
else
  tree=$control_work/head
  git -c credential.helper= -c core.askPass= clone --depth=1 --no-local --no-checkout "$root" "$tree" \
    >"$control_evidence/clone.log" 2>&1 || { echo 'VOID: the independent exact-head clone failed' >&2; exit 2; }
  git -C "$tree" checkout -q --detach "$control_head"
  [ "$(git -C "$tree" rev-parse HEAD)" = "$control_head" ] || { echo 'VOID: clone head differs' >&2; exit 2; }
fi

if [ "$part" = claude-control ]; then
  cat >"$control_work/mutate.go" <<'GO'
package main
import (
 "bytes"
 "fmt"
 "go/ast"
 "go/format"
 "go/parser"
 "go/token"
 "os"
)
func text(f *token.FileSet, n ast.Node) string { var b bytes.Buffer; if err := format.Node(&b, f, n); err != nil { panic(err) }; return b.String() }
func main() {
 path := os.Args[len(os.Args)-1]
 data, err := os.ReadFile(path); if err != nil { panic(err) }
 fs := token.NewFileSet(); file, err := parser.ParseFile(fs, path, data, 0); if err != nil { panic(err) }
 var matches []*ast.BinaryExpr
 for _, decl := range file.Decls {
  fn, ok := decl.(*ast.FuncDecl); if !ok || fn.Name.Name != "openTurnGuardRefusal" { continue }
  ast.Inspect(fn.Body, func(n ast.Node) bool {
   cmp, ok := n.(*ast.BinaryExpr); if ok && cmp.Op == token.EQL && text(fs, cmp.X) == "runtime.Of(backend)" && text(fs, cmp.Y) == "runtime.BackendClaude" { matches = append(matches, cmp) }
   return true
  })
 }
 if len(matches) != 1 { panic(fmt.Sprintf("want exactly one AST backend comparison; found %d", len(matches))) }
 site := matches[0]; start, end := fs.Position(site.Pos()), fs.Position(site.End())
 fmt.Printf("%s:%d:%d offsets %d..%d: %s\n", path, start.Line, start.Column, start.Offset, end.Offset, data[start.Offset:end.Offset])
 changed := append(append(append([]byte{}, data[:start.Offset]...), []byte("(false && "+string(data[start.Offset:end.Offset])+")")...), data[end.Offset:]...)
 if err := os.WriteFile(path, changed, 0600); err != nil { panic(err) }
}
GO
  (cd "$control_work" && GOWORK=off go run ./mutate.go "$tree/packages/daemon/internal/supervise/reach.go") \
    >"$control_evidence/mutation-site.txt" 2>&1 || { echo 'VOID: AST control mutation failed' >&2; exit 2; }
  export W5_CLAUDE_CONTROL=1
fi

if [ "$part" = identity-control ]; then
  cat >"$control_work/identity.ts" <<'TS'
import { readFileSync, writeFileSync } from "node:fs";
const path = process.argv.at(-1) ?? "";
let source = readFileSync(path, "utf8");
const legionApiTypes = /import type \{[^}]*\} from "@legion\/contracts\/legion-api";/g;
const imports = source.match(legionApiTypes) ?? [];
if (imports.length !== 1) throw new Error(`expected one type import from @legion/contracts/legion-api, found ${imports.length}`);
console.log(`${path}: ${JSON.stringify(imports[0])}`);
source = source.replace(imports[0], `import { roleToken } from "@legion/contracts";\n${imports[0]}`);
const token = "claim.claimToken";
const tokens = source.split(token).length - 1;
if (tokens !== 1) throw new Error(`expected one ${token} site, found ${tokens}`);
console.log(`${path}: ${token}`);
source = source.replace(token, "roleToken(project, (claim as ClaimCapability).issue, (claim as ClaimCapability).role)");
writeFileSync(path, source);
TS
  bun "$control_work/identity.ts" "$tree/packages/pi-shared/src/session-activity.ts" >"$control_evidence/mutation-sites.txt" 2>&1 || {
    echo 'VOID: identity spelling control mutation failed' >&2; exit 2;
  }
fi
if [ "$part" != base ]; then
  git -C "$tree" diff --binary >"$control_evidence/control.diff"
  sha256sum "$control_evidence/control.diff" >"$control_evidence/control.diff.sha256"
fi
(cd "$tree" && bun install --frozen-lockfile) >"$control_evidence/install.log" 2>&1 || {
  echo 'VOID: the control clone dependencies could not be installed' >&2; exit 2;
}

status=0
(
  root=$tree
  export LEGION_E2E_REPO_ROOT=$tree
  if [ "$part" = base ]; then
    export W5_BASE_RUN=1
    pattern='^TestW5UnreachableClaimsLive$/^(setup-every-claim-in-the-state-the-check-names|first-block)$'
    expect=fail
  elif [ "$part" = identity-control ]; then
    pattern='^TestW5RigEndsARolesProcessesWithIt$/^registered-activity-identities$'
    expect=fail
  else
    pattern="^$test_name\$"
    expect=pass
  fi
  live_rig_proof "unreachable claims ($part)" "unreachable-claims-$part" "$pattern" "$control_evidence" "$expect" "$MODEL"
) || status=$?
[ "$status" -eq 0 ] || { echo 'VOID: control build, setup, proof or cleanup failed; inspect the step evidence' >&2; exit 2; }
case "$part" in
  base)
    grep -q '^ok setup-every-claim-in-the-state-the-check-names ' "$control_evidence/proof.log" || { echo 'VOID: base setup did not pass' >&2; exit 2; }
    grep -Eq '^FAIL first-block at unreachable-mark \(' "$control_evidence/proof.log" || { echo 'FAIL: base did not fail at the mark assertion' >&2; exit 1; }
    grep -Eq 'claim working with no mark \(no mark\).*0 notices name it.*fresh_session refuses it CLAIM_IN_A_TURN.*finished undelivered at' "$control_evidence/proof.log" || { echo 'FAIL: base comparison lacks its required observed outcomes' >&2; exit 1; }
    ;;
  identity-control)
    grep -q 'W5_IDENTITY_REQUEST_REACHED_DAEMON' "$control_evidence/proof.log" || { echo 'VOID: identity reporter never reached the daemon' >&2; exit 2; }
    grep -q 'W5_IDENTITY_CONTROL_AUTH_REFUSAL' "$control_evidence/proof.log" || { echo 'FAIL: role-derived identity was not refused at authentication/storage' >&2; exit 1; }
    ;;
  claude-control)
    grep -q 'W5_CLAUDE_CONTROL_RESUMED_NATIVE_REQUEST' "$control_evidence/proof.log" || { echo 'FAIL: changed guard did not resume native Claude through a fresh model request' >&2; exit 1; }
    ;;
esac
printf 'unreachable claims %s control: PASS (head: %s; evidence: %s)\n' "$part" "$control_head" "$control_evidence"
