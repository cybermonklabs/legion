"""Deterministic production-shaped corpus for Dispatch's `embeddings` table.

Vectors: unit-normalised 1536-d, x = normalize(a*g + B @ y + iso), where g is one common
direction (production's sample mean of 2000 unit vectors has norm 0.583), B is an orthonormal
1536 x K basis of a dominant subspace with a power-law spectrum, and y = topic centroid + owner
offset + block offset in that subspace.  Rows of one owner (one document, comment, message, ask)
are close to each other, as consecutive windows of one text are.  A small share of blocks are
near copies of a sibling.  The parameters are fitted (calibrate.py) to production's read of
2026-12-16T17:36Z: sample mean norm, random-pair cosine percentiles and the nearest-neighbour
cosine inside a 2000-row page sample.  Every production input below is a summary statistic: the
corpus holds no production row, vector or text.
"""
import hashlib
import struct

import numpy as np

DIM = 1536
# A placeholder as long as production's model name, so each row keeps production's size.
MODEL = "example:example-embedding-models.models.example.com/embed-v-4-0"
KINDS = ("document_block", "comment_block", "message_block", "ask_part", "issue")
# Production 2026-12-16T17:36Z, TABLESAMPLE SYSTEM (1) by kind: document_block 43151,
# comment_block 20386, message_block 839, ask_part 284, issue 273 (document 2, no vector: left out).
KIND_SHARE = {"document_block": 43151, "comment_block": 20386, "message_block": 839,
              "ask_part": 284, "issue": 273}
# Blocks per owner (one text): mean of a per-owner gamma-Poisson draw. [INFERENCE]: production's
# owner sizes were not read; document blocks are windows of one document's text.
BLOCKS_PER_OWNER = {"document_block": 30, "comment_block": 2, "message_block": 2,
                    "ask_part": 3, "issue": 1}
# Text bytes p10/p50/p90 by kind, production 2026-12-13T19:48Z (a page sample).
TEXT_PCT = {"ask_part": (1020, 1723, 2402), "comment_block": (336, 926, 1339),
            "document_block": (278, 1237, 1486), "message_block": (250, 700, 1400),
            "issue": (2000, 6000, 32332)}
PROJECTS = ["INFRA", "BET", "LINUX", "OSSV", "ZIBER", "LEGION", "TAIGA", "SEARCH", "OPS", "EVAL",
            "PROOF", "SPEC", "WEB", "DATA", "SEC", "DOCS", "CORE", "API", "UI", "GRADE"]
PG_EPOCH_US = 946684800 * 1_000_000
# The parameters calibrate.py fitted, and the seed every run of the copy uses.
FITTED = {"a": 1.0, "alpha": 0.7033, "s_topic": 0.9024, "s_owner": 0.6034, "s_block": 0.6351,
          "s_iso": 0.6365, "zipf": 0.9544}
SEED = 8789


class Params:
    """Fitted by calibrate.py; setup.py and writer.py use FITTED unless CORPUS_PARAMS overrides it."""

    def __init__(self, **kw):
        self.K = 256          # dominant subspace dimensions
        self.alpha = 0.55     # spectrum lambda_k ~ k^-alpha
        self.a = 1.0          # weight of the common direction
        self.s_topic = 1.0    # topic centroid scale (sum of variances in the subspace)
        self.s_owner = 0.55   # owner offset scale
        self.s_block = 0.45   # block offset scale
        self.s_iso = 0.35     # isotropic residual (norm, spread over all 1536 dims)
        self.topics = 20000
        self.zipf = 1.05
        self.near_dup = 0.03  # share of blocks that are near copies of a sibling
        self.s_dup = 0.04
        for k, v in kw.items():
            if not hasattr(self, k):
                raise KeyError(k)
            setattr(self, k, v)

    def as_dict(self):
        return dict(self.__dict__)


class Model:
    def __init__(self, params=None, seed=SEED):
        p = params or Params()
        self.p = p
        rng = np.random.default_rng(seed)
        g = rng.standard_normal(DIM)
        self.g = (g / np.linalg.norm(g)).astype(np.float32)
        q, _ = np.linalg.qr(rng.standard_normal((DIM, p.K)))
        self.B = q.astype(np.float32)                       # DIM x K
        lam = np.arange(1, p.K + 1, dtype=np.float64) ** (-p.alpha)
        lam /= lam.sum()
        self.sd = np.sqrt(lam).astype(np.float32)           # per-dim sd, sum of variances 1
        self.C = (rng.standard_normal((p.topics, p.K)).astype(np.float32) * self.sd * p.s_topic)
        w = np.arange(1, p.topics + 1, dtype=np.float64) ** (-p.zipf)
        self.topic_cdf = np.cumsum(w / w.sum())
        self._pool = None
        self._seed = seed

    @property
    def pool(self):
        """A 3M-word text pool, Zipf over 60k pseudo-words with English letter frequencies."""
        if self._pool is None:
            rng = np.random.default_rng(self._seed + 1)
            letters = np.array(list("etaoinshrdlcumwfgypbvkjxqz"))
            lf = np.array([12.7, 9.1, 8.2, 7.5, 7.0, 6.7, 6.3, 6.1, 6.0, 4.3, 4.0, 2.8, 2.8, 2.4, 2.4,
                           2.2, 2.0, 2.0, 1.9, 1.5, 1.0, 0.8, 0.15, 0.15, 0.1, 0.07])
            lf /= lf.sum()
            lens = rng.integers(2, 11, 60000)
            chars = rng.choice(letters, int(lens.sum()), p=lf)
            ends = np.cumsum(lens)
            words = ["".join(chars[e - n:e]) for e, n in zip(ends, lens)]
            ww = np.arange(1, len(words) + 1, dtype=np.float64) ** (-1.0)
            idx = rng.choice(len(words), 3_000_000, p=ww / ww.sum())
            self._pool = " ".join(words[i] for i in idx).encode()
        return self._pool

    def owner_rng(self, kind, owner, salt=0):
        h = hashlib.blake2b(f"{kind}/{owner}/{salt}".encode(), digest_size=8).digest()
        return np.random.default_rng(int.from_bytes(h, "little"))

    def owner_vectors(self, kind, owner, nblocks, salt=0):
        """nblocks unit vectors (float32) of one owner, deterministic in (kind, owner, salt)."""
        p = self.p
        r = self.owner_rng(kind, owner, salt)
        t = int(np.searchsorted(self.topic_cdf, r.random()))
        y0 = self.C[min(t, p.topics - 1)] + r.standard_normal(p.K).astype(np.float32) * self.sd * p.s_owner
        Y = y0 + r.standard_normal((nblocks, p.K)).astype(np.float32) * self.sd * p.s_block
        if nblocks > 1 and p.near_dup > 0:
            dup = r.random(nblocks) < p.near_dup
            dup[0] = False
            for i in np.nonzero(dup)[0]:
                Y[i] = Y[i - 1] + r.standard_normal(p.K).astype(np.float32) * self.sd * p.s_dup
        X = p.a * self.g + Y @ self.B.T
        X += r.standard_normal((nblocks, DIM)).astype(np.float32) * (p.s_iso / np.sqrt(DIM))
        X /= np.linalg.norm(X, axis=1, keepdims=True)
        return X.astype(np.float32), t

    def reembed(self, vec, rng, scale=0.25):
        """A new vector for edited text: the old one moved a little inside the owner's region."""
        p = self.p
        y = rng.standard_normal(p.K).astype(np.float32) * self.sd * p.s_block * scale * 4
        x = vec + (y @ self.B.T) + rng.standard_normal(DIM).astype(np.float32) * (p.s_iso * scale / np.sqrt(DIM))
        return (x / np.linalg.norm(x)).astype(np.float32)

    def text(self, kind, rng):
        p10, p50, p90 = TEXT_PCT[kind]
        u = rng.random()
        lo, hi = max(40, int(p10 * 0.3)), int(p90 * 1.6)
        xs = (0.0, 0.1, 0.5, 0.9, 1.0)
        ys = (lo, p10, p50, p90, hi)
        n = int(np.interp(u, xs, ys))
        off = int(rng.integers(0, len(self.pool) - n - 1))
        sp = self.pool.find(b" ", off)
        off = sp + 1 if 0 <= sp < off + 20 else off
        return self.pool[off:off + n]


def ids_for(kind, owner_uuid, nblocks, issue_no=None):
    if kind == "issue":
        return [issue_no]
    pre = {"document_block": "", "comment_block": "comment/", "message_block": "message/",
           "ask_part": "ask/"}[kind]
    return [f"{pre}{owner_uuid}#{i}" for i in range(nblocks)]


def uuid_from(rng):
    b = bytearray(rng.bytes(16))
    b[6] = (b[6] & 0x0F) | 0x40
    b[8] = (b[8] & 0x3F) | 0x80
    h = b.hex()
    return f"{h[0:8]}-{h[8:12]}-{h[12:16]}-{h[16:20]}-{h[20:32]}"


def vec_literal(v):
    return "[" + ",".join(f"{x:.7g}" for x in v.tolist()) + "]"


def vec_binary_field(v):
    """vector_recv format: int16 dim, int16 unused, float4[] big-endian."""
    return struct.pack(">hh", DIM, 0) + v.astype(">f4").tobytes()


class Owners:
    """Owner plan of one corpus: (kind, owner index) -> blocks, with live and to-delete owners."""

    def __init__(self, live_rows, extra_delete_rows, seed=SEED):
        self.seed = seed
        tot = sum(KIND_SHARE.values())
        self.plan = []  # (kind, n_owners_live, n_owners_delete)
        for k in KINDS:
            live_k = int(round(live_rows * KIND_SHARE[k] / tot))
            del_k = int(round(extra_delete_rows * KIND_SHARE[k] / tot))
            b = BLOCKS_PER_OWNER[k]
            self.plan.append((k, max(1, live_k // b), max(0, del_k // b)))

    def iter_owners(self, part, parts):
        """Yields (kind, owner_index, nblocks, to_delete) for owners with index % parts == part;
        nblocks is 1 + Poisson(Gamma(2, (mean-1)/2)), deterministic per owner."""
        for k, n_live, n_del in self.plan:
            b = BLOCKS_PER_OWNER[k]
            for o in range(part, n_live + n_del, parts):
                if b == 1:
                    n = 1
                else:
                    h = hashlib.blake2b(f"n/{k}/{o}".encode(), digest_size=8).digest()
                    r = np.random.default_rng(int.from_bytes(h, "little"))
                    n = 1 + int(r.poisson(r.gamma(2.0, (b - 1) / 2.0)))
                yield k, o, n, o >= n_live
