#!/usr/bin/env bash
# Runs the v-session-park compatibility trial of INFRA-3570 on pinned daemon commits.
#   trial.sh prepare LABEL COMMIT DIR [PATCH...]   check out COMMIT, apply PATCHes, build the trial binary
#   trial.sh run LABEL DIR EXPECT PARTS            run the trial and judge it (EXPECT: all-ok or fault:PART)
#   trial.sh verdict LABEL...                      fail unless each LABEL was judged PASS
# Needs EVIDENCE, BIN, PARK_TRIAL_DISPATCH_BINARY, PARK_TRIAL_DISPATCH_ROOT and LEGION_TEST_PG_DSN.
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
command=$1
shift
case $command in
prepare)
  label=$1 commit=$2 dir=$3
  shift 3
  mkdir -p "$EVIDENCE/$label" "$BIN"
  git worktree add --detach "$dir" "$commit"
  [[ $(git -C "$dir" rev-parse HEAD) == "$commit" ]]
  for patch in "$@"; do
    git -C "$dir" apply "$patch"
    printf 'planted %s\n' "$patch" >> "$EVIDENCE/$label/planted.txt"
  done
  git -C "$dir" diff > "$EVIDENCE/$label/planted.diff"
  cp "$here/vsession_park_trial_test.go" "$dir/packages/daemon/internal/daemon/"
  mkdir -p "$dir/packages/dispatch/web/dist"
  (cd "$dir/packages/daemon" && go test -c -trimpath -tags vsessionparktrial -o "$BIN/$label.test" ./internal/daemon)
  printf '%s\t%s\t%s\n' "$label" "$commit" "$(date -u +%FT%TZ)" >> "$EVIDENCE/built.tsv"
  ;;
run)
  label=$1 dir=$2 expect=$3 parts=$4
  out="$EVIDENCE/$label"
  mkdir -p "$out"
  status=0
  (cd "$dir/packages/daemon/internal/daemon" &&
    PARK_TRIAL_EVIDENCE="$out" PARK_TRIAL_LABEL="$label" PARK_TRIAL_PARTS="$parts" \
      PARK_TRIAL_DAEMON_REVISION="$(git -C "$dir" rev-parse HEAD)" \
      "$BIN/$label.test" -test.run '^TestVSessionParkTrial$' -test.v -test.timeout 25m -test.count 1) \
    > "$out/test.log" 2>&1 || status=$?
  printf 'exit %s\n' "$status" > "$out/exit.txt"
  touch "$out/summary.tsv"
  verdict=$(awk -F'\t' -v expect="$expect" -v parts="$parts" '
    { verdict[$1] = $2; summary[$1] = $4 }
    END {
      n = split(parts, want, ",")
      target = ""
      if (expect ~ /^fault:/) target = substr(expect, 7)
      bad = ""
      for (i = 1; i <= n; i++) {
        part = want[i]
        if (!(part in verdict)) { bad = bad " " part "=missing"; continue }
        if (part == target) {
          if (verdict[part] != "FAULT" || summary[part] !~ /marker with a surviving descendant/) bad = bad " " part "=" verdict[part] "(want FAULT: marker with a surviving descendant)"
        } else if (verdict[part] != "OK") {
          bad = bad " " part "=" verdict[part]
        }
      }
      if (bad == "") {
        line = (target == "") ? "every part OK" : "detected: " summary[target]
        print "PASS\t" line
      } else {
        print "FAIL\t" bad
      }
    }' "$out/summary.tsv")
  printf '%s\t%s\t%s\n' "$label" "$expect" "$verdict" | tee -a "$EVIDENCE/verdicts.tsv"
  ;;
verdict)
  failed=0
  for label in "$@"; do
    if ! awk -F'\t' -v label="$label" '$1 == label && $3 == "PASS" { found = 1 } END { exit !found }' "$EVIDENCE/verdicts.tsv"; then
      printf 'FAIL %s: no PASS verdict\n' "$label"
      failed=1
    fi
  done
  exit "$failed"
  ;;
*)
  printf 'unknown command %s\n' "$command" >&2
  exit 2
  ;;
esac
