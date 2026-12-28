#!/usr/bin/env python3
"""loopback-dsn.py: print what libpq reads from a PostgreSQL DSN, or refuse the DSN.

usage:
  loopback-dsn.py NAME WHAT [--reject-sslpassword]
  loopback-dsn.py NAME WHAT --dbname DATABASE [--reject-sslpassword]
  loopback-dsn.py NAME WHAT --url DATABASE [--reject-sslpassword]

NAME is the environment variable that holds the DSN. WHAT is what the run does on that server,
in a few words, and a refusal that is about the host ends with it. The DSN is read from the
environment and never from the command line, so no process list holds its password.

The helper prints the host and exits 0 when libpq reads one loopback host from the DSN:
127.0.0.1, localhost or ::1. Every other answer is a refusal: one line on stderr that names the
field and reason, never its value, and exit 1. It refuses a DSN with a character that does not
print, a DSN whose host, hostaddr or service holds a character that does not print after libpq
decodes it, a DSN libpq cannot parse, a DSN with no host, a host list of more than one, a
`hostaddr` parameter, a `service` parameter even when empty, and a host outside the three loopback
names. `--reject-sslpassword` also refuses an `sslpassword` parameter even when empty, for callers
whose psql transport cannot keep that passphrase out of arguments. Without that opt-in it takes
a DSN whose other keywords hold what they like: it writes none of them back, and libpq connects
with what the DSN says.

The caller clears PGHOSTADDR, PGSERVICE and PGSERVICEFILE before its first connection. This
helper reads the DSN alone. psql reads PGHOSTADDR, and PGSERVICE with PGSERVICEFILE name an
entry of ~/.pg_service.conf that can set hostaddr. Measured with an exported entry that sets
`hostaddr=127.0.0.2`: psql connected to 127.0.0.2, and this helper printed 127.0.0.1 for the
same DSN.

`--dbname DATABASE` prints the connection string that gives a run its own database on the host
the DSN names. It is the keywords libpq reads from the DSN, with DATABASE as dbname, written as
`dbname='…' host='…'`, the keyword/value form libpq and pgx read wherever they read a URL. The
string is rebuilt and not appended to: a `?dbname=` or `&dbname=` appended to the DSN's own text
takes its separator from a `?` that can be inside the user name, where it starts no query, and
it breaks a DSN whose text ends in a `?`. libpq reads the rebuilt string back before the helper
prints it. libpq must read DATABASE as the database, the same host as the DSN names, and every
other keyword as the DSN sets it. Every value reaches that string as libpq decoded it, so this
mode also refuses a value that holds a character that does not print: a newline in a password is
a line break in a string the caller writes into a file, and a byte that is no UTF-8 text is a
surrogate (U+DCFF for the byte 0xFF) that no file can carry back to psql. A refusal of the rebuilt
string names DATABASE and every keyword libpq does not read back as the DSN sets it.

`--url DATABASE` prints the same connection as a `postgres://` URL, for a client that takes no
keyword/value string: Bun's SQL client, to which Oh My Pi hands the contents of its
OMP_SESSION_SQL_DSN_FILE. It refuses what `--dbname` refuses, a keyword such a URL does not carry
(it carries host, port, user, password, dbname and sslmode), and a port that is no number. Every
other value is percent-encoded; a password with no user name is written after an empty user name
and its colon, before the `@`, which libpq and Bun's SQL client both read as no user name. libpq
reads the URL back before the helper prints it, as it reads back the `--dbname` string.

libpq's own parser reads the DSN (PQconninfoParse, through ctypes), because a shell pattern and
libpq disagree about which text is the host:

  postgres://localhost?sslmode=disable@evil.example/db

libpq ends the user name at the first `@`, and a `?` does not end it, so libpq reads the user
`localhost?sslmode=disable` and the host `evil.example`. A pattern that ends the authority at the
first `?` reads the host `localhost`. The run would then create and drop databases on
evil.example. libpq also decodes a percent sign in a parameter key, so `%68ost=` reaches it as
`host=`, and it reads the whole DSN, so a newline in it hides nothing.

A refusal names the field and reason but prints no value from the DSN: malformed user info can
become a host, hostaddr, service or host-list value, so none of those values is safe to print.

This helper needs libpq itself. LOOPBACK_LIBPQ, when present, selects one absolute libpq file.
An empty value, a relative path, a missing file, an unloadable file or a library without the
required libpq symbols refuses every DSN. The helper attempts no discovery or fallback when
LOOPBACK_LIBPQ is present. With that variable absent, ctypes.util.find_library("pq") selects
libpq. If discovery finds none, every DSN is refused and the refusal names libpq.
There is no second, weaker check to fall back on.

Stage 1 also imports host_and_keywords and connection_string to construct its wrong-password
and proxied connections to the run's own database. The delivery-intents SQL helper imports the
loader and host guard so its parser and connection use the same selected libpq.
"""

import ctypes
import ctypes.util
import os
import sys
import urllib.parse

USAGE = __doc__.split("\n\n", 2)[1]


LOOPBACK = ("127.0.0.1", "localhost", "::1")

URL_KEYWORDS = ("dbname", "host", "password", "port", "sslmode", "user")


class Refusal(Exception):
    """A DSN the run must not use. The message starts after the variable's name."""


class ConnInfoOption(ctypes.Structure):
    """libpq's PQconninfoOption, the array PQconninfoParse answers with."""

    _fields_ = [
        ("keyword", ctypes.c_char_p),
        ("envvar", ctypes.c_char_p),
        ("compiled", ctypes.c_char_p),
        ("val", ctypes.c_char_p),
        ("label", ctypes.c_char_p),
        ("dispchar", ctypes.c_char_p),
        ("dispsize", ctypes.c_int),
    ]


def libpq():
    """Return the selected libpq, with the parser functions declared."""
    selected = os.environ.get("LOOPBACK_LIBPQ")
    if selected is not None:
        if not os.path.isabs(selected) or not os.path.isfile(selected):
            raise Refusal("cannot be read: LOOPBACK_LIBPQ must name an existing absolute libpq file")
        found = selected
    else:
        found = ctypes.util.find_library("pq")
        if found is None:
            raise Refusal(
                "cannot be read: this machine has no libpq, which is the parser this check asks"
                ' which host the DSN names (ctypes.util.find_library("pq") found none). Install the'
                " PostgreSQL client library (libpq5 on Debian and Ubuntu)"
            )
    try:
        library = ctypes.CDLL(found)
    except OSError as error:
        if selected is not None:
            raise Refusal("cannot be read: the file LOOPBACK_LIBPQ names does not load as libpq") from error
        raise Refusal(f"cannot be read: this machine's {found} does not load: {error}") from error
    try:
        library.PQconninfoParse.restype = ctypes.POINTER(ConnInfoOption)
        library.PQconninfoParse.argtypes = [ctypes.c_char_p, ctypes.POINTER(ctypes.c_char_p)]
        library.PQconninfoFree.restype = None
        library.PQconninfoFree.argtypes = [ctypes.POINTER(ConnInfoOption)]
    except AttributeError as error:
        raise Refusal("cannot be read: the selected library has no libpq parser") from error
    return library


def parsed(library, dsn):
    """Return the keywords libpq reads from dsn, each with the value the DSN gives it.

    The parse applies no default and reads no environment variable: what comes back is what the
    DSN itself says. A value is decoded with errors="surrogateescape", which round-trips every
    byte, so the host this helper prints is the host libpq reads whatever bytes the DSN holds.
    A byte that is no UTF-8 text becomes a surrogate, U+DCFF for the byte 0xFF, which does not
    print: both rewrite modes refuse it with every other character they cannot write back, and
    host mode refuses it in the host, the hostaddr or the service alone.
    """
    message = ctypes.c_char_p()
    options = library.PQconninfoParse(dsn, ctypes.byref(message))
    if not options:


        raise Refusal("is no connection string libpq can parse")
    read = {}
    index = 0
    try:
        while options[index].keyword:
            value = options[index].val
            if value is not None:
                keyword = options[index].keyword.decode()
                read[keyword] = value.decode("utf-8", "surrogateescape")
            index += 1
    finally:
        library.PQconninfoFree(options)
    return read


def unprintable_character(text):
    """Return the code point of the first character of text that does not print, or None.

    str.isprintable() is false for the C0 controls and DEL, for the C1 controls — U+009B is the
    8-bit CSI, which a terminal reads as the start of an escape sequence — and for the
    bidirectional format characters, which reorder the text around them.
    """
    for character in text:
        if not character.isprintable():
            return ord(character)
    return None


def shown(value):
    """Return value, or what to print in its place where a character of it does not print."""
    code = unprintable_character(value)
    if code is None:
        return value
    return f"a value holding U+{code:04X}"


def quoted(value):
    """Return value as libpq reads a keyword/value: in single quotes, with a backslash before
    each backslash and each single quote of it."""
    escaped = value.replace("\\", "\\\\").replace("'", "\\'")
    return f"'{escaped}'"


def connection_string(read):
    """Return the keyword/value connection string libpq reads as the keywords read holds."""
    return " ".join(f"{keyword}={quoted(read[keyword])}" for keyword in sorted(read))


def host_and_keywords(dsn, what, *, reject_sslpassword=False):
    """Return the one loopback host and all libpq keywords, or raise a value-free Refusal.

    reject_sslpassword refuses the parsed key's presence, even with an empty value, for callers
    whose psql transport cannot keep a client-key passphrase out of process arguments.
    """
    if unprintable_character(dsn) is not None:
        raise Refusal(
            "holds a character that does not print: libpq reads the whole DSN,"
            " and a reader that stops at the end of a line reads less of it"
        )
    read = parsed(libpq(), dsn.encode("utf-8", "surrogateescape"))
    for keyword in ("host", "hostaddr", "service"):
        if unprintable_character(read.get(keyword, "")) is not None:
            raise Refusal(
                f"gives {keyword} a character that does not print: libpq decodes a"
                " percent sign in the DSN, and this refusal prints no value that holds one"
            )
    if "service" in read:
        raise Refusal(
            "must carry no service parameter: libpq reads its entry from ~/.pg_service.conf,"
            " and that entry can set hostaddr, which sends the connection to another address"
        )
    if reject_sslpassword and "sslpassword" in read:
        raise Refusal(
            "must carry no sslpassword parameter: this caller's psql transport cannot keep"
            " a client-key passphrase out of process arguments"
        )
    if read.get("hostaddr", "") != "":
        raise Refusal(
            "must carry no hostaddr parameter: libpq connects to that address, whatever the"
            " host name is"
        )
    host = read.get("host", "")
    if host == "":
        raise Refusal(f"names no host: libpq would read PGHOST or its own default, and {what}")
    if "," in host:
        raise Refusal(
            "must name one host: libpq connects to the next host in a list when the first"
            " does not answer"
        )
    if host not in LOOPBACK:
        raise Refusal(
            f"must name 127.0.0.1, localhost or ::1: libpq reads a different host, and {what}"
        )
    return host, read


def postgres_url(host, want):
    """Return the postgres:// URL of the keywords want holds, on host, every value
    percent-encoded, or raise the Refusal for a keyword such a URL does not carry or a port that
    is no number. A password with no user name goes after an empty user name and its colon,
    which libpq and Bun's SQL client both read as no user name."""
    others = sorted(set(want) - set(URL_KEYWORDS))
    if others:
        raise Refusal(
            f"sets {', '.join(others)}, which a postgres:// URL of the run's database does not"
            " carry"
        )
    port = want.get("port", "0")
    if not (port.isascii() and port.isdigit()):
        raise Refusal("gives a port that is no number, which a postgres:// URL does not carry")

    def encoded(value):
        return urllib.parse.quote(value, safe="")

    userinfo = ""
    if "user" in want or "password" in want:
        secret = f":{encoded(want['password'])}" if "password" in want else ""
        userinfo = f"{encoded(want.get('user', ''))}{secret}@"
    authority = f"[{host}]" if ":" in host else host
    if "port" in want:
        authority += f":{port}"
    query = f"?sslmode={encoded(want['sslmode'])}" if "sslmode" in want else ""
    return f"postgres://{userinfo}{authority}/{encoded(want['dbname'])}{query}"


def rewritten(dsn, what, database, url=False, *, reject_sslpassword=False):
    """Return the connection string, or with url the postgres:// URL, that names database on the
    host dsn names, or raise the Refusal it earns. libpq reads what it returns back: the check is
    libpq's answer, not the rebuild.
    """
    kind, short = ("URL", "URL") if url else ("connection string", "string")
    host, read = host_and_keywords(dsn, what, reject_sslpassword=reject_sslpassword)
    for keyword in sorted(read):
        if unprintable_character(read[keyword]) is not None:
            raise Refusal(
                f"gives {keyword} a character that does not print: it reaches the"
                f" rewritten {kind}, where a caller writes that {short} into a file,"
                " and this refusal prints no value that holds one"
            )
    want = dict(read, dbname=database)
    string = postgres_url(host, want) if url else connection_string(want)
    got = parsed(libpq(), string.encode("utf-8", "surrogateescape"))
    lost = sorted(keyword for keyword in want if got.get(keyword) != want[keyword])
    if lost:
        raise Refusal(
            f"cannot be rewritten to name the database {shown(database)}:"
            f" the rewritten {kind} loses what the DSN sets for {', '.join(lost)}"
        )
    return string


def main(argv):
    if argv[:1] in (["-h"], ["--help"]):
        print(__doc__, end="")
        return 0
    mode, database, rest = "host", "", argv
    reject_sslpassword = "--reject-sslpassword" in argv[2:]
    if reject_sslpassword:
        rest = argv[:2] + [value for value in argv[2:] if value != "--reject-sslpassword"]
    if len(rest) == 4 and rest[2] in ("--dbname", "--url") and rest[3] != "":
        mode, database, rest = rest[2][2:], rest[3], rest[:2]
    if len(rest) != 2 or "--reject-sslpassword" in rest:
        print(USAGE, file=sys.stderr)
        return 2
    name, what = rest
    dsn = os.environ.get(name)
    if dsn is None:
        print(f"{name} is not set", file=sys.stderr)
        return 1
    try:
        if mode == "host":
            print(host_and_keywords(dsn, what, reject_sslpassword=reject_sslpassword)[0])
        else:
            print(
                rewritten(
                    dsn, what, database, url=mode == "url", reject_sslpassword=reject_sslpassword
                )
            )
    except Refusal as refusal:
        print(f"{name} {refusal}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
