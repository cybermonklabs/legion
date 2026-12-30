"""steady.py: whether a form is slower than the base or only seems so. Both are read ten times more, by turns, with a second series of the base between them. The base's twenty reads are parted at random into ten and ten, 2,000 times with a fixed seed: the gap of their medians is what the base shows with itself. A form is slower where its median lies above the base's by more than 99 in 100 of those."""
import random, statistics
def steady(base, form, times=10):
    """base() and form() each give the time of one read in ms"""
    a, b, c = [], [], []
    for i in range(times):
        for held, read in ((a, base), (b, form), (c, base)) if i % 2 else ((c, base), (b, form), (a, base)): held.append(read())
    mine, draw, gaps = a + c, random.Random(7377), []
    for _ in range(2000):
        draw.shuffle(mine); gaps.append(abs(statistics.median(mine[:times]) - statistics.median(mine[times:])))
    gap, noise = statistics.median(b) - statistics.median(a + c), sorted(gaps)[int(len(gaps) * .99)]
    return dict(slower=gap > noise, gap=gap, noise=noise, base=a, again=c, form=b)
def said(s): r = lambda v: ' '.join(f'{x:.0f}' for x in sorted(v)); return f"{'SLOWER' if s['slower'] else 'not slower'}: median {s['gap']:+.1f} ms over the base, whose own medians of ten part by up to {s['noise']:.1f} | base {r(s['base'])} | base again {r(s['again'])} | form {r(s['form'])}"
