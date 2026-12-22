#!/usr/bin/env bash
# The local replay's restore of its seed dump (replay.sh, restore_replay_seed), with stand-ins for
# stack.sh's helpers and for pg_restore: no PostgreSQL. pg_restore loads every table's rows before
# it makes the triggers, so the restore ends by marking every issue for the backlink count.
set -euo pipefail

here=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)
work=$(mktemp -d)
trap 'rm -rf -- "$work"' EXIT
ROOT=$work/root LOGS=$work/logs PGBIN=$work/pgbin
mkdir -p "$ROOT/replay" "$LOGS" "$PGBIN"
# restore_replay_seed runs pg_restore under env -i with base_env, so the stand-in finds its log there.
base_env=(PATH="$PATH" RESTORE_TEST_CALLS="$work/calls")

note() { :; }
die() {
  printf 'die: %s\n' "$*" >&2
  exit 1
}
port() { echo 55999; }
pg_tool() { printf '%s/%s\n' "$1" "$2"; }
db_exists() { return 1; }
drop_prepared_templates() { :; }
sql() {
  printf 'sql %s %s\n' "$1" "$2" >>"$work/calls"
  if [ "$2" = 'select max(version) from public.schema_migrations' ]; then echo 121; fi
}
cat >"$PGBIN/pg_restore" <<'FAKE'
#!/usr/bin/env bash
printf 'pg_restore %s\n' "$*" >>"$RESTORE_TEST_CALLS"
FAKE
printf '#!/usr/bin/env bash\necho "postgres (PostgreSQL) 18.1"\n' >"$PGBIN/postgres"
chmod +x "$PGBIN/pg_restore" "$PGBIN/postgres"

# shellcheck source=packages/envoy/loadtest/replay.sh
. "$here/replay.sh"

jq -n '{seed: {dump_sha256: "fake-dump", migration: 121, check: {passed: true}, dispatch_commit: "fake-commit"}}' >"$work/manifest.json"
printf 'a fake dump\n' >"$work/part00"
restore_replay_seed "$work/manifest.json" "$work/part00"

mark="sql $REPLAY_SEED_DB do \$\$ begin if to_regprocedure('public.issue_backlink_mark_every_issue(text)') is not null then perform public.issue_backlink_mark_every_issue('restore'); end if; end \$\$"
restored=$(grep -n -- "^pg_restore .* -d $REPLAY_SEED_DB " "$work/calls" | cut -d: -f1) || restored=
marked=$(grep -nxF -- "$mark" "$work/calls" | cut -d: -f1) || marked=
if [ -z "$restored" ] || [ -z "$marked" ] || [ "$marked" -le "$restored" ]; then
  printf 'FAIL: the seed restore marks every issue for the backlink count after its pg_restore\n' >&2
  cat "$work/calls" >&2
  exit 1
fi
jq -e '.seed_dump_sha256 == "fake-dump" and .migration == 121' "$ROOT/replay/seed-restored.json" >/dev/null || {
  printf 'FAIL: the seed restore wrote no seed-restored.json of the fake dump\n' >&2
  exit 1
}
printf 'PASS: the seed restore marks every issue for the backlink count after its pg_restore\n'
