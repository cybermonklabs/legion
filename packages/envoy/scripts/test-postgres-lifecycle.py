#!/usr/bin/env python3
"""The process-lifecycle cases of test-postgres.test.sh: each kills the reaper or the launcher,
closes or blocks the launcher's error output, or holds a call of the harness's fake Docker client
or setsid and signals the launcher meanwhile.

Usage: packages/envoy/scripts/test-postgres-lifecycle.py <launcher> <root> <case> [<option>...]

<root> holds the fake clients as bin/docker and bin/setsid. One run of the case gets its own
directory under <root>, named for the case and its options. The script exits 0 when the case
holds, and raises with the reason when it does not.
"""
import argparse, fcntl, os, pathlib, select, shutil, signal, subprocess, time

parser = argparse.ArgumentParser()
parser.add_argument("script")
parser.add_argument("root", type=pathlib.Path)
parser.add_argument("case")
parser.add_argument("--signal", choices=["SIGINT", "SIGTERM"])
parser.add_argument("--sigpipe", choices=["default", "ignored"], default="default")
parser.add_argument("--to", choices=["client", "timeout"])
parser.add_argument("--at", choices=["setsid", "session"], default="setsid",
                    help="where the coprocess that becomes the reaper waits: before setsid, or after it")
parser.add_argument("--bash-env", action="store_true",
                    help="start the launcher with a BASH_ENV script that reads a line in a bash -c that reads one")
parser.add_argument("--posix", action="store_true", help="start the launcher in POSIX mode")
parser.add_argument("--run", type=int, help="the number of this run, for a case the harness runs more than once")
args = parser.parse_args()
case = " ".join([args.case] + ([args.signal] if args.signal else []) + ([f"to {args.to}"] if args.to else [])
                + ([f"at {args.at}"] if args.at != "setsid" else []) + (["bash-env"] if args.bash_env else [])
                + (["posix"] if args.posix else [])
                + [f"sigpipe {args.sigpipe}"] + ([f"run {args.run}"] if args.run is not None else []))

# The directory of the run: the fake's state, the launcher's TMPDIR, which holds its scratch
# directory while it runs, and the gated command, which writes its PID to command-started, then
# waits for command-gate.
where = args.root / case.replace(" ", "-")
state = where / "state"
tmp = where / "tmp"
command_gate = where / "command-gate"
for path in (where, state, tmp):
    path.mkdir()
gated_command = ["python3", "-c", "import os, pathlib, sys, time\n"
                 "pathlib.Path(sys.argv[1]).write_text(str(os.getpid()))\n"
                 "while not pathlib.Path(sys.argv[2]).exists():\n"
                 "    time.sleep(0.05)\n", str(where / "command-started"), str(command_gate)]


def start(command, stderr=None, **overrides):
    env = dict(os.environ, PATH=str(args.root / "bin") + os.pathsep + os.environ["PATH"],
               FAKE_STATE=str(state), FAKE_CALLS=str(where / "calls"), TMPDIR=str(tmp))
    if args.posix:
        env["POSIXLY_CORRECT"] = "1"
    env.update(overrides)
    ignore_sigpipe = args.sigpipe == "ignored"
    return subprocess.Popen(["bash", args.script, "--", *command], env=env, stdout=subprocess.DEVNULL,
                            stderr=stderr or open(where / "stderr", "wb"), start_new_session=True,
                            preexec_fn=(lambda: signal.signal(signal.SIGPIPE, signal.SIG_IGN))
                            if ignore_sigpipe else None)


def start_then_close_stderr(command):
    """Starts the launcher and stops reading its error output once its command runs. The command
    starts only after the launcher's last message before it, so no write of that message, which
    can take more than one, is still pending then."""
    proc = start(command, stderr=subprocess.PIPE)

    def started():
        while select.select([proc.stderr], [], [], 0)[0] and os.read(proc.stderr.fileno(), 65536):
            pass
        return (where / "command-started").exists()

    until("the command", started, proc)
    proc.stderr.close()
    return proc


def until(what, ready, proc, seconds=30):
    """Waits for ready(); proc, when given, must not exit first."""
    deadline = time.monotonic() + seconds
    while not ready():
        if (proc is not None and proc.poll() is not None) or time.monotonic() > deadline:
            raise RuntimeError(f"{case}: {what} did not happen (launcher status {proc and proc.poll()})")
        time.sleep(0.05)


def still_running_after(proc, seconds, what):
    time.sleep(seconds)
    if proc.poll() is not None:
        raise RuntimeError(f"{case}: the launcher exited (status {proc.poll()}) before {what}")


def kill_reaper():
    reaper = int((state / "reaper").read_text())
    os.kill(reaper, signal.SIGKILL)
    deadline = time.monotonic() + 2
    while pathlib.Path(f"/proc/{reaper}").exists() and time.monotonic() < deadline:
        time.sleep(0.05)


def removals():
    calls = where / "calls"
    return sum(line.startswith("rm -f -v ") for line in calls.read_text().splitlines())


def owner():
    lines = (state / "run").read_text().splitlines()
    return lines[lines.index("--label") + 1]


def foreign_kept():
    for name in ("sentinel-labelled", "sentinel-unlabelled"):
        if not (state / "containers" / name).is_file():
            raise RuntimeError(f"{case}: removed foreign container {name}")


def finish(proc, want, removed=True, seconds=30):
    """The launcher's exact status, its container gone (or kept, where removed is False), both
    foreign containers kept and its scratch directory gone; returns the launcher's error output."""
    status = proc.wait(timeout=seconds)
    stderr = (where / "stderr").read_bytes() if (where / "stderr").exists() else b""
    if status != want or (state / "exists").exists() == removed:
        raise RuntimeError(f"{case}: status {status}, want {want}; container remains: "
                           f"{(state / 'exists').exists()}; stderr: {stderr.decode()}")
    foreign_kept()
    no_scratch_left()
    return stderr


def no_scratch_left():
    if any(tmp.iterdir()):
        raise RuntimeError(f"{case}: the run left {[p.name for p in tmp.iterdir()]} in the launcher's TMPDIR")


def session_members(sid):
    """The live processes of session sid: the reaper, its Docker clients, and the child that
    removes the scratch directory once the launcher has ended."""
    members = []
    for entry in pathlib.Path("/proc").iterdir():
        if entry.name.isdigit():
            try:
                fields = (entry / "stat").read_bytes().rsplit(b")", 1)[1].split()
            except OSError:
                continue
            if int(fields[3]) == sid and fields[0] != b"Z":
                members.append(int(entry.name))
    return members


def session_of(pid):
    return int((pathlib.Path(f"/proc/{pid}/stat")).read_bytes().rsplit(b")", 1)[1].split()[3])


def reaper_session_ends(session=None):
    """Waits until no process of the reaper's session, as the fake docker recorded it, is left,
    then requires the launcher's TMPDIR to be empty."""
    session = session or int((state / "reaper-session").read_text())
    until("the end of the reaper's session", lambda: not session_members(session), None)
    no_scratch_left()


def reaper_session_ends_keeping(kept):
    """Waits until no process of the reaper's session is left, with one path in the launcher's
    TMPDIR that is not the run's to remove."""
    until("the end of the reaper's session",
          lambda: not session_members(int((state / "reaper-session").read_text())), None)
    left = [path.name for path in tmp.iterdir() if path != kept]
    if left:
        raise RuntimeError(f"{case}: the run left {left} in the launcher's TMPDIR")
    if not kept.is_dir():
        raise RuntimeError(f"{case}: the run removed the directory another user put at the name")


def require(stderr, *present, absent=()):
    for text in present:
        if text.encode() not in stderr:
            raise RuntimeError(f"{case}: stderr lacks {text!r}: {stderr.decode()}")
    for text in absent:
        if text.encode() in stderr:
            raise RuntimeError(f"{case}: stderr holds {text!r}: {stderr.decode()}")


def parent(pid):
    return int(pathlib.Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[1])


def group_alive(pgid):
    try:
        os.killpg(pgid, 0)
    except ProcessLookupError:
        return False
    return True


def reaper_dead_after_command(**overrides):
    """Starts the gated command and, once it runs, kills the reaper and lets the command end."""
    proc = start(gated_command, **overrides)
    until("the command", lambda: (where / "command-started").exists(), proc)
    kill_reaper()
    command_gate.touch()
    return proc


proc = None
try:
    if args.case == "reaper-removal-held":
        # The reaper's removal is held; a group signal, when given, lands meanwhile and cancels
        # nothing.
        rm_gate = where / "rm-gate"
        proc = start(["true"], FAKE_RM_GATE=str(rm_gate))
        until("the reaper's removal", lambda: rm_gate.with_suffix(".ready").exists(), proc)
        if args.signal:
            os.killpg(proc.pid, getattr(signal, args.signal))
            time.sleep(0.3)
        rm_gate.touch()
        finish(proc, 0)
    elif args.case == "launcher-killed-during-command":
        # SIGKILL to the launcher alone: the reaper removes the container and the launcher's
        # scratch directory while the command still runs.
        proc = start(gated_command)
        until("the command", lambda: (where / "command-started").exists(), proc)
        os.kill(proc.pid, signal.SIGKILL)
        proc.wait(timeout=30)
        until("the removal of the container and the scratch directory",
              lambda: not (state / "exists").exists() and not any(tmp.iterdir()), None)
        os.kill(int((where / "command-started").read_text()), 0)
        if removals() != 1:
            raise RuntimeError(f"{case}: {removals()} removals sent")
        foreign_kept()
    elif args.case in ("launcher-killed-before-reaper-starts", "group-killed-before-reaper-starts"):
        # A SIGKILL to the launcher alone, or to its process group, while the coprocess that
        # becomes the reaper waits before setsid, in the launcher's group, or with --at session
        # after it, in a session of its own, before the reaper's Python starts. Nothing is left: a
        # reaper that starts after the launcher died starts and removes the container and removes
        # the scratch directory, and a coprocess killed before setsid makes neither. Before setsid
        # no scratch directory exists yet, since no reaper would remove it.
        gate = where / f"{args.at}-gate"
        proc = start(["true"], **{"FAKE_SETSID_GATE" if args.at == "setsid" else "FAKE_SESSION_GATE": str(gate)})
        until("the coprocess's wait", lambda: gate.with_suffix(".ready").exists(), proc)
        before = sorted(p.name for p in tmp.iterdir())
        if args.case == "group-killed-before-reaper-starts":
            os.killpg(proc.pid, signal.SIGKILL)
        else:
            os.kill(proc.pid, signal.SIGKILL)
        proc.wait(timeout=30)
        gate.touch()
        if args.case == "group-killed-before-reaper-starts" and args.at == "setsid":
            until("the end of the launcher's group", lambda: not group_alive(proc.pid), None)
            if (state / "run").exists():
                raise RuntimeError(f"{case}: a coprocess killed before setsid started a container")
            no_scratch_left()
        else:
            until("the start and removal of the container",
                  lambda: (state / "run-created").exists() and not (state / "exists").exists(), None)
            reaper_session_ends()
            if len((state / "tmpdir-at-run").read_text().split()) != 1:
                raise RuntimeError(f"{case}: TMPDIR held {(state / 'tmpdir-at-run').read_text().split()} "
                                   "as the reaper started the container, not its scratch directory")
            foreign_kept()
        if args.at == "setsid" and before:
            raise RuntimeError(f"{case}: {before} was in the launcher's TMPDIR before the reaper had a session of its own")
    elif args.case == "terminated-before-reaper-starts":
        # A SIGTERM reaches the launcher while the coprocess waits before setsid: cleanup waits for
        # the reaper's report that it made the scratch directory, then for its start and removal of
        # the container. With --bash-env, a BASH_ENV script reads a line first in each bash -c
        # that reads one, which would take that report from cleanup's wait for it.
        gate = where / "setsid-gate"
        overrides = {"FAKE_SETSID_GATE": str(gate)}
        if args.bash_env:
            (where / "bash-env").write_text(
                "case $BASH_EXECUTION_STRING in *'read -r line'*) IFS= read -r _ ;; esac\n")
            overrides["BASH_ENV"] = str(where / "bash-env")
        proc = start(["true"], **overrides)
        until("the coprocess's wait", lambda: gate.with_suffix(".ready").exists(), proc)
        os.kill(proc.pid, signal.SIGTERM)
        still_running_after(proc, 1, "the reaper started")
        gate.touch()
        stderr = finish(proc, 143)
        if not (state / "run").exists():
            raise RuntimeError(f"{case}: the reaper started no container, so the case shows nothing")
        require(stderr, absent=["did not complete", "cannot list", "test-postgres.sh:"])
        # The reaper's lookup and cleanup's own: a cleanup that took a later line for the made
        # line would skip its own.
        lookups = (where / "calls").read_text().splitlines().count(f"ps -aq --filter label={owner()}")
        if lookups != 2:
            raise RuntimeError(f"{case}: {lookups} lookups of the label, want the reaper's and cleanup's")
    elif args.case == "job-control-inherited":
        # The launcher starts with job control on, as SHELLOPTS=monitor in its environment makes
        # it: the run still passes, cleanup reads the reaper's whole report, and nothing is left.
        proc = start(["true"], SHELLOPTS="monitor")
        require(finish(proc, 0), absent=["did not complete", "cannot list", "No such file", "test-postgres.sh:"])
    elif args.case in ("reaper-fails-after-launcher-killed", "reaper-fails-launcher-alive"):
        # The reaper's start of docker raises, after a SIGKILL ended the launcher while the
        # coprocess waited after setsid, or with the launcher alive. The reaper still removes the
        # scratch directory it made, and a launcher that lives reads the reaper's output to its
        # end and exits 1 with no signal sent. A sitecustomize on PYTHONPATH makes the raise; a
        # docker that cannot be executed would not, since subprocess then tries the next on PATH.
        gate, hook = where / "session-gate", where / "hook"
        hook.mkdir()
        (hook / "sitecustomize.py").write_text(
            "import subprocess\n"
            "run = subprocess.run\n"
            "def refused(command, *rest, **options):\n"
            "    if list(command[:2]) == ['docker', 'run']:\n"
            "        raise FileNotFoundError(2, 'No such file or directory', 'docker')\n"
            "    return run(command, *rest, **options)\n"
            "subprocess.run = refused\n")
        proc = start(["true"], FAKE_SESSION_GATE=str(gate), PYTHONPATH=str(hook))
        until("the coprocess's wait", lambda: gate.with_suffix(".ready").exists(), proc)
        session = session_of(int(gate.with_suffix(".ready").read_text()))
        if args.case == "reaper-fails-after-launcher-killed":
            os.kill(proc.pid, signal.SIGKILL)
            proc.wait(timeout=30)
            gate.touch()
        else:
            gate.touch()
            if proc.wait(timeout=30) != 1:
                raise RuntimeError(f"{case}: status {proc.returncode}, want 1")
        reaper_session_ends(session)
        require((where / "stderr").read_bytes(), "test-postgres: the Docker reaper failed: ")
    elif args.case in ("launcher-killed-after-reaper-reports", "removal-retried"):
        # The reaper has removed the container and reported it, and the launcher's lookup that
        # confirms it is held when a SIGKILL ends the launcher: the reaper still removes the
        # scratch directory. In removal-retried, a sitecustomize on PYTHONPATH makes the reaper's
        # first pass remove nothing, as a file NFS keeps as a hidden entry while it is open does:
        # the reaper removes it in a later pass.
        ps_gate = where / "ps-gate"
        overrides = {"FAKE_PS_GATE": str(ps_gate), "FAKE_PS_GATE_FOR": "launcher"}
        if args.case == "removal-retried":
            hook = where / "hook"
            hook.mkdir()
            (hook / "sitecustomize.py").write_text(
                "import shutil\n"
                f"rmtree, passes = shutil.rmtree, {str(where / 'rmtree-passes')!r}\n"
                "def first_removes_nothing(path, *rest, **options):\n"
                "    with open(passes, 'a') as log:\n"
                "        print(path, file=log)\n"
                "    with open(passes) as log:\n"
                "        if len(log.readlines()) > 1:\n"
                "            rmtree(path, *rest, **options)\n"
                "shutil.rmtree = first_removes_nothing\n")
            overrides["PYTHONPATH"] = str(hook)
        proc = start(["true"], **overrides)
        until("the launcher's held lookup", lambda: ps_gate.with_suffix(".ready").exists(), proc)
        if (state / "exists").exists() or not any(tmp.iterdir()):
            raise RuntimeError(f"{case}: no removed container and scratch directory at the SIGKILL, so the case shows nothing")
        os.kill(proc.pid, signal.SIGKILL)
        proc.wait(timeout=30)
        ps_gate.touch()
        reaper_session_ends()
        foreign_kept()
        if args.case == "removal-retried" and len((where / "rmtree-passes").read_text().splitlines()) < 2:
            raise RuntimeError(f"{case}: the reaper's removal ran {(where / 'rmtree-passes').read_text()!r}, not twice")
    elif args.case == "scratch-name-replaced":
        # The scratch name is taken while the command runs: the directory the reaper made is
        # removed and a directory of symbolic links stands in its place. Cleanup opened its files
        # through a descriptor of the directory the reaper made before the command ran, so it
        # reaches none of them through the name: its cleanup goes on as if nothing happened, the
        # links' target keeps its text, and no process of the run removes the directory put there.
        victim = where / "victim.txt"
        victim.write_text("precious\n")
        proc = start(gated_command)
        until("the command", lambda: (where / "command-started").exists(), proc)
        made = [path for path in tmp.iterdir() if path.is_dir()]
        if len(made) != 1:
            raise RuntimeError(f"{case}: the launcher's TMPDIR holds {[p.name for p in made]}, not one directory")
        shutil.rmtree(made[0])
        made[0].mkdir()
        for name in ("report", "out", "err"):
            (made[0] / name).symlink_to(victim)
        command_gate.touch()
        status = proc.wait(timeout=60)
        if victim.read_text() != "precious\n":
            raise RuntimeError(f"{case}: the launcher wrote through the name: victim holds {victim.read_text()!r}")
        if status != 0:
            raise RuntimeError(f"{case}: status {status}, want 0")
        require((where / "stderr").read_bytes(), absent=["No such file or directory", "did not complete",
                                                         "cannot list ", "was gone", "test-postgres.sh: line "])
        until("the reaper's removal", lambda: not (state / "exists").exists(), None)
        reaper_session_ends_keeping(made[0])
        if victim.read_text() != "precious\n":
            raise RuntimeError(f"{case}: a process of the run wrote through the name: victim holds {victim.read_text()!r}")
        if sorted(path.name for path in made[0].iterdir()) != ["err", "out", "report"]:
            raise RuntimeError(f"{case}: the launcher changed the directory put at the name")
        shutil.rmtree(made[0])
        no_scratch_left()
        foreign_kept()
    elif args.case == "report-unwritable":
        # The reaper's report cannot be written: cleanup reopens the file through its descriptor,
        # and its mode is read-only by then. The drain fails, so cleanup drains the rest unread,
        # which still waits for the reaper's end, makes its own lookup, says it could keep no
        # report and exits 1. A POSIX-mode shell must reach the same place, where the job's
        # redirection fails inside a special builtin.
        proc = start(gated_command)
        until("the command", lambda: (where / "command-started").exists(), proc)
        made = [path for path in tmp.iterdir() if path.is_dir()]
        if len(made) != 1:
            raise RuntimeError(f"{case}: the launcher's TMPDIR holds {[p.name for p in made]}, not one directory")
        (made[0] / "report").chmod(0o400)
        command_gate.touch()
        stderr = finish(proc, 1)
        require(stderr, "cleanup could not keep the Docker reaper's report",
                absent=["did not complete its cleanup", "test-postgres.sh: line "])
    elif args.case == "scratch-gone-during-cleanup":
        # The scratch directory is removed while cleanup's own lookup, held, has its output open
        # there: cleanup reads that output and its error output through its descriptors all the
        # same, and reports nothing false.
        ps_gate = where / "ps-gate"
        proc = start(gated_command, FAKE_PS_GATE=str(ps_gate), FAKE_PS_GATE_FOR="launcher")
        until("the command", lambda: (where / "command-started").exists(), proc)
        command_gate.touch()
        until("the launcher's held lookup", lambda: ps_gate.with_suffix(".ready").exists(), proc)
        made = [path for path in tmp.iterdir() if path.is_dir()]
        if len(made) != 1:
            raise RuntimeError(f"{case}: the launcher's TMPDIR holds {[p.name for p in made]}, not one directory")
        shutil.rmtree(made[0])
        ps_gate.touch()
        require(finish(proc, 0), absent=["No such file or directory", "did not complete", "cannot list ",
                                          "the lookup that confirms it failed", "was gone",
                                          "test-postgres.sh: line "])
    elif args.case == "reaper-input-ends-after-handshake":
        # A python3 first on PATH that passes the reaper only its input's first line, the
        # handshake, and then ends it: the reaper takes that end for the launcher's, removes the
        # container and reports it, and its child removes the scratch directory under the live
        # launcher. The reaper's start is held until the launcher holds the directory, so the
        # directory goes after the launcher opened its files. Cleanup then reads the reaper's
        # report, makes its own lookup and reports nothing false, whatever the launcher's status.
        wrapper, run_gate = where / "wrapper", where / "run-gate"
        wrapper.mkdir()
        python = shutil.which("python3", path=os.environ["PATH"])
        python = subprocess.run([python, "-c", "import sys; print(sys.executable)"],
                                capture_output=True, text=True, check=True).stdout.strip()
        (wrapper / "python3").write_text(
            "#!/bin/sh\n"
            "case $* in\n"
            f"  *test-postgres-reaper.py*) head -n1 | '{python}' \"$@\" ;;\n"
            f"  *) exec '{python}' \"$@\" ;;\n"
            "esac\n")
        (wrapper / "python3").chmod(0o755)
        proc = start(["true"], FAKE_RUN_GATE=str(run_gate),
                     PATH=os.pathsep.join([str(wrapper), str(args.root / "bin"), os.environ["PATH"]]))

        def holds_scratch():
            for link in pathlib.Path(f"/proc/{proc.pid}/fd").iterdir():
                try:
                    if os.readlink(link).startswith(str(tmp) + "/test-postgres-"):
                        return True
                except OSError:
                    pass
            return False

        until("the launcher's descriptor of the scratch directory", holds_scratch, proc)
        run_gate.touch()
        proc.wait(timeout=60)
        stderr = (where / "stderr").read_bytes()
        require(stderr, absent=["No such file or directory", "did not complete", "cannot list ",
                                "was gone", "test-postgres.sh: line "])
        lookups = (where / "calls").read_text().splitlines().count(f"ps -aq --filter label={owner()}")
        if lookups < 2:
            raise RuntimeError(f"{case}: {lookups} lookups of the label, want the reaper's and the launcher's own")
        until("the reaper's removal", lambda: not (state / "exists").exists(), None)
        reaper_session_ends()
        foreign_kept()
    elif args.case == "scratch-name-is-a-link":
        # The moment the reaper makes the scratch directory, a symbolic link to another directory
        # of the user's takes its place (a sitecustomize on PYTHONPATH does it): the launcher takes
        # no descriptor of what the link reaches, writes nothing there, and says why.
        victim, hook = where / "victim", where / "hook"
        victim.mkdir()
        (victim / "kept").write_text("precious\n")
        hook.mkdir()
        (hook / "sitecustomize.py").write_text(
            "import os\n"
            "real_mkdir = os.mkdir\n"
            "def mkdir(path, *rest, **options):\n"
            "    real_mkdir(path, *rest, **options)\n"
            "    if os.path.basename(os.fspath(path)).startswith('test-postgres-'):\n"
            "        os.rmdir(path)\n"
            f"        os.symlink({str(victim)!r}, path)\n"
            "os.mkdir = mkdir\n")
        proc = start(["true"], PYTHONPATH=str(hook))
        if proc.wait(timeout=60) != 1:
            raise RuntimeError(f"{case}: status {proc.returncode}, want 1")
        require((where / "stderr").read_bytes(), "is no directory of this user now",
                absent=["test-postgres.sh: line "])
        until("the reaper's removal", lambda: not (state / "exists").exists(), None)
        until("the end of the reaper's session",
              lambda: not session_members(int((state / "reaper-session").read_text())), None)
        if sorted(path.name for path in victim.iterdir()) != ["kept"] or (victim / "kept").read_text() != "precious\n":
            raise RuntimeError(f"{case}: the run wrote into the link's target: {sorted(p.name for p in victim.iterdir())}")
        links = [path for path in tmp.iterdir() if path.is_symlink()]
        if len(links) != 1:
            raise RuntimeError(f"{case}: the launcher's TMPDIR holds {[p.name for p in tmp.iterdir()]}, not the link")
        links[0].unlink()
        no_scratch_left()
        foreign_kept()
    elif args.case == "removal-locks-lookup-output":
        # The reaper dies, and the launcher's removal leaves the file its output goes to unwritable:
        # the job of the next lookup ends at its redirection, before Docker runs on the launcher's
        # own input and output, and the lookup counts as failed.
        proc = reaper_dead_after_command(FAKE_RM_LOCKS_OUT="yes")
        stderr = finish(proc, 1)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with:", absent=["test-postgres.sh: line "])
        lookups = (where / "calls").read_text().splitlines().count(f"ps -aq --filter label={owner()}")
        if lookups != 1 or removals() != 1:
            raise RuntimeError(f"{case}: {lookups} lookups and {removals()} removals reached Docker, want one each")
    elif args.case == "child-interrupted-after-report":
        # The reaper has reported its removal and its child waits for the launcher's end, with the
        # launcher's confirming lookup held. A SIGINT to that child ends it, as Python raises
        # KeyboardInterrupt in its read; a SIGKILL of the launcher then leaves the scratch
        # directory, since nothing is left to remove it. The testing page says so.
        ps_gate = where / "ps-gate"
        proc = start(["true"], FAKE_PS_GATE=str(ps_gate), FAKE_PS_GATE_FOR="launcher")
        until("the launcher's held lookup", lambda: ps_gate.with_suffix(".ready").exists(), proc)
        session = int((state / "reaper-session").read_text())
        waiting = session_members(session)
        if not waiting:
            raise RuntimeError(f"{case}: no process of the reaper's session waits, so the case shows nothing")
        for pid in waiting:
            os.kill(pid, signal.SIGINT)
        until("the end of the reaper's session", lambda: not session_members(session), None)
        os.kill(proc.pid, signal.SIGKILL)
        proc.wait(timeout=30)
        ps_gate.touch()
        left = sorted(path.name for path in tmp.iterdir())
        if len(left) != 1:
            raise RuntimeError(f"{case}: the interrupted child left {left}, want the scratch directory")
        shutil.rmtree(tmp / left[0])
        foreign_kept()
    elif args.case == "reaper-stopped-after-report":
        # The reaper has reported its removal, the launcher's confirming lookup is held, and every
        # process left of the reaper's session is stopped when the lookup answers: the launcher's
        # error output still ends with the launcher, since none of them holds it. Once they go on,
        # the scratch directory goes.
        ps_gate = where / "ps-gate"
        proc = start(["true"], stderr=subprocess.PIPE, FAKE_PS_GATE=str(ps_gate), FAKE_PS_GATE_FOR="launcher")
        until("the launcher's held lookup", lambda: ps_gate.with_suffix(".ready").exists(), proc)
        stopped = session_members(int((state / "reaper-session").read_text()))
        if not stopped:
            raise RuntimeError(f"{case}: no process of the reaper's session to stop, so the case shows nothing")
        for pid in stopped:
            os.kill(pid, signal.SIGSTOP)
        try:
            ps_gate.touch()
            if proc.wait(timeout=30) != 0:
                raise RuntimeError(f"{case}: status {proc.returncode}, want 0")
            deadline = time.monotonic() + 2
            while select.select([proc.stderr], [], [], max(0, deadline - time.monotonic()))[0]:
                if not os.read(proc.stderr.fileno(), 65536):
                    break
            else:
                raise RuntimeError(f"{case}: the launcher's error output was still open 2 s after it ended")
        finally:
            for pid in stopped:
                try:
                    os.kill(pid, signal.SIGCONT)
                except ProcessLookupError:
                    pass
        reaper_session_ends()
        foreign_kept()
    elif args.case == "reaper-killed-during-command":
        # The launcher says the reaper failed; Bash's job notice, which quotes the reaper, stays out.
        stderr = finish(reaper_dead_after_command(), 1)
        if b"test-postgres: the Docker reaper" not in stderr or b"coproc" in stderr or b"Killed" in stderr:
            raise RuntimeError(f"{case}: the launcher's own report, and no job notice: {stderr.decode()}")
    elif args.case == "reaper-killed-during-start":
        # The start is held when the reaper dies; the launcher waits for it, then removes what it made.
        run_gate = where / "run-gate"
        proc = start(["true"], FAKE_RUN_GATE=str(run_gate))
        until("the held start", lambda: (state / "run-waiting").exists(), proc)
        kill_reaper()
        still_running_after(proc, 1, "the start finished")
        run_gate.touch()
        until("the late container", lambda: (state / "run-created").exists(), proc)
        finish(proc, 1)
    elif args.case == "interrupt-after-reaper-death":
        # The start is held; the reaper dies and an interrupt reaches the launcher alone.
        run_gate = where / "run-gate"
        proc = start(["true"], FAKE_RUN_GATE=str(run_gate))
        until("the held start", lambda: (state / "run-waiting").exists(), proc)
        kill_reaper()
        os.kill(proc.pid, signal.SIGINT)
        still_running_after(proc, 1, "the start finished")
        run_gate.touch()
        finish(proc, 130)
    elif args.case == "group-signal-during-fallback":
        # The reaper dies during the command; a group signal lands while the launcher's own
        # removal is in flight.
        rm_gate = where / "rm-gate"
        proc = reaper_dead_after_command(FAKE_RM_GATE=str(rm_gate))
        until("the launcher's removal", lambda: rm_gate.with_suffix(".ready").exists(), proc)
        os.killpg(proc.pid, getattr(signal, args.signal))
        time.sleep(0.3)
        rm_gate.touch()
        finish(proc, 1)
    elif args.case == "broken-stderr-reaper-dead":
        # Nobody reads the launcher's error output once its command runs; then the reaper dies.
        proc = start_then_close_stderr(gated_command)
        kill_reaper()
        command_gate.touch()
        finish(proc, 1)
    elif args.case == "broken-stderr-healthy":
        # Nobody reads the launcher's error output once its command runs; the command passes.
        proc = start_then_close_stderr(gated_command)
        command_gate.touch()
        finish(proc, 0)
    elif args.case == "broken-stderr-interrupt":
        # Nobody reads the launcher's error output once its command runs; then Ctrl-C.
        proc = start_then_close_stderr(gated_command)
        os.killpg(proc.pid, signal.SIGINT)
        finish(proc, 130)
    elif args.case == "removal-races-dead-reaper":
        # The reaper dies while its own removal is in flight; the launcher's removal is refused
        # and the reaper's orphaned one then completes.
        rm_gate = where / "rm-gate"
        proc = start(gated_command, FAKE_RM_GATE=str(rm_gate))
        until("the command", lambda: (where / "command-started").exists(), proc)
        command_gate.touch()
        until("the reaper's removal", lambda: rm_gate.with_suffix(".ready").exists(), proc)
        kill_reaper()
        until("the launcher's removal", lambda: removals() >= 2, proc)
        rm_gate.touch()
        if b"could not remove" in finish(proc, 1):
            raise RuntimeError(f"{case}: a removal that completed was reported as failed")
    elif args.case == "relist-lookup-fails":
        # Every removal fails and the lookup after the first one fails: a failed lookup is
        # reported as one, not as a removal that failed.
        proc = reaper_dead_after_command(FAKE_RM_STATUS="1", FAKE_PS_FAIL_AFTER="1")
        stderr = finish(proc, 1, removed=False)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with: docker ps -a --filter label={owner()}",
                absent=["could not remove"])
    elif args.case == "relist-deadline":
        # Every removal fails and each lookup takes two seconds: the launcher sends the removal
        # again on each pass and gives up ten seconds after the first one answered, not after a
        # number of lookups.
        proc = reaper_dead_after_command(FAKE_RM_STATUS="1", FAKE_PS_DELAY="2")
        began = time.monotonic()
        stderr = finish(proc, 1, removed=False)
        took = time.monotonic() - began
        require(stderr, "; inspect with: docker ps -a --filter label=", "could not remove")
        if took > 16 or removals() < 2:
            raise RuntimeError(f"{case}: cleanup took {took:.1f} s with {removals()} removals sent")
    elif args.case == "removal-gets-no-answer":
        # The reaper dies; the launcher's first removal gets no answer within its call's limit.
        # The launcher sends it again, and the second one removes the container.
        proc = reaper_dead_after_command(FAKE_RM_GATE=str(where / "rm-gate"), FAKE_RM_GATE_FIRST="1")
        require(finish(proc, 1), "the Docker reaper did not complete", absent=["could not remove"])
        if removals() != 2:
            raise RuntimeError(f"{case}: {removals()} removals sent")
    elif args.case == "interrupt-during-relist":
        # The reaper dies and every removal is refused, so the launcher pauses half a second
        # between passes. One interrupt in a pause neither ends cleanup nor changes its report.
        proc = reaper_dead_after_command(FAKE_RM_STATUS="1")
        until("a refused removal", lambda: removals() >= 1, proc)
        time.sleep(0.2)
        os.killpg(proc.pid, signal.SIGINT)
        stderr = finish(proc, 1, removed=False)
        require(stderr, "cleanup is waiting for Docker", "could not remove ", absent=["stopped waiting"])
    elif args.case == "lookup-gets-no-answer":
        # The launcher's own lookup never answers: its time limit ends it, reported as a failed lookup.
        proc = reaper_dead_after_command(FAKE_PS_GATE=str(where / "ps-gate"))
        began = time.monotonic()
        stderr = finish(proc, 1, removed=False)
        took = time.monotonic() - began
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with:", absent=["could not remove"])
        if took > 16:
            raise RuntimeError(f"{case}: an unanswered lookup held cleanup for {took:.1f} s")
    elif args.case == "confirming-lookup-gets-no-answer":
        # The reaper removes the container and reports it; the lookup by which the launcher
        # confirms that then gets no answer within its limit, as from a slow daemon. The run keeps
        # the command's status and says the removal is unconfirmed.
        proc = start(gated_command, FAKE_PS_GATE=str(where / "ps-gate"), FAKE_PS_GATE_FOR="launcher")
        until("the command", lambda: (where / "command-started").exists(), proc)
        command_gate.touch()
        stderr = finish(proc, 0)
        require(stderr, "test-postgres: docker ps gave no answer within 10 seconds",
                f" removed, and the lookup that confirms it failed; inspect with: docker ps -a --filter label={owner()}",
                absent=["cannot list", "the Docker reaper did not complete"])
    elif args.case == "interrupt-to-cleanup-docker":
        # A SIGINT sent straight to cleanup's held lookup, or to the timeout that runs it, ends
        # that call with status 130: a failed lookup, not an interrupt of cleanup to wait out.
        ps_gate = where / "ps-gate"
        proc = reaper_dead_after_command(FAKE_PS_GATE=str(ps_gate))
        held = ps_gate.with_suffix(".ready")
        until("the held lookup", lambda: held.exists() and held.read_text(), proc)
        target = int(held.read_text())
        if args.to == "timeout":
            target = parent(parent(target))
        comm = pathlib.Path(f"/proc/{target}/comm").read_text().strip()
        if comm != {"client": "python3", "timeout": "timeout"}[args.to]:
            raise RuntimeError(f"{case}: the signal would reach {comm}, PID {target}")
        os.kill(target, signal.SIGINT)
        stderr = finish(proc, 1, removed=False, seconds=5)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with:", absent=["cleanup is waiting"])
    elif args.case == "interrupt-burst":
        # The reaper dies and the launcher's lookup is held, so cleanup waits; then a SIGINT to the
        # launcher's group every millisecond, from the command on. The run abandons cleanup exactly
        # once and exits 130 within seconds, with no message from Bash itself.
        proc = start(gated_command, FAKE_PS_GATE=str(where / "ps-gate"))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        began = time.monotonic()
        while proc.poll() is None and time.monotonic() - began < 2:
            try:
                os.killpg(proc.pid, signal.SIGINT)
            except ProcessLookupError:
                break
            time.sleep(0.001)
        stderr = finish(proc, 130, removed=False, seconds=5)
        if stderr.count(b"test-postgres: stopped waiting for cleanup") != 1 or b"test-postgres.sh:" in stderr:
            raise RuntimeError(f"{case}: {stderr.decode()}")
    elif args.case == "lookup-output-unreadable":
        # The launcher cannot read back what its own lookup printed: a failed lookup, not an
        # empty one.
        proc = reaper_dead_after_command(FAKE_PS_UNREADABLE="yes")
        stderr = finish(proc, 1, removed=False)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with:")
    elif args.case == "second-interrupt-abandons-cleanup":
        # Only the reaper's lookup never answers, so cleanup waits for the reaper; one interrupt
        # does not stop it, a second one does and names the label to inspect, with the container
        # still there, and stops the drain of the reaper's output, the one process of the
        # launcher's group still running. The reaper then finishes on its own.
        ps_gate = where / "ps-gate"
        proc = start(gated_command, FAKE_PS_GATE=str(ps_gate), FAKE_PS_GATE_FOR="reaper")
        until("the command", lambda: (where / "command-started").exists(), proc)
        command_gate.touch()
        until("the held lookup", lambda: ps_gate.with_suffix(".ready").exists(), proc)
        os.killpg(proc.pid, signal.SIGINT)
        still_running_after(proc, 1, "a second interrupt")
        os.killpg(proc.pid, signal.SIGINT)
        stderr = finish(proc, 130, removed=False, seconds=5)
        require(stderr, f"inspect with: docker ps -a --filter label={owner()}")
        until("the drain's end", lambda: not group_alive(proc.pid), None, seconds=2)
        ps_gate.touch()
        until("the reaper's own removal", lambda: not (state / "exists").exists(), None)
        foreign_kept()
    elif args.case == "interrupt-while-stderr-blocks":
        # Nobody reads the launcher's error output for a while, as when Ctrl-S pauses a terminal.
        # One interrupt's message then blocks while the confirming lookup is held, and the lookup
        # answers and is reaped before the message is written: the lookup's own status counts,
        # not the interrupt's 130.
        ps_gate, (reader, writer) = where / "ps-gate", os.pipe()
        proc = start(gated_command, stderr=writer, FAKE_PS_GATE=str(ps_gate), FAKE_PS_GATE_FOR="launcher")
        output = bytearray()

        def drained(ready):
            while select.select([reader], [], [], 0)[0] and (chunk := os.read(reader, 65536)):
                output.extend(chunk)
            return ready()

        until("the command", lambda: drained((where / "command-started").exists), proc)
        command_gate.touch()
        until("the held lookup", lambda: drained(ps_gate.with_suffix(".ready").exists), proc)
        # A second opening of the pipe, without blocking, fills it whatever it still holds.
        filler = os.open(f"/proc/self/fd/{writer}", os.O_WRONLY | os.O_NONBLOCK)
        os.write(filler, b"\0" * fcntl.fcntl(filler, getattr(fcntl, "F_GETPIPE_SZ", 1032)))
        os.close(filler)
        os.close(writer)
        os.kill(proc.pid, signal.SIGINT)
        until("the blocked message", lambda: "pipe_write" in pathlib.Path(f"/proc/{proc.pid}/wchan").read_text(), proc)
        ps_gate.touch()
        children = pathlib.Path(f"/proc/{proc.pid}/task/{proc.pid}/children")
        until("the lookup's end", lambda: not children.read_text().strip(), proc)
        while chunk := os.read(reader, 65536):
            output.extend(chunk)
        (where / "stderr").write_bytes(output.replace(b"\0", b""))
        require(finish(proc, 0), "cleanup is waiting for Docker", absent=["the lookup that confirms it failed"])
    else:
        raise RuntimeError("unknown case " + args.case)
finally:
    for gate in ("run-gate", "rm-gate", "command-gate", "ps-gate", "setsid-gate", "session-gate"):
        (where / gate).touch()
    if proc is not None and proc.poll() is None:
        os.killpg(proc.pid, signal.SIGKILL)
        proc.wait()
