"""Regenerates meaning_recall.f16.gz, the fixture of TestMeaningRecallOnFixedRealModelVectors.

The text is cybermonklabs/legion's own tracked Markdown files and Go comments at one commit, so
the fixture holds no text outside this public repository. The script reads that commit with
`git archive` and cuts each file (a Go file's comments only) at every 1,200 characters: a file's
first piece is its first 1,200 characters, and each later piece runs from 200 characters before
its cut to 1,200 after it, up to 1,400 characters, each headed by the file's path. It keeps the
first 20,500 distinct pieces in sha256 order, embeds pieces 0 to 2,399 as the corpus and pieces
20,000 to 20,099 as the held-out queries with all-MiniLM-L6-v2, and writes them as float16.

Run from the repository root, with a Python that has sentence-transformers and numpy:

    python packages/envoy/internal/dispatch/api/testdata/make_meaning_recall.py

It prints the written file's sha256. The model downloads from Hugging Face on first use.
"""

import gzip
import hashlib
import io
import pathlib
import re
import struct
import subprocess
import tarfile

import numpy as np
from sentence_transformers import SentenceTransformer

COMMIT = "7cbf71f720ccb30ca6eb6f7dd2c9f447fe746c53"
MODEL = "sentence-transformers/all-MiniLM-L6-v2"
MODEL_REVISION = "1110a243fdf4706b3f48f1d95db1a4f5529b4d41"
PIECE, OVERLAP, MIN_PIECE = 1200, 200, 200
WINDOWS, CORPUS, QUERIES_FROM, QUERIES = 20500, 2400, 20000, 100
OUT = pathlib.Path(__file__).with_name("meaning_recall.f16.gz")
GO_COMMENT = re.compile(r"/\*(.*?)\*/|((?://[^\n]*\n?)+)", re.S)
SKIPPED = (".git", ".codegraph", "node_modules", "vendor")


def pieces():
    archive = subprocess.run(["git", "archive", COMMIT], check=True, capture_output=True).stdout
    files = {}
    with tarfile.open(fileobj=io.BytesIO(archive)) as tar:
        for member in tar.getmembers():
            path = pathlib.PurePosixPath(member.name)
            if not member.isfile() or path.suffix not in (".md", ".go"):
                continue
            if any(part in SKIPPED for part in path.parts):
                continue
            try:
                files[member.name] = tar.extractfile(member).read().decode()
            except UnicodeError:
                continue
    found = {}
    for name in sorted(files):
        text = files[name]
        if name.endswith(".go"):
            text = "\n\n".join(a or b for a, b in GO_COMMENT.findall(text))
            text = re.sub(r"(?m)^\s*//\s?", "", text)
        context = name[:PIECE]
        for start in range(0, len(text), PIECE):
            body = text[max(start - OVERLAP, 0) : min(start + PIECE, len(text))].strip()
            if len(body) < MIN_PIECE:
                continue
            digest = hashlib.sha256(body.encode()).hexdigest()
            found.setdefault(digest, context + "\n\n" + body)
    chosen = [found[k] for k in sorted(found)[:WINDOWS]]
    assert len(chosen) == WINDOWS, len(chosen)
    return chosen[:CORPUS] + chosen[QUERIES_FROM : QUERIES_FROM + QUERIES]


def main():
    texts = pieces()
    model = SentenceTransformer(MODEL, revision=MODEL_REVISION, device="cpu")
    model.max_seq_length = 256
    vectors = model.encode(
        texts, batch_size=64, normalize_embeddings=True, convert_to_numpy=True, show_progress_bar=False
    )
    payload = b"MQV1" + struct.pack("<III", vectors.shape[1], CORPUS, QUERIES) + vectors.astype("<f2").tobytes()
    OUT.write_bytes(gzip.compress(payload, compresslevel=9, mtime=0))
    print(OUT, hashlib.sha256(OUT.read_bytes()).hexdigest())


if __name__ == "__main__":
    main()
