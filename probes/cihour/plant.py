#!/usr/bin/env python3
"""Make the cache answer "not found" for named action digests, in this machine's bazel-remote alone.

Usage: plant.py HOST:PORT DIGESTS [SECONDS]
Each digest gets an action result that names one output file whose blob nobody holds. bazel-remote
serves a result only when each blob it names exists (GetValidatedActionResult), so a lookup of the
digest is a miss, and Bazel runs the step. With SECONDS it plants again at that interval, because a
small cache directory drops old entries, and the bucket behind it would then answer.
The daemon must run with --num_uploaders=0: its S3 proxy then drops each write (s3proxy.go, Put).
"""
import hashlib
import http.client
import sys
import time


def field(number, wire, body):
    return bytes([number << 3 | wire]) + body


def sized(number, body):
    return field(number, 2, bytes([len(body)]) + body)


def missing_result():
    nobody = hashlib.sha256(b"legion INFRA-9656 ci-hour: no blob has these bytes stored").hexdigest()
    digest = sized(1, nobody.encode()) + field(2, 0, bytes([57]))
    output = sized(1, b"ci-hour-missing") + field(2, 2, bytes([len(digest)]) + digest)
    return field(2, 2, bytes([len(output)]) + output)


def plant(address, digests, body):
    connection = http.client.HTTPConnection(address, timeout=30)
    for digest in digests:
        connection.request("PUT", f"/ac/{digest}", body=body)
        answer = connection.getresponse()
        answer.read()
        if answer.status != 200:
            raise SystemExit(f"plant.py: PUT of {digest}: {answer.status}")
    connection.close()


def main(address, path, every):
    digests, body = open(path).read().split(), missing_result()
    while True:
        plant(address, digests, body)
        print(f"plant.py: {len(digests)} digests planted at {time.time():.0f}", flush=True)
        if not every:
            return
        time.sleep(every)


if __name__ == "__main__":
    main(sys.argv[1], sys.argv[2], float(sys.argv[3]) if len(sys.argv) > 3 else 0)
