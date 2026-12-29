#!/usr/bin/env bash
set -euo pipefail
exec python3 - "$@" <<'PY'
import hashlib
import json
import os
from pathlib import Path
import re
import shutil
import socket
import stat
import subprocess
import sys


def fail(message):
    raise SystemExit(f"codex-new-pod: {message}")


def run(argv, **kwargs):
    return subprocess.check_output(argv, **kwargs)


def docker(*args, **kwargs):
    return run(["docker", *args], **kwargs)


def load(stage):
    stage = Path(stage).resolve()
    return stage, json.loads((stage / "container.json").read_text())


def dead_socket(path):
    descriptor = os.open(os.path.dirname(path), os.O_RDONLY | os.O_DIRECTORY)
    endpoint = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    endpoint.settimeout(0.25)
    try:
        endpoint.connect(f"/proc/self/fd/{descriptor}/{os.path.basename(path)}")
    except ConnectionRefusedError:
        return
    except OSError as error:
        fail(f"cannot establish that issue socket is dead: {path}: {error}")
    else:
        fail(f"issue socket still accepts connections: {path}")
    finally:
        endpoint.close()
        os.close(descriptor)


def inventory(root):
    result = {}
    for at in sorted([root, *root.rglob("*")]):
        info = at.lstat()
        relative = "." if at == root else str(at.relative_to(root))
        entry = {"device": info.st_dev, "inode": info.st_ino, "mode": stat.S_IMODE(info.st_mode)}
        if at.is_symlink():
            entry.update(type="symlink", target=os.readlink(at))
        elif at.is_dir():
            entry["type"] = "directory"
        elif at.is_file():
            entry.update(type="file", size=info.st_size, sha256=hashlib.file_digest(at.open("rb"), "sha256").hexdigest())
        elif stat.S_ISSOCK(info.st_mode):
            dead_socket(at)
            entry["type"] = "dead-unix-socket"
        else:
            fail(f"issue snapshot holds an unsupported special input: {at}")
        result[relative] = entry
    return result

def copy_entry(source, destination):
    if stat.S_ISSOCK(os.lstat(source).st_mode):
        dead_socket(source)
        descriptor = os.open(os.path.dirname(destination), os.O_RDONLY | os.O_DIRECTORY)
        endpoint = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        try:
            endpoint.bind(f"/proc/self/fd/{descriptor}/{os.path.basename(destination)}")
        finally:
            endpoint.close()
            os.close(descriptor)
        shutil.copystat(source, destination, follow_symlinks=False)
        return str(destination)
    return shutil.copy2(source, destination)



def proof(stage, config, label):
    inspected = json.loads(docker("inspect", config["id"]))[0]
    mounts = inspected["Mounts"]
    expected = str((stage / "issue").resolve())
    inherited = [m for m in mounts if m["Type"] in {"bind", "volume"}]
    expected_mounts = {"/legion": (expected, True)}
    expected_mounts.update({m["target"]: (m["source"], False) for m in config.get("readonlyInputs", [])})
    observed_mounts = {m["Destination"]: (m["Source"], m["RW"]) for m in inherited if m["Type"] == "bind"}
    if len(inherited) != len(expected_mounts) or observed_mounts != expected_mounts:
        fail("container mounts differ from its issue volume and declared immutable read-only inputs")
    if inspected["HostConfig"].get("PidMode", "") not in {"", "private"}:
        fail("container does not use a private PID namespace")
    if inspected["HostConfig"].get("IpcMode", "").startswith(("host", "container:")):
        fail("container shares another IPC namespace")
    fields = {k: inspected.get(k) for k in ["Id", "Image", "Created", "Name", "Mounts"]}
    fields["state"] = {k: inspected["State"].get(k) for k in ["Status", "Running", "Pid", "StartedAt", "FinishedAt"]}
    fields["isolation"] = {k: inspected["HostConfig"].get(k) for k in ["PidMode", "IpcMode", "NetworkMode", "Tmpfs", "Binds", "Mounts"]}
    (stage / f"{label}-container.json").write_text(json.dumps(fields, indent=2) + "\n")
    if inspected["State"]["Running"]:
        code = r'''import json,os,pathlib
paths=["/legion",os.environ["HOME"],os.environ["CODEX_HOME"],os.environ["TMPDIR"],"/tmp","/run/legion"]
print(json.dumps({"pid":os.getpid(),"ppid":os.getppid(),"pid_namespace":os.readlink("/proc/self/ns/pid"),"mount_namespace":os.readlink("/proc/self/ns/mnt"),"home":os.environ["HOME"],"codex_home":os.environ["CODEX_HOME"],"paths":{p:{"device":os.stat(p).st_dev,"inode":os.stat(p).st_ino} for p in paths if os.path.exists(p)},"mountinfo":pathlib.Path("/proc/self/mountinfo").read_text()},indent=2))
'''
        observed = docker("exec", "--env", f'CODEX_HOME={config["environment"]["CODEX_HOME"]}', config["id"], "python3", "-c", code)
        (stage / f"{label}-namespace.json").write_bytes(observed)
    (stage / f"{label}-issue.json").write_text(json.dumps(inventory(stage / "issue"), indent=2) + "\n")


def create(config_path, output, source=None):
    config = json.loads(Path(config_path).read_text())
    for key in ["image", "name", "network", "uid", "gid", "cpus", "memory", "slot", "claim", "homeGeneration", "environmentFile"]:
        if key not in config:
            fail(f"container configuration lacks {key}")
    if re.fullmatch(r"(?:[^\s]+@)?sha256:[0-9a-f]{64}", config["image"]) is None:
        fail("image must be an existing immutable repository digest or local sha256 image ID")
    for key in ["name", "slot", "claim"]:
        if re.fullmatch(r"[a-zA-Z0-9_.-]+", str(config[key])) is None:
            fail(f"unsafe {key}")
    if str(config["homeGeneration"]).isdigit() is False or int(config["homeGeneration"]) < 1:
        fail("homeGeneration must be positive")
    for key in ["uid", "gid"]:
        if not isinstance(config[key], int) or config[key] <= 0:
            fail(f"{key} must name the non-root image user")
    if config["network"] == "none" or str(config["network"]).startswith("container:"):
        fail("use host networking or the existing rig's named bridge network, not another container's namespaces")
    env_file = Path(config["environmentFile"]).resolve()
    if not env_file.is_file() or env_file.stat().st_mode & 0o077:
        fail("environmentFile must be a private regular file with fresh stage authentication/configuration")
    protected = {"HOME", "CODEX_HOME", "TMPDIR", "XDG_CONFIG_HOME", "XDG_STATE_HOME", "XDG_CACHE_HOME", "XDG_DATA_HOME", "XDG_RUNTIME_DIR"}
    for line in env_file.read_text().splitlines():
        if line and not line.startswith("#") and line.split("=", 1)[0] in protected:
            fail("environmentFile may not override filesystem boundaries")
    readonly_inputs = []
    for item in config.get("readonlyInputs", []):
        source_path = Path(item["source"]).resolve()
        target = item["target"]
        if not source_path.exists() or not target.startswith("/") or target in {"/", "/legion", "/home", "/home/legion", "/run", "/tmp"} or target.startswith(("/legion/", "/home/legion/", "/run/", "/tmp/")) or ".." in Path(target).parts:
            fail("immutable input must exist and mount outside mutable issue/home/run/tmp paths")
        if "," in str(source_path) or "," in target:
            fail("mount paths may not contain commas")
        readonly_inputs.append({"source": str(source_path), "target": target})
    config["readonlyInputs"] = readonly_inputs
    stage = Path(output).absolute()
    if stage.exists() or stage.is_symlink():
        fail("stage output must be new")
    stage.mkdir(parents=True, mode=0o700)
    issue = stage / "issue"
    if source is None:
        issue.mkdir(mode=0o700)
    else:
        before = inventory(source)
        shutil.copytree(source, issue, symlinks=True, copy_function=copy_entry)
        after = inventory(issue)
        if before.keys() != after.keys():
            fail("issue copy changed its path set")
        for path in before:
            left, right = before[path], after[path]
            if {k:v for k,v in left.items() if k not in {"device", "inode"}} != {k:v for k,v in right.items() if k not in {"device", "inode"}}:
                fail(f"issue copy changed content or mode: {path}")
            if (left["device"],left["inode"]) == (right["device"],right["inode"]):
                fail(f"issue copy retained an old inode: {path}")
        (stage / "transfer.json").write_text(json.dumps({"source":str(source),"before":before,"after":after},indent=2) + "\n")
    home = f'/legion/scratch/state/{config["slot"]}/codex/{config["claim"]}/{config["homeGeneration"]}'
    environment = {
        "HOME":"/home/legion", "CODEX_HOME":home,
        "XDG_CONFIG_HOME":"/home/legion/.config", "XDG_STATE_HOME":f'/legion/scratch/state/{config["slot"]}',
        "XDG_CACHE_HOME":"/legion/scratch/cache", "XDG_DATA_HOME":"/legion/scratch/data",
        "TMPDIR":"/legion/scratch/tmp", "XDG_RUNTIME_DIR":"/run/legion/runtime",
    }
    for path in [issue / home.removeprefix("/legion/"), issue / "scratch/tmp", issue / "scratch/cache", issue / "scratch/data"]:
        path.mkdir(parents=True, exist_ok=True)
    if issue.stat().st_uid != config["uid"] or issue.stat().st_gid != config["gid"]:
        fail("run the transport as the image uid/gid so the private issue volume is writable without privileged chown")
    argv = ["run","--detach","--pull=never","--name",config["name"],"--cpus",str(config["cpus"]),"--memory",str(config["memory"]),
        "--network",config["network"],"--user",f'{config["uid"]}:{config["gid"]}',"--env-file",str(env_file),
        "--mount",f"type=bind,src={issue.resolve()},dst=/legion",
        "--tmpfs",f'/home/legion:rw,mode=0700,uid={config["uid"]},gid={config["gid"]}',
        "--tmpfs",f'/run/legion:rw,mode=0700,uid={config["uid"]},gid={config["gid"]}',
        "--tmpfs","/tmp:rw,mode=1777"]
    for item in readonly_inputs:
        argv += ["--mount", f'type=bind,src={item["source"]},dst={item["target"]},readonly']
    for key,value in environment.items():
        if key != "CODEX_HOME":
            argv += ["--env",f"{key}={value}"]
    argv += ["--entrypoint","/bin/sleep",config["image"],"infinity"]
    identifier = docker(*argv).decode().strip()
    config.update(id=identifier, environment=environment, environmentFile=str(env_file), status="container-transport-only-not-qualified")
    (stage / "container.json").write_text(json.dumps(config,indent=2) + "\n")
    try:
        fresh_code = r'''import json,os,pathlib
paths=["/home/legion","/tmp","/run/legion"]
contents={p:os.listdir(p) for p in paths}
if any(contents.values()): raise SystemExit("ephemeral filesystem was not empty before initialization: "+repr(contents))
processes={}
for path in pathlib.Path("/proc").iterdir():
 if path.name.isdigit():
  try: processes[path.name]=(path/"cmdline").read_bytes().replace(b"\0",b" ").decode()
  except (FileNotFoundError,ProcessLookupError): pass
if any("codex" in command or "envoy-channel" in command or "tmux" in command for pid,command in processes.items() if int(pid) not in {1,os.getpid()}): raise SystemExit("native host processes existed before stage initialization")
print(json.dumps({"ephemeralContents":contents,"processes":processes,"pid1":pathlib.Path("/proc/1/cmdline").read_bytes().replace(b"\0",b" ").decode(),"pidNamespace":os.readlink("/proc/self/ns/pid"),"mountNamespace":os.readlink("/proc/self/ns/mnt"),"mountinfo":pathlib.Path("/proc/self/mountinfo").read_text()},indent=2))
'''
        (stage / "fresh-before-mkdir.json").write_bytes(docker("exec", identifier, "python3", "-c", fresh_code))
        docker("exec",identifier,"mkdir","-p","/home/legion/.config","/run/legion/runtime")
        proof(stage,config,"created")
    except BaseException:
        docker("rm","-f","-v",identifier)
        raise
    print(stage)


def remove(stage, config):
    try:
        proof(stage,config,"before-removal")
    finally:
        docker("rm","-f","-v",config["id"])
        remaining = docker("container","ls","--all","--quiet","--no-trunc","--filter",f'id={config["id"]}').decode().strip()
        if remaining:
            fail("A container remains after removal")
        (stage / "removed.json").write_text(json.dumps({"id":config["id"],"removed":True}) + "\n")


args = sys.argv[1:]
if not args:
    fail("usage: create CONFIG.json NEW_STAGE | replace OLD_STAGE CONFIG.json NEW_STAGE kept|absent | exec STAGE COMMAND... | evidence STAGE LABEL | remove STAGE")
operation = args.pop(0)
if operation == "create" and len(args) == 2:
    create(*args)
elif operation == "replace" and len(args) == 4:
    old, config = load(args[0])
    if args[3] not in {"kept","absent"}:
        fail("replacement mode must be kept or absent")
    new_config = json.loads(Path(args[1]).read_text())
    if Path(new_config["environmentFile"]).resolve() == Path(config["environmentFile"]).resolve():
        fail("replacement must receive a fresh stage environment file, not A's config/auth file")
    if any(new_config[k] != config[k] for k in ["image","slot","claim","homeGeneration"]):
        fail("replacement changed its image or canonical Codex home binding")
    if new_config.get("readonlyInputs", []) != config.get("readonlyInputs", []):
        fail("replacement changed its declared immutable inputs")
    if not (old / "removed.json").exists():
        remove(old, config)
    create(args[1],args[2],old / "issue" if args[3] == "kept" else None)
    replacement = Path(args[2]).absolute()
    if docker("container","ls","--all","--quiet","--no-trunc","--filter",f'id={config["id"]}').decode().strip():
        fail("old container still exists during replacement")
    (replacement / "replacement-isolation.json").write_text(json.dumps({
        "oldContainer": config["id"], "oldContainerAbsent": True,
        "freshBeforeMkdir": json.loads((replacement / "fresh-before-mkdir.json").read_text()),
        "privatePidMode": json.loads((replacement / "created-container.json").read_text())["isolation"]["PidMode"],
        "copiedIssueNewInodes": args[3] == "kept",
        "note": "Namespace and tmpfs inode numbers are recorded, not required unequal: the kernel can reuse them after A is removed."
    }, indent=2) + "\n")
elif operation == "exec" and len(args) >= 2:
    stage, config = load(args[0])
    raise SystemExit(subprocess.call(["docker","exec","-i",config["id"],*args[1:]]))
elif operation == "evidence" and len(args) == 2:
    stage, config = load(args[0])
    if re.fullmatch(r"[a-zA-Z0-9_.-]+",args[1]) is None:
        fail("unsafe evidence label")
    proof(stage,config,args[1])
elif operation == "remove" and len(args) == 1:
    stage, config = load(args[0])
    remove(stage,config)
else:
    fail("invalid operation or arguments")
PY
