#!/usr/bin/env bash
set -uo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
script=$here/dispatch-priorities-both-forms.sh

tmp=$(mktemp -d "${TMPDIR:-/tmp}/dispatch-priorities-both-forms-test.XXXXXX")
cleanup() { rm -rf -- "$tmp"; }
trap cleanup EXIT

fails=0
# shellcheck disable=SC2059 # $1 is the caller's printf format string, filled by the rest of $@
fail() { printf 'FAIL: '; printf "$@"; printf '\n'; fails=$((fails + 1)); }
pass() { printf 'PASS: %s\n' "$1"; }

commit=0123456789abcdef0123456789abcdef01234567
other_commit=fedcba9876543210fedcba9876543210fedcba98
run=0f1e2d3c4b5a6978-generic
other_run=8796a5b4c3d2e1f0-generic
machine=c4d-standard-16

request_line() {
  local agent=$1 elapsed=$2 commit_field=${3-commit=$commit}
  printf 'time=2026-12-07T10:00:00.000Z level=INFO msg="dispatch: request" method=GET route=/api/v1/priorities path=/api/v1/priorities caller_kind=agent caller="" host=127.0.0.1:40123 address=127.0.0.1 peer=127.0.0.1 user_agent=%s status=200 elapsed_ms=%s bytes=48211 db_ms=%s db_calls=2 db_wait_ms=0 roster_wait_ms=0 github_calls=0%s credential=shared-token\n' \
    "$agent" "$elapsed" "$((elapsed / 2))" "${commit_field:+ $commit_field}"
}

write_log() {
  local file=$1 full=${2:-200} i
  {
    echo 'time=2026-12-07T09:59:58.000Z level=INFO msg="dispatch: listening" addr=127.0.0.1:40123'
    printf 'time=2026-12-07T09:59:59.000Z level=INFO msg="dispatch: request" method=GET route=/healthz path=/healthz caller_kind=anonymous caller="" host=127.0.0.1:40123 address=127.0.0.1 peer=127.0.0.1 user_agent=curl/8.5.0 status=200 elapsed_ms=0 bytes=120 db_ms=0 db_calls=1 db_wait_ms=0 roster_wait_ms=0 github_calls=0 commit=%s\n' "$commit"
    for ((i = 0; i < 10; i++)); do request_line "c-both-forms/$run/warm" 9000; done
    for ((i = full; i >= 1; i--)); do request_line "c-both-forms/$run/full" $((2 * i)); done
    for ((i = 0; i < 10; i++)); do request_line "c-both-forms/$run/warm" 9000; done
    for ((i = 1; i <= 200; i++)); do request_line "c-both-forms/$run/summary" $((1000 + i)); done
    for ((i = 0; i < 5; i++)); do request_line "c-both-forms/$other_run/full" 7000; done
  } >"$file"
}

reconcile='with batch(key, version, done, total) as ( select * from unnest($1::text[], $2::int[], $3::int[], $4::int[]) ) update issues i set tasks_done = batch.done'
printf '%s\t%s\t%s\t%s\n' \
  200 1500.000 0.000 'select jsonb_build_object($1::text, m.priority_id) from priority_members m where m.priority_id = any($1)' \
  200 100.000 20.000 'select n.id, n.attributes from priority_nodes n where n.kind = $1 and n.state = $2' \
  232 2400.000 0.000 "$reconcile" \
  37 50.000 0.000 'update server_processes set heartbeat_at = now() where instance = $1::uuid' >"$tmp/statements.tsv"
printf '%s\t%s\t%s\t%s\n' \
  232 2400.000 0.000 "$reconcile" \
  37 50.000 0.000 'update server_processes set heartbeat_at = now() where instance = $1::uuid' >"$tmp/background.tsv"

out=''
err=''
code=0
run_script() {
  out=$(bash "$script" "$@" 2>"$tmp/err")
  code=$?
  err=$(cat "$tmp/err")
}

has() { grep -Fxq -- "$2" <<<"$1"; }
holds() { grep -Fq -- "$2" <<<"$1"; }

write_log "$tmp/server.log"


run_script --reading full generic "$run" "$commit" "$machine" "$tmp/server.log" "$tmp/statements.tsv"
want="c-both-forms: reading: form=full plan=generic p50=200 p90=360 db=8.10 machine=c4d-standard-16 run=$run commit=$commit"
beside="c-both-forms: beside: form=full plan=generic calls=232 mean_ms=10.345 plan_ms=0.000 query=$reconcile"
if [ "$code" -eq 0 ] && has "$out" "$want" && [ "$(grep -c '^c-both-forms: statement: form=full plan=generic calls=200 ' <<<"$out")" = 2 ] &&
  has "$out" "$beside" && [ "$(grep -c '^c-both-forms: beside:' <<<"$out")" = 1 ] && ! holds "$out" server_processes; then
  pass "the full form's reading takes its 200 reads, no warm read and no other run, at ranks 100 and 180, counts the statements called once a read, and prints the one called 232 times as beside them"
else
  fail 'the full form'"'"'s reading: exit %s, want 0 and the line %s with two statement lines, the one beside line %s and no heartbeat; got:\n%s\n%s' "$code" "$want" "$beside" "$out" "$err"
fi

run_script --reading summary generic "$run" "$commit" "$machine" "$tmp/server.log" "$tmp/statements.tsv"
want="c-both-forms: reading: form=summary plan=generic p50=1100 p90=1180 db=8.10 machine=c4d-standard-16 run=$run commit=$commit"
if [ "$code" -eq 0 ] && has "$out" "$want"; then
  pass "the summary's reading of the same log takes the summary's 200 reads"
else
  fail 'the summary'"'"'s reading: exit %s, want 0 and %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

write_log "$tmp/short.log" 199
run_script --reading full custom "$run" "$commit" "$machine" "$tmp/short.log" "$tmp/statements.tsv"
want="FAIL reading form=full plan=custom: the server's request lines hold 199 reads of user_agent=c-both-forms/$run/full, want 200"
if [ "$code" -eq 1 ] && has "$err" "$want" && ! holds "$out" 'c-both-forms: reading:'; then
  pass "a log of 199 reads fails, naming the form, the plan and the count"
else
  fail 'a log of 199 reads: exit %s, want 1 and %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

cp "$tmp/server.log" "$tmp/other-commit.log"
request_line "c-both-forms/$run/warm" 12 "commit=$other_commit" >>"$tmp/other-commit.log"
run_script --reading full generic "$run" "$commit" "$machine" "$tmp/other-commit.log" "$tmp/statements.tsv"
line=$(request_line "c-both-forms/$run/warm" 12 "commit=$other_commit")
want="FAIL reading form=full plan=generic: a request line carries commit=$other_commit, where this run's build is stamped commit=$commit: $line"
if [ "$code" -eq 1 ] && has "$err" "$want"; then
  pass "a request line of another commit fails, naming the commit and the line"
else
  fail 'a request line of another commit: exit %s, want 1 and %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

cp "$tmp/server.log" "$tmp/no-commit.log"
request_line "c-both-forms/$run/full" 12 '' >>"$tmp/no-commit.log"
run_script --reading full generic "$run" "$commit" "$machine" "$tmp/no-commit.log" "$tmp/statements.tsv"
line=$(request_line "c-both-forms/$run/full" 12 '')
want="FAIL reading form=full plan=generic: a request line carries no commit, where this run's build is stamped commit=$commit: $line"
if [ "$code" -eq 1 ] && has "$err" "$want"; then
  pass "a request line with no commit fails, naming the line"
else
  fail 'a request line with no commit: exit %s, want 1 and %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

cp "$tmp/server.log" "$tmp/unstamped.log"
request_line "c-both-forms/$run/summary" 12 'commit=""' >>"$tmp/unstamped.log"
run_script --reading summary generic "$run" "$commit" "$machine" "$tmp/unstamped.log" "$tmp/statements.tsv"
if [ "$code" -eq 1 ] && holds "$err" "a request line carries commit=\"\", where this run's build is stamped commit=$commit: "; then
  pass "a request line of an unstamped build fails, naming its empty commit"
else
  fail 'a request line of an unstamped build: exit %s, want 1 naming commit=""; got:\n%s\n%s' "$code" "$out" "$err"
fi

run_script --reading full generic "$run" "$commit" "$machine" "$tmp/server.log" "$tmp/background.tsv"
want="FAIL reading form=full plan=generic: pg_stat_statements holds no statement this database ran exactly 200 times while the form was read, so the database's time of a read is not read"
if [ "$code" -eq 1 ] && has "$err" "$want"; then
  pass "rows of pg_stat_statements with no statement called exactly once a read fail, though one is called 232 times"
else
  fail 'no statement called exactly once a read: exit %s, want 1 and %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi


metrics() {
  local file=$1
  shift
  {
    echo '# TYPE envoy_dispatch_db_pool_acquire_seconds histogram'
    echo 'envoy_dispatch_db_pool_acquire_seconds_count{pool="shared"} 4200'
    echo '# HELP envoy_dispatch_priorities_request_duration_seconds The server'"'"'s time for each priorities read.'
    echo '# TYPE envoy_dispatch_priorities_request_duration_seconds histogram'
    echo 'envoy_dispatch_priorities_request_duration_seconds_bucket{api="v1",form="full",code="2xx",le="0.3"} 210'
    printf '%s\n' "$@"
  } >"$file"
}
count() { printf 'envoy_dispatch_priorities_request_duration_seconds_count{api="%s",form="%s",code="%s"} %s\n' "$@"; }

metrics "$tmp/metrics-sent.txt" "$(count v1 full 2xx 210)" "$(count v1 summary 2xx 210)"
run_script --series generic "$tmp/metrics-sent.txt"
if [ "$code" -eq 0 ] && has "$out" 'c-both-forms: series: plan=generic api=v1 form=full code=2xx count=210' &&
  has "$out" 'c-both-forms: series: plan=generic api=v1 form=summary code=2xx count=210'; then
  pass "/metrics counting the 210 reads of each form passes, naming each count"
else
  fail '/metrics of the reads sent: exit %s, want 0 and a series line of 210 for each form; got:\n%s\n%s' "$code" "$out" "$err"
fi

metrics "$tmp/metrics-none.txt"
run_script --series generic "$tmp/metrics-none.txt"
want='FAIL series plan=generic: /metrics counts 0 reads of api=v1 form=summary code=2xx in envoy_dispatch_priorities_request_duration_seconds, want the 210 this plan sent'
if [ "$code" -eq 1 ] && has "$err" "$want" && [ "$(grep -c '^FAIL series plan=generic: /metrics counts 0 reads' <<<"$err")" = 2 ]; then
  pass "/metrics with no priorities series fails, naming each form's count of 0"
else
  fail '/metrics with no priorities series: exit %s, want 1 and two lines such as %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

metrics "$tmp/metrics-short.txt" "$(count v1 full 2xx 209)" "$(count v1 summary 2xx 210)"
run_script --series custom "$tmp/metrics-short.txt"
want='FAIL series plan=custom: /metrics counts 209 reads of api=v1 form=full code=2xx in envoy_dispatch_priorities_request_duration_seconds, want the 210 this plan sent'
if [ "$code" -eq 1 ] && has "$err" "$want" && [ "$(grep -c '^FAIL series' <<<"$err")" = 1 ]; then
  pass "/metrics counting 209 reads of the full form fails, naming that count alone"
else
  fail '/metrics counting 209 reads: exit %s, want 1 and the one line %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

metrics "$tmp/metrics-5xx.txt" "$(count v1 full 2xx 210)" "$(count v1 summary 2xx 210)" "$(count v1 summary 5xx 1)"
run_script --series generic "$tmp/metrics-5xx.txt"
want='FAIL series plan=generic: /metrics counts 1 reads of api=v1 form=summary code=5xx, which this plan sent none of'
if [ "$code" -eq 1 ] && has "$err" "$want"; then
  pass "/metrics counting a 5xx read fails, naming its api, form and code"
else
  fail '/metrics counting a 5xx: exit %s, want 1 and %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi


reading_line() {
  printf 'c-both-forms: reading: form=%s plan=%s p50=%s p90=%s db=4.20 machine=%s run=%s-%s commit=%s\n' \
    "$1" "$2" "$(($3 / 2))" "$3" "$4" "$5" "$2" "$6"
}

: >"$tmp/job-1.log"
for plan in generic custom; do
  for form in full summary; do
    bash "$script" --reading "$form" "$plan" "$run" "$commit" "$machine" "$tmp/server.log" "$tmp/statements.tsv" |
      sed 's/^/2026-12-07T10:05:00.000000000Z /' >>"$tmp/job-1.log"
  done
done
job_log() {
  local file=$1 kind=$2 job=$3 built=$4
  {
    echo '== seed'
    echo '   corpus: 17646 issues, 14 live priorities and 6 gone'
    [ -z "$5" ] || reading_line full generic "$5" "$kind" "$job" "$built"
    [ -z "$6" ] || reading_line summary generic "$6" "$kind" "$job" "$built"
    [ -z "$7" ] || reading_line full custom "$7" "$kind" "$job" "$built"
    [ -z "$8" ] || reading_line summary custom "$8" "$kind" "$job" "$built"
    echo 'dispatch priorities both forms e2e: PASS in 1234s'
  } >"$file"
}
job_log "$tmp/job-2.log" "$machine" 1111111111111111 "$commit" 199 200 199 150
job_log "$tmp/job-3.log" "$machine" 2222222222222222 "$commit" 100 120 100 120

run_script --read "$tmp/job-1.log" "$tmp/job-2.log" "$tmp/job-3.log"
if [ "$code" -eq 0 ] &&
  has "$out" "c-both-forms: verdict: form=full plan=generic p90s=360,199,100 median=199 machine=$machine: at most 200 ms" &&
  has "$out" "c-both-forms: verdict: form=summary plan=generic p90s=1180,200,120 median=200 machine=$machine: at most 200 ms" &&
  has "$out" "c-both-forms: verdict: form=full plan=custom p90s=360,199,100 median=199 machine=$machine: at most 200 ms" &&
  has "$out" "c-both-forms: verdict: form=summary plan=custom p90s=1180,150,120 median=150 machine=$machine: at most 200 ms" &&
  has "$out" "c-both-forms: PASS: three Jobs of commit $commit on $machine, each form under each plan at most 200 ms at the median of its p90s"; then
  pass "three logs on one machine kind pass on the median of the three p90s, the bound itself included"
else
  fail 'three passing logs: exit %s, want 0 and a verdict at most 200 ms for each form and plan; got:\n%s\n%s' "$code" "$out" "$err"
fi

job_log "$tmp/job-2-slow.log" "$machine" 1111111111111111 "$commit" 199 200 199 201
run_script --read "$tmp/job-1.log" "$tmp/job-2-slow.log" "$tmp/job-3.log"
want='c-both-forms: FAIL: form=summary plan=custom: the median of its three p90s is 201 ms, over 200 ms'
if [ "$code" -eq 1 ] && has "$err" "$want" && [ "$(grep -c '^c-both-forms: FAIL:' <<<"$err")" = 1 ] &&
  has "$out" "c-both-forms: verdict: form=summary plan=custom p90s=1180,201,120 median=201 machine=$machine: over 200 ms"; then
  pass "a median of 201 ms fails, naming form=summary plan=custom alone"
else
  fail 'a median over 200 ms: exit %s, want 1 and the one line %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

job_log "$tmp/job-3-other.log" c4d-standard-8 2222222222222222 "$commit" 100 120 100 120
run_script --read "$tmp/job-1.log" "$tmp/job-2.log" "$tmp/job-3-other.log"
want="c-both-forms: FAIL: form=full plan=generic: its readings ran on 2 machine kinds, want one: c4d-standard-16 in $tmp/job-1.log, $tmp/job-2.log; c4d-standard-8 in $tmp/job-3-other.log"
if [ "$code" -eq 1 ] && has "$err" "$want" && [ "$(grep -c 'its readings ran on 2 machine kinds' <<<"$err")" = 4 ]; then
  pass "a log of another machine kind fails, naming each form and plan and both kinds"
else
  fail 'two machine kinds: exit %s, want 1 and %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

job_log "$tmp/job-3-missing.log" "$machine" 2222222222222222 "$commit" 100 120 '' 120
run_script --read "$tmp/job-1.log" "$tmp/job-2.log" "$tmp/job-3-missing.log"
want="c-both-forms: FAIL: form=full plan=custom: 2 readings, want 3, one in each Job's log; none in $tmp/job-3-missing.log"
if [ "$code" -eq 1 ] && has "$err" "$want" && [ "$(grep -c '^c-both-forms: FAIL:' <<<"$err")" = 1 ]; then
  pass "a log with no reading of one form and plan fails, naming the form, the plan and the log"
else
  fail 'a missing reading: exit %s, want 1 and the one line %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

run_script --read "$tmp/job-2.log" "$tmp/job-2.log" "$tmp/job-2.log"
want="c-both-forms: FAIL: form=full plan=generic: 3 readings are of one run, 1111111111111111-generic, in $tmp/job-2.log, $tmp/job-2.log, $tmp/job-2.log, where each Job's run is its own"
if [ "$code" -eq 1 ] && has "$err" "$want" && [ "$(grep -c 'readings are of one run' <<<"$err")" = 4 ]; then
  pass "one Job's log given three times fails, naming each form and plan and the run"
else
  fail 'one log three times: exit %s, want 1 and four lines such as %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

job_log "$tmp/job-3-commit.log" "$machine" 2222222222222222 "$other_commit" 100 120 100 120
run_script --read "$tmp/job-1.log" "$tmp/job-2.log" "$tmp/job-3-commit.log"
want="c-both-forms: FAIL: the readings are of 2 commits, want one: $commit in $tmp/job-1.log, $tmp/job-2.log; $other_commit in $tmp/job-3-commit.log"
if [ "$code" -eq 1 ] && has "$err" "$want" && [ "$(grep -c '^c-both-forms: FAIL:' <<<"$err")" = 1 ]; then
  pass "logs of Jobs of two commits fail, naming both commits and their logs"
else
  fail 'two commits: exit %s, want 1 and the one line %s; got:\n%s\n%s' "$code" "$want" "$out" "$err"
fi

if [ "$fails" -gt 0 ]; then
  echo "dispatch-priorities-both-forms.test.sh: $fails case(s) failed"
  exit 1
fi
echo "dispatch-priorities-both-forms.test.sh: every case passed"
