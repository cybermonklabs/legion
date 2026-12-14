import json, pathlib, subprocess
root = pathlib.Path('/legion/scratch/tmp/tester-newsctl.t7Frlo/control-preflight')
rows = []
for path in sorted(root.rglob("*.patch")):
    p = subprocess.run(["git","apply","--check",str(path)],cwd='/legion/scratch/tmp/tester-newsctl.t7Frlo/b2-source',capture_output=True,text=True)
    rows.append({"patch":str(path.relative_to(root)),"exit":p.returncode,"diagnostic":p.stderr.strip()})
pathlib.Path('/legion/scratch/tmp/tester-newsctl.t7Frlo/b2-control-preflight.json').write_text(json.dumps(rows,indent=2)+"\n")
print(json.dumps({"count":len(rows),"applies":sum(r["exit"]==0 for r in rows),"does_not_apply":[r for r in rows if r["exit"]!=0]},indent=2))
