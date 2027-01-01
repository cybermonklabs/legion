#!/usr/bin/env python3
"""The psql calls the search-measure scripts share.

Rows come back as JSON, one object per line: a document's markdown holds every character a text
format would have to escape, and `row_to_json` escapes each one below U+0020, a newline among them.

psql is given the DSN without its password and the password in `PGPASSWORD`, set in that one
call's environment: a process's arguments are in the process list for any user of the machine to
read, and its environment is not.
"""

import json
import os
import re
import subprocess
import urllib.parse


def split_dsn(dsn):
    """The DSN without its password, and the password percent-decoded (None when it holds none).

    It splits as libpq does (fe-connect.c, conninfo_uri_parse_options): the credentials run to the
    first @ before the first /, and the password is what follows their first :, an empty one being
    none; a `password=` in the query string, its name percent-decoded, is a password too, is taken
    out with its &, and the last one wins. The raw spaces around a name or a password are dropped
    before it is percent-decoded, as libpq 18 does and 17 does not. Every other byte of the DSN is
    kept as it is. It refuses,
    with a `SystemExit` that names the fault and prints nothing of the DSN, what libpq refuses in a
    password (a % that starts no %XX escape, %00, or an interior raw space), an extra raw = in a
    query password, an empty query parameter beside a removed password, a host whose [ has no ]
    or whose ] is followed by anything but :, /, ? or ,, a raw @ in the hosts (the text past a password's raw @,
    which libpq would print in its host error), an @ between the first / and the ? (a password's
    raw /, which leaves libpq no credentials, so it reads the user as the host and the password's
    head as the port, and prints that), a raw ? in the user name, or one before the @ with a = or &
    after it (a query password's raw @, which libpq reads as the end of the credentials, so the
    password's tail becomes the host), an `sslpassword=` in the query string (libpq reads it from no
    environment variable), a supplied password with any decoded `service` query key, a removal
    that changes the authority, and any DSN but a postgres:// or postgresql:// URL,
    since a key=value string can hold a password this does not take out. The same rules are the
    TypeScript packages/dispatch/e2e/pg-url.ts, the Go packages/envoy/pgdsn/dsntext's WithoutPassword
    and the shell's packages/envoy/scripts/lib/pg-url.sh, which change with this one. Two rules
    differ: the shell takes a raw ? in the user name, as psql does, and the TypeScript one refuses a
    password that is not UTF-8.
    """
    scheme, separator, rest = dsn.partition("://")
    if not separator or scheme not in ("postgres", "postgresql"):
        _refuse("it is not a postgres:// or postgresql:// URL")


    if "@" in rest.partition("?")[0].partition("/")[2]:
        _refuse("an @ sits between the first / and the ?")
    password = None
    user = ""
    location = rest
    if "@" in rest.partition("/")[0]:
        credentials, _, location = rest.partition("@")
        user = credentials + "@"
        name, colon, given = credentials.partition(":")
        if "?" in name or ("?" in credentials and re.search(r"[=&]", credentials.partition("?")[2])):
            _refuse("a raw ? before @ makes the user information ambiguous; encode it as %3F")
        if colon and given:
            if " " in given.strip(" "):
                _refuse("its password holds an interior raw space; encode it as %20")
            password = _decode(given, "its password")
            user = name + "@"


    if "@" in re.split(r"[/?]", location, maxsplit=1)[0]:
        _refuse("a host holds a raw @")



    tail = location
    while True:
        if tail.startswith("["):
            if "]" not in tail:
                _refuse("a host's [ has no ]")
            tail = tail.partition("]")[2]
        else:
            tail = tail[re.match(r"[^:/?,]*", tail).end():]
        if tail.startswith(":"):
            tail = tail[1:]
            tail = tail[re.match(r"[^/?,]*", tail).end():]
        if tail.startswith(","):
            tail = tail[1:]
            continue
        break
    if tail and tail[0] not in "/?":
        _refuse("a host's ] is followed by something other than :, /, ? or ,")
    if tail.startswith("/"):
        tail = tail[tail.find("?"):] if "?" in tail else ""
    head = location[: len(location) - len(tail)]
    kept = []
    removed = False
    service = False
    for param in tail[1:].split("&") if tail else []:
        key, equals, value = param.partition("=")
        name = urllib.parse.unquote(key.strip(" ")) if equals and _valid(key) else ""
        if name == "sslpassword":
            _refuse("sslpassword cannot be passed separately from the URL")
        if name == "service":
            service = True
        if name == "password":
            if "=" in value:
                _refuse("its query string's password holds a raw =; encode it as %3D")
            if " " in value.strip(" "):
                _refuse("its query string's password holds an interior raw space; encode it as %20")
            password = _decode(value, "its query string's password")
            removed = True
        else:
            kept.append(param)
    if password is not None and service:
        _refuse("a URL password and a service cannot be used together")
    if removed:
        if tail.startswith("?&") or "&&" in tail:
            _refuse("its query string holds an empty parameter")
        tail = "?" + "&".join(kept) if kept else ""
    bare = f"{user}{head}{tail}"
    if not user and "@" in bare.partition("/")[0]:
        _refuse("removing its password changes its authority")
    return f"{scheme}://{bare}", password


def _valid(text):
    return re.search(r"%(?![0-9A-Fa-f]{2})|%00", text) is None


def _decode(text, what):
    text = text.strip(" ")
    if not _valid(text):
        _refuse(f"{what} holds a % that starts no %XX escape, or %00")
    return os.fsdecode(urllib.parse.unquote_to_bytes(text))


def _refuse(fault):
    raise SystemExit(f"pg: refused a Postgres URL: {fault} (the URL is not printed)")


def run(dsn, *arguments, label="psql", limit=2000, tolerate=False):
    """psql against dsn with `ON_ERROR_STOP=1` and arguments, answering its stdout.

    A non-zero return raises `SystemExit` reading "<label>: <stderr>", unless tolerate. label is
    what that line calls this call and limit bounds the stderr it quotes (None quotes all of it):
    both are the caller's, because these lines are the harness's own failure messages. A DSN with
    no password reaches psql whole, and psql keeps the caller's own `PGPASSWORD`. A URL password
    with any exported `PGSERVICE` is refused because even an empty value selects a service.
    """
    url, password = split_dsn(dsn)
    env = None if password is None else {**os.environ, "PGPASSWORD": password}
    if env is not None and "PGSERVICE" in env:
        _refuse("a URL password and PGSERVICE cannot be used together")
    result = subprocess.run(
        ["psql", url, "-v", "ON_ERROR_STOP=1", *arguments], capture_output=True, text=True, env=env
    )
    if result.returncode != 0 and not tolerate:
        stderr = result.stderr.strip()
        raise SystemExit(f"{label}: {stderr if limit is None else stderr[:limit]}")
    return result.stdout


def rows(dsn, sql):
    """Every row of sql as a dict.

    `select row_to_json(...)` under `-At`, not `copy ... to stdout`: COPY's text format escapes a
    backslash, which would double every escape the JSON already holds, and row_to_json escapes
    every character below U+0020 itself, so each row is one line. The output is split at "\\n"
    alone, not by `splitlines()`, which also breaks at U+2028, U+2029 and U+0085, and row_to_json
    writes those raw.
    """
    statement = f"select row_to_json(t)::text from ({sql}) t"
    out = run(dsn, "-q", "-At", "-c", statement)
    return [json.loads(line) for line in out.split("\n") if line]
