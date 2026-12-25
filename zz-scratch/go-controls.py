#!/usr/bin/env python3
import os
from pathlib import Path
import subprocess
import sys

root = Path.cwd()
if not (root / "packages/envoy/internal/dispatch/refs/backlink_worker.go").is_file():
    sys.exit("Run this script from the integrated repository root in a builds Job.")
if not os.environ.get("LEGION_TEST_PG_DSN"):
    sys.exit("LEGION_TEST_PG_DSN must name the builds Job's isolated PostgreSQL server.")
os.environ["DISPATCH_TEST_DATABASE_URL"] = os.environ["LEGION_TEST_PG_DSN"]


def run_test(name, label, reason=None):
    command = ["go", "test", "-count=1", "-timeout=3m", "-v", "-run", "^" + name + "$", "./internal/dispatch/refs"]
    print("CHECK", label, "COMMAND", " ".join(command), flush=True)
    result = subprocess.run(command, cwd=root / "packages/envoy", text=True, stdout=subprocess.PIPE, stderr=subprocess.STDOUT)
    print(result.stdout, end="", flush=True)
    print("CHECK", label, "EXIT", result.returncode, flush=True)
    if reason is None:
        if result.returncode or "--- PASS: " + name + " " not in result.stdout:
            raise RuntimeError(label + ": the named baseline did not pass")
    elif result.returncode == 0 or reason not in result.stdout:
        raise RuntimeError(label + ": the mutation did not fail for the required reason: " + reason)


def mutation(label, relative, old, new, name, reason):
    path = root / relative
    original = path.read_bytes()
    source = original.decode()
    count = source.count(old)
    if count != 1:
        raise RuntimeError(label + ": expected one mutation location, got " + str(count))
    try:
        path.write_text(source.replace(old, new, 1))
        run_test(name, label, reason)
    finally:
        path.write_bytes(original)


first = "TestAPassWaitsOnlyForTheFirstIssueItLeaves"
fresh = "TestTheMarkLoopCountsAFreshMarkOnceItHasWaited"
restore = "TestEveryRestoreScriptMarksEveryIssue"
old_schema = "TestEveryRestoreScriptRunsOnASchemaWithoutTheMark"
for name in (first, fresh, restore, old_schema):
    run_test(name, "baseline/" + name)

worker = "packages/envoy/internal/dispatch/refs/backlink_worker.go"
mutation("full-delay-instead-of-returned-wait", worker, "ripe = time.After(pass.Ripe)", "ripe = time.After(backlinkMarkDelay)", first,
         "the mark loop owes [ACME-2 ACME-5], want [ACME-5]")
mutation("count-a-fresh-mark-at-once", worker, "if ripe := issue.oldest.Add(w.markDelay).Sub(issue.now); ripe > 0 {",
         "if ripe := issue.oldest.Add(w.markDelay).Sub(issue.now); false && ripe > 0 {", fresh,
         "before the mark's delay the loop owes [], want ACME-4")
mutation("never-arm-the-mark-timer", worker, "ripe = time.After(pass.Ripe)", "ripe = nil", fresh,
         "once the mark's delay ends the loop owes 0 raw marks and 1 issue marks, want none")

sql_old = r"do \$\$ begin if to_regprocedure('public.issue_backlink_mark_every_issue(text)') is not null then perform public.issue_backlink_mark_every_issue('restore'); end if; end \$\$"
sql_new = sql_old.replace(r"\$", "$")
for source in ("loadtest/cluster/cluster.sh", "loadtest/replay.sh", "scripts/dev-postgres.sh"):
    mutation("unescaped-dollar-delimiters/" + source, "packages/envoy/" + source, sql_old, sql_new, restore,
             'syntax error at or near')

mutation("interpolated-corpus-heredoc", "packages/envoy/scripts/corpus-copy.sh", "mark_every_issue() {\n  psql_copy >/dev/null <<'SQL'", "mark_every_issue() {\n  psql_copy >/dev/null <<SQL", restore,
         'syntax error at or near')
mutation("invalid-aws-shell-sql", "packages/envoy/infra/aws/dispatch_scripts.go", '--command="DO \'BEGIN IF', '--command="DO $$ BEGIN IF', restore,
         'syntax error at or near')

for name in (first, fresh, restore, old_schema):
    run_test(name, "restored/" + name)
print("All requested negative controls failed for their named behavior, and all restored baselines passed.", flush=True)
