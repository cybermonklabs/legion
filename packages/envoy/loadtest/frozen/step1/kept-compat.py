#!/usr/bin/env python3
"""Adapt the two embedded commands to the declared PostgreSQL service without changing their proofs."""
import base64
import hashlib
import re
import sys


def replace_once(text, old, new):
    if text.count(old) != 1:
        raise ValueError(f"expected one command fragment: {old!r}")
    return text.replace(old, new, 1)


def adapt(script):
    for name in ("ckept-job.sh", "nv-case.sh"):
        pattern = r"^printf '%s' '([^']*)' \| base64 -d > \"\$src/" + re.escape(name) + r'" \|\| exit 3$'
        found = re.findall(pattern, script, re.M)
        if len(found) != 1:
            raise ValueError(f"expected one embedded {name}")
        before = base64.b64decode(found[0], validate=True)
        text = before.decode()
        if name == "ckept-job.sh":
            text = replace_once(text, 'RT_SKIP=$(python3 /work/rt-skips.py $pkgs) || exit 3\necho "STEP1 RT_SKIP=[$RT_SKIP]"\n', '')
            text = replace_once(text, '${RT_SKIP:+-skip "$RT_SKIP"} ', '')
        else:
            text = replace_once(text, 'q() { psql -X -q -tA -h 127.0.0.1 -p 5432 -U postgres -d "$1" -c "$2"; }',
                                'q() { psql -X -q -tA "$(dburl "$1")" -c "$2"; }')
            text = replace_once(text, 'dburl() { echo "postgres://postgres:ci@127.0.0.1:5432/$1?sslmode=disable"; }',
                                'dburl() { printf "%s/%s?sslmode=disable\\n" "${DISPATCH_TEST_DATABASE_URL%/*}" "$1"; }')
        after = text.encode()
        script = replace_once(script, found[0], base64.b64encode(after).decode())
        script = replace_once(script, hashlib.sha256(before).hexdigest(), hashlib.sha256(after).hexdigest())
    return script


if __name__ == "__main__":
    try:
        sys.stdout.write(adapt(sys.stdin.read()))
    except (ValueError, UnicodeError) as error:
        sys.exit(f"kept-compat.py: {error}")
