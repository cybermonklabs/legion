set -u
go build ./... && echo build ok
go vet ./going/question/ && echo vet ok
go test -count=1 -v -run 'TestAFileTheServerCutIsReadOnInPartsUpToABound' ./going/question/ 2>&1 | grep -E '^(--- |ok|FAIL)|_test.go:[0-9]+' | cut -c1-260
go test -count=1 ./going/question/ ./going/ ./internal/dispatch/goingagent/ 2>&1 | tail -n 10
go test -tags testhooks -count=1 -run 'TestAFileVersionIsReadFromAByteOn' ./internal/dispatch/api/tests/documents/ 2>&1 | tail -n 3
