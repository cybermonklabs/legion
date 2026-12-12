#!/usr/bin/env bash
# Runs scripts/e2e/consumer-lag-judge.sh over each fixture of testdata/consumer-lag/: a jq program
# `<name>.jq` that prints the array of samples (samples.jq is their shared day of samples), which
# this runner feeds the judge one a line as consumer-lag-sample.sh writes them, `<name>.expect`,
# `pass` or `fail`, and, where the fixture names another boot start, `<name>.started`. Each verdict
# must match, and each verdict line must be its fixture's own. It exits non-zero at the first
# fixture that does not hold, and when a fixture is missing or has no expected verdict line here.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
fixtures="$here/testdata/consumer-lag"

declare -A reason=(
  [pass]='PASS: 1440 distinct minutes'
  [uncounted-60]='PASS: 1380 distinct minutes'
  [uncounted-61]='FAIL: fewer than 1380 distinct minutes'
  [stopped-consumer]="FAIL: legion-go-ACME-github's oldest message is over 300 s old"
  [missing-consumer]='FAIL: a sample lacks the github consumer'
  [another-boot]='FAIL: a sample from another boot'
  [duplicate-minutes]='FAIL: fewer than 1380 distinct minutes'
  [started-before]='FAIL: the boot started before --from'
  [empty]='UNKNOWN: no samples'
)

count=0
for name in "${!reason[@]}"; do
  [ -f "$fixtures/$name.jq" ] && [ -f "$fixtures/$name.expect" ] || { echo "UNKNOWN: missing fixture $name" >&2; exit 1; }
  expected=$(cat "$fixtures/$name.expect")
  started=2026-01-01T00:00:00Z
  [ ! -f "$fixtures/$name.started" ] || started=$(cat "$fixtures/$name.started")
  input=$(jq -n -c -L "$fixtures" -f "$fixtures/$name.jq" | jq -c '.[]')
  output=$(printf '%s' "$input" | bash "$here/consumer-lag-judge.sh" --from 2026-01-01T00:00:00Z --to 2026-01-02T00:00:00Z --started "$started" 2>&1) && status=0 || status=$?
  case "$expected:$status" in
    pass:0 | fail:1) ;;
    *) echo "FAIL $name: expected $expected, exit $status: $output" >&2; exit 1 ;;
  esac
  [ "$output" = "${reason[$name]}" ] || { echo "FAIL $name: wrong verdict line: $output" >&2; exit 1; }
  echo "PASS $name: $output"
  count=$((count + 1))
done
for program in "$fixtures"/*.jq; do
  name=$(basename "$program" .jq)
  [ "$name" = samples ] || [ -n "${reason[$name]+set}" ] || { echo "FAIL: fixture $name has no expected verdict line here" >&2; exit 1; }
done

# The consumers can be named: the passing day is refused when it names a fourth.
output=$(jq -n -c -L "$fixtures" 'include "samples"; day | .[]' |
  bash "$here/consumer-lag-judge.sh" --from 2026-01-01T00:00:00Z --to 2026-01-02T00:00:00Z --started 2026-01-01T00:00:00Z \
    --consumers legion-go-ACME-dispatch,legion-go-ACME-github,legion-go-ACME-wake,legion-go-ACME-other 2>&1) && status=0 || status=$?
[ "$status:$output" = '1:FAIL: a sample lacks legion-go-ACME-other' ] || { echo "FAIL named consumers: exit $status: $output" >&2; exit 1; }
echo "PASS named consumers: $output"

# The sampler: against a stand-in `legion` whose second read fails, it writes a sample the judge
# reads, then an unreadable one, then a sample again.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
cat >"$scratch/legion" <<'STANDIN'
#!/usr/bin/env bash
test "$1 $2" = "state --json" || { echo "stand-in: unexpected arguments $*" >&2; exit 2; }
n=$(($(cat "$(dirname "$0")/reads" 2>/dev/null || echo 0) + 1))
echo "$n" >"$(dirname "$0")/reads"
test "$n" -ne 2 || { echo 'Get "http://127.0.0.1:1/legion/v1/state": connection refused' >&2; exit 1; }
printf '%s\n' '{"daemon":{"project":"ACME","boots":3,"startedAt":"2026-01-01T00:00:00.123456789Z"},"consumers":[{"name":"legion-go-ACME-dispatch","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false},{"name":"legion-go-ACME-github","waiting":2,"oldestAt":"2026-01-01T00:00:01Z","oldestAgeSeconds":4,"lastHandledAt":null,"stalled":false},{"name":"legion-go-ACME-wake","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false,"unavailable":"consumer info: timeout"}]}'
STANDIN
chmod +x "$scratch/legion"
LEGION="$scratch/legion" bash "$here/consumer-lag-sample.sh" --until "$(date -u -d '+4 seconds' +%Y-%m-%dT%H:%M:%SZ)" --every 1 --out "$scratch/samples.jsonl"
first=$(sed -n 1p "$scratch/samples.jsonl" | jq -c 'del(.at)')
want='{"startedAt":"2026-01-01T00:00:00.123456789Z","boots":3,"consumers":[{"name":"legion-go-ACME-dispatch","waiting":0,"oldestAgeSeconds":null,"stalled":false,"unavailable":null},{"name":"legion-go-ACME-github","waiting":2,"oldestAgeSeconds":4,"stalled":false,"unavailable":null},{"name":"legion-go-ACME-wake","waiting":0,"oldestAgeSeconds":null,"stalled":false,"unavailable":"consumer info: timeout"}]}'
test "$first" = "$want" || { echo "FAIL sampler: first sample $first, want $want" >&2; exit 1; }
second=$(sed -n 2p "$scratch/samples.jsonl" | jq -r '.error')
case "$second" in *'connection refused'*) ;; *) echo "FAIL sampler: second sample's error is $second" >&2; exit 1 ;; esac
test "$(sed -n 3p "$scratch/samples.jsonl" | jq -r '.boots')" = 3 || { echo 'FAIL sampler: no third sample' >&2; exit 1; }
output=$(bash "$here/consumer-lag-judge.sh" --from 2026-01-01T00:00:00Z --to 2100-01-01T00:00:00Z --started 2026-01-01T00:00:00.123456789Z <"$scratch/samples.jsonl" 2>&1) && status=0 || status=$?
test "$status:$output" = '1:FAIL: fewer than 1380 distinct minutes' || { echo "FAIL sampler: the judge read its samples as: $output" >&2; exit 1; }
echo "PASS sampler: $(wc -l <"$scratch/samples.jsonl") samples, the second unreadable; the judge reads them: $output"

[ "$count" -gt 0 ] || { echo 'UNKNOWN: no fixtures ran' >&2; exit 1; }
