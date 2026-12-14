import json, os, pathlib, subprocess, sys
os.set_blocking(1,True); os.set_blocking(2,True)
HEAD='b45ee4cd8a6f478df7ec434a263b486e38122e2c'; TREE='53b659a893b60ad9b7c3c6051dedaff2803b2df1'
def git(*a): return subprocess.check_output(["git",*a],text=True).strip()
if git("rev-parse","HEAD")!=HEAD or git("rev-parse","HEAD^{tree}")!=TREE or git("status","--porcelain"): raise ValueError("wrong or dirty source")
print("SOURCE",HEAD,"TREE",TREE,flush=True)
out=pathlib.Path("/work/artifacts/designnews"); out.mkdir(parents=True,exist_ok=True)
cmd=["go","-C","packages/daemon","test","-json","-p=1","-count=1","-timeout=30m","-run","DesignNews","./internal/daemon/"]
print("COMMAND",json.dumps(cmd),flush=True)
p=subprocess.run(cmd,capture_output=True,text=True)
(out/"go-test.json").write_text(p.stdout); (out/"stderr.txt").write_text(p.stderr)
runs=set(); res={}
for l in p.stdout.splitlines():
    try: e=json.loads(l)
    except Exception: continue
    t=e.get("Test")
    if not t or "/" in t: continue
    if e.get("Action")=="run": runs.add(t)
    if e.get("Action") in ("pass","fail","skip"): res[t]=e["Action"]
for t in sorted(runs): print("TEST",t,res.get(t,"none"),flush=True)
print("EXIT",p.returncode,flush=True)
bad=[t for t in runs if res.get(t)!="pass"]
if p.returncode!=0 or not runs or bad or "DesignNews" not in " ".join(runs): raise ValueError("not qualified: "+repr(bad)+" exit "+str(p.returncode)+" "+p.stderr[-2000:])
if not all("DesignNews" in t for t in runs): raise ValueError("selector ran a test outside DesignNews")
print("DESIGNNEWS-QUALIFIED",HEAD,len(runs),flush=True)
