#!/usr/bin/env bash
here=$(cd "$(dirname "$0")" && pwd); root=$(cd "$here/.." && pwd); cd "$root/packages/envoy" || exit 1
export BROKER_TEST_DATABASE_URL="${BROKER_TEST_DATABASE_URL:-$LEGION_TEST_PG_DSN}"
run() { go test -count=1 -timeout 8m -v -run 'List|Path|Session|Actor|Login|Refus' "$2" >/tmp/package.log 2>&1; echo "PACKAGE $1 $2: go test exit $?"
  grep -E '^ *--- FAIL|^(FAIL|ok|panic)|cannot use|undefined|declared and not used' /tmp/package.log | cut -c1-300 | head -20; }
while read -r name package; do
  run none "$package"
  patch -d "$root" -p1 --no-backup-if-mismatch <"$here/nats-session-list-$name.patch" >/dev/null || { echo "PACKAGE $name: DOES NOT APPLY"; continue; }
  run "$name" "$package"
  patch -d "$root" -p1 -R --no-backup-if-mismatch <"$here/nats-session-list-$name.patch" >/dev/null || { echo "PACKAGE $name: NOT TAKEN BACK"; exit 1; }
done <<'L'
answer-names-the-projects ./internal/cipher/oauth/
client-stops-dialling ./natscred/
number-compared ./internal/cipher/natscallout/
daemon-compared ./internal/cipher/natscallout/
scopes-compared-beside-the-access ./internal/cipher/natscallout/
emptied-at-each-change ./internal/cipher/sessionpath/
L
echo "PACKAGES DONE"
