from pathlib import Path
from os import execve, environ
from sys import argv
import hashlib
import shutil

root = Path(__file__).resolve().parent
phase = argv[1] if len(argv) > 1 else "dry-run"
variant = argv[2] if len(argv) > 2 else "diagnostic"
hashes = {
    "diagnostic": "237658911ff3307964579839a3b4d3ffe1d586195dc2ad8a65edb64e3143cf8d",
    "phase-owner-ready": "e956471212d2d712baf3a0513c52ca4c981f6583532d964d43ac284f5300f2eb",
    "phase-owner-settled": "870f36308ef10f8aa5309417dc70400f4f152bfa0c303c4238499582d3dac722",
    "phase-owner-observed": "ef651a7c70ffeda00ff7211ff34f9081bf0078bd3261e122bdfe1c154a357e36",
}
if len(argv) > 3 or phase not in ("dry-run", "run") or variant not in hashes:
    raise SystemExit(f"usage: submit-diagnostic.py [dry-run|run] [{'|'.join(hashes)}]")
out_name = phase if variant == "diagnostic" else f"{variant}-{phase}"
runner = Path(environ["RECOVERY_BUILD_RUNNER"])
expected_runner = "bc9ef726b907406be7e7343f0d80e43538154959dc296a8d2557448b92b1f11c"
if hashlib.sha256(runner.read_bytes()).hexdigest() != expected_runner:
    raise SystemExit("runner changed before invocation")
command = (root / f"{variant}.sh").read_text()
if hashlib.sha256(command.encode()).hexdigest() != hashes[variant]:
    raise SystemExit("test command changed before invocation")
args = [
    shutil.which("bash"), str(runner),
    "--ref", "9d3ea86770b742b1b3668387187841616107e638",
    "--namespace", environ["RECOVERY_BUILD_NAMESPACE"], "--project", environ["RECOVERY_BUILD_PROJECT"], "--owner", environ["RECOVERY_BUILD_OWNER"],
    "--kind", "legion-remote-test", "--title", "Task 62 pause-resume diagnosis",
    "--class", environ["RECOVERY_BUILD_CLASS"], "--one-shot", "--omp",
    "--cpus", "7", "--cpu-request", "5", "--mem", "8Gi", "--mem-request", "6Gi",
    "--deadline", "1400", "--work-disk", "24Gi",
    "--artifacts", "/work/receipt-evidence",
    "--input", environ["RECOVERY_TASK62_INPUT"],
    "--out", str(root / (out_name + ".log")),
]
if phase == "dry-run":
    args.append("--dry-run")
args.extend(["--sh", command])
clean = {key: value for key, value in environ.items() if key not in ("VIRTUAL_ENV", "UV_PROJECT_ENVIRONMENT", "PYTHONPATH", "DOCKER_CONFIG", "KUBECONFIG")}
clean["OMP_SESSION_ID"] = environ["OMP_SESSION_ID"]
execve(args[0], args, clean)
