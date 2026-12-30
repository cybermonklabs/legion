"""Read search-quality inputs from Dispatch and publish saved answers."""

import hashlib
import json
import os
import re
import subprocess
import tempfile
from concurrent.futures import ThreadPoolExecutor
from dataclasses import dataclass, replace
from datetime import datetime
from pathlib import Path
from urllib.parse import quote

from dispatch_read import DispatchRefused, DispatchUnanswered, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_run import block_reference
from quality_set import (REFERENCE_SET_ISSUE, Diagnostic, SetRefused, item_owner, read_set, read_set_header,
                         with_diagnostics)

PREFETCH_WORKERS = 6


def read_versioned_set(data, issue, version=None, *, meta=None, blind_gate=False):
    """Check the expected version before validating rows from local or Dispatch files."""
    if meta is None:
        meta = read_set_header(data)
    declared = meta.get("version")
    source = f"set-v{version}.jsonl.gz" if version is not None else "local set"
    if version is not None and (type(declared) is not int or declared != version):
        reason = (f"header declares set version {declared}" if type(declared) is int
                  else "header version must be an integer")
        raise with_diagnostics(SetRefused(f"{source}: {reason}"), Diagnostic(source, reason), blind=blind_gate)
    try:
        return read_set(data, issue)
    except SetRefused as error:
        if not blind_gate or (type(declared) is int and declared in (1, 2)):
            raise
        rows = [replace(detail, source=source) for detail in getattr(error, "safe_diagnostics", ())]
        raise with_diagnostics(SetRefused(f"{source}: invalid frozen set"),
                               Diagnostic(source, "invalid frozen set"), *rows, blind=True) from None


class SetArtifacts:
    """Read a set issue's artifacts, pinned to the versions listed at construction."""

    def __init__(self, issue, client=None):
        self.issue = issue
        self.client = client if client is not None else ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
        self.path = f"/api/v1/issues/{quote(issue, safe='')}/artifacts"
        try:
            artifacts = self.client.get(self.path)
        except DispatchRefused as error:
            detail = Diagnostic("set artifacts", "could not list artifacts", http_status=error.status)
            raise with_diagnostics(DispatchRefused(error.status, f"{issue}: {error.body}"), detail) from error
        self.documents = {row["name"]: row["id"] for row in artifacts if row["kind"] == "doc"}
        self.files = {row.get("name"): row["slug"] for row in artifacts if row["kind"] == "file"}
        self._histories = {
            row["slug"]: sorted(row["versions"], key=lambda version: version["number"])
            for row in artifacts if row["kind"] == "file" and row.get("versions")
        }
        self.versions = {slug: versions[-1] for slug, versions in self._histories.items()}
        self._downloads = {}

    def file_versions(self, name):
        """Return the listed versions of a file in oldest-first order."""
        return self._histories.get(self.files.get(name), ())

    def _download(self, slug, version=None):
        if version is None:
            version = self.versions[slug]["number"]
        key = slug, version
        if key not in self._downloads:
            self._downloads[key] = self.client.get_bytes(f"{self.path}/{quote(slug, safe='')}/versions/{version}")
        return self._downloads[key]

    def read_file(self, slug, version=None):
        """Read a listed file, using its newest version unless specified."""
        if slug not in self.versions:
            raise SetRefused(f"{self.issue}: no {slug} file")
        return self._download(slug, version)

    def file_token(self, name):
        """Return the token an upload must replace, if the file exists."""
        versions = self.file_versions(name)
        return versions[-1].get("token") if versions else None

    def read_document(self, name):
        if name not in self.documents:
            raise SetRefused(f"{self.issue}: no {name} document")
        try:
            return self.client.get(f"/api/v1/artifacts/{quote(self.documents[name], safe='')}/text")["markdown"]
        except DispatchRefused as error:
            raise DispatchRefused(error.status, f"{self.issue}: {name}: {error.body}") from error

    def read_judgments(self, name):
        slug = self.files.get(name)
        if slug not in self.versions:
            return b"", None
        return self._download(slug), self.file_token(name)

    def _newest_frozen_input(self, min_version, *, blind_gate=False):
        candidates = []
        for slug in self.versions:
            match = re.fullmatch(r"set-v([1-9][0-9]*)-jsonl-gz", slug)
            if match and int(match[1]) >= min_version:
                candidates.append((int(match[1]), slug))
        for version, slug in sorted(candidates, reverse=True):
            try:
                data = self._download(slug)
                meta = read_set_header(data)
            except (SetRefused, DispatchRefused, DispatchUnanswered, OSError) as error:
                if not blind_gate or version < 3:
                    raise
                source = f"set-v{version}.jsonl.gz"
                detail = Diagnostic(source, "could not read frozen set", http_status=getattr(error, "status", None))
                raise with_diagnostics(SetRefused(detail.render()), detail, blind=True) from None
            if "frozen_at" in meta:
                return data, version, meta
        return None

    def _newest_frozen(self, min_version, *, blind_gate=False):
        chosen = self._newest_frozen_input(min_version, blind_gate=blind_gate)
        if chosen is None:
            return None
        data, version, meta = chosen
        return data, read_versioned_set(data, self.issue, version, meta=meta, blind_gate=blind_gate)

    def frozen_version(self):
        """Check the selected artifact's header when formatting a rejected invocation."""
        chosen = self._newest_frozen_input(1)
        if chosen is None:
            return None
        _, version, meta = chosen
        declared = meta.get("version")
        return version if type(declared) is int and declared == version else None

    def read_input(self, version=None, *, blind_gate=False):
        """Return the gzip bytes and validated set, with opaque row errors for a blind gate."""
        if version is not None:
            slug = f"set-v{version}-jsonl-gz"
            data = self.read_file(slug)
            return data, read_versioned_set(data, self.issue, version, blind_gate=blind_gate)
        frozen = self._newest_frozen(min_version=1, blind_gate=blind_gate)
        if frozen is None:
            raise SetRefused(f"{self.issue}: no frozen set")
        return frozen

    def read(self, version=None, *, blind_gate=False):
        """Read an explicit set version or the newest frozen set."""
        return self.read_input(version, blind_gate=blind_gate)[1]

    def read_context(self):
        """Read the newest frozen set with context, if the issue has one."""
        frozen = self._newest_frozen(min_version=2)
        return frozen[1] if frozen else None

    def read_sample(self, query_set):
        """Return the latest second-judge sample bytes, or None if absent."""
        slug = f"judge2-sample-v{query_set.version}-jsonl"
        if slug in self.versions:
            return self._download(slug)
        based_on = query_set.meta.get("based_on")
        if isinstance(based_on, dict) and type(based_on.get("version")) is int:
            slug = f"judge2-sample-v{based_on['version']}-jsonl"
            if slug in self.versions:
                return self._download(slug)
        return None


def require_issue(client, issue):
    """Check the issue itself: a missing issue can have an empty artifact listing."""
    try:
        client.get(f"/api/v1/issues/{quote(issue, safe='')}")
    except DispatchRefused as error:
        if error.status == 404:
            raise SetRefused(f"{issue}: no such issue") from error
        raise


def reference_tree(client, root=REFERENCE_SET_ISSUE):
    """Return the root issue and all its descendants, reading each issue once."""
    pending, seen = [root], set()
    while pending:
        key = pending.pop()
        if key in seen:
            continue
        answer = client.get(f"/api/v1/issues/{quote(key, safe='')}")
        seen.add(key)
        pending.extend(child["key"] for child in answer["children"] or [])
    return seen


@dataclass(frozen=True)
class ItemMetadata:
    owner: str | None
    created_at: str | None


class ItemReads:
    """Cache item metadata and judge excerpts for this server."""

    _routes = {"issue": "issues", "doc": "artifacts", "comment": "comments",
               "message": "messages", "ask": "asks"}

    def __init__(self, client, cache):
        self.client = client
        self.cache = Path(cache)
        self._known = {}
        self._rows = {}
        self._gone = {}


        self.owner_unknown = set()

    def owner(self, key):
        return item_owner(key, self._read_owner)

    def _read_owner(self, key):
        owner = self.metadata(key).owner
        if owner is None:
            self.owner_unknown.add(key)
        return owner

    def created_at(self, key):
        """Return the item's own creation time, or None if Dispatch cannot give it."""
        stamp = self.metadata(key).created_at
        if stamp is None:
            return None
        try:
            at = datetime.fromisoformat(stamp.replace("Z", "+00:00"))
            if at.tzinfo is not None:
                return at
        except (AttributeError, ValueError):
            pass
        raise SetRefused(f"{key}: invalid created_at in Dispatch item metadata")

    def gone(self, key):
        """Why Dispatch no longer returns the item, or None if it does: "deleted" when the item
        is deleted or its read answers 410, "not found" when the read answers 404 or a message is
        missing from its thread. Dispatch answers 404 also to a reader who may not see the item's
        project."""
        if key not in self._gone:
            kind, _, identifier = key.partition(":")
            path = self._item_path(key)
            try:
                row = self._row(path)
                if kind in ("comment", "message", "ask"):
                    row = self.record(row, kind, identifier)
                self._gone[key] = "deleted" if row.get("deleted_at") is not None else None
            except DispatchRefused as error:
                if error.status not in (403, 404, 410):
                    raise
                self._gone[key] = {403: None, 404: "not found", 410: "deleted"}[error.status]
            except SetRefused:
                self._gone[key] = "not found"
        return self._gone[key]

    def prefetch(self, keys, workers=PREFETCH_WORKERS):
        """Read the items several at a time, so that the reads that follow come from memory or
        the cache. A read that fails here is made again, in order, by the caller that needs it."""
        pending = [key for key in dict.fromkeys(keys) if key not in self._gone]
        with ThreadPoolExecutor(max_workers=workers) as pool:
            list(pool.map(self._prefetch_one, pending))

    def _prefetch_one(self, key):
        try:
            self.gone(key)
            self.metadata(key)
        except (DispatchRefused, DispatchUnanswered, SetRefused, OSError, ValueError):
            pass

    def metadata(self, key):
        if key not in self._known:
            self._known[key] = self._load(key)
        return self._known[key]

    def _item_path(self, key):
        kind, _, identifier = key.partition(":")
        if kind not in self._routes or not identifier:
            raise SetRefused(f"{key}: unknown item key")
        return f"/api/v1/{self._routes[kind]}/{quote(identifier, safe='')}"

    def _cache_path(self, *parts):
        digest = hashlib.sha256("\n".join((self.client.base, *parts)).encode()).hexdigest()
        return self.cache / f"{digest}.json"

    def _row(self, path):
        if path not in self._rows:
            self._rows[path] = self.client.get(path)
        return self._rows[path]

    def _load(self, key):
        kind, _, identifier = key.partition(":")
        path = self._item_path(key)
        target = self._cache_path("metadata", key)
        try:
            cached = json.loads(target.read_text(encoding="utf-8"))
            return ItemMetadata(cached["owner"], cached["created_at"])
        except FileNotFoundError:
            pass

        try:
            row = self._row(path)
            if kind in ("comment", "message", "ask"):
                row = self.record(row, kind, identifier)
        except DispatchRefused as error:
            if error.status not in (403, 404, 410):
                raise
            return ItemMetadata(None, None)
        except SetRefused:
            return ItemMetadata(None, None)
        if kind == "issue":
            owner = identifier
        else:
            owner = row.get("issue_key")
            if not owner and kind == "doc":
                owner = row.get("project") or None
            if not owner and row.get("artifact_id"):
                owner = self.owner(f"doc:{row['artifact_id']}")
        metadata = ItemMetadata(owner, row.get("created_at"))
        self._cache(target, {"owner": metadata.owner, "created_at": metadata.created_at})
        return metadata

    def _cache(self, target, payload):
        self.cache.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=self.cache, delete=False) as stream:
            temporary = Path(stream.name)
            try:
                json.dump(payload, stream)
                stream.close()
                temporary.replace(target)
            finally:
                temporary.unlink(missing_ok=True)

    def ranked_text(self, key, hit):
        return self.text(key, hit.get("block_id"), hit.get("snippet"), block_sha256=hit.get("block_sha256"))

    def text(self, key, block_id=None, snippet=None, *, block_sha256=None):
        """Return rubric text, or None when Dispatch does not have it."""
        kind, _, identifier = key.partition(":")
        path = self._item_path(key)
        if kind == "doc" and block_id:
            block_sha256 = block_reference({"block_id": block_id, "block_sha256": block_sha256})["block_sha256"]
        if kind == "doc" and block_sha256:
            target = self._cache_path("judge-text-exact-block", key, block_sha256)
        else:
            target = self._cache_path("judge-text", key, "")
        try:
            text = json.loads(target.read_text(encoding="utf-8"))
        except FileNotFoundError:
            try:
                text = self._build_text(kind, identifier, path, block_sha256)
            except DispatchRefused as error:
                if error.status not in (403, 404, 410):
                    raise
                return None
            except SetRefused:
                return None
            if text is None:
                return None
            self._cache(target, text)
        if kind == "doc":
            title, excerpt = text

            return f"{title}\nSearch snippet: {snippet or ''}\nText around the matched block:\n{excerpt}"
        return text

    def _issue_title(self, key):
        row = self._row(self._item_path(f"issue:{key}"))
        return f"{key} [{row['status']}]: {row['title']}"

    @staticmethod
    def record(row, kind, identifier):
        if kind != "message":
            return row[kind]
        root = row.get("message")
        if root is not None and root.get("id") == identifier:
            return root
        for reply in row.get("replies") or ():
            if reply.get("id") == identifier:
                return reply
        raise SetRefused(f"message:{identifier}: message not found in its thread")

    def _build_text(self, kind, identifier, path, block_sha256):
        row = self._row(path)
        if kind == "issue":
            title = f"Issue {self._issue_title(identifier)}"
            artifact = row.get("primary_artifact_id")
            if artifact:
                primary = self._row(self._item_path(f"doc:{artifact}") + "/text")["markdown"]
                title += f"\nIts primary document (start):\n{primary[:2000]}"
            return title
        if kind == "doc":
            if row.get("issue_key"):
                title = f"Document {row['name']} of issue {self._issue_title(row['issue_key'])}"
            else:
                title = f"Project document {row['name']} of project {row['project']}"
            text = self._row(path + "/text")["markdown"]
            excerpt = (_block_excerpt(text, self._row(path + "/blocks"), block_sha256)
                       if block_sha256 else text[:1500])
            if excerpt is None:
                return None
            return title, excerpt
        record = self.record(row, kind, identifier)
        owner, project = record.get("issue_key"), None
        if not owner and record.get("artifact_id"):
            artifact = self._row(self._item_path(f"doc:{record['artifact_id']}"))
            owner, project = artifact.get("issue_key"), artifact.get("project")
        title = kind.capitalize()
        if owner:
            title += f" on issue {self._issue_title(owner)}"
        elif project:
            title += f" on project {project}"
        if kind in ("comment", "message"):
            return f"{title}\nAuthor kind: {record['author']['kind']}\n{record['body'][:1500]}"
        option_lines = []
        for option in record.get("options") or ():
            prefix = f"{option['id']}: " if option.get("id") else ""
            option_lines.append(f"{prefix}{option['label']} {option.get('description') or ''}".rstrip())
        options = "\n".join(option_lines)
        answer = record.get("answer") or {}
        selected = ", ".join(answer.get("selected") or ())
        return (f"{title}\nState: {record['state']}\nQuestion: {record['question']}\n"
                f"Options:\n{options}\nLatest answer: {selected} {answer.get('text') or ''}").rstrip()[:1500]


def _block_excerpt(text, blocks, block_sha256):
    block = next((row for row in blocks or ()
                  if block_reference({"block_id": row["id"]}).get("block_sha256") == block_sha256), None)
    if block is None:
        return None

    encoded = text.encode()
    start, end = block["from"], block["to"]
    if not 0 <= start <= end <= len(encoded):
        return None
    try:
        offset = len(encoded[:start].decode())
        width = len(encoded[start:end].decode())
    except UnicodeDecodeError:
        return None
    start = max(0, min(offset + width // 2 - 750, len(text) - 1500))
    return text[start:start + 1500]


def write_artifact(issue, name, path, *, token=None, quiet=False):
    """Upload a file version. Protected callers suppress the child's two output streams."""
    command = [os.environ.get("DISPATCH_BIN") or "dispatch", "artifact",
               "--issue", issue, "--name", name, "--path", str(path), "--force"]
    if token is not None:
        command.extend(("--precondition-json", json.dumps({"document": token})))
    streams = {"stdout": subprocess.DEVNULL, "stderr": subprocess.DEVNULL} if quiet else {}
    result = subprocess.run(command, check=False, **streams)
    if result.returncode:
        raise RuntimeError(f"{name}: dispatch artifact exited {result.returncode}")
