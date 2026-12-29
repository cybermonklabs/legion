"""Run argv with a deadline on both the process group and delivery of its output."""

# Every bounded call starts this runner, so it imports only what it uses: _signal, since signal
# imports enum, and os.posix_spawn in place of subprocess, which imports signal, locale and re.
import _signal
import errno
import fcntl
import math
import os
import sys
import threading
import time

SIGNALS = {_signal.SIGHUP: "HUP", _signal.SIGINT: "INT", _signal.SIGTERM: "TERM"}
TICK = 0.01
INTERRUPT_GRACE = 0.25
REAP_GRACE = 0.05


def standard_descriptors():
    # An open of a control file or pipe must not take the place of a closed stdio descriptor.
    for fd in range(3):
        try:
            fcntl.fcntl(fd, fcntl.F_GETFD)
        except OSError as exc:
            if exc.errno != errno.EBADF:
                raise
            null = os.open(os.devnull, os.O_RDONLY if fd == 0 else os.O_WRONLY)
            if null != fd:
                os.dup2(null, fd)
                os.close(null)
            os.set_inheritable(fd, True)


def copy_output(source, target, errors, delivered, finished, wake):
    # These threads may block in write, but they neither control the clock nor own the child.
    try:
        try:
            while data := os.read(source, 65536):
                chunk = memoryview(data)
                while chunk:
                    written = os.write(target, chunk)
                    if written == 0:
                        raise OSError(errno.EIO, "write returned zero bytes")
                    chunk = chunk[written:]
        finally:
            os.close(source)
        delivered.set()
    except OSError as exc:
        name = "stdout" if target == 1 else "stderr"
        errors.append(f"bounded call: output lost on {name}: {exc.strerror}\n")
    finally:
        finished.set()
        wake.set()


def watch_exit(pid, exited, wake):
    # Wakes the clock when the child exits, without reaping it (see send).
    try:
        os.waitid(os.P_PID, pid, os.WEXITED | os.WNOWAIT)
    except ChildProcessError:
        pass
    exited.set()
    wake.set()


def child_exited(pid):
    return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None


def reap(pid, timeout):
    """Wait up to timeout seconds for the child; its exit code (-N for signal N), or None."""
    end = time.monotonic() + timeout
    while True:
        done, status = os.waitpid(pid, os.WNOHANG)
        if done:
            return os.waitstatus_to_exitcode(status)
        if time.monotonic() >= end:
            return None
        time.sleep(min(REAP_GRACE / 10, max(0, end - time.monotonic())))


def report(text):
    try:
        os.write(2, text.encode(errors="replace"))
    except OSError:
        pass


def write_result(control, how, output, status):
    if control == "-":
        return
    complete = "yes" if how == "exit" and output == "complete" else "no"
    result = os.path.join(control, "result")
    with open(result + ".tmp", "w", encoding="ascii") as record:
        record.write(f"v1 {os.path.basename(control)} {how} {output} {status} {complete}\n")
    os.replace(result + ".tmp", result)


def bounded_executable(program):
    guard = os.environ.get("LEGION_E2E_DOCKER_GUARD")
    if program != "docker" or not guard:
        return None
    # The lookup of shutil.which, without importing shutil (and its compression modules) on every call.
    for entry in os.get_exec_path():
        candidate = os.path.join(entry or os.curdir, program)
        if entry != guard and os.access(candidate, os.X_OK) and not os.path.isdir(candidate):
            return candidate
    raise FileNotFoundError(errno.ENOENT, os.strerror(errno.ENOENT), program)


def spawn(argv):
    """Start argv as subprocess.Popen(argv, stdout=PIPE, stderr=PIPE, start_new_session=True) does:
    stdin inherited, every other descriptor past 2 closed, SIGPIPE and SIGXFSZ at their defaults.
    Returns the child's PID and the read ends of its stdout and stderr."""
    executable = bounded_executable(argv[0])
    out_read, out_write = os.pipe()
    err_read, err_write = os.pipe()
    actions = [(os.POSIX_SPAWN_DUP2, out_write, 1), (os.POSIX_SPAWN_DUP2, err_write, 2)]
    for name in os.listdir("/proc/self/fd"):
        fd = int(name)
        try:
            if fd > 2 and os.get_inheritable(fd):
                actions.append((os.POSIX_SPAWN_CLOSE, fd))
        except OSError:
            pass  # listdir's own descriptor, closed by now
    try:
        pid = (os.posix_spawn if executable else os.posix_spawnp)(
            executable or argv[0], argv, {**os.environ, "LEGION_CALL_OWNER": str(os.getpid())},
            file_actions=actions, setsid=True, setsigdef=(_signal.SIGPIPE, _signal.SIGXFSZ),
        )
    finally:
        os.close(out_write)
        os.close(err_write)
    return pid, out_read, err_read


def run(seconds, control, notice, argv):
    began = time.monotonic()
    deadline = began + seconds
    interrupted = None
    delivery_errors = []
    streams = {"stdout": threading.Event(), "stderr": threading.Event()}

    def receive(signum, _frame):
        nonlocal interrupted
        if interrupted is None:
            interrupted = signum

    def check_control():
        if control != "-" and interrupted is None:
            try:
                with open(os.path.join(control, "signal"), encoding="ascii") as request:
                    name = request.read(8).strip()
            except FileNotFoundError:
                return
            for signum, known in SIGNALS.items():
                if name == known:
                    receive(signum, None)

    def finish(status, how, message=""):
        lost = ",".join(name for name, delivered in streams.items() if not delivered.is_set())
        output = f"lost:{lost}" if lost else "complete"
        if lost and status == 0:
            status = 125
        message += "".join(delivery_errors)
        write_result(control, how, output, status)
        if message:
            diagnostic = threading.Thread(target=report, args=(message,), daemon=True)
            diagnostic.start()
            diagnostic.join(REAP_GRACE)
        # A surviving writer has only a private pipe. Neither its EOF nor a blocked destination
        # write participates in shutdown. os._exit also avoids Python flushing inherited streams.
        os._exit(status)

    ignored = set()
    if control != "-":
        try:
            with open(os.path.join(control, "ignored"), encoding="ascii") as dispositions:
                ignored.update(dispositions.read().splitlines())
        except FileNotFoundError:
            pass
    for signum, name in SIGNALS.items():
        if name not in ignored and (control != "-" or _signal.getsignal(signum) != _signal.SIG_IGN):
            _signal.signal(signum, receive)
    check_control()
    if interrupted is not None:
        finish(128 + interrupted, "interrupt")
    try:
        pid, out_read, err_read = spawn(argv)
    except OSError as exc:
        finish(127 if exc.errno == errno.ENOENT else 126, "launch", f"bounded call: {argv[0]}: {exc.strerror}\n")

    # The clock wakes at each TICK to read a forwarded signal, and at once when a stream ends or
    # the child exits.
    wake, exited = threading.Event(), threading.Event()
    finished = {name: threading.Event() for name in streams}
    helpers = [
        threading.Thread(
            target=copy_output, args=(source, fd, delivery_errors, streams[name], finished[name], wake), daemon=True
        )
        for name, source, fd in (("stdout", out_read, 1), ("stderr", err_read, 2))
    ]
    helpers.append(threading.Thread(target=watch_exit, args=(pid, exited, wake), daemon=True))
    for helper in helpers:
        helper.start()

    def send(signum):
        # Do not reap the leader before the last group signal: its PID reserves the group ID.
        try:
            os.killpg(pid, signum)
            return ""
        except ProcessLookupError:
            return ""
        except OSError as exc:
            return f"bounded call: could not signal group {pid}: {exc.strerror}\n"

    cause = "deadline"
    status = 137
    issue = ""
    while True:
        wake.clear()
        check_control()
        now = time.monotonic()
        if interrupted is not None:
            cause = "interrupt"
            status = 128 + interrupted
            issue = send(interrupted)
            grace = min(deadline, now + INTERRUPT_GRACE)
            while time.monotonic() < grace:
                time.sleep(min(TICK, max(0, grace - time.monotonic())))
            break
        if now >= deadline:
            break
        if (exited.is_set() or child_exited(pid)) and all(done.is_set() for done in finished.values()):
            status = reap(pid, math.inf)
            if status < 0:
                finish(128 - status, "signal")
            finish(status, "exit")
        wake.wait(min(TICK, deadline - now))

    if cause == "deadline":
        time.sleep(2)  # planted: a runner slow past its deadline
    issue += send(_signal.SIGKILL)
    if reap(pid, REAP_GRACE) is None:
        issue += f"bounded call: cleanup incomplete: could not reap child {pid}\n"
    if cause == "deadline" and notice:
        issue = notice + "\n" + issue
    finish(status, cause, issue)


def main():
    standard_descriptors()
    if len(sys.argv) < 5:
        report("usage: docker-call.py SECONDS CONTROL_DIRECTORY DEADLINE_NOTICE PROGRAM [ARG ...]\n")
        if len(sys.argv) >= 3:
            write_result(sys.argv[2], "launch", "lost:stdout,stderr", 125)
        return 125
    try:
        seconds = float(sys.argv[1])
        if not math.isfinite(seconds) or seconds <= 0:
            raise ValueError
    except ValueError:
        report(f"bounded call: invalid deadline {sys.argv[1]!r}\n")
        write_result(sys.argv[2], "launch", "lost:stdout,stderr", 125)
        return 125
    run(seconds, sys.argv[2], sys.argv[3], sys.argv[4:])
    return 125


if __name__ == "__main__":
    sys.exit(main())
