"""A stand-in for the `/api/v2` and `/api/internal` reads of Dispatch, shared by the tests.

A test gives it a table: each path beside the rows of its list, the members of its item, or the
bytes of its file version. The table for the issue list names its project, as
`/api/v2/issues?project=ALPHA`. The stand-in answers a target from that table by the rules the
server keeps, so a caller that reads one page of a longer list, sends a key the route does not
declare, leaves out the include a member needs, excludes a member it then uses, or asks a route of
another version is seen to.
"""

import hashlib
import json
import re
import threading
from dataclasses import dataclass, field
from datetime import datetime
from http.server import BaseHTTPRequestHandler
from urllib.parse import parse_qsl, urlencode, urlsplit

from dispatch_read import DispatchRefused


@dataclass(frozen=True)
class _Route:
    path: str
    missing: str = "NO_ROUTE"
    keys: frozenset = frozenset()
    include: dict = field(default_factory=dict)
    most: int = 200
    exclude: dict = field(default_factory=dict)

    def serves(self, path):
        return re.fullmatch(re.sub(r"\{\w+\}", "[^/]+", self.path), path)


_SEARCH_RECORDS = "/api/internal/search-records"
_LIST = frozenset({"limit", "offset"})
_ROUTES = (
    _Route("/api/v2/projects", keys=_LIST),
    _Route("/api/v2/projects/{key}/artifacts", "PROJECT_NOT_FOUND", _LIST),
    _Route("/api/v2/issues", keys=_LIST | {"project", "continuation", "page_token"}, most=250),
    _Route("/api/v2/issues/{key}", "ISSUE_NOT_FOUND", frozenset({"include", "exclude"}), {"children": ("children",)},
           exclude={"artifacts": ("artifacts",)}),
    _Route("/api/v2/issues/{key}/artifacts", "ISSUE_NOT_FOUND", _LIST),
    _Route("/api/v2/issues/{key}/comments", "ISSUE_NOT_FOUND", _LIST, most=5000),
    _Route("/api/v2/issues/{key}/asks", "ISSUE_NOT_FOUND", _LIST),
    _Route("/api/v2/artifacts/{id}", "ARTIFACT_NOT_FOUND", frozenset({"include"}),
           {"text": ("markdown", "version"), "blocks": ("blocks",)}),
    _Route("/api/v2/artifacts/{id}/versions", "ARTIFACT_NOT_FOUND", _LIST),
    _Route("/api/v2/artifacts/{id}/versions/{number}", "VERSION_NOT_FOUND"),
    _Route("/api/v2/artifacts/{id}/comments", "ARTIFACT_NOT_FOUND", _LIST, most=5000),
    _Route("/api/v2/artifacts/{id}/asks", "ARTIFACT_NOT_FOUND", _LIST),
    _Route("/api/v2/comments/{id}", "COMMENT_NOT_FOUND"),
    _Route("/api/v2/asks/{id}", "ASK_NOT_FOUND"),
    _Route("/api/v2/search-results", keys=_LIST | {"q", "project", "author", "from", "keywords_only"}, most=50),
    _Route("/api/internal/search-coverage"),
    _Route(_SEARCH_RECORDS, keys=frozenset({"from", "to", "caller_kind", "client_prefix", "limit", "page_token"})),
)


def problem(status, code):
    """The body of a refusal, as application/problem+json carries it."""
    return {"type": "about:blank", "title": code, "status": status, "detail": f"refused with {code}", "code": code}


def _asked(target):
    parts = urlsplit(target)
    return (parts.path, dict(parse_qsl(parts.query, keep_blank_values=True)),
            next((route for route in _ROUTES if route.serves(parts.path)), None))


def _members(target, key):
    """The members an include or an exclude names: a key given twice names those of both, and an
    empty member is one that no route declares."""
    return {member for name, value in parse_qsl(urlsplit(target).query, keep_blank_values=True) if name == key
            for member in value.split(",")}


def refusal(target):
    """The status and the body that refuse a GET of target whatever the server holds, else None."""
    path, query, route = _asked(target)
    if route is None:
        return 404, problem(404, "NO_ROUTE")
    if not query.keys() <= route.keys:
        return 400, problem(400, "QUERY_KEY_UNKNOWN")
    if path == "/api/v2/search-results" and not query.get("project", "-").strip():
        return 400, problem(400, "INVALID_PROJECT")
    if any(not _members(target, key) <= declared.keys()
           for key, declared in (("include", route.include), ("exclude", route.exclude))):
        return 400, problem(400, "INVALID_QUERY")
    if path == _SEARCH_RECORDS and not 0 <= int(query.get("limit", 50)) <= route.most:
        return 400, problem(400, "INVALID_INPUT")
    return None


def serve(table, target):
    """The status, the body and the target of the next page, if any, that answer a GET of target."""
    refused = refusal(target)
    if refused is not None:
        return *refused, None
    path, query, route = _asked(target)
    held = table.get(f"{path}?project={query['project']}" if "project" in query else path)
    if held is None:
        return 404, problem(404, route.missing), None
    if path == _SEARCH_RECORDS:
        return 200, records_page(held, query), None
    if isinstance(held, list):
        return _page(route, path, held, query)
    if isinstance(held, bytes):
        return 200, held, None
    asked, excluded = _members(target, "include"), _members(target, "exclude")
    left_out = {member for name, members in route.include.items() if name not in asked for member in members}
    left_out |= {member for name in excluded for member in route.exclude[name]}
    return 200, {member: value for member, value in held.items() if member not in left_out}, None


def _page(route, path, rows, query):
    limit = int(query.get("limit", 50))
    if not 1 <= limit <= route.most:
        return 400, problem(400, "INVALID_LIMIT"), None
    kept = "page_token" in query or query.get("continuation") == "true"
    if kept and "offset" in query:
        return 400, problem(400, "PAGE_TOKEN_OFFSET"), None
    start = int(query["page_token"].removeprefix("kept-")) if "page_token" in query else int(query.get("offset", 0))
    page, following = rows[start:start + limit], None
    if kept and start + limit < len(rows):
        following = f"{path}?limit={limit}&project={query['project']}&page_token=kept-{start + limit}"
    return 200, {"items": page, "total": len(rows), "limit": limit, "offset": start}, following


def records_page(records, query, *, most=200):
    """The page of records that `/api/internal/search-records` answers to query, a name and its value each:
    the records searched in its window whose client starts with its client_prefix, ordered by the time and
    the id, behind the place its page_token holds, at most most of them. The total counts the whole window,
    and next is the address of the page after this one, as the server answers them. A query without both
    bounds of the window fails, as the server refuses it."""
    start, end = (datetime.fromisoformat(query[bound]) for bound in ("from", "to"))
    rows = sorted((row for row in records
                   if start <= datetime.fromisoformat(row["searched_at"]) < end
                   and row["client"].startswith(query.get("client_prefix", ""))),
                  key=lambda row: (row["searched_at"], row["id"]))
    at, _, last = query.get("page_token", "").partition(",")
    behind = [row for row in rows if (row["searched_at"], row["id"]) > (at, last)]
    page, following = behind[:min(int(query.get("limit", 50)), most)], None
    if page and len(page) < len(behind):
        token = f"{page[-1]['searched_at']},{page[-1]['id']}"
        following = f"{_SEARCH_RECORDS}?{urlencode(query | {'page_token': token})}"
    return {"items": page, "total": len(rows), "next": following}


class V2Reads:
    """The client a program reads with, answered from a table. reads holds each path without its query,
    targets each path with it."""

    base = "https://example.invalid"

    def __init__(self, routes=None):
        self.routes = {} if routes is None else routes
        self.reads = []
        self.targets = []

    def _read(self, target):
        self.reads.append(urlsplit(target).path)
        self.targets.append(target)
        status, body, following = serve(self.routes, target)
        if status != 200:
            raise DispatchRefused(status, json.dumps(body), body["code"])
        return body if isinstance(body, bytes) else json.loads(json.dumps(body)), following

    def get(self, path, tries=5):
        return self._read(path)[0]

    def get_page(self, path, tries=5):
        return self._read(path)

    def get_bytes(self, path, tries=5):
        return self._read(path)[0]


def file_id(issue, slug):
    """The id of an issue's file. It is no slug, so a read by the wrong one of the two finds nothing."""
    return f"file-of-{issue}-{slug}"


def file_row(issue, slug, *, name=None, version=1):
    """One file as an artifact list answers it, its newest version version."""
    return {"kind": "file", "id": file_id(issue, slug), "slug": slug, "name": name or slug,
            "latest_version": version, "version_count": version}


def file_path(issue, slug, version=1):
    """The path of one version of an issue's file."""
    return f"/api/v2/artifacts/{file_id(issue, slug)}/versions/{version}"


def directory_routes(directory, issue, documents=()):
    """The artifacts of an issue whose file versions lie at directory/<issue>.<number>.<name>."""
    files = {}
    for path in sorted(directory.glob(f"{issue}.*")):
        _, number, name = path.name.split(".", 2)
        files.setdefault(name, {})[int(number)] = path.read_bytes()
    listed, routes = list(documents), {}
    for name, versions in files.items():
        slug = name.replace(".", "-")
        listed.append(file_row(issue, slug, name=name, version=max(versions)))
        routes[f"/api/v2/artifacts/{file_id(issue, slug)}/versions"] = [
            {"number": number, "token": "sha256:" + hashlib.sha256(versions[number]).hexdigest()}
            for number in sorted(versions)]
        routes.update({file_path(issue, slug, number): held for number, held in versions.items()})
    return {f"/api/v2/issues/{issue}/artifacts": listed, **routes}


class QuietHandler(BaseHTTPRequestHandler):
    """A stand-in server's handler that logs nothing and answers with JSON or bytes."""

    def log_message(self, *_args):
        pass

    def respond(self, status, body, *, links=(), location=None):
        """Answer status with body, JSON unless it is bytes, each of links as a Link header, and location,
        if any, as the Location header."""
        if not isinstance(body, bytes):
            body = json.dumps(body).encode()
        self.send_response(status)
        for link in links:
            self.send_header("Link", link)
        if location is not None:
            self.send_header("Location", location)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)


def serving(test, server):
    """server, answering on a thread of its own until test ends."""
    test.addCleanup(server.server_close)
    thread = threading.Thread(target=server.serve_forever, kwargs={"poll_interval": 0.02}, daemon=True)
    thread.start()
    test.addCleanup(thread.join)
    test.addCleanup(server.shutdown)
    return server
