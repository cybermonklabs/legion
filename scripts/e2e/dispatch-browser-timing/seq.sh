#!/usr/bin/env bash
# seq.sh <out.json>, then lines "side|spec|grep|extra" on stdin: runs each case with run-case.mjs,
# one at a time, and copies each run's test results under $T/results.
# A case whose page never finished opening the document (its log names the open's wait for the
# document's last paragraph) recorded no reading, so it runs again, at most three attempts; the
# failed attempts stay under $T/attempts. Any other failure is the case's result.
set -u
: "${T:?T is the run directory job-browser.sh makes}"
cd "$T" || exit 1
out=$1
n=0
mkdir -p attempts results
while IFS='|' read -r side spec grep extra; do
  [ -z "$side" ] && continue
  n=$((n + 1))
  for attempt in 1 2 3; do
    echo "case $n attempt $attempt side=$side spec=$spec grep=$grep start=$(date -u +%FT%TZ)"
    rm -f case.json
    # shellcheck disable=SC2086 # extra is a list of NAME=value words
    timeout 600 bun run-case.mjs case.json "$side" "$spec" "$grep" $extra || echo "CASE ERROR $n"
    dest="$T/results/$(date -u +%Y%m%dT%H%M%S)-$side-$(printf '%s' "$grep" | tr -c 'A-Za-z0-9' _)"
    mkdir -p "$dest" && cp -r src/packages/dispatch/e2e/test-results/. "$dest/" 2> /dev/null
    # Playwright keeps a second copy of each attached profile under attachments/.
    find "$dest" -path '*/attachments/*.cpuprofile' -delete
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
  saved=$([ -f "$out" ] && cat "$out" || echo '[]')
  jq -s '.[0] + .[1]' <(printf '%s' "$saved") case.json > "$out.next" && mv "$out.next" "$out"
done
echo "seq done $(date -u +%FT%TZ)"
