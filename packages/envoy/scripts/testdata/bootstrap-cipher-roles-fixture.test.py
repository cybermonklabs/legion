#!/usr/bin/env python3
"""Exercise the helper and real candidate migrate on one caller-owned empty fixture.

Requires PostgreSQL password authentication, a candidate broker executable, and
an already-created empty database. It neither creates nor drops the database,
changes shared fixed roles for negative controls, nor starts a serving process.
The caller drops this now-migrated fixture after the check.
The driver removes both URL capability files on success and failure, even when
database cleanup fails. Only credential-free inventory and cleanup SQL remain.
"""

import argparse
import json
import os
from pathlib import Path
import secrets
import stat
import subprocess
from urllib.parse import unquote, urlsplit

SCRIPTS = Path(__file__).resolve().parents[1]
PSQL = r'''
{ set +x; } 2>/dev/null
. "$1/lib/pg-url.sh"
pg_url_run "$CIPHER_BOOTSTRAP_SMOKE_DSN" psql -X -qAtw -v ON_ERROR_STOP=1 -v ECHO=none -v VERBOSITY=terse
'''


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def psql(url, sql, success=True):
    result = subprocess.run(
        ["bash", "-c", PSQL, "cipher-bootstrap-smoke", str(SCRIPTS)], input=sql,
        env=dict(os.environ, CIPHER_BOOTSTRAP_SMOKE_DSN=url), text=True, capture_output=True,
    )
    require((result.returncode == 0) == success, "PostgreSQL smoke assertion failed (connection details withheld)")
    return result.stdout.strip()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--admin-dsn-env", required=True)
    parser.add_argument("--broker", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    require(args.admin_dsn_env != "OMP_SESSION_SQL_DSN_FILE", "use only a private development/CI fixture")
    out = args.out.resolve()
    require(out.is_dir() and out.stat().st_uid == os.geteuid()
            and not stat.S_IMODE(out.stat().st_mode) & 0o077, "--out must be caller-owned and private")
    require(not any(out.iterdir()), "--out must start empty")
    os.umask(0o077)
    capabilities = out / "capabilities"
    capabilities.mkdir(mode=0o700)
    try:
        run_smoke(args, out, capabilities)
    finally:
        try:
            (capabilities / "migration-url").unlink(missing_ok=True)
        finally:
            (capabilities / "serving-url").unlink(missing_ok=True)
    print("bootstrap-cipher-roles-fixture: PostgreSQL smoke passed; caller must drop its fixture database")


def run_smoke(args, out, capabilities):
    admin = os.environ[args.admin_dsn_env]
    broker = str(args.broker.resolve())
    inventory = out / "rights.json"
    offline = subprocess.run([broker, "database-rights"], text=True, capture_output=True)
    require(offline.returncode == 0, "candidate database-rights failed")
    inventory.write_text(offline.stdout)

    def bootstrap(inventory_path):
        result = subprocess.run([
            "bash", str(SCRIPTS / "bootstrap-cipher-roles-fixture.sh"),
            "--admin-dsn-env", args.admin_dsn_env, "--inventory", str(inventory_path),
            "--out", str(capabilities),
        ], text=True, capture_output=True)
        require(admin not in result.stdout + result.stderr, "bootstrap printed its administrator URL")
        return result

    snapshot_sql = """select pg_catalog.json_build_object(
      'roles',(select json_agg(row(oid,rolname,rolsuper,rolinherit,rolcreaterole,rolcreatedb,rolcanlogin,rolreplication,rolbypassrls) order by oid) from pg_roles),
      'memberships',(select json_agg(m order by roleid,member,grantor) from pg_auth_members m),
      'database',(select row(datdba,datacl)::text from pg_database where datname=current_database()),
      'schema',(select row(nspowner,nspacl)::text from pg_namespace where nspname='public'));"""
    before = psql(admin, snapshot_sql)
    invalid = out / "noncanonical-rights.json"
    invalid.write_text(offline.stdout + " ")
    require(bootstrap(invalid).returncode != 0, "noncanonical inventory was accepted")
    require(not any(capabilities.iterdir()), "inventory refusal published output")
    require(psql(admin, snapshot_sql) == before, "inventory refusal changed roles or ACLs")

    # The helper must refuse populated fixtures without taking over their objects.
    sentinel = "bootstrap_refusal_" + secrets.token_hex(8)
    psql(admin, """do $$ begin
      if current_database() in ('postgres','template0','template1') or exists(
        select from pg_depend d join pg_namespace n on n.oid=d.refobjid
        where d.refclassid='pg_namespace'::regclass and n.nspname='public') then
        raise exception 'smoke requires a fresh non-control fixture';
      end if;
    end $$;""")
    psql(admin, 'create table public."' + sentinel + '"(id integer);')
    try:
        populated = psql(admin, snapshot_sql)
        require(bootstrap(inventory).returncode != 0, "populated fixture was accepted")
        require(not any(capabilities.iterdir()), "populated-fixture refusal published output")
        require(psql(admin, snapshot_sql) == populated, "populated-fixture refusal changed roles or ACLs")
        require(psql(admin, 'select count(*) from public."' + sentinel + '";') == "0", "refusal changed the sentinel")
    finally:
        psql(admin, 'drop table public."' + sentinel + '";')

    result = bootstrap(inventory)
    require(result.returncode == 0, "fresh fixture bootstrap failed (details withheld)")
    cleanup = (capabilities / "cleanup.sql").read_text()
    try:
        urls = []
        identities = []
        original_pairs = [pair for pair in admin.partition("?")[2].split("&")
                          if unquote(pair.partition("=")[0]) not in ("user", "password")]
        if "?" not in admin:
            original_pairs = []
        for name in ("migration-url", "serving-url", "cleanup.sql"):
            path = capabilities / name
            require(stat.S_IMODE(path.stat().st_mode) == 0o600, "capability file mode is not 0600")
            require(path.read_bytes().endswith(b"\n"), "capability file lacks its final newline")
        for name in ("migration-url", "serving-url"):
            url = (capabilities / name).read_text().removesuffix("\n")
            urls.append(url)
            actual_pairs = url.partition("?")[2].split("&") if "?" in url else []
            require(actual_pairs == original_pairs, "unrelated raw query pairs changed")
            parsed = urlsplit(url)
            require(parsed.password and parsed.password not in result.stdout + result.stderr, "bootstrap printed a LOGIN password")
            identity = json.loads(psql(url, "select json_build_array(session_user,current_user);"))
            require(identity == [unquote(parsed.username), unquote(parsed.username)], "capability did not authenticate as its own LOGIN")
            identities.append(identity[0])
            # A trust-authenticated fixture cannot prove the generated passwords work.
            wrong = url + ("&" if "?" in url else "?") + "password=" + secrets.token_urlsafe(32)
            psql(wrong, "select 1;", success=False)
        require(identities[0] != identities[1], "migration and serving share a LOGIN")
        migration, serving = urls
        psql(migration, """do $$ begin
          if not has_database_privilege(session_user,current_database(),'CONNECT')
            or not pg_has_role(session_user,'cipher_migrate','SET')
            or pg_has_role(session_user,'cipher_migrate','USAGE')
            or (select count(*) from pg_auth_members where member=(select oid from pg_roles where rolname=session_user))<>1
            or not exists(select from pg_auth_members where member=(select oid from pg_roles where rolname=session_user)
              and roleid='cipher_migrate'::regrole and not inherit_option and set_option and not admin_option) then
            raise exception 'migration LOGIN mapping is unsafe';
          end if;
        end $$;
        begin; set local role cipher_migrate;
        do $$ begin
          if not has_schema_privilege(current_user,'public','USAGE')
            or not has_schema_privilege(current_user,'public','CREATE')
            or not has_database_privilege(current_user,current_database(),'CONNECT')
            or not has_database_privilege(current_user,current_database(),'CREATE')
            or has_database_privilege(current_user,current_database(),'TEMPORARY') then
            raise exception 'migration boundary is wrong';
          end if;
        end $$; rollback;""")
        migrated = subprocess.run([broker, "migrate"], env=dict(os.environ, BROKER_DATABASE_URL=migration),
                                  text=True, capture_output=True)
        require(migrated.returncode == 0, "real candidate migrate failed (details withheld)")
        psql(serving, """do $$ begin
          if not pg_has_role(session_user,'cipher_serving','USAGE')
            or pg_has_role(session_user,'cipher_migrate','MEMBER')
            or has_schema_privilege(session_user,'public','CREATE')
            or has_database_privilege(session_user,current_database(),'CREATE,TEMPORARY')
            or (select count(*) from pg_auth_members where member=(select oid from pg_roles where rolname=session_user))<>1
            or not exists(select from pg_auth_members where member=(select oid from pg_roles where rolname=session_user)
              and roleid='cipher_serving'::regrole and inherit_option and set_option and not admin_option)
            or not has_table_privilege(session_user,'public.audit','SELECT')
            or not has_table_privilege(session_user,'public.audit','INSERT')
            or has_table_privilege(session_user,'public.audit','UPDATE,DELETE,TRUNCATE,TRIGGER,REFERENCES')
            or (select pg_get_userbyid(relowner) from pg_class where oid='public.audit'::regclass)<>'cipher_migrate' then
            raise exception 'restricted serving boundary is wrong';
          end if;
        end $$;""")
        require(all(urlsplit(url).password not in cleanup for url in urls), "cleanup contains a password")
        application_before_cleanup = psql(admin,
            "select 'public.audit'::regclass::oid::text || ':' || count(*)::text from public.audit;")
    finally:
        psql(admin, cleanup)
    require(psql(admin, "select count(*) from pg_roles where rolname in ('" + "','".join(identities) + "');") == "0",
            "cleanup left a unique LOGIN behind")
    require(psql(admin, "select count(*) from pg_roles where rolname in ('cipher_migrate','cipher_serving');") == "2",
            "cleanup removed a fixed role")
    require(psql(admin, "select 'public.audit'::regclass::oid::text || ':' || count(*)::text from public.audit;")
            == application_before_cleanup, "cleanup changed application objects")


if __name__ == "__main__":
    main()
