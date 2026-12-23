#!/usr/bin/env python3
"""Require real audience-sensitive privacy and name-filtered watch-list replies before deleting."""
import http.client
import json
import ssl
import sys
import urllib.parse
from pathlib import Path


MAX_BODY = 1 << 20


def require(ok, message):
    if not ok:
        raise SystemExit(message)


def token(path):
    value = Path(path).read_text().strip()
    require(value and not any(c.isspace() for c in value), "missing or invalid projected token file")
    return value


def connection(origin, ca):
    u = urllib.parse.urlsplit(origin)
    require(u.scheme == "https" and u.hostname == "127.0.0.1" and u.port and
            not (u.username or u.password or u.query or u.fragment or u.path not in ("", "/")),
            "preflight needs a loopback HTTPS forward and explicit CA")
    return http.client.HTTPSConnection(u.hostname, u.port, timeout=8,
                                      context=ssl.create_default_context(cafile=ca))


def get(conn, path, credential=None):
    headers = {"Accept": "application/json", "Cache-Control": "no-cache"}
    if credential is not None:
        headers["Authorization"] = "Bearer " + credential
    conn.request("GET", path, headers=headers)
    return conn.getresponse()


def read_json(response):
    raw = response.read(MAX_BODY + 1)
    require(len(raw) <= MAX_BODY, "preflight response exceeded the fixture size bound")
    return json.loads(raw)


def privacy(origin, ca, dispatch_file, nats_file, projects):
    # Claim Project and revision only from the real Dispatch GET. No controller PUT.
    for project in projects:
        path = "/api/v2/projects/" + urllib.parse.quote(project, safe="") + "/privacy-state"
        conn = connection(origin, ca)
        try:
            with get(conn, path, token(nats_file)) as response:
                require(response.status in (401, 403), "wrong audience was not refused by Dispatch")
        finally:
            conn.close()
        conn = connection(origin, ca)
        try:
            with get(conn, path, token(dispatch_file)) as response:
                require(response.status == 200, f"real Dispatch privacy-state refused: HTTP {response.status}")
                state = read_json(response)
                revision = state.get("revision")
                require(state.get("project") == project and state.get("state") == "public" and
                        type(revision) is int and revision == 0,
                        "real Dispatch privacy-state did not return exact public project/revision zero")
        finally:
            conn.close()


def watch(origin, ca, api_file, namespace, pod_name, original_uid):
    require(namespace.startswith("fence-proof-") and pod_name == "fence-proof-fencer" and original_uid,
            "watch preflight selects only the known running fixture fencer")
    collection = "/api/v1/namespaces/" + urllib.parse.quote(namespace, safe="") + "/pods"
    path = collection + "/" + pod_name
    conn = connection(origin, ca)
    try:
        with get(conn, path) as response:
            require(response.status in (401, 403), "cluster exposed Pod data without the fencer credential")
    finally:
        conn.close()
    api_token = token(api_file)
    conn = connection(origin, ca)
    try:
        with get(conn, path, api_token) as response:
            require(response.status == 200, f"fencer's own Kubernetes GET refused: HTTP {response.status}")
            pod = read_json(response)
        meta = pod["metadata"]
        require(meta["uid"] == original_uid and not meta.get("deletionTimestamp") and
                pod["status"]["phase"] == "Running", "watch preflight did not find the exact live fencer")
        query = urllib.parse.urlencode({
            "watch": "true", "fieldSelector": "metadata.name=" + pod_name,
            "resourceVersion": meta["resourceVersion"], "resourceVersionMatch": "NotOlderThan",
            "allowWatchBookmarks": "true", "sendInitialEvents": "true", "timeoutSeconds": "6",
        })
        with get(conn, collection + "?" + query, api_token) as response:
            require(response.status == 200, f"fencer's watch-list was refused: HTTP {response.status}")
            current = None
            for _ in range(8):
                line = response.readline(MAX_BODY + 1)
                require(0 < len(line) <= MAX_BODY, "watch-list ended before its initial-events bookmark")
                event = json.loads(line)
                objmeta = event["object"].get("metadata", {})
                if event["type"] == "ADDED":
                    require(current is None and objmeta.get("name") == pod_name and
                            objmeta.get("namespace") == namespace and objmeta.get("uid") == original_uid,
                            "watch-list returned an extra or unrelated Pod")
                    current = objmeta["uid"]
                elif event["type"] == "BOOKMARK":
                    if objmeta.get("annotations", {}).get("k8s.io/initial-events-end") == "true":
                        require(current == original_uid and objmeta.get("resourceVersion"),
                                "watch-list did not first report the exact current Pod")
                        return
                else:
                    raise SystemExit("watch-list reported an error or transition during the initial snapshot")
            raise SystemExit("watch-list did not deliver its initial-events bookmark")
    finally:
        conn.close()


def main():
    if len(sys.argv) != 8:
        raise SystemExit("usage: preflight.py FIXTURE_JSON TRUST_CA API_URL API_CA FENCER_API_TOKEN FENCER_POD_UID WRONG_DISPATCH_AUDIENCE_TOKEN")
    fixture_path, ca, api, api_ca, api_file, fencer_uid, wrong_audience = sys.argv[1:]
    cfg = json.loads(Path(fixture_path).read_text())
    p, q = (cfg["Target"][field] for field in ("Project", "OtherProject"))
    require(p and q and p != q, "preflight must check two distinct fixture projects")
    privacy(cfg["DispatchURL"], ca, cfg["DispatchTokenFile"], wrong_audience, (p, q))
    watch(api, api_ca, api_file, cfg["Namespace"], cfg["FencerPod"], fencer_uid)


if __name__ == "__main__":
    main()
