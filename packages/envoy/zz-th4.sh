set -u
go mod download >/dev/null 2>&1
go vet ./going/ ./going/question/ && echo vet ok
go test -count=1 ./going/question/ ./going/ ./internal/textcheck/ ./internal/dispatch/goingagent/ ./cmd/going-eval/ 2>&1 | grep -E -A6 -- '--- FAIL|_test.go:[0-9]+|^(ok|FAIL)|panic' | cut -c1-300 | sed -n 1,50p
