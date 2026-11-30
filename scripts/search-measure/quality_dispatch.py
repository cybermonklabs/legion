"""Read the search-quality set artifacts from Dispatch."""

import re
from urllib.parse import quote

from dispatch_read import ReadOnlyDispatch, SEARCH_USER_AGENT
from quality_set import SetRefused, read_set, read_set_header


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
