"""Tester's offline replay, with git, of readPastCap's edge walk on one pull request's history.

It takes GitHub's window as the newest 10,000 commits of base..head by committer date (the shape
the PR body measured), then walks the edges the way commit_history_gap.go does at 244cc38e: unread
parents dated no later than the window's oldest commit, newest first, each compared as
merge-base(M, edge)..edge, at most the newest 10,000 of it listed, every comparison's total counted
against maxHistoryListed (40,000). It asks GitHub nothing.
"""
import subprocess
import sys

repo, base, head = sys.argv[1], sys.argv[2], sys.argv[3]
CAP, LISTED_BOUND, PAGE = 10_000, 40_000, 250


def git(*args):
    return subprocess.run(['git', '-C', repo, *args], check=True, capture_output=True, text=True).stdout


def meta(shas):
    out = {}
    shas = list(shas)
    for i in range(0, len(shas), 500):
        for line in git('log', '--no-walk=unsorted', '--format=%H %ct %P', *shas[i:i + 500]).splitlines():
            parts = line.split()
            out[parts[0]] = (int(parts[1]), parts[2:])
    return out


M = git('merge-base', base, head).strip()
history = git('rev-list', f'{base}..{head}').split()
info = meta(history)
by_date = sorted(history, key=lambda s: info[s][0], reverse=True)
window = by_date[:CAP]
cut = min(info[s][0] for s in window)
read = set(window) | {M}
listed_all = min(len(history), CAP)
pages = -(-listed_all // PAGE)
print(f'M={M} ahead_by={len(history)} window={len(window)} cut={cut}')


def unread_parents(commits):
    seen, edges = set(), []
    for c in commits:
        for p in info[c][1]:
            if p not in read and p not in seen:
                seen.add(p)
                edges.append(p)
    return edges


edges = unread_parents(window)
rounds = 0
while edges:
    rounds += 1
    info.update(meta([e for e in edges if e not in info]))
    picked = sorted([e for e in edges if info[e][0] <= cut], key=lambda e: (-info[e][0], e))
    newly = []
    for edge in picked:
        if edge in read:
            continue
        mb = git('merge-base', M, edge).strip()
        listing = git('rev-list', f'{mb}..{edge}').split()
        total = len(listing)
        if total > CAP:
            lm = meta(listing)
            listing = sorted(listing, key=lambda s: lm[s][0], reverse=True)[:CAP]
            info.update(lm)
        shown = min(total, CAP)
        listed_all += shown
        pages += max(1, -(-shown // PAGE))
        fresh = [c for c in listing if c not in read]
        print(f'round {rounds} edge {edge[:10]} dated {info[edge][0]} total={total} listed={shown} new={len(fresh)} listed_all={listed_all}{"  OVER 40,000" if listed_all > LISTED_BOUND else ""}')
        for c in fresh:
            read.add(c)
            newly.append(c)
        info.update(meta([c for c in fresh if c not in info]))
    edges = unread_parents(newly)
read.discard(M)
print(f'distinct={len(read)} ahead_by={len(history)} whole={len(read) == len(history)} listed_all={listed_all} pages={pages} rounds={rounds}')
