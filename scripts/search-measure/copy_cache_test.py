"""Exercise the cache over HTTPS against an Azure-shaped local embedder."""

import json
import select
import shutil
import ssl
import subprocess
import sys
import tempfile
import unittest
from concurrent.futures import ThreadPoolExecutor
from contextlib import closing, contextmanager
from http.client import HTTPSConnection
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
from pathlib import Path
from threading import Lock, Thread

import copy_cache


_EMBED = "/u/0/passage/embeddings?api-version=2024-05-01-preview"


@contextmanager
def serving(server):
    with server:
        thread = Thread(target=server.serve_forever, kwargs={"poll_interval": 0.01})
        thread.start()
        try:
            yield server
        finally:
            server.shutdown()
            thread.join()


class Upstream(BaseHTTPRequestHandler):
    def respond(self):
        body = self.rfile.read(int(self.headers.get("Content-Length", 0)))
        with self.server.calls_lock:
            self.server.calls.append((self.command, self.path, self.headers.get("Authorization"), body))
            number = len(self.server.calls)
            status = self.server.status
        if status == 200 and self.path.startswith("/models/embeddings?"):
            request = json.loads(body)
            dimensions = request["dimensions"]
            # F4, the real Azure answer captured in cp-query-cache, replaces this stand-in shape.
            value = {"data": [{"index": i, "embedding": ([number, i] + [0] * dimensions)[:dimensions]}
                              for i in reversed(range(len(request["input"])))]}
        elif status != 200:
            value = {"error": {"code": f"test-{status}"}}
        else:
            value = {"request_number": number}
        encoded = json.dumps(value).encode()
        self.send_response(status)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(encoded)))
        if status != 200:
            self.send_header("Retry-After", "7")
        self.end_headers()
        self.wfile.write(encoded)

    do_GET = do_POST = respond

    def log_message(self, *args):
        pass


@unittest.skipUnless(shutil.which("openssl"), "openssl is required to make the HTTPS test certificates")
class CacheTest(unittest.TestCase):
    @classmethod
    def setUpClass(cls):
        cls.tls_dir = Path(cls.enterClassContext(tempfile.TemporaryDirectory()))
        cls.bundle = copy_cache.make_tls(cls.tls_dir)
        cls.context = ssl.create_default_context(cafile=cls.bundle)

    def setUp(self):
        self.upstream = self.start_upstream()
        self.cache = self.start_cache()

    def start_upstream(self):
        stub = ThreadingHTTPServer(("127.0.0.1", 0), Upstream)
        stub.calls, stub.calls_lock, stub.status = [], Lock(), 200
        return self.enterContext(serving(stub))

    def upstream_url(self, upstream):
        return f"http://127.0.0.1:{upstream.server_port}/models/"

    def start_cache(self, *, mode="cache", upstreams=None):
        upstreams = [self.upstream] if upstreams is None else upstreams
        return self.enterContext(serving(copy_cache.CacheServer(
            [self.upstream_url(upstream) for upstream in upstreams], self.tls_dir, mode=mode)))

    def request(self, method, path, *, body=None, build="main", cache=None):
        cache = self.cache if cache is None else cache
        with closing(HTTPSConnection("127.0.0.1", cache.server_port, context=self.context, timeout=5)) as client:
            client.request(method, path, body=body, headers={
                "Authorization": f"Bearer test-{build}", "X-Test-Build": build, "Content-Type": "application/json",
            })
            with client.getresponse() as reply:
                return reply.status, dict(reply.getheaders()), reply.read()

    def embed(self, *, model="passage", kind="query", texts=("example query",), dimensions=2,
              encoding="float", path=_EMBED, build="main", cache=None):
        body = json.dumps({"model": model, "input": texts, "input_type": kind,
                           "dimensions": dimensions, "encoding_format": encoding}, indent=2).encode()
        status, _, answer = self.request("POST", path, body=body, build=build, cache=cache)
        self.assertEqual(status, 200)
        return json.loads(answer), body

    def assert_counts(self, sent, hits, documents=0, *, cache=None):
        cache = self.cache if cache is None else cache
        expected = {"query_upstream": sent, "query_hits": hits, "document_requests": documents}
        status, _, body = self.request("GET", "/counts", cache=cache)
        self.assertEqual(status, 200)
        self.assertEqual(json.loads(body), expected)
        self.assertEqual(cache.counts(), expected)

    def test_two_query_deployments_send_two_calls(self):
        main, original = self.embed(model="query-a", build="main")
        change, modified = self.embed(model="query-b", build="change")
        self.assertNotEqual(main, change)
        path = "/models/embeddings?api-version=2024-05-01-preview"
        self.assertEqual(self.upstream.calls, [
            ("POST", path, "Bearer test-main", original),
            ("POST", path, "Bearer test-change", modified),
        ])
        self.assert_counts(2, 0)

    def test_one_query_deployment_sends_one_call(self):
        main, _ = self.embed(model="shared-query", build="main")
        change, _ = self.embed(model="shared-query", build="change")
        self.assertEqual(main, change)
        self.assertEqual(len(self.upstream.calls), 1)
        self.assert_counts(1, 1)

    def test_no_query_deployment_sends_one_call(self):
        main, _ = self.embed(build="main")
        change, _ = self.embed(build="change")
        self.assertEqual(main, change)
        self.assertEqual(len(self.upstream.calls), 1)
        self.assert_counts(1, 1)

    def test_every_document_request_passes_through(self):
        query, _ = self.embed()
        main, original = self.embed(kind="document", build="main")
        change, modified = self.embed(kind="document", build="change")
        cached, _ = self.embed()
        self.assertEqual(query, cached)
        self.assertNotEqual(query, main)
        self.assertNotEqual(main, change)
        self.assertEqual(len(self.upstream.calls), 3)
        self.assertEqual([call[2:] for call in self.upstream.calls[1:]], [
            ("Bearer test-main", original), ("Bearer test-change", modified),
        ])
        self.assert_counts(1, 1, 2)

    def test_passthrough_stores_nothing_and_counts(self):
        cache = self.start_cache(mode="passthrough")
        main, _ = self.embed(cache=cache, texts=("one", "two"))
        change, _ = self.embed(cache=cache, texts=("one", "two"))
        self.embed(cache=cache, kind="document", texts=("one", "two"))
        self.assertNotEqual(main, change)
        self.assertEqual(len(self.upstream.calls), 3)
        self.assert_counts(4, 0, 1, cache=cache)

    def test_a_throttle_or_server_error_passes_through_uncached(self):
        self.embed(texts=("warm",))
        for status in (429, 500, 503):
            with self.subTest(status=status):
                text = f"cold-{status}"
                raw = json.dumps({"model": "passage", "input": ["warm", text], "input_type": "query",
                                  "dimensions": 2, "encoding_format": "float"}).encode()
                self.upstream.status = status
                got, headers, error = self.request("POST", _EMBED, body=raw)
                self.assertEqual(got, status)
                self.assertEqual(headers["Retry-After"], "7")
                self.assertEqual(json.loads(error), {"error": {"code": f"test-{status}"}})
                self.upstream.status = 200
                result, _ = self.embed(texts=("warm", text))
                self.assertEqual(result, self.embed(texts=("warm", text))[0])
        self.assertEqual(len(self.upstream.calls), 7)
        self.assert_counts(7, 9)

    def test_a_hit_answers_in_the_shape_placeAzureVectors_reads(self):
        self.embed(texts=("one", "two"))
        reply, _ = self.embed(texts=("new", "two", "also new", "one"))
        self.assertEqual(json.loads(self.upstream.calls[1][3])["input"], ["new", "also new"])
        self.assertEqual(reply, {"data": [
            {"index": 0, "embedding": [2, 0]}, {"index": 1, "embedding": [1, 1]},
            {"index": 2, "embedding": [2, 1]}, {"index": 3, "embedding": [1, 0]},
        ]})
        hit, _ = self.embed(texts=("one", "new", "two", "one"))
        self.assertEqual(hit, {"data": [
            {"index": 0, "embedding": [1, 0]}, {"index": 1, "embedding": [2, 0]},
            {"index": 2, "embedding": [1, 1]}, {"index": 3, "embedding": [1, 0]},
        ]})
        self.assertEqual(len(self.upstream.calls), 2)
        self.assert_counts(4, 6)

    def test_other_routes_pass_the_method_query_and_body_through(self):
        path = "/u/0/passage/other?x=%2F%2B&x=3"
        raw = b'{"input_type":"query","input":["example query"]}'
        for number in (1, 2):
            status, _, reply = self.request("POST", path, body=raw)
            self.assertEqual((status, json.loads(reply)), (200, {"request_number": number}))
        self.assertEqual(self.upstream.calls, [("POST", "/models/other?x=%2F%2B&x=3", "Bearer test-main", raw)] * 2)
        self.assert_counts(0, 0)

    def test_upstream_passage_dimensions_and_encoding_each_separate_entries(self):
        other = self.start_upstream()
        cache = self.start_cache(upstreams=[self.upstream, other])
        for options in ({}, {"path": _EMBED.replace("/u/0/", "/u/1/")},
                        {"path": _EMBED.replace("/passage/", "/other/")},
                        {"dimensions": 3}, {"encoding": "other"}):
            self.embed(cache=cache, **options)
            self.embed(cache=cache, **options)
        self.assertEqual(len(self.upstream.calls), 4)
        self.assertEqual(len(other.calls), 1)
        self.assert_counts(5, 5, cache=cache)

    def test_concurrent_queries_share_a_cold_entry(self):
        with ThreadPoolExecutor(max_workers=4) as workers:
            answers = list(workers.map(lambda build: self.embed(build=build)[0], ("a", "b", "c", "d")))
        self.assertEqual(answers, [answers[0]] * 4)
        self.assertEqual(len(self.upstream.calls), 1)
        self.assert_counts(1, 3)

    def test_the_bundle_holds_the_system_roots_and_the_jobs_ca_and_the_leaf_names_127_0_0_1(self):
        roots = next(Path(path).read_bytes() for path in copy_cache._SYSTEM_BUNDLES if Path(path).is_file())
        ca = (self.tls_dir / "ca.pem").read_bytes()
        self.assertIn(b"-----BEGIN CERTIFICATE-----", roots)
        self.assertNotIn(ca, roots)
        self.assertEqual(self.bundle.read_bytes(), roots + (b"" if roots.endswith(b"\n") else b"\n") + ca)
        with closing(HTTPSConnection("127.0.0.1", self.cache.server_port, context=self.context, timeout=5)) as client:
            client.connect()
            self.assertIn(("IP Address", "127.0.0.1"), client.sock.getpeercert()["subjectAltName"])

    def test_make_tls_takes_a_system_bundle_override(self):
        directory = Path(self.enterContext(tempfile.TemporaryDirectory()))
        roots = directory / "override.pem"
        roots.write_bytes((self.tls_dir / "ca.pem").read_bytes().rstrip(b"\n"))
        bundle = copy_cache.make_tls(directory, system_bundle=roots)
        self.assertEqual(bundle.read_bytes(), roots.read_bytes() + b"\n" + (directory / "ca.pem").read_bytes())
        ssl.create_default_context(cafile=bundle)

    def test_cli_announces_bundle_and_bound_port(self):
        directory = self.enterContext(tempfile.TemporaryDirectory())
        with subprocess.Popen([
            sys.executable, str(Path(copy_cache.__file__).resolve()), "--port", "0", "--mode", "cache",
            "--upstream", self.upstream_url(self.upstream), "--tls-dir", directory,
        ], stdout=subprocess.PIPE, text=True) as process:
            try:
                self.assertTrue(select.select([process.stdout], [], [], 15)[0], "cache did not announce its port")
                ready = json.loads(process.stdout.readline())
                context = ssl.create_default_context(cafile=ready["bundle"])
                with closing(HTTPSConnection("127.0.0.1", ready["port"], context=context, timeout=5)) as client:
                    client.request("GET", "/counts")
                    with client.getresponse() as answer:
                        self.assertEqual(answer.status, 200)
                        self.assertEqual(json.load(answer), {"query_upstream": 0, "query_hits": 0, "document_requests": 0})
            finally:
                process.terminate()
                process.wait(timeout=5)


if __name__ == "__main__":
    unittest.main()
