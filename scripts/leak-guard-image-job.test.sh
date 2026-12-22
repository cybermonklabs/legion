#!/usr/bin/env bash
# leak-guard-image-job.test.sh - Runs scripts/e2e/leak-guard-image-job.sh, the harness itself, with
# a stand-in kubectl of this test's own first on PATH, a python3 program that it writes. The
# stand-in answers as a MultiKueue manager and its worker do: the manager holds the Job and its
# Workload and no pod, the worker that the Workload's status.clusterName names runs the pod, and
# the worker deletes the pod, and with it the pod's state and its log, the moment its container
# ends. A call reaches the worker only through the context of KUBECONFIG named for it, which sits
# beside a context whose name ends in the worker's name without the `_` before it. The cases:
#
#   - the manager places both arms' Jobs on the worker, whose probe passes: the harness exits 0,
#     and each arm's verdict is pass;
#   - the worker's probe fails: exit 1, and the head's verdict is fail;
#   - the worker runs an image of another digest than the one named: exit 2, naming the digest;
#   - the manager places the Job on a worker that no context names, on one that two contexts name,
#     or on one whose context is the current one, the manager's own, or the create answers that
#     another controller manages the Job: exit 2, naming why, and no call reaches any cluster but
#     the manager, and none reads a log;
#   - the watch writes each pod line's text and its newline apart, and the follow's end comes
#     between them: exit 0, and pass;
#   - the first follow of the log returns with no error before the container ends, having printed
#     the start of the log alone: the follow starts again, exit 0, and pass from its log;
#   - a cluster that runs its Job itself, and keeps the pod after it ends: exit 0, and pass.
#
# In every case each Job the harness created is deleted on the cluster it was created in, no Job
# is left anywhere, no watch that the harness started still runs, and no call of the harness is
# refused: the stand-in manager refuses every read of pods, as a real one refuses the pod's
# account, so a harness that lists what is left of a Job's pods on the manager fails each of the
# manager's cases. A harness that reads the pod and its log where it created the Job is refused on
# the manager, and one that reads them on the worker once the Job has ended finds them gone:
# neither reports the worker's verdict, so the manager's cases fail on either.
#
# Run from anywhere: bash scripts/leak-guard-image-job.test.sh
set -euo pipefail

project_root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
readonly project_root
readonly harness="${project_root}/scripts/e2e/leak-guard-image-job.sh"
temporary_dir="$(mktemp -d "${TMPDIR:-/tmp}/leak-guard-image-job-test.XXXXXX")"
readonly temporary_dir
readonly stand_in="${temporary_dir}/bin/kubectl"

# alive_stand_in <pid>: whether <pid> is a stand-in kubectl of this test that still runs, read from
# its /proc entry: its command line names the stand-in, and it is no zombie.
alive_stand_in() {
  local cmdline stat
  cmdline=$(tr '\0' ' ' 2> /dev/null < "/proc/$1/cmdline") || return 1
  [[ $cmdline == *"$stand_in"* ]] || return 1
  stat=$(cat "/proc/$1/stat" 2> /dev/null) || return 1
  stat=${stat##*) }
  [ "${stat%% *}" != Z ]
}

# end_watches: each watch of the stand-in that still runs, ended, so that this test leaves no
# process behind whatever a harness left.
end_watches() {
  local pids pid
  for pids in "$temporary_dir"/case-*/state/watch-pids; do
    [ -f "$pids" ] || continue
    while read -r pid; do
      if alive_stand_in "$pid"; then
        kill -KILL "$pid" 2> /dev/null || true
      fi
    done < "$pids"
  done
}
trap 'end_watches; rm -rf -- "$temporary_dir"' EXIT

if ! command -v python3 > /dev/null 2>&1; then
  echo "FAIL: python3 is not on PATH, and the stand-in kubectl that this test runs the harness with is a python3 program"
  exit 1
fi

# Plant the byte-forwarding regression only for the split-line case. Mutate a disposable copy;
# the e2e entry point and its probe in the checkout remain unchanged.
readonly split_harness="$temporary_dir/leak-guard-image-job.sh"
cp "$(dirname "$harness")/leak-guard-image-probe.sh" "$temporary_dir/"
python3 - "$harness" "$split_harness" <<'PY'
from pathlib import Path
import sys

text = Path(sys.argv[1]).read_text()
buffered = r'''while IFS= read -r line; do printf "%s\n" "$line"; done'''
if text.count(buffered) != 1:
    sys.exit("control: expected exactly one watch line buffer")
Path(sys.argv[2]).write_text(text.replace(buffered, "cat"))
PY

mkdir -p "${temporary_dir}/bin"
cat > "$stand_in" << 'STAND_IN'
#!/usr/bin/env python3
# The stand-in kubectl of scripts/leak-guard-image-job.test.sh, one process a call, as kubectl is.
# It answers each call for the cluster of the call's context (--context, else the current context
# of the KUBECONFIG files, JSON here, whose contexts name their clusters) from the objects under
# $LEAK_GUARD_TEST_STATE. The scenario file there says where the Job's pod runs: on the worker
# that a MultiKueue manager places it on, where the manager holds the Job, its Workload and no
# pod, or else beside the Job. The pod runs from its create, and its container ends RUN_SECONDS
# later, or as soon as a follow of its log has printed it, the log being whole from the start; a
# worker deletes the pod the moment its container ends, and a cluster that runs its Job itself
# keeps it. Each call first brings every pod to now, so that a call after the end sees the end. A
# wait whose fact does not hold answers at once that it timed out, as kubectl would at its
# --timeout. A manager refuses every read of pods, as a real one refuses the pod's account, which
# may read no pod there. A scenario can name another controller as the Job's managedBy, make a
# terminal watch event withhold its newline until the log follow exits, or end the first
# log follow before the container stops. Each call records its context, verb, and resource.
import json
import os
import random
import re
import select
import string
import sys
import time
import uuid

RUN_SECONDS = 30
STATE = os.environ["LEAK_GUARD_TEST_STATE"]
with open(os.path.join(STATE, "scenario.json")) as handle:
    SCENARIO = json.load(handle)
KINDS = {"pod": "pods", "pods": "pods", "po": "pods", "job": "jobs", "jobs": "jobs",
         "workload": "workloads", "workloads": "workloads"}
NAMES = {"pods": "pod", "jobs": "job.batch", "workloads": "workload.kueue.x-k8s.io"}
VALUED = {"-o": "output", "--output": "output", "-l": "selector", "--selector": "selector",
          "-f": "filename", "--filename": "filename", "--context": "context", "-n": "namespace",
          "--namespace": "namespace"}


def say(text):
    sys.stdout.write(text)
    sys.stdout.flush()


def refuse(message):
    sys.stderr.write(message + "\n")
    sys.exit(1)


def note(name, line):
    with open(os.path.join(STATE, name), "a") as handle:
        handle.write(line + "\n")


def folder(*parts):
    path = os.path.join(STATE, *parts)
    os.makedirs(path, exist_ok=True)
    return path


def read_json(path):
    try:
        with open(path) as handle:
            return json.load(handle)
    except FileNotFoundError:
        return None


def write_json(path, value):
    with open(path + ".new", "w") as handle:
        json.dump(value, handle)
    os.replace(path + ".new", path)


def objects(cluster, kind):
    where = folder("clusters", cluster, kind)
    found = [read_json(os.path.join(where, name)) for name in sorted(os.listdir(where)) if name.endswith(".json")]
    return [obj for obj in found if obj is not None]


def find(cluster, kind, name):
    return read_json(os.path.join(folder("clusters", cluster, kind), name + ".json"))


def save(cluster, kind, obj):
    write_json(os.path.join(folder("clusters", cluster, kind), obj["metadata"]["name"] + ".json"), obj)


def remove(cluster, kind, name):
    try:
        os.remove(os.path.join(folder("clusters", cluster, kind), name + ".json"))
    except FileNotFoundError:
        pass


def clusters():
    return sorted(os.listdir(folder("clusters")))


def kind_of(word):
    kind = KINDS.get(word.split(".")[0].lower())
    if kind is None:
        refuse('error: the server doesn\'t have a resource type "%s"' % word)
    return kind


def selected(obj, selector):
    labels = obj["metadata"].get("labels", {})
    for pair in filter(None, (selector or "").split(",")):
        key, _, value = pair.partition("=")
        if labels.get(key) != value:
            return False
    return True


def token():
    return "".join(random.choice(string.ascii_lowercase + string.digits) for _ in range(5))


def stamp():
    return time.strftime("%Y-%m-%dT%H:%M:%SZ", time.gmtime())


# --- kubectl's JSONPath templates: text, {"literal"}, {.path}, {range .path}...{end} ---


def template(text):
    root = []
    stack = [root]
    i = 0
    while i < len(text):
        if text[i] != "{":
            j = text.find("{", i)
            j = len(text) if j < 0 else j
            stack[-1].append(("text", text[i:j]))
            i = j
            continue
        j, quoted = i + 1, False
        while j < len(text) and (quoted or text[j] != "}"):
            if text[j] == "\\" and quoted:
                j += 1
            elif text[j] == '"':
                quoted = not quoted
            j += 1
        if j >= len(text):
            refuse("error: error parsing jsonpath %s, unclosed action" % text)
        inner = text[i + 1:j].strip()
        i = j + 1
        if inner.startswith('"'):
            stack[-1].append(("text", json.loads(inner)))
        elif inner.startswith("range "):
            body = []
            stack[-1].append(("range", inner[len("range "):].strip(), body))
            stack.append(body)
        elif inner == "end":
            stack.pop()
        else:
            stack[-1].append(("expr", inner))
    return root


def evaluate(expression, current):
    values = [current]
    path = expression[1:] if expression[:1] in ("@", "$") else expression
    i = 0
    while i < len(path):
        if path[i] == ".":
            j, name = i + 1, ""
            while j < len(path) and path[j] not in ".[":
                if path[j] == "\\" and j + 1 < len(path):
                    j += 1
                name += path[j]
                j += 1
            values = [value[name] for value in values if isinstance(value, dict) and name in value]
            i = j
        elif path[i] == "[":
            j = path.index("]", i)
            inner = path[i + 1:j]
            i = j + 1
            if inner == "*":
                values = [item for value in values if isinstance(value, list) for item in value]
            elif inner.startswith("?("):
                match = re.fullmatch(r'\?\(@\.([\w.-]+)\s*(==|!=)\s*"([^"]*)"\)', inner)
                if match is None:
                    refuse("stand-in kubectl: no filter %s here" % inner)
                key, operator, want = match.groups()

                def holds(item):
                    got = evaluate("." + key, item)
                    equal = bool(got) and text_of(got[0]) == want
                    return equal if operator == "==" else not equal

                values = [item for value in values if isinstance(value, list) for item in value if holds(item)]
            else:
                index = int(inner)
                values = [value[index] for value in values if isinstance(value, list) and -len(value) <= index < len(value)]
        else:
            refuse("error: error executing jsonpath %r" % expression)
    return values


def text_of(value):
    if isinstance(value, bool):
        return "true" if value else "false"
    if isinstance(value, (dict, list)):
        return json.dumps(value, separators=(",", ":"))
    return str(value)


def render(text, obj):
    def walk(nodes, current):
        out = []
        for node in nodes:
            if node[0] == "text":
                out.append(node[1])
            elif node[0] == "expr":
                out.append(" ".join(text_of(value) for value in evaluate(node[1], current)))
            else:
                for item in evaluate(node[1], current):
                    out.append(walk(node[2], item))
        return "".join(out)

    return walk(template(text), obj)


# --- the pods' runs ---


def run_path(pod, suffix):
    return os.path.join(folder("runs"), pod + suffix)


def wake(pod):
    """Tells a watch of the pod, where one runs, that the pod changed."""
    try:
        fd = os.open(run_path(pod, ".changed"), os.O_WRONLY | os.O_NONBLOCK)
    except OSError:
        return
    try:
        os.write(fd, b"x")
    except OSError:
        pass
    os.close(fd)


def advance(run):
    """Ends the pod's container where its end has come, once, in whichever call comes first."""
    pod_name = run["pod"]
    if os.path.exists(run_path(pod_name, ".ended")):
        return
    end = run["ends"]
    if os.path.exists(run_path(pod_name, ".followed")):
        end = min(end, os.path.getmtime(run_path(pod_name, ".followed")))
    if time.time() < end:
        return
    try:
        os.close(os.open(run_path(pod_name, ".ending"), os.O_CREAT | os.O_EXCL | os.O_WRONLY))
    except FileExistsError:
        return
    pod = find(run["cluster"], "pods", pod_name)
    if pod is not None:
        code = 0 if SCENARIO["verdicts"][run["arm"]] == "pass" else 1
        status = pod["status"]
        container = status["containerStatuses"][0]
        status["phase"] = "Succeeded" if code == 0 else "Failed"
        container.update(ready=False, started=False, state={"terminated": {
            "exitCode": code, "reason": "Completed" if code == 0 else "Error",
            "startedAt": container["state"]["running"]["startedAt"], "finishedAt": stamp()}})
        write_json(run_path(pod_name, ".final.json"), pod)
        if run["kept"]:
            save(run["cluster"], "pods", pod)
        else:
            remove(run["cluster"], "pods", pod_name)
        job = find(run["job_cluster"], "jobs", run["job"])
        if job is not None:
            job["status"]["conditions"] = [{"type": "Complete" if code == 0 else "Failed", "status": "True"}]
            save(run["job_cluster"], "jobs", job)
    os.close(os.open(run_path(pod_name, ".ended"), os.O_CREAT | os.O_WRONLY))
    wake(pod_name)


def advance_all():
    where = folder("runs")
    for name in sorted(os.listdir(where)):
        if name.endswith(".run.json"):
            run = read_json(os.path.join(where, name))
            if run is not None:
                advance(run)


# --- the calls ---


def forbid_pods(cluster, namespace, resource, verb):
    """Refuses the call on a manager, which holds no pod and lets the pod's account read none."""
    if cluster == SCENARIO.get("manager"):
        note("refused", "%s %s %s" % (cluster, verb, resource))
        refuse('Error from server (Forbidden): %s is forbidden: User "serviceAccount:stand-in" cannot %s '
               'resource "%s" in API group "" in the namespace "%s"' % (resource.split("/")[0], verb, resource, namespace))


def config(current, contexts, words):
    note("calls", "- config")
    if words[1:2] == ["get-contexts"]:
        say("".join(name + "\n" for name in contexts))
    elif words[1:2] == ["current-context"]:
        if current is None:
            refuse("error: current-context is not set")
        say(current + "\n")
    else:
        refuse("stand-in kubectl: no config %s here" % " ".join(words[1:]))


def auth(cluster, namespace, opts, flags, words):
    note("calls", "%s auth" % cluster)
    resource = words[3] if len(words) > 3 else ""
    answer = "no" if cluster == SCENARIO.get("manager") and resource.startswith("pods") else "yes"
    say(answer + "\n")
    sys.exit(0 if answer == "yes" else 1)


def create(cluster, namespace, opts, flags, words):
    note("calls", "%s create jobs" % cluster)
    if "dry-run" in opts:
        refuse("stand-in kubectl: no dry run here")
    with open(opts["filename"]) as handle:
        text = handle.read()

    def field(pattern):
        match = re.search(pattern, text, re.M)
        if match is None:
            refuse("stand-in kubectl: the manifest holds no match of %s" % pattern)
        return match.group(1)

    generate = field(r"^\s*generateName:\s*(\S+)\s*$")
    run_label = field(r'^\s*leak-guard-run:\s*"([^"]+)"\s*$')
    image = field(r"^\s*image:\s*(\S+)\s*$")
    arm = re.findall(r'^\s*- "(head|control)"\s*$', text, re.M)[-1]
    name, uid, placement = generate + token(), str(uuid.uuid4()), SCENARIO.get("placement")
    managed_by = SCENARIO.get("managed_by", "kueue.x-k8s.io/multikueue" if placement else None)
    job = {"apiVersion": "batch/v1", "kind": "Job",
           "metadata": {"name": name, "namespace": namespace, "uid": uid, "labels": {"leak-guard-run": run_label}},
           "spec": {"managedBy": managed_by} if managed_by else {}, "status": {}}
    save(cluster, "jobs", job)
    note("created", "%s %s" % (cluster, name))
    if managed_by == "kueue.x-k8s.io/multikueue":
        save(cluster, "workloads", {
            "apiVersion": "kueue.x-k8s.io/v1beta2", "kind": "Workload",
            "metadata": {"name": "job-%s-%s" % (name, token()), "namespace": namespace,
                         "labels": {"kueue.x-k8s.io/job-uid": uid}},
            "status": {"clusterName": placement, "conditions": [
                {"type": "QuotaReserved", "status": "True", "reason": "QuotaReserved",
                 "message": "Quota reserved in ClusterQueue build"},
                {"type": "Admitted", "status": "True", "reason": "Admitted", "message": "The workload is admitted"}]}})
    runs_on = placement or cluster
    pod_name = "%s-%s" % (name, token())
    digest = SCENARIO.get("ran_digest") or image.split("@sha256:", 1)[1]
    save(runs_on, "pods", {
        "apiVersion": "v1", "kind": "Pod",
        "metadata": {"name": pod_name, "namespace": namespace, "labels": {
            "batch.kubernetes.io/controller-uid": uid, "batch.kubernetes.io/job-name": name,
            "controller-uid": uid, "job-name": name}},
        "spec": {"containers": [{"name": "probe", "image": image}]},
        "status": {"phase": "Running", "containerStatuses": [{
            "name": "probe", "image": image, "imageID": "%s@sha256:%s" % (image.split("@", 1)[0], digest),
            "containerID": "containerd://" + uuid.uuid4().hex, "ready": True, "started": True,
            "state": {"running": {"startedAt": stamp()}}}]}})
    os.mkfifo(run_path(pod_name, ".changed"))
    if SCENARIO.get("split_lines"):
        os.mkfifo(run_path(pod_name, ".watch-half"))
        os.mkfifo(run_path(pod_name, ".follow-pid"))
    write_json(run_path(pod_name, ".run.json"), {
        "pod": pod_name, "cluster": runs_on, "job": name, "job_cluster": cluster, "arm": arm,
        "kept": not placement, "ends": time.time() + RUN_SECONDS})
    output = opts.get("output", "")
    say(render(output[len("jsonpath="):], job) if output.startswith("jsonpath=") else "job.batch/%s created\n" % name)


def wait(cluster, namespace, opts, flags, words):
    kind_word, _, name = words[1].partition("/")
    kind = kind_of(kind_word)
    note("calls", "%s wait %s" % (cluster, kind))
    if kind == "pods":
        forbid_pods(cluster, namespace, "pods", "get" if name else "list")
    if name:
        found = [obj for obj in [find(cluster, kind, name)] if obj is not None]
    else:
        found = [obj for obj in objects(cluster, kind) if selected(obj, opts.get("selector"))]
    condition = opts.get("for", "")
    if condition == "create":
        met = bool(found)
    elif condition.startswith("jsonpath="):
        match = re.fullmatch(r"\{(.*)\}(?:=(.*))?", condition[len("jsonpath="):])
        if match is None:
            refuse("error: unrecognized condition: %r" % condition)
        expression, want = match.groups()

        def holds(obj):
            got = [text_of(value) for value in evaluate(expression, obj)]
            return bool(got) and got[0] != "" and (want is None or got[0] == want)

        met = bool(found) and all(holds(obj) for obj in found)
    else:
        refuse("stand-in kubectl: it waits for create or for a jsonpath, not for %r" % condition)
    if not met:
        refuse("error: timed out waiting for the condition on %s" % kind)
    output = opts.get("output", "")
    for obj in found:
        if output.startswith("jsonpath="):
            say(render(output[len("jsonpath="):], obj))
        else:
            say("%s/%s condition met\n" % (NAMES[kind], obj["metadata"]["name"]))


def read_fixture_signal(fd, description):
    ready, _, _ = select.select([fd], [], [], 30)
    if not ready or not (value := os.read(fd, 32)):
        refuse(f"stand-in kubectl: no acknowledgement of {description}")
    return value


def wait_for_follow_exit(pid):
    try:
        owner = os.pidfd_open(pid)
    except ProcessLookupError:
        return  # It exited after telling the fixture its PID.
    try:
        done, _, _ = select.select([owner], [], [], 30)
        if not done:
            refuse("stand-in kubectl: the log follow did not finish")
    finally:
        os.close(owner)


def watch(cluster, name, opts, flags):
    note("watch-pids", str(os.getpid()))
    output = opts.get("output", "")
    if not name or not output.startswith("jsonpath="):
        refuse("stand-in kubectl: it watches one pod, by its name, with a jsonpath")
    text = output[len("jsonpath="):]

    def emit(kind, pod, *, terminal=False):
        line = render(text, {"type": kind, "object": pod} if "--output-watch-events" in flags else pod)
        if not (terminal and SCENARIO.get("split_lines")):
            say(line)
            return
        half = os.open(run_path(name, ".watch-half"), os.O_RDWR)
        follower = os.open(run_path(name, ".follow-pid"), os.O_RDWR)
        try:
            say(line[:-1])
            os.write(half, b"x")
            wait_for_follow_exit(int(read_fixture_signal(follower, "the log follow's process")))
        finally:
            os.close(follower)
            os.close(half)
        say(line[-1:])

    run = read_json(run_path(name, ".run.json"))
    changed = os.open(run_path(name, ".changed"), os.O_RDWR) if run is not None else None
    pod = find(cluster, "pods", name)
    if pod is None:
        refuse('Error from server (NotFound): pods "%s" not found' % name)
    emit("ADDED", pod)
    if run is not None and run["cluster"] == cluster:
        while True:
            advance(run)
            if os.path.exists(run_path(name, ".ended")):
                break
            ready, _, _ = select.select([changed], [], [], max(0.05, run["ends"] - time.time()))
            if ready:
                os.read(changed, 4096)
        final = read_json(run_path(name, ".final.json"))
        if final is not None:
            if "terminated" in final["status"]["containerStatuses"][0]["state"]:
                emit("MODIFIED", final, terminal=True)
            if find(cluster, "pods", name) is None:
                emit("DELETED", final)
    while True:
        time.sleep(3600)


def get(cluster, namespace, opts, flags, words):
    kinds = [kind_of(word) for word in words[1].split(",")]
    name = words[2] if len(words) > 2 else None
    note("calls", "%s get%s %s" % (cluster, " --watch" if "--watch" in flags else "", ",".join(kinds)))
    verb = "watch" if "--watch" in flags else "get" if name else "list"
    if "--watch" in flags:
        if kinds != ["pods"]:
            refuse("stand-in kubectl: it watches pods alone")
        forbid_pods(cluster, namespace, "pods", verb)
        watch(cluster, name, opts, flags)
        return
    forbidden = "pods" in kinds and cluster == SCENARIO.get("manager")
    if forbidden and kinds == ["pods"]:
        forbid_pods(cluster, namespace, "pods", verb)
    found = []
    for kind in kinds:
        if kind == "pods" and forbidden:
            continue
        if name:
            obj = find(cluster, kind, name)
            if obj is not None:
                found.append((kind, obj))
            elif "--ignore-not-found" not in flags:
                refuse('Error from server (NotFound): %s "%s" not found' % (kind, name))
        else:
            found.extend((kind, obj) for obj in objects(cluster, kind) if selected(obj, opts.get("selector")))
    output = opts.get("output", "")
    if output.startswith("jsonpath="):
        if not name:
            say(render(output[len("jsonpath="):], {"apiVersion": "v1", "kind": "List", "items": [obj for _, obj in found]}))
        elif found:
            say(render(output[len("jsonpath="):], found[0][1]))
    elif found:
        for kind, obj in found:
            row = ["%s/%s" % (NAMES[kind].split(".")[0], obj["metadata"]["name"])]
            if kind == "pods":
                row.append(obj["status"].get("phase", ""))
            if kind == "jobs":
                row.append(" ".join(c["type"] for c in obj["status"].get("conditions", [])) or "Running")
            if "--show-labels" in flags:
                row.append(",".join("%s=%s" % pair for pair in sorted(obj["metadata"].get("labels", {}).items())))
            say(" ".join(row) + "\n")
    elif "--ignore-not-found" not in flags and not forbidden:
        sys.stderr.write("No resources found in %s namespace.\n" % namespace)
    # kubectl prints what it read of the other kinds, then the refusal of pods, and exits 1.
    if forbidden:
        forbid_pods(cluster, namespace, "pods", verb)


def logs(cluster, namespace, opts, flags, words):
    note("calls", "%s logs pods" % cluster)
    kind, _, name = words[1].partition("/")
    if not name:
        kind, name = "pod", kind
    if KINDS.get(kind) == "jobs":
        forbid_pods(cluster, namespace, "pods", "list")
    else:
        forbid_pods(cluster, namespace, "pods/log", "get")
    if kind_of(kind) == "jobs":
        pods = [obj for obj in objects(cluster, "pods") if obj["metadata"]["labels"].get("job-name") == name]
        if not pods:
            refuse("error: timed out waiting for the condition")
        pod = pods[0]
    else:
        pod = find(cluster, "pods", name)
        if pod is None:
            refuse('Error from server (NotFound): pods "%s" not found' % name)
    name = pod["metadata"]["name"]
    run = read_json(run_path(name, ".run.json"))
    verdict = SCENARIO["verdicts"][run["arm"]]
    lines = ["== the stand-in probe, arm %s\n" % run["arm"],
             "CHECK the stand-in case: got [%s] want [refused]\n" % ("refused" if verdict == "pass" else "landed"),
             "JOB-RESULT %s\n" % verdict]
    running = "running" in pod["status"]["containerStatuses"][0]["state"]
    if "-f" in flags and running and SCENARIO.get("early_follow_end") and not os.path.exists(run_path(name, ".early")):
        # The first follow returns with no error while the container runs, having printed the
        # start of the log alone, as a follow of a running container can.
        os.close(os.open(run_path(name, ".early"), os.O_CREAT | os.O_WRONLY))
        say(lines[0])
        return
    say("".join(lines))
    if "-f" in flags and running:
        # The container ends as soon as its log has been followed, and a follow ends with it.
        os.close(os.open(run_path(name, ".followed"), os.O_CREAT | os.O_WRONLY))
        while True:
            advance(run)
            if os.path.exists(run_path(name, ".ended")):
                break
            time.sleep(0.05)
        # Only let the terminal watch record finish once the follow has reported its result.
        if SCENARIO.get("split_lines"):
            half = os.open(run_path(name, ".watch-half"), os.O_RDWR)
            try:
                read_fixture_signal(half, "the partial terminal watch event")
            finally:
                os.close(half)
            follower = os.open(run_path(name, ".follow-pid"), os.O_RDWR)
            try:
                os.write(follower, str(os.getppid()).encode())
            finally:
                os.close(follower)


def delete(cluster, namespace, opts, flags, words):
    kind = kind_of(words[1])
    note("calls", "%s delete %s" % (cluster, kind))
    if kind != "jobs":
        refuse("stand-in kubectl: it deletes Jobs alone")
    name = words[2] if len(words) > 2 else None
    if name:
        jobs = [job for job in [find(cluster, "jobs", name)] if job is not None]
        if not jobs and "--ignore-not-found" not in flags:
            refuse('Error from server (NotFound): jobs.batch "%s" not found' % name)
    else:
        jobs = [job for job in objects(cluster, "jobs") if selected(job, opts.get("selector"))]
    for job in jobs:
        job_name, uid = job["metadata"]["name"], job["metadata"]["uid"]
        remove(cluster, "jobs", job_name)
        note("deleted", "%s %s" % (cluster, job_name))
        # Kueue and the garbage collector: the Job's Workload, and its pod wherever it runs.
        for workload in objects(cluster, "workloads"):
            if workload["metadata"]["labels"].get("kueue.x-k8s.io/job-uid") == uid:
                remove(cluster, "workloads", workload["metadata"]["name"])
        for other in clusters():
            for pod in objects(other, "pods"):
                if pod["metadata"]["labels"].get("controller-uid") == uid:
                    pod_name = pod["metadata"]["name"]
                    remove(other, "pods", pod_name)
                    if not os.path.exists(run_path(pod_name, ".final.json")):
                        write_json(run_path(pod_name, ".final.json"), pod)
                    os.close(os.open(run_path(pod_name, ".ended"), os.O_CREAT | os.O_WRONLY))
                    wake(pod_name)
        say('job.batch "%s" deleted\n' % job_name)


def parse(argv):
    opts, flags, words = {}, set(), []
    i = 0
    while i < len(argv):
        word = argv[i]
        if word in VALUED and not (word == "-f" and words[:1] == ["logs"]):
            if i + 1 >= len(argv):
                refuse("error: flag needs an argument: %s" % word)
            opts[VALUED[word]] = argv[i + 1]
            i += 2
        elif word.startswith("--") and "=" in word:
            key, _, value = word[2:].partition("=")
            opts[key] = value
            i += 1
        elif word.startswith("-"):
            flags.add(word)
            i += 1
        else:
            words.append(word)
            i += 1
    return opts, flags, words


def kubeconfig():
    current, contexts = None, {}
    for path in [path for path in os.environ.get("KUBECONFIG", "").split(":") if path]:
        with open(path) as handle:
            config_file = json.load(handle)
        current = current or config_file.get("current-context")
        for entry in config_file.get("contexts", []):
            contexts.setdefault(entry["name"], entry["context"]["cluster"])
    return current, contexts


def main(argv):
    opts, flags, words = parse(argv)
    current, contexts = kubeconfig()
    if not words:
        refuse("stand-in kubectl: no command")
    if words[0] == "config":
        config(current, contexts, words)
        return
    context = opts.get("context") or current
    if context not in contexts:
        note("calls", "%s %s" % (context, words[0]))
        refuse('error: context "%s" does not exist' % context)
    cluster = contexts[context]
    advance_all()
    handler = {"auth": auth, "create": create, "wait": wait, "get": get, "logs": logs, "delete": delete}.get(words[0])
    if handler is None:
        note("calls", "%s %s unanswered" % (cluster, words[0]))
        refuse("stand-in kubectl: no answer for %s" % " ".join(argv))
    handler(cluster, opts.get("namespace", "default"), opts, flags, words)


main(sys.argv[1:])
STAND_IN
chmod +x "$stand_in"

# The manager's kubeconfig, whose context is current; the workers', with the worker's context and a
# context whose name ends in the worker's name without the `_` before it; one with a second context
# of that worker; one whose current context, the manager's, is named for a worker; and a cluster's
# of its own.
cat > "${temporary_dir}/manager.json" << 'JSON'
{"apiVersion": "v1", "kind": "Config", "current-context": "manager",
 "contexts": [{"name": "manager", "context": {"cluster": "manager"}}]}
JSON
cat > "${temporary_dir}/workers.json" << 'JSON'
{"apiVersion": "v1", "kind": "Config",
 "contexts": [{"name": "gke_example_example-region_worker-a", "context": {"cluster": "worker-a"}},
              {"name": "gke_example_example-region_other-worker-a", "context": {"cluster": "other-worker-a"}}]}
JSON
cat > "${temporary_dir}/twice.json" << 'JSON'
{"apiVersion": "v1", "kind": "Config",
 "contexts": [{"name": "worker-a", "context": {"cluster": "worker-a"}}]}
JSON
cat > "${temporary_dir}/named-for-a-worker.json" << 'JSON'
{"apiVersion": "v1", "kind": "Config", "current-context": "gke_example_example-region_central",
 "contexts": [{"name": "gke_example_example-region_central", "context": {"cluster": "manager"}}]}
JSON
cat > "${temporary_dir}/solo.json" << 'JSON'
{"apiVersion": "v1", "kind": "Config", "current-context": "solo",
 "contexts": [{"name": "solo", "context": {"cluster": "solo"}}]}
JSON
readonly manager_and_workers="${temporary_dir}/manager.json:${temporary_dir}/workers.json"

head_digest=$(printf '%064d' 1)
control_digest=$(printf '%064d' 2)
other_digest=$(printf '%064d' 3)
readonly head_digest control_digest other_digest
readonly head_image="ghcr.io/cybermonklabs/legion-worker@sha256:${head_digest}"
readonly control_image="ghcr.io/cybermonklabs/legion-worker@sha256:${control_digest}"

cases=0
failures=0
case_name=""
case_failed=0
dir=""
status=0

fail() {
  echo "FAIL ${case_name}: $*"
  failures=$((failures + 1))
  case_failed=1
}

# run_case <name> <KUBECONFIG> <scenario> <harness argument>...: one run of the harness, from a
# directory of its own, with the stand-in first on PATH and a TMPDIR of the case's. Its output is
# $dir/out and its exit status $status, and the stand-in's objects and records are under
# $dir/state.
run_case() {
  case_name=$1
  local kubeconfig=$2 scenario=$3
  shift 3
  cases=$((cases + 1))
  case_failed=0
  dir="${temporary_dir}/case-${cases}"
  mkdir -p "$dir/state" "$dir/tmp"
  printf '%s\n' "$scenario" > "$dir/state/scenario.json"
  touch "$dir/state/calls" "$dir/state/created" "$dir/state/deleted" "$dir/state/refused"
  status=0
  local chosen=$harness
  [[ "$scenario" != *'"split_lines": true'* ]] || chosen=$split_harness
  (
    cd "$dir"
    unset LEAK_GUARD_NODE_SELECTOR
    export KUBECONFIG="$kubeconfig" LEAK_GUARD_TEST_STATE="$dir/state" TMPDIR="$dir/tmp"
    export PATH="${temporary_dir}/bin:$PATH"
    exec timeout -k 10 120 bash "$chosen" --namespace builds --node-selector example.com/class=stand-in "$@"
  ) > "$dir/out" 2>&1 < /dev/null || status=$?
}

expect_status() {
  if [ "$status" -ne "$1" ]; then
    fail "the harness exited $status, not $1"
  fi
}

expect_line() {
  if ! grep -qxF -- "$1" "$dir/out"; then
    fail "its output holds no line [$1]"
  fi
}

expect_text() {
  if ! grep -qF -- "$1" "$dir/out"; then
    fail "its output does not say [$1]"
  fi
}

# expect_cleaned: each Job the harness created is deleted on the cluster it was created in, no Job
# is left on any cluster, and no watch that the harness started still runs.
expect_cleaned() {
  local created deleted left pid
  created=$(sort "$dir/state/created")
  deleted=$(sort "$dir/state/deleted")
  if [ -z "$created" ]; then
    fail "the harness created no Job"
  elif [ "$created" != "$deleted" ]; then
    fail "the harness created [$(printf '%s' "$created" | tr '\n' ' ')] and deleted [$(printf '%s' "$deleted" | tr '\n' ' ')]"
  fi
  left=$(find "$dir/state/clusters" -path '*/jobs/*.json' 2> /dev/null | wc -l) || left=0
  if [ "$left" -ne 0 ]; then
    fail "$left Jobs are left"
  fi
  if [ -f "$dir/state/watch-pids" ]; then
    while read -r pid; do
      if alive_stand_in "$pid"; then
        fail "the watch $pid that the harness started still runs"
      fi
    done < "$dir/state/watch-pids"
  fi
}

# expect_no_refused_call: no call of the harness was refused, such as a read of pods on the
# manager, which holds none.
expect_no_refused_call() {
  if [ -s "$dir/state/refused" ]; then
    fail "a cluster refused its calls: $(tr '\n' ';' < "$dir/state/refused")"
  fi
}

# expect_manager_alone: no call of the harness reached a cluster but the manager, and none read a
# log: the pods of a Job that the harness cannot follow to them are read nowhere.
expect_manager_alone() {
  if grep -qvE '^(manager|-) ' "$dir/state/calls"; then
    fail "a call reached a cluster other than the manager: $(grep -vE '^(manager|-) ' "$dir/state/calls" | tr '\n' ';')"
  fi
  if grep -qF ' logs ' "$dir/state/calls"; then
    fail "a call read a log"
  fi
}

report() {
  if [ "$case_failed" -eq 0 ]; then
    echo "ok ${case_name}"
    return
  fi
  echo "  what the harness printed:"
  sed 's/^/    /' "$dir/out"
  echo "  the stand-in's calls, each its cluster, its verb and the kinds it read:"
  sed 's/^/    /' "$dir/state/calls"
}

run_case "the manager places both arms on its worker, which deletes each pod as its container ends, and the worker's probe passes: exit 0, pass on each arm" \
  "$manager_and_workers" '{"manager": "manager", "placement": "worker-a", "verdicts": {"head": "pass", "control": "pass"}}' \
  --image "$head_image" --control "$control_image"
expect_status 0
expect_line "head ($head_image): pass"
expect_line "control ($control_image): pass"
expect_cleaned
expect_no_refused_call
report

run_case "the worker's probe fails: exit 1, fail" \
  "$manager_and_workers" '{"manager": "manager", "placement": "worker-a", "verdicts": {"head": "fail"}}' \
  --image "$head_image"
expect_status 1
expect_line "head ($head_image): fail"
expect_cleaned
expect_no_refused_call
report

run_case "the worker runs an image of another digest than the one named: exit 2, naming the digest" \
  "$manager_and_workers" "{\"manager\": \"manager\", \"placement\": \"worker-a\", \"verdicts\": {\"head\": \"pass\"}, \"ran_digest\": \"${other_digest}\"}" \
  --image "$head_image"
expect_status 2
expect_line "head ($head_image): broken"
expect_text "which does not name the digest sha256:${head_digest}"
expect_cleaned
expect_no_refused_call
report

run_case "the manager places the Job on a worker that no context names: exit 2, naming the worker, and no call reaches it" \
  "$manager_and_workers" '{"manager": "manager", "placement": "worker-b", "verdicts": {"head": "pass"}}' \
  --image "$head_image"
expect_status 2
expect_line "head ($head_image): broken"
expect_text "on the worker worker-b"
expect_manager_alone
expect_cleaned
expect_no_refused_call
report

run_case "the manager places the Job on a worker that two contexts name: exit 2, naming both, and no call reaches it" \
  "${manager_and_workers}:${temporary_dir}/twice.json" '{"manager": "manager", "placement": "worker-a", "verdicts": {"head": "pass"}}' \
  --image "$head_image"
expect_status 2
expect_line "head ($head_image): broken"
expect_text "which more than one context of KUBECONFIG names"
expect_manager_alone
expect_cleaned
expect_no_refused_call
report

run_case "the manager places the Job on a worker whose context is the current one, the manager's own: exit 2, saying so, and no pod is read there" \
  "${temporary_dir}/named-for-a-worker.json" '{"manager": "manager", "placement": "central", "verdicts": {"head": "pass"}}' \
  --image "$head_image"
expect_status 2
expect_line "head ($head_image): broken"
expect_text "is the current one"
expect_manager_alone
expect_cleaned
expect_no_refused_call
report

run_case "the create answers that another controller manages the Job: exit 2, naming it, and no pod is read" \
  "$manager_and_workers" '{"manager": "manager", "placement": "elsewhere", "managed_by": "example.com/other-controller", "verdicts": {"head": "pass"}}' \
  --image "$head_image"
expect_status 2
expect_line "head ($head_image): broken"
expect_text "is managed by example.com/other-controller"
expect_manager_alone
expect_cleaned
expect_no_refused_call
report

run_case "the watch writes each pod line's text and its newline apart, and the follow ends between them: exit 0, pass" \
  "$manager_and_workers" '{"manager": "manager", "placement": "worker-a", "verdicts": {"head": "pass"}, "split_lines": true}' \
  --image "$head_image"
expect_status 0
expect_line "head ($head_image): pass"
expect_cleaned
expect_no_refused_call
report

run_case "the first follow returns with no error before the container ends, with the start of the log alone: it starts again, exit 0, pass" \
  "$manager_and_workers" '{"manager": "manager", "placement": "worker-a", "verdicts": {"head": "pass"}, "early_follow_end": true}' \
  --image "$head_image"
expect_status 0
expect_line "head ($head_image): pass"
expect_cleaned
expect_no_refused_call
report

run_case "a cluster that runs its Job itself, and keeps the pod after it ends: exit 0, pass" \
  "${temporary_dir}/solo.json" '{"placement": null, "verdicts": {"head": "pass"}}' \
  --image "$head_image"
expect_status 0
expect_line "head ($head_image): pass"
expect_cleaned
expect_no_refused_call
report

echo
if [ "$failures" -ne 0 ]; then
  echo "FAIL: $failures checks failed"
  exit 1
fi
echo "PASS: all $cases cases"
