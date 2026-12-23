# parts.sh: the four concurrent Jobs that c-limits, c-boot-read and c-v1-same run as at a frozen head
# (INFRA-7290 plan v42, "The end shape"; the split of fastchecks-proposal.md section 3), sourced by
# run.sh and make-part.sh. Each Job restores the base's copy in its template and writes phases, under
# every gate of the restore (copy.sh), then runs its own phases, in run.sh's order:
#   L-V  readback, c-v1-same's base capture, its head capture and the comparison, c-boot-read's API
#        cases (both captures on one node and one database)
#   L-B  readback, the base's dry pass, the base's window
#   L-H  the head's boot, the head's dry pass, the head's windows (the fill window, then 30 minutes:
#        c-limits' and both of c-boot-read's windows)
#   L-C  the head's dry pass, the delayed control build's window (the control's verdict needs every
#        request at 1,100 ms or more, whichever form the pass chose)
# LIMITS_PART names the Job and LIMITS_PHASES, which the maker writes beside it, its phases after
# the restore; a Job whose LIMITS_PHASES are not its part's is refused before its builds.
declare -gA LIMITS_PART_PHASES=(
  [L-V]="readback v1same-base v1same-head boot-read"
  [L-B]="readback forms base-load"
  [L-H]="head-boot forms-head head-load"
  [L-C]="forms-head control-load"
)

# limits_part_check: with LIMITS_PART, refuses a part that is none of the four, LIMITS_PHASES that are
# not that part's phases, a run with no copy to restore (TEMPLATE_SNAPSHOT), and any other mode
# beside it; then prints the LIMITS-PART line, the Job's copy and phases. Nothing without LIMITS_PART.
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
  say "LIMITS-PART $LIMITS_PART copy gs://$BUCKET/$object#$generation sha256=$sha; phases builds template writes $LIMITS_PHASES"
}

# part_runs PHASE: whether this run's part runs PHASE; every phase, in a run of no part (the modes
# around each phase in run.sh decide there).
part_runs() {
  [ -z "${LIMITS_PART:-}" ] || [[ " ${LIMITS_PART_PHASES[$LIMITS_PART]} " == *" $1 "* ]]
}
