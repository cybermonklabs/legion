#!/usr/bin/env python3
"""loopback-dsn.py: print what libpq reads from a PostgreSQL DSN, or refuse the DSN.

usage:
  loopback-dsn.py NAME WHAT
  loopback-dsn.py NAME WHAT --dbname DATABASE
  loopback-dsn.py NAME WHAT --url

NAME is the environment variable that holds the DSN. WHAT is what the run does on that server,
in a few words, and a refusal that is about the host ends with it. The DSN is read from the
environment and never from the command line, so no process list holds its password.

The helper prints the host and exits 0 when libpq reads one loopback host from the DSN:
127.0.0.1, localhost or ::1. Every other answer is a refusal: one line on stderr that names what
libpq read and why, and exit 1. It refuses a DSN with a character that does not print, a DSN
whose host, hostaddr or service holds a character that does not print after libpq decodes it, a
DSN libpq cannot parse, a DSN with no host, a host list of more than one, a `hostaddr`
parameter, a `service` parameter, and a host that is not one of the three loopback names. It
takes a DSN whose other keywords hold what they like: it writes none of them back, and libpq
connects with what the DSN says.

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
surrogate (U+DCFF for the byte 0xFF) that no file can carry back to psql. A refusal names the
database, the host, and every keyword libpq does not read back as the DSN sets it.

`--url` prints the host as host mode does, and takes the DSN only where Go's net/url reads the
same host and port from the DSN's own text as libpq. It is the mode for a caller that hands the
DSN itself to a program that reads it with net/url (url.Parse), as the Go tests of
scripts/e2e/dispatch-served-addresses.sh and scripts/e2e/dispatch-broker.sh do. net/url reads a
URL's authority otherwise than libpq: it ends the URL at the first `#`, starts the query at the
first `?`, ends the authority at the first `/` or `?`, ends the user information at the
authority's last `@`, and starts the port at the host's last `:`. libpq ends the user
information at the first `@` before the first `/`, reads a `?` or `#` before that `@` as part of
it, and reads a `host` or `port` parameter of the query over the authority's. So libpq reads the
host localhost from `postgres://u@localhost:5432@10.1.2.3/db` and from
`postgres://evil.example?@localhost/db`, where net/url reads 10.1.2.3 and evil.example (measured
with url.Parse of Go 1.27.3). Past host mode's refusals, this mode refuses a DSN that is no
`postgres://` or `postgresql://` URL, from which net/url reads no host; a DSN that holds a `#`; a
DSN whose user information libpq and net/url end at different `@`s; a DSN whose user
information holds a character url.Parse refuses there, which is any but the ASCII letters, the
digits and -._:~!$&'()*+,;=% (validUserinfo in Go's net/url/url.go); and a DSN whose authority
net/url reads another host or port from than libpq reads, or none. The host alone is not enough:
net/url reads the host localhost from `postgres://localhost?host=10.1.2.3&x=@localhost/db`, as
libpq does, and starts its query at the first `?`, so the URL it writes back hands pgx the
parameter host=10.1.2.3, which libpq read as part of a user name. Where these checks pass, the
two read the same authority and the same query text, so the URL net/url writes back, with a path
and parameters of its own, names the server libpq read. A user name or a password writes its
`@`, `?` and `#`, and every other character outside that set, as its %XX escape (%40, %3F, %23).

libpq's own parser reads the DSN (PQconninfoParse, through ctypes), because a shell pattern and
libpq disagree about which text is the host:

  postgres://localhost?sslmode=disable@evil.example/db

libpq ends the user name at the first `@`, and a `?` does not end it, so libpq reads the user
`localhost?sslmode=disable` and the host `evil.example`. A pattern that ends the authority at the
first `?` reads the host `localhost`. The run would then create and drop databases on
evil.example. libpq also decodes a percent sign in a parameter key, so `%68ost=` reaches it as
`host=`, and it reads the whole DSN, so a newline in it hides nothing.

A refusal prints the host, the hostaddr or the service name it read, and prints that value only
when every character of it prints, so a refusal is one line and writes no escape sequence to the
terminal. It prints none of them, and `(not printed)` in its place, where libpq and Go's net/url
end the user name and password at different `@`s: libpq ends them at the first `@` before the
first `/`, net/url at the last `@` before the first `/`, `?` or `#`, so text libpq reads after its
`@` as the host can be part of the password to net/url. A refusal about another keyword names
that keyword and prints no value of it. It prints no other part of the DSN, because the user name
and the password are in it.

This helper needs libpq itself. Where ctypes.util.find_library("pq") finds none, every DSN is
refused and the refusal names libpq: there is no second, weaker check to fall back on.

Stage 1 also imports host_and_keywords and connection_string to construct its wrong-password
and proxied connections to the run's own database.
"""

import ctypes
import ctypes.util
import os
import string
import sys

USAGE = __doc__.split("\n\n", 2)[1]


LOOPBACK = ("127.0.0.1", "localhost", "::1")

URL_PREFIXES = ("postgresql://", "postgres://")

USERINFO = frozenset(string.ascii_letters + string.digits + "-._:~!$&'()*+,;=%")

NOT_PRINTED = "(not printed)"

WHY_NOT_PRINTED = (
    "; this refusal prints no value libpq read, since libpq and Go's net/url end the user name"
    " and password at different `@`s, and net/url can read that value as part of the password"
)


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
    """Return libpq, with the two functions this helper calls declared."""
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
        raise Refusal(f"cannot be read: this machine's {found} does not load: {error}") from error
    library.PQconninfoParse.restype = ctypes.POINTER(ConnInfoOption)
    library.PQconninfoParse.argtypes = [ctypes.c_char_p, ctypes.POINTER(ctypes.c_char_p)]
    library.PQconninfoFree.restype = None
    library.PQconninfoFree.argtypes = [ctypes.POINTER(ConnInfoOption)]
    return library


def parsed(library, dsn):
    """Return the keywords libpq reads from dsn, each with the value the DSN gives it.

    The parse applies no default and reads no environment variable: what comes back is what the
    DSN itself says. A value is decoded with errors="surrogateescape", which round-trips every
    byte, so the host this helper prints is the host libpq reads whatever bytes the DSN holds.
    A byte that is no UTF-8 text becomes a surrogate, U+DCFF for the byte 0xFF, which does not
    print: the --dbname mode refuses it with every other character it cannot write back, and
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


def user_info_ends_agree(dsn):
    """Return whether libpq and Go's net/url end the user name and password of dsn at the same
    `@`, or both read none.

    libpq ends them at the first `@` before the first `/`. net/url ends the URL at the first `#`,
    starts the query at the first `?`, ends the authority at the first `/`, and ends the user name
    and password at the authority's last `@`. Where the two differ, text libpq reads after its `@`
    can be part of the password to net/url. A keyword/value string holds no user name or password
    for net/url.
    """
    if not dsn.startswith(URL_PREFIXES):
        return True
    rest = dsn.partition("://")[2]
    authority = rest.partition("#")[0].partition("?")[0].partition("/")[0]
    return rest.partition("/")[0].find("@") == authority.rfind("@")


def host_and_keywords(dsn, what):
    """Return the one loopback host libpq reads from dsn and every keyword it reads, or raise
    the Refusal dsn earns."""
    code = unprintable_character(dsn)
    if code is not None:
        raise Refusal(
            f"holds U+{code:04X}, a character that does not print: libpq reads the whole DSN,"
            " and a reader that stops at the end of a line reads less of it"
        )
    read = parsed(libpq(), dsn.encode("utf-8", "surrogateescape"))

    agree = user_info_ends_agree(dsn)
    why = "" if agree else WHY_NOT_PRINTED
    for keyword in ("host", "hostaddr", "service"):
        code = unprintable_character(read.get(keyword, ""))
        if code is not None:
            raise Refusal(
                f"gives {keyword} U+{code:04X}, a character that does not print: libpq decodes a"
                " percent sign in the DSN, and this refusal prints no value that holds one"
            )
    if read.get("service", "") != "":
        raise Refusal(
            "must carry no service parameter: libpq reads"
            f" service={read['service'] if agree else NOT_PRINTED} from ~/.pg_service.conf, and"
            f" that entry can set hostaddr, which sends the connection to another address{why}"
        )
    if read.get("hostaddr", "") != "":
        raise Refusal(
            "must carry no hostaddr parameter: libpq reads"
            f" hostaddr={read['hostaddr'] if agree else NOT_PRINTED} and connects to that address,"
            f" whatever the host name is{why}"
        )
    host = read.get("host", "")
    if host == "":
        raise Refusal(f"names no host: libpq would read PGHOST or its own default, and {what}")
    hosts = host.split(",")
    if len(hosts) > 1:
        named = ", ".join(hosts) if agree else NOT_PRINTED
        raise Refusal(
            f"must name one host: libpq reads {len(hosts)} ({named}), and it connects to the next"
            f" one when the first does not answer{why}"
        )
    if host not in LOOPBACK:
        raise Refusal(
            "must name 127.0.0.1, localhost or ::1: libpq reads the host"
            f" {host if agree else NOT_PRINTED}, and {what}{why}"
        )
    return host, read


def rewritten(dsn, what, database):
    """Return the connection string that names database on the host dsn names, or raise the
    Refusal it earns. libpq reads the string back: the check is libpq's answer, not the rebuild.
    """
    host, read = host_and_keywords(dsn, what)
    agree = user_info_ends_agree(dsn)

    for keyword in sorted(read):
        code = unprintable_character(read[keyword])
        if code is not None:
            raise Refusal(
                f"gives {keyword} U+{code:04X}, a character that does not print: it reaches the"
                " rewritten connection string, where a caller writes that string into a file,"
                " and this refusal prints no value that holds one"
            )
    want = dict(read, dbname=database)
    string = connection_string(want)
    got = parsed(libpq(), string.encode("utf-8", "surrogateescape"))
    lost = sorted(keyword for keyword in want if got.get(keyword) != want[keyword])
    if lost:
        raise Refusal(
            f"cannot be rewritten to name the database {shown(database)} on the host"
            f" {host if agree else NOT_PRINTED}: the rewritten connection string loses what the DSN"
            f" sets for {', '.join(lost)}{'' if agree else WHY_NOT_PRINTED}"
        )
    return string


def net_url_host_and_port(hostport):
    """Return the host and the port Go's net/url reads from hostport, the part of a URL's
    authority past its user information, or None where url.Parse refuses it.

    It is parseHost of Go's net/url/url.go (Go 1.27.3) for a scheme that is not http or https,
    less the decode of a percent sign, which none of the three loopback names holds: a host that
    starts with `[` is an IPv6 address that ends at the last `]`, a `[` anywhere else is refused,
    a name or an IPv4 address in brackets is refused, any other host ends at its last `:`, and
    what follows the host is nothing, or a `:` and decimal digits.
    """
    opening = hostport.rfind("[")
    if opening > 0:
        return None
    if opening == 0:
        closing = hostport.rfind("]")
        if closing < 0:
            return None
        host, colon_port = hostport[1:closing], hostport[closing + 1 :]
        if ":" not in host:
            return None
    elif ":" in hostport:
        host, _, port = hostport.rpartition(":")
        colon_port = ":" + port
    else:
        host, colon_port = hostport, ""
    if colon_port[:1] not in ("", ":") or not set(colon_port[1:]) <= set("0123456789"):
        return None
    return host, colon_port[1:]


def url_host(dsn, what):
    """Return the one loopback host libpq reads from dsn where Go's net/url reads the same
    authority from the DSN's own text, or raise the Refusal dsn earns."""
    host, read = host_and_keywords(dsn, what)
    if not dsn.startswith(URL_PREFIXES):
        raise Refusal(
            f"must be a postgres:// or postgresql:// URL: libpq reads the host {host} from it, and"
            " Go's net/url, which the run hands the DSN to, reads no host from a keyword/value"
            " string"
        )
    if "#" in dsn:
        raise Refusal(
            "must hold no `#`: Go's net/url, which the run hands the DSN to, ends the URL at the"
            " first `#`, where libpq reads on; write a `#` of a user name, a password or a"
            " parameter as %23"
        )
    authority = dsn.partition("://")[2].partition("/")[0].partition("?")[0]
    at = authority.rfind("@")
    if not user_info_ends_agree(dsn):
        raise Refusal(
            "must end its user information at the same `@` for libpq and for Go's net/url, which"
            " the run hands the DSN to: libpq ends it at the first `@` before the first `/`, and"
            " net/url at the last `@` before the first `/` or `?`, so the two read different hosts;"
            " write an `@` or a `?` of the user name or the password as %40 or %3F"
        )
    if at >= 0 and not set(authority[:at]) <= USERINFO:
        raise Refusal(
            "must hold in its user name and password only the ASCII letters, the digits and"
            " -._:~!$&'()*+,;=%, the characters Go's net/url, which the run hands the DSN to,"
            " takes there; write each other character as its %XX escape"
        )
    reading = net_url_host_and_port(authority[at + 1 :])
    if reading != (host, read.get("port", "")):
        if reading is None:
            reads = "no host and port it can parse"
        elif reading[0] != host:
            reads = f"the host {reading[0]}" if reading[0] else "no host"
        else:
            reads = f"the host {host} with another port"
        raise Refusal(
            "must name in its authority the host and port libpq reads, where Go's net/url, which"
            f" the run hands the DSN to, reads them: libpq reads the host {host}, net/url reads"
            f" {reads}, and {what}"
        )
    return host



def main(argv):
    if argv[:1] in (["-h"], ["--help"]):
        print(__doc__, end="")
        return 0
    mode, database, rest = "host", "", argv
    if len(argv) == 4 and argv[2] == "--dbname" and argv[3] != "":
        mode, database, rest = "dbname", argv[3], argv[:2]
    elif len(argv) == 3 and argv[2] == "--url":
        mode, rest = "url", argv[:2]
    if len(rest) != 2:
        print(USAGE, file=sys.stderr)
        return 2
    name, what = rest
    dsn = os.environ.get(name)
    if dsn is None:
        print(f"{name} is not set", file=sys.stderr)
        return 1
    try:
        if mode == "dbname":
            print(rewritten(dsn, what, database))
        elif mode == "url":
            print(url_host(dsn, what))
        else:
            print(host_and_keywords(dsn, what)[0])
    except Refusal as refusal:
        print(f"{name} {refusal}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
