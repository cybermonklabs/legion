"""Read search-quality inputs from Dispatch and publish saved answers."""

import hashlib
import json
import os
import re
import subprocess
import tempfile
from dataclasses import dataclass
from pathlib import Path
from urllib.parse import quote

from dispatch_read import DispatchRefused, ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_set import REFERENCE_SET_ISSUE, SetRefused, item_key, read_set, read_set_header


class SetArtifacts:
    """Read set and sample files using one snapshot of an issue's artifact list."""

    def __init__(self, issue, client=None):
        self.issue = issue
        self.client = client if client is not None else ReadOnlyDispatch(user_agent=SEARCH_USER_AGENT)
        self.path = f"/api/v1/issues/{quote(issue, safe='')}/artifacts"
        self.versions = {
            artifact["slug"]: max(version["number"] for version in artifact["versions"])
            for artifact in self.client.get(self.path)
            if artifact["kind"] == "file" and artifact.get("versions")
        }

    def _download(self, slug):
        return self.client.get_bytes(f"{self.path}/{slug}/versions/{self.versions[slug]}")

    def _newest_frozen(self, min_version):
        candidates = []
        for slug in self.versions:
            match = re.fullmatch(r"set-v([1-9][0-9]*)-jsonl-gz", slug)
            if match and int(match[1]) >= min_version:
                candidates.append((int(match[1]), slug))
        for version, slug in sorted(candidates, reverse=True):
            data = self._download(slug)
            if "frozen_at" in read_set_header(data):
                return self._read(data, version)
        return None

    def _read(self, data, version):
        query_set = read_set(data, self.issue)
        if query_set.version != version:
            raise SetRefused(f"header version: expected {version} from the artifact slug, got {query_set.version}")
        return query_set

    def read(self, version=None):
        """Read an explicit set version or the newest frozen set."""
        if version is not None:
            slug = f"set-v{version}-jsonl-gz"
            if slug not in self.versions:
                raise SetRefused(f"{self.issue}: no {slug} file")
            return self._read(self._download(slug), version)
        query_set = self._newest_frozen(min_version=1)
        if query_set is None:
            raise SetRefused(f"{self.issue}: no frozen set")
        return query_set

    def read_context(self):
        """Read the newest frozen set with context, if the issue has one."""
        return self._newest_frozen(min_version=2)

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


def jsonl_objects(path, label):
    with open(path, encoding="utf-8") as stream:
        for number, line in enumerate(stream, 1):
            try:
                row = json.loads(line)
            except (ValueError, RecursionError):
                raise SetRefused(f"{label} line {number}: invalid JSON") from None
            if not isinstance(row, dict):
                raise SetRefused(f"{label} line {number}: expected an object")
            yield number, row


def read_seeded_items(path):
    items = {}
    for number, row in jsonl_objects(path, "items"):
        key = row.get("item")
        kind, identifier = row.get("kind"), row.get("id")
        if (kind not in ("issue", "document", "comment", "message", "ask")
                or not isinstance(identifier, str) or not identifier or key != item_key(kind, identifier)
                or not isinstance(row.get("owner"), str) or not row["owner"]
                or not isinstance(row.get("text"), str)):
            raise SetRefused(f"items line {number}: expected item, kind, id, owner and text")
        if key in items:
            raise SetRefused(f"items line {number}: duplicate {key}")
        items[key] = row
    return items


@dataclass(frozen=True)
class ItemMetadata:
    owner: str | None
    created_at: str | None


class ItemReads:
    """Cache owner and creation time, never Dispatch text, for this server."""

    _routes = {"issue": "issues", "doc": "artifacts", "comment": "comments",
               "message": "messages", "ask": "asks"}

    def __init__(self, client, cache, seeded=None):
        self.client = client
        self.cache = Path(cache)
        self.seeded = seeded or {}
        self._known = {}
        # Items whose owner neither the read API nor the seeded file gave: the removal rule
        # cannot decide them, so they stay in the score and the command names them.
        self.owner_unknown = set()

    def owner(self, key):
        if key.startswith("issue:"):
            return key.split(":", 1)[1]
        owner = self.metadata(key).owner
        if owner is None:
            self.owner_unknown.add(key)
        return owner

    def metadata(self, key):
        if key not in self._known:
            self._known[key] = self._load(key)
        return self._known[key]

    def _load(self, key):
        kind, _, identifier = key.partition(":")
        if kind not in self._routes or not identifier:
            raise SetRefused(f"{key}: unknown item key")
        digest = hashlib.sha256(f"{self.client.base}\n{key}".encode()).hexdigest()
        target = self.cache / f"{digest}.json"
        try:
            cached = json.loads(target.read_text(encoding="utf-8"))
            return ItemMetadata(cached["owner"], cached["created_at"])
        except FileNotFoundError:
            pass

        path = f"/api/v1/{self._routes[kind]}/{quote(identifier, safe='')}"
        try:
            row = self.client.get(path)
        except DispatchRefused as error:
            if error.status not in (403, 404, 410):
                raise
            seed = self.seeded.get(key)
            return ItemMetadata(seed["owner"] if seed else None, None)
        if kind in ("comment", "message", "ask"):
            row = row[kind]
        if kind == "issue":
            owner = identifier
        else:
            owner = row.get("issue_key")
            if not owner and kind == "doc":
                owner = row.get("project") or None
            if not owner and row.get("artifact_id"):
                owner = self.owner(f"doc:{row['artifact_id']}")
        metadata = ItemMetadata(owner, row.get("created_at"))
        self.cache.mkdir(parents=True, exist_ok=True)
        with tempfile.NamedTemporaryFile(mode="w", encoding="utf-8", dir=self.cache, delete=False) as stream:
            temporary = Path(stream.name)
            try:
                json.dump({"owner": metadata.owner, "created_at": metadata.created_at}, stream)
                stream.close()
                temporary.replace(target)
            finally:
                temporary.unlink(missing_ok=True)
        return metadata


def write_artifact(issue, name, path):
    """Upload a new file version using the Dispatch CLI."""
    command = [os.environ.get("DISPATCH_BIN") or "dispatch", "artifact",
               "--issue", issue, "--name", name, "--path", str(path), "--force"]
    result = subprocess.run(command, check=False)
    if result.returncode:
        raise RuntimeError(f"{name}: dispatch artifact exited {result.returncode}")
