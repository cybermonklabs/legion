"""figures.py <record directory>...: the figures of each play that go to Main, from its result.json and summary.txt. No share of late copies."""
import json, os, sys
for d in sys.argv[1:]:
    r = json.load(open(os.path.join(d, 'result.json'))); s = open(os.path.join(d, 'summary.txt')).read().splitlines()
    a, c, l, v = r['arrangement'], r['judged']['copies'], r['judged']['lead'], r['servers']
    print(f"\n{d}\n  {a['name']}, quiet limit {r['quiet_open']}, short {a['short']}, outcome {r['outcome']}, no_result {r['no_result']}")
    print(f"  commit {r['commit']}\n  program {r['program']['sha256']}\n  replica {(r['limits'].get('program') or {}).get('sha256')}, exit {r['replica']['exit_code']}, {r['replica']['wall_seconds']:.1f} s")
    for m, version, start in zip(v['members'], v['versions'], v['starts'] or [None] * 3): print(f"  server {version}, program {m['program']['sha256']}, {m['machine_type']} {m['node']}, started {start}")
    print("  " + "\n  ".join(x for x in s if 'restart' in x))
    for b in v['before'] or []: print(f"  steady minute from {b['from']}: p99 " + ", ".join(f"{1e3 * x['p99']:.2f}" for x in b['disks']) + " ms, median " + ", ".join(f"{1e3 * x['median']:.2f}" for x in b['disks']) + " ms")
    print(f"  D {1e3 * v['clocks_apart']:.2f} ms over {len(v['clocks'])} readings")
    print(f"  copies in the window: {c['owed']} owed, {c['stored']} stored, {c['missing']} missing, {c['too_late']} too late, {c['doubled']} doubled, {c['out_of_order']} out of order, {c['unowed']} not owed; before the window {l['owed']} owed, {l['stored']} stored")
    print(f"  replica knew {r['run']['standing_rows']} rows and {r['run']['standing_copies']} newest copies")
    print("  " + "\n  ".join(x for x in s if x.startswith("servers' CPU") or 'A SERVER ABOVE' in x))
