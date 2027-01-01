set -u
cd packages/envoy
echo "#### served anchors"
go test -tags testhooks -count 1 -timeout 8m ./internal/dispatch/api/tests/legion -run '^(TestServedAnchorsOnAStoredMarkThatAFailedSaveChangedKeepWhatIsStored|TestServedAnchorsReadBeforeAFailedSaveClosesTheRoomKeepStoredBlockIDs)$' > /tmp/o.txt 2>&1; echo "exit $?"
grep -E '^ *--- FAIL|^(ok|FAIL|panic)|did not end' /tmp/o.txt | cut -c1-260 | head -20
