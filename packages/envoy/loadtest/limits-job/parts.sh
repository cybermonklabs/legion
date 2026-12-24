# parts.sh: the concurrent Jobs that c-limits, c-boot-read and c-v1-same run as at a frozen head
# (INFRA-7290 plan v42, "The end shape"; the split of fastchecks-proposal.md section 3), and a
# diagnostic Job on the same copy, sourced by run.sh and make-part.sh. Each Job restores a copy in
# its template and writes phases, under every gate of the restore (copy.sh), then runs its own
# phases, in run.sh's order:
#   L-V  readback, c-v1-same's base capture, its head capture and the comparison, c-boot-read's API
#        cases (both captures on one node and one database)
#   L-B  readback, the base's dry pass, the base's window
#   L-H  the head's boot, the head's dry pass, the head's windows (the fill window, then 30 minutes:
#        c-limits' and both of c-boot-read's windows)
#   L-C  the head's dry pass, the delayed control build's window (the control's verdict needs every
#        request at 1,100 ms or more, whichever form the pass chose)
#   L-6916 c-v1-same's #6916 sentence on the copy built at #6916's parent 5ac82ddc: readback, the
#        captures of #6916's parent (BASE) and merge (HEAD), and their pair comparison, over the
#        route list of V1SAME_ROUTES_COMMIT, the frozen head's measuring commit
#   L-U  a diagnostic, not a reading: the head booted on the copy, its fill and first sweep ended,
#        then the time of each statement of the backlink count over many issues that no reading
#        timed (unmeasured.sh)
# LIMITS_PART names the Job and LIMITS_PHASES, which the maker writes beside it, its phases after
# the restore; a Job whose LIMITS_PHASES are not its part's is refused before its builds.
declare -gA LIMITS_PART_PHASES=(
  [L-V]="readback v1same-base v1same-head boot-read"
  [L-B]="readback forms base-load"
  [L-H]="head-boot forms-head head-load"
  [L-C]="forms-head control-load"
  [L-6916]="readback v1same-base v1same-head"
  [L-U]="unmeasured"
)
# The parts that time nothing (they compare bodies) and so need no node of their own.
LIMITS_UNTIMED_PARTS="L-6916"
# The parts whose Job is a diagnostic, never a reading, which the maker labels so.
LIMITS_DIAGNOSTIC_PARTS="L-U"

# limits_part_check: with LIMITS_PART, refuses a part that is none of LIMITS_PART_PHASES, LIMITS_PHASES
# that are not that part's phases, a run with no copy to restore (TEMPLATE_SNAPSHOT), any other mode
# beside it, and L-6916 without V1SAME_ROUTES_COMMIT; then prints the LIMITS-PART line, the Job's
# copy and phases. Nothing without LIMITS_PART.
limits_part_check() {
  local object generation sha mode
  [ -n "${LIMITS_PART:-}" ] || return 0
  [ -n "${LIMITS_PART_PHASES[$LIMITS_PART]:-}" ] ||
    fail "LIMITS_PART='$LIMITS_PART' is none of ${!LIMITS_PART_PHASES[*]}"
  [ "${LIMITS_PHASES:-}" = "${LIMITS_PART_PHASES[$LIMITS_PART]}" ] ||
    fail "LIMITS_PHASES='${LIMITS_PHASES:-}' are not $LIMITS_PART's phases '${LIMITS_PART_PHASES[$LIMITS_PART]}': a Job runs its own part's phases alone"
  read -r object generation sha <<< "${TEMPLATE_SNAPSHOT:-}"
  [[ -n $object && $generation =~ ^[0-9]+$ && $sha =~ ^[0-9a-f]{64}$ ]] ||
    fail "LIMITS_PART $LIMITS_PART restores the base's copy: TEMPLATE_SNAPSHOT='${TEMPLATE_SNAPSHOT:-}', want '<object> <generation> <sha256>'"
  for mode in SNAPSHOT_TEMPLATE STATEMENT_CAPTURE COVERAGE_ONLY HEAD_LOAD_ONLY STOP_AFTER SKIP_V1SAME; do
    [ -z "${!mode:-}" ] || fail "LIMITS_PART $LIMITS_PART is a mode of its own: $mode is set beside it"
  done
  if [ "$LIMITS_PART" = L-6916 ]; then
    [[ ${V1SAME_ROUTES_COMMIT:-} =~ ^[0-9a-f]{40}$ ]] ||
      fail "LIMITS_PART L-6916 reads the frozen head's route list: V1SAME_ROUTES_COMMIT='${V1SAME_ROUTES_COMMIT:-}', want its measuring commit"
  fi
  say "LIMITS-PART $LIMITS_PART copy gs://$BUCKET/$object#$generation sha256=$sha; phases builds template writes $LIMITS_PHASES"
}

# part_runs PHASE: whether this run's part runs PHASE; every phase, in a run of no part (the modes
# around each phase in run.sh decide there).
part_runs() {
  [ -z "${LIMITS_PART:-}" ] || [[ " ${LIMITS_PART_PHASES[$LIMITS_PART]} " == *" $1 "* ]]
}

# part_names PHASE: whether this run is a part that runs PHASE. A phase that only its part runs (L-U's)
# asks this, since part_runs answers yes for every phase in a run of no part.
part_names() {
  [ -n "${LIMITS_PART:-}" ] && part_runs "$1"
}
