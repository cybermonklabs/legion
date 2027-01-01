#!/usr/bin/env bash
# people-sweep-vet.sh: vet of the changed packages and of each package that imports one of them, in both build modes.
# A package whose files all need the tag is left out of the mode without it and named, since vet refuses the whole list for it.
set -uo pipefail
cd packages/envoy || exit 1
mapfile -t packages < <({ grep -rlE '"github.com/sjawhar/envoy/internal/cipher/(oauthstore|logindb|sessionpath|sessionlist|store|store/storetest)"' --include=*.go . | xargs -n1 dirname; printf './internal/cipher/%s\n' oauthstore logindb sessionpath sessionlist store store/storetest; } | sort -u)
bad=0
for tag in none testhooks; do
  flags=(); [ "$tag" = none ] || flags=(-tags "$tag")
  mapfile -t vetted < <(go list -e "${flags[@]}" -f '{{if or .GoFiles .TestGoFiles .XTestGoFiles}}{{.ImportPath}}{{end}}' "${packages[@]}" | grep .)
  go vet "${flags[@]}" "${vetted[@]}"
  rc=$?
  printf 'SWEEP_VET_%s_EXIT %d over %d of %d packages\n' "$tag" "$rc" "${#vetted[@]}" "${#packages[@]}"
  go list -e "${flags[@]}" -f '{{if not (or .GoFiles .TestGoFiles .XTestGoFiles)}}no files in this mode: {{.ImportPath}}{{end}}' "${packages[@]}" | grep .
  [ "$rc" = 0 ] || bad=1
done
echo "gofmt: $(gofmt -l internal/cipher cmd/cipherd | tr '\n' ' ')"
exit "$bad"
