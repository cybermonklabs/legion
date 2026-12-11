#!/usr/bin/env bash
# Bootstrap an administrator-created empty development/CI database, never a deployment.
# Disable inherited tracing before any process reads connection credentials.
{ set +x; } 2>/dev/null
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
exec python3 - "$SCRIPT_DIR" "$@" <<'PY'
import argparse
import importlib.util
import json
import os
from pathlib import Path
import re
import secrets
import shutil
import signal
import stat
import subprocess
import sys
import tempfile
from urllib.parse import quote, unquote

sys.dont_write_bytecode = True
os.umask(0o077)
SCRIPT_DIR = Path(sys.argv[1])
OUTPUTS = ("migration-url", "serving-url", "cleanup.sql")


class BootstrapError(Exception):
    pass


# pg-url.sh passes the password-free URL as psql's connection argument and
# supplies its password through PGPASSWORD. No shell command, psql error or SQL
# is logged: server error CONTEXT can repeat CREATE ROLE's expanded password.
PSQL = r'''
{ set +x; } 2>/dev/null
. "$1/lib/pg-url.sh"
admin_env="$2"
pg_url_run "${!admin_env}" psql -X -qAtw -v ON_ERROR_STOP=1 -v ECHO=none -v VERBOSITY=terse
'''


class Psql:
    def __init__(self, admin_env, environment):
        self.process = subprocess.Popen(
            ["bash", "-c", PSQL, "cipher-roles-bootstrap", str(SCRIPT_DIR), admin_env],
            env=environment, stdin=subprocess.PIPE, stdout=subprocess.PIPE,
            stderr=subprocess.DEVNULL, text=True, start_new_session=True,
        )

    def __enter__(self):
        return self

    def send(self, sql):
        try:
            self.process.stdin.write(sql)
            self.process.stdin.flush()
        except (BrokenPipeError, OSError):
            raise BootstrapError("administrator connection failed; no capability files published") from None

    def until(self, marker, failure):
        rows = []
        for line in self.process.stdout:
            line = line.rstrip("\n")
            if line == marker:
                return rows
            rows.append(line)
        raise BootstrapError(failure)

    def __exit__(self, *_):
        # EOF makes psql roll back an uncommitted transaction and releases the
        # postgres session's template lock. Bound teardown even on server loss.
        try:
            self.process.stdin.close()
        except (BrokenPipeError, OSError):
            pass
        try:
            self.process.wait(timeout=5)
        except subprocess.TimeoutExpired:
            try:
                os.killpg(self.process.pid, signal.SIGTERM)
            except ProcessLookupError:
                pass
            try:
                self.process.wait(timeout=5)
            except subprocess.TimeoutExpired:
                try:
                    os.killpg(self.process.pid, signal.SIGKILL)
                except ProcessLookupError:
                    pass
                self.process.wait()
        self.process.stdout.close()


def login_url(raw, login, password):
    # libpq percent-decodes query values but does NOT map '+' to a space. Keep
    # unrelated pairs byte-for-byte, including repeats, order and empty pairs.
    scheme, _, rest = raw.partition("://")
    head, question, query = rest.partition("?")
    authority, slash, database = head.partition("/")
    authority = authority.split("@", 1)[-1]
    pairs = query.split("&") if question else []
    kept = [pair for pair in pairs
            if unquote(pair.partition("=")[0], errors="strict") not in ("user", "password")]
    suffix = "?" + "&".join(kept) if kept else ""
    return (scheme + "://" + quote(login, safe="") + ":" + quote(password, safe="")
            + "@" + authority + slash + database + suffix)


def stage_file(directory, name, content):
    path = directory / name
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_EXCL, 0o600)
    with os.fdopen(fd, "w", encoding="utf-8", newline="\n") as stream:
        stream.write(content)
        stream.flush()
        os.fsync(stream.fileno())
    return path


def interrupted(signum, _frame):
    raise BootstrapError("interrupted; no successful bootstrap was published")


def main():
    parser = argparse.ArgumentParser(
        description="Bootstrap fixed roles and distinct LOGINs in a fresh empty fixture database.")
    parser.add_argument("--admin-dsn-env", required=True)
    parser.add_argument("--inventory", required=True)
    parser.add_argument("--out", required=True)
    args = parser.parse_args(sys.argv[2:])
    if (not re.fullmatch(r"[A-Za-z_][A-Za-z0-9_]*", args.admin_dsn_env)
            or args.admin_dsn_env == "OMP_SESSION_SQL_DSN_FILE"):
        parser.error("--admin-dsn-env must name the fixture administrator URL environment variable")
    for program in ("bash", "psql"):
        if shutil.which(program) is None:
            parser.error("required program is missing: " + program)

    spec = importlib.util.spec_from_file_location(
        "cipher_roles_generate", SCRIPT_DIR / "../internal/cipher/store/roles_generate.py")
    rights = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(rights)
    # This must finish before either psql process starts, not on a pipe to psql.
    try:
        policy = rights.validated_inventory(args.inventory)
    except (OSError, ValueError, KeyError, TypeError):
        parser.error("inventory must be the complete canonical database-rights output from this checkout")

    raw = os.environ.get(args.admin_dsn_env, "")
    if not raw.startswith(("postgres://", "postgresql://")) or any(c in raw for c in "\r\n\0"):
        parser.error("the named environment variable must hold one PostgreSQL fixture URL")

    out_fd = os.open(args.out, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
    published = []
    commit_sent = False
    committed = False
    try:
        info = os.fstat(out_fd)
        if info.st_uid != os.geteuid() or stat.S_IMODE(info.st_mode) & 0o077:
            parser.error("--out must be a caller-owned private directory (mode 0700 or stricter)")
        for name in OUTPUTS:
            try:
                os.stat(name, dir_fd=out_fd, follow_symlinks=False)
            except FileNotFoundError:
                continue
            parser.error("--out already contains a capability or cleanup file")

        migrate = "cipher_fixture_migrate_" + secrets.token_hex(12)
        serving = "cipher_fixture_serving_" + secrets.token_hex(12)
        migrate_password, serving_password = secrets.token_urlsafe(32), secrets.token_urlsafe(32)
        migrate_url = login_url(raw, migrate, migrate_password)
        serving_url = login_url(raw, serving, serving_password)
        environment = os.environ.copy()
        password_env = "CIPHER_FIXTURE_PASSWORD_" + secrets.token_hex(12)
        environment[password_env + "_M"] = migrate_password
        environment[password_env + "_S"] = serving_password
        marker = "cipher_fixture_ready_" + secrets.token_hex(12)

        # Files are staged privately before publication. Publish all three while
        # the SQL transaction can still roll back; callers consume them only
        # after this command exits successfully. A failure removes only our links.
        with tempfile.TemporaryDirectory(prefix=".cipher-roles-", dir=args.out) as scratch:
            with Psql(args.admin_dsn_env, environment) as control:
                control.send("\\connect postgres\n"
                             "select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('envoy broker storetest template'));\n"
                             "\\echo " + marker + "\n")
                control.until(marker, "postgres control-database template lock failed")
                with Psql(args.admin_dsn_env, environment) as fixture:
                    fixture.send("\\getenv migration_password " + password_env + "_M\n"
                                 "\\getenv serving_password " + password_env + "_S\n"
                                 + rights.fresh_fixture_sql(policy, migrate, serving)
                                 + "\\echo " + marker + "\n")
                    rows = fixture.until(marker,
                        "database preparation refused: check the fresh public schema, safe fixed roles and administrator rights; transaction rolled back")
                    database = json.loads(rows[-1])["database"]
                    contents = (migrate_url + "\n", serving_url + "\n",
                                rights.fresh_fixture_cleanup_sql(database, migrate, serving))
                    for name, content in zip(OUTPUTS, contents):
                        source = stage_file(Path(scratch), name, content)
                        # link is exclusive: never replace another caller's file.
                        os.link(source, name, dst_dir_fd=out_fd, follow_symlinks=False)
                        published.append(name)
                    commit_sent = True
                    fixture.send("commit;\n\\echo " + marker + "\n")
                    fixture.until(marker, "administrator transaction did not confirm COMMIT; no capability files published")
                    committed = True
        print("cipher roles bootstrap: prepared; run explicit migrate before serving")
    finally:
        if not committed:
            if commit_sent:
                # COMMIT may have reached the server before the failure or signal: drop
                # whatever LOGINs it made before the cleanup file that names them goes.
                try:
                    with Psql(args.admin_dsn_env, environment) as cleanup:
                        cleanup.send(contents[2])
                except (BootstrapError, OSError):
                    pass
            for name in published:
                os.unlink(name, dir_fd=out_fd)
        os.close(out_fd)


signal.signal(signal.SIGTERM, interrupted)
signal.signal(signal.SIGINT, interrupted)
try:
    main()
except BootstrapError as error:
    print("cipher roles bootstrap: " + str(error), file=sys.stderr)
    sys.exit(1)
except (OSError, ValueError, KeyError, TypeError, IndexError):
    # Neither URL parsers nor subprocess errors may echo credential-bearing input.
    print("cipher roles bootstrap: invalid fixture input or private output operation failed", file=sys.stderr)
    sys.exit(2)
PY
