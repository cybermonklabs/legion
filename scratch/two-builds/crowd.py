"""The same crowd of writes on two servers of one database: crowd.py <first binary> <second binary> <name> [seconds]. Prints the spread of the times."""
import itertools, random, sys, threading, time
from datetime import datetime, timedelta, timezone
from rig import *

one, two, name = sys.argv[1:4]; seconds = int(sys.argv[4]) if len(sys.argv) > 4 else 30
LINK = "[@Bob](dispatch://person/bob@example.com) [@Carol](dispatch://person/carol@example.com)"
def until(hours): return (datetime.now(timezone.utc) + timedelta(hours=hours)).strftime("%Y-%m-%dT%H:%M:%SZ")
a = Rig(one, "near_crowd_" + name, loosen=False); times, refused = {}, []
try:
    a.people(); b = Rig(two, a.name, loosen=False, fresh=False); b.issue, b.doc = a.issue, a.doc
    try:
        pool = [a.ask(ALICE, f"Question {n}?", "document" if n % 3 == 0 else "issue", force=True) for n in range(6)]; ends = time.monotonic() + seconds
        def send(rig, seat, what, *request):
            at = time.monotonic(); code, raw = rig.send(*request); times.setdefault((seat, what), []).append(time.monotonic() - at)
            if code >= 300: refused.append((seat, what, code, raw[:200]))
        def crowd(number, rig, seat, what):
            rng = random.Random(number)
            while time.monotonic() < ends:
                ask = rng.choice(pool); who = (BOB, CAROL)[number % 2]; document = pool.index(ask) % 3 == 0
                path = f"/api/v2/artifacts/{a.doc}/comments" if document else f"/api/v2/issues/{a.issue['OPEN']}/comments"
                when = lambda: rng.choice((None, until(rng.randint(5, 90))))
                if what == "one": send(rig, seat, what, "PATCH", f"/api/v2/me/marks/ask/{ask}", {"snoozed_until": when()}, who)
                elif what == "many": send(rig, seat, what, "PATCH", "/api/v2/me/marks", {"items": [{"kind": "ask", "id": q, "snoozed_until": when()} for q in rng.sample(pool, 4)]}, who)
                elif what == "mention": send(rig, seat, what, "POST", path, {"body": f"{LINK} look {rng.random()}", "ask_id": ask}, rng.choice((ALICE, DAVE)))
                elif what == "say": send(rig, seat, what, "POST", path, {"body": f"I say {rng.random()}", "ask_id": ask}, who)
                elif what == "pin": send(rig, seat, what, "PUT", f"/api/v1/me/issues/{a.issue['OPEN']}/state", {"dismissed": rng.choice(([], [f"pinned_items:comment:{rng.randint(0, 9)}"]))}, who)
        kinds = ("one", "one", "many", "many", "mention", "say", "pin")
        crew = [threading.Thread(target=crowd, args=(n, rig, seat, what)) for n, ((rig, seat), what) in enumerate(itertools.product(((a, "first"), (b, "second")), kinds))]
        for t in crew: t.start()
        for t in crew: t.join()
        print(name)
        for key, took in sorted(times.items()):
            took.sort(); print(f"  {key[0]:6} {key[1]:8} n={len(took):4} median={took[len(took) // 2]:.2f} p90={took[int(len(took) * .9)]:.2f} max={took[-1]:.2f}")
        print("  refused:", len(refused), refused[:3], " deadlocks:", b.sql("select deadlocks from pg_stat_database where datname = current_database()"))
    finally: b.stop()
finally: a.close()
