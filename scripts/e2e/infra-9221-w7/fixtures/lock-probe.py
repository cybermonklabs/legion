import argparse
import os
from pathlib import Path
import re
import subprocess
import tempfile

parser = argparse.ArgumentParser()
parser.add_argument("expect", choices=("blocked", "shared"))
args = parser.parse_args()
root = Path(__file__).resolve().parent
migration = "packages/envoy/internal/dispatch/store/migrations/"
pg = Path("/usr/lib/postgresql/16/bin")
git = ["git", "--git-dir", str(root / "repo.git")]
base = "9b79388431f8951b42a87f7a585f4ce8e85188b9"


def migration_text(name):
    return subprocess.check_output([*git, "show", f"{base}:{migration}{name}"], text=True)


def function(text, name):
    found = re.search(r"^create (?:or replace )?function " + name + r"\(.*?\$\$;", text, re.M | re.S | re.I)
    if found is None:
        raise ValueError(f"No exact source function {name}")
    return found[0]


first = migration_text("20261203101732_priority_members.up.sql")
fields = migration_text("20261206010100_priority_members_fields.up.sql")
setup = """
create table issues (key text primary key, rank text, created_at timestamptz, updated_at timestamptz,
  project_key text, status text);
create table issue_resolved (issue_key text primary key);
"""
setup += "\n" + function(first, "priority_members_lock")
setup += "\n" + function(fields, "priority_members_lock_shared")
setup += "\n" + function(fields, "priority_members_trigger_lock")
for name in ("20261227113804_issue_order_values.up.sql", "20261227113810_issue_order_trigger.up.sql"):
    setup += "\n" + (root / "src" / migration / name).read_text()
setup += """
insert into issues values ('AA-1', 'U1', '2026-01-01Z', '2026-01-01Z', 'AA', 'todo');
insert into issue_resolved (issue_key) values ('AA-1');
"""

with tempfile.TemporaryDirectory(prefix="pg.", dir=root) as private:
    instance = Path(private)
    data = instance / "data"
    user_env = {k: v for k, v in os.environ.items() if not k.startswith("PG")}
    server = [str(pg / "pg_ctl"), "-D", str(data)]
    client = [str(pg / "psql"), "-X", "-v", "ON_ERROR_STOP=1", "-Aqt", "-h", private, "-U", "owner", "-d", "postgres"]
    subprocess.run([str(pg / "initdb"), "-U", "owner", "--auth=trust", "-D", str(data)], env=user_env, check=True, stdout=subprocess.DEVNULL)
    subprocess.run([*server, "-l", str(instance / "server.log"), "-o", f"-h '' -k '{private}'", "-w", "start"], env=user_env, check=True, stdout=subprocess.DEVNULL)
    try:
        subprocess.run(client, input=setup, text=True, env=user_env, check=True)
        with subprocess.Popen(client, text=True, stdin=subprocess.PIPE, stdout=subprocess.PIPE, env=user_env) as holder:
            holder.stdin.write("begin; select public.priority_members_lock_shared();\n\\echo holder-ready\n")
            holder.stdin.flush()
            ready = [holder.stdout.readline().strip(), holder.stdout.readline().strip()]
            assert ready[-1] == "holder-ready", ready
            writer = subprocess.run(client, input="""\\set VERBOSITY verbose
begin;
set local lock_timeout='2s';
update issues set updated_at=updated_at+interval '1 second' where key='AA-1';
commit;
select (i.updated_at = r.updated_at and r.updated_at = '2026-01-01 00:00:01Z')
  from issues i join issue_resolved r on r.issue_key=i.key;
""", capture_output=True, text=True, env=user_env, timeout=8)
            print(writer.stdout.strip(), writer.stderr.strip(), sep="\n")
            holder.stdin.write("rollback;\n\\q\n")
            holder.stdin.flush()
            assert holder.wait(timeout=5) == 0
            if args.expect == "blocked":
                assert writer.returncode == 3 and "55P03" in writer.stderr and "issue_order_on_change" in writer.stderr
                print("Observed original deferred trigger timing out behind the held shared lock")
            else:
                assert writer.returncode == 0 and writer.stdout.strip() == "t"
                print("Observed committed refresh and the expected timestamp while the other writer still held its lock")
    finally:
        subprocess.run([*server, "-m", "immediate", "-w", "stop"], env=user_env, check=True, stdout=subprocess.DEVNULL)
