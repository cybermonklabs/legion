# Source in the replay subprocess. The URI is read from its environment, never argv.
# libpq takes a database name in PGDATABASE, not a URI. Decode the rig's small URI
# surface without eval, stderr containing inputs, or a credential file.
d7_replay_libpq() {
  local -a cfg
  mapfile -d '' -t cfg < <(python3 -c '
import os, sys
from urllib.parse import parse_qsl, unquote, urlsplit
try:
    uri = urlsplit(os.environ["D7_REPLAY_PG_URL"])
    options = parse_qsl(uri.query, keep_blank_values=True, strict_parsing=True)
    if uri.scheme not in ("postgres", "postgresql") or uri.hostname not in ("localhost", "127.0.0.1", "::1") or uri.fragment:
        raise ValueError()
    if len(options) != len(dict(options)) or any(k not in ("sslmode", "connect_timeout") for k, _ in options):
        raise ValueError()
    opts = dict(options)
    if "sslmode" in opts and opts["sslmode"] not in ("disable", "allow", "prefer", "require", "verify-ca", "verify-full"):
        raise ValueError()
    timeout = opts.get("connect_timeout")
    if timeout is not None and not (timeout.isascii() and timeout.isdigit()):
        raise ValueError()
    db = unquote(uri.path.removeprefix("/"))
    if not db or "/" in db:
        raise ValueError()
    values = (uri.hostname, str(uri.port or ""), unquote(uri.username) if uri.username is not None else os.getenv("PGUSER", ""),
              unquote(uri.password) if uri.password is not None else os.getenv("PGPASSWORD", ""), db,
              opts.get("sslmode", ""), opts.get("connect_timeout", ""))
    if any("\0" in v for v in values):
        raise ValueError()
except (KeyError, ValueError):
    sys.exit(1)
sys.stdout.buffer.write(("\0".join(values) + "\0").encode())
' 2>/dev/null)
  ((${#cfg[@]} == 7)) || return 1
  unset PGHOSTADDR PGSERVICE PGSERVICEFILE
  export PGHOST=${cfg[0]} PGUSER=${cfg[2]} PGPASSWORD=${cfg[3]} PGDATABASE=${1:-${cfg[4]}}
  if [[ -n ${cfg[1]} ]]; then export PGPORT=${cfg[1]}; fi
  if [[ -n ${cfg[5]} ]]; then export PGSSLMODE=${cfg[5]}; fi
  if [[ -n ${cfg[6]} ]]; then export PGCONNECT_TIMEOUT=${cfg[6]}; fi
}
