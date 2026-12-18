#!/usr/bin/env bash
# seq.sh <out.json>, then lines "side|spec|grep|project" on stdin: runs each case with run-case.mjs,
# one at a time (an empty project is run-case.mjs's default).
# A case whose page never finished opening the document (its log names the open's wait for the
# document's last paragraph) recorded no reading, so it runs again, at most three attempts; the
# failed attempts stay under $T/attempts. Any other failure is the case's result.
set -u
: "${T:?T is the run directory job-browser.sh makes}"
cd "$T" || exit 1
out=$1
n=0
mkdir -p attempts
[ -f "$out" ] || echo '[]' > "$out"
while IFS='|' read -r side spec grep project; do
  [ -z "$side" ] && continue
  n=$((n + 1))
  for attempt in 1 2 3; do
    echo "case $n attempt $attempt side=$side spec=$spec grep=$grep start=$(date -u +%FT%TZ)"
    rm -f case.json
    timeout 600 bun run-case.mjs case.json "$side" "$spec" "$grep" "$project" || echo "CASE ERROR $n"
    log=$(jq -r '.[0].log // empty' case.json 2> /dev/null)
    exit_code=$(jq -r '.[0].exit // 1' case.json 2> /dev/null)
    if [ "$exit_code" != 0 ] && [ -n "$log" ] && [ "$attempt" -lt 3 ] &&
      grep -q 'Expected substring: "Outside paragraph"' "logs/$log" &&
      grep -q 'openSpec\|withHeldSelection\|toContainText' "logs/$log"; then
      echo "case $n attempt $attempt: the document did not finish opening; running it again"
      mv case.json "attempts/$(basename "$out" .json)-case$n-attempt$attempt.json"
      continue
    fi
    break
  done
  [ -f case.json ] || echo '[]' > case.json
  # The output file is replaced only by a good merge, so a case.json a killed run left half written
  # loses that case alone, never the cases before it.
  if jq -s add "$out" case.json > "$out.next"; then mv "$out.next" "$out"; else echo "CASE MERGE FAILED $n"; fi
done
echo "seq done $(date -u +%FT%TZ)"
