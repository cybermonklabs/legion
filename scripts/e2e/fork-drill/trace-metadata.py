#!/usr/bin/env python3
"""trace-metadata.py: keep the allowlisted metadata of each HTTP exchange in a curl trace.

usage:
  trace-metadata.py --input FIFO --output FILE
  trace-metadata.py --fifo PATH --output FILE

Reads the stream `curl --trace-time --trace-ascii <FIFO>` writes, one line at a time, until the
last writer closes the FIFO, and writes one JSON object per HTTP exchange to FILE, one per line.
Each object holds these keys and no other:

  time                   the timestamp curl wrote on the request's "=> Send header" line
  method                 the request's method
  route                  the request target's path; the query string is dropped, a proxy request's
                         scheme and authority too, and a CONNECT keeps its host:port
  status                 the final response's status code, an integer (1xx answers are skipped)
  request_id             the x-github-request-id response header
  x-ratelimit-limit, x-ratelimit-remaining, x-ratelimit-used, x-ratelimit-reset,
  x-ratelimit-resource   the response headers of those names, as strings

A header the response does not carry is null. A request sent with no response is written with
status null. A transfer that fails before it sends a request (curl's "Failed to connect to",
"Could not resolve", connection and resolve timeouts) is written with method, route and status
null, at the time of the line that reports the failure, since curl writes no request line for it.

Header names are matched case-insensitively. Every other part of the stream is discarded as it
is read: every request header (authorization, cookie, proxy-authorization among them), every other
response header (set-cookie among them), every request and response body, TLS records and curl's
informational lines. A kept value must have the form its field allows (digits for the four
numeric rate headers, a lower-case word for the resource, letters, digits and `:._-` for the
request id, the characters of a URI path for the route), so no field can carry other bytes; a
value outside its form ends the run as an unreadable stream (exit 1).
Nothing read is written to a regular file: FILE holds only the objects above, and the raw stream
lives only in memory, one line at a time, beside the input's read-ahead buffer.

--input FIFO reads a FIFO its caller made. It must already exist, be a FIFO (not a symbolic link
to one), have mode 0600 and be owned by this user; anything else is refused before it is opened,
and the FIFO opened is checked again.
--fifo PATH makes that FIFO itself, with mode 0600, and removes it on exit. The caller starts curl
only once PATH is a FIFO, since curl given a path that does not exist creates a regular file there.
Either way FILE must not exist: it is created with mode 0600.

Exit 0: the stream was read to its end.
Exit 1: the stream is not one this program can read, or a write failed. The message names a line
        number and what was wrong, never a byte of the stream. The rest of the stream is read and
        discarded first, so curl's writes to the FIFO do not fail.
Exit 2: a usage error, or an input or output path refused before reading.
"""

import argparse
import json
import os
import re
import signal
import stat
import sys

# curl's --trace-ascii prints at most 64 bytes of a section on one line (dump() in curl's
# src/tool_cb_dbg.c). It starts a new line at each CRLF, which it does not print, so a line that
# is 64 characters long and is followed by one 64 bytes further on is wrapped, not ended.
WIDTH = 64
MAX_LINE = 1 << 16
MAX_REQUEST_LINE = 8192
MAX_VALUE = 256

RATE_HEADERS = (
    "x-ratelimit-limit",
    "x-ratelimit-remaining",
    "x-ratelimit-used",
    "x-ratelimit-reset",
    "x-ratelimit-resource",
)
FIELDS = ("time", "method", "route", "status", "request_id") + RATE_HEADERS

# Each kept response header, by its lower-case name: the field it fills and the form its value has.
DIGITS = re.compile(r"[0-9]{1,20}")
KEPT_HEADERS = {
    "x-github-request-id": ("request_id", re.compile(r"[A-Za-z0-9][A-Za-z0-9:._-]{0,127}")),
    "x-ratelimit-limit": ("x-ratelimit-limit", DIGITS),
    "x-ratelimit-remaining": ("x-ratelimit-remaining", DIGITS),
    "x-ratelimit-used": ("x-ratelimit-used", DIGITS),
    "x-ratelimit-reset": ("x-ratelimit-reset", DIGITS),
    "x-ratelimit-resource": ("x-ratelimit-resource", re.compile(r"[a-z][a-z0-9_]{0,63}")),
}

# A section line: "HH:MM:SS.ffffff == Info: <text>" or "HH:MM:SS.ffffff => Send header, N bytes (0xN)".
SECTION = re.compile(
    rb"(\d\d:\d\d:\d\d\.\d{6}) (?:== Info: (.*)|(=> Send|<= Recv) (header|data|SSL data), "
    rb"(\d+) bytes \(0x([0-9a-f]+)\))",
    re.DOTALL,
)
# A line of a section's bytes: its offset in the section, then at most WIDTH printable characters.
DUMP = re.compile(rb"([0-9a-f]{4,}): ([\x20-\x7e]{0,64})")

# The Info lines curl writes when a transfer ends before it sent a request.
UNSENT = (
    b"Failed to connect to ",
    b"Could not resolve ",
    b"Failed to resolve ",
    b"Connection timed out after ",
    b"Connection timeout after ",
    b"Resolving timed out after ",
)

REQUEST_START = re.compile(r"[A-Z]+ ")
REQUEST_LINE = re.compile(r"([A-Z]{1,20}) (\S+) HTTP/[0-9](?:\.[0-9])?")
STATUS_LINE = re.compile(r"HTTP/[0-9](?:\.[0-9])? ([1-5][0-9][0-9])(?: |$)")
ROUTE = re.compile(r"/[A-Za-z0-9._~%!$&'()*+,;=:@/-]{0,2047}")
AUTHORITY = re.compile(r"(?:[A-Za-z0-9.-]{1,253}|\[[0-9A-Fa-f:.]{2,45}\]):[0-9]{1,5}")
ABSOLUTE = re.compile(r"[A-Za-z][A-Za-z0-9+.-]*://[^/]*(/.*)?")


class Malformed(Exception):
    """The stream is not one this program can read. The message never holds a byte of it."""


class Refused(Exception):
    """A path refused before reading."""


class Discard:
    """A line that keeps nothing."""

    def feed(self, text):
        pass

    def finish(self):
        pass


DISCARD = Discard()


class RequestLine:
    """A request line, read with its query string dropped as each piece of it arrives."""

    def __init__(self, sanitizer, time, text):
        self.sanitizer = sanitizer
        self.time = time
        self.kept = []
        self.size = 0
        self.in_query = False
        self.feed(text)

    def feed(self, text):
        while text:
            if self.in_query:
                end = text.find(" ")
                if end < 0:
                    return
                self.in_query = False
                text = text[end:]
                continue
            mark = text.find("?")
            if mark < 0:
                self.keep(text)
                return
            self.keep(text[:mark])
            self.in_query = True
            text = text[mark + 1 :]

    def keep(self, text):
        self.size += len(text)
        if self.size > MAX_REQUEST_LINE:
            raise Malformed(f"line {self.sanitizer.lineno}: a request line longer than {MAX_REQUEST_LINE} characters")
        self.kept.append(text)

    def finish(self):
        self.sanitizer.request(self.time, "".join(self.kept))


class HeaderValue:
    """The value of a kept response header, which may span several dump lines."""

    def __init__(self, sanitizer, name, text):
        self.sanitizer = sanitizer
        self.name = name
        self.parts = []
        self.size = 0
        self.feed(text)

    def feed(self, text):
        self.size += len(text)
        if self.size > MAX_VALUE:
            raise Malformed(f"line {self.sanitizer.lineno}: the {self.name} header is longer than {MAX_VALUE} characters")
        self.parts.append(text)

    def finish(self):
        self.sanitizer.header(self.name, "".join(self.parts).strip(" "))


class Section:
    """A section of bytes curl dumped: its kind, the time on its line, and the bytes read so far."""

    def __init__(self, kind, time, size, lineno):
        self.kind = kind
        self.time = time
        self.size = size
        self.lineno = lineno
        self.last = None  # (offset, length) of its last dump line
        self.lines = 0  # logical lines started, in a header section


class Sanitizer:
    def __init__(self, write):
        self.write = write
        self.lineno = 0
        self.section = None
        self.in_info = False
        self.line = None
        self.exchange = None
        self.phase = None  # "status", "interim" or "headers": what the open exchange waits for
        self.requests = 0

    def feed(self, raw):
        self.lineno += 1
        if not raw.endswith(b"\n"):
            raise Malformed(f"line {self.lineno}: the stream ends inside a line")
        raw = raw[:-1]
        if self.section is not None:
            dump = DUMP.fullmatch(raw)
            if dump is not None:
                self.dump(int(dump[1], 16), dump[2].decode("ascii"))
                return
        found = SECTION.fullmatch(raw)
        if found is None:
            if self.in_info:
                return  # the rest of an Info text that holds a line break
            raise Malformed(f"line {self.lineno}: not a line of curl --trace-time --trace-ascii")
        self.end_section()
        time = found[1].decode("ascii")
        if found[3] is None:
            self.in_info = True
            if found[2].startswith(UNSENT):
                self.unsent(time)
            return
        self.in_info = False
        size = int(found[5])
        if size != int(found[6], 16):
            raise Malformed(f"line {self.lineno}: a section whose two byte counts differ")
        kind = found[4].decode("ascii")
        if kind == "header":
            kind = "send" if found[3] == b"=> Send" else "recv"
        else:
            kind = "data"
        self.section = Section(kind, time, size, self.lineno)

    def dump(self, offset, text):
        section = self.section
        if section.last is None:
            if offset != 0:
                raise Malformed(f"line {self.lineno}: a section's first line does not start at offset 0")
            starts = True
        else:
            before, length = section.last
            if length == WIDTH and offset == before + WIDTH:
                starts = False
            elif offset == before + length + 2:
                starts = True
            else:
                raise Malformed(f"line {self.lineno}: an offset that does not follow the line before it")
        if offset + len(text) > section.size:
            raise Malformed(f"line {self.lineno}: a line past the end of its section")
        section.last = (offset, len(text))
        if section.kind == "data":
            return
        if not starts:
            self.line.feed(text)
            return
        self.finish_line()
        section.lines += 1
        if section.kind == "send":
            self.line = self.request_line(section, text)
        else:
            self.line = self.response_line(text)

    def end_section(self):
        section = self.section
        if section is None:
            return
        self.section = None
        if section.last is None:
            read = 0
            ends = (0,)
        else:
            offset, length = section.last
            read = offset + length
            ends = (read, read + 2)
        if section.size not in ends:
            raise Malformed(f"line {section.lineno}: a section of {section.size} bytes whose lines hold {read}")
        self.finish_line()

    def finish_line(self):
        line, self.line = self.line, None
        if line is not None:
            line.finish()

    def request_line(self, section, text):
        if section.lines == 1:
            if REQUEST_START.match(text):
                return RequestLine(self, section.time, text)
            if self.exchange is None or self.phase != "status":
                raise Malformed(f"line {self.lineno}: a request header section that starts with no request line")
        return DISCARD  # the rest of a request's headers, kept by none

    def request(self, time, line):
        found = REQUEST_LINE.fullmatch(line)
        route = found and route_of(found[1], found[2])
        if route is None:
            raise Malformed(f"line {self.lineno}: a request line this cannot read")
        if self.exchange is not None:
            self.flush()
        self.exchange = dict.fromkeys(FIELDS)
        self.exchange.update(time=time, method=found[1], route=route)
        self.phase = "status"
        self.requests += 1

    def response_line(self, text):
        if self.exchange is None:
            if self.requests == 0:
                raise Malformed(f"line {self.lineno}: a response header before any request")
            if STATUS_LINE.match(text):
                raise Malformed(f"line {self.lineno}: a response status line with no request open")
            return DISCARD  # a trailer of the exchange already written
        if self.phase == "status":
            found = STATUS_LINE.match(text)
            if found is None:
                raise Malformed(f"line {self.lineno}: a response header before its status line")
            status = int(found[1])
            if status < 200:
                self.phase = "interim"
            else:
                self.exchange["status"] = status
                self.phase = "headers"
            return DISCARD  # the reason phrase
        if text == "":  # a line continues only after one of WIDTH characters, so this one is empty
            if self.phase == "interim":
                self.phase = "status"
            else:
                self.flush()
            return DISCARD
        if self.phase == "headers":
            colon = text.find(":")
            name = text[:colon].lower()
            if colon > 0 and name in KEPT_HEADERS:
                return HeaderValue(self, name, text[colon + 1 :])
        return DISCARD

    def header(self, name, value):
        field, form = KEPT_HEADERS[name]
        if not form.fullmatch(value):
            raise Malformed(f"line {self.lineno}: the {name} header holds a value not of its form")
        if self.exchange[field] is not None:
            raise Malformed(f"line {self.lineno}: a response that carries {name} twice")
        self.exchange[field] = value

    def unsent(self, time):
        if self.exchange is not None:
            self.flush()
        failed = dict.fromkeys(FIELDS)
        failed["time"] = time
        self.write(failed)

    def flush(self):
        exchange, self.exchange, self.phase = self.exchange, None, None
        self.write(exchange)

    def finish(self):
        self.end_section()
        if self.exchange is not None:
            self.flush()


def route_of(method, target):
    """The route of a request target: its path. None for a target this cannot read."""
    if method == "CONNECT":
        return target if AUTHORITY.fullmatch(target) else None
    if target == "*":
        return target
    if not target.startswith("/"):
        absolute = ABSOLUTE.fullmatch(target)
        if absolute is None:
            return None
        target = absolute[1] or "/"  # the scheme and the authority, with any user info, are dropped
    return target if ROUTE.fullmatch(target) else None


def private_fifo(info, path):
    if not stat.S_ISFIFO(info.st_mode):
        raise Refused(f"--input {path} is not a FIFO")
    mode = stat.S_IMODE(info.st_mode)
    if mode != 0o600:
        raise Refused(f"--input {path} has mode {mode:04o}, not 0600")
    if info.st_uid != os.geteuid():
        raise Refused(f"--input {path} is owned by uid {info.st_uid}, not this user ({os.geteuid()})")


def writer(fd):
    def write(exchange):
        data = memoryview((json.dumps(exchange, separators=(",", ":")) + "\n").encode("ascii"))
        while data:
            data = data[os.write(fd, data) :]

    return write


def drain(stream):
    while stream.read(1 << 16):
        pass


def parse_args(argv):
    parser = argparse.ArgumentParser(
        prog="trace-metadata.py",
        description="Keep the allowlisted metadata of each HTTP exchange in a curl --trace-time --trace-ascii stream.",
    )
    source = parser.add_mutually_exclusive_group(required=True)
    source.add_argument("--input", metavar="FIFO", help="a FIFO of this user's, mode 0600, that curl writes")
    source.add_argument("--fifo", metavar="PATH", help="make the FIFO at PATH, mode 0600, and remove it on exit")
    parser.add_argument("--output", metavar="FILE", required=True, help="the JSON lines file to create, mode 0600")
    return parser.parse_args(argv)


def run(args):
    expected = None
    if args.input is not None:
        try:
            expected = os.lstat(args.input)
        except OSError as error:
            raise Refused(f"--input {args.input}: {error.strerror}") from None
        private_fifo(expected, args.input)
    try:
        out = os.open(args.output, os.O_WRONLY | os.O_CREAT | os.O_EXCL | os.O_NOFOLLOW | os.O_CLOEXEC, 0o600)
    except OSError as error:
        raise Refused(f"--output {args.output}: {error.strerror}") from None
    made = None
    written = 0
    try:
        os.fchmod(out, 0o600)
        path = args.input
        if args.fifo is not None:
            try:
                os.mkfifo(args.fifo, 0o600)
            except OSError as error:
                raise Refused(f"--fifo {args.fifo}: {error.strerror}") from None
            made = path = args.fifo
        fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_CLOEXEC)  # waits for curl to open it
        with os.fdopen(fd, "rb") as stream:
            opened = os.fstat(fd)
            if expected is not None and (opened.st_dev, opened.st_ino) != (expected.st_dev, expected.st_ino):
                raise Refused(f"--input {path} was replaced before it was opened")
            private_fifo(opened, path)
            write = writer(out)

            def counted(exchange):
                nonlocal written
                write(exchange)
                written += 1

            sanitizer = Sanitizer(counted)
            try:
                while True:
                    raw = stream.readline(MAX_LINE + 1)
                    if not raw:
                        break
                    if len(raw) > MAX_LINE:
                        raise Malformed(f"line {sanitizer.lineno + 1}: a line longer than {MAX_LINE} bytes")
                    sanitizer.feed(raw)
                sanitizer.finish()
            except (Malformed, OSError):
                drain(stream)
                raise
    except Refused:
        if written == 0:
            os.unlink(args.output)
        raise
    finally:
        os.close(out)
        if made is not None:
            os.unlink(made)
    return written


def main(argv):
    args = parse_args(argv)
    os.umask(0o077)
    signal.signal(signal.SIGTERM, lambda *_: sys.exit(143))
    try:
        run(args)
    except Refused as error:
        print(f"trace-metadata: refused: {error}", file=sys.stderr)
        return 2
    except Malformed as error:
        print(f"trace-metadata: unreadable trace: {error}", file=sys.stderr)
        return 1
    except OSError as error:
        print(f"trace-metadata: {error.strerror or type(error).__name__}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
