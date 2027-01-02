#!/usr/bin/env bash
# people-endlimit.sh: the new test with 200 ms (red), then the whole packages with 700 ms, then the planted fault whose context changed
echo "TREE-SEEN $(git log -1 --format='%H %T')"
D=packages/envoy/internal/cipher/natscallout/decide.go
sed -i 's/^const endLimit = 700 \*/const endLimit = 200 */' $D; grep -n '^const endLimit' $D
bash wipcheck/people-gotest.sh ./internal/cipher/natscallout -run 'TestAServiceGetsInAfterASlowReadOfTheEnds' -count=1; echo "RED-PART exit $?"
sed -i 's/^const endLimit = 200 \*/const endLimit = 700 */' $D; grep -n '^const endLimit' $D
(cd packages/envoy && go vet -tags testhooks ./internal/cipher/natscallout) 2>&1 | head -20
bash wipcheck/people-gotest.sh ./internal/cipher/natscallout ./internal/cipher/ends ./cmd/cipherd -count=1 -timeout 30m; g=$?; echo "GREEN-PART exit $g"
bash wipcheck/people-again.sh nats-cut-ended-pod-comes-back; f=$?; echo "FAULTS exit $f"
[ $g = 0 ] && [ $f = 0 ]
