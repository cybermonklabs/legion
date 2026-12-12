#!/usr/bin/env python3
"""The process-lifecycle cases of test-postgres.test.sh: each kills the reaper or the launcher,
closes or blocks the launcher's error output, or holds a call of the harness's fake Docker client
and signals the launcher meanwhile.

Usage: packages/envoy/scripts/test-postgres-lifecycle.py <launcher> <root> <case> [<option>...]

<root> holds the fake client as bin/docker. One run of the case gets its own directory under
<root>, named for the case and its options. The script exits 0 when the case holds, and raises
with the reason when it does not.
"""
import argparse, fcntl, os, pathlib, select, signal, subprocess, time

parser = argparse.ArgumentParser()
parser.add_argument("script")
parser.add_argument("root", type=pathlib.Path)
parser.add_argument("case")
parser.add_argument("--signal", choices=["SIGINT", "SIGTERM"])
parser.add_argument("--sigpipe", choices=["default", "ignored"], default="default")
parser.add_argument("--to", choices=["client", "timeout"])
parser.add_argument("--run", type=int, help="the number of this run, for a case the harness runs more than once")
args = parser.parse_args()
case = " ".join([args.case] + ([args.signal] if args.signal else []) + ([f"to {args.to}"] if args.to else [])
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


def start(command, stderr=None, **env):
    env = dict(os.environ, PATH=str(args.root / "bin") + os.pathsep + os.environ["PATH"],
               FAKE_STATE=str(state), FAKE_CALLS=str(where / "calls"), TMPDIR=str(tmp), **env)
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
    if any(tmp.iterdir()):
        raise RuntimeError(f"{case}: the launcher left {[p.name for p in tmp.iterdir()]} in its TMPDIR")
    return stderr


def require(stderr, *present, absent=()):
    for text in present:
        if text.encode() not in stderr:
            raise RuntimeError(f"{case}: stderr lacks {text!r}: {stderr.decode()}")
    for text in absent:
        if text.encode() in stderr:
            raise RuntimeError(f"{case}: stderr holds {text!r}: {stderr.decode()}")


def parent(pid):
    return int(pathlib.Path(f"/proc/{pid}/stat").read_text().rsplit(")", 1)[1].split()[1])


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
    elif args.case == "reaper-killed-during-command":
        # The launcher says the reaper failed; Bash's job notice, which quotes the reaper, stays out.
        proc = start(gated_command)
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        stderr = finish(proc, 1)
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
        proc = start(gated_command, FAKE_RM_GATE=str(rm_gate))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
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
        proc = start(gated_command, FAKE_RM_STATUS="1", FAKE_PS_FAIL_AFTER="1")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        stderr = finish(proc, 1, removed=False)
        require(stderr, f"test-postgres: cannot list {owner()}; inspect with: docker ps -a --filter label={owner()}",
                absent=["could not remove"])
    elif args.case == "relist-deadline":
        # Every removal fails and each lookup takes two seconds: the launcher sends the removal
        # again on each pass and gives up ten seconds after the first one answered, not after a
        # number of lookups.
        proc = start(gated_command, FAKE_RM_STATUS="1", FAKE_PS_DELAY="2")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        began = time.monotonic()
        stderr = finish(proc, 1, removed=False)
        took = time.monotonic() - began
        require(stderr, "; inspect with: docker ps -a --filter label=", "could not remove")
        if took > 16 or removals() < 2:
            raise RuntimeError(f"{case}: cleanup took {took:.1f} s with {removals()} removals sent")
    elif args.case == "removal-gets-no-answer":
        # The reaper dies; the launcher's first removal gets no answer within its call's limit.
        # The launcher sends it again, and the second one removes the container.
        proc = start(gated_command, FAKE_RM_GATE=str(where / "rm-gate"), FAKE_RM_GATE_FIRST="1")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        require(finish(proc, 1), "the Docker reaper did not complete", absent=["could not remove"])
        if removals() != 2:
            raise RuntimeError(f"{case}: {removals()} removals sent")
    elif args.case == "interrupt-during-relist":
        # The reaper dies and every removal is refused, so the launcher pauses half a second
        # between passes. One interrupt in a pause neither ends cleanup nor changes its report.
        proc = start(gated_command, FAKE_RM_STATUS="1")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
        until("a refused removal", lambda: removals() >= 1, proc)
        time.sleep(0.2)
        os.killpg(proc.pid, signal.SIGINT)
        stderr = finish(proc, 1, removed=False)
        require(stderr, "cleanup is waiting for Docker", "could not remove ", absent=["stopped waiting"])
    elif args.case == "lookup-gets-no-answer":
        # The launcher's own lookup never answers: its time limit ends it, reported as a failed lookup.
        proc = start(gated_command, FAKE_PS_GATE=str(where / "ps-gate"))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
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
        proc = start(gated_command, FAKE_PS_GATE=str(ps_gate))
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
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
        proc = start(gated_command, FAKE_PS_UNREADABLE="yes")
        until("the command", lambda: (where / "command-started").exists(), proc)
        kill_reaper()
        command_gate.touch()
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

        def group_gone():
            try:
                os.killpg(proc.pid, 0)
            except ProcessLookupError:
                return True
            return False

        until("the drain's end", group_gone, None, seconds=2)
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
    for gate in ("run-gate", "rm-gate", "command-gate", "ps-gate"):
        (where / gate).touch()
    if proc is not None and proc.poll() is None:
        os.killpg(proc.pid, signal.SIGKILL)
        proc.wait()
