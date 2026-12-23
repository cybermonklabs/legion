#!/usr/bin/env bash
# controls.sh: each rule that test-copy.sh holds, broken in a scratch copy of the Job scripts, and the
# cases of that rule run against the copy (test-copy.sh with JOB_DIR): every case of a control must
# fail. Prints CONTROL-OK (each case failed, as it must), CONTROL-MISSED (a case passed with its rule
# broken) or CONTROL-NOOP (the change matched nothing) per control; exits 1 unless every control is
# CONTROL-OK. CONTROL [NAME...] runs the named controls alone.
set -uo pipefail
TESTS=$(cd "$(dirname "$0")" && pwd)
JOB=$(cd "$TESTS/.." && pwd)
SCRATCH=$(mktemp -d "${TMPDIR:-/tmp}/copy-controls.XXXXXX")
trap 'rm -rf "$SCRATCH"' EXIT
bad=0

# control NAME FILE SED CASE...: FILE of a fresh copy of the Job scripts changed by the sed script
# SED, then each CASE run against the copy.
control() {
  local name=$1 file=$2 script=$3 dir=$SCRATCH/$1 failed
  shift 3
  if [ "${#ONLY[@]}" -gt 0 ] && [[ " ${ONLY[*]} " != *" $name "* ]]; then return 0; fi
  mkdir -p "$dir" && cp -a "$JOB/." "$dir/" && sed -i "$script" "$dir/$file" || { echo "CONTROL-NOOP $name: could not change $file"; bad=1; return; }
  if cmp -s "$JOB/$file" "$dir/$file"; then
    echo "CONTROL-NOOP $name: the change to $file matched nothing"
    bad=1
    return
  fi
  JOB_DIR=$dir bash "$TESTS/test-copy.sh" "$@" > "$dir.log" 2>&1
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
control key-base-binary copy.sh '/differs+=("base binary sha256/d' key_check_binary
control key-inputs copy.sh '/differs+=("$name sha256/d' key_check_input
control postgres-refusal copy.sh 's/fail "the restored copy runs on another Postgres/say "the restored copy runs on another Postgres/' postgres_setting_differs
control produce-needs-extensions copy.sh 's/fail "the image/say "the image/' mode_check
control lineage-carried copy.sh 's/(if .base.commit == \$base then \[\] else \[\$base\] end)/[]/' lineage
control restore-names-lineage copy.sh '/say "COPY-LINEAGE/d' restore_ok
control upload-streams lib.sh 's/-T "\$1"/--data-binary @"$1"/' upload_stream
control object-sha256 copy.sh '/\[ "\$got" = "\$want" \] || fail "the copy.s object/d' restore_damaged_byte restore_other_bytes
control object-generation lib.sh 's/[?&]generation=\$2//' restore_wrong_generation
control conf-kept copy.sh 's/for f in \$PG_CONF_FILES; do cp -p "\$keep\/\$f" "\$COPY_PGDATA\/\$f"/for f in; do :/' restore_ok
control copy-gate-stops run.sh 's/; fail "the copy of R7 holds less than its read; no run counts on it"; }/; }/' copy_gate_fails
control kept-count-read copy.sh 's/kept_settle base-template-copy 0 /true /' copy_gate_unsettled
control listed-absent copy.sh 's/select(\$have\[\.\] | not)/select(false)/' readings_absent
control reading-needs-extensions copy.sh 's/fail "the \$stage reading: pg_visibility/say "the $stage reading: pg_visibility/' readings_absent
control filestore-content-type copy.sh 's/put\["ContentType"\] = entry\["content_type"\]/pass/' filestore_roundtrip
control filestore-checksum copy.sh 's/put.update(ChecksumAlgorithm="SHA256", ChecksumSHA256=entry\["checksum_sha256"\])/pass/' filestore_roundtrip
control filestore-metadata copy.sh 's/"Metadata": entry\["metadata"\]}/}/' filestore_roundtrip
control filestore-sha256 copy.sh 's/if digest.hexdigest() != entry\["sha256"\]:/if False:/' filestore_damaged
exit "$bad"
