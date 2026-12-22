#!/usr/bin/env bash
# Tester throwaway: round-next.sh HEAD BASE SFX [--dry]
# At the merged head HEAD (merge base BASE): builds the control commits from the patches of the
# earlier controls, c-filters' two probe commits (built-server comparison with D7, and D7's control)
# and, where HEAD has it, the issue-last-event-fill test with its two controls; pushes them to
# scratch branches and submits every Job of
# dispatch://INFRA-7548/comment/35f238c6-8995-4b1c-8f5a-eb2f8b05fb0f. With --dry it only builds
# the commits (each patch must apply to HEAD) and pushes nothing.
set -Eeuo pipefail
H=$1 B=$2 S=$3 DRY=${4:-}
R=/legion/workspaces/cybermonklabs/legion/infra-7548
T=$(cat "$TMPDIR/.tester7548-dir")
cd "$T"
declare -A src=( [climits-ctl]="922b7511 53399bbd" [cap]="922b7511 363d8980" [noav]="922b7511 a598e191" [quality]="f8d84723^ f8d84723" )
declare -A made
for name in climits-ctl cap noav quality; do
  read -r from to <<<"${src[$name]}"
  export GIT_INDEX_FILE="$T/mut/idx-$name-$S"
  git -C "$R" read-tree "$H"
  git -C "$R" diff "$from" "$to" | git -C "$R" apply --cached
  c=$(git -C "$R" commit-tree "$(git -C "$R" write-tree)" -p "$H" -m "INFRA-7548 tester: $name control on ${H:0:8} (throwaway, never merged)")
  unset GIT_INDEX_FILE
  made[$name]=$c
  echo "control $name: $c"
done
# c-filters probes: the runner scripts of 099ec25a (built-server test and D7) and d543d749 (D7's
# control), with the base they build set to BASE.
probe() { # probe NAME SRC-COMMIT
  local name=$1 from=$2 f blob
  export GIT_INDEX_FILE="$T/mut/idx-$name-$S"
  git -C "$R" read-tree "$H"
  while read -r f; do
    if [[ $f == *.sh ]]; then
      blob=$(git -C "$R" show "$from:$f" | sed -E "s/^B=[0-9a-f]{40}$/B=$B/" | git -C "$R" hash-object -w --stdin)
      if git -C "$R" show "$from:$f" | grep -qE '^B=[0-9a-f]{40}$'; then
        git -C "$R" show "$blob" | grep -qx "B=$B" || { echo "probe $name: B= line not set in $f" >&2; exit 1; }
      fi
      git -C "$R" update-index --add --cacheinfo "100755,$blob,$f"
    else
      git -C "$R" update-index --add --cacheinfo "100644,$(git -C "$R" rev-parse "$from:$f"),$f"
    fi
  done < <(git -C "$R" ls-tree --name-only -r "$from" zz-tester-controls/)
  made[$name]=$(git -C "$R" commit-tree "$(git -C "$R" write-tree)" -p "$H" -m "test: c-filters $name at ${H:0:8} against ${B:0:8} (throwaway)")
  unset GIT_INDEX_FILE
  echo "probe $name: ${made[$name]}"
}
probe cmd 099ec25a9ae1b58b74bcd2befee7cb45ae5a2579
probe d7ctl d543d7497f83d07285e4d4a489c7a551eb41d806
probe api f054febd11e4456baf322d4537ff7de804bdf643
fillprobe() { # the fill pass's test with its two controls, where HEAD has the test
  git -C "$R" grep -q 'func TestAStepOnServerAnswersChangedAfterAnIssueTheReleasePassFilled' "$H" -- packages/envoy/cmd/dispatch || { echo "fill probe: HEAD has no fill-pass test; not built"; return 0; }
  export GIT_INDEX_FILE="$T/mut/idx-fill-$S"
  git -C "$R" read-tree "$H"
  for v in noop nofill; do
    git -C "$R" apply --cached --check "$T/fillctl/fill-$v.patch" || { echo "fill probe: fill-$v.patch does not apply to HEAD" >&2; exit 1; }
    git -C "$R" update-index --add --cacheinfo "100644,$(git -C "$R" hash-object -w "$T/fillctl/fill-$v.patch"),zz-tester-controls/fill-$v.patch"
  done
  git -C "$R" update-index --add --cacheinfo "100755,$(git -C "$R" hash-object -w "$T/fillctl/run-fill.sh"),zz-tester-controls/run-fill.sh"
  made[fill]=$(git -C "$R" commit-tree "$(git -C "$R" write-tree)" -p "$H" -m "test: issue-last-event-fill test and controls at ${H:0:8} (throwaway)")
  unset GIT_INDEX_FILE
  echo "probe fill: ${made[fill]}"
}
fillprobe
[ -z "$DRY" ] || exit 0
for name in "${!made[@]}"; do git -C "$R" push -q origin "${made[$name]}:refs/heads/scratch/infra-7548-tester-$name-$S"; done
printf '%s %s\n' cmd "${made[cmd]}" d7ctl "${made[d7ctl]}" api "${made[api]}" ${made[fill]:+fill "${made[fill]}"} >"$T/probes-$S.txt"
q=(ISSUE_LIST_QUALITY_REPORT=1)
sub() { ./submit.sh "$@" 2>&1 | grep -v '^Warning' || echo "SUBMIT FAILED: $*"; }
sub load t-load-head-$S head "$H" "$B" 1 0.15 2700
sub load t-load-base-$S base "$H" "$B" 1 0.15 2700
sub load t-load-control-$S head "${made[climits-ctl]}" "$B" 1 0.15 2700
sub v2-tenfold t-v2-tenfold-head-$S head "$H" "$B" 1 0.15 2700
sub v2-tenfold t-v2-tenfold-aefc-$S base "$H" aefc0ed54a9338aef5fd6de168e4e93dbca59c5d 1 0.15 2700 ISSUE_LIST_V2_START_STATE=skip
sub v2-tenfold t-v2-tenfold-noav-$S head "${made[noav]}" "$B" 1 0.15 2700
sub v2-tenfold t-v2-tenfold-cap-$S base "$H" "${made[cap]}" 1 0.15 2700
for i in 1 2; do
  sub heap-only t-heap-only-base-$i-$S base "$H" "$B" 1 0.15 2700
  sub heap-only t-heap-only-head-$i-$S head "$H" "$B" 1 0.15 2700
done
sub v1-same t-v1-same-$S - "$H" "$B" 0 - -
sub check-stream t-check-stream-$S - "$H" "$B" 0 - -
sub lint-counts t-lint-counts-$S - "$H" "$B" 0 - - "${q[@]}"
sub lint-counts t-lint-counts-qctl-$S - "${made[quality]}" "$B" 0 - - "${q[@]}"
