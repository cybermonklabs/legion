#!/usr/bin/env python3
"""The read-only Dispatch client the search-measure scripts share.

Every call here is a GET, to the server the caller names or else DISPATCH_URL, by one of two
routes, so no URL and no token is ever written into this repository:

- Through `dispatch proxy` (`dispatch proxy --help`): where DISPATCH_PROXY_SOCKET is set, the
  caller names no token, and the server is DISPATCH_URL, each GET goes to that unix socket with no
  bearer, and the proxy sends it to the session's Dispatch with the session's broker token.
- Through the local `dispatch` command (`dispatch api --path <path>`): where DISPATCH_SEARCH_CLI
  is 1, the server is the session's own Dispatch and the caller names no token, each GET runs as
  that command, which signs the request with the session's own sign-in. The command takes the
  same path this client would send, answers its JSON on standard output, and reports a refusal on
  standard error, which this client raises as DispatchRefused with the status the command names.
  A session whose Dispatch credential is neither a bearer nor a broker token reaches Dispatch
  this way and no other.
- With a bearer, in every other case: the token the caller names, else the trimmed contents of
  the file DISPATCH_TOKEN_FILE names (DISPATCH_TOKEN is read when the file is not set). A server
  other than DISPATCH_URL is always read this way, since the proxy sends to the session's
  Dispatch alone.
"""

import http.client
import io
import json
import os
import queue
import re
import socket
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

SEARCH_QUALITY_VERSION = "1"
SEARCH_USER_AGENT = f"dispatch-search-quality/{SEARCH_QUALITY_VERSION}"


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):

        return None


def _origin(url):
    parts = urllib.parse.urlsplit(url)
    if not parts.hostname or parts.username is not None or parts.password is not None:
        raise ValueError("expected a host without user information")
    default_port = {"http": 80, "https": 443}.get(parts.scheme)
    if default_port is None:
        raise ValueError("expected an HTTP(S) origin")
    port = parts.port
    return parts.scheme, parts.hostname, default_port if port is None else port


class _SameOriginRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        try:
            same_origin = _origin(req.full_url) == _origin(newurl)
        except ValueError:
            same_origin = False
        if not same_origin:
            fp.close()
            raise DispatchRefused(code, "redirect to another origin")
        redirect = super().redirect_request(req, fp, code, msg, headers, newurl)
        bearer = req.get_header("Authorization")
        if redirect is not None and bearer is not None:
            redirect.add_unredirected_header("Authorization", bearer)
        return redirect


class _ProxyConnection(http.client.HTTPConnection):
    """A connection to `dispatch proxy`'s unix socket. The proxy reads no host, so the Host
    header names "dispatch", as `dispatch proxy --help` writes it."""

    def __init__(self, socket_path, timeout):
        super().__init__("dispatch", timeout=timeout)
        self.socket_path = socket_path

    def connect(self):
        self.sock = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.sock.settimeout(self.timeout)
        self.sock.connect(self.socket_path)


class ReadOnlyDispatch:

    def __init__(self, base=None, token=None, timeout=120.0, user_agent=None):
        dispatch_url = os.environ.get("DISPATCH_URL")
        base = base or dispatch_url
        if not base:
            raise RuntimeError("DISPATCH_URL is required")
        self.base = base.rstrip("/")
        proxy_socket = os.environ.get("DISPATCH_PROXY_SOCKET")
        if (os.environ.get("DISPATCH_TOKEN_BROKER") == "1" and not proxy_socket
                and dispatch_url and self.base == dispatch_url.rstrip("/")
                and not token and not os.environ.get("DISPATCH_TOKEN_FILE")
                and not os.environ.get("DISPATCH_TOKEN", "").strip()):
            raise RuntimeError('this session uses a broker token; run under '
                               '`dispatch proxy --socket "$(mktemp -d)/socket" -- <command>`')
        self.cli = False
        if not token and proxy_socket and dispatch_url and self.base == dispatch_url.rstrip("/"):


            self.proxy_socket, self.token = proxy_socket, None
        elif (not token and os.environ.get("DISPATCH_SEARCH_CLI") == "1"
                and dispatch_url and self.base == dispatch_url.rstrip("/")
                and not os.environ.get("DISPATCH_TOKEN_FILE")
                and not os.environ.get("DISPATCH_TOKEN", "").strip()):
            # The session's own sign-in, through `dispatch api`: a bearer and the proxy both take
            # precedence, so a run that names either keeps the route it named.
            self.proxy_socket, self.token, self.cli = None, None, True
        else:
            self.proxy_socket, self.token = None, token or _token()
        self.timeout = timeout
        self.user_agent = user_agent
        self.opener = urllib.request.build_opener(_SameOriginRedirect())

    def get(self, path, tries=5):
        return self._get(path, tries, json.load)

    def get_bytes(self, path, tries=5):
        return self._get(path, tries, lambda answer: answer.read())

    def _get(self, path, tries, decode):
        last, status = None, None
        headers = {}
        if self.user_agent is not None:
            headers["User-Agent"] = self.user_agent
        send = self._send_proxied if self.proxy_socket else (self._send_cli if self.cli else self._send)
        for attempt in range(tries):
            if attempt:
                time.sleep(1.0 * attempt)
            try:
                return send(path, headers, decode)
            except DispatchRefused:
                raise
            except urllib.error.HTTPError as error:
                body = error.read()[:400].decode("utf-8", "replace")
                last, status = f"{error.code} {body}", error.code
                if error.code < 500:
                    raise DispatchRefused(error.code, body) from error
            except Exception as error:  # noqa: BLE001 - a transport error is worth another try
                last, status = repr(error), None
        raise DispatchUnanswered(path, status, last)

    def _send(self, path, headers, decode):
        request = urllib.request.Request(self.base + path, headers=headers, method="GET")

        request.add_unredirected_header("Authorization", "Bearer " + self.token)
        with self.opener.open(request, timeout=self.timeout) as answer:
            return decode(answer)

    def _send_cli(self, path, headers, decode):
        if "?" in path:
            # `dispatch api` records each path it sends in the session's own results.jsonl, so a
            # query, which can hold a person's or an agent's search words, does not go this way.
            raise RuntimeError("a path with a query does not go through the dispatch command")

        """One GET as `dispatch api --path <path>`, with the session's own sign-in.

        The command sends the same path this client would send and writes its JSON to standard
        output. A refusal leaves a non-zero status and a message on standard error, which this
        raises as DispatchRefused with the status the message names, so both other routes and this
        one share _get's rule for what is refused and what is tried again. No token is read, named
        or printed here: the command holds the session's credential.
        """
        done = subprocess.run(["dispatch", "api", "--path", path], capture_output=True,
                              timeout=self.timeout, check=False)
        if done.returncode == 0:
            return decode(_CLIAnswer(done.stdout))
        # The command writes a refusal to standard output, so the body comes from whichever
        # stream carried it, and the same bytes reach the error _get reads from.
        spoken = done.stderr.strip() and done.stderr or done.stdout
        body = spoken[:400].decode("utf-8", "replace")
        status = _cli_status(body)
        if status is None:
            raise RuntimeError(f"dispatch api named no known code, exit {done.returncode}")
        raise urllib.error.HTTPError(self.base + path, status, body, None,
                                     io.BytesIO(spoken[:400]))

    def _send_proxied(self, path, headers, decode):
        """One GET through `dispatch proxy`'s socket, which adds the session's broker token.

        The proxy follows no redirect, and a redirect is not a 200 answer. Any answer that is not
        2xx raises as urllib's opener raises one, so both routes share _get's rule for what is
        refused and what is tried again.
        """
        connection = _ProxyConnection(self.proxy_socket, self.timeout)
        try:
            connection.request("GET", path, headers=headers)
            answer = connection.getresponse()
            if 200 <= answer.status < 300:
                return decode(answer)
            body = answer.read()
        finally:
            connection.close()
        raise urllib.error.HTTPError(self.base + path, answer.status, answer.reason, answer.headers,
                                     io.BytesIO(body))


# What `dispatch api` prints for each answer it refuses: its first word is Dispatch's own code,
# and the command exposes no status of its own, so this is the only machine-readable source.
# A code outside this map leaves the status unknown, and _send_cli then raises the refusal as a
# transport failure, which _get tries again and finally reports as unanswered: no status is
# invented from the message's words, where an issue key, a count or a year can read as one.
_CLI_STATUSES = {
    "BAD_REQUEST": 400, "UNAUTHORIZED": 401, "FORBIDDEN": 403, "NOT_FOUND": 404,
    "METHOD_NOT_ALLOWED": 405, "CONFLICT": 409, "GONE": 410, "PAYLOAD_TOO_LARGE": 413,
    "UNPROCESSABLE": 422, "UNPROCESSABLE_ENTITY": 422, "RATE_LIMITED": 429, "TOO_MANY": 429,
    "TOO_MANY_REQUESTS": 429, "INTERNAL": 500, "INTERNAL_ERROR": 500, "NOT_IMPLEMENTED": 501,
    "BAD_GATEWAY": 502, "UNAVAILABLE": 503, "SERVICE_UNAVAILABLE": 503, "TIMEOUT": 504,
    "GATEWAY_TIMEOUT": 504,
}


def _cli_status(text):
    """The HTTP status the first word of a `dispatch api` refusal names, else None.

    None means the message named no code this knows, so the caller must not call it a refusal.
    """
    found = re.match(r"\s*([A-Z][A-Z_]{2,30})\s*:", text)
    return _CLI_STATUSES.get(found[1]) if found else None


class _CLIAnswer(io.BytesIO):
    """What decode reads: the command's standard output, as a file and as read()."""


class DispatchRefused(Exception):

    def __init__(self, status, body):
        super().__init__(f"{status}: {body}")
        self.status = status
        self.body = body


class DispatchUnanswered(RuntimeError):
    """Every try of a GET failed. status is the last try's HTTP status, None for a transport error.

    The message names the path, which for a search holds the query: a record that must carry no
    Dispatch text keeps the class and the status alone.
    """

    def __init__(self, path, status, last):
        super().__init__(f"GET {path}: {last}")
        self.status = status


def _token():
    path = os.environ.get("DISPATCH_TOKEN_FILE")
    if path:
        with open(path) as handle:
            token = handle.read().strip()
        if not token:
            raise RuntimeError("DISPATCH_TOKEN_FILE is empty")
        return token
    token = os.environ.get("DISPATCH_TOKEN", "").strip()
    if not token:
        raise RuntimeError("DISPATCH_TOKEN is required when DISPATCH_TOKEN_FILE is not set")
    return token


def pmap(function, items, workers=12, label=None, every=200):
    """function over items, workers at a time, answers in the order of items.

    An item whose call raises keeps its exception as the answer, so one unreachable issue never
    ends a harvest; the caller counts them.
    """
    answers = [None] * len(items)
    work = queue.Queue()
    for index in range(len(items)):
        work.put(index)
    done = [0]
    lock = threading.Lock()

    def worker():
        while True:
            try:
                index = work.get_nowait()
            except queue.Empty:
                return
            try:
                answers[index] = function(items[index])
            except Exception as error:  # noqa: BLE001 - kept as this item's answer
                answers[index] = error
            with lock:
                done[0] += 1
                if label and done[0] % every == 0:
                    print(f"  {label}: {done[0]}/{len(items)}", file=sys.stderr, flush=True)

    threads = [threading.Thread(target=worker, daemon=True) for _ in range(workers)]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    return answers


def require_under_tmpdir(path):
    """Refuse an output directory outside $TMPDIR: a harvest of production is large, and this
    pod keeps everything large on the issue's own volume."""
    tmpdir = os.environ.get("TMPDIR")
    if not tmpdir:
        raise SystemExit("TMPDIR is not set: name the volume the corpus is written to")
    real = os.path.realpath(path)
    if not (real + os.sep).startswith(os.path.realpath(tmpdir) + os.sep):
        raise SystemExit(f"{path} is not under TMPDIR ({tmpdir})")
    return real
