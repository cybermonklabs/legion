"""One question that waits on Bob, put aside until three seconds from now: what each build counts, on copies of one database, and again some seconds later.
lapse.py <first build> <then these on copies...>"""
import sys, time, json
from datetime import datetime, timedelta, timezone
from rig import *
first, rest = sys.argv[1], sys.argv[2:]
def shown(r, label):
    c = r.ok("GET", "/api/v2/me/inbox?shape=counts", None, BOB)["counts"]; items = [(i["kind"], i.get("ask", {}).get("question"), i.get("ask", {}).get("snoozed_until")) for i in r.ok("GET", "/api/v2/me/inbox", None, BOB)["items"]]
    w = [r.ok("GET", p, None, BOB) for p in ("/api/v2/me/asks/waiting-count", "/api/v2/projects/OPEN/asks/waiting-count")]
    print(f"{label:34} {datetime.now(timezone.utc):%H:%M:%S.%f} counts {json.dumps(c)} waiting {json.dumps(w)[:200]}\n      items {items}", flush=True)
a = Rig(first, "lapse", loosen=False)
try:
    a.people()
    asks = {}
    for text, who in (("Waits?", BOB), ("Lapsed?", BOB)): asks[text] = a.ok("POST", f"/api/v2/issues/{a.issue['OPEN']}/asks", {"question": text, "force": True, "asked_of": who}, ALICE)["id"]
    z = lambda s: (datetime.now(timezone.utc) + timedelta(seconds=s)).strftime("%Y-%m-%dT%H:%M:%SZ")
    a.ok("PATCH", f"/api/v2/me/marks/ask/{asks['Waits?']}", {"snoozed_until": z(7200)}, BOB); a.ok("PATCH", f"/api/v2/me/marks/ask/{asks['Lapsed?']}", {"snoozed_until": z(3)}, BOB)
    shown(a, "first, before the end"); time.sleep(4); shown(a, "first, past the end"); a.filled(); shown(a, "first, past the key fill"); a.stop()
    for n, binary in enumerate(rest):
        sql(ADMIN, f"drop database if exists tester_10516_lapse{n} with (force)"); sql(ADMIN, f"create database tester_10516_lapse{n} template {a.db}")
        r = Rig(binary, f"lapse{n}", loosen=False, fresh=False); shown(r, f"copy for {os.path.basename(binary)}"); time.sleep(3); shown(r, f"copy for {os.path.basename(binary)}, later"); r.close()
finally:
    try: a.close()
    except Exception: sql(ADMIN, f"drop database if exists {a.db} with (force)")
