from hashlib import sha256
from os import environ, execve
from pathlib import Path
from shlex import join
from shutil import which
from sys import argv


arms = ("control", "candidate", "api", "served", "served-tools", "served-workspace")
if len(argv) != 3 or argv[1] not in ("dry-run", "run") or argv[2] not in arms:
    raise SystemExit("usage: submit-send-replay.py {dry-run|run} {" + "|".join(arms) + "}")
action, arm = argv[1:]
root = Path(__file__).resolve().parent
runner = Path(environ["RECOVERY_BUILD_RUNNER"])
runner_hash = "bc9ef726b907406be7e7343f0d80e43538154959dc296a8d2557448b92b1f11c"
if sha256(runner.read_bytes()).hexdigest() != runner_hash:
    raise SystemExit("the Build Service runner has changed")
base = "fa855bddcfaa3d2868b0f6045f0bfb3006a4cb44"
candidate_tree = "ec52b5119afb97c0fc838abd4425b720709a5c06"
control_tree = "586b68fab08de5ecc80dc2749d7b4f81d12a4c69"
inputs = [
    ("send-receipt-candidate.patch", "send-candidate.patch", "candidate-", ".patch", "1798485131460730",
     "97b845ebd150b2126b087d19bc027428e9d03ecb3b0da085167592c28125a7c9"),
]
extra = []
if arm == "api":
    name = "send-api-checks.sh"
    inputs.append((name, name, "api-checks-", ".sh", "1798485312382314",
                   "c1c0d6e191cc3224452889dd04317cce8529600e259dc04c54b5c8b206f5b5e7"))
    kind, title = "send-api-checks", "Send recovery Dispatch API"
    artifacts = "/work/send-api-checks"
    command = 'bash "$RT_INPUTS/send-api-checks.sh"'
    extra = ["--second-ref", "7ee0342e02fabb0e044799cbe7aff5ebe27b4968"]
elif arm == "served":
    name = "send-served-checks.sh"
    inputs.append((name, name, "served-checks-", ".sh", "1798485459073510",
                   "351c97f4c5b63cb968234847d53ac88fe958e47da8b6bcbc0b64799e9e7a43c2"))
    kind, title = "send-served-checks", "Send recovery browser and host scenarios"
    artifacts = "/work/send-served-checks"
    command = 'bash "$RT_INPUTS/send-served-checks.sh"'
    extra = ["--browser", "--omp"]
elif arm == "served-tools":
    name = "send-served-tools.sh"
    inputs.append((name, name, "served-tools-", ".sh", "1798485691644628",
                   "867c72b20d4078f7c2d5cc1249adea05778084adac3a8deb331a13f588e57702"))
    kind, title = "send-served-checks", "Send recovery browser and host scenarios with image tools"
    artifacts = "/work/send-served-checks"
    command = 'bash "$RT_INPUTS/send-served-tools.sh"'
    extra = ["--browser", "--omp"]
elif arm == "served-workspace":
    name = "send-served-workspace.sh"
    inputs.append((name, name, "served-workspace-", ".sh", "1798485898784562",
                   "9a83a725ddc8b94e08e400d2f3a82b1d8443ba99f47212e0807214147b5f0d54"))
    kind, title = "send-served-checks", "Send recovery browser and host scenarios from Dispatch workspace"
    artifacts = "/work/send-served-checks"
    command = 'bash "$RT_INPUTS/send-served-workspace.sh"'
    extra = ["--browser", "--omp"]
else:
    inputs.append(("send-native-replay.sh", "send-native-replay.sh", "runner-", ".sh", "1798485141258829",
                   "5a38625b15850fe1d49e3bf0fa6c7fef22c3dbef7e55717910a0e3605ef9be80"))
    kind, title = "send-native-replay", f"Send recovery Codex {arm}"
    artifacts = "/work/send-native-replay"
    parameters = [base, candidate_tree]
    if arm == "control":
        inputs.append(("send-replay-control.patch", "send-replay-control.patch", "control-", ".patch", "1798485131083003",
                       "9bb218ec4f80b34be6035392a99a622fc90e08ce3932b22724664b480af6ae80"))
        parameters += [control_tree, "//packages/claude-envoy:bun_test_codex_native_relay_admission",
                       "committed Dispatch accept recovers its retained body before handoff journaling"]
    command = 'bash "$RT_INPUTS/send-native-replay.sh" ' + join(parameters)
log = root / f"send-native-{arm}-{action}.log"
if log.exists():
    raise SystemExit(f"the input already has a log: {log}")
args = [which("bash"), str(runner), "--ref", base, "--namespace", environ["RECOVERY_BUILD_NAMESPACE"], "--project", environ["RECOVERY_BUILD_PROJECT"],
        "--owner", environ["RECOVERY_BUILD_OWNER"], "--kind", kind, "--title", title,
        "--class", environ["RECOVERY_BUILD_CLASS"], "--one-shot", "--cpus", "7", "--cpu-request", "5",
        "--mem", "12Gi", "--mem-request", "6Gi", "--deadline", "3500", "--work-disk", "32Gi",
        "--size-source", "placeholder", "--artifacts", artifacts, "--out", str(log), *extra]
if action == "dry-run":
    args.append("--dry-run")
for local, remote, prefix, suffix, generation, digest in inputs:
    if sha256((root / local).read_bytes()).hexdigest() != digest:
        raise SystemExit(f"input {local} changed")
    obj = f'{environ["RECOVERY_INPUT_PREFIX"]}/{prefix}{digest}{suffix}'
    args += ["--input", f"{remote}={obj}#{generation}@{digest}"]
args += ["--sh", command]
clean = {key: value for key, value in environ.items()
         if key not in ("VIRTUAL_ENV", "UV_PROJECT_ENVIRONMENT", "PYTHONPATH", "DOCKER_CONFIG", "KUBECONFIG")}
execve(args[0], args, clean)
