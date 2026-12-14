#!/usr/bin/env python3
"""Compare real configuration-2 behavior across the base and candidate binaries."""
import json
import sys

with open(sys.argv[1], encoding="utf-8") as source:
    base_rows = json.load(source)
with open(sys.argv[2], encoding="utf-8") as source:
    head_rows = json.load(source)
base = next(row for row in base_rows if row["configuration"] == 2)
head = next(row for row in head_rows if row["configuration"] == 2)
for caller in ("controller", "issue", "daemon"):
    if base[caller] != head[caller]:
        raise SystemExit(f"FAIL base-configuration-2: {caller} identity changed")
for caller in ("controller_pod", "issue_pod"):
    for field in ("service_account", "projected_tokens"):
        if base[caller][field] != head[caller][field]:
            raise SystemExit(f"FAIL base-configuration-2: {caller} {field} changed")
print("ok base-configuration-2: accounts, projections and all seven credential fields agree")
