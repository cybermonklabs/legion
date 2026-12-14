import os as _os
_os.set_blocking(1,True)
_os.set_blocking(2,True)
import base64, hashlib, json, os, pathlib, re, subprocess, sys, zlib
HEAD = "0307131bccaf9e9a236aee9e0901a2fb2acbaa78"
TREE = "064bc913e1c3c7ff950015098f4f2017931d47fc"
GROUP = 'b2-parallel'
SPEC_DATA = 'eJylk1tzm0gQhf+KSrWP6zUgIZtU7QMQCSHJWlsXbqnENTcB0TAQZhCCrfz3zGAn3n1LJS9C093n68Op4cO/4xyP343GFagBpYTeoBtGCOY3NSnKC8HjP0djTuoL4XLqw/hy831QNSrr7fhRns85G2Bp+SwIF8MIQGeQvqr/us2ZIDUD9BYDyWe3g6xumFJ9OkjNISPzKygqSh4pYLuGcV/wA+Bnbot/GDnkBflDccm1IkgQ/HwCOR3gP6keNv5Q8wYqp4O9/zUEqFPyUv818qkGaUHYKwKNuCTK+giSU1mTERxVgHN5zgUflS2TfVLxdwOjAgJlz3A2VakkHi2S3BabEFfYdbLNxMliQ2SJEfQbY5cloX6BuVVBtqOoMDPoWuc4DAQ0phfsLXow2Z6wF/TYNRnsnPy39G0pNnstjfdWG4fbOg4xRd3bPAhNLYlWTRy2l8RbUBhazWayy5Ah+mgi+ZOnJjHu1+uO177nX5C3+AyMBUuih7d5gzZyXweLBf+PPy2OtjXSLcnfapsCX9yzY/uu1m+71vBdrp4Tf+7Ybm6vpNenOFpl0LtS6KaVqqHcnj3unSaJ8PGFtaqSLtM2rlPE4bVP9ue1b9NOsitcBAviLQSS+qN3zWCuGFwyTEq84PPac3Tk7TLsHVOk+vTVX+f0SfSUwiKgyfIhfdzbjEw05i9xKXOhvkd7NAmo/15LV+/naRyaZ3+p8uHDbNzhVPqRHgQlP/xYbRKayzja0fXSKeUeujnTwRsMA5kVbZLu++yiUNkdVdaubfleosPioYw6+wtStfmWxyEVcq96717Oti/7xUH9X++dO5WVG9LCX25l1nYz3IHOzqS/PO789LRs04Hlmi2QvWSvepK1XFWwQCXyMsk7NvtQb6EXCOldk/eCSfb96XXnhjnSx5b67tzyZQ6kLf9WH3XRCCDykj3zDBjmTF3/qWWZd8Z0hoA5nUkSNOTPPdLQDGMwQ7M7aN5pxolAiCwdTwnRia5Np7qG4T1BiIy/fvwGb1ip2A=='
RUNNER_DATA = 'aW1wb3J0IGJhc2U2NCwganNvbiwgb3MsIHBhdGhsaWIsIHJlLCBzdWJwcm9jZXNzLCBzeXMKCnNwZWMgPSBqc29uLmxvYWRzKHBhdGhsaWIuUGF0aChzeXMuYXJndlsxXSkucmVhZF90ZXh0KCkpCmxvZ19kaXIgPSBwYXRobGliLlBhdGgoJy93b3JrL291dC9sb2dzJykKbG9nX2Rpci5ta2RpcihwYXJlbnRzPVRydWUsIGV4aXN0X29rPVRydWUpCnVuY2F1Z2h0ID0gMAoKZm9yIGMgaW4gc3BlYzoKICAgIGNpZCA9IGNbJ2lkJ10KICAgIHBmaWxlID0gcGF0aGxpYi5QYXRoKCcvd29yay90bXAnKSAvIGYie2NpZH0ucGF0Y2giCiAgICBwZmlsZS53cml0ZV9ieXRlcyhiYXNlNjQuYjY0ZGVjb2RlKGNbJ3BhdGNoX2I2NCddKSkKICAgIHN0ID0gc3VicHJvY2Vzcy5ydW4oWydnaXQnLCAnc3RhdHVzJywgJy0tcG9yY2VsYWluJ10sIGNhcHR1cmVfb3V0cHV0PVRydWUsIHRleHQ9VHJ1ZSkKICAgIGlmIHN0LnN0ZG91dC5zdHJpcCgpOgogICAgICAgIHByaW50KGYiQ1RMIHtjaWR9IERJUlRZLUJFRk9SRToge3N0LnN0ZG91dC5zdHJpcCgpWzoyMDBdfSIsIGZsdXNoPVRydWUpCiAgICAgICAgdW5jYXVnaHQgKz0gMQogICAgICAgIGNvbnRpbnVlCiAgICBhcCA9IHN1YnByb2Nlc3MucnVuKFsnZ2l0JywgJ2FwcGx5Jywgc3RyKHBmaWxlKV0sIGNhcHR1cmVfb3V0cHV0PVRydWUsIHRleHQ9VHJ1ZSkKICAgIGlmIGFwLnJldHVybmNvZGUgIT0gMDoKICAgICAgICBwcmludChmIkNUTCB7Y2lkfSBBUFBMWS1GQUlMOiB7YXAuc3RkZXJyLnN0cmlwKClbOjMwMF19IiwgZmx1c2g9VHJ1ZSkKICAgICAgICB1bmNhdWdodCArPSAxCiAgICAgICAgY29udGludWUKICAgIG91dF90ZXh0ID0gIiIKICAgIHJjID0gLTEKICAgIHRyeToKICAgICAgICBpZiBjWydraW5kJ10gPT0gJ2dvX2J1aWxkJzoKICAgICAgICAgICAgY21kID0gWydnbycsICctQycsICdwYWNrYWdlcy9kYWVtb24nLCAnYnVpbGQnLCAnLi8uLi4nXQogICAgICAgIGVsc2U6CiAgICAgICAgICAgIGNtZCA9IFsnZ28nLCAnLUMnLCAncGFja2FnZXMvZGFlbW9uJywgJ3Rlc3QnLCAnLXA9MScsICctY291bnQ9MScsICctdicsICctdGltZW91dCcsICczMG0nLCAnLXJ1bicsIGNbJ3J1biddXSArIGNbJ3BhY2thZ2VzJ10KICAgICAgICByID0gc3VicHJvY2Vzcy5ydW4oY21kLCBjYXB0dXJlX291dHB1dD1UcnVlLCB0ZXh0PVRydWUpCiAgICAgICAgcmMgPSByLnJldHVybmNvZGUKICAgICAgICBvdXRfdGV4dCA9IChyLnN0ZG91dCBvciAnJykgKyAnXG4nICsgKHIuc3RkZXJyIG9yICcnKQogICAgICAgIChsb2dfZGlyIC8gZiJjdGwte2NpZH0ub3V0Iikud3JpdGVfdGV4dChvdXRfdGV4dCkKICAgIGZpbmFsbHk6CiAgICAgICAgcmV2ID0gc3VicHJvY2Vzcy5ydW4oWydnaXQnLCAnYXBwbHknLCAnLVInLCBzdHIocGZpbGUpXSwgY2FwdHVyZV9vdXRwdXQ9VHJ1ZSwgdGV4dD1UcnVlKQogICAgICAgIGRxID0gc3VicHJvY2Vzcy5ydW4oWydnaXQnLCAnZGlmZicsICctLXF1aWV0J10pCiAgICAgICAgc3QyID0gc3VicHJvY2Vzcy5ydW4oWydnaXQnLCAnc3RhdHVzJywgJy0tcG9yY2VsYWluJ10sIGNhcHR1cmVfb3V0cHV0PVRydWUsIHRleHQ9VHJ1ZSkKICAgICAgICByZXN0b3JlZCA9IChyZXYucmV0dXJuY29kZSA9PSAwIGFuZCBkcS5yZXR1cm5jb2RlID09IDAgYW5kIG5vdCBzdDIuc3Rkb3V0LnN0cmlwKCkpCiAgICAjIElkZW50aWNhbCBtdXRhdGlvbnMgc2hhcmUgb25lIGFwcGxpY2F0aW9uIGFuZCB0aGUgdW5pb24gb2YgdGhlaXIgb3JpZ2luYWwgc2VsZWN0b3JzLgogICAgIyBFYWNoIGxvZ2ljYWwgY29udHJvbCBzdGlsbCBoYXMgdG8gZmFpbCBpdHMgb3duIGV4YWN0IHRhcmdldCBhbmQgc2VtYW50aWMgYXNzZXJ0aW9uLgogICAgZm9yIGMgaW4gYy5nZXQoJ2xvZ2ljYWxfY29udHJvbHMnLCBbY10pOgogICAgICAgIGNpZCA9IGNbJ2lkJ10KICAgICAgICAobG9nX2RpciAvIGYiY3RsLXtjaWR9Lm91dCIpLndyaXRlX3RleHQob3V0X3RleHQpCiAgICAgICAgbWlzc2luZ19mcmFnbWVudHMgPSBbcyBmb3IgcyBpbiBjLmdldCgnZXhwZWN0ZWRfZnJhZ21lbnRzJywgW10pIGlmIHMgbm90IGluIG91dF90ZXh0XQogICAgICAgIGlmIGNbJ2tpbmQnXSA9PSAnZ29fYnVpbGQnOgogICAgICAgICAgICBvayA9IChyYyAhPSAwIGFuZCAnaW50ZXJuYWwvYWRtaXQvYWRtaXQuZ28nIGluIG91dF90ZXh0IGFuZCAnUHVsbFJlcXVlc3QnIGluIG91dF90ZXh0IGFuZCAndW5kZWZpbmVkJyBpbiBvdXRfdGV4dCBhbmQgbm90IG1pc3NpbmdfZnJhZ21lbnRzIGFuZCByZXN0b3JlZCkKICAgICAgICAgICAgcHJpbnQoZiJDVEwge2NpZH0ga2luZD1nb19idWlsZCByYz17cmN9IGNhdWdodD17b2t9IG1pc3NpbmdfZnJhZ21lbnRzPXttaXNzaW5nX2ZyYWdtZW50c30gcmVzdG9yZWQ9e3Jlc3RvcmVkfSIsIGZsdXNoPVRydWUpCiAgICAgICAgICAgIGZvciBsbiBpbiBvdXRfdGV4dC5zcGxpdGxpbmVzKCk6CiAgICAgICAgICAgICAgICBpZiAnYWRtaXQuZ28nIGluIGxuIG9yICdQdWxsUmVxdWVzdCcgaW4gbG46CiAgICAgICAgICAgICAgICAgICAgcHJpbnQoZiIgIGJ1aWxkOiB7bG5bOjM1MF19IiwgZmx1c2g9VHJ1ZSkKICAgICAgICBlbHNlOgogICAgICAgICAgICBidWlsZF9mYWlsID0gKCdbYnVpbGQgZmFpbGVkXScgaW4gb3V0X3RleHQgb3IgJ1tzZXR1cCBmYWlsZWRdJyBpbiBvdXRfdGV4dCkKICAgICAgICAgICAgcGFuaWMgPSBib29sKHJlLnNlYXJjaChyJ15wYW5pYzonLCBvdXRfdGV4dCwgcmUuTSkpCiAgICAgICAgICAgIHNraXBwZWQgPSBib29sKHJlLnNlYXJjaChyJy0tLSBTS0lQOnxcW25vIHRlc3QgZmlsZXNcXScsIG91dF90ZXh0KSkKICAgICAgICAgICAgZmFpbGVkX2FsbCA9IHJlLmZpbmRhbGwocideXHMqLS0tIEZBSUw6IChcUyspJywgb3V0X3RleHQsIHJlLk0pCiAgICAgICAgICAgIG1pc3NpbmdfZXhwID0gW3QgZm9yIHQgaW4gY1snZXhwZWN0ZWRfZmFpbCddIGlmIHQgbm90IGluIGZhaWxlZF9hbGxdCiAgICAgICAgICAgIG1pc3Npbmdfc3ViID0gW3MgZm9yIHMgaW4gY1snZXhwZWN0ZWRfc3VidGVzdHMnXSBpZiBzIG5vdCBpbiBmYWlsZWRfYWxsXQogICAgICAgICAgICBtaXNzaW5nX3RhcmdldHMgPSBbcyBmb3IgcyBpbiBjLmdldCgnZXhwZWN0ZWRfdGFyZ2V0cycsIFtdKSBpZiBzIG5vdCBpbiBmYWlsZWRfYWxsXQogICAgICAgICAgICBvayA9IChyYyAhPSAwIGFuZCBub3QgYnVpbGRfZmFpbCBhbmQgbm90IHBhbmljIGFuZCBub3Qgc2tpcHBlZCBhbmQgbm90IG1pc3NpbmdfZXhwIGFuZCBub3QgbWlzc2luZ19zdWIgYW5kIG5vdCBtaXNzaW5nX3RhcmdldHMgYW5kIG5vdCBtaXNzaW5nX2ZyYWdtZW50cyBhbmQgcmVzdG9yZWQpCiAgICAgICAgICAgIHByaW50KGYiQ1RMIHtjaWR9IHJjPXtyY30gY2F1Z2h0PXtva30gYnVpbGRfZmFpbD17YnVpbGRfZmFpbH0gcGFuaWM9e3BhbmljfSBza2lwcGVkPXtza2lwcGVkfSBtaXNzaW5nX2V4cD17bWlzc2luZ19leHB9IG1pc3Npbmdfc3ViPXttaXNzaW5nX3N1Yn0gbWlzc2luZ190YXJnZXRzPXttaXNzaW5nX3RhcmdldHN9IG1pc3NpbmdfZnJhZ21lbnRzPXttaXNzaW5nX2ZyYWdtZW50c30gcmVzdG9yZWQ9e3Jlc3RvcmVkfSIsIGZsdXNoPVRydWUpCiAgICAgICAgICAgIGZvciBsbiBpbiBvdXRfdGV4dC5zcGxpdGxpbmVzKCk6CiAgICAgICAgICAgICAgICBpZiByZS5zZWFyY2gocideXHMqLS0tIEZBSUw6ICcsIGxuKToKICAgICAgICAgICAgICAgICAgICBwcmludChmIiAgZmFpbDoge2xuLnN0cmlwKClbOjMwMF19IiwgZmx1c2g9VHJ1ZSkKICAgICAgICAgICAgIyBQcmludCBhc3NlcnRpb24gbGluZXMgKHNraXBwaW5nIG5vaXN5IGpzb24gbG9ncyBhbmQgaGVhbHRoeikKICAgICAgICAgICAgYXNzZXJ0cyA9IFtsbi5zdHJpcCgpIGZvciBsbiBpbiBvdXRfdGV4dC5zcGxpdGxpbmVzKCkgaWYgcmUuc2VhcmNoKHInX3Rlc3RcLmdvOlxkKzonLCBsbikgYW5kICcidGltZSInIG5vdCBpbiBsbiBhbmQgJ2Fuc3dlcmVkIC9oZWFsdGh6JyBub3QgaW4gbG4gYW5kICdkYWVtb25fdGVzdC5nbzoxNDMxJyBub3QgaW4gbG4gYW5kICd0YXNrc19yaWdfdGVzdC5nbzoyNTMnIG5vdCBpbiBsbl0KICAgICAgICAgICAgZm9yIGxuIGluIGFzc2VydHNbOjEyXToKICAgICAgICAgICAgICAgIHByaW50KGYiICBhc3NlcnQ6IHtsbls6MzgwXX0iLCBmbHVzaD1UcnVlKQogICAgICAgIGlmIG5vdCBvazoKICAgICAgICAgICAgdW5jYXVnaHQgKz0gMQoKcHJpbnQoZiJDVExTLVVOQ0FVR0hUIHt1bmNhdWdodH0iLCBmbHVzaD1UcnVlKQpzeXMuZXhpdCgwIGlmIHVuY2F1Z2h0ID09IDAgZWxzZSAxKQo='
out = pathlib.Path("/work/artifacts") / GROUP
out.mkdir(parents=True, exist_ok=True)
def git(*args):
    return subprocess.check_output(["git",*args],text=True).strip()
def load_specs(data):
    rows=json.loads(zlib.decompress(base64.b64decode(data)))
    if not rows:
        raise ValueError("empty control matrix")
    for c in rows:
        if hashlib.sha256(base64.b64decode(c["patch_b64"])).hexdigest()!=c["mutation_sha256"]:
            raise ValueError("mutation hash mismatch: "+c["id"])
    return rows
try:
    load_specs(base64.b64encode(zlib.compress(b"[]")).decode())
except ValueError as e:
    print("EMPTY-MATRIX-CONTROL refused:",str(e),flush=True)
else:
    raise ValueError("empty matrix accepted")
spec=load_specs(SPEC_DATA)
if git("rev-parse","HEAD")!=HEAD or git("rev-parse","HEAD^{tree}")!=TREE or git("status","--porcelain"):
    raise ValueError("wrong or dirty source")
print("SOURCE",HEAD,"TREE",TREE,"GROUP",GROUP,flush=True)
(out/"matrix.json").write_text(json.dumps(spec,indent=2)+"\n")
selected={}
for c in spec:
    if c["kind"]=="go_build":
        continue
    names=set(re.findall(r"Test[A-Za-z0-9_]+",c["run"]))
    if not names:
        raise ValueError("no positive target for "+c["id"])
    for package in c["packages"]:
        selected.setdefault(package,set()).update(names)
positive={}
for package,names in sorted(selected.items()):
    pattern="^("+"|".join(sorted(names))+")$"
    cmd=["go","-C","packages/daemon","test","-p=1","-parallel=1","-count=1","-json","-timeout=20m","-run",pattern,package]
    print("POSITIVE-COMMAND",json.dumps(cmd),flush=True)
    p=subprocess.run(cmd,capture_output=True,text=True)
    text=p.stdout+"\n"+p.stderr
    (out/("positive-"+package.strip("./").replace("/","-")+".jsonl")).write_text(text)
    events=[json.loads(line) for line in text.splitlines() if line.startswith("{")]
    if p.returncode!=0 or not events or any(e.get("Action") in ("skip","fail","build-fail") for e in events):
        print(text,flush=True)
        raise ValueError("positive package failed: "+package)
    for name in sorted(names):
        runs=sum(e.get("Action")=="run" and e.get("Test")==name for e in events)
        passes=sum(e.get("Action")=="pass" and e.get("Test")==name for e in events)
        if (runs,passes)!=(1,1):
            raise ValueError("positive missing or repeated: "+name+" "+repr((runs,passes)))
    positive[package]={"command":cmd,"exit":p.returncode,"tests":sorted(names),"rows":[e["Test"] for e in events if e.get("Action")=="pass" and e.get("Test")]}
    (out/"positive-receipt.json").write_text(json.dumps({"head":HEAD,"tree":TREE,"packages":positive},indent=2)+"\n")
    print("POSITIVE-QUALIFIED",package,len(names),"named tests",flush=True)
runner=base64.b64decode(RUNNER_DATA).decode().replace("pathlib.Path('/work/out/logs')","pathlib.Path("+repr(str(out/"logs"))+")")
runner_path=pathlib.Path("/work/tmp")/(GROUP+"-runner.py")
runner_path.write_text(runner)
command=[sys.executable,str(runner_path),str(out/"matrix.json")]
print("CONTROLS-COMMAND",json.dumps(command),flush=True)
p=subprocess.run(command,env={**os.environ,"GOMAXPROCS":"2"})
restored=not git("status","--porcelain") and git("rev-parse","HEAD")==HEAD
(out/"receipt.json").write_text(json.dumps({"head":HEAD,"tree":TREE,"positive":positive,"control_exit":p.returncode,"physical_controls":[c["id"] for c in spec],"restored":restored},indent=2)+"\n")
if p.returncode!=0 or not restored:
    raise ValueError("matrix incomplete: "+str(p.returncode)+" restored="+str(restored))
print("MATRIX-QUALIFIED",GROUP,HEAD,flush=True)
