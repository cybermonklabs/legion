#!/usr/bin/env python3
"""Plant one real no-write transaction in each package from go list -json."""
import json
import pathlib
import sys

source = pathlib.Path(sys.argv[1]).read_text()
out = pathlib.Path(sys.argv[2])
decoder = json.JSONDecoder()
packages = []
pos = 0
while pos < len(source):
    while pos < len(source) and source[pos].isspace():
        pos += 1
    if pos == len(source):
        break
    package, pos = decoder.raw_decode(source, pos)
    packages.append(package)
if not packages:
    raise SystemExit("UNKNOWN: go list enumerated no packages")

files = []
for package in packages:
    path = pathlib.Path(package["Dir"]) / "zz_infra8409_audit_test.go"
    name = package["Name"]
    code = f'''package {name}_test

import (
    "context"
    "log/slog"
    "testing"
    "github.com/jackc/pgx/v5"
    "github.com/sjawhar/legion/daemon/internal/store"
    "github.com/sjawhar/legion/daemon/internal/testpg/testdb"
)

func TestINFRA8409AuditControl(t *testing.T) {{
    t.Parallel()
    ctx := context.Background()
    dsn := testdb.PlainDatabase(t, "audit_control")
    database, err := store.Open(ctx, dsn)
    if err != nil {{ t.Fatal(err) }}
    t.Cleanup(database.Close)
    err = store.Transact(ctx, database.Pool(), func(ctx context.Context, tx pgx.Tx) error {{
        _, err := tx.Exec(ctx, "select 1")
        return err
    }})
    if err != nil {{ t.Fatal(err) }}
    slog.Warn("INFRA8409_AUDIT_CONTROL", "package", {json.dumps(package["ImportPath"])})
}}
'''
    with path.open("x") as handle:
        handle.write(code)
    files.append(str(path))
out.mkdir(parents=True, exist_ok=True)
(out / "targets.txt").write_text("".join(p["ImportPath"] + "\n" for p in packages))
(out / "planted-files.txt").write_text("".join(p + "\n" for p in files))
print(f"planted {len(files)} package controls")
