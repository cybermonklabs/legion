"""Fit corpus.Params to production's vector geometry (read 2026-12-16T17:36Z, 2000 rows).

The statistics are computed exactly as the production SQL computes them: mean_norm is the norm of
the mean of 2000 unit vectors; pair cosines pair row i with row i+1000; nn is, for the first 200
rows, the largest cosine to any other sampled row on another heap page (here: another owner).
A random row of the corpus is one block of a random owner, so the sample draws distinct owners.
Its result is corpus.FITTED.
usage: calibrate.py [START_PARAMS_JSON [ROUNDS]]
"""
import json
import sys

import numpy as np

import corpus

TARGET = {"mean_norm": 0.5829767076762425,
          "pair": [0.18341176220293476, 0.2520389491551096, 0.3369721123021753, 0.4254478953746667, 0.5074987519756721],
          "nn": [0.49265614519715034, 0.5757979766906751, 0.6883316814909267]}


def sample(model, n=2000, seed=1):
    rng = np.random.default_rng(seed)
    X = np.empty((n, corpus.DIM), np.float32)
    for i in range(n):
        X[i], _ = model.owner_vectors("calib", int(rng.integers(0, 1 << 40)), 1)
    return X


def stats(X):
    n = len(X)
    mean_norm = float(np.linalg.norm(X.mean(axis=0)))
    h = n // 2
    pc = np.sum(X[:h] * X[h:2 * h], axis=1)
    pair = np.percentile(pc, [1, 10, 50, 90, 99]).tolist()
    S = X[:200] @ X.T
    S[np.arange(200), np.arange(200)] = -2
    nn = np.percentile(S.max(axis=1), [10, 50, 90]).tolist()
    return {"mean_norm": mean_norm, "pair": pair, "nn": nn}


def loss(s):
    e = (s["mean_norm"] - TARGET["mean_norm"]) ** 2 * 4
    e += sum((a - b) ** 2 for a, b in zip(s["pair"], TARGET["pair"]))
    e += sum((a - b) ** 2 for a, b in zip(s["nn"], TARGET["nn"]))
    return e


def evaluate(kw, seed=1):
    m = corpus.Model(corpus.Params(**kw))
    s = stats(sample(m, seed=seed))
    return loss(s), s


if __name__ == "__main__":
    kw = {"a": 1.0, "alpha": 0.55, "s_topic": 1.0, "s_owner": 0.55, "s_block": 0.45, "s_iso": 0.35, "zipf": 1.05}
    if len(sys.argv) > 1:
        kw.update(json.loads(sys.argv[1]))
    best, s = evaluate(kw)
    print("start", best, s, flush=True)
    steps = {"a": 0.3, "alpha": 0.2, "s_topic": 0.3, "s_owner": 0.2, "s_block": 0.2, "s_iso": 0.15, "zipf": 0.2}
    for rnd in range(int(sys.argv[2]) if len(sys.argv) > 2 else 4):
        for k in list(steps):
            for sgn in (+1, -1):
                trial = dict(kw)
                trial[k] = max(0.01, kw[k] + sgn * steps[k])
                l, st = evaluate(trial)
                if l < best:
                    best, kw, s = l, trial, st
                    print(rnd, k, round(best, 6), json.dumps(kw), flush=True)
            steps[k] *= 0.6
    print("best", best, json.dumps(kw))
    print("stats", json.dumps(s))
    print("target", json.dumps(TARGET))
    l2, s2 = evaluate(kw, seed=2)
    print("holdout seed 2", l2, json.dumps(s2))
