"""A stand-in of the kubectl of a pod, on the objects of the JSON file $WORLD.

Jobs and StatefulSets make their pods again, a claim stays while a pod with a node mounts it, a pod on a lost node goes by force alone, and a running
leading Job makes a new Job at each second call. As in a pod, --request-timeout turns kubectl away from the pod's own account."""
import fcntl
import json
import os
import random
import subprocess
import sys

WORLD = os.environ["WORLD"]
KINDS = {
    "jobs.batch": "Job", "statefulsets.apps": "StatefulSet", "deployments.apps": "Deployment", "pods": "Pod", "services": "Service",
    "configmaps": "ConfigMap", "secrets": "Secret", "persistentvolumeclaims": "PersistentVolumeClaim",
    "volumesnapshots.snapshot.storage.k8s.io": "VolumeSnapshot",
}
GROUPS = {"Job": "job.batch", "StatefulSet": "statefulset.apps", "Deployment": "deployment.apps", "VolumeSnapshot": "volumesnapshot.snapshot.storage.k8s.io"}


def key(x):
    return f"{GROUPS.get(x['kind'], x['kind'].lower())}/{x['name']}"


def tick(w, objects):
    """What the controllers do between two calls."""
    w["tick"] = w.get("tick", 0) + 1
    names = {key(x) for x in objects}
    for x in list(objects):
        if x["kind"] == "Pod" and x.get("owner") and x["owner"] not in names:
            x["deleting"] = True
        if x["kind"] == "Pod" and x.get("deleting") and x.get("node") != "lost":
            objects.remove(x)
    names = {key(x) for x in objects}
    for x in list(objects):
        if x["kind"] in ("Job", "StatefulSet", "Deployment") and x.get("running", x["kind"] != "Job"):
            if not any(p.get("owner") == key(x) for p in objects):
                objects.append({"kind": "Pod", "name": f"{x['name']}-{w['tick']}", "owner": key(x), "claims": x.get("claims", []), "node": "n1", "lead": x.get("lead")})
            if x["kind"] == "StatefulSet":
                objects.extend({"kind": "PersistentVolumeClaim", "name": c} for c in x.get("claims", []) if f"persistentvolumeclaim/{c}" not in names)
        if x.get("makes") and w["tick"] % 2 == 0:
            objects.append({"kind": "Job", "name": f"{x['makes']}{w['tick']}", "running": True})
    held = {c for p in objects if p["kind"] == "Pod" and p.get("node") for c in p.get("claims", [])}
    for x in list(objects):
        if x["kind"] == "PersistentVolumeClaim" and x.get("deleting") and x["name"] not in held:
            objects.remove(x)


def shown(x):
    status = {}
    if x.get("ended"):
        status["conditions"] = [{"type": "FailureTarget", "status": "True"}, {"type": x.get("how", "Complete"), "reason": x.get("reason"), "status": "True", "lastTransitionTime": x["ended"]}]
    spec = {"volumeName": f"pvc-of-{x['name']}"} if x["kind"] == "PersistentVolumeClaim" else {}
    return {"kind": x["kind"], "metadata": {"name": x["name"], "annotations": x.get("annotations", {})}, "spec": spec, "status": status}


def get(w, objects, args):
    if "/" not in args[0]:
        lead = "dispatch-loadtest/role=campaign-lead" in args
        found = [x for k in args[0].split(",") for x in objects if x["kind"] == KINDS[k] and (x.get("lead") or not lead)]
        if any(a.startswith("custom-columns=") for a in args):
            for x in found:
                print(x["kind"], x["name"], x.get("campaign", "<none>"), "map[" + " ".join(f"{k}:{v}" for k, v in x.get("labels", {}).items()) + "]", sep="   ")
            return 0
        print("\n".join(key(x) for x in found) if "name" in args else json.dumps({"items": [shown(x) for x in found]}))
        return 0
    kind, name = args[0].split("/")
    for x in objects:
        if x["kind"].lower() == kind.split(".")[0] and x["name"] == name:
            code = f"{WORLD}.{name}.code"
            if os.path.exists(code):
                x.update(running=False, ended="2027-01-01T00:00:00Z", how="Complete" if open(code).read().strip() == "0" else "Failed")
            print(json.dumps(shown(x)))
            return 0
    return 1


def delete(w, objects, args):
    names = [x for x in args if not x.startswith("--")]
    w.setdefault("deletes", []).append(names)
    for x in list(objects):
        if key(x) not in names or x.get("stuck"):
            continue
        if x["kind"] == "PersistentVolumeClaim" or x["kind"] == "Pod" and "--force" not in args:
            x["deleting"] = True
        else:
            objects.remove(x)
    return 0


def annotate(w, objects, args):
    mark, value = args[1].split("=", 1)
    for x in objects:
        if key(x).replace(".batch", "") == args[0]:
            x.setdefault("annotations", {})[mark] = value
    return 0


def create(w, objects, args):
    """Makes the instances' Job and runs its command; the first $WORLD.tool_fails of them fail."""
    job = json.load(sys.stdin)
    w["made"] = w.get("made", 0) + 1
    name = f"{job['metadata']['generateName']}{w['made']}"
    w["at_create"] = [key(x) for x in objects]
    objects.append({"kind": "Job", "name": name, "running": True})
    container = job["spec"]["template"]["spec"]["containers"][0]
    command = ["false"] if w["made"] <= w.get("tool_fails", 0) else [*container["command"][:-1], os.environ["TOOL"]]
    env = {**os.environ, **{e["name"]: e["value"] for e in container["env"]}, "DISPATCH_SCRATCH_WAIT": os.environ["TOOL_WAIT"]}
    subprocess.Popen(["bash", "-c", '"$@" >"$0.log" 2>&1; echo $? >"$0.code"', f"{WORLD}.{name}", *command], env=env, start_new_session=True,
                     stdin=subprocess.DEVNULL, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
    print(f"job.batch/{name}")
    return 0


def logs(w, objects, args):
    name = args[1].split("=")[1] if args[0] == "--selector" else args[0].split("/")[1]
    print(open(f"{WORLD}.{name}.log").read(), end="")
    return 0


def main(args):
    if args[:2] != ["--namespace", "loadtest"] or any(a.startswith("--request-timeout") for a in args):
        return "The connection to the server localhost:8080 was refused - did you specify the right host or port?"
    with open(f"{WORLD}.lock", "w") as lock:
        fcntl.flock(lock, fcntl.LOCK_EX)
        with open(f"{WORLD}.calls", "a") as calls:
            print(*args[2:5], file=calls)
        w = json.load(open(WORLD))
        w["calls"] = w.get("calls", 0) + 1
        tick(w, w["objects"])
        if random.Random(w["calls"]).random() < w.get("flaky", 0):
            code = "Unable to connect to the server"
        else:
            code = {"get": get, "delete": delete, "annotate": annotate, "create": create, "logs": logs}[args[2]](w, w["objects"], args[3:])
        with open(f"{WORLD}.new", "w") as new:
            json.dump(w, new)
        os.replace(f"{WORLD}.new", WORLD)
    return code


sys.exit(main(sys.argv[1:]))
