import base64, hashlib, json, os, pathlib, re, subprocess, zlib
os.set_blocking(1,True)
os.set_blocking(2,True)
HEAD="97f4ccf8342017bc60a275e8413faf623002bf0e"
TREE="3d3e0e1179d90f14124a57bced6ea763b842e495"
DATA=json.loads(zlib.decompress(base64.b64decode('eJy9WW1z2zYS/iuoxsmINUVZcpPeqJeZyI7T+BrHHtupP4geBSZXEmsKZAjQss71f79dAHzRW6w6mZtJIpIAnn17drFAHho8jYaCT0E2emzQuASp/uyeJzF8SOIQsguQMkrEBahDnmURyMOYR9O+CK+S7FZeKEgbLvvGqnMY5RJk/4CHemUxuz5XHcbAM9m3qy4n8B5HPkQh6rRueoH5LslvYghp7NtKnOG8KOAK305HCH+hkgxCHLjKIgXyU6ImkRgXGBcpBHrgIyhSKkhE2M+CCX4JlAXV44SEc1d1/LN7OIHgVp5DyqOs/y6LRgpCMqqY268mWyiurnikZ2WIezoTkH1MgttzFJ+F8ljJM4JCHBrWaw5ghGYcqwLzWMocDpM45jdJxtFESRLlx2QcCYkRu0gyJa3+pWMR7B2HaSK0j+QEJH6plJOno77QwLUF64bPgYfHgkgxipPZaYaDpa3iswgmXIwhNKv+AEjJostoCmscImvhsqG+QvccY5wwZMWCIx5MDjWqDmlt+bE8FaCVOroDUS6gv5BV8z7CmAfzqyiDsyy5gcY1zpNEjKVsQPCDuXXbSTTOtF79MCRHfYLZJUcOondPoizD0GXReFyZvnbtFZ8f8OD2XZakdQytQKpV6eEDzuBjYJidvvBFNE0xeqyJz8pvgAiSEBnb/ksmwm+Yj6OpKh4FqPZEqXT5Xf+DhC8nSvQzyOKNRhCVXh0S2m6zPgsjmSaSFGQfLi/PmNawx5IbCdkdMDVBHQOV85jF2qHsPxenn1wmEsU4C5G96GqcxRWLxgK9Kxncq4yzW5hLzxejXARsi/A0FfvZ6uddOuyBNMbohzFkLhviH9Z7wwS6khKYNMuaymWqfDtNyfXy4ZEsUxGxg1ZkpTxNGFpjUfU8UpKmkZbNjM8YOdw757MTjCmGx2UzLhTzPE+qDFVzGBALjHq+uuMZOuovLBtsytOBmXO9hGGmRiNaSrL08GcxxYo44TFJddlLg+L8pif9hJZGcSHEVxmoPBM0ZL48mp8xhgDxpvwWmoNrI9xley4GSjQtoGOmYiGhgGiPUEoVWpciCOsNkjEFETbxxaXpzoI4wyWPqgzNcFa/kq+c0tyf7NDRVySPwdQTVuxCYntH5NZR028QuzR32Is76/0Xdz7mWwWwoJXFQH/Ru/5YuZpwmkvhaH55ePziuMxvaJIQtN+YmMriN2wE3ixEQHnvuUIbMIMwG2ZIWZZhOUTe8yAATLgQU2GKcBgAZqCYBEw4p9RJeVimEQCmqZq3zJyWDQLuPwp5iphUC0O7zGTbeTKrCIqFH2JWBHozXaOal5X3AeIUs8WpKJsR6OBZPKWlG1haeAnHFkOEkMRIvZRWaR2Xl1HsX0hMTgx8aJ0oCwKEFCVtvVtBrWMD8RyLBY5XVNfWluKWyIGDFH8qE4YJ0hRz85LpzRnCIVclNZbNXrKgZ+lqta2cUer4WJLChhjSeL4pxoDFWUhgPxeV3Tu3n0zjQNXxyZijzQWQd4j1mmwgPO9CcZXL0z82RKNHoXgha+YswNReD5JwjmikdNNZif6CwxeWHMzRpuZT2biBaU843Mq/QTkk3WxVJHWwuVZf0wZRqGhxqkRsWhkEOaipeb1ARZ3qpW5rvbfqLq0s1gzSdHCtfbHQEh9hiZhbBzzQSA/9xIumlWTYLqRnONyiMfqsm/IeC+jnMrkFbJCbGt5dBMAYlB1/j6ksh0d3SZzSO/gaWclMPCmqWOxsD4t8gfBJYOycYphiH6jRN1ih3ZuaDnjdAaLWF7jMQmM0dGh0zxjqeoJFf7vVjt2HqFiZ9Z5tXnUF1J+hnrAloa00W4ZICSTRrmb4ElBply16cI9nFWU11ZWP+GQlcM0suyMfixDu31O1WYR0bR+E1XOVgabeOEh+3KoemN13ca5nHUGbZqFD+e2xKkGowr/Z3tosXjWaxYlUNnuWQZcaAFPrFy0ZcHVd1T7UkUwhz5dY+sPff+tBza+FUfPFDpeMWphSfd3CIl0KdsuGxsRz2S69b1WfnW9sFyjhrsN+P7pknE6MTM2SViHrrsvOPl+SAGrtuQom5/A1xyRboKmu/yegJkn4OyhKpDYeRdp3nbYOvWz7jV39tIsjtD22ynLnUjXW5YPopJOu6xgixmvyRG5OD1pQhmzvumQN+rlexSgQC1M7a6baarEmpdBTtLrMozqUs9m71olpXjv4y/4aa9x6889FUaZrG0RvtaY/PF3/jEZ+47EomejxAHlFeKE+09sFp2Rl//DkiGKhDcKQdJwnOFOZ+P/jiVGq7GpoW/5RsoHuAtZJtVzbrgOq0cYA1nqg7Zsfu5uDIAv36jWaMKsCXetJBtfbdiX1w+dtJELbLD7RvmvJ2LSoeQq6Y3lJa5/RymuROuu06z2K+dDGfGivgao09BWdbiKRw7eawkK5lM/jhIdaP7+BQ0v9IL2kGdxFSS6HW3aJq0aQ46yk5x/b16n80r48w6uaLLiB1vbHWt+JmdtlaXVrZnikq5ORuNSNdp1tQApPmrNqHWvVxwi6VyjNIMbcrSnd2aR0558o3dmgdOd7lO4uKr0SC7+Ri7JxMhdXtSJWqLwYrlqDX4gvGn1KDpvlC9woLkvQYbu79YsK7UIkSndNAVpRRBcj20PQTQTu+sxmXN1HWhMCLmoR/qELS11n9cXnQ8O4uJWIeE63kWE0GrFWaxwpxtv2alK2Qdwl83ZErbXgcbso1boI6+Qf1pPfGyfs5jsW+6LVan2XeB+du/udOrx9y1q//vLK/ZXt0s9r9vatL5iNPrPZOnSLqqDuvaN7wJ4ZNwUUc6/oMPvFzvTVLFITZs8ddEsk6Ya3VVwcRFjOM310T1hNHdvIFWoxc9YZYjl0NTndoq10zZEIGUG96BDbiJT2ifLOwin1IOrFdNe00+n1SE2X5Z7Byr0SLfcsXu7VEXFm7R6kghxlyZTlQtC2vdM1uAPMuZ392vMvtedXvR6dHoAL/foah6IprubTVP13cO2Qf/LmM010DMntNVxrqq/r/zm3dePenhZ3+bLd3eu+7nT39jv/2u/svR6u0mZ4My9C5uWpJ7/G21DwR8jZOmN+jLAtk+vHCKM87Oztu6/YLv3smzxkDLD7iEa/6efi7hdm9E4jOzv41ArwAKKwPJr/q2ELogwvbAtsExDf8zSkJfgUYqLQk2CriiI2Y9TKAQ8m+pYRMPlznE4HZ70/rRHWdFAp7OL/Bz63je4=')))
out=pathlib.Path("/work/artifacts/role-holders-97")
out.mkdir(parents=True,exist_ok=True)
def git(*args):
    return subprocess.check_output(["git",*args],text=True).strip()
def events_of(text):
    rows=[json.loads(line) for line in text.splitlines() if line.startswith("{")]
    if not rows:
        raise ValueError("empty test output")
    return rows
try:
    events_of("")
except ValueError:
    print("EMPTY-OUTPUT-CONTROL refused",flush=True)
else:
    raise ValueError("empty test output accepted")
if git("rev-parse","HEAD")!=HEAD or git("rev-parse","HEAD^{tree}")!=TREE or git("status","--porcelain"):
    raise ValueError("wrong or dirty source")
if not os.environ.get("DISPATCH_TEST_DATABASE_URL"):
    raise ValueError("Postgres test DSN absent")
print("SOURCE",HEAD,"TREE",TREE,flush=True)
receipt={"head":HEAD,"tree":TREE,"positive":{},"controls":{}}
def run(label,package,pattern,positive,names=None,fragment=None):
    cmd=["go","test","-count=1","-json","-p=1","-parallel=1","-timeout=30m","-run",pattern,package]
    print("COMMAND",label,json.dumps(cmd),flush=True)
    with (out/(label+".jsonl")).open("w") as stream:
        p=subprocess.run(cmd,cwd="packages/envoy",stdout=stream,stderr=subprocess.STDOUT,env={**os.environ,"GOMAXPROCS":"2"})
    text=(out/(label+".jsonl")).read_text()
    (out/(label+".process.json")).write_text(json.dumps({"exit":p.returncode})+"\n")
    events=events_of(text)
    if any(e.get("Action") in ("skip","build-fail") for e in events) or re.search(r"(?m)^panic:|\[build failed\]|\[setup failed\]",text):
        raise ValueError(label+": skip/build/panic")
    wanted="pass" if positive else "fail"
    if (positive and p.returncode!=0) or (not positive and p.returncode!=1):
        raise ValueError(label+": wrong exit "+str(p.returncode))
    for name in names or []:
        if sum(e.get("Test")==name and e.get("Action")=="run" for e in events)!=1 or sum(e.get("Test")==name and e.get("Action")==wanted for e in events)!=1:
            raise ValueError(label+": missing test outcome "+name)
    if positive and any(e.get("Action")=="fail" for e in events):
        raise ValueError(label+": failed positive")
    if fragment and fragment not in text:
        raise ValueError(label+": missing consumer assertion "+fragment)
    rows=[e["Test"] for e in events if e.get("Test") and e.get("Action")==wanted]
    if not rows:
        raise ValueError(label+": no test result")
    result={"command":cmd,"exit":p.returncode,"rows":rows}
    receipt["positive" if positive else "controls"][label]=result
    (out/"receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
    print("QUALIFIED",label,"exit",p.returncode,"rows",len(rows),flush=True)
    for e in events:
        if e.get("OutputType")=="error" or (e.get("Test")=="TestTesterRoleHolderLegacyWireProbe" and e.get("Action")=="output" and "wire_probe_test.go:" in e.get("Output","")):
            print(e["Output"].strip(),flush=True)
    return result
store_pattern="^("+"|".join(DATA["store_names"])+")$"
run("store-positive","./internal/dispatch/store",store_pattern,True,DATA["store_names"])
probe=pathlib.Path("packages/envoy/internal/dispatch/api/zz_tester_role_wire_probe_test.go")
if probe.exists():
    raise ValueError("probe path already exists")
(out/"wire-probe.go.txt").write_text(DATA["probe"])
try:
    probe.write_text(DATA["probe"])
    api_pattern="^("+"|".join(DATA["api_names"])+")$"
    run("api-positive","./internal/dispatch/api",api_pattern,True,DATA["api_names"])
finally:
    probe.unlink()
run("v2-tour-replays","./internal/dispatch/api","^TestV2RouteTour$/^replays$",True,["TestV2RouteTour","TestV2RouteTour/replays"])
for label,package,name,fragment in [
 ("legacy-only","./internal/dispatch/api","TestV2RoleHolderSessionSetCarriesClaimAndWorksStep","want the three holders by session with the keyed tester working the step"),
 ("missing-mirror","./internal/dispatch/store","TestTheBySessionMigrationAddsTheNewTableAndMirrorTrigger","the trigger mirrored the release before's insert as role")]:
    if git("status","--porcelain"):
        raise ValueError("dirty before "+label)
    patch=out/(label+".patch")
    patch.write_text(DATA["patches"][label])
    subprocess.run(["git","apply","--check",str(patch)],check=True)
    subprocess.run(["git","apply",str(patch)],check=True)
    try:
        run(label,package,"^"+name+"$",False,[name],fragment)
    finally:
        subprocess.run(["git","apply","-R",str(patch)],check=True)
        if git("status","--porcelain"):
            raise ValueError("not restored after "+label)
        receipt["restored_after_"+label]=True
        (out/"receipt.json").write_text(json.dumps(receipt,indent=2)+"\n")
print("ROLE-HOLDERS-97-QUALIFIED",HEAD,flush=True)
