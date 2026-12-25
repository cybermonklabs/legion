#!/usr/bin/env python3
"""fake-gcs.py ROOT: the few calls of Cloud Storage's JSON API that lib.sh's bucket functions make,
on 127.0.0.1, for test-copy.sh: a media upload (POST /upload/storage/v1/b/<bucket>/o?uploadType=media
&name=<object>), an object's resource (GET /storage/v1/b/<bucket>/o/<object>[?generation=<g>]) and
its bytes (the same with alt=media). Each upload is a new generation; a read that names another
generation answers 404, one that names none reads the newest. The body of an upload is read from the
socket in 1 MiB pieces, hashed and counted; up to 64 MiB of it is kept as
ROOT/objects/<object, / as _>.<generation>, which a test may change in place to damage the object.
Prints "PORT <n>" once it listens.
"""
import base64
import hashlib
import json
import os
import sys
import time
import urllib.parse
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer

ROOT = sys.argv[1]
KEEP = 64 << 20
objects = {}  # name -> {generation: resource}


def path_of(name, generation):
    return os.path.join(ROOT, "objects", f"{name.replace('/', '_')}.{generation}")


class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *args):
        pass

    def answer(self, code, body=b"", kind="application/json"):
        self.send_response(code)
        self.send_header("Content-Type", kind)
        self.send_header("Content-Length", str(len(body)))
        self.end_headers()
        self.wfile.write(body)

    def do_POST(self):
        url = urllib.parse.urlparse(self.path)
        query = urllib.parse.parse_qs(url.query)
        if not url.path.startswith("/upload/storage/v1/b/") or query.get("uploadType") != ["media"]:
            return self.answer(404, b"{}")
        name, bucket = query["name"][0], url.path.split("/")[5]
        left = int(self.headers["Content-Length"])
        generation = str(time.time_ns() // 1000)
        md5, size = hashlib.md5(), 0
        keep = open(path_of(name, generation), "wb") if left <= KEEP else None
        while left:
            chunk = self.rfile.read(min(1 << 20, left))
            if not chunk:
                return
            md5.update(chunk)
            size += len(chunk)
            left -= len(chunk)
            if keep:
                keep.write(chunk)
        if keep:
            keep.close()
        resource = {"bucket": bucket, "name": name, "generation": generation, "size": str(size),
                    "md5Hash": base64.b64encode(md5.digest()).decode(),
                    "timeCreated": time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())}
        objects.setdefault(name, {})[generation] = resource
        self.answer(200, json.dumps(resource).encode())

    def do_GET(self):
        url = urllib.parse.urlparse(self.path)
        query = urllib.parse.parse_qs(url.query)
        head, sep, raw = url.path.partition("/o/")
        if not head.startswith("/storage/v1/b/") or not sep:
            return self.answer(404, b"{}")
        versions = objects.get(urllib.parse.unquote(raw), {})
        generation = query.get("generation", [max(versions, default="")])[0]
        resource = versions.get(generation)
        if resource is None:
            return self.answer(404, b'{"error": {"code": 404, "message": "No such object."}}')
        if query.get("alt") != ["media"]:
            return self.answer(200, json.dumps(resource).encode())
        with open(path_of(resource["name"], generation), "rb") as f:
            self.answer(200, f.read(), "application/octet-stream")


os.makedirs(os.path.join(ROOT, "objects"), exist_ok=True)
server = ThreadingHTTPServer(("127.0.0.1", 0), Handler)
print(f"PORT {server.server_address[1]}", flush=True)
server.serve_forever()
