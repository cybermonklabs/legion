set -u
show() { grep -E '^\s*--- (FAIL|PASS)|_test.go:[0-9]+|^(ok|FAIL)|panic|\.go:[0-9]+:[0-9]+' | cut -c1-300 | sed -n 1,40p; }
base=3f7eae522b76
go mod download >/dev/null 2>&1
names='TestNoSettingIsDeclaredTwice|TestSettingsSubcommandPrintsEveryRow|TestSettingsReachTheirReaders/DISPATCH_WEB_SEARCH'
echo "== red: settings_web_search.go of $base back in place"
git checkout $base -- cmd/dispatch/settings_web_search.go
go test -count=1 -v -run "$names" ./cmd/dispatch/ 2>&1 | show
git rm -q -f cmd/dispatch/settings_web_search.go
git status --short
echo "== green"
go vet ./cmd/dispatch/ && echo vet ok
go test -count=1 -v -run "$names" ./cmd/dispatch/ 2>&1 | grep -E '^\s*--- (FAIL|PASS)' | sed -n 1,20p
go test -count=1 ./cmd/dispatch/ 2>&1 | grep -E -A6 -- '--- FAIL|_test.go:[0-9]+|^(ok|FAIL)|panic' | cut -c1-300 | sed -n 1,60p
