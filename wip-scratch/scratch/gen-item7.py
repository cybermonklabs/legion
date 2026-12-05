"""Build the scratch workflow of INFRA-7846's W10 item 7 from the real workflow files of the
branch, so each guard, cleanup and second-path step runs with its own text.

python3 gen-item7.py <repository root> > scratch-infra-7846.yaml
"""
import copy
import sys

import yaml

root = sys.argv[1]
browser = yaml.safe_load(open(f"{root}/.github/workflows/dispatch-browser.yaml"))
two = yaml.safe_load(open(f"{root}/.github/workflows/ci-job-dispatch-two-builds.yaml"))

shard = browser["jobs"]["shard"]
steps = shard["steps"]


def by(key, value):
    for step in steps:
        if step.get(key) == value:
            return copy.deepcopy(step)
    raise SystemExit(f"no shard step with {key}={value}")


def second(name_part):
    for step in steps:
        if step.get("name", "").startswith(name_part):
            return copy.deepcopy(step)
    raise SystemExit(f"no shard step named {name_part}")


checkout = copy.deepcopy(steps[0])
bin_first = by("id", "binaries")
bin_guard = by("id", "binaries-cut")
bin_second = second("Download the binaries again")
dash_first = by("id", "dashboard")
dash_guard = by("id", "dashboard-cut")
dash_second = second("Download the dashboard again")


def named(step, artifact):
    """The step with the run's artifact base name, which inputs.job gives in the real workflow."""
    step = copy.deepcopy(step)
    if "with" in step:
        step["with"]["name"] = artifact
    if "run" in step:
        step["run"] = step["run"].replace('"${{ inputs.job }}-binaries"', f'"{artifact}"')
        step["run"] = step["run"].replace('"${{ inputs.job }}-dashboard"', f'"{artifact}"')
    return step


def replaced(first, run):
    """The first step, its id, display name, limit and continue-on-error kept, running `run`."""
    step = {k: first[k] for k in ("id", "name", "timeout-minutes", "continue-on-error")}
    step["run"] = run
    return step


def show(path):
    return {"name": "Show what the second read placed", "run": f"ls -la {path}"}


hang = 'echo "first step started at $(date -u +%FT%T.%3NZ)"; sleep 200'
jobs = {}
jobs["prep"] = {
    "runs-on": "ubuntu-24.04",
    "timeout-minutes": 5,
    "steps": [
        {"name": "Make two small artifacts", "run": "mkdir -p b d && echo binaries > b/one && echo dashboard > d/index.html"},
        {"uses": "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a", "with": {"name": "scratch-binaries", "path": "b"}},
        {"uses": "actions/upload-artifact@043fb46d1a93c77aae656e7c1c64a875d1fc6a0a", "with": {"name": "scratch-dashboard", "path": "d"}},
    ],
}

# 1. A two-builds job whose first checkout hangs past its limit.
tsteps = two["jobs"]["dispatch-two-builds"]["steps"]
t_first, t_guard, t_clean, t_second = (copy.deepcopy(s) for s in tsteps[:4])
assert t_first["id"] == "checkout" and t_guard["id"] == "checkout-cut", (t_first, t_guard)
jobs["two-builds-hang"] = {
    "runs-on": "ubuntu-24.04",
    "timeout-minutes": 15,
    "steps": [replaced(t_first, hang), t_guard, t_clean, t_second,
              {"name": "Show the tree the second checkout placed",
               "run": "git log -1 --format='%H %s' && test -f .github/scripts/first-try-cut.sh && echo complete"}],
}

# 2. A shard job, in its container with the runner mount, whose first dashboard read hangs.
jobs["shard-hang"] = {
    "needs": ["prep"],
    "runs-on": "ubuntu-24.04",
    "timeout-minutes": 15,
    "container": copy.deepcopy(shard["container"]),
    "steps": [checkout,
              replaced(dash_first, 'pgrep -a Runner.Worker || echo "no Runner.Worker is visible in this container"; ' + hang),
              dash_guard, named(dash_second, "scratch-dashboard"),
              show("packages/dispatch/out/dispatch-e2e-dashboard-2")],
}

# 3. A first read and its second read given an artifact no job uploads; the first read ends at once.
jobs["absent-artifact"] = {
    "needs": ["prep"],
    "runs-on": "ubuntu-24.04",
    "timeout-minutes": 15,
    "steps": [checkout, named(dash_first, "scratch-absent"), dash_guard, named(dash_second, "scratch-absent")],
}

# 4. A first read that fails with a permanent answer 5 s before its limit.
jobs["late-permanent"] = {
    "needs": ["prep"],
    "runs-on": "ubuntu-24.04",
    "timeout-minutes": 15,
    "steps": [checkout, replaced(dash_first, 'echo "started at $(date -u +%FT%T.%3NZ)"; sleep 115; echo "a permanent answer at $(date -u +%FT%T.%3NZ)"; exit 1'),
              dash_guard, named(dash_second, "scratch-dashboard")],
}

# 5. A first read that hangs, and a second read given the absent artifact.
jobs["cut-then-absent"] = {
    "needs": ["prep"],
    "runs-on": "ubuntu-24.04",
    "timeout-minutes": 15,
    "steps": [checkout, replaced(dash_first, hang), dash_guard, named(dash_second, "scratch-absent")],
}

# 6. The binaries' first read hangs and recovers; the dashboard's first read then ends on a
# permanent answer.
jobs["binaries-recovered-dashboard-absent"] = {
    "needs": ["prep"],
    "runs-on": "ubuntu-24.04",
    "timeout-minutes": 15,
    "steps": [checkout, replaced(bin_first, hang), bin_guard, named(bin_second, "scratch-binaries"),
              show("packages/envoy/out/dispatch-e2e-binaries-2"),
              named(dash_first, "scratch-absent"), dash_guard, named(dash_second, "scratch-absent")],
}

doc = {
    "name": "scratch INFRA-7846",
    "on": "pull_request",
    "permissions": {"contents": "read", "actions": "read"},
    "jobs": jobs,
}
print("# Scratch controls of INFRA-7846 (plan W10 item 7, check c-step-second-path). Not to be merged.")
print("# Generated from the branch's dispatch-browser.yaml and ci-job-dispatch-two-builds.yaml.")
print(yaml.safe_dump(doc, sort_keys=False, width=200).replace("'on':", "on:"))
