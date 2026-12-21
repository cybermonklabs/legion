#!/usr/bin/env python3
"""Keep the Job's gateway identity token in a file without logging the token.

The Job runs run_writer on a thread and frames its records. Call
wait_for_first_token before starting builds that need the file.
Times in the records are Unix seconds.
"""

import argparse
import base64
import json
import math
import os
import re
import sys
import tempfile
import time
from contextlib import closing
from http.client import HTTPConnection
from pathlib import Path
from urllib.parse import urlencode

DEFAULT_PERIOD = 1_200
_RETRY_SECONDS = 60
_FIRST_TOKEN_TIMEOUT = 300
_METADATA_HOST = "metadata.google.internal"
_METADATA_PATH = "/computeMetadata/v1/instance/service-accounts/default/identity"
_FIXTURE = Path(__file__).with_name("testdata") / "metadata_identity_claims.json"
_JWT = re.compile(r"([A-Za-z0-9_-]+)\.([A-Za-z0-9_-]+)\.[A-Za-z0-9_-]+")


class InvalidToken(ValueError):
    """The response is not a JWT or lacks a usable expiry."""


class TokenUnavailable(RuntimeError):
    """The run must stop; the message is safe to frame or print."""


def decode_jwt(token):
    """Read the JWT header and claims without checking the signature."""
    match = _JWT.fullmatch(token) if isinstance(token, str) else None
    if match:
        try:
            header, claims = (
                json.loads(base64.urlsafe_b64decode(part + "=" * (-len(part) % 4)))
                for part in match.groups()
            )
            if isinstance(header, dict) and isinstance(claims, dict):
                return header, claims
        except (ValueError, RecursionError):
            pass
    raise InvalidToken("expected a JWT with a header and claims")


def token_expiry(token):
    """Read the JWT's exp claim as Unix seconds without checking the signature."""
    try:
        _, claims = decode_jwt(token)
        exp = claims.get("exp")
        if type(exp) in (int, float) and math.isfinite(exp):
            return exp
    except (InvalidToken, OverflowError):
        pass
    raise InvalidToken("expected a JWT with a numeric expiry")


def metadata_token(audience):
    """Ask the GKE metadata server directly, with no proxy or redirects."""
    query = urlencode({"audience": audience, "format": "full"})
    with closing(HTTPConnection(_METADATA_HOST, timeout=5)) as connection:
        connection.request("GET", f"{_METADATA_PATH}?{query}", headers={"Metadata-Flavor": "Google"})
        with connection.getresponse() as answer:
            if answer.status != 200:
                raise OSError(f"metadata identity request returned HTTP {answer.status}")
            return answer.read().decode("ascii").strip()


class FakeTokenSource:
    """Mint 15-minute JWT-shaped test tokens with no real signature."""

    def __init__(self, mode, clock=time, *, file=None):
        if mode not in ("A", "B", "C"):
            raise ValueError("fake source mode must be A, B or C")
        if mode == "B" and file is None:
            raise ValueError("fake source B needs the destination file")
        self.mode = mode
        self.clock = clock
        self.file = Path(file) if file is not None else None
        self.fixture = json.loads(_FIXTURE.read_text(encoding="utf-8"))
        self.token = None
        self.exp = None

    def __call__(self, audience):
        now = self.clock.time()
        if self.token is not None:
            if self.mode == "B":
                # A returned token is not necessarily a written token.
                try:
                    written = self.file.read_bytes() == self.token.encode("ascii")
                except FileNotFoundError:
                    written = False
                if written:
                    raise ConnectionError("fake source refresh failed")
            if self.mode == "C" and self.exp - now > 180:
                return self.token

        iat = int(now)
        self.exp = iat + 900

        def encode(value):
            return base64.urlsafe_b64encode(json.dumps(value).encode()).decode().rstrip("=")

        claims = dict(self.fixture["claims"], aud=audience, iat=iat, exp=self.exp)
        self.token = ".".join((encode(self.fixture["header"]), encode(claims), self.fixture["signature"]))
        return self.token


def _file_expiry(path):
    try:
        return token_expiry(path.read_text(encoding="ascii").strip())
    except (FileNotFoundError, UnicodeDecodeError, InvalidToken):
        return None


def _write_token(path, token):
    stream = tempfile.NamedTemporaryFile(mode="w", encoding="ascii", dir=path.parent, delete=False)
    try:
        with stream:
            stream.write(token)
        os.rename(stream.name, path)
    except BaseException:
        Path(stream.name).unlink(missing_ok=True)
        raise


def run_writer(source, file, audience, emit, *, period=DEFAULT_PERIOD, clock=time):
    """Run until stopped or raise TokenUnavailable on startup or refresh failure.

    source(audience) returns a JWT string. clock supplies time() and sleep(seconds).
    The file has one writer. emit gets one dict per request: at, outcome (ok or
    failed), error (class name on failure), and exp only if the file was written.
    """
    if not math.isfinite(period) or period <= 0:
        raise ValueError("period must be positive and finite")
    path = Path(file)
    deadline = clock.time() + _FIRST_TOKEN_TIMEOUT
    exp = _file_expiry(path)
    if exp is not None and exp <= clock.time():
        exp = None
    last = None

    while True:
        now = clock.time()
        if last is not None:
            reason = last.get("error", "no later expiry")
            if exp is None and now >= deadline:
                raise TokenUnavailable(f"no first token after 300 s; request at {last['at']}: {reason}")
            # A sleep wakes a little late, so the request due at 60 s left finds
            # slightly less; stop only at the wake one second after it.
            if exp is not None and exp - now <= _RETRY_SECONDS - 1:
                raise TokenUnavailable(f"token has less than 60 s left; refresh at {last['at']}: {reason}")

        record = {"at": now, "outcome": "ok"}
        try:
            token = source(audience)
            new_exp = token_expiry(token)
            received_at = clock.time()
            if exp is None and received_at >= deadline:
                raise TimeoutError("first token deadline passed")
            if new_exp <= received_at:
                raise InvalidToken("token already expired")
            if exp is None or new_exp > exp:
                _write_token(path, token)
                exp = new_exp
                record["exp"] = exp
        except Exception as error:  # Never emit exception text: it could contain a token.
            record.update(outcome="failed", error=type(error).__name__)
        emit(record)
        last = record

        if exp is None:
            wake = min(now + _RETRY_SECONDS, deadline)
        else:
            retry_at = exp - period
            wake = now + _RETRY_SECONDS if retry_at <= now else min(now + period, retry_at)
            # At exactly 60 s a request can still refresh the file. If it doesn't,
            # stop one second later rather than sleeping right through expiry.
            wake = min(wake, exp - (_RETRY_SECONDS - 1))
        clock.sleep(max(0, wake - clock.time()))


def wait_for_first_token(file, *, clock=time):
    """Wait up to five minutes for the writer's usable file, or raise TokenUnavailable."""
    path = Path(file)
    deadline = clock.time() + _FIRST_TOKEN_TIMEOUT
    while clock.time() < deadline:
        exp = _file_expiry(path)
        if exp is not None and exp - clock.time() >= _RETRY_SECONDS:
            return
        clock.sleep(min(1, max(0, deadline - clock.time())))
    raise TokenUnavailable("no first token after 300 s")


def main(argv=None):
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--file", required=True, type=Path)
    parser.add_argument("--audience", required=True)
    parser.add_argument("--period", type=int, default=DEFAULT_PERIOD)
    parser.add_argument("--source", choices=("metadata", "fake-A", "fake-B", "fake-C"), default="metadata")
    args = parser.parse_args(argv)
    if args.period <= 0:
        parser.error("--period must be positive")
    source = (metadata_token if args.source == "metadata"
              else FakeTokenSource(args.source[-1], file=args.file))

    def emit(record):
        print(json.dumps(record), flush=True)

    try:
        run_writer(source, args.file, args.audience, emit, period=args.period)
    except TokenUnavailable as error:
        print(f"copy_token: {error}", file=sys.stderr, flush=True)
        return 1
    except KeyboardInterrupt:
        return 130


if __name__ == "__main__":
    sys.exit(main())
