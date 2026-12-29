set -u; mkdir -p "${TMPDIR:=/tmp}"; D=$(mktemp -d -p $TMPDIR); which jq openssl || exit 3
GOBIN=$D/bin GOWORK=off GOFLAGS=-mod=mod go install github.com/nats-io/natscli/nats@v0.5.2 2>&1 | grep -v '^go: ' | tail -5; $D/bin/nats --version; export NATS_CLI=$D/bin
git cat-file -e 2341518f19e04f121d1869348d9baaeff85f1c4b 2>/dev/null || git fetch -q --depth 1 https://github.com/cybermonklabs/legion 2341518f19e04f121d1869348d9baaeff85f1c4b; git show 2341518f19e04f121d1869348d9baaeff85f1c4b:packages/envoy/deploy/README.md > $D/README.old.md
base64 -d <<'B' | gzip -d > packages/envoy/natsgrant/zz_runbook_test.go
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
EnuTum3/FyGMG6IXGQAA
B
cd packages/envoy; go test -c -vet=off -o $D/t.test ./natsgrant || exit 1; cd natsgrant
f() { grep -vE '^\s+testnats|level=|^\[[0-9]+\]' | cut -c1-900 | head -${N:-120}; }
echo '== the new text'; RUNBOOK=$PWD/../deploy/README.md $D/t.test -test.run '^TestRunbook$' -test.v -test.timeout 200s 2>&1 | f
echo '== control: the text as it was'; RUNBOOK=$D/README.old.md $D/t.test -test.run '^TestRunbook$' -test.v -test.timeout 200s 2>&1 | N=70 f
