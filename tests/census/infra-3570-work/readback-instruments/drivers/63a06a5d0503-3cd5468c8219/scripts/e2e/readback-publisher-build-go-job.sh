#!/usr/bin/env bash
set -euo pipefail
out="$TMPDIR/readback-publishers"
mkdir -p "$out"
test "$(git rev-parse HEAD)" = 3cd5468c82196a32093ac3630ea4f3526bc9b8ee
for variant in earlier current; do
  case "$variant" in
    earlier) binary=$READBACK_DISPATCH_EARLIER; revision=29e8cbd9200cae3cd7b268c204d13721ed58a09c ;;
    current) binary=$READBACK_DISPATCH_CURRENT; revision=4a975a39f108a781a84707f06cb64d76455ab0c6 ;;
  esac
  test -x "$binary"
  go version -m "$binary" > "$out/$variant.buildinfo"
  awk -v rev="$revision" '$2 == "vcs.revision=" rev { correct++ } $2 == "vcs.modified=false" { pristine++ } END { exit !(correct==1 && pristine==1) }' "$out/$variant.buildinfo"
  cp "$binary" "$out/$variant.dispatch"
  (cd "$out" && sha256sum "$variant.dispatch") >> "$out/binaries.sha256"
done
tar -C "$TMPDIR" -czf "$LEGION_GO_JOB_ARTIFACTS/publisher-evidence.tgz" readback-publishers
printf '%s\n' publisher-binaries >> "$LEGION_E2E_CASE_RECEIPTS"
