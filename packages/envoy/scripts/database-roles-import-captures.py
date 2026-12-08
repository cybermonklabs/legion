#!/usr/bin/env python3
"""Import the original PostgreSQL JSON captures, without parsing textual ACLs.

This is an offline fixture conversion, not a database exporter. New observations
use cmd/cipherd/testdata/database-roles/capture.sql, which resolves names in SQL.
"""

import argparse
import hashlib
import json
from pathlib import Path


def digest(data):
    return hashlib.sha256(data).hexdigest()


def save(path, value):
    path.write_text(json.dumps(value, ensure_ascii=False, sort_keys=True, separators=(",", ":")) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--captures", type=Path, required=True)
    parser.add_argument("--out", type=Path, required=True)
    args = parser.parse_args()
    if not args.captures.is_absolute() or not args.out.is_absolute():
        parser.error("both paths must be absolute")
    shapes = sorted(p for p in args.captures.iterdir() if p.is_dir())
    groups = {}
    for shape in shapes:
        key = digest((shape / "setup.sql").read_bytes())
        names = groups.setdefault(key, {"0": "PUBLIC"})
        for phase in ("before", "after"):
            data = json.loads((shape / (phase + ".json")).read_bytes())
            for collection in ("relations", "functions"):
                for obj in data[collection] or []:
                    # acldefault's non-PUBLIC grantee is the named object owner.
                    if obj["acl"] is None:
                        for acl in obj["acl_entries"] or []:
                            if acl["grantee"] != "0":
                                previous = names.setdefault(acl["grantee"], obj["owner"])
                                if previous != obj["owner"]:
                                    raise ValueError("conflicting owner-to-role mapping")
    args.out.mkdir(parents=True, exist_ok=True)
    sources = {}
    for shape in shapes:
        target = args.out / shape.name
        target.mkdir()
        names = dict(groups[digest((shape / "setup.sql").read_bytes())])
        # These two mutations grant to one named recipient only. Resolve the
        # sole new grantee from the structured before/after aclexplode rows and
        # the retained mutation SQL, never from ACL display strings.
        if shape.name in ("excess-table", "unsafe-default"):
            after = json.loads((shape / "after.json").read_bytes())
            rows = [a for o in after["relations"] or [] for a in o["acl_entries"] or []]
            rows += [a for o in after["defaults"] or [] for a in o["entries"] or []]
            unknown = {str(a[k]) for a in rows for k in ("grantee", "grantor")} - names.keys()
            if len(unknown) != 1:
                raise ValueError("expected exactly one granted role in " + shape.name)
            names[unknown.pop()] = "cipher_serving"
        hashes = {}
        for filename in ("setup.sql", "mutation.sql", "source-schema.sql", "before.json", "after.json"):
            raw = (shape / filename).read_bytes()
            hashes[filename] = digest(raw)
            if filename.endswith(".sql"):
                # pg_dump's per-execution \restrict key is not schema SQL.
                lines = raw.decode().splitlines()
                sql = "\n".join(line for line in lines if not line.startswith(("\\restrict ", "\\unrestrict "))) + "\n"
                if filename == "source-schema.sql":
                    sources[digest(sql.encode())] = sql
                else:
                    (target / filename).write_text(sql)
                continue
            data = json.loads(raw)
            for collection in ("relations", "functions"):
                for obj in data[collection] or []:
                    entries = obj["acl_entries"] or []
                    for acl in entries:
                        for key in ("grantee", "grantor"):
                            acl[key] = names[str(acl[key])]
                    obj["acl_entries"] = sorted(entries, key=lambda a: (a["grantee"], a["privilege_type"], a["grantor"]))
            for collection in ("defaults", "parameters"):
                for obj in data[collection] or []:
                    for acl in obj["entries"] or []:
                        for key in ("grantee", "grantor"):
                            acl[key] = names[str(acl[key])]
                    obj["entries"] = sorted(obj["entries"] or [], key=lambda a: (a["grantee"], a["privilege_type"], a["grantor"]))
            for obj in data["types"] or []:
                # The old exporter did not include referenced type OID/name
                # pairs. Preserve which relationships exist, without inventing
                # targets; the retained source DDL is the complete definition.
                for key in ("relation", "element", "array"):
                    obj["has_" + key] = str(obj.pop(key)) != "0"
            for row in data["versions"] or []:
                row.pop("applied_at", None)
            for extension in data["extensions"] or []:
                extension["members"] = sorted(extension["members"] or [], key=lambda o: (o["type"], o["identity"]))
            data["memberships"] = sorted(data["memberships"] or [], key=lambda m: (m["role"], m["member"], m["grantor"]))
            data["format"] = "cipher-role-original-capture/1"
            save(target / filename, data)
        save(target / "provenance.json", {
            "format": "cipher-role-capture-provenance/1",
            "server_version_num": "180007",
            "input_sha256": hashes,
            "normalization": [
                "Resolve aclexplode role OIDs from null-ACL named-owner rows within identical setup groups.",
                "Resolve the sole new ACL recipient of excess-table/unsafe-default from their retained single-recipient mutation.",
                "Keep textual ACL fields opaque and unchanged; never parse or split them.",
                "Replace unresolved type reference OIDs by presence flags; retain the full source DDL once.",
                "Remove only applied_at version timestamps and pg_dump execution-specific restrict keys.",
                "Original captures predate the stricter prepared ACL boundary; safe-authority is authority-safe, not exact-policy-safe.",
                "Reachable E/P and effective privileges were not in the original capture; capture.sql obtains them at runtime."
            ],
        })
    if len(sources) != 1:
        raise ValueError("captures did not use one source schema")
    (args.out / "source-schema.sql").write_text(next(iter(sources.values())))
    (args.out / "original-capture.sql").write_bytes((args.captures / "capture.sql").read_bytes())


if __name__ == "__main__":
    main()
