"""Scratch: print the REST and GraphQL steps of the fixture jobs."""
import glob
import json
import sys
from pathlib import Path

d = Path(__file__).parent


def concat(text):
    dec = json.JSONDecoder()
    out, i = [], 0
    while i < len(text):
        while i < len(text) and text[i].isspace():
            i += 1
        if i >= len(text):
            break
        obj, i = dec.raw_decode(text, i)
        out.append(obj)
    return out


def rest_jobs(run):
    jobs = []
    for page in concat((d / f"jobs-{run}.raw").read_text()):
        jobs.extend(page["jobs"])
    return jobs


def gql_checks(run):
    checks = []
    for f in sorted(glob.glob(str(d / f"steps-{run}-*.json"))):
        checks.extend(json.loads(Path(f).read_text())["data"]["node"]["checkSuite"]["checkRuns"]["nodes"])
    return checks


if __name__ == "__main__":
    run = sys.argv[1]
    want = set(sys.argv[2:])
    jobs = rest_jobs(run)
    checks = {c["databaseId"]: c for c in gql_checks(run)}
    print(f"run {run}: REST jobs {len(jobs)}, GraphQL check runs {len(checks)}")
    for j in jobs:
        if want and str(j["id"]) not in want and j["name"] not in want:
            continue
        print(f"job {j['id']} {j['name']!r} attempt {j.get('run_attempt')} {j['conclusion']} {j['started_at']}..{j['completed_at']} steps {len(j['steps'])}")
        c = checks.get(j["id"])
        gs = {s["number"]: s for s in (c["steps"]["nodes"] if c else [])}
        for s in j["steps"]:
            g = gs.get(s["number"])
            gtxt = "" if g is None else f" | gql {g['conclusion']} {g['startedAt']}..{g['completedAt']} {'NAME DIFF ' + g['name'] if g['name'] != s['name'] else ''}"
            print(f"  {s['number']:3} {s['conclusion']!s:9} {s['started_at']}..{s['completed_at']} {s['name']}{gtxt}")
