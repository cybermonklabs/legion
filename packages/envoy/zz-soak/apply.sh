#!/bin/bash
# Plants the control leak in this snapshot on the build service only (run in packages/envoy).
set -euo pipefail
f=internal/dispatch/api/going/going_run_stream.go
cp zz-soak/leak.go.txt internal/dispatch/api/going/soak_control_leak.go
sed -i 's/^func (s \*Server) createGoingRun(w http.ResponseWriter, r \*http.Request) {$/&\n\tsoakControlKeep()/' "$f"
call=$(printf '\tsoakControlKeep()')
[ "$(grep -Fxc "$call" "$f")" = 1 ] || { echo "the leak was not planted"; exit 1; }
echo "planted the leak in $f"
