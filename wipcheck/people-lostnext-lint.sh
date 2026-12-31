#!/usr/bin/env bash
# people-lostnext-lint.sh: which files Biome's errors are in, and what it says of the files of this change
unset AGENT CLAUDECODE; bun install --frozen-lockfile >/tmp/i.log 2>&1; echo "LINT_install_EXIT $?"
for p in contracts envoy-client; do
  (cd packages/$p; bun run lint --diagnostic-level=error --max-diagnostics=500 >/tmp/$p.log 2>&1; echo "LINT_${p}_EXIT $?"; grep -aE '^[^ ].*(lint/|format|assist/|organizeImports) ' /tmp/$p.log | cut -c1-200 | sort | uniq -c; tail -4 /tmp/$p.log)
done
(cd packages/contracts && bunx biome check --diagnostic-level=error src/dispatch-tools/dispatch_whoami.ts schemas/dispatch-openapi-v2/components/schemas/MeV2.json schemas/dispatch-openapi-v2/paths/%2Fapi%2Fv2%2Fme.json schemas/dispatch-openapi/components/schemas/WhoamiAgent.json schemas/dispatch-openapi/paths/%2Fapi%2Fv1%2Fwhoami.json; echo "LINT_mine_contracts_EXIT $?")
(cd packages/envoy-client && bunx biome check --diagnostic-level=error src/dispatch-commands/session.ts src/__tests__/dispatch-execute.test.ts; echo "LINT_mine_client_EXIT $?")
echo NEXT_LINT_EXIT 0
