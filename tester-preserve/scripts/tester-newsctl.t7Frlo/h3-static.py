import os, subprocess, json, pathlib
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD='0307131bccaf9e9a236aee9e0901a2fb2acbaa78'
TREE='064bc913e1c3c7ff950015098f4f2017931d47fc'
out=pathlib.Path("/work/artifacts/static-h3"); out.mkdir(parents=True,exist_ok=True)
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
print("STATIC-H3-QUALIFIED",HEAD,flush=True)
