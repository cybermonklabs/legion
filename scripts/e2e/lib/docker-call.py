"""Run argv with a deadline on both the process group and delivery of its output."""

import errno
import fcntl
import math
import os
import queue
import signal
import subprocess
import sys
import threading
import time

SIGNALS = (signal.SIGHUP, signal.SIGINT, signal.SIGTERM)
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


def copy_output(stream, target, errors):
    # These threads may block in write, but they neither control the clock nor own the child.
    try:
        with stream:
            while data := stream.read(65536):
                chunk = memoryview(data)
                while chunk:
                    written = os.write(target, chunk)
                    if written == 0:
                        raise OSError(errno.EIO, "write returned zero bytes")
                    chunk = chunk[written:]
    except OSError as exc:
        name = "stdout" if target == 1 else "stderr"
        errors.put(f"bounded call: output lost on {name}: {exc.strerror}\n")


def child_exited(pid):
    return os.waitid(os.P_PID, pid, os.WEXITED | os.WNOHANG | os.WNOWAIT) is not None


def report(text):
    try:
        os.write(2, text.encode(errors="replace"))
    except OSError:
        pass


def run(seconds, control, notice, argv):
    began = time.monotonic()
    deadline = began + seconds
    interrupted = None
    delivery_errors = queue.SimpleQueue()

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
            if name in ("HUP", "INT", "TERM"):
                receive(getattr(signal, "SIG" + name), None)

    def finish(status, cause, message=""):
        if not delivery_errors.empty():
            if cause == "exit":
                cause = "delivery"
                status = status or 125
            while not delivery_errors.empty():
                message += delivery_errors.get_nowait()
        if control != "-":
            with open(os.path.join(control, "result"), "w", encoding="ascii") as result:
                result.write(cause + "\n")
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
    for signum in SIGNALS:
        if signum.name[3:] not in ignored and (control != "-" or signal.getsignal(signum) != signal.SIG_IGN):
            signal.signal(signum, receive)
    check_control()
    if interrupted is not None:
        finish(128 + interrupted, "interrupt")
    try:
        child = subprocess.Popen(
            argv, stdout=subprocess.PIPE, stderr=subprocess.PIPE, bufsize=0,
            start_new_session=True, env={**os.environ, "LEGION_CALL_OWNER": str(os.getpid())},
        )
    except OSError as exc:
        finish(127 if exc.errno == errno.ENOENT else 126, "launch", f"bounded call: {argv[0]}: {exc.strerror}\n")

    copies = [threading.Thread(target=copy_output, args=(stream, fd, delivery_errors), daemon=True)
              for stream, fd in ((child.stdout, 1), (child.stderr, 2))]
    for copier in copies:
        copier.start()

    def send(signum):
        # Do not reap the leader before the last group signal: its PID reserves the group ID.
        try:
            os.killpg(child.pid, signum)
            return ""
        except ProcessLookupError:
            return ""
        except OSError as exc:
            return f"bounded call: could not signal group {child.pid}: {exc.strerror}\n"

    cause = "deadline"
    status = 137
    issue = ""
    while True:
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
        if child_exited(child.pid) and not any(copier.is_alive() for copier in copies):
            status = child.wait()
            finish(128 - status if status < 0 else status, "exit")
        time.sleep(min(TICK, deadline - now))

    issue += send(signal.SIGKILL)
    try:
        child.wait(timeout=REAP_GRACE)
    except subprocess.TimeoutExpired:
        issue += f"bounded call: cleanup incomplete: could not reap child {child.pid}\n"
    if cause == "deadline" and notice:
        issue = notice + "\n" + issue
    finish(status, cause, issue)


def main():
    standard_descriptors()
    if len(sys.argv) < 5:
        report("usage: docker-call.py SECONDS CONTROL_DIRECTORY DEADLINE_NOTICE PROGRAM [ARG ...]\n")
        return 125
    try:
        seconds = float(sys.argv[1])
        if not math.isfinite(seconds) or seconds <= 0:
            raise ValueError
    except ValueError:
        report(f"bounded call: invalid deadline {sys.argv[1]!r}\n")
        return 125
    run(seconds, sys.argv[2], sys.argv[3], sys.argv[4:])
    return 125


if __name__ == "__main__":
    sys.exit(main())
