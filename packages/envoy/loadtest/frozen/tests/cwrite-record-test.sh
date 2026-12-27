#!/usr/bin/env bash
# tests/cwrite-record-test.sh [tools dir]: what c-write's scripts of <tools dir> (default: this
# script's parent) put in the Job's log for its record, with the commands they call stubbed:
#   lists    the direct-call test's whole output, its lists included, whether it passes or fails;
#   hold     the held claim's two comments against the release: answered before it (the head), waiting
#            for the row's holder until it (the control), with the row let go before it (lost), and
#            with clients that get no answer (gone);
#   overlay  the route laid over the base, with the base commit it is absent from, in each script
#            that lays it; a base that holds the route already is refused and left as it is.
# Prints PASS or each FAIL; exits non-zero on any.
set -uo pipefail
here=$(cd "$(dirname "$0")" && pwd)
tools=$(cd "${1:-$(dirname "$here")}" && pwd)
jobs=$tools/inputs/step2-m9/write-lag/v13/count-jobs
T=$(mktemp -d)
P=T
fails=()
f() { fails+=("$*"); }
say() { echo "$P-$*"; }
fail() { echo "$P-FAILED $*"; exit 1; }
# part <script> <sed program>: the lines of the script the program prints, with /work at $W.
part() { sed -n "$2" "$jobs/$1" | sed "s|/work/|$W/|g"; }

# ---- lists
cat > "$T/go-test.out" << 'EOF'
=== RUN   TestNoSaveCallsAWritingFunctionOfTheCount
    time=2026-12-27T10:24:31.921Z level=INFO msg="dispatch: request" method=PATCH route=/api/v1/issues/{key} status=200
    backlink_direct_call_test.go:208: the functions that the head adds or changes over the base and that can write (2):
          issue_backlink_mark_issues(text[],text)
          issue_backlink_queue_take(text,integer)
        the relations that the head adds over the base (1):
          public.issue_backlink_marks
        a comment that names an issue: 74 statements, 68 of them planned by EXPLAIN; the functions outside pg_catalog they name: [artifact_version_text(uuid,integer)]
        a status move: 36 statements, 32 of them planned by EXPLAIN; the functions outside pg_catalog they name: []
--- PASS: TestNoSaveCallsAWritingFunctionOfTheCount (5.78s)
PASS
	DELETE /api/v1/artifacts/{id}
ok  	github.com/sjawhar/envoy/internal/dispatch/api	4.114s
EOF
for rc in 0 1; do
  W=$T/lists-$rc
  mkdir -p "$W/head/packages/envoy"
  (
    go() { cat "$T/go-test.out"; return "$rc"; }
    eval "$(part run-cwrite.sh '/^run_go() {/,/^}/p; /^DIRECT_CALL=/,/^say "DIRECT-CALL/p')"
  ) > "$W/log" 2>&1
  grep -qx "T-DIRECT-CALL head status=$rc" "$W/log" || f "lists: a test that exits $rc reads $(grep DIRECT-CALL "$W/log")"
  cmp -s "$T/go-test.out" "$W/direct-call.log" || f "lists: exit $rc: the test's output is not whole in its file"
  sed -n 's/^T-direct-call-why //p' "$W/log" | cmp -s "$T/go-test.out" - ||
    f "lists: exit $rc: the Job's log lacks $(grep -cvxFf <(sed -n 's/^T-direct-call-why //p' "$W/log") "$T/go-test.out") of the output's $(wc -l < "$T/go-test.out") lines"
done

# ---- hold
# hold <case> <the NOWAIT's status and holder at the release> <comments answered before it> <comments waiting> <the comments' status> <after_the_release_ms, a pattern>
hold() {
  W=$T/hold-$1
  mkdir -p "$W"
  (
    mode=$1
    q() {
      case $2 in
        *pg_blocking_pids*) if [ "$mode" = control ]; then echo 2; else echo 0; fi ;;
        *) echo definition ;;
      esac
    }
    post() { touch "$W/held" && echo 204; }
    psql() {
      cat > /dev/null
      [ -e "$W/held" ] || { echo holder=none && return; }
      printf '%s\n' holder=41/900 'ERROR:  55P03: could not obtain lock on row in relation "issue_backlink_counts"'
      return 3
    }
    curl() {
      case " $* " in
        *" DELETE "*) rm -f "$W/held" && printf 204 ;;
        *)
          [ "$mode" != gone ] || { printf '000 0.0' && return 7; }
          # A client gives up in the end, as curl's --max-time makes it.
          for _ in $(seq 60); do
            [ "$mode" != lost ] || rm -f "$W/held"
            [ "$mode" = control ] && [ -e "$W/held" ] || { printf '201 0.01' && return; }
            command sleep 0.05
          done
          printf '000 3.0'
          return 28
          ;;
      esac
    }
    eval "$(part run-cwrite.sh '/^utc_ms() {/p; /^row_is_locked() {/,/^}/p; /^held() {/,/^}/p')"
    held "$1" 1 db
  ) > "$W/log" 2>&1
  grep -q "^T-HOLD $1 nowait-before-the-comments status=3 holder=41/900 ERROR:  55P03" "$W/log" || f "hold: $1: no failed NOWAIT before the comments"
  grep -q "^T-HOLD $1 nowait-before-the-release $2" "$W/log" || f "hold: $1: no NOWAIT of $2 before the release"
  grep -qE "^T-HOLD $1 release status=204 .*released_at_ms=[0-9]+ answered_before_the_release=$3 of 2 waiting_for_the_holder=$4 of 2$" "$W/log" ||
    f "hold: $1: the release does not read $3 of 2 answered and $4 waiting: $(grep " release " "$W/log")"
  [ "$(grep -cE "^T-HOLD $1 comment SHAPE[EF]-2 status=$5 .*answered_at_ms=[0-9]+ after_the_release_ms=$6$" "$W/log")" = 2 ] ||
    f "hold: $1: the answers against the release read $(grep " comment " "$W/log" | paste -sd'|')"
}
hold head 'status=3 holder=41/900 ERROR:  55P03' 2 0 201 '-[0-9]+'
hold control 'status=3 holder=41/900 ERROR:  55P03' 0 2 201 '[0-9]+'
hold lost 'status=0 holder=none' 2 0 201 '-[0-9]+'
hold gone 'status=3 holder=41/900 ERROR:  55P03' 0 0 000 '-[0-9]+'

# ---- overlay
file='packages/envoy/internal/dispatch/api/route_api_v1_~test_node-visibility+post.go'
g() { /usr/bin/git -C "$W/base" -c user.name=t -c user.email=t "$@"; }
SEED_TREE=seed
checkout() { :; }
for s in run-cwrite.sh run-cwrite-fn.sh; do
  for holds in nothing the-route; do
    W=$T/overlay-$s-$holds
    mkdir -p "$W/head/${file%/*}" "$W/base/${file%/*}"
    echo "the head's" > "$W/head/$file"
    echo "the base's" > "$W/base/${file%/*}/routes.go"
    [ "$holds" = nothing ] || echo "the base's" > "$W/base/$file"
    g init -q && g add -A && g commit -qm base || f "overlay: $s: no base commit"
    BASE=$(g rev-parse HEAD)
    if (eval "$(part "$s" '/^checkout \/work\/seed /,/^say "BASE-OVERLAY/p')") > "$W/log" 2>&1; then rc=0; else rc=$?; fi
    if [ "$holds" = nothing ]; then
      cmp -s "$W/head/$file" "$W/base/$file" || f "overlay: $s: the head's route is not in the base's tree"
      grep -qxF "T-BASE-OVERLAY ${file##*/} sha256=$(sha256sum < "$W/head/$file" | cut -c1-64) absent_at=$BASE" "$W/log" ||
        f "overlay: $s: the record does not show the route absent at the base commit: $(cat "$W/log")"
    else
      [ "$rc" != 0 ] && [ "$(cat "$W/base/$file")" = "the base's" ] || f "overlay: $s: a base that holds the route is taken (exit $rc)"
    fi
  done
done

if [ "${#fails[@]}" = 0 ]; then
  echo "PASS cwrite-record-test: lists (a passing and a failing test), hold (head, control, lost, gone), overlay (absent, refused) in two scripts"
  rm -rf "$T"
  exit 0
fi
printf 'FAIL %s\n' "${fails[@]}"
echo "work dir $T"
exit 1
