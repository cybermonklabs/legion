#!/usr/bin/env bash
# controls.sh [NAME...]: each rule that test-copy.sh, test-capture.sh, test-parts.sh, test-pair.sh,
# test-v1same.sh and test-report.sh hold, broken in a scratch copy of the Job scripts, and the cases
# of that rule run against the copy (the test with JOB_DIR): every
# case of a control must fail. Prints CONTROL-OK (each case failed, as it must), CONTROL-MISSED (a
# case passed with its rule broken) or CONTROL-NOOP (the change matched nothing) per control; exits 1
# unless every control is CONTROL-OK. NAMEs run those controls alone.
set -uo pipefail
TESTS=$(cd "$(dirname "$0")" && pwd)
JOB=$(cd "$TESTS/.." && pwd)
SCRATCH=$(mktemp -d "${TMPDIR:-/tmp}/copy-controls.XXXXXX")
trap 'rm -rf "$SCRATCH"' EXIT
bad=0

# control NAME TEST FILE SED CASE...: FILE of a fresh copy of the Job scripts changed by the sed
# script SED, then each CASE of tests/TEST run against the copy.
control() {
  local name=$1 test=$2 file=$3 script=$4 dir=$SCRATCH/$1 failed
  shift 4
  if [ "${#ONLY[@]}" -gt 0 ] && [[ " ${ONLY[*]} " != *" $name "* ]]; then return 0; fi
  mkdir -p "$dir" && cp -a "$JOB/." "$dir/" && sed -i "$script" "$dir/$file" || { echo "CONTROL-NOOP $name: could not change $file"; bad=1; return; }
  if cmp -s "$JOB/$file" "$dir/$file"; then
    echo "CONTROL-NOOP $name: the change to $file matched nothing"
    bad=1
    return
  fi
  JOB_DIR=$dir bash "$TESTS/$test" "$@" > "$dir.log" 2>&1
  failed=$(grep -c '^FAIL ' "$dir.log")
  if [ "$failed" = "$#" ]; then
    echo "CONTROL-OK $name ($file: $(diff "$JOB/$file" "$dir/$file" | grep -c '^<') lines changed): $(grep '^FAIL ' "$dir.log" | tr '\n' ' ')"
  else
    echo "CONTROL-MISSED $name: $failed of $# cases failed with the rule broken"
    sed 's/^/  | /' "$dir.log"
    bad=1
  fi
}

ONLY=("$@")
T=test-copy.sh
control key-base-binary $T copy.sh '/differs+=("base binary sha256/d' key_check_binary
control key-inputs $T copy.sh '/differs+=("$name sha256/d' key_check_input
control postgres-refusal $T copy.sh 's/fail "the restored copy runs on another Postgres/say "the restored copy runs on another Postgres/' postgres_setting_differs
control produce-needs-extensions $T copy.sh 's/fail "the image/say "the image/' mode_check
control lineage-carried $T copy.sh 's/(if .base.commit == \$base then \[\] else \[\$base\] end)/[]/' lineage
control tools-replaces-why $T copy.sh 's/\^\[0-9a-f\]{40}\\ +\[\^\\ \]/^[0-9a-f]{40}/' tools_replaces
control tools-replaces-meta $T copy.sh 's/replaces: (if \$replaces == "" then null/replaces: (if true then null/' tools_replaces
control copy-note $T copy.sh 's/note: (if \$note == "" then null else \$note end)/note: null/' tools_replaces
control restore-names-lineage $T copy.sh '/say "COPY-LINEAGE/d' restore_ok
control upload-streams $T lib.sh 's/-T "\$1"/--data-binary @"$1"/' upload_stream
control object-sha256 $T copy.sh '/\[ "\$got" = "\$want" \] || fail "the copy.s object/d' restore_damaged_byte restore_other_bytes
control object-generation $T lib.sh 's/[?&]generation=\$2//' restore_wrong_generation
control conf-kept $T copy.sh 's/for f in \$PG_CONF_FILES; do cp -p "\$keep\/\$f" "\$COPY_PGDATA\/\$f"/for f in; do :/' restore_ok
control autovacuum-held $T copy.sh 's/^  autovacuum_hold$/  :/' restore_ok
control copy-gate-stops $T run.sh 's/; fail "the copy of R7 holds less than its read; no run counts on it"; }/; }/' copy_gate_fails
control kept-count-read $T copy.sh 's/kept_settle base-template-copy 0 /true /' copy_gate_unsettled
control listed-absent $T copy.sh 's/^        if name not in have:$/        if False:/' readings_absent
control measures-on-clone $T copy.sh 's/physical_measures "\$clone"/physical_measures "$db"/' readings_absent
control reading-needs-extensions $T copy.sh 's/fail "the \$stage reading: pg_visibility/say "the $stage reading: pg_visibility/' readings_absent
control filestore-content-type $T copy.sh 's/put\["ContentType"\] = entry\["content_type"\]/pass/' filestore_roundtrip
control filestore-checksum $T copy.sh 's/put.update(ChecksumAlgorithm="SHA256", ChecksumSHA256=entry\["checksum_sha256"\])/pass/' filestore_roundtrip
control filestore-metadata $T copy.sh 's/"Metadata": entry\["metadata"\]}/}/' filestore_roundtrip
control filestore-sha256 $T copy.sh 's/if digest.hexdigest() != entry\["sha256"\]:/if False:/' filestore_damaged
C=test-capture.sh
control statement-log-reset $C capture.sh "s/'alter system reset log_min_duration_statement'/'select 1'/" statement_log
control statement-log-window $C capture.sh 's/tail -c "+$((${from:-0} + 1))" "$f"/cat "$f"/' statement_log
control utility-left-out $C capture.sh 's/    if hit and not plannable(hit.group(3)):/    if False:/' statement_log
control empty-query-left-out $C plan_statements.py 's/return bool(COMMENT.sub("", text).strip()) and/return bool(text.strip()) and/' statement_log plan_step
control alter-system-utility $C plan_statements.py 's/, "alter system")/)/' statement_log plan_step
control comment-led-planned $C plan_statements.py 's/return bool(COMMENT.sub("", text).strip()) and/return not text.lstrip().startswith(("--", "\/*")) and/' statement_log plan_step
control plan-failure-stops $C capture.sh 's/fail "plan the \$PHASE pass/say "plan the $PHASE pass/' plan_step
control plan-shapes-figure $C copy.sh 's/say "PLAN-SHAPES-FAILED/fail "PLAN-SHAPES-FAILED/' plan_shapes
control evidence-names-copy $T copy.sh 's/> "\$PHASE_DIR\/copy-restored.json"/> \/dev\/null/' restore_ok
S=test-parts.sh
control part-phases-held $S parts.sh 's/\[ "\${LIMITS_PHASES:-}" = "\${LIMITS_PART_PHASES\[\$LIMITS_PART\]}" \] ||/true ||/' part_refused
control part-refuses-modes $S parts.sh 's/for mode in SNAPSHOT_TEMPLATE STATEMENT_CAPTURE COVERAGE_ONLY HEAD_LOAD_ONLY STOP_AFTER SKIP_V1SAME; do/for mode in; do/' part_refused
control part-runs-its-phases $S parts.sh 's/\[ -z "\${LIMITS_PART:-}" \] || \[\[/true || [[/' phase_sets
control part-check-first $S run.sh 's/^limits_part_check$/:/' phase_sets
control control-without-head $S run.sh 's/{ \$HEAD_WINDOW_RAN || ! part_runs head-load; }/$HEAD_WINDOW_RAN/' phase_sets
control control-build-in-l-c $S run.sh 's/ || ! part_runs control-load || build_control_binary/ || build_control_binary/' phase_sets
control l-c-no-head-report $S run.sh 's/^  head_report=-$/  head_report=$HEAD_STEP\/issue-reads-report.json/' phase_sets
control gate-before-phases $S run.sh 's/^copy_restore_template$/:/' gate_stops
control judge-head-skip $S lib.sh 's/if head_path == "-":/if False:/' judge_without_head
control judge-counts-parts $S lib.sh 's/\.partition("\.")\[0\]$//' judge_counts_parts
control fill-driver-waits $S run.sh 's/ -wait-healthy "\${LOADTEST_DISPATCH_HEALTHZ_SECONDS}s"//' fill_starts_with_server
control fill-stops-old-server $S run.sh '/^  stack stop dispatch || fail/d' fill_starts_with_server
control fill-start-no-settle $S run.sh 's/  PREWARM=1 KEPT_SETTLE_AT_RESET=0 reset_on "\$name"/  PREWARM=1 reset_on "$name"/' fill_starts_with_server
control fill-then-settle $S run.sh '/^  kept_settle_dispatch head-after-fill /d' fill_starts_with_server
control maker-resources $S make-part.sh 's/--cpu 16/--cpu 8/' maker
control maker-phases $S make-part.sh 's/LIMITS_PHASES=\${LIMITS_PART_PHASES\[\$part\]}/LIMITS_PHASES=readback/' maker
R=test-report.sh
control report-key-match $R climits_report.py 's/for label, diff in (("missing", hk - ck), ("extra", ck - hk)):/for label, diff in ():/' key_mismatch
control report-base-beside-head $R climits_report.py 's/report(role\["L-B"\], "base-load", "step")/report(role["L-H"], "head-load", "step")/' agree
control report-names-copy $R climits_report.py "s/ sha256={c\['sha256'\]}//" copies
control l6916-routes-required $S parts.sh 's/\[\[ \${V1SAME_ROUTES_COMMIT:-} =~ \^\[0-9a-f\]{40}\$ \]\] ||/true ||/' part_refused
control l6916-phases $S parts.sh 's/\[L-6916\]="readback v1same-base v1same-head"/[L-6916]="readback v1same-base v1same-head boot-read"/' phase_sets
control l6916-pair-compare $S run.sh 's/if \[ "\${LIMITS_PART:-}" = L-6916 \]; then/if false; then/' phase_sets
control l6916-routes-from-commit $S run.sh 's/^  V1SAME_LIST=\$IN\/v1-same-routes.txt$/  :/' phase_sets
control l6916-untimed $S make-part.sh 's/\[\[ " \$LIMITS_UNTIMED_PARTS " != \*" \$part "\* \]\] || timed=()/:/' maker
control l6916-maker-routes $S make-part.sh 's/  env_args+=(--env "V1SAME_ROUTES_COMMIT=\$V1SAME_ROUTES_COMMIT")/  :/' maker
P=test-pair.sh
control pair-bodies $P v1same_pair.py 's/        if bb != hb:/        if False:/' status_only
control pair-mask-issue-only $P v1same_pair.py 's/if bs == "200" and entry == ISSUE_ENTRY:/if bs == "200":/' mask
control pair-coverage $P v1same_pair.py 's/if covered\[cell\] == 0:/if False:/' coverage
control pair-content-type $P v1same_pair.py 's/        if bt != ht:/        if False:/' content_type
control pair-status $P v1same_pair.py 's/        if bs != hs:/        if False:/' status_differs
V=test-v1same.sh
control v1same-warm-read $V run.sh '/^          v1same_read "\$warm" "\$key.\$warm_reads"/d' two_warm_reads ten_warm_reads other_503_stops first_200 order warm_tsv warm_503_differs
control v1same-budgeted-alone $V run.sh 's/^        wait$/        :/' order
control v1same-warm-outside-capture $V run.sh 's/warm=\$1-warm/warm=$1/' two_warm_reads order
control v1same-warm-line-count $V run.sh 's/    if len(lines) != len(statuses):/    if False:/' warm_tsv
control v1same-warm-cap $V run.sh 's/\[ "\$warm_reads" -lt 10 \]/[ "$warm_reads" -lt 11 ]/' ten_warm_reads
control v1same-warm-stops-on-other-503 $V run.sh 's/ = REFERENCES_TIMEOUT \]/ != "" ]/' other_503_stops
control v1same-warm-stops-on-answer $V run.sh 's/\[ "\$warm_reads" -lt 10 \] && v1same_bound_hit "\$warm\/\$key.\$warm_reads" || break/[ "$warm_reads" -lt 10 ] || break/' two_warm_reads first_200
control v1same-warm-counts-in-order $V run.sh 's/        per_target\[int(k)\] += 1/        per_target[k] += 1/' order warm_tsv
control v1same-settle-waits $V run.sh 's/^    \[ -z "\$FILL_ENDED" \] || break$/    break/' settle_waits_for_fill settle_fill_never_ends
control v1same-settle-dropped $S run.sh '/^v1same_settle head /d' v1same_settles
control v1same-settle-one-source $V run.sh '/^  one_source_settle "\$side" v1same$/d' settle_waits_for_fill
control one-source-three-calm-reads $V lib.sh 's/^    \[ "\$calm" -lt 3 \] || break$/    [ "$calm" -lt 1 ] || break/' settle_waits_for_fill one_source_waits
control one-source-absent-waits-nothing $V lib.sh 's/^  if \[ -z "\$term" \]; then$/  if false; then/' one_source_absent
control one-source-bound $V lib.sh 's/ -lt "\$bound" \] ||$/ -lt "$((bound * 2))" ] ||/' one_source_never_drains
control one-source-bound-owed-only $V lib.sh 's/^    \[ "\$n" = 0 \] || \[ \$((SECONDS/    [ $((SECONDS/' one_source_restored_copy
control drain-reasons $V lib.sh 's/\${DRAIN_UNWAITED\[\$t\]:-waited on}/waited on/' one_source_waits
control restore-reads-one-source $T copy.sh '/^  one_source_settle base-template restored 0 dispatch_seed$/d' restore_ok
control template-migrates-without-reset $T run.sh 's/^migrate_on base "\$PHASE_DIR\/dispatch-migrate.log"$/KEPT_SETTLE_AT_RESET=0 reset_on base real "$PHASE_DIR\/dispatch-migrate.log"/' template_migrate
control migrate-env-file $T lib.sh '/^    env+=("\$line")$/d' template_migrate
control migrate-serves-base $T lib.sh 's/^  use_binary "\$name"$/  SERVING=$name/' template_migrate
control template-role-timeout-reset $T run.sh "/^q dispatch 'alter role current_user in database dispatch reset statement_timeout' > \/dev\/null ||$/,+1d" template_migrate
control template-waits-for-drains $V run.sh '/^one_source_settle base-template template "\$TEMPLATE_READINESS_SECONDS"$/d' template_waits_for_drains
control one-source-file-text $V lib.sh '/^  \[ -z "\$(q "\$db" "select to_regclass(.public\.file_text.)")" \] ||$/,+1d' one_source_waits template_waits_for_drains
control file-text-untried $V lib.sh "s/^FILE_TEXT_UNTRIED=\"state = 'pending' and failures = 0\"$/FILE_TEXT_UNTRIED=\"state = 'pending'\"/" one_source_waits template_waits_for_drains
control readiness-prints-drains $V lib.sh '/^  \[ "\$build" != base-template \] || drains "readiness-\$stage" "\$build"$/d' readiness_prints_drains
control readiness-forms-guard $V lib.sh 's/^    present) document+=/    present | absent) document+=/' readiness_forms_absent
control readiness-forms-read $V lib.sh "s/^    f) DOCUMENT_FORMS=absent ;;$/    f) DOCUMENT_FORMS=present ;;/" readiness_forms_absent
control v1same-page-cache-head-only $V run.sh 's/if \[ -z "\$page_cache_read" \] && /if [ "$PHASE" = v1same-head ] \&\& [ -z "$page_cache_read" ] \&\& /' page_cache_order page_cache_both_sides
control v1same-page-cache-after-first-references $V run.sh '/^        if \[ -z "\$page_cache_read" \]/,/^        fi$/{H;d;};/^        to=\$(stat -Lc %s "\$log") || to=-$/{x;s/^\n//;p;x;}' page_cache_order page_cache_both_sides
control v1same-page-cache-first-budgeted $V run.sh 's/ && \[ "\$entry" = .GET \/api\/v1\/issues\/{key}\/references. \]; then/; then/' page_cache_order
control v1same-page-cache-segments $V run.sh 's/^      n=\$((n + 1)) f=\$path\.\$n$/      f=/' page_cache_order page_cache_both_sides
control v1same-page-cache-relations-stop $V run.sh 's/fail "V1SAME-PAGE-CACHE dispatch/say "V1SAME-PAGE-CACHE dispatch/' page_cache_relation_missing
control bundle-ceiling-lower $S make-job.py 's/if len(payload) > 127 \* 1024:/if len(payload) > 120 * 1024:/' bundle_ceiling
control bundle-ceiling-higher $S make-job.py 's/if len(payload) > 127 \* 1024:/if len(payload) > 128 * 1024:/' bundle_ceiling
exit "$bad"
