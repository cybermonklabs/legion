import os
import subprocess
import sys

root, commit, out = sys.argv[1:4]
E = "packages/envoy/internal/dispatch"
paths = [
    f"{E}/mergewindow/check_write_budget.go",
    f"{E}/mergewindow/journal_tables_test.go",
    f"{E}/mergewindow/publisher_test.go",
    f"{E}/store/README.md",
    f"{E}/store/advisorystore/README.md",
    f"{E}/store/advisorystore/keys_test.go",
    f"{E}/store/advisorystore/order.go",
    f"{E}/store/advisorystore/rows.go",
    f"{E}/store/advisorystore/testdata/keys_at_base.txt",
    f"{E}/store/check_run_journal_mirror_migration_test.go",
    f"{E}/store/row_security_classes.go",
    f"{E}/store/row_security_locks_test.go",
    f"{E}/store/row_security_open_role_test.go",
    f"{E}/store/sqlfunctions_generated.go",
    f"{E}/store/table_statements.txt",
    f"{E}/store/testdata/standing_tables.txt",
    f"{E}/store/testdata/lock_form_migrations.txt",
    f"{E}/store/busy_tables.txt",
    f"{E}/store/migrations/20270101063133_check_run_journal_mirror.up.sql",
    "packages/envoy/ARCHITECTURE.md",
    "packages/dispatch/e2e/reset.ts",
    "bazel/test-case-exceptions.tsv",
]
cat = subprocess.Popen(["git", "-C", root, "cat-file", "--batch"], stdin=subprocess.PIPE, stdout=subprocess.PIPE)
for path in paths:
    cat.stdin.write(f"{commit}:{path}\n".encode())
    cat.stdin.flush()
    head = cat.stdout.readline().decode().split()
    if head[-1] == "missing":
        print("MISSING", path)
        continue
    body = cat.stdout.read(int(head[2]))
    cat.stdout.read(1)
    target = os.path.join(out, path)
    os.makedirs(os.path.dirname(target), exist_ok=True)
    with open(target, "wb") as handle:
        handle.write(body)
    with open(target + ".was", "wb") as handle:
        handle.write(body)
    print(head[0][:12], len(body), path)
cat.stdin.close()
cat.wait()
