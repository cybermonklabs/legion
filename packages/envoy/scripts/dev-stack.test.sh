#!/usr/bin/env bash
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
root=$(cd "$here/../../.." && pwd)
work=$(mktemp -d "${TMPDIR:-/tmp}/dev-stack-harness-test.XXXXXX")
trap 'rm -rf -- "$work"' EXIT
mkdir "$work/bin"
for program in broker dev-oidc-issuer dispatch listener agent-secrets agent-secrets-helper natsd natsprobe fixturebuckets; do
  ln -s /bin/true "$work/bin/$program"
done
if env -i PATH="$PATH" TMPDIR="$work" bash "$here/dev-stack.sh" --harness --binaries "$work/bin" \
  --database-url postgres://fixture@127.0.0.1:1/postgres >"$work/refusal" 2>&1; then
  echo 'FAIL: a stack without Legion binaries did not refuse' >&2
  exit 1
fi
grep -F 'legion-harness: missing' "$work/refusal"
grep -F 'legion-toolwrap: missing' "$work/refusal"
compgen -G "$work/dev-stack.*" >/dev/null && {
  echo 'FAIL: refused start created a stack directory' >&2
  exit 1
}

# This executable observes the actual argv/env boundary, without standing in for authentication.
cat >"$work/dispatch" <<'STUB'
#!/usr/bin/env bash
for name in DISPATCH_HARNESS_URL DISPATCH_HARNESS_TOKEN_FILE DISPATCH_HARNESS_READER_DSN_FILE DISPATCH_MCP_URL DISPATCH_URL ENVOY_URL; do
  if [[ -n "${!name:-}" ]]; then printf '%s=%s\n' "$name" "${!name}"; fi
done
STUB
chmod +x "$work/dispatch"
touch "$work/token" "$work/reader"
jq -n --arg t "$work/token" --arg r "$work/reader" '{DISPATCH_HARNESS_URL:"tcp://127.0.0.1:4401",DISPATCH_HARNESS_TOKEN_FILE:$t,DISPATCH_HARNESS_READER_DSN_FILE:$r,DISPATCH_MCP_URL:"http://127.0.0.1:4402/api/v2/mcp"}' >"$work/settings.json"
run_server() {
  env -i PATH="$PATH" TMPDIR="$work" HOME="$work" DATABASE_URL='postgres://fixture@127.0.0.1:1/postgres' \
    FAKE_ENVOY_PORT=4403 FAKE_GITHUB_PORT=4404 DISPATCH_E2E_PORT=4402 DISPATCH_E2E_SERVER_BIN="$work/dispatch" \
    DISPATCH_E2E_AGENT_SECRETS_URL="" \
    DISPATCH_URL=http://outside.invalid ENVOY_URL=http://outside.invalid DISPATCH_HARNESS_URL=tcp://outside.invalid:99 \
    "$@" bash "$root/packages/dispatch/e2e/run-server.sh"
}
run_server >"$work/no-harness"
if grep -E 'DISPATCH_(MCP|HARNESS)|outside\.invalid' "$work/no-harness"; then
  echo 'FAIL: without the option the server inherited a harness or outside address' >&2
  exit 1
fi
run_server DISPATCH_E2E_HARNESS_SETTINGS="$work/settings.json" >"$work/on"
grep -Fx 'DISPATCH_HARNESS_URL=tcp://127.0.0.1:4401' "$work/on"
grep -Fx "DISPATCH_HARNESS_TOKEN_FILE=$work/token" "$work/on"
grep -Fx "DISPATCH_HARNESS_READER_DSN_FILE=$work/reader" "$work/on"
grep -Fx 'DISPATCH_MCP_URL=http://127.0.0.1:4402/api/v2/mcp' "$work/on"
if grep -F 'outside.invalid' "$work/on"; then exit 1; fi
# The same reader must refuse a settings file with a nonlocal endpoint.
jq '.DISPATCH_HARNESS_URL = "tcp://192.0.2.1:4401"' "$work/settings.json" >"$work/foreign.json"
if run_server DISPATCH_E2E_HARNESS_SETTINGS="$work/foreign.json" >"$work/foreign" 2>&1; then
  echo 'FAIL: run-server admitted a foreign harness address' >&2
  exit 1
fi
grep -F 'browser Legion harness settings are not valid' "$work/foreign"
echo 'PASS: normal browser server isolates its environment; opted-in fixture passes only local harness settings'
