"""The turns of the recovery: the longest wait of a kind that has something to send.

x of 6 requests for lost objects go to heads of open pull requests; k is the longest read in requests.
"""
import random

KINDS = ("need", "open", "old")


def run(x, k, seed, change=0.0, n=4000):
    """change: how often a kind starts or stops to owe something. 0: all three always owe."""
    r = random.Random(seed)
    a = b = 0
    has = dict.fromkeys(KINDS, True)
    wait, longest, sent = ({z: 0 for z in KINDS} for _ in range(3))
    off = total = 0
    for _ in range(n):
        for z in KINDS:
            if change and r.random() < change:
                has[z] = not has[z]
                wait[z] = 0
        if not any(has.values()):
            continue
        q = r.randint(1, k)
        lost = has["open"] or has["old"]
        need_turn = a > 0
        used = has["need"] if need_turn else lost
        need = need_turn if used else not need_turn
        a = 0 if not used else a - 6 * q if need else a + 4 * q
        if need:
            kind = "need"
        else:
            want = "open" if b <= 0 else "old"
            if has[want]:
                kind = want
                b += (6 - x) * q if want == "open" else -x * q
            else:
                kind, b = ("old" if want == "open" else "open"), 0
        for z in KINDS:
            wait[z] = 0 if z == kind or not has[z] else wait[z] + q
            longest[z] = max(longest[z], wait[z])
        sent[kind] += q
        total += q
        off = max(off, abs(sent["need"] - 0.4 * total))
    return longest, off


for x in (2, 4):
    for k in (1, 2, 5, 11):
        runs = [run(x, k, s, c)[0] for s in range(60) for c in (0, 0.02, 0.2)]
        most = {z: max(m[z] for m in runs) for z in KINDS}
        off = max(run(x, k, s)[1] for s in range(30))
        print(f"x={x} longest read {k}: {most}, {max(most.values()) / k:.1f} times the read; needs off 4 of ten by {off:.1f}")


def step(state, has, x, counts):
    """One request. counts: whether a request in place of an unused turn counts on that turn's number."""
    a, b = state
    need, opened, old = has
    need_turn = a > 0
    used = need if need_turn else (opened or old)
    send_need = need_turn if used else not need_turn
    a = (a if used else 0) + ((-6 if send_need else 4) if used or counts else 0)
    if send_need:
        return (a, b), "need"
    want = "open" if b <= 0 else "old"
    used = opened if want == "open" else old
    kind = want if used else ("old" if want == "open" else "open")
    b = (b if used else 0) + ((6 - x if kind == "open" else -x) if used or counts else 0)
    return (a, b), kind


def exact(x, counts):
    """The longest wait of each kind over every reachable state, for reads of one request."""
    owed = [(n, o, l) for n in (0, 1) for o in (0, 1) for l in (0, 1) if n or o or l]
    seen, todo = {(0, 0)}, [(0, 0)]
    while todo:
        s = todo.pop()
        for has in owed:
            t = step(s, has, x, counts)[0]
            if t not in seen:
                seen.add(t)
                todo.append(t)

    def wait(s, i, z):
        moves = [step(s, has, x, counts) for has in owed if has[i]]
        return max([1 + wait(t, i, z) for t, k in moves if k != z], default=0)

    return {z: max(wait(s, i, z) for s in seen) for i, z in enumerate(KINDS)}


for x in (2, 4):
    for counts in (True, False):
        print(f"x={x}, a request in place of an unused turn {'counts' if counts else 'does not count'}: {exact(x, counts)}")


def ending(x, k, size, seed, change=0.0, passes=60, cap=40, queue=6):
    """Passes of size requests, where a read goes only if it fits into what the pass and the 40 of the needs leave.

    A wait counts requests while the kind has a read that fits. Also: whole passes in a row without a read of a kind that owes.
    """
    r = random.Random(seed)
    a = b = 0
    has = dict.fromkeys(KINDS, True)
    wait, longest, idle, most = ({z: 0 for z in KINDS} for _ in range(4))
    reads = {z: [r.randint(1, k) for _ in range(queue)] for z in KINDS}
    for _ in range(passes):
        left, needs, went, owed = size, 0, set(), dict(has)
        while left > 0:
            fits = {}
            for z in KINDS:
                if change and r.random() < change:
                    has[z] = not has[z]
                room = min(left, cap - needs) if z == "need" and (has["open"] or has["old"]) else left
                fits[z] = next((i for i, c in enumerate(reads[z]) if c <= room), None) if has[z] else None
                owed[z] = owed[z] and has[z]
                if fits[z] is None:
                    wait[z] = 0
            if all(v is None for v in fits.values()):
                break
            need_turn = a > 0
            used = fits["need"] is not None if need_turn else fits["open"] is not None or fits["old"] is not None
            if need_turn if used else not need_turn:
                kind, other = "need", None
            else:
                kind, other = ("open", "old") if b <= 0 else ("old", "open")
            swapped = other is not None and fits[kind] is None
            kind = other if swapped else kind
            q = reads[kind].pop(fits[kind])
            reads[kind].append(r.randint(1, k))
            a = 0 if not used else a - 6 * q if kind == "need" else a + 4 * q
            if kind != "need":
                b = 0 if swapped else b + ((6 - x) * q if kind == "open" else -x * q)
            else:
                needs += q
            left -= q
            went.add(kind)
            for z in KINDS:
                wait[z] = 0 if z == kind else wait[z] + (q if fits[z] is not None else 0)
                longest[z] = max(longest[z], wait[z])
        for z in KINDS:
            idle[z] = 0 if z in went or not owed[z] else idle[z] + 1
            most[z] = max(most[z], idle[z])
    return longest, most


for size, k in ((1, 1), (2, 1), (5, 1), (100, 1), (5, 5), (20, 5), (100, 5), (100, 30)):
    for x in (2, 4):
        runs = [ending(x, k, size, s, c, max(20, 1500 // size), queue=6 if s % 2 else 1) for s in range(40) for c in (0, 0.02, 0.2)]
        w = max(max(l.values()) for l, _ in runs)
        idle = max(max(m.values()) for _, m in runs)
        print(f"passes of {size}, x={x}, longest read {k}: a wait of {w}, {w / k:.1f} times the read; passes in a row without a kind: {idle}")
