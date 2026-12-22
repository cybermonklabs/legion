"""Read pgvector HNSW index files and heap files page by page (after a CHECKPOINT); the tuple layout
below is the same in 0.8.5 and 0.8.7 (src/hnsw.h).

HNSW element tuple (hnsw.h HnswElementTupleData): type u8 (1), level u8, deleted u8, version u8,
heaptids[10] (6 bytes each: bi_hi u16, bi_lo u16, posid u16), neighbortid (6), unused u16, vector.
Neighbor tuple (HnswNeighborTupleData): type u8 (2), version u8, count u16, indextids[count]; layers
from the element's level down to 0, layer 0 (2m slots) last.
hnsw_state(files, live_tids) returns: elements, elements marked deleted, live elements, dead elements
(no valid heap TID, or every valid TID not in live_tids), TID count histogram, dead TIDs, and the
repair set: live elements with a neighbour in the dead set or a not-full layer 0, i.e. what
pgvector's RepairGraph (hnswvacuum.c NeedsUpdated) would repair if vacuum ran on this state.
heap_lp(files) counts line pointers by state (unused, normal, redirect, dead).
"""
import os

import numpy as np

PAGE = 8192
CHUNK = 32768  # pages per read


def rel_files(datadir, relpath):
    base = os.path.join(datadir, relpath)
    out = [base]
    i = 1
    while os.path.exists(f"{base}.{i}"):
        out.append(f"{base}.{i}")
        i += 1
    return out


def pages(files):
    """Yields (first block number, uint8 array of shape (n, 8192))."""
    blk = 0
    for f in files:
        size = os.path.getsize(f) // PAGE
        mm = np.memmap(f, dtype=np.uint8, mode="r", shape=(size, PAGE)) if size else None
        for s in range(0, size, CHUNK):
            a = np.array(mm[s:s + CHUNK])
            yield blk, a
            blk += len(a)
        del mm



def items(a):
    """Line pointers of every page: (page index, item number, lp_off, lp_flags, lp_len) arrays."""
    pdl = a[:, 12].astype(np.int64) | (a[:, 13].astype(np.int64) << 8)
    n = np.clip((pdl - 24) // 4, 0, 2000)
    maxn = int(n.max()) if len(n) else 0
    if maxn == 0:
        z = np.zeros(0, np.int64)
        return z, z, z, z, z
    lp = a[:, 24:24 + 4 * maxn].copy().view("<u4").reshape(len(a), maxn).astype(np.int64)
    mask = np.arange(maxn)[None, :] < n[:, None]
    pi, ii = np.nonzero(mask)
    w = lp[pi, ii]
    return pi, ii, w & 0x7FFF, (w >> 15) & 3, (w >> 17) & 0x7FFF


def tid_codes(b):
    """b: (..., 6) uint8 -> int64 code blk<<16|off, -1 where invalid (posid 0)."""
    b = b.astype(np.int64)
    hi = b[..., 0] | (b[..., 1] << 8)
    lo = b[..., 2] | (b[..., 3] << 8)
    pos = b[..., 4] | (b[..., 5] << 8)
    code = ((hi << 16 | lo) << 16) | pos
    return np.where(pos == 0, -1, code)


def heap_lp(files):
    counts = np.zeros(4, np.int64)
    npages = 0
    for _, a in pages(files):
        npages += len(a)
        _, _, _, fl, _ = items(a)
        counts += np.bincount(fl, minlength=4)
    return {"pages": npages, "lp_unused": int(counts[0]), "lp_normal": int(counts[1]),
            "lp_redirect": int(counts[2]), "lp_dead": int(counts[3])}


def scan_hnsw(files, m=16):
    E = {"id": [], "level": [], "deleted": [], "tids": [], "nbr": []}
    nt_ids, nt_rows = [], []
    for blk0, a in pages(files):
        if blk0 == 0:
            a = a.copy()
            a[0, 12:14] = 0  # the metapage holds no tuples
        pi, ii, off, fl, ln = items(a)
        sel = (fl == 1) & (ln > 4)
        pi, ii, off = pi[sel], ii[sel], off[sel]
        typ = a[pi, off]
        e = typ == 1
        epi, eoff, eii = pi[e], off[e], ii[e]
        hdr = a[epi[:, None], eoff[:, None] + np.arange(72)[None, :]]
        E["id"].append(((epi + blk0).astype(np.int64) << 16) | (eii + 1))
        E["level"].append(hdr[:, 1])
        E["deleted"].append(hdr[:, 2])
        E["tids"].append(tid_codes(hdr[:, 4:64].reshape(-1, 10, 6)))
        E["nbr"].append(tid_codes(hdr[:, 64:70]))
        nb = typ == 2
        npi, noff, nii = pi[nb], off[nb], ii[nb]
        cnt = a[npi, noff + 2].astype(np.int64) | (a[npi, noff + 3].astype(np.int64) << 8)
        maxc = int(cnt.max()) if len(cnt) else 0
        if maxc:
            rel = (noff[:, None, None] + 4 + 6 * np.arange(maxc)[None, :, None] + np.arange(6)[None, None, :])
            rel = np.minimum(rel, PAGE - 1)
            raw = a[npi[:, None, None], rel]
            codes = tid_codes(raw)
            codes[np.arange(maxc)[None, :] >= cnt[:, None]] = -2  # beyond count
            nt_ids.append(((npi + blk0).astype(np.int64) << 16) | (nii + 1))
            nt_rows.append((codes, cnt))
    for k in E:
        E[k] = np.concatenate(E[k]) if E[k] else np.zeros(0)
    return E, nt_ids, nt_rows


def hnsw_state(files, live_tids, m=16):
    """live_tids: sorted int64 codes (blk<<16|off) of live heap tuples."""
    E, nt_ids, nt_rows = scan_hnsw(files, m)
    tids = E["tids"]
    valid = tids >= 0
    ntid = valid.sum(axis=1)
    deleted = E["deleted"] != 0
    flat = np.where(valid, tids, 0)
    pos = np.searchsorted(live_tids, flat)
    pos = np.minimum(pos, max(len(live_tids) - 1, 0))
    is_live = valid & (live_tids[pos] == flat) if len(live_tids) else np.zeros_like(valid)
    nlive = is_live.sum(axis=1)
    dead = (~deleted) & (nlive == 0)
    live_el = (~deleted) & (nlive > 0)
    dead_ids = np.sort(E["id"][dead])
    # neighbour tuples of live elements
    nbr_of_live = np.sort(E["nbr"][live_el])
    repair = 0
    indeg_dead = 0
    checked = 0
    notfull = 0
    for ids, (codes, cnt) in zip(nt_ids, nt_rows):
        keep = np.isin(ids, nbr_of_live)
        if not keep.any():
            continue
        c = codes[keep]
        k = cnt[keep]
        checked += int(keep.sum())
        valid_n = c >= 0
        cc = np.where(valid_n, c, -1)
        p = np.minimum(np.searchsorted(dead_ids, cc), max(len(dead_ids) - 1, 0))
        hit = valid_n & (dead_ids[p] == cc) if len(dead_ids) else np.zeros_like(valid_n)
        last = c[np.arange(len(c)), np.maximum(k.astype(np.int64) - 1, 0)]
        nf = (k > 0) & (last == -1)
        need = hit.any(axis=1) | nf
        repair += int(need.sum())
        notfull += int((nf & ~hit.any(axis=1)).sum())
        indeg_dead += int(hit.sum())
    hist = np.bincount(ntid[~deleted], minlength=11)
    return {"elements": int(len(E["id"])), "deleted_marked": int(deleted.sum()),
            "live_elements": int(live_el.sum()), "dead_elements": int(dead.sum()),
            "no_valid_tid": int(((~deleted) & (ntid == 0)).sum()),
            "heap_tids": int(valid[~deleted].sum()), "dead_tids": int((valid & ~is_live)[~deleted].sum()),
            "tid_hist": hist.tolist(), "full_10_tids": int(hist[10]),
            "repair_set": repair, "repair_not_full_only": notfull, "checked": checked,
            "dead_in_edges": indeg_dead,
            "mean_in_edges_per_dead": round(indeg_dead / max(int(dead.sum()), 1), 2),
            "max_level": int(E["level"].max()) if len(E["level"]) else 0}
