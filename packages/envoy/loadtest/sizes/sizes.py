"""sizes.py MIX RUN ITEMS [GROWS]: the three shares of the routes whose answers do not have production's sizes, the verdict, and a table of these routes.

own-table.sh says what the files, the shares and the words of the verdict mean. RUN is the file that warm.py wrote."""
import gzip, json, sys

LIMIT, END = 0.10, 0.20


def load(path):
    with open(path, "rb") as f:
        raw = f.read()
    return json.loads(gzip.decompress(raw) if raw[:2] == b"\x1f\x8b" else raw)


def stop(why):
    raise SystemExit(f"sizes.py: {why}")


mix, run, items = (load(path) for path in sys.argv[1:4])
grows = {}
for line in filter(None, (sys.argv[4] if len(sys.argv) > 4 else "").splitlines()):
    route, _, factor = line.rpartition("=")
    grows[route] = float(factor)
if not items.get("complete"):
    stop("the items file does not hold its whole hour")
hour = (mix.get("agents") or {}).get("hour")
if hour and hour != items["hour"]:
    stop(f"the load is of the hour {hour} and the items file of {items['hour']}")
at = int(items["hour"][11:13])
requests = lambda r: sum(r["requests_per_hour"]) if hour else r["requests_per_hour"][at]
theirs = {f"{r['method']} {r['route']}": requests(r) * r["db_ms"]["total_ms"] / r["db_ms"]["lines"]
          for r in mix["routes"] if (r.get("db_ms") or {}).get("lines") and r.get("requests_per_hour")}
made = {f"{r['method']} {r['route']}": r["answers"] for r in items["routes"]}
ours = {r["route"]: r for r in run["routes"]}
missing = [route for route in grows if route not in made]
if missing:
    stop(f"GROWS names {', '.join(missing)}, which the items file does not hold")

count, spent, produced = sum(r["answers"] for r in ours.values()), sum(r["db_ms_total"] for r in ours.values()), sum(theirs.values())


def shares(routes):
    return (sum(ours[k]["answers"] for k in routes) / count, sum(ours[k]["db_ms_total"] for k in routes) / spent if spent else None,
            sum(theirs.get(k, 0) for k in routes) / produced if produced else None)


def ratio(route):
    size, want = ours[route]["median_bytes"]["run"], (made.get(route) or {}).get("p50")
    return size / (want * grows.get(route, 1)) if size is not None and want else None


percent = lambda share, digits=1: "-" if share is None else f"{share:.{digits}%}"
say = lambda routes: "{} of the requests, {} of the run's database time, {} of production's".format(*map(percent, shares(routes)))
ratios = {route: ratio(route) for route in ours}
under, over = [k for k, v in ratios.items() if v is not None and v < 0.5], [k for k, v in ratios.items() if v is not None and v > 2]
off, as_sent = shares(under + over), "no_gzip" not in items or items["no_gzip"].get("as_sent")
verdict = "UNREAD" if None in off or not as_sent else "NO" if max(off[:2]) > END else "WAIT" if off[2] > END else "DECIDE" if max(off) > LIMIT else "COUNTS"
print(f"{run['window']['from']} to {run['window']['to']}, {count} requests of the replay in {len(ours)} routes")
print(f"under half: {len(under)} routes, {say(under)}\nover twice: {len(over)} routes, {say(over)}")
blind = [k for k, v in ratios.items() if v is None]
print(f"no size on one side: {len(blind)} routes, {say(blind)}")
for route, factor in grows.items():
    if ratios.get(route) is not None:
        print(f"{route}: {ours[route]['median_bytes']['run']} bytes, production {made[route]['p50']}, measured against {factor:g} times that: {'OFF' if route in under + over else 'not off'}")
if not as_sent:
    print("The items file estimates the answers that were read without gzip, and does not count them as sent. So the sizes are not comparable.")
print(f"OFF: {say(under + over)}. VERDICT: {verdict}")
print("\n| route | requests in production's hour | its p50 | its p90 | the run's p50 | its p90 | run / production | share of the run's requests | of its database time | of production's |\n| --- |" + " ---: |" * 9)
for route in sorted(under + over, key=lambda k: (-max(x or 0 for x in shares([k])), k)):
    want, own = made[route], ours[route]
    print(f"| {route} | {want['lines']:,} | {want['p50']:,} | {want['p90']:,} | {own['median_bytes']['run']:,} | {own['p90_bytes']:,} | {own['median_bytes']['run'] / want['p50']:.2f} | "
          + " | ".join(percent(x, 2) for x in shares([route])) + " |")
