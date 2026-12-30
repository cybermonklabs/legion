#!/usr/bin/env bash
# people-answer-vet.sh: vet of the changed packages and of each package that imports projectaccess, in both build modes
set -uo pipefail
cd packages/envoy || exit 1
mapfile -t packages < <({ grep -rl '"github.com/sjawhar/envoy/internal/cipher/projectaccess"' --include=*.go . | xargs -n1 dirname; echo ./internal/cipher/store; } | sort -u)
bad=0
for tag in none testhooks; do
  if [ "$tag" = none ]; then go vet "${packages[@]}"; else go vet -tags "$tag" "${packages[@]}"; fi
  rc=$?
  printf 'ANSWER_VET_%s_EXIT %d over %d packages\n' "$tag" "$rc" "${#packages[@]}"
  [ "$rc" = 0 ] || bad=1
done
echo "gofmt: $(gofmt -l internal/cipher cmd/cipherd | tr '\n' ' ')"
exit "$bad"
