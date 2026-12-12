#!/usr/bin/env bash
# Runs scripts/e2e/consumer-lag-judge.sh over each fixture of testdata/consumer-lag/: a jq program
# `<name>.jq` that prints the array of samples (samples.jq is their shared day of project ACME's
# samples), which this runner feeds the judge one a line as consumer-lag-sample.sh writes them,
# `<name>.expect`, `pass` or `fail`, and, where the fixture judges another window start, boot start
# or project, `<name>.from`, `<name>.started` or `<name>.project`. Each window is the 24 hours from
# its start. Each verdict must match, and each verdict line must be its fixture's own. Then it runs
# the sampler against a stand-in `legion`. It exits non-zero at the first fixture that does not
# hold, and when a fixture is missing or has no expected verdict line.
set -euo pipefail
here=$(cd "$(dirname "$0")" && pwd)
fixtures="$here/testdata/consumer-lag"

declare -A reason=(
  [pass]='PASS: 1440 distinct minutes'
  [uncounted-60]='PASS: 1380 distinct minutes'
  [uncounted-61]='FAIL: fewer than 1380 distinct minutes'
  [stopped-consumer]="FAIL: legion-go-ACME-github's oldest message is over 300 s old"
  [stall-with-timeout]="FAIL: legion-go-ACME-github's oldest message is over 300 s old"
  [missing-consumer]='FAIL: a sample lacks legion-go-ACME-github'
  [another-boot-started]='FAIL: a sample from another boot'
  [another-boot-boots]='FAIL: a sample from another boot'
  [acme-for-infra]='FAIL: a sample of another project: ACME'
  [names-of-another-project]='FAIL: a sample lacks legion-go-INFRA-dispatch'
  [duplicate-minutes]='FAIL: fewer than 1380 distinct minutes'
  [started-before]='FAIL: the boot started before --from'
  [empty]='UNKNOWN: no samples'
  [not-found-one]='FAIL: NATS did not find legion-go-ACME-github'
  [stream-not-found-one]='FAIL: NATS did not find legion-go-ACME-github'
  [not-found-near-miss]='PASS: 1439 distinct minutes'
  [not-found-last-60]='FAIL: NATS did not find legion-go-ACME-github'
  [no-sample-last-60]='FAIL: 60 minutes in a row with no counted sample, from 2026-01-01T23:00:00Z'
  [late-first-sample]='FAIL: 6 minutes in a row with no counted sample, from 2026-01-01T00:00:00Z'
  [gap-6]='FAIL: 6 minutes in a row with no counted sample, from 2026-01-01T11:40:00Z'
  [gap-5]='PASS: 1435 distinct minutes'
  [flat-github-hour]='FAIL: legion-go-ACME-github handled no message in hour 7 of the window, from 2026-01-01T07:00:00Z'
  [flat-github-straddling]='PASS: 1440 distinct minutes'
  [oldest-message-stream-not-found]='PASS: 1439 distinct minutes'
  [mid-hour-flat-0730]='FAIL: legion-go-ACME-github handled no message in hour 7 of the window, from 2026-01-01T07:30:00Z'
  [mid-hour-flat-0800]='PASS: 1440 distinct minutes'
)

count=0
for name in "${!reason[@]}"; do
  [ -f "$fixtures/$name.jq" ] && [ -f "$fixtures/$name.expect" ] || { echo "UNKNOWN: missing fixture $name" >&2; exit 1; }
  expected=$(cat "$fixtures/$name.expect")
  from=2026-01-01T00:00:00Z started=2026-01-01T00:00:00Z project=ACME
  [ ! -f "$fixtures/$name.from" ] || from=$(cat "$fixtures/$name.from")
  [ ! -f "$fixtures/$name.started" ] || started=$(cat "$fixtures/$name.started")
  [ ! -f "$fixtures/$name.project" ] || project=$(cat "$fixtures/$name.project")
  to=$(date -u -d "$from + 24 hours" +%Y-%m-%dT%H:%M:%S.%NZ)
  input=$(jq -n -c -L "$fixtures" -f "$fixtures/$name.jq" | jq -c '.[]')
  output=$(printf '%s' "$input" | bash "$here/consumer-lag-judge.sh" --project "$project" --from "$from" \
    --to "$to" --started "$started" 2>&1) && status=0 || status=$?
  case "$expected:$status" in
    pass:0 | fail:1) ;;
    *) echo "FAIL $name: expected $expected, exit $status: $output" >&2; exit 1 ;;
  esac
  test "$output" = "${reason[$name]}" || { echo "FAIL $name: wrong verdict line: $output" >&2; exit 1; }
  echo "PASS $name: $output"
  count=$((count + 1))
done
for program in "$fixtures"/*.jq; do
  name=$(basename "$program" .jq)
  test "$name" = samples || test -n "${reason[$name]+set}" || { echo "FAIL: fixture $name has no expected verdict line here" >&2; exit 1; }
done

# The window must be exactly 24 hours: the first 23 hours of samples, judged over those 23 hours,
# would pass with 1,380 minutes while the hour after them goes unjudged, and are refused.
output=$(jq -n -c -L "$fixtures" 'include "samples"; day | .[:1380] | .[]' |
  bash "$here/consumer-lag-judge.sh" --project ACME --from 2026-01-01T00:00:00Z --to 2026-01-01T23:00:00Z \
    --started 2026-01-01T00:00:00Z 2>&1) && status=0 || status=$?
test "$status:$output" = '2:FAIL: the window must be exactly 24 hours: --to is not --from + 24 h' || { echo "FAIL 23-hour window: exit $status: $output" >&2; exit 1; }
echo "PASS 23-hour window: $output"

# The sampler, against a stand-in `legion` that writes a diagnostic to stderr on every read, whose
# second read fails, whose third succeeds with a body naming no consumers and whose fourth succeeds
# with an empty body: it writes a sample the judge reads (the diagnostic left out), an unreadable one
# that keeps the failure's stderr, two that name why the body could not be read (not the
# diagnostic), then a sample again. The stand-in's boot starts now, and the judge reads the samples
# over the 24 hours from it, where the run rule must fail on the hours with no sample.
scratch=$(mktemp -d)
trap 'rm -rf "$scratch"' EXIT
export STANDIN_STARTED
STANDIN_STARTED=$(date -u +%Y-%m-%dT%H:%M:%S.%NZ)
cat >"$scratch/legion" <<'STANDIN'
#!/usr/bin/env bash
test "$1 $2" = "state --json" || { echo "stand-in: unexpected arguments $*" >&2; exit 2; }
n=$(($(cat "$(dirname "$0")/reads" 2>/dev/null || echo 0) + 1))
echo "$n" >"$(dirname "$0")/reads"
echo 'legion: the TLS handshake took 4s' >&2
test "$n" -ne 2 || { echo 'Get "http://127.0.0.1:1/legion/v1/state": connection refused' >&2; exit 1; }
test "$n" -ne 3 || { printf '%s\n' '{"daemon":{"project":"ACME","boots":3,"startedAt":"'"$STANDIN_STARTED"'"},"consumers":null}'; exit 0; }
test "$n" -ne 4 || exit 0
printf '%s\n' '{"daemon":{"project":"ACME","boots":3,"startedAt":"'"$STANDIN_STARTED"'"},"consumers":[{"name":"legion-go-ACME-dispatch","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false},{"name":"legion-go-ACME-github","waiting":2,"oldestAt":"2026-01-01T00:00:01Z","oldestAgeSeconds":4,"lastHandledAt":"2026-01-01T00:00:03Z","stalled":false},{"name":"legion-go-ACME-wake","waiting":0,"oldestAt":null,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false,"unavailable":"consumer info: timeout"}]}'
STANDIN
chmod +x "$scratch/legion"
LEGION="$scratch/legion" bash "$here/consumer-lag-sample.sh" --until "$(date -u -d '+6 seconds' +%Y-%m-%dT%H:%M:%SZ)" --every 1 --out "$scratch/samples.jsonl"
first=$(sed -n 1p "$scratch/samples.jsonl" | jq -c 'del(.at)')
want='{"project":"ACME","startedAt":"'"$STANDIN_STARTED"'","boots":3,"consumers":[{"name":"legion-go-ACME-dispatch","waiting":0,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false,"unavailable":null},{"name":"legion-go-ACME-github","waiting":2,"oldestAgeSeconds":4,"lastHandledAt":"2026-01-01T00:00:03Z","stalled":false,"unavailable":null},{"name":"legion-go-ACME-wake","waiting":0,"oldestAgeSeconds":null,"lastHandledAt":null,"stalled":false,"unavailable":"consumer info: timeout"}]}'
test "$first" = "$want" || { echo "FAIL sampler: first sample $first, want $want" >&2; exit 1; }
second=$(sed -n 2p "$scratch/samples.jsonl" | jq -r '.error')
case "$second" in *'connection refused'*) ;; *) echo "FAIL sampler: second sample's error is $second" >&2; exit 1 ;; esac
third=$(sed -n 3p "$scratch/samples.jsonl" | jq -r '.error')
case "$third" in
  'the state could not be read: '*null*) ;;
  *) echo "FAIL sampler: the third sample's error is $third, want why its body could not be read" >&2; exit 1 ;;
esac
fourth=$(sed -n 4p "$scratch/samples.jsonl" | jq -r '.error')
test "$fourth" = 'the state could not be read: empty body' || { echo "FAIL sampler: the fourth sample's error is $fourth, want the empty body named" >&2; exit 1; }
test "$(sed -n 5p "$scratch/samples.jsonl" | jq -r '.boots')" = 3 || { echo 'FAIL sampler: no fifth sample' >&2; exit 1; }
output=$(bash "$here/consumer-lag-judge.sh" --project ACME --from "$STANDIN_STARTED" --to "$(date -u -d "$STANDIN_STARTED + 24 hours" +%Y-%m-%dT%H:%M:%S.%NZ)" \
  --started "$STANDIN_STARTED" <"$scratch/samples.jsonl" 2>&1) && status=0 || status=$?
case "$status:$output" in
  '1:FAIL: 14'[0-9][0-9]' minutes in a row with no counted sample, from '*) ;;
  *) echo "FAIL sampler: the judge read its samples as: $output" >&2; exit 1 ;;
esac
echo "PASS sampler: $(wc -l <"$scratch/samples.jsonl") samples, the second unreadable, the third's body unreadable ($third), the fourth's empty ($fourth); the judge reads them: $output"

test "$count" -gt 0 || { echo 'UNKNOWN: no fixtures ran' >&2; exit 1; }
