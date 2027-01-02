set -uo pipefail
scratch=$(mktemp -d) || exit 70
/work/bin/rt-npm-cache bun install --frozen-lockfile > "$scratch/install.log" 2>&1 || { tail -40 "$scratch/install.log"; exit 71; }
echo "$(date -u +%T) installed"
cd packages/dispatch || exit 71
bun run build:contracts > "$scratch/contracts.log" 2>&1 || { tail -40 "$scratch/contracts.log"; exit 72; }
bun run ui --scenario absence-unknown > "$scratch/ui.log" 2>&1 &
ui=$!
status=1
for try in $(seq 40); do
  if bun run ui:shot /agents --expect "Envoy can't tell right now which agents are running." --expect "last seen 24m ago" --out "$scratch/shots" > "$scratch/shot.log" 2>&1; then status=0; break; fi
  kill -0 "$ui" 2>/dev/null || break
  sleep 5
done
echo "$(date -u +%T) shot exit $status after $try tries"
cat "$scratch/shot.log"; tail -20 "$scratch/ui.log"
kill "$ui" 2>/dev/null
ls -la "$scratch/shots"
tar -C "$scratch/shots" -cf - . | base64 -w 2000 | sed 's/^/CAPTURE:/'
exit "$status"
