set -u
mkdir -p /work/out/logs
[ "$(git rev-parse HEAD)" = c69105cf879de86a4247f103474937a202ab9170 ] || exit 3
[ "$(git rev-parse HEAD^{tree})" = ece497e9f06169fc7db04ecf559777da240aeedd ] || exit 3
printf 'SOURCE %s TREE %s\n' "$(git rev-parse HEAD)" "$(git rev-parse HEAD^{tree})"
failed=0
step() { local label=$1; shift; echo "### BEGIN $label $(date -u +%FT%TZ)"; "$@" > "/work/out/logs/$label.out" 2>&1; local rc=$?; cat "/work/out/logs/$label.out"; echo "### END $label exit=$rc $(date -u +%FT%TZ)"; [ "$rc" -eq 0 ] || failed=1; }
printf %s 'CmltcG9ydCByZSxzeXMKcmVnZXgsb3V0X3BhdGg9c3lzLmFyZ3ZbMV0sc3lzLmFyZ3ZbMl0KbmFtZXM9cmUubWF0Y2gocideXF5cKD8oLio/KVwpP1wkJCcscmVnZXgpLmdyb3VwKDEpLnNwbGl0KCd8JykKdGV4dD1vcGVuKG91dF9wYXRoKS5yZWFkKCkKcGtncz1zeXMuYXJndlszOl0KYmFkPVtdCmZvciBuIGluIG5hbWVzOgogICAgcnVucz1sZW4ocmUuZmluZGFsbChyJ149PT0gUlVOICAgJytyZS5lc2NhcGUobikrcickJyx0ZXh0LHJlLk0pKQogICAgcGFzc2VzPWxlbihyZS5maW5kYWxsKHInXi0tLSBQQVNTOiAnK3JlLmVzY2FwZShuKStyJyAnLHRleHQscmUuTSkpCiAgICBwcmludChmJ3NlbGVjdGlvbiB7bn0gcnVuPXtydW5zfSBwYXNzPXtwYXNzZXN9JykKICAgIGlmIHJ1bnM8bGVuKHBrZ3MpIG9yIHBhc3NlczxsZW4ocGtncyk6IGJhZC5hcHBlbmQobikKc2tpcHM9cmUuZmluZGFsbChyJ15ccyotLS0gU0tJUDogLiokJyx0ZXh0LHJlLk0pCm5vdGVzdHM9cmUuZmluZGFsbChyJ25vIHRlc3RzIHRvIHJ1bnxcW25vIHRlc3QgZmlsZXNcXScsdGV4dCkKcHJpbnQoJ3NraXBzJyxza2lwcywnbm8tdGVzdHMnLG5vdGVzdHMsJ21pc3NpbmcnLGJhZCkKc3lzLmV4aXQoMSBpZiBiYWQgb3Igc2tpcHMgb3Igbm90ZXN0cyBlbHNlIDApCg==' | base64 -d > /work/tmp/sel.py
step p1-upgrade go -C packages/daemon test -p=1 -count=1 -v -timeout 30m -run '^(TestMigrationTaskCopiesKeepsEachTaskAndEveryOutboxKind|TestTheOutboxTakesTheKindsOfTheConstantsOnceTheTableOfKindsGoes)$' ./internal/store/
step p1-selection python3 /work/tmp/sel.py '^(TestMigrationTaskCopiesKeepsEachTaskAndEveryOutboxKind|TestTheOutboxTakesTheKindsOfTheConstantsOnceTheTableOfKindsGoes)$' /work/out/logs/p1-upgrade.out ./internal/store/
step p7-upgrade go -C packages/daemon test -p=1 -count=1 -v -timeout 30m -run '^(TestMainWithoutTheSQLKindCatalogTakesTaskAndWaitKinds|TestMigrationTaskPullRequestKindsAdmitsBothKindsAndItsWayBackDeletesTheirRows)$' ./internal/store/
step p7-selection python3 /work/tmp/sel.py '^(TestMainWithoutTheSQLKindCatalogTakesTaskAndWaitKinds|TestMigrationTaskPullRequestKindsAdmitsBothKindsAndItsWayBackDeletesTheirRows)$' /work/out/logs/p7-upgrade.out ./internal/store/
step exact-rollback-page git grep -n 20261208231848_step_run_waits -- docs/rollbacks/20261208231848_step_run_waits.md
git status --porcelain
[ -z "$(git status --porcelain)" ] || failed=1
printf 'ALL-DONE exit=%s\n' "$failed"
exit "$failed"
