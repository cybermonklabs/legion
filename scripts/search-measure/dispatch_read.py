#!/usr/bin/env python3
"""The read-only Dispatch client the search-measure scripts share.

Every call here is a GET, to the server the caller names or else DISPATCH_URL, by one of two
routes, so no URL and no token is ever written into this repository:

- Through `dispatch proxy` (`dispatch proxy --help`): where DISPATCH_PROXY_SOCKET is set, the
  caller names no token, and the server is DISPATCH_URL, each GET goes to that unix socket with no
  bearer, and the proxy sends it to the session's Dispatch with the session's broker token. The
  proxy sends no /healthz, which Dispatch answers without a credential, so that GET goes
  straight to DISPATCH_URL with none.
- Through the local `dispatch` command (`dispatch api --path <path>`): where DISPATCH_SEARCH_CLI
  is 1, the server is the session's own Dispatch and the caller names no token, each GET runs as
  that command, which signs the request with the session's own sign-in. The command takes the
  same path this client would send, answers its JSON on standard output, and reports a refusal on
  standard error, which this client raises as DispatchRefused with the status the command names.
  A session whose Dispatch credential is neither a bearer nor a broker token reaches Dispatch
  this way and no other. Of the paths with a query it takes only those whose query names an
  include, an exclude, a page, or the issue or the project of a list.
- With a bearer, in every other case: the token the caller names, else the trimmed contents of
  the file DISPATCH_TOKEN_FILE names (DISPATCH_TOKEN is read when the file is not set). A server
  other than DISPATCH_URL is always read this way, since the proxy sends to the session's
  Dispatch alone.
"""

import contextlib
import functools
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

from quality_set import Diagnostic, with_diagnostics

SEARCH_QUALITY_VERSION = "1"
SEARCH_USER_AGENT = f"dispatch-search-quality/{SEARCH_QUALITY_VERSION}"
LIST_LIMIT = 200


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

    def __init__(self, base=None, token=None, timeout=120.0, user_agent=None, pace=0.0):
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
        self.pace = pace
        self._turn = threading.Lock()
        self._next_start = 0.0
        self.opener = urllib.request.build_opener(_SameOriginRedirect())

    def get(self, path, tries=5):
        # The hosted command can write a diagnostic of its own after the answer and still exit 0,
        # so the first JSON value is taken and whatever follows it is left alone.
        return self._get(path, tries, _one_json)

    def get_page(self, path, tries=5):
        """The answer, and the target of the page after it: None where the answer links to none."""
        return self._get(path, tries, lambda answer: (_one_json(answer), _next_target(answer.headers)))

    def get_bytes(self, path, tries=5):
        # A file version's bytes are the answer itself, so nothing is stripped from them.
        return self._get(path, tries, lambda answer: answer.read(), raw=True)

    def _get(self, path, tries, decode, raw=False):
        last, status = None, None
        headers = {}
        if self.user_agent is not None:
            headers["User-Agent"] = self.user_agent
        send = self._send_proxied if self.proxy_socket else (self._send_cli if self.cli else self._send)
        if self.cli:
            send = functools.partial(self._send_cli, raw=raw)
        if self.proxy_socket and path == "/healthz":
            send = self._send_open
        for attempt in range(tries):
            if attempt:
                time.sleep(1.0 * attempt)
            with self._in_turn():
                try:
                    return send(path, headers, decode)
                except DispatchRefused:
                    raise
                except urllib.error.HTTPError as error:
                    try:
                        whole = error.read()
                    except Exception as unread:  # noqa: BLE001 - a body cut short is worth another try
                        last, status = f"{error.code} {unread!r}", error.code
                        continue
                    finally:
                        error.close()
                    body = whole[:400].decode("utf-8", "replace")
                    last, status = f"{error.code} {body}", error.code
                    if error.code < 500:
                        raise DispatchRefused(error.code, body, _problem_code(whole)) from error
                except Exception as error:  # noqa: BLE001 - a transport error is worth another try
                    last, status = repr(error), None
        raise DispatchUnanswered(path, status, last)

    @contextlib.contextmanager
    def _in_turn(self):
        """With a pace, one try at a time, the read of an error body included, each starting at least
        pace seconds after the one before."""
        if self.pace <= 0:
            yield
            return
        with self._turn:
            wait = self._next_start - time.monotonic()
            if wait > 0:
                time.sleep(wait)
            self._next_start = time.monotonic() + self.pace
            yield

    def _send(self, path, headers, decode):
        request = urllib.request.Request(self.base + path, headers=headers, method="GET")

        request.add_unredirected_header("Authorization", "Bearer " + self.token)
        with self.opener.open(request, timeout=self.timeout) as answer:
            return decode(answer)

    def _send_open(self, path, headers, decode):
        request = urllib.request.Request(self.base + path, headers=headers, method="GET")
        with self.opener.open(request, timeout=self.timeout) as answer:
            return decode(answer)

    def _send_cli(self, path, headers, decode, raw=False):
        """One GET as `dispatch api --path <path>`, with the session's own sign-in.

        The command sends the same path this client would send and writes its JSON to standard
        output. It writes a refusal to standard output too, with its own code word first and a
        non-zero status, so the refusal's own words always reach DispatchRefused; the status is
        the one that code names, and None where the map does not name it. No token is read, named
        or printed here: the command holds the session's credential.
        """
        query = urllib.parse.urlsplit(path).query
        if not {name for name, _ in urllib.parse.parse_qsl(query, keep_blank_values=True)} <= _CLI_QUERY_KEYS:
            # `dispatch api` records each path it sends in the session's own results.jsonl, so a
            # query that can hold a person's or an agent's search words does not go this way.
            # This refusal names no path, so the query reaches no message of this client either.
            raise DispatchRefused(None, "a path whose query names more than an include, an exclude, a page, an "
                                        "issue or a project does not go through the dispatch command; name a token for this read")
        done = subprocess.run(["dispatch", "api", "--path", path], capture_output=True,
                              timeout=self.timeout, check=False)
        if done.returncode == 0:
            # For a raw read the command writes its warnings to standard error, so standard
            # output is the answer's own bytes and nothing comes off them.
            return decode(_CLIAnswer(done.stdout if raw else _cli_warnings(done.stdout)))
        # The body keeps every word the command said, warnings included, so a diagnostic is not
        # cut down; the code is read from the view with the warnings off.
        spoken = done.stdout if _cli_code(_cli_warnings(done.stdout)[:400].decode(
            "utf-8", "replace")) else (done.stderr.strip() and done.stderr or done.stdout)
        body = spoken[:400].decode("utf-8", "replace")
        seen = _cli_warnings(spoken)[:400].decode("utf-8", "replace")
        code = _cli_code(seen)
        # The command states the status of the answer it could not use, so the code word is read
        # only where it did not: an older command, or a failure that reached no server.
        spoken_status = _spoken_status(done.stderr[:4000].decode("utf-8", "replace"))
        if spoken_status is not None:
            if spoken_status < 500:
                raise DispatchRefused(spoken_status, body, code)
            raise urllib.error.HTTPError(self.base + path, spoken_status, body, None,
                                         io.BytesIO(spoken[:400]))
        status = _cli_status(seen)
        if status is None and code in _CLI_RETRY_CODES:
            # The server answers this code with more than one status and every one of them is a
            # server failure, so the number is unknown and the decision is not: try it again, and
            # report it unanswered with no status rather than under a number it may not have had.
            raise _CLIRetry(body or f"dispatch api exited {done.returncode}")
        if status is None or status < 500:
            # A code that names no status keeps its words and is not tried again, since the
            # command already refused it; a 5xx is worth another try, as it is on the other routes.
            raise DispatchRefused(status, body or f"dispatch api exited {done.returncode}", code)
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


_CLI_QUERY_KEYS = frozenset({"include", "exclude", "limit", "offset", "page_token", "issue", "project"})

# What `dispatch api` prints for each answer it refuses: its first word is Dispatch's own code,
# and the command exposes no status of its own, so the code word is the only machine-readable
# source. A code of the form HTTP_<number> carries its own status. A code this map does not hold
# is still a refusal, and keeps its own words: the status is then None, and no number is read out
# of the message, where an issue key, a row count or a year can read as one.
_CLI_STATUSES = {
    "ACCOUNT_LACKS_POWER": 502,
    "ACCOUNT_NOT_LISTED": 502,
    "ACCOUNT_TOKENS_OFF": 502,
    "ACCOUNT_TOKEN_EXPIRED": 502,
    "ACCOUNT_TOKEN_INVALID": 502,
    "ACCOUNT_TOKEN_TOO_LONG_LIVED": 502,
    "ACTOR_SESSION_MISMATCH": 403,
    "AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE": 500,
    "AGENT_SECRETS_REFUSAL_UNDECLARED": 502,
    "AGENT_SECRETS_UNAVAILABLE": 503,
    "API_ROUTE_ENDED": 410,
    "ARTIFACT_DELETED": 410,
    "ARTIFACT_NOT_FOUND": 404,
    "ASK_NOT_FOUND": 404,
    "ASK_STATE_INVALID": 500,
    "BAD_REQUEST": 400,
    "BROKER_UNAVAILABLE": 503,
    "CHECK_RUN_UNREADABLE": 503,
    "CHECK_STATES_UNSETTLED": 503,
    "COMMENT_NOT_FOUND": 404,
    "CONFLICT": 409,
    "DATABASE_BUSY": 503,
    "DATABASE_UNAVAILABLE": 503,
    "DEFINE_NO_MODEL": 503,
    "DOC_SERVICE_UNAVAILABLE": 503,
    "ENVOY_REFILLING": 503,
    "ENVOY_UNAVAILABLE": 503,
    "FENCE_BUSY": 503,
    "FENCE_NOT_CHECKED": 503,
    "FILES_UNREADABLE": 503,
    "FILE_MISSING": 500,
    "FILE_STORE_UNCONFIGURED": 503,
    "FORBIDDEN": 403,
    "GITHUB_APP_UNCONFIGURED": 503,
    "GITHUB_UNREADABLE": 502,
    "GONE": 410,
    "IDENTITY_ERROR": 500,
    "INTERNAL": 500,
    "ISSUER_UNAVAILABLE": 503,
    "ISSUE_CHECKS_CHANGED": 503,
    "ISSUE_CHECKS_UNREADABLE": 503,
    "ISSUE_NOT_FOUND": 404,
    "MEMBER_KIND_UNCHECKABLE": 503,
    "MESSAGE_NOT_FOUND": 404,
    "METHOD_NOT_ALLOWED": 405,
    "NOTICE_RENDER_FAILED": 500,
    "NOT_FOUND": 404,
    "NOT_READY": 503,
    "NO_IDENTITY": 401,
    "NO_ROUTE": 404,
    "OIDC_ISSUER_UNAVAILABLE": 503,
    "OUTAGE_NOT_READY": 503,
    "PAYLOAD_TOO_LARGE": 413,
    "POD_VIEW_UNAVAILABLE": 503,
    "PROJECT_ACCESS_UNAVAILABLE": 503,
    "PROJECT_NOT_FOUND": 404,
    "PROOF_STORE_UNAVAILABLE": 503,
    "RATE_LIMITED": 503,
    "RECOVERY_UNREADABLE": 503,
    "REFERENCES_TIMEOUT": 503,
    "REQUEST_BODIES_BUSY": 503,
    "REQUEST_ENDED": 503,
    "REQUEST_TIMEOUT": 503,
    "REWRITE_NO_MODEL": 503,
    "RUM_DISABLED": 503,
    "RUM_INTAKE_UNAVAILABLE": 502,
    "RUN_REPORT_PULL_IDENTITY_UNAVAILABLE": 503,
    "SEARCH_BUSY": 503,
    "SEARCH_COVERAGE_FOLD_BEHIND": 503,
    "SEARCH_COVERAGE_NOT_FILLED": 503,
    "SEARCH_COVERAGE_TIMEOUT": 503,
    "SEARCH_ITEMS_NOT_FILLED": 503,
    "SEARCH_TIMEOUT": 503,
    "SERVICE_ENDED": 502,
    "SERVICE_UNAVAILABLE": 503,
    "SESSION_UNRECORDED": 503,
    "SHUTTING_DOWN": 503,
    "SIGNIN_UNAVAILABLE": 503,
    "SLOW_WRITE_CUT_OFF": 503,
    "SOURCE_MAPS_BUSY": 503,
    "STREAM_UNAVAILABLE": 503,
    "TASK_TAKE_FLEET_BEHIND": 503,
    "TEST_HOOK_FAILED": 500,
    "THREAD_FORBIDDEN": 403,
    "TIMEOUT": 504,
    "TOO_MANY": 429,
    "TOO_MANY_REQUESTS": 429,
    "TRANSACTION_OUTCOME_UNKNOWN": 503,
    "TRANSACTION_TIMEOUT": 503,
    "UNAUTHORIZED": 401,
    "UNAVAILABLE": 503,
    "UNPROCESSABLE": 422,
    "UNPROCESSABLE_ENTITY": 422,
    "VERSION_NOT_FOUND": 404,
    "WORKFLOW_UNREADABLE": 503,
    "WRITE_CONFLICT": 503,
}

# Codes the server answers with more than one status, every one of them a server failure:
# the number is unknown, but the decision is not, so a read of one is tried again and
# reported unanswered with no status, never refused and never given a number it may not
# have had. A code whose statuses span both sides, DOC_SCHEMA (409 on an artifact's text,
# 500 elsewhere), is in neither list: that one is refused once, with its own words.
_CLI_RETRY_CODES = frozenset({
    "FILE_STORE_UNAVAILABLE",
})

# dispatch_read_test reads the package packages/envoy/internal/dispatch/api/apicode and
# requires every code whose statuses are all 5xx to be above, so a code the server adds cannot
# quietly become a refusal this client never tries again.


def _cli_warnings(stream):
    """The command's own warning lines, which it writes before the answer, and the rest.

    A hosted `dispatch` prints `dispatch: warning: ...` to standard output ahead of the body, so
    those lines come off before anything reads the body as JSON or looks for a refusal's code.
    """
    kept = stream
    while kept.startswith(b"dispatch: "):
        line, _, rest = kept.partition(b"\n")
        if not _:
            break
        kept = rest
    return kept


def _spoken_status(stderr):
    """The status `dispatch api` stated for an answer it could not use, else None.

    A command that keeps standard error empty on a refusal states none, and its code word then
    decides. The number is taken where a command states it, because the word alone cannot always
    decide: FILE_STORE_UNAVAILABLE is 502 and 503, DOC_SCHEMA 409 and 500.
    """
    found = re.findall(r"^dispatch: status: ([1-5][0-9][0-9])\s*$", stderr, re.M)
    return int(found[-1]) if found else None


def _cli_code(text):
    found = re.match(r"\s*([A-Z][A-Z0-9_]{2,47})\s*:", text)
    return found[1] if found else None


def _cli_status(text):
    code = _cli_code(text)
    if code is None:
        return None
    named = re.fullmatch(r"HTTP_([1-5][0-9][0-9])", code)
    return int(named[1]) if named else _CLI_STATUSES.get(code)


def _problem_code(body):
    try:
        code = json.loads(body)["code"]
    except (ValueError, TypeError, KeyError):
        return None
    return code if isinstance(code, str) else None


def _next_target(headers):
    # A proxy may join an answer's Link headers with commas into one value.
    for value in headers.get_all("Link") or ():
        for target, parameters in re.findall(r'<([^>]*)>((?:[^",]|"[^"]*")*)', value):
            named = dict(re.findall(r';\s*([\w*-]+)=("[^"]*"|[^";\s]+)', parameters))
            if target.startswith("/") and named.get("rel") == '"next"':
                return target
    return None


def _one_json(answer):
    """The answer's one JSON value.

    Anything after it, a second value or any other text, means the output is not the one answer
    this read asked for, so it is refused rather than read as that answer: two values or a cut
    body must not pass as one good observation. The command keeps its own notes on standard
    error (dispatch-cli's `dispatch api` branch), so a clean answer has nothing after it.
    """
    text = answer.read()
    if isinstance(text, bytes):
        text = text.decode("utf-8")
    # JSON's own whitespace, which is narrower than str.strip's: a vertical tab after the answer
    # is not whitespace, and an answer followed by one is not the one answer this read asked for.
    body = text.lstrip(" \t\n\r")
    value, after = json.JSONDecoder().raw_decode(body)
    rest = body[after:].strip(" \t\n\r")
    if rest:
        raise ValueError(f"the answer is followed by {len(rest)} more characters")
    return value


class _CLIAnswer(io.BytesIO):
    """What decode reads: the command's standard output, as a file and as read()."""


class _CLIRetry(RuntimeError):
    """A `dispatch api` refusal whose code the server answers with several server failures.

    The retry loop treats it as a transport error, so the read is tried again and, if every try
    fails, reported unanswered with no status: the decision is known, the number is not.
    """


class DispatchRefused(Exception):
    """Dispatch refused the read. status is the HTTP status, or None where the answer named a
    code with no status of its own; body always holds the words Dispatch refused it with, and code
    is the refusal's code, or None where the answer named none."""

    def __init__(self, status, body, code=None):
        super().__init__(f"{status if status is not None else 'refused'}: {body}")
        self.status = status
        self.body = body
        self.code = code


class AnswerMalformed(RuntimeError):
    """A 200 answer that is no page, on a route whose answer is one."""


class DispatchUnanswered(RuntimeError):
    """Dispatch gave no whole answer: every try of a GET failed, or a list ended before its total.

    status is the last answer's HTTP status, None for a transport error. The message names the path,
    which for a search holds the query: a record that must carry no Dispatch text keeps the class and
    the status alone.
    """

    def __init__(self, path, status, last):
        super().__init__(f"GET {path}: {last}")
        self.status = status


def read_bearer(path):
    """The bearer in the file at path, without surrounding white space. ValueError names what is wrong
    with a file that holds none: it is empty, or the bearer holds a character outside printable ASCII.
    OSError and UnicodeError say the file cannot be read."""
    with open(path, encoding="utf-8") as handle:
        token = handle.read().strip()
    if not token:
        raise ValueError("bearer file is empty")
    if not all("!" <= character <= "~" for character in token):
        raise ValueError("invalid bearer file contents")
    return token


def _token():
    path = os.environ.get("DISPATCH_TOKEN_FILE")
    if path:
        try:
            return read_bearer(path)
        except (OSError, UnicodeError) as error:
            with_diagnostics(error, Diagnostic("DISPATCH_TOKEN_FILE", "cannot read bearer file"))
            raise
        except ValueError as error:
            raise with_diagnostics(RuntimeError(f"DISPATCH_TOKEN_FILE: {error}"),
                                   Diagnostic("DISPATCH_TOKEN_FILE", str(error))) from None
    token = os.environ.get("DISPATCH_TOKEN", "").strip()
    if not token:
        raise RuntimeError("DISPATCH_TOKEN is required when DISPATCH_TOKEN_FILE is not set")
    return token


def program_wrong(error):
    """Whether error says that the program and the server disagree on what is served.

    That is so for every item, so it is never one item that cannot be read.
    """
    return isinstance(error, AnswerMalformed) or (
        isinstance(error, DispatchRefused) and error.code in ("API_ROUTE_ENDED", "NO_ROUTE", "QUERY_KEY_UNKNOWN"))


def page_of(answer, route):
    """The items and the total of a list's or a search's 200 answer. A refusal names route, which
    holds no query."""
    items, total = (answer.get("items"), answer.get("total")) if isinstance(answer, dict) else (None, None)
    if not isinstance(items, list) or type(total) is not int:
        raise AnswerMalformed(f"GET {route} answered 200 without a list of items and their total")
    return items, total


def read_items(client, path):
    """Every row of a list that keeps its order while it is read, a page at a time.

    A list that ends with fewer rows than a page of it counted is refused.
    """
    rows, total = [], 0
    while True:
        items, counted = page_of(client.get(f"{path}?limit={LIST_LIMIT}&offset={len(rows)}"), path)
        rows.extend(items)
        total = max(total, counted)
        if len(rows) >= total:
            return rows
        if not items:
            raise DispatchUnanswered(path, 200, f"the list counts {total} items, and its pages held {len(rows)}")


def read_artifacts(client, **owner):
    """Every artifact of one issue (issue=) or one project (project=), a page at a time.

    Each page names the address of the next, and the last page names none. Pages that held fewer
    rows than one of them counted are refused.
    """
    path = "/api/v2/artifacts"
    target = f"{path}?{urllib.parse.urlencode(owner)}&limit={LIST_LIMIT}"
    rows, total = [], 0
    while target is not None:
        answer = client.get(target)
        items, counted = page_of(answer, path)
        rows.extend(items)
        total = max(total, counted)
        target = answer.get("next")
    if len(rows) < total:
        raise DispatchUnanswered(path, 200, f"the list counts {total} items, and its pages held {len(rows)}")
    return rows


def pmap(function, items, workers=12, label=None, every=200):
    """function over items, workers at a time, answers in the order of items.

    An item whose call raises keeps its exception as the answer, so one unreachable issue never
    ends a harvest; the caller counts them. An exception that is so for every item (program_wrong)
    is raised instead, and no further item is asked for.
    """
    answers = [None] * len(items)
    work = queue.Queue()
    for index in range(len(items)):
        work.put(index)
    done = [0]
    lock = threading.Lock()
    wrong = []

    def worker():
        while not wrong:
            try:
                index = work.get_nowait()
            except queue.Empty:
                return
            try:
                answers[index] = function(items[index])
            except Exception as error:  # noqa: BLE001 - kept as this item's answer
                answers[index] = error
                if program_wrong(error):
                    wrong.append(error)
            with lock:
                done[0] += 1
                if label and done[0] % every == 0:
                    print(f"  {label}: {done[0]}/{len(items)}", file=sys.stderr, flush=True)

    threads = [threading.Thread(target=worker, daemon=True) for _ in range(workers)]
    for thread in threads:
        thread.start()
    for thread in threads:
        thread.join()
    if wrong:
        raise wrong[0]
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
