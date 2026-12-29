set -u; set -o pipefail
echo '== the daemon module: vet'; (cd packages/daemon && go vet ./internal/intake 2>&1 | grep -v '^go: ' ; echo "vet exit ${PIPESTATUS[0]}")
echo '== the daemon: names'; (cd packages/daemon && go test -vet=off -count=1 -run 'TestProtectedConsumerNames' ./internal/intake 2>&1 | grep -v '^go: '; echo "test exit ${PIPESTATUS[0]}")
