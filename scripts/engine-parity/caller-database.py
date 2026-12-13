#!/usr/bin/env python3
import importlib.util
import ipaddress
import os
from pathlib import Path
import re
import sys


def main():
    caller = os.environ.get("ENGINE_PARITY_CALLER_DATABASE_URL", "")
    if not caller:
        return 0
    tool = Path(__file__).resolve().parent
    spec = importlib.util.spec_from_file_location("parity_libpq", tool.parent / "e2e/lib/loopback-dsn.py")
    parser = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(parser)
    try:
        library = parser.libpq()
        if any(os.environ.get(name) for name in ("PGHOSTADDR", "PGSERVICE", "PGSERVICEFILE")):
            raise ValueError()
        read_dsn = os.environ.get("ENGINE_PARITY_DATABASE_URL", "")
        if not read_dsn:
            # Read the connection the read-only command actually uses, without duplicating its target.
            matches = re.findall(r'psql[^\n]*"(host=[^"\n]+)"', (tool / "production.sh").read_text())
            if len(matches) != 1:
                raise ValueError()
            read_dsn = matches[0]
        identities = []
        for dsn in (read_dsn, caller):
            config = parser.parsed(library, dsn.encode())
            host, database = config.get("host", ""), config.get("dbname", "")
            if not host or not database or "," in host or config.get("hostaddr") or config.get("service"):
                raise ValueError()
            host = host.lower().rstrip(".")
            try:
                address = ipaddress.ip_address(host)
                host = "loopback" if address.is_loopback else address.compressed
            except ValueError:
                if host == "localhost":
                    host = "loopback"
            identities.append((host, database))
        if identities[0] == identities[1]:
            print("engine-parity: refuses controlled callers on the read database's host and database", file=sys.stderr)
            return 2
    except Exception:
        # A parser's refusal can quote credentials or a private target.
        print("engine-parity: cannot verify a separate controlled-caller database target", file=sys.stderr)
        return 2
    return 0


if __name__ == "__main__":
    sys.exit(main())
