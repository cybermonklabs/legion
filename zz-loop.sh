set -u
export GOFLAGS=
for c in 98fbc6084e9f44d2efbe2b27fea6c4ab319b4b5b 321b16f728416a443e4c05789049eda6d4314a97; do
  git fetch -q origin $c 2>/dev/null || git fetch -q origin main
  rm -rf /tmp/base-$c; git worktree add -q --detach /tmp/base-$c $c || continue
  echo "== $c"
  (cd /tmp/base-$c/packages/envoy && go test -tags testhooks -count=1 -run 'TestSeedOnTheSchemaBeforeTheVersionForm$|TestSeedCommentsOnTheSchemaBeforeAnswers$' -v ./cmd/dispatch-seed/ > /tmp/seed-$c.log 2>&1; echo "exit $?"; grep -E "^(---|ok|FAIL|PASS)|_test.go:[0-9]+:.*(ERROR|does not|cannot|want|failed)|SQLSTATE" /tmp/seed-$c.log | cut -c1-400 | head -20)
  git worktree remove --force /tmp/base-$c
done
