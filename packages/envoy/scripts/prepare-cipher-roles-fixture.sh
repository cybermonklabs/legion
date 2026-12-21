#!/usr/bin/env bash
# Prepare only an isolated disposable Cipher roles fixture, never a deployment.
# The internal policy reader validates the entire canonical inventory before any
# connection. It generates SQL from the same policy/template as database-rights.
set -eo pipefail
# A caller's xtrace must not print the administrator URL or its password.
{ set +x; } 2>/dev/null

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source-path=SCRIPTDIR source=lib/pg-url.sh
. "$SCRIPT_DIR/lib/pg-url.sh"

usage() {
  printf '%s\n' 'usage: prepare-cipher-roles-fixture.sh --admin-dsn-env NAME --inventory FILE --old-login NAME --migrate-login NAME --serving-login NAME' >&2
  exit 2
}

admin_env='' inventory='' old='' migrate='' serving=''
while (($#)); do
  (($# >= 2)) || usage
  case "$1" in
    --admin-dsn-env) [[ -z "$admin_env" ]] || usage; admin_env="$2" ;;
    --inventory) [[ -z "$inventory" ]] || usage; inventory="$2" ;;
    --old-login) [[ -z "$old" ]] || usage; old="$2" ;;
    --migrate-login) [[ -z "$migrate" ]] || usage; migrate="$2" ;;
    --serving-login) [[ -z "$serving" ]] || usage; serving="$2" ;;
    *) usage ;;
  esac
  shift 2
done
[[ "$admin_env" =~ ^[A-Za-z_][A-Za-z0-9_]*$ && -n "$inventory" && -n "$old" && -n "$migrate" && -n "$serving" ]] || usage
[[ "$admin_env" != OMP_SESSION_SQL_DSN_FILE && -n "${!admin_env}" ]] || usage
for program in python3 psql; do
  command -v "$program" >/dev/null || { printf 'cipher roles fixture: required program %s is missing\n' "$program" >&2; exit 2; }
done

# Validation must finish before psql starts, not race it on the left of a pipe.
# This SQL contains no credentials and exists only in this process's memory.
if ! sql="$(python3 "$SCRIPT_DIR/../internal/cipher/store/roles_generate.py" \
  --admin-dsn-env "$admin_env" --inventory "$inventory" \
  --old-login "$old" --migrate-login "$migrate" --serving-login "$serving")"; then
  exit 2
fi

# Reuse storetest's server-wide template lock on the postgres control database.
# Keep that session alive while a separate psql prepares the fixture database;
# an advisory lock on the fixture database would not serialize other binaries.
coproc RIGHTS_TEMPLATE_LOCK {
  pg_url_run "${!admin_env}" psql -X -qAt -v ON_ERROR_STOP=1 -c '\connect postgres' -f -
}
lock_pid="$RIGHTS_TEMPLATE_LOCK_PID"
lock_original_input="${RIGHTS_TEMPLATE_LOCK[1]}"
lock_original_output="${RIGHTS_TEMPLATE_LOCK[0]}"
exec {lock_input}>&"${RIGHTS_TEMPLATE_LOCK[1]}"
exec {lock_output}<&"${RIGHTS_TEMPLATE_LOCK[0]}"
exec {lock_original_input}>&-
exec {lock_original_output}<&-
release_lock() {
  exec {lock_input}>&-
  exec {lock_output}<&-
  wait "$lock_pid"
}
trap release_lock EXIT
printf '%s\n' "select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('envoy broker storetest template'));" '\echo cipher_roles_lock_ready' >&"$lock_input"
locked=''
while IFS= read -r line <&"$lock_output"; do
  if [[ "$line" == cipher_roles_lock_ready ]]; then locked=yes; break; fi
done
[[ "$locked" == yes ]] || { printf '%s\n' 'cipher roles fixture: control-database template lock failed' >&2; exit 1; }
pg_url_run "${!admin_env}" psql -X -q -v ON_ERROR_STOP=1 -f - <<<"$sql"
printf '%s\n' 'cipher roles fixture: prepared current-source rights; released-image compatibility remains a separate required proof'
