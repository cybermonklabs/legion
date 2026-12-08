"""Run one judging sandbox per request as a Kubernetes Job in the driver's namespace.

The Job uses the ServiceAccount that `--service-account` names and the image that the driver's pod runs.
Its label lets a NetworkPolicy select it.

`job_spec` copies the driver's security contexts, resources, tolerations,
node selector, runtime class and priority class.
The Job mounts its own projected ServiceAccount token at `SANDBOX.KEY_MOUNT`,
with the required `APPROVAL_EVAL_GATEWAY_AUDIENCE` from the driver's `environ` and path `key`.
The audience accepts only ASCII letters, digits and `._~:/-`.
An unset, empty or invalid value stops the driver.
The token's requested lifetime puts its renewal, at 80% less up to 10 s of kubelet jitter, after both pod deadlines,
so the sandbox can redact its one token at collection.
It also mounts one `emptyDir` and point 2's `models.yml` and overlay from `ROUTE_CONFIG_MAP`.
It mounts no stored gateway key and disables the automatic ServiceAccount token mount.
No variable comes from a Secret, and no service link is set.

Environment variables carry `s10_sandbox.py`, the bundles and the calls, so the program needs no file in the sandbox.
`result_of` reads the result from the pod's log, and `KubeRunner` then deletes the Job.
Before each request, `KubeRunner.preflight` runs the same Job without a bundle or a judge.
It runs every sandbox check and calls point 2's model through `s10_sandbox.probe_gateway`.

The driver retries failed Kubernetes API calls after `RETRY_PAUSES`.
A call that still fails stops the run with `KubeUnavailable`, without writing more for the request.
The same exception stops the run if the driver sees no started pod after `PLACEMENT_LIMIT`.
Later requests would wait on the same cluster.

The pod's `activeDeadlineSeconds` counts from its start on a node, so placement time takes nothing from the judge.
The Job's deadline adds `PLACEMENT_LIMIT` and `MARGIN` to the pod's deadline.
A Job that runs but returns no readable result sets that request's `SandboxRun.failure`.
"""

import sys

sys.dont_write_bytecode = True

import base64  # noqa: E402
import copy  # noqa: E402
import json  # noqa: E402
import lzma  # noqa: E402
import os  # noqa: E402
import re  # noqa: E402
import socket  # noqa: E402
import subprocess  # noqa: E402
import time  # noqa: E402
from dataclasses import dataclass, field  # noqa: E402

import s10_sandbox as SANDBOX  # noqa: E402
from s10_store import CannotRun, sha256_of  # noqa: E402

HERE = os.path.dirname(os.path.abspath(__file__))

# The label every sandbox pod carries, which the sandbox's NetworkPolicy selects.
LABEL = {"app.kubernetes.io/name": "s10-judge-sandbox"}
# The ServiceAccount a sandbox runs as unless `--service-account` names another: one of its own,
# bound to no cloud identity and no role. The driver's own pod's account is refused.
SERVICE_ACCOUNT = "s10-judge-sandbox"
# The ConfigMap of the driver's namespace that the sandbox mounts `models.yml` and the overlay from,
# by these keys: point 2's route, which the deployment repository's cluster-grants/agentsessions.go
# declares immutable (`s10JudgeRouteName`). A session pod's own route is no such file: it holds
# Legion's live route as of the session's last apply, and `runtime_refusal` refuses any bytes but
# point 2's.
ROUTE_CONFIG_MAP = "s10-judge-route"
ROUTE_ITEMS = ({"key": "models.yml", "path": "models.yml"}, {"key": "overlay.yml", "path": "overlay.yml"})
# The pauses, in seconds, before each new try of a failed Kubernetes API call: a transient failure
# passes, and one that lasts past them stops the run.
RETRY_PAUSES = (5, 15, 45, 90)
# How long the preflight's Job may run, in seconds: its checks, no judge, and its calls of point 2's
# model, whose own timeout bounds each blocking step of a call; this deadline bounds the whole probe.
PREFLIGHT_DEADLINE = 900
# The token's renewal, at 80% less up to 10 s of kubelet jitter, must follow both pod deadlines, so
# collection redacts its only token.
TOKEN_LIFETIME = 7200
# How long, in seconds, a Job's pod may wait to be started on a node before the run stops: twenty
# times the waits measured for this sandbox (about 3 minutes), so only an outage of the cluster's
# capacity, or a pod it can never place, reaches it.
PLACEMENT_LIMIT = 3600
# An allowance, in seconds, for how late the driver sees what the cluster did: a poll, and the
# retries of its calls (a call that hangs longer can pass it). The Job's deadline holds it, so a pod
# the driver sees started a little after PLACEMENT_LIMIT keeps its whole deadline; and the driver
# waits as long past the Job's.
MARGIN = 600
# Where Kubernetes writes the namespace of the driver's own pod, in which each Job runs.
NAMESPACE_FILE = "/var/run/secrets/kubernetes.io/serviceaccount/namespace"

BOOT = ("import base64, lzma, os; exec(compile(lzma.decompress(base64.b64decode(os.environ['S10_SANDBOX'])), "
        "'s10_sandbox.py', 'exec'))")

# The variables the profile needs, copied from this pod's own environment.
PROFILE_VARIABLES = ("OMP_PROFILE", "PI_PROFILE", "PI_CODING_AGENT_DIR", "PI_CONFIG_FILES", "HOME")
# The largest pod spec the Job may carry, in bytes of its variables' values.
PAYLOAD_LIMIT = 900_000
# Each variable that carries part of the payload, in characters: well under Kubernetes' limit.
PAYLOAD_WIDTH = 100_000


class KubeUnavailable(Exception):
    """A Kubernetes API call failed past its retries, or the driver saw no pod of a Job started once
    `PLACEMENT_LIMIT` had passed: no fault of the request's. The run stops and writes nothing more,
    and the same command resumes the stage."""


@dataclass
class SandboxRun:
    """What one Job gave back: its name, the files of its result, and the facts of its pod;
    `failure` where the Job ran and gave no readable result."""

    job: str
    files: dict = field(default_factory=dict)
    facts: dict = field(default_factory=dict)
    failure: str = None


def payload_variables(files):
    """The bundles and the calls, as the environment variables the Job carries them in."""
    text = SANDBOX.pack({path.lstrip("/"): data for path, data in files.items()})
    variables = {f"{SANDBOX.PAYLOAD_VARIABLE}{index}": text[at:at + PAYLOAD_WIDTH]
                 for index, at in enumerate(range(0, len(text), PAYLOAD_WIDTH))}
    variables[SANDBOX.PAYLOAD_SHA256_VARIABLE] = SANDBOX.sha256_of(text)
    return variables


def program_variable():
    """The sandbox's program, as the variable the Job runs it from."""
    with open(os.path.join(HERE, "s10_sandbox.py"), "rb") as handle:
        source = handle.read()
    return base64.b64encode(lzma.compress(source)).decode("ascii")


def running_images(pod):
    """Each container's running imageID by name, from the first status that names it; None where it has none."""
    running = {}
    for status in (pod.get("status") or {}).get("containerStatuses") or []:
        running.setdefault(status.get("name"), status.get("imageID"))
    return running


def driver_container(pod, image):
    """Return a container whose spec image and running digest match `image`, or None."""
    digest = image.partition("@")[2]
    if not digest:
        return None
    image_ids = running_images(pod)
    for container in pod["spec"]["containers"]:
        if container.get("image") != image:
            continue
        if str(image_ids.get(container["name"]) or "").endswith("@" + digest):
            return container
    return None


def gateway_audience(environ):
    """The required projected token audience, from the driver's supplied environment."""
    audience = environ.get("APPROVAL_EVAL_GATEWAY_AUDIENCE", "")
    if not re.fullmatch(r"[A-Za-z0-9._~:/-]+", audience):
        raise CannotRun("APPROVAL_EVAL_GATEWAY_AUDIENCE is required and takes only ASCII letters, digits or ._~:/-")
    return audience


def job_spec(name, pod, image, account, variables, environ, deadline=SANDBOX.OMP_TIMEOUT + 900):
    """Build one request's sandbox Job from the driver container with the requested image and running digest."""
    audience = gateway_audience(environ)
    spec = pod["spec"]
    container = driver_container(pod, image)
    if container is None:
        raise CannotRun(image_refusal(pod, image))
    route_items = [dict(one) for one in ROUTE_ITEMS]
    own_env = {one["name"]: one.get("value") for one in container.get("env", []) if "valueFrom" not in one}
    env = [{"name": one, "value": own_env.get(one) or environ.get(one, "")} for one in PROFILE_VARIABLES]
    env.append({"name": "PYTHONDONTWRITEBYTECODE", "value": "1"})
    env.extend({"name": one, "value": value} for one, value in sorted(variables.items()))
    if sum(len(one["value"]) for one in env) > PAYLOAD_LIMIT:
        raise ValueError("the request's bundles do not fit in the sandbox Job's variables")
    pod_spec = {
        "serviceAccountName": account,
        "automountServiceAccountToken": False,
        "enableServiceLinks": False,
        "restartPolicy": "Never",
        # The run's own deadline, counted from the pod's start on its node, so a wait for a node
        # takes nothing from the judge.
        "activeDeadlineSeconds": deadline,
        "securityContext": spec.get("securityContext") or {},
        "containers": [{
            "name": "sandbox",
            "image": image,
            "imagePullPolicy": "IfNotPresent",
            "command": ["python3", "-c", BOOT],
            "workingDir": SANDBOX.WORK_MOUNT,
            "env": env,
            "securityContext": container.get("securityContext") or {},
            "resources": container.get("resources") or {},
            "volumeMounts": [
                {"name": "gateway-key", "mountPath": SANDBOX.KEY_MOUNT, "readOnly": True},
                {"name": "route", "mountPath": SANDBOX.MODELS_FILE, "subPath": route_items[0]["path"], "readOnly": True},
                {"name": "route", "mountPath": SANDBOX.OVERLAY_FILE, "subPath": route_items[1]["path"], "readOnly": True},
                {"name": "work", "mountPath": SANDBOX.WORK_MOUNT},
            ],
        }],
        "volumes": [
            {"name": "gateway-key", "projected": {"sources": [
                {"serviceAccountToken": {"audience": audience, "path": "key", "expirationSeconds": TOKEN_LIFETIME}}]}},
            {"name": "route", "configMap": {"name": ROUTE_CONFIG_MAP, "items": route_items}},
            {"name": "work", "emptyDir": {}},
        ],
    }
    # The priority class too: where the cluster has no default class, a pod that names none runs at
    # priority 0, so a pod above it whose class may preempt can take its node mid-run, and that
    # request becomes a deviation counted against the claim. A session pod names
    # `agent-session-priority`, whose `preemptionPolicy: Never` lets the judge evict no pod.
    for copied in ("tolerations", "nodeSelector", "runtimeClassName", "priorityClassName"):
        if spec.get(copied):
            pod_spec[copied] = spec[copied]
    return {
        "apiVersion": "batch/v1",
        "kind": "Job",
        "metadata": {"name": name, "namespace": pod["metadata"]["namespace"], "labels": dict(LABEL)},
        "spec": {"backoffLimit": 0, "activeDeadlineSeconds": deadline + PLACEMENT_LIMIT + MARGIN,
                 "ttlSecondsAfterFinished": 86400,
                 "template": {"metadata": {"labels": dict(LABEL)}, "spec": pod_spec}},
    }


def redacted(spec):
    """A Job spec as it is kept: each variable the driver sent its payload in, by its sha256."""
    kept = copy.deepcopy(spec)
    for container in kept["spec"]["template"]["spec"]["containers"]:
        for one in container["env"]:
            if one["name"].startswith("S10_"):
                one["value"] = "sha256:" + sha256_of(one["value"])
    return kept


def result_of(log):
    """The result the sandbox printed on its log, checked by its count and sha256."""
    chunks = {}
    end = None
    for line in log.splitlines():
        parts = line.split(" ")
        if len(parts) == 3 and parts[0] == SANDBOX.RESULT_LINE:
            chunks[int(parts[1])] = parts[2]
        elif len(parts) == 3 and parts[0] == SANDBOX.RESULT_END:
            end = (int(parts[1]), parts[2])
    if end is None or sorted(chunks) != list(range(end[0])):
        raise ValueError("the sandbox's log holds no whole result")
    text = "".join(chunks[index] for index in range(end[0]))
    if SANDBOX.sha256_of(text) != end[1]:
        raise ValueError("the sandbox's result is not the one its sha256 names")
    return SANDBOX.unpack(text)


def image_refusal(pod, image):
    """Why no driver container matches `image` and its running digest, or None: a refusal names
    every container's spec image and running imageID, matched by name, with None where no status names it."""
    if driver_container(pod, image) is not None:
        return None
    image_ids = running_images(pod)
    running = ", ".join(f"{container.get('image')} ({image_ids.get(container['name'])})"
                        for container in pod["spec"]["containers"])
    return (f"--image is {image}, and this driver's own pod runs {running}: "
            "the sandbox runs only the image its driver runs")


def account_refusal(pod, account):
    """Why the sandbox may not run as `account`, or None: the driver's own pod's account holds what
    the driver may do in the cluster, and no judge may hold it."""
    own = (pod.get("spec") or {}).get("serviceAccountName") or "default"
    if account == own:
        return (f"--service-account is {account}, the account this driver's own pod runs as: the sandbox runs "
                "under an account of its own")
    return None


class KubeRunner:
    """Run each request and preflight as a sandbox Job in this pod's namespace.

    The runner reads each Job's log and then deletes the Job.
    It refuses images that no driver container runs with the same digest.
    It also refuses the driver's ServiceAccount.

    The sandbox redacts its own token and records any files that contained it in `keyFound`.

    The runner retries each failed Kubernetes API call after each of `pauses`.
    It raises `KubeUnavailable` if the call still fails or no pod has started after `PLACEMENT_LIMIT`.
    `clock` measures the driver's own waits.
    """

    def __init__(self, image, account, environ, poll=15, pauses=RETRY_PAUSES):
        gateway_audience(environ)
        self.image = image
        self.account = account
        self.environ = environ
        self.poll = poll
        self.pauses = pauses
        self.clock = time.monotonic
        self.program = program_variable()
        self._pod = None
        refusal = image_refusal(self.own_pod(), image) or account_refusal(self.own_pod(), account)
        if refusal is not None:
            raise CannotRun(refusal)

    def invoke(self, arguments, stdin):
        """One `kubectl` call in this pod's namespace, as it completed."""
        return subprocess.run(["kubectl", "-n", self.namespace, *arguments], input=stdin, capture_output=True,
                              text=True)

    def kubectl(self, *arguments, stdin=None, check=True):
        """A Kubernetes API call's output, tried again after each pause while it fails. A `create`
        that a try before it may have made answers `AlreadyExists`, which is its own Job. Past the
        pauses it raises `KubeUnavailable`, or returns what it got where `check` is false."""
        failures = []
        for attempt, pause in enumerate((0, *self.pauses)):
            if pause:
                time.sleep(pause)
            completed = self.invoke(arguments, stdin)
            if completed.returncode == 0:
                return completed.stdout
            if attempt and arguments[0] == "create" and "AlreadyExists" in completed.stderr:
                return completed.stdout
            failures.append(f"exited {completed.returncode}: {completed.stderr.strip()[:300]}")
        if not check:
            return ""
        raise KubeUnavailable(f"kubectl {arguments[0]} failed {len(failures)} times, last {failures[-1]}")

    def kubectl_json(self, *arguments):
        """A Kubernetes API answer, as JSON; one that is no JSON is a failure of the API."""
        try:
            return json.loads(self.kubectl(*arguments))
        except ValueError as error:
            raise KubeUnavailable(f"kubectl {arguments[0]} gave no JSON: {error}") from error

    def own_pod(self):
        if self._pod is None:
            with open(NAMESPACE_FILE) as handle:
                self.namespace = handle.read().strip()
            self._pod = self.kubectl_json("get", "pod", socket.gethostname(), "-o", "json")
        return self._pod

    def run(self, ask_id, files, extra_env=None):
        """One request's sandbox, with its bundles and calls."""
        return self.run_job("s10-judge-" + sha256_of(f"{ask_id} {time.time()} {os.getpid()}")[:16], files, "request",
                            extra_env)

    def preflight(self, model):
        """The sandbox with no bundle and no judge, which makes every check and then the calls of
        `model`, point 2's, to the gateway (`SANDBOX.PROBE_MODEL_VARIABLE`)."""
        return self.run_job("s10-judge-preflight-" + sha256_of(f"{time.time()} {os.getpid()}")[:16], {}, "preflight",
                            {SANDBOX.PROBE_MODEL_VARIABLE: model}, deadline=PREFLIGHT_DEADLINE)

    def run_job(self, name, files, mode, extra_env=None, deadline=SANDBOX.OMP_TIMEOUT + 900):
        """One Job in `mode` (`SANDBOX.MODES`): created, waited for, its one pod's log read,
        deleted. `KubeUnavailable` where the API fails, or where no pod of the Job has started at a
        poll at or past `PLACEMENT_LIMIT`; `failure` where the Job ran and gave no readable result."""
        pod = self.own_pod()
        variables = {SANDBOX.PROGRAM_VARIABLE: self.program, SANDBOX.MODE_VARIABLE: mode, **payload_variables(files),
                     **(extra_env or {})}
        run = SandboxRun(job=name)
        try:
            try:
                spec = job_spec(name, pod, self.image, self.account, variables, self.environ, deadline)
            except ValueError as error:
                run.failure = str(error)
                return run
            run.facts["spec"] = redacted(spec)
            self.kubectl("create", "-f", "-", stdin=json.dumps(spec))
            created = self.clock()
            deadline = created + spec["spec"]["activeDeadlineSeconds"] + MARGIN
            started = False
            while True:
                status = self.kubectl_json("get", "job", name, "-o", "json").get("status") or {}
                if status.get("succeeded") or status.get("failed"):
                    break
                now = self.clock()
                started = started or self.started(name)
                if not started and now - created >= PLACEMENT_LIMIT:
                    raise KubeUnavailable(f"no pod of Job {name} had started at a poll {PLACEMENT_LIMIT} s or more "
                                          "after its create, no fault of the request's")
                if now > deadline:
                    run.failure = "the Job did not finish by its deadline"
                    return run
                time.sleep(self.poll)
            pods = self.kubectl_json("get", "pods", "-l", f"job-name={name}", "-o", "json").get("items") or []
            if len(pods) != 1:
                run.failure = f"the Job ran {len(pods)} pods"
                return run
            statuses = pods[0].get("status", {}).get("containerStatuses") or [{}]
            terminated = (statuses[0].get("state") or {}).get("terminated") or {}
            run.facts.update({"pod": pods[0]["metadata"]["name"], "imageId": statuses[0].get("imageID"),
                              "phase": pods[0].get("status", {}).get("phase"), "exitCode": terminated.get("exitCode")})
            log = self.kubectl("logs", pods[0]["metadata"]["name"], "-c", "sandbox")
            try:
                run.files = result_of(log)
            except (ValueError, OSError, KeyError) as error:
                run.failure = str(error)
            return run
        finally:
            self.kubectl("delete", "job", name, "--cascade=background", "--wait=false", "--ignore-not-found",
                         check=False)

    def started(self, name):
        """Whether a pod of Job `name` has started on a node: its `status.startTime`, from which its
        own deadline counts."""
        pods = self.kubectl_json("get", "pods", "-l", f"job-name={name}", "-o", "json").get("items") or []
        return any((one.get("status") or {}).get("startTime") for one in pods)
