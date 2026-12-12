#!/usr/bin/env bash
# production.sh - one read-only statement against Dispatch's database, for production.ts.
#
#   bash production.sh <answer.tsv> [name=value]... < statement.sql
#
# It runs the statement on standard input with each name=value as a psql variable and writes the
# answer to <answer.tsv>: unaligned, tuples only, one row a line, tab-separated. It prints nothing
# but a failure's SQLSTATE: psql runs with VERBOSITY sqlstate, so no message, value or statement
# text reaches the output. It exits 0, 1 on a failure, or 4 on a statement timeout (SQLSTATE
# 57014), where production.ts stops the run.
#
# Each statement is one psql run of the command of theorem-labs/agent-infra
# legion/references/reads.md, "Dispatch's database", unchanged but for the unaligned,
# tuples-only output, the error verbosity and the psql variables: it takes a token of the
# read-only login, gives it to psql in a pgpass file a trap removes, and runs the statement in one
# transaction opened read-only. Only an INFRA pod that runs as INFRA's pod account may take that
# login. production.ts runs one statement at a time, so the run holds one connection at a time.
#
# ENGINE_PARITY_DATABASE_URL, where set, names a scratch database (a libpq connection string) to
# read in place of production, with the same statement in the same read-only transaction and no
# token: the test of this read against a database migrated and seeded for it.
set -euo pipefail

answer=${1:?usage: production.sh <answer.tsv> [name=value]... < statement.sql}
shift
statement=$(cat)
variables=()
for pair in "$@"; do variables+=(-v "$pair"); done

# The SQLSTATE of a failed statement, from psql's terse error line ("psql:<stdin>:3: ERROR:  57014");
# nothing else of it. A failure to connect has no such line. ENGINE_PARITY_STEP_LOGS, which only a
# test against a scratch database sets, keeps psql's own error output there.
sqlstate() {
  sed -nE 's/^(psql:[^ ]+ )?(ERROR|FATAL): +([0-9A-Z]{5})$/\3/p' "$answer.err" | head -n 1
}

fail() {
  local code
  code=$(sqlstate)
  if [ -n "${ENGINE_PARITY_STEP_LOGS:-}" ] && [ -n "${ENGINE_PARITY_DATABASE_URL:-}" ]; then
    cp "$answer.err" "$ENGINE_PARITY_STEP_LOGS/statement.err"
  fi
  rm -f "$answer.err"
  echo "production.sh: the read failed${code:+: SQLSTATE $code}" >&2
  if [ "$code" = 57014 ]; then exit 4; fi
  exit 1
}

if [ -n "${ENGINE_PARITY_DATABASE_URL:-}" ]; then
  psql -X -q -w -A -t -F "$(printf '\t')" -v ON_ERROR_STOP=1 -v VERBOSITY=sqlstate "${variables[@]}" \
    --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "$ENGINE_PARITY_DATABASE_URL" \
    > "$answer" 2> "$answer.err" <<< "$statement" || fail
  rm -f "$answer.err"
  exit 0
fi

for attempt in 1 2 3 4 5 6; do
  if bash -s "${variables[@]}" > "$answer" 2> "$answer.err" <<DISPATCH_READ; then
umask 077
unset PGPASSWORD
set -o pipefail
d=\$(mktemp -d) || exit 1
trap 'rm -rf "\$d"' EXIT
curl -sSf -H 'Metadata-Flavor: Google' "http://\${GCE_METADATA_HOST:-metadata.google.internal}/computeMetadata/v1/instance/service-accounts/default/token" \\
  | jq -r '"Authorization: Bearer " + .access_token' \\
  | curl -sSf -X POST -H @- -H 'Content-Type: application/json' \\
      -d '{"scope":["https://www.googleapis.com/auth/sqlservice.login"]}' \\
      https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/legion-dispatch-read@theorem-agent-infra.iam.gserviceaccount.com:generateAccessToken \\
  | jq -r '"*:*:*:*:" + .accessToken' > "\$d/pgpass" || exit 1
PGPASSFILE=\$d/pgpass psql -X -q -w -A -t -F "\$(printf '\t')" -v ON_ERROR_STOP=1 -v VERBOSITY=sqlstate "\$@" --single-transaction -c 'SET TRANSACTION READ ONLY' -f - "host=10.54.0.3 port=5432 dbname=dispatch user=legion-dispatch-read@theorem-agent-infra.iam sslmode=require" <<'DISPATCH_QUERY_END'
$statement
DISPATCH_QUERY_END
DISPATCH_READ
    rm -f "$answer.err"
    exit 0
  fi
  # Two pods' reads at once pass the login's connection limit: wait and read again.
  if [ "$(sqlstate)" = 53300 ] || grep -q 'too many connections' "$answer.err"; then
    sleep 31
    continue
  fi
  fail
done
echo "production.sh: the login's connections stayed taken" >&2
rm -f "$answer.err"
exit 1
