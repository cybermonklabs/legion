import os, subprocess, json, pathlib
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD='b45ee4cd8a6f478df7ec434a263b486e38122e2c'
TREE='53b659a893b60ad9b7c3c6051dedaff2803b2df1'
out=pathlib.Path("/work/artifacts/static-h5"); out.mkdir(parents=True,exist_ok=True)
def git(*a): return subprocess.check_output(["git",*a],text=True).strip()
if git("rev-parse","HEAD")!=HEAD or git("rev-parse","HEAD^{tree}")!=TREE or git("status","--porcelain"):
    raise ValueError("wrong or dirty source")
print("SOURCE",HEAD,"TREE",TREE,flush=True)
res={}
for label,cmd,cwd in [("go-build",["go","build","./..."],"packages/daemon"),("bun-install",["bun","install","--frozen-lockfile"],"."),("pi-shared-typecheck",["bun","run","typecheck"],"packages/pi-shared")]:
    print("CHECK-BEGIN",label,json.dumps(cmd),"in",cwd,flush=True)
    p=subprocess.run(cmd,cwd=cwd,capture_output=True,text=True,env={**os.environ,"GOMAXPROCS":"2"})
    (out/(label+".out")).write_text(p.stdout+p.stderr)
    print((p.stdout+p.stderr)[-3000:],flush=True)
    print("CHECK-END",label,"exit=%d"%p.returncode,flush=True)
    res[label]=p.returncode
(out/"receipt.json").write_text(json.dumps({"head":HEAD,"tree":TREE,"exits":res},indent=2))
if any(res.values()):
    raise SystemExit(1)
print("STATIC-H5-QUALIFIED",HEAD,flush=True)
