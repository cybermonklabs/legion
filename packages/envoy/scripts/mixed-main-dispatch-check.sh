#!/usr/bin/env bash
set -euo pipefail
set +x
umask 077

root=$(pwd -P)
old_root=${RT_SECOND_ROOT:?the build service must supply the exact older checkout}
old_commit=${1:?supply the older Dispatch commit}
[[ $(git -C "$old_root" rev-parse HEAD) == "$old_commit" ]] || {
  echo 'The second checkout differs from the requested Dispatch commit' >&2
  exit 1
}
work=$(mktemp -d)
stack_pid=''
dispatch_pid=''
cleanup() {
  if [[ -n "$dispatch_pid" ]]; then
    kill -CONT "$dispatch_pid" 2>/dev/null || true
  fi
  if [[ -n "$stack_pid" ]]; then
    kill -TERM "$stack_pid" 2>/dev/null || true
    wait "$stack_pid" 2>/dev/null || true
  fi
}
trap cleanup EXIT

(
  cd "$old_root/packages/envoy"
  go build -o "$work/old-dispatch" ./cmd/dispatch
)
(
  cd "$root/packages/envoy"
  go build -o "$work/new-broker" ./cmd/cipherd
)
printf 'Dispatch built from %s\nBroker built from %s\n' "$old_commit" "$(git rev-parse HEAD)"
/work/bin/rt-npm-cache bun install --frozen-lockfile
bun_bin=$(command -v bun)

scripts="$root/packages/envoy/scripts"
source "$scripts/lib/rig-banner.sh"
source "$scripts/lib/pg-url.sh"
stack=$(mktemp "$scripts/.mixed-dev-stack.XXXXXXXX")
state="$work/state"
access_lib="$work/access-stack.sh"
stack_log="$work/stack.log"

# Use the normal projected account and real access routes without the separate secret-proxy stand-in.
python3 - "$scripts" "$stack" "$access_lib" <<'PY'
from pathlib import Path
import sys

scripts, stack, access = map(Path, sys.argv[1:])

def replace_once(source, old, new):
    if source.count(old) != 1:
        raise SystemExit(f'Expected one matching fixture line: {old}')
    return source.replace(old, new)

source = (scripts / 'dev-stack.sh').read_text()
source = replace_once(source, '  required_tools+=(docker)\n', '  :\n')
source = replace_once(source, '"$SCRIPT_DIR/lib/project-access-stack.sh"', '"$MIXED_ACCESS_STACK"')
source = replace_once(source, 'echo "dev-stack: dispatch $DISPATCH_URL" >&2\n',
    'echo "dev-stack: dispatch $DISPATCH_URL" >&2\n'
    'printf \'%s\\n\' "$BROKER_DB" "$DISPATCH_DB" "$DISPATCH_PID" "$BROKER_ACCESS_TOKEN_FILE" >"$MIXED_CHECK_STATE"\n')
stack.write_text(source)

source = (scripts / 'lib/project-access-stack.sh').read_text()
source = replace_once(source, '    # shellcheck source=lib/airlock-stack.sh\n',
    '    return 0\n    # shellcheck source=lib/airlock-stack.sh\n')
source = replace_once(source, 'project_access_proxy_check() {\n', 'project_access_proxy_check() {\n  return 0\n')
access.write_text(source)
PY

admin_url=${LEGION_TEST_PG_DSN:-${DISPATCH_TEST_DATABASE_URL:?the build service must provide PostgreSQL}}
LEGION_TEST_PG_DSN="$admin_url" MIXED_CHECK_STATE="$state" MIXED_ACCESS_STACK="$access_lib" \
  bash "$stack" --project-access --broker-bin "$work/new-broker" --dispatch-bin "$work/old-dispatch" \
  >"$stack_log" 2>&1 &
stack_pid=$!
deadline=$((SECONDS + 900))
while ! rig_banner_complete "$stack_log" "${DEV_STACK_BANNER[@]}"; do
  if ! kill -0 "$stack_pid" 2>/dev/null || ((SECONDS >= deadline)); then
    echo 'The pinned Dev Stack did not reach readiness' >&2
    exit 1
  fi
  sleep 1
done

banner_value() { rig_banner_value "$stack_log" "${DEV_STACK_BANNER[@]}" "$1"; }
mapfile -t fixture <"$state"
[[ ${#fixture[@]} -eq 4 && ${fixture[0]} == dev_stack_broker_* && ${fixture[1]} == dev_stack_dispatch_* \
  && ${fixture[2]} =~ ^[0-9]+$ && -s ${fixture[3]} ]]
dispatch_pid=${fixture[2]}
project_token=${fixture[3]}
[[ "$admin_url" =~ ^(postgres(ql)?://[^/?]+)/[^/?]*(\?.*)?$ ]]
broker_db_url="${BASH_REMATCH[1]}/${fixture[0]}${BASH_REMATCH[3]:-}"
dispatch_db_url="${BASH_REMATCH[1]}/${fixture[1]}${BASH_REMATCH[3]:-}"
person=$(banner_value DEV_STACK_PRIV_OWNER)
project=$(banner_value DEV_STACK_PRIV_PROJECT)
broker_url=$(banner_value AGENT_SECRETS_URL)
dispatch_url=$(banner_value DISPATCH_URL)
[[ -n "$person" && -n "$project" && "$broker_url" == http://127.0.0.1:* && "$dispatch_url" == http://127.0.0.1:* ]]

pg_url_run "$dispatch_db_url" psql -q -v ON_ERROR_STOP=1 -v "person=$person" -v "project=$project" <<'SQL'
INSERT INTO people (email, member_kind) VALUES (:'person', 'full')
  ON CONFLICT (email) DO UPDATE SET member_kind = excluded.member_kind;
INSERT INTO projects (key, name, default_assignee, owner, visibility)
  VALUES (:'project', :'project', :'person', :'person', 'public')
  ON CONFLICT (key) DO UPDATE SET owner = excluded.owner, visibility = excluded.visibility;
SQL
pg_url_run "$broker_db_url" psql -q -v ON_ERROR_STOP=1 -v "person=$person" <<'SQL'
INSERT INTO person_member_kind (person, member_kind, as_of) VALUES (:'person', 'full', now() - interval '2 hours');
SQL

python3 - "$dispatch_url" "$project_token" "$person" <<'PY'
from datetime import datetime
import json
from pathlib import Path
import sys
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen

origin, projection, person = sys.argv[1:]
token = Path(projection).read_text().strip()
if not token:
    raise SystemExit('The projected Dispatch account token is empty')
for version in ('v1', 'v2'):
    route = f'{origin}/api/{version}/access/person?{urlencode({"person": person})}'
    try:
        with urlopen(route, timeout=5):
            raise SystemExit(f'{version}: Dispatch accepted a request with no projected account')
    except HTTPError as error:
        if error.code not in (401, 403):
            raise SystemExit(f'{version}: unexpected status {error.code} for the missing account') from None
    with urlopen(Request(route, headers={'Authorization': f'Bearer {token}'}), timeout=5) as reply:
        body = json.load(reply)
    if (body.get('person') != person or body.get('member_kind') != 'full' or body.get('held') is not False
        or 'member_kind_as_of' in body or datetime.fromisoformat(body['as_of']).year <= 1):
        raise SystemExit(f'{version}: the exact old Dispatch did not produce the expected legacy response')
    print(f'{version}: access account admitted; live full kind and legacy timestamp observed')
PY

stack_dir=$(banner_value DEV_STACK_DIR)
[[ -x "$stack_dir/bin/agent-secrets" ]]
mkdir "$work/home" "$work/run" "$work/keys" "$work/signins" "$work/client-state"
trade_env=(PATH="$stack_dir/bin:$PATH" HOME="$work/home" XDG_RUNTIME_DIR="$work/run"
  XDG_STATE_HOME="$work/client-state" AGENT_SECRETS_URL="$broker_url"
  AGENT_SECRETS_KEY_DIR="$work/keys" AGENT_SECRETS_SIGNIN_DIR="$work/signins" AGENT_SECRETS_HELPER_SOCK=
  AGENT_SECRETS_MACHINE_IDENTITY=kubernetes AGENT_SECRETS_SESSION="$(banner_value DEV_STACK_PRIV_SESSION)"
  AGENT_SECRETS_MACHINE_TOKEN_FILE="$(banner_value DEV_STACK_PRIV_EXCHANGE_TOKEN_FILE)"
  AGENT_SECRETS_ACCOUNT_TOKEN_FILE="$(banner_value AGENT_SECRETS_ACCOUNT_TOKEN_FILE)")
trade() { env -i "${trade_env[@]}" "$bun_bin" "$root/packages/cipher-client/scripts/print-trade.ts"; }
live_status=0
trade >"$work/live.json" 2>"$work/live.err" || live_status=$?
if ((live_status != 0)); then
  printf 'The healthy mixed-version token trade failed with exit %s\n' "$live_status" >&2
  python3 - "$work/live.err" "$(banner_value DEV_STACK_PRIV_EXCHANGE_TOKEN_FILE)" \
    "$(banner_value AGENT_SECRETS_ACCOUNT_TOKEN_FILE)" <<'PY'
from pathlib import Path
import re
import sys

text = Path(sys.argv[1]).read_text(errors='replace')
for token_file in sys.argv[2:]:
    token = Path(token_file).read_text().strip()
    if token:
        text = text.replace(token, '[redacted]')
text = re.sub(r'(?i)Bearer\s+\S+|[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}', '[redacted]', text)
for line in text.splitlines():
    if line.startswith(('print-trade:', 'error:')):
        print(line[:350], file=sys.stderr)
PY
  exit 1
fi
jq -e --arg person "$person" --arg project "$project" \
  '.active and .person == $person and .project_scope == "named" and .projects == [$project]' "$work/live.json" >/dev/null
kept_count=$(pg_url_run "$broker_db_url" psql -qAt -v ON_ERROR_STOP=1 -v "person=$person" <<'SQL'
SELECT count(*) FROM person_member_kind WHERE person = :'person';
SQL
)
[[ "$kept_count" == 0 ]] || { echo 'The legacy reply did not clear the seeded saved member kind' >&2; exit 1; }
echo 'The real broker traded and introspected the named token, then had no saved member kind'

kill -STOP "$dispatch_pid"
trade_status=0
trade >"$work/outage.json" 2>"$work/outage.err" || trade_status=$?
if ((trade_status != 3)) || [[ -s "$work/outage.json" ]] || ! grep -Eq 'temporarily_unavailable|Dispatch could not be asked' "$work/outage.err"; then
  echo 'Expected the same trade to receive a retryable refusal while Dispatch was stopped' >&2
  exit 1
fi
echo 'The real broker refused the new named token with Dispatch stopped and no saved full kind'
