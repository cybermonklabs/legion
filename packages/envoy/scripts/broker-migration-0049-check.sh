#!/usr/bin/env bash
set -euo pipefail
set +x
umask 077

root=$(pwd -P)
older=${RT_SECOND_ROOT:?the build service must provide the old source tree}
old_commit=${1:?supply the older broker commit}
[[ $(git -C "$older" rev-parse HEAD) == "$old_commit" ]]
source "$root/packages/envoy/scripts/lib/pg-url.sh"
admin=${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:?the build service must provide PostgreSQL}}
[[ "$admin" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]
base=${BASH_REMATCH[1]}
options=${BASH_REMATCH[3]:-}
prior="$base/infra4143_migration_prior$options"
clean="$base/infra4143_migration_clean$options"
pg_url_run "$admin" psql -q -v ON_ERROR_STOP=1 <<'SQL'
CREATE DATABASE infra4143_migration_prior;
CREATE DATABASE infra4143_migration_clean;
SQL

work=$(mktemp -d)
probe() {
  local tree=$1 binary=$2 source_dir
  source_dir=$(mktemp -d "$tree/packages/envoy/internal/migrationprobe.XXXXXXXX")
  cat >"$source_dir/main.go" <<'GO'
package main

import (
    "context"
    "fmt"
    "os"
    "time"

    "github.com/sjawhar/envoy/internal/cipher/store"
)

func main() {
    ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
    defer cancel()
    opened, err := store.Open(ctx, os.Getenv("MIGRATION_PROBE_DSN"))
    if err != nil {
        fmt.Fprintf(os.Stderr, "open fixture store: %T\n", err)
        os.Exit(1)
    }
    defer opened.Close()
    if err := opened.Migrate(ctx); err != nil {
        fmt.Fprintf(os.Stderr, "migrate fixture store: %v\n", err)
        os.Exit(1)
    }
}
GO
  (cd "$tree/packages/envoy" && go build -o "$binary" "./internal/${source_dir##*/}")
}
probe "$older" "$work/older"
probe "$root" "$work/current"

MIGRATION_PROBE_DSN="$prior" "$work/older"
old_hash=$(sha256sum "$older/packages/envoy/internal/cipher/store/migrations/0049_person_standing.up.sql")
old_hash=${old_hash%% *}
read_49() {
  pg_url_run "$1" psql -qAt -v ON_ERROR_STOP=1 <<'SQL'
SELECT concat_ws('|', applied_at::text, checksum, applied_checksum)
FROM broker_schema_migrations WHERE version = 49;
SQL
}
before=$(read_49 "$prior")
[[ "$before" == *"|$old_hash|$old_hash" ]] || { echo 'The prior broker did not record its original version 0049 checksum' >&2; exit 1; }
pg_url_run "$prior" psql -q -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO person_standing (person, held, answered_at) VALUES ('migration-probe@example.invalid', true, now());
SQL

pg_url_run "$prior" psql -q -v ON_ERROR_STOP=1 <<'SQL'
UPDATE broker_schema_migrations SET applied_checksum = repeat('0', 64) WHERE version = 49;
SQL
if MIGRATION_PROBE_DSN="$prior" "$work/current" >"$work/bad-identity.log" 2>&1; then
  echo 'The runner accepted an unrecognized version 0049 applied checksum' >&2
  exit 1
fi
grep -q 'version 49 .*text applied' "$work/bad-identity.log"
echo 'Version 0049 rejected an unrecognized applied checksum'
pg_url_run "$prior" psql -q -v ON_ERROR_STOP=1 -v "old_hash=$old_hash" <<'SQL'
UPDATE broker_schema_migrations SET applied_checksum = :'old_hash' WHERE version = 49;
SQL

MIGRATION_PROBE_DSN="$prior" "$work/current"
MIGRATION_PROBE_DSN="$clean" "$work/current"
now_hash=$(sha256sum "$root/packages/envoy/internal/cipher/store/migrations/0049_person_standing.up.sql")
now_hash=${now_hash%% *}
[[ "$old_hash" != "$now_hash" ]]
after=$(read_49 "$prior")
created=$(read_49 "$clean")
[[ "$before" == "$after" ]] || { echo 'Version 0049 did not preserve the older recorded application' >&2; exit 1; }
[[ "$created" == *"|$old_hash|$old_hash" ]] || { echo 'The clean database did not record the compatible version 0049 identity' >&2; exit 1; }
standing=$(pg_url_run "$prior" psql -qAt -v ON_ERROR_STOP=1 <<'SQL'
SELECT held FROM person_standing WHERE person = 'migration-probe@example.invalid';
SQL
)
[[ "$standing" == t ]]
printf 'Version 0049 reconciled the prior %s migration and preserved its hold row\n' "$old_commit"
printf 'Version 0049 applied on the empty database and recorded the prior compatible identity\n'
