"""campaign-end-test.py GROUP: runs the Job that end-job.sh prints, its real command and environment, against stand-ins of kubectl, of Cloud SQL's API and of
the scratch-instance tool. The cases of a group run side by side; it ends with 1 where one of them fails."""
import concurrent.futures
import datetime
import fcntl
import http.server
import json
import os
import re
import signal
import subprocess
import sys
import tempfile
import threading
import time

HERE = os.path.dirname(os.path.abspath(__file__))
OURS = "c9502"
RUN = f"{OURS}-d1-w1-r1"
CASES = {}


def utc(at):
    return datetime.datetime.fromtimestamp(at, datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ")


class CloudSql(http.server.BaseHTTPRequestHandler):
    """An instance goes two lists after its delete; one marked late is missing until a list held none of the campaign's; one marked large keeps its machine."""

    def log_message(self, *args):
        pass

    def answer(self):
        s = self.server
        name = self.path.removeprefix("/instances").strip("/")
        code, body = 200, {"name": "operation"}
        asked = json.loads(self.rfile.read(int(self.headers.get("Content-Length") or 0)) or "{}")
        s.calls.append(f"{self.command} {name}")
        if not name:
            body = self.list()
        elif name not in s.instances or self.command == "DELETE" and s.instances[name]["state"] != "RUNNABLE":
            code, body = 409, {}
        elif self.command == "DELETE":
            s.instances[name].update(state="PENDING_DELETE", lists=2)
        elif "tier" in asked and s.instances[name].get("large"):
            code, body = 400, {}
        elif "tier" in asked:
            s.instances[name]["settings"]["tier"] = asked["tier"]
        raw = json.dumps(body).encode()
        self.send_response(code)
        self.send_header("Content-Length", str(len(raw)))
        self.end_headers()
        self.wfile.write(raw)

    def list(self):
        s = self.server
        s.lists += 1
        for i in list(s.instances.values()):
            if i["state"] == "PENDING_DELETE" and i["lists"] == 0:
                del s.instances[i["name"]]
            elif i["state"] == "PENDING_CREATE" and i["lists"] == 0:
                i["state"] = "RUNNABLE"
            elif i["state"] != "RUNNABLE":
                i["lists"] -= 1
        items = [i for i in s.instances.values() if s.empty or not i.get("late")]
        s.empty = s.empty or not any(re.match(rf"scratch-(prepared-)?{OURS}-", i["name"]) for i in items)
        return {"items": items, "warnings": [{"code": "REGION_UNREACHABLE"}] if s.lists <= s.partial else []}

    do_GET = do_PATCH = do_DELETE = answer


def instance(name, **more):
    return {"name": name, "state": "RUNNABLE", "settings": {"protected": True}, **more}


def objects(kind, *names, **more):
    return [{"kind": kind, "name": n, **more} for n in names]


def campaign(lead, labelled, ready, prepare):
    claim = f"{RUN}-nats-js-{RUN}-nats-0"
    return [
        *objects("Job", f"{OURS}-lead", lead=labelled, **lead),
        *objects("Pod", f"{OURS}-lead-x", lead=labelled, owner=f"job.batch/{OURS}-lead", node="n1", claims=[f"{OURS}-records"]),
        *objects("Job", RUN, f"{RUN}-end", f"migrate-{RUN}-dispatch", running=True),
        *objects("Job", f"{OURS}-d1-c1", **prepare, annotations={"dispatch-loadtest/ready-copy": ready} if ready else {}),
        *objects("StatefulSet", f"{RUN}-nats", claims=[claim]),
        *objects("Deployment", f"{RUN}-dispatch"),
        *objects("Pod", f"{OURS}-records", f"word-{OURS}-a", node="n1", claims=[f"{OURS}-records"]),
        *objects("Service", f"{RUN}-nats"),
        *objects("ConfigMap", f"{RUN}-dispatch-loadtest-lock"),
        *objects("Secret", f"{RUN}-files", f"dispatch-copy-{RUN}-o43zdo", f"dispatch-copy-prepared-{OURS}-d1-c1-aaaaaa", f"{RUN}-nats-box-contexts"),
        *objects("PersistentVolumeClaim", f"{OURS}-records", claim, f"data-{OURS}-a-postgres-0"),
        *objects("VolumeSnapshot", f"{OURS}-d1-c1-copy"),
    ]


OTHERS = [
    *objects("Job", f"clean-{OURS}", f"other-{OURS}-fill", f"{OURS}1-d1-w1-r1", running=True),
    *objects("Job", "c0a03-lead", running=True, lead=True),
    *objects("StatefulSet", "other-nats", claims=["other-nats-js-0"]),
    *objects("PersistentVolumeClaim", "other-nats-js-0", "word-c0a03-a"),
    *objects("ConfigMap", OURS, f"a{OURS}-files", "scratch-tool"),
    *objects("Secret", f"dispatch-copy-{OURS}1-a-x1y2z3", f"dispatch-copy-prepared-{OURS}1-d1-c1-x1y2z3"),
]
OUR_INSTANCES = [f"scratch-{RUN}-o43zdo", f"scratch-prepared-{OURS}-d1-c1-aaaaaa"]
OTHER_INSTANCES = [f"scratch-{OURS}1-a-x1y2z3", f"scratch-prepared-{OURS}1-d1-c1-x1y2z3", f"scratch-other-{OURS}1-x1y2z3", "scratch-c0a03-d1-c1-x1y2z3", f"x{OURS}-a"]
RUNNING, ENDED = {"running": True}, {"ended": "2026-12-31T00:00:00Z"}


def at_hour(text):
    return int(datetime.datetime.strptime(text, "%Y-%m-%dT%H:%M:%SZ").replace(tzinfo=datetime.timezone.utc).timestamp())


def ended(ago, how="Complete", reason=None):
    return {"ended": utc(time.time() - ago), "how": how, "reason": reason}


def changed(code, changes):
    for old, new in changes:
        assert code.count(old) == 1, old
        code = code.replace(old, new)
    return code


class World:
    """One campaign beside others, and the clean-up's pod on it."""

    def __init__(self, folder, lead=RUNNING, labelled=True, ready=None, prepare=ENDED, at=1, after=3600, wait=3600, more=(), instances=(), partial=0, limit=40, script=(), tool=(), env=None, options=(), **world):
        self.file = f"{folder}/world"
        self.write({"objects": [*campaign(lead, labelled, ready, prepare), *json.loads(json.dumps(OTHERS)), *more], **world})
        self.sql = http.server.ThreadingHTTPServer(("127.0.0.1", 0), CloudSql)
        self.sql.instances = {i["name"]: i for i in [*map(instance, OUR_INSTANCES + OTHER_INSTANCES), *instances]}
        self.sql.lists, self.sql.partial, self.sql.calls, self.sql.empty = 0, partial, [], False
        threading.Thread(target=self.sql.serve_forever, daemon=True).start()
        with open(f"{folder}/kubectl", "w") as f:
            f.write(f'#!/bin/sh\nexec python3 -I "{HERE}/campaign-end-kubectl.py" "$@"\n')
        os.chmod(f"{folder}/kubectl", 0o755)
        printed = subprocess.run(
            ["bash", f"{HERE}/end-job.sh", "--campaign", OURS, "--at", utc(time.time() + 3600), "--after-lead", str(after), "--after-wait", str(wait), "--namespace", "loadtest",
             "--image", "x@sha256:" + "0" * 64, "--instance-prefix", "scratch-", "--tool-configmap", "scratch-tool", "--tool-key", "tool.py", *options], stdout=subprocess.PIPE, text=True, check=True)
        container = json.loads(printed.stdout)["spec"]["template"]["spec"]["containers"][0]
        given = {e["name"]: e["value"] for e in container["env"]}
        job = json.loads(given["TOOL_JOB"])
        command = job["spec"]["template"]["spec"]["containers"][0]["command"]
        command[2] = changed(command[2], tool)
        self.command = [*container["command"][:2], changed(container["command"][2], script), *container["command"][3:]]
        self.env = {**os.environ, **given, "TOOL_JOB": json.dumps(job), "AT": utc(time.time() + at), "PATH": f"{folder}:{os.environ['PATH']}", "WORLD": self.file, "LIMIT": str(limit),
                    "FORCE_AFTER": "3", "POLL": "1", "STEP": "0.1", "TOOL": f"{HERE}/campaign-end-tool.py", "TOOL_WAIT": "30", "SCRATCH_API": f"http://127.0.0.1:{self.sql.server_port}", **(env or {})}
        self.said = ""
        self.start()

    def start(self):
        self.pod = subprocess.Popen(self.command, env=self.env, stdout=subprocess.PIPE, stderr=subprocess.STDOUT, text=True, start_new_session=True)

    def read(self):
        with open(self.file) as f:
            return json.load(f)

    def write(self, world):
        with open(self.file, "w") as f:
            json.dump(world, f)

    def change(self, edit):
        with open(f"{self.file}.lock", "w") as lock:
            fcntl.flock(lock, fcntl.LOCK_EX)
            world = self.read()
            world["objects"] = edit(world["objects"])
            self.write(world)

    def until_said(self, words):
        for line in self.pod.stdout:
            self.said += line
            if words in line:
                return

    def looks(self):
        """How often the pod has asked for the leading Jobs."""
        if not os.path.exists(f"{self.file}.calls"):
            return 0
        with open(f"{self.file}.calls") as f:
            return f.read().count("jobs.batch --selector")

    def until_looked(self, times):
        end = self.looks() + times
        while self.pod.poll() is None and self.looks() < end:
            time.sleep(0.1)

    def lose_node(self):
        os.killpg(self.pod.pid, signal.SIGKILL)
        self.pod.wait()
        self.start()

    def finish(self):
        try:
            self.said += self.pod.communicate(timeout=44)[0]
        except subprocess.TimeoutExpired:
            os.killpg(self.pod.pid, signal.SIGKILL)
            self.said += self.pod.communicate()[0] + "\nTIMED OUT"
        self.sql.shutdown()

    def names(self):
        return {f"{x['kind']}/{x['name']}" for x in self.read()["objects"] if not x.get("owner")}


def case(group, name, says, code=0, left=(), during=None, check=None, **world):
    """Registers a case: the pod ends with code, says each pattern of says in this order, leaves none but left of the campaign and all of the others."""
    def run():
        w = World(tempfile.mkdtemp(), **world)
        if during:
            during(w)
        w.finish()
        wrong = [] if w.pod.returncode == code else [f"it ends with {w.pod.returncode}, not {code}"]
        if not re.search(".*".join(says), w.said, re.S):
            wrong.append(f"it does not say, in this order, {says}")
        others = {f"{x['kind']}/{x['name']}" for x in OTHERS}
        lost = sorted(others - w.names()) + sorted(set(OTHER_INSTANCES) - set(w.sql.instances))
        if lost:
            wrong.append(f"it deleted what is another's: {lost}")
        stays = sorted(n for n in w.names() - others if f"clean-{OURS}-sql" not in n) + sorted(set(w.sql.instances) - set(OTHER_INSTANCES))
        if left is not None and stays != sorted(left):
            wrong.append(f"it left {stays}, not {sorted(left)}")
        if code and "campaign-end: DONE" in w.said:
            wrong.append("it says DONE and fails")
        if "deleting" in re.split("BEGINS|goes on with", w.said)[0]:
            wrong.append("it deleted before it began")
        if check and not wrong:
            wrong += filter(None, [check(w)])
        return wrong, w.said
    CASES.setdefault(group, []).append((name, run))


def in_order(w):
    world = w.read()
    first = {n: at for at, names in reversed(list(enumerate(world["deletes"]))) for n in names}
    if not first[f"job.batch/{OURS}-lead"] < first[f"job.batch/{RUN}"] < first[f"persistentvolumeclaim/{OURS}-records"]:
        return f"the order of the deletes: {world['deletes'][:4]}"
    if [n for n in world["at_create"] if re.match(rf"(job.batch|pod)/(migrate-|word-)?{OURS}-", n)]:
        return "the instances' Job was made while a Job or a pod of the campaign stood"
    if w.said.index("objects are named for") > w.said.index("deleting "):
        return "it deleted before it listed"


def nothing_deleted(w):
    if w.read().get("deletes"):
        return f"it deleted {w.read()['deletes'][:2]}"


def no_instance_touched(w):
    touched = [c for c in w.sql.calls if not c.startswith("GET")]
    if touched:
        return f"it touched an instance: {touched[:3]}"


def same_start(w):
    if re.search(r"deletion that began at (\S+)", w.said)[1] != re.search(r" began ([^,]+), ended", w.said)[1]:
        return "the second pod counts from another start"


def marked(value=lambda: utc(time.time()), after=lambda w: w.until_said("READS")):
    """The end is given by hand once after returns, so what the pod did until then does not hang on its speed."""
    def during(w):
        after(w)
        subprocess.run([f"{os.path.dirname(w.file)}/kubectl", "--namespace", "loadtest", "annotate", f"job/clean-{OURS}", f"campaign-end/started={value()}"], env=w.env, check=True)
    return during


def lead_goes(w):
    w.until_looked(2)
    w.change(lambda all_: [x for x in all_ if x["name"] != f"{OURS}-lead"])


def lead_runs_again(w):
    w.until_said("KEEPS EVERYTHING")
    w.change(lambda all_: all_ + objects("Job", f"{OURS}-lead-2", running=True, lead=True))
    w.until_looked(3)


def node_lost_after(words):
    def during(w):
        w.until_said(words)
        w.lose_node()
    return during


def looked_often(w):
    w.until_looked(5)


def second_pod_reads(w):
    node_lost_after("READS")(w)
    w.until_said("READS")


def said_waits(w):
    w.until_said("the leading Job: waits")


BY_HAND = ["goes on with the deletion that began at", "DONE"]
FAILED, WAITED = ("Failed", "BackoffLimitExceeded"), ("Failed", "PodFailurePolicy")
case("ends", "the leading Job is done", ["BEGINS: its leading Job: ended", "DONE"], lead=ended(100), at=3000, after=60)
case("ends", "the leading Job failed", ["BEGINS: its leading Job: ended", "DONE"], lead=ended(100, *FAILED), at=3000, after=60)
case("ends", "the leading Job ended a moment ago", ["the leading Job: ended", rf"KEEPS EVERYTHING until \S+Z, these claims too: persistentvolumeclaim/{OURS}-records", "BEGINS: its leading Job: ended", "DONE"], lead=ended(0), at=3000, after=4)
case("ends", "it waited longer than its long time", ["BEGINS: its leading Job: waits", "DONE"], lead=ended(100, *WAITED), at=3000, after=10, wait=60)
case("waits", "it waits, longer than the short time", ["the leading Job: waits", *BY_HAND], lead=ended(100, *WAITED), at=3000, after=60, during=marked(after=said_waits))
case("waits", "an end for a reason that is not known", ["the leading Job: waits", *BY_HAND], lead=ended(100, "Failed", "Other"), at=3000, after=60, during=marked(after=said_waits))
case("waits", "the last of two leading Jobs counts", ["the leading Job: waits", *BY_HAND], lead=ended(100), at=3000, after=60, during=marked(after=said_waits),
     more=objects("Job", f"{OURS}-lead-2", lead=True, **ended(70, *WAITED)))
case("waits", "no leading Job was ever there", BY_HAND, labelled=False, at=3000, after=1, wait=1, during=marked(after=looked_often))
case("clock", "a new leading Job runs after one that waited", BY_HAND, lead=ended(100, *WAITED), at=3000, after=1, wait=1, during=marked(after=looked_often), more=objects("Job", f"{OURS}-lead-2", running=True, lead=True))
case("clock", "a new leading Job starts while the clock runs", ["KEEPS EVERYTHING", "a leading Job runs again; the clock starts anew", *BY_HAND], lead=ended(0, *WAITED), at=3000, during=marked(after=lead_runs_again))
case("clock", "someone deletes the leading Job", ["BEGINS: its leading Job: went away", "DONE"], at=3000, after=1, wait=4, during=lead_goes)
case("clock", "the end is given by hand", ["goes on with the deletion that began at", "DONE"], at=3000, during=marked())
case("clock", "the end is given by hand while a copy is prepared", BY_HAND, at=3000, during=marked(), check=in_order, prepare=RUNNING,
     more=objects("Pod", f"{OURS}-d1-c1-x", owner=f"job.batch/{OURS}-d1-c1", node="n1"), instances=[instance(f"scratch-{OURS}-d1-c1-m1-p3q4r5")])
case("clock", "the end is given by hand with a word that is no time", ["goes on with the deletion that began at", "DONE"], at=3000, during=marked(lambda: "now!"))
case("deletes", "the fixed end, the leading Job still makes Jobs", ["BEGINS: its fixed end", f"claim {OURS}-records lies on disk pvc-of-{OURS}-records", "2 were deleted", f"DONE {OURS}: nothing named for it is left"], lead={"running": True, "makes": f"{OURS}-d1-w2-r"}, at=3, check=in_order)
case("deletes", "every third call to the API server fails", ["DONE"], flaky=0.33)
case("deletes", "a claim that never goes", [f"STILL THERE after 25 s, the rest: persistentvolumeclaim/{OURS}-odd"], code=1, left=[f"PersistentVolumeClaim/{OURS}-odd", *OUR_INSTANCES], limit=25,
     more=objects("PersistentVolumeClaim", f"{OURS}-odd", stuck=True), tool_fails=99)
case("deletes", "a campaign's ID that is too short", ["refused: campaign 'c950'.*nothing was deleted"], code=2, left=None, env={"CAMPAIGN": "c950"}, check=nothing_deleted)
case("nodes", "a node is lost under two pods", ["DONE"], more=[*objects("Pod", f"{OURS}-lead-y", lead=True, node="lost", owner=f"job.batch/{OURS}-lead", claims=[f"{OURS}-records"]), *objects("Pod", f"{RUN}-nats-1", node="lost")])
case("nodes", "the clean-up's node is lost while it waits", ["READS", "READS", *BY_HAND], at=3000, during=marked(after=second_pod_reads))
case("nodes", "the clean-up's node is lost during the deletion", ["BEGINS", "goes on with the deletion that began at", "DONE"], lead=ended(100), at=3000, after=60, during=node_lost_after("leading Job and its pod are gone"), check=same_start)
case("instances", "the instances' Job fails once", ["failed; starts another", "DONE"], tool_fails=1)
case("instances", "one that is still being made, and one that the first list misses", ["not yet", "4 were deleted", "DONE"],
     instances=[instance(f"scratch-{OURS}-d1-w1-r2-bbbbbb", state="PENDING_CREATE", lists=4), instance(f"scratch-{OURS}-d1-w1-r3-cccccc", late=True)])
case("instances", "a list that misses a region", ["the list of instances is incomplete", "DONE"], partial=4)
case("names", "the pattern finds another's object", [rf"objects are named for {OURS}:[^\n]*{OURS}1-d1-w1-r1", rf"REFUSED: \S*{OURS}\S* does not begin with {OURS}-,[^\n]*this pod deleted 0 before"], code=3, left=None,
     script=[('?$CAMPAIGN-"', '?$CAMPAIGN"')], check=lambda w: nothing_deleted(w) or no_instance_touched(w))
case("names", "the pattern finds another's instance", [f"found scratch-{OURS}1-a-x1y2z3", f"clear-instances: REFUSED: [^\n]*scratch-{OURS}1-a-x1y2z3[^\n]*none of these is deleted"], code=1, left=OUR_INSTANCES, limit=28,
     tool=[("{campaign}-[a-z0-9-]+", "{campaign}[a-z0-9-]+")], check=no_instance_touched)
UNKNOWN = "NOT EVERYTHING IS GONE: "
case("unknown", "an instance named in a form it does not know", ["2 were deleted", rf"{UNKNOWN}[^\n]*Instance/scratch-next-{OURS}-d1-x1y2z3 "], code=1, left=[f"scratch-next-{OURS}-d1-x1y2z3"], instances=[instance(f"scratch-next-{OURS}-d1-x1y2z3")])
case("unknown", "an instance that only its label gives to the campaign", [rf"{UNKNOWN}[^\n]*Instance/scratch-x1y2z3 "], code=1, left=["scratch-x1y2z3"], instances=[instance("scratch-x1y2z3", settings={"protected": True, "userLabels": {"campaign": OURS}})])
case("unknown", "a Secret named in a form it does not know", [rf"{UNKNOWN}[^\n]*Secret/next-{OURS}-login "], code=1, left=[f"Secret/next-{OURS}-login"], more=objects("Secret", f"next-{OURS}-login"))
case("unknown", "a claim that only its label or its annotation gives to the campaign", [rf"{UNKNOWN}[^\n]*PersistentVolumeClaim/labelled PersistentVolumeClaim/annotated "], code=1, left=["PersistentVolumeClaim/annotated", "PersistentVolumeClaim/labelled"],
     more=[*objects("PersistentVolumeClaim", "labelled", labels={"app": f"{OURS}-nats"}), *objects("PersistentVolumeClaim", "annotated", campaign=OURS)])

KEPT, KEEP = [f"scratch-prepared-{OURS}-d1-c1-aaaaaa", f"Secret/dispatch-copy-prepared-{OURS}-d1-c1-aaaaaa"], ("--keep-copy", "d1-c1")
SWEPT = at_hour("2027-01-16T12:00:00Z")
SMALL, LARGE, READY = "db-custom-2-7680", "db-custom-32-212992", f"{KEPT[0]} 4.27"


def prepared(tier, **more):
    return [instance(KEPT[0], settings={"protected": True, "tier": tier, "userLabels": {"delete_after": str(SWEPT)}}, **more)]


def machine(tier):
    return lambda w: None if w.sql.instances[KEPT[0]]["settings"]["tier"] == tier else f"the kept copy has the machine {w.sql.instances[KEPT[0]]['settings']['tier']}, not {tier}"


for tier in (SMALL, LARGE):
    case("kept", f"a copy that the campaign never marked as ready, on {tier}", [f"deleting secret/dispatch-copy-prepared-{OURS}-d1-c1-aaaaaa", f"DONE {OURS}: nothing named for it is left"], options=KEEP,
         instances=prepared(tier))
case("kept", "a mark that names another instance", [f"DONE {OURS}: nothing named for it is left"], options=KEEP, instances=prepared(SMALL), ready=f"scratch-prepared-{OURS}-d1-c1-bbbbbb 4.27")
case("kept", "a ready copy still on the large machine", [f"{KEPT[0]}: brought from {LARGE} to {SMALL}", f"KEEPS {KEPT[0]} until {utc(SWEPT)}", f"DONE {OURS}"], options=KEEP, instances=prepared(LARGE), ready=READY,
     left=KEPT, check=machine(SMALL))
case("kept", "a ready copy that stays on the large machine", [f"KEEPS {KEPT[0]} until {utc(SWEPT)}", rf"campaign-end: LARGE MACHINE STAYS: the kept copy {KEPT[0]} has {LARGE} at 4\.27 USD an hour and could not be brought to {SMALL}\n$"],
     options=KEEP, instances=prepared(LARGE, large=True), ready=READY, code=1, left=KEPT, check=machine(LARGE))


def lost_after_the_mark(w):
    w.until_said("no Job and no pod is left")
    w.lose_node()


case("kept", "a ready copy, whose Job is gone when a second pod begins", ["goes on with the deletion", f"KEEPS {KEPT[0]} until {utc(SWEPT)}", f"DONE {OURS}"], options=KEEP, instances=prepared(SMALL), ready=READY, left=KEPT,
     during=lost_after_the_mark)
# A clean-up begins by each of its rules while the first paid copy waits for its clones, and each leaves the copy with the Secret that holds its login.
WALK = [
    ({"ended": "2027-01-11T13:00:00Z", "how": "Failed", "reason": "PodFailurePolicy"}, "its leading Job: waits", "2027-01-12T01:00:00Z"),
    ({"ended": "2027-01-12T11:00:00Z", "how": "Complete"}, "its leading Job: ended", "2027-01-12T13:00:00Z"),
    (RUNNING, "its fixed end", "2027-01-14T21:00:00Z"),
]


def walk():
    """One made-up clock, from the copy's create on 8 January 13:00Z to its second clone by 15 January 00:00Z."""
    clock, wrong, said = at_hour("2027-01-08T13:00:00Z"), [], ""
    for lead, rule, hour in WALK:
        folder = tempfile.mkdtemp()
        with open(f"{folder}/clock", "w") as f:
            f.write(str(clock))
        w = World(folder, lead=lead, instances=prepared(SMALL), ready=READY, limit=40, options=KEEP, script=[
            ("now() { printf '%(%s)T' -1; }", f"now() {{ cat {folder}/clock; }}"),
            ('nap() { sleep "$1" & wait "$!"; }', f'nap() {{ if ((${{1%.*}} < 60)); then sleep "$1"; else echo $(($(now) + $1)) >{folder}/clock; fi; }}'),
        ], env={"AT": WALK[2][2], "AFTER_LEAD": "7200", "AFTER_WAIT": "43200", "POLL": "43200"})
        w.finish()
        said += w.said
        with open(f"{folder}/clock") as f:
            clock = int(f.read())
        if w.pod.returncode or not re.search(f"BEGINS: {rule}.*KEEPS {KEPT[0]} until {utc(SWEPT)}.*DONE {OURS}", w.said, re.S) or utc(clock) != hour:
            wrong.append(f"the clean-up by '{rule}' ended with {w.pod.returncode} at {utc(clock)}, not with DONE at {hour}, or it does not say that it keeps the copy")
        gone = [n for n in KEPT if n not in w.names() | set(w.sql.instances)]
        if gone:
            wrong.append(f"the clean-up by '{rule}' deleted {gone} at {utc(clock)}, before the second clone at 2027-01-15T00:00:00Z")
        left = sorted(x for x in (w.names() | set(w.sql.instances)) - {f"{x['kind']}/{x['name']}" for x in OTHERS} - {*OTHER_INSTANCES, *KEPT} if f"clean-{OURS}-sql" not in x)
        if left:
            wrong.append(f"the clean-up by '{rule}' left {left}")
    return wrong, said


CASES["kept"].append(("the first paid copy from its create to its second clone", walk))

if __name__ == "__main__":
    with concurrent.futures.ThreadPoolExecutor() as pool:
        results = [(name, pool.submit(run)) for name, run in CASES[sys.argv[1]]]
    failed = False
    for name, result in results:
        wrong, said = result.result()
        failed = failed or bool(wrong)
        print(f"{'FAIL' if wrong else 'ok'}: {name}", *wrong, *(said.splitlines()[-14:] if wrong else []), sep="\n    ")
    sys.exit(failed)
