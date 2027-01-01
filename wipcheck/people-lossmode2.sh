#!/usr/bin/env bash
# people-lossmode.sh TOKENS [FAULT]: the probe's vet and tests, the script's own test, then the mode loss with that many tokens, against a broker with the fault in it where one is named.
tokens=$1 fault=${2:-}; root=$PWD; out=$(mktemp -d); export TMPDIR=$out/tmp; mkdir "$TMPDIR"
if [ -z "$fault" ]; then
  (cd packages/envoy && for tags in "" testhooks; do go vet -tags "$tags" ./scripts/testdata/revocation-probe ./internal/lossdispatchtest; v=$?; echo "vet [$tags] $v"; [ $v = 0 ] || exit 1; done) || exit 1
  bash packages/envoy/scripts/revocation-check.test.sh 2>&1 | tail -15; echo "the script's own test ${PIPESTATUS[0]}"
fi
head=$(git rev-parse HEAD); git status --short --untracked-files=no | head
if [ -n "$fault" ]; then git apply "$(find packages/envoy -path '*testdata/mutants*' -name "$fault.patch")" || exit 90; fi
(cd packages/envoy && go build -buildvcs=false -ldflags "-X main.buildCommit=$head" -o "$out/cipherd" ./cmd/cipherd); echo "cipherd $?"
[ -z "$fault" ] || git checkout -q -- packages/envoy
began=$SECONDS
(cd packages/envoy && CIPHER_BINARY=$out/cipherd CIPHER_COMMIT=$head REVOCATION_CHECK_TOKENS=$tokens REVOCATION_CHECK_SUMMARY=$out/loss.jsonl bash scripts/revocation-check.sh loss) >"$out/said" 2>&1; status=$?
cut -c1-700 "$out/said"; echo "loss with $tokens tokens${fault:+ under $fault}: exit $status after $((SECONDS - began)) s"
if [ $status -ne 0 ]; then for f in "$TMPDIR"/revocation-check.*/{probe.log,probe-tests.log,probe/dispatch.log,probe/listener.log,broker-*/broker.log}; do [ -f "$f" ] && { echo "== $f"; grep -iE 'error|fatal|panic|refus|level":"(ERROR|WARN)|FAIL|_test.go' "$f" | cut -c1-400 | tail -12; tail -n 4 "$f" | cut -c1-400; }; done; fi
echo SUMMARY-BEGIN; gzip -9c "$out/loss.jsonl" | base64 -w 180; echo SUMMARY-END
exit $status
