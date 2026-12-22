#!/usr/bin/env python3
"""Serve a Job's Azure query-vector cache on HTTPS loopback.

Run with --port P --upstream URL [--upstream URL ...] --mode cache|passthrough
--tls-dir DIR. Port 0 chooses a free port. The first stdout line is JSON with
`port` and `bundle` (the path to set as the builds' SSL_CERT_FILE). Use the same
server for all builds, at https://127.0.0.1:<port>/u/<zero-based upstream index>/
<passage deployment>, with the deployment escaped as one path segment. The
server appends the rest of the path and the query to that upstream's base URL.

In-process callers can use make_tls(dir, system_bundle=None), which returns the
bundle path, then CacheServer(upstreams, dir, port=0, mode="cache"). Serve with
serve_forever(); use server_port for the bound port. The counts() method and
GET /counts return the same counters: query_upstream (texts sent, including
failed calls), query_hits (texts answered from cache), and document_requests
(requests sent). Vectors stay in memory until the server stops.
"""

import argparse
import json
import ssl
import subprocess
import tempfile
from contextlib import closing
from http.client import HTTPConnection, HTTPException, HTTPSConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Condition
from urllib.parse import unquote, urlsplit

# Candidate bundle files, in Go's Linux order. Do not pick up a build's SSL_CERT_FILE.
_SYSTEM_BUNDLES = (
    "/etc/ssl/certs/ca-certificates.crt",
    "/etc/pki/tls/certs/ca-bundle.crt",
    "/etc/ssl/ca-bundle.pem",
    "/etc/pki/tls/cacert.pem",
    "/etc/pki/ca-trust/extracted/pem/tls-ca-bundle.pem",
    "/etc/ssl/cert.pem",
)
_HOP_HEADERS = {
    "connection", "keep-alive", "proxy-authenticate", "proxy-authorization",
    "proxy-connection", "te", "trailer", "transfer-encoding", "upgrade",
}
_FLOAT32_MAX = float.fromhex("0x1.fffffep127")


def _system_roots():
    for path in map(Path, _SYSTEM_BUNDLES):
        try:
            return path.read_bytes()
        except FileNotFoundError:
            continue
    raise FileNotFoundError("no Linux system CA bundle found; specify system_bundle")


def make_tls(directory, system_bundle=None):
    """Generate the Job CA, loopback server certificate, and combined roots."""
    roots = _system_roots() if system_bundle is None else Path(system_bundle).read_bytes()
    directory = Path(directory).resolve()
    directory.mkdir(parents=True, exist_ok=True)

    def openssl(*args):
        subprocess.run(["openssl", *args], cwd=work, check=True, capture_output=True)

    # The CA's private key never leaves this staging directory.
    with tempfile.TemporaryDirectory(dir=directory) as work:
        staging = Path(work)
        openssl("req", "-x509", "-newkey", "rsa:2048", "-nodes", "-days", "7",
                "-subj", "/CN=Search measure job CA", "-keyout", "ca.key", "-out", "ca.pem",
                "-addext", "basicConstraints=critical,CA:TRUE",
                "-addext", "keyUsage=critical,keyCertSign,cRLSign")
        openssl("req", "-new", "-newkey", "rsa:2048", "-nodes", "-subj", "/CN=127.0.0.1",
                "-keyout", "server.key", "-out", "server.csr")
        (staging / "server.ext").write_text(
            "basicConstraints=critical,CA:FALSE\n"
            "keyUsage=critical,digitalSignature,keyEncipherment\n"
            "extendedKeyUsage=serverAuth\n"
            "subjectAltName=IP:127.0.0.1\n", encoding="ascii")
        openssl("x509", "-req", "-in", "server.csr", "-CA", "ca.pem", "-CAkey", "ca.key",
                "-CAcreateserial", "-days", "7", "-extfile", "server.ext", "-out", "server.pem")
        (staging / "roots.pem").write_bytes(
            roots + (b"" if roots.endswith(b"\n") else b"\n") + (staging / "ca.pem").read_bytes())
        for name in ("ca.pem", "server.pem", "server.key", "roots.pem"):
            (staging / name).replace(directory / name)
    return directory / "roots.pem"


def _upstream(endpoint):
    url = urlsplit(endpoint)
    if (url.scheme not in ("http", "https") or not url.hostname or url.username is not None
            or "?" in endpoint or "#" in endpoint):
        raise ValueError("upstream must be an absolute HTTP(S) base URL without credentials or a query")
    connection = HTTPSConnection if url.scheme == "https" else HTTPConnection
    return connection, url.hostname, url.port, url.path.rstrip("/")


def _end_to_end(headers, *exclude):
    excluded = _HOP_HEADERS.union(exclude, (
        token.strip().lower() for value in headers.get_all("Connection", []) for token in value.split(",")
    ))
    return [(name, value) for name, value in headers.items() if name.lower() not in excluded]


def _json_object(body):
    try:
        value = json.loads(body)
    except (ValueError, RecursionError):
        return {}
    return value if isinstance(value, dict) else {}


def _vectors(body, count, dimensions):
    items = _json_object(body).get("data")
    if not isinstance(items, list) or len(items) != count:
        return None
    vectors = [None] * count
    for item in items:
        if not isinstance(item, dict):
            return None
        index, vector = item.get("index"), item.get("embedding")
        if (type(index) is not int or not 0 <= index < count or vectors[index] is not None
                or not isinstance(vector, list) or len(vector) != dimensions
                or any(type(n) not in (int, float) or not -_FLOAT32_MAX <= n <= _FLOAT32_MAX for n in vector)):
            return None
        vectors[index] = vector
    return vectors


class CacheServer(ThreadingHTTPServer):
    def __init__(self, upstreams, tls_dir, *, port=0, mode="cache"):
        self.upstreams = {str(i): _upstream(url) for i, url in enumerate(upstreams)}
        if not self.upstreams or mode not in ("cache", "passthrough"):
            raise ValueError("the cache needs an upstream and mode cache or passthrough")
        self.mode = mode
        self._changed = Condition()
        self._cache = {}
        self._pending = set()
        self._counts = {"query_upstream": 0, "query_hits": 0, "document_requests": 0}
        context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
        context.minimum_version = ssl.TLSVersion.TLSv1_2
        context.load_cert_chain(Path(tls_dir) / "server.pem", Path(tls_dir) / "server.key")
        super().__init__(("127.0.0.1", port), _Handler)
        # Handshake in the connection's thread, not in the accept loop.
        self.socket = context.wrap_socket(self.socket, server_side=True, do_handshake_on_connect=False)

    def counts(self):
        with self._changed:
            return self._counts.copy()

    def _count(self, name, n=1):
        with self._changed:
            self._counts[name] += n

    def _query(self, scope, request, body, send):
        texts = request["input"]
        model, dimensions, encoding = (request.get(name) for name in ("model", "dimensions", "encoding_format"))
        if (self.mode == "passthrough" or not texts or not isinstance(model, str)
                or type(dimensions) is not int or dimensions <= 0 or not isinstance(encoding, str)):
            self._count("query_upstream", len(texts))
            return send(body)

        keys = [(*scope, model, dimensions, encoding, text) for text in texts]
        with self._changed:
            # A concurrent request for a cold key uses the first successful answer.
            self._changed.wait_for(lambda: self._pending.isdisjoint(keys))
            vectors = [self._cache.get(key) for key in keys]
            misses = [i for i, vector in enumerate(vectors) if vector is None]
            pending = {keys[i] for i in misses}
            self._pending.update(pending)
        try:
            if misses:
                all_missed = len(misses) == len(texts)
                payload = body if all_missed else json.dumps({**request, "input": [texts[i] for i in misses]}).encode()
                self._count("query_upstream", len(misses))
                status, headers, data = send(payload)
                if not 200 <= status < 300:
                    return status, headers, data
                fetched = _vectors(data, len(misses), dimensions)
                if fetched is None:
                    # Let the build diagnose an unmodified answer. A shortened answer cannot
                    # be returned as a successful embedding of the original batch.
                    return (status, headers, data) if all_missed else (502, [], b"invalid upstream embedding\n")
                with self._changed:
                    for i, vector in zip(misses, fetched):
                        vectors[i] = self._cache[keys[i]] = vector
            hits = len(texts) - len(misses)
            if hits:
                self._count("query_hits", hits)
            return _json_reply({"data": [{"index": i, "embedding": vector} for i, vector in enumerate(vectors)]})
        finally:
            if pending:
                with self._changed:
                    self._pending.difference_update(pending)
                    self._changed.notify_all()

    def handle_error(self, request, client_address):
        # Tracebacks can contain request data; don't write them to the Job's log.
        pass


def _json_reply(value):
    return 200, [("Content-Type", "application/json")], json.dumps(value).encode()


class _Handler(BaseHTTPRequestHandler):
    timeout = 60

    def log_message(self, *args):
        # The default access log includes the raw path and query string.
        pass

    def _reply(self, status, headers, body):
        self.send_response(status)
        for name, value in headers:
            self.send_header(name, value)
        if self.command != "HEAD" and not (100 <= status < 200 or status in (204, 304)):
            self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(body)

    def _relay(self):
        path, separator, query = self.path.partition("?")
        parts = path.split("/", 4)
        if self.command == "GET" and path == "/counts":
            self._reply(*_json_reply(self.server.counts()))
            return
        if (len(parts) < 4 or parts[:2] != ["", "u"] or not parts[3]
                or parts[2] not in self.server.upstreams):
            self._reply(404, [], b"unknown cache route\n")
            return
        _, _, index, deployment, *suffix = parts
        route = "/" + suffix[0] if suffix else ""
        connection, host, port, base = self.server.upstreams[index]
        target = (base + route or "/") + separator + query
        try:
            length = int(self.headers.get("Content-Length", "0"))
            if length < 0 or "Transfer-Encoding" in self.headers:
                raise ValueError
        except ValueError:
            self._reply(400, [], b"expected a content length\n")
            return
        body = self.rfile.read(length) if length else None
        if length and len(body) != length:
            self._reply(400, [], b"incomplete request body\n")
            return
        headers = dict(_end_to_end(self.headers, "host", "content-length", "accept-encoding"))

        def send(payload):
            # The configured origin is fixed. http.client neither follows redirects nor uses a proxy.
            try:
                with closing(connection(host, port, timeout=self.timeout)) as conn:
                    conn.request(self.command, target, body=payload, headers=headers)
                    with conn.getresponse() as answer:
                        exclude = () if self.command == "HEAD" else ("content-length",)
                        return answer.status, _end_to_end(answer.headers, *exclude), answer.read()
            except (OSError, HTTPException, ValueError):
                return 502, [], b"upstream embedding request failed\n"

        request = _json_object(body) if self.command == "POST" and route == "/embeddings" and body else {}
        kind, texts = request.get("input_type"), request.get("input")
        if kind == "query" and isinstance(texts, list) and all(isinstance(text, str) for text in texts):
            self._reply(*self.server._query((index, unquote(deployment)), request, body, send))
        else:
            if kind == "document":
                self.server._count("document_requests")
            self._reply(*send(body))

    do_GET = do_HEAD = do_POST = do_PUT = do_PATCH = do_DELETE = do_OPTIONS = _relay


def main():
    parser = argparse.ArgumentParser(description=__doc__.splitlines()[0])
    parser.add_argument("--port", type=int, required=True)
    parser.add_argument("--upstream", action="append", required=True)
    parser.add_argument("--mode", choices=("cache", "passthrough"), required=True)
    parser.add_argument("--tls-dir", type=Path, required=True)
    args = parser.parse_args()
    bundle = make_tls(args.tls_dir)
    with CacheServer(args.upstream, args.tls_dir, port=args.port, mode=args.mode) as server:
        print(json.dumps({"bundle": str(bundle), "port": server.server_port}), flush=True)
        try:
            server.serve_forever()
        except KeyboardInterrupt:
            pass


if __name__ == "__main__":
    main()
