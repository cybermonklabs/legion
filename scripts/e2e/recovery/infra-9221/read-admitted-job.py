import json
import os
from pathlib import Path
from subprocess import check_output, run
import sys
from tempfile import TemporaryDirectory

project = os.environ["RECOVERY_MANAGER_PROJECT"]
cluster = os.environ["RECOVERY_MANAGER_CLUSTER"]
zone = os.environ["RECOVERY_MANAGER_LOCATION"]
context = f"gke_{project}_{zone}_{cluster}"
if len(sys.argv) == 3 and sys.argv[1] == "--dry-run":
    manifest = Path(sys.argv[2]).resolve(strict=True)
    selector = None
elif len(sys.argv) == 2:
    manifest = None
    selector = f"legion-remote-test/run={sys.argv[1]}"
else:
    raise SystemExit("usage: read-admitted-job.py RUN | --dry-run MANIFEST")
with TemporaryDirectory(prefix="task62-admitted-", dir="/dev/shm") as private:
    env = dict(os.environ, KUBECONFIG=str(Path(private) / "config"))
    run(["gcloud", "container", "clusters", "get-credentials", cluster,
         "--location", zone, "--project", project], env=env, check=True, timeout=30)
    kubectl = ["kubectl", "--context", context, "--request-timeout=15s"]
    configs = json.loads(check_output([*kubectl, "get", "multikueueconfigs", "-o", "json"], env=env, timeout=20))
    if not configs.get("items"):
        raise SystemExit("UNKNOWN: the named context returned no manager configuration")
    scoped = [*kubectl, "-n", os.environ["RECOVERY_BUILD_NAMESPACE"]]
    if manifest is not None:
        command = [*scoped, "create", "--dry-run=server", "-f", str(manifest), "-o", "json"]
        job = json.loads(check_output(command, env=env, timeout=20))
    else:
        command = [*scoped, "get", "jobs", "-l", selector, "-o", "json"]
        jobs = json.loads(check_output(command, env=env, timeout=20))["items"]
        if len(jobs) != 1:
            raise SystemExit(f"UNKNOWN: manager returned {len(jobs)} jobs for the exact run label")
        job, = jobs
    managed_by = job["spec"].get("managedBy")
    if managed_by != "kueue.x-k8s.io/multikueue":
        raise SystemExit(f"unexpected manager ownership: {managed_by!r}")
    expected = json.loads(os.environ["RECOVERY_EXPECTED_LABELS"])
    for labels in (job["metadata"]["labels"], job["spec"]["template"]["metadata"]["labels"]):
        if any(labels.get(key) != value for key, value in expected.items()):
            raise SystemExit("job or pod template has unexpected owner, project or session labels")
    print(json.dumps({"job": job["metadata"]["name"], "managedBy": managed_by, "labels": expected}))
