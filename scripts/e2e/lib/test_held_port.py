"""Tests of held-port.py keep and exec --from: what a client of the kept port sees."""

import os
import resource
import shutil
import signal
import socket
import subprocess
import sys
import tempfile
import threading
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "held-port.py")
# Each process of a row is a Python that needs neither the site module nor the environment's
# settings: without them it starts faster on a loaded host.
PYTHON = [sys.executable, "-I", "-S"]
# A server for exec --from: it answers each connection on descriptor 3 with "served by <pid>".
# Where SERVER_READY names a file, it creates that file just before its first accept().
SERVE = """
import os, socket
held = socket.socket(fileno=int(os.environ["SERVER_FD"]))
if "SERVER_READY" in os.environ:
    open(os.environ["SERVER_READY"], "w").close()
while True:
    connection, _ = held.accept()
    connection.sendall(f"served by {os.getpid()}\\n".encode())
    connection.close()
"""


def gated(gate):
    """SERVE, held back: it accepts nothing until the file gate exists. Until then, only the
    keeper can take a connection to the port."""
    return f"import os, time\nwhile not os.path.exists({gate!r}):\n    time.sleep(0.01)\n" + SERVE


# A server in a child: the process that exec --from started forks, writes the child's pid to the
# file it is given, and exits once the file go exists, as a server that forks its worker and
# leaves would.
FORK = """
import os, sys, time
child = os.fork()
if child:
    with open(sys.argv[1], "w") as file:
        file.write(str(child))
    while not os.path.exists(sys.argv[2]):
        time.sleep(0.01)
    os._exit(0)
exec(compile(sys.argv[3], "serve", "exec"))
"""
# A server whose connection to the keeper another process made: the process that connects
# forks, and the child receives the socket through that connection and serves it, while the
# process that connected exits once the child has it and the file go exists. The keeper's peer is then not the server,
# as it is not when the server runs in a process namespace the keeper cannot see.
HANDED = """
import importlib.machinery, os, socket, sys, time, types
held_port = importlib.machinery.SourceFileLoader("held_port", sys.argv[1]).load_module()
keeper = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
keeper.connect(sys.argv[2])
has, had = os.pipe()
child = os.fork()
if child:
    os.close(had)
    os.read(has, 1)
    with open(sys.argv[3], "w") as file:
        file.write(str(child))
    while not os.path.exists(sys.argv[4]):
        time.sleep(0.01)
    os._exit(0)
os.close(has)


class Connected:
    def __init__(self, connected):
        self.connected = connected

    def __enter__(self):
        return self

    def __exit__(self, *_):
        self.connected.close()

    def connect(self, path):
        pass

    def __getattr__(self, name):
        return getattr(self.connected, name)


def opened(*args, **kwargs):
    return Connected(keeper) if args[:1] == (socket.AF_UNIX,) else socket.socket(*args, **kwargs)


held_port.socket = types.SimpleNamespace(**vars(socket))
held_port.socket.socket = opened
received = held_port.receive(sys.argv[2])
held = received[0] if isinstance(received, tuple) else received
os.write(had, b"x")
os.close(had)
os.environ["SERVER_FD"] = str(held.fileno())
exec(compile(sys.argv[5], "serve", "exec"))
"""
# A server that asks for the socket as an older exec --from did: it reads one descriptor and,
# once the file go exists, closes the connection, so the keeper's mark never reaches it, and it
# serves in the process that asked.
OLDER = """
import os, socket, sys, time
keeper = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
keeper.connect(sys.argv[1])
_, fds, _, _ = socket.recv_fds(keeper, 1, 1)
os.environ["SERVER_FD"] = str(fds[0])
with open(sys.argv[2], "w") as file:
    file.write("held")
while not os.path.exists(sys.argv[3]):
    time.sleep(0.01)
keeper.close()
exec(compile(sys.argv[4], "serve", "exec"))
"""
# No wait in this test has a time limit. Each ends on what it waits for, or fails once the process
# that would bring it has exited; a hang ends at the test target's own limit. What the keeper must
# not do, a row reads from the events the keeper writes (held-port.py keep --events), not from a
# time in which nothing happened.


def received(client):
    """Return all that client reads until the other end closes it, or "reset"."""
    data = b""
    try:
        while chunk := client.recv(100):
            data += chunk
    except ConnectionResetError:
        return "reset"
    return data.decode()


def ask(port):
    """Return what the kept port answers one connection (see received)."""
    try:
        with socket.create_connection(("127.0.0.1", port)) as client:
            return received(client)
    except ConnectionResetError:
        return "reset"


def until(check, what, *processes):
    """Return the first true value of check(). It fails only once one of processes, which would
    bring that value, has exited without it."""
    while True:
        value = check()
        if value:
            return value
        for process in processes:
            if process.poll() is not None:
                value = check()
                if value:
                    return value
                raise AssertionError(f"{what}: process {process.pid} exited {process.returncode} first")
        time.sleep(0.01)


def read(path):
    try:
        with open(path) as file:
            return file.read()
    except FileNotFoundError:
        return ""


def alive(pid):
    """Whether pid runs: a process that exited and that no parent reaped yet does not."""
    try:
        with open(f"/proc/{pid}/stat") as stat:
            return stat.read().rsplit(")", 1)[1].split()[0] != "Z"
    except (FileNotFoundError, ProcessLookupError):
        return False


def descriptors(pid):
    """Return what each descriptor of pid is open on, by number."""
    held = {}
    for name in os.listdir(f"/proc/{pid}/fd"):
        try:
            held[int(name)] = os.readlink(f"/proc/{pid}/fd/{name}")
        except OSError:
            pass
    return held


def blocking(pid, fd=3):
    """Whether pid's descriptor fd, a socket, lacks O_NONBLOCK: the flag is one of the open
    socket, which the keeper and every server share."""
    if not os.readlink(f"/proc/{pid}/fd/{fd}").startswith("socket:"):
        raise AssertionError(f"descriptor {fd} of {pid} is not a socket")
    with open(f"/proc/{pid}/fdinfo/{fd}") as info:
        flags = next(int(line.split()[1], 8) for line in info if line.startswith("flags:"))
    return not flags & os.O_NONBLOCK


class Processes(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="held-port-test-")
        self.addCleanup(shutil.rmtree, self.dir, True)
        self.socket = os.path.join(self.dir, "keeper.sock")

    def stop(self, process):
        if process.poll() is None:
            process.terminate()
            process.wait()

    def start(self, *command, env=None):
        """Start command with exec --from, with env added to the environment; return once it holds
        the socket."""
        port_file = tempfile.mktemp(dir=self.dir, suffix=".port")
        server = subprocess.Popen(
            [*PYTHON, SCRIPT, "exec", "--from", self.socket, "--port-file", port_file]
            + ["--fd-env", "SERVER_FD", "--", *command],
            env=None if env is None else {**os.environ, **env},
        )
        self.addCleanup(self.stop, server)
        until(lambda: read(port_file), "the server holds the socket", server)
        return server

    def serve(self):
        """Start SERVE with exec --from; return once SERVE is about to accept. exec --from writes
        its port file before it runs SERVE, whose own start can take seconds on a loaded host."""
        ready = tempfile.mktemp(dir=self.dir, suffix=".ready")
        server = self.start(*PYTHON, "-c", SERVE, env={"SERVER_READY": ready})
        until(lambda: os.path.exists(ready), "the server is about to accept", server)
        return server


class KeptPort(Processes):
    def setUp(self):
        super().setUp()
        port_file = os.path.join(self.dir, "port")
        self.events_file = os.path.join(self.dir, "events")
        self.keeper = subprocess.Popen(
            [*PYTHON, SCRIPT, "keep", "--port-file", port_file, "--socket", self.socket]
            + ["--events", self.events_file]
        )
        self.addCleanup(self.stop, self.keeper)
        self.port = int(until(lambda: read(port_file).strip(), "the keeper writes its port file", self.keeper))
        self.seen = 0
        self.pids = []
        self.addCleanup(self.kill_pids)

    def kill_pids(self):
        for pid in self.pids:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass

    def serving(self, pid):
        self.assertEqual(ask(self.port), f"served by {pid}\n")

    def events(self, last, *processes):
        """Return the keeper's events after those read before, up to the first that starts with
        last, once the keeper has written it. It fails once the keeper, or one of processes whose
        act the keeper would note, has exited first."""

        def upto():
            lines = read(self.events_file).splitlines(keepends=True)[self.seen :]
            written = [line.rstrip("\n") for line in lines if line.endswith("\n")]
            for index, line in enumerate(written):
                if line.startswith(last):
                    return written[: index + 1]
            return None

        got = until(upto, f"the keeper writes {last!r}", self.keeper, *processes)
        self.seen += len(got)
        return got

    def held_back(self, go, closed, gate, pid):
        """Show that the keeper keeps the port for a server that waits at gate, while the process
        that asked for the socket waits for go. A connection made now is one only the keeper could
        take. Once go exists, the keeper sees the asker's pidfd or mark close; in one step it
        resets before it closes, so its events up to that close (closed) hold every reset of the
        connection. Then the gate opens, and the server answers the connection."""
        with socket.create_connection(("127.0.0.1", self.port)) as waiting:
            open(go, "w").close()
            self.assertEqual(self.events(closed.rsplit(" ", 1)[0]), [closed])
            open(gate, "w").close()
            self.assertEqual(received(waiting), f"served by {pid}\n")


# BUILD.bazel names each test class below in one of the two held_port targets: a class that no
# target names runs in no test.
class Resets(KeptPort):
    """Rows where the port resets a connection, or exec --from refuses, as no server can take it."""

    def test_the_port_of_a_stopped_server_resets_each_connection_until_the_next_server_serves(self):
        first = self.serve()
        self.serving(first.pid)
        first.terminate()
        first.wait()
        self.assertEqual(ask(self.port), "reset")
        self.assertEqual(ask(self.port), "reset")
        second = self.serve()
        self.serving(second.pid)
        # The keeper set O_NONBLOCK for each reset's accept and restored it: a server that
        # blocks in accept still blocks.
        self.assertTrue(blocking(second.pid), "the socket stayed non-blocking after the resets")

    def test_an_exec_with_no_descriptor_to_spare_refuses(self):
        # Descriptors 0-2 and the keeper's connection fill a limit of 4, so the socket does not
        # fit; under 5 the socket fits and the mark does not.
        for limit, what in ((4, "the held socket"), (5, "the keeper's mark")):
            with self.subTest(limit=limit):
                port_file = os.path.join(self.dir, f"refused-{limit}.port")
                ran = os.path.join(self.dir, f"ran-{limit}")
                refused = subprocess.run(
                    [*PYTHON, SCRIPT, "exec", "--from", self.socket, "--port-file", port_file]
                    + ["--fd-env", "SERVER_FD", "--", *PYTHON, "-c", f"open({ran!r}, 'w')"],
                    preexec_fn=lambda: resource.setrlimit(resource.RLIMIT_NOFILE, (limit, limit)),
                    capture_output=True, text=True,
                )
                self.assertEqual(refused.returncode, 1, refused.stderr)
                self.assertRegex(
                    refused.stderr,
                    rf"\Aheld-port: receive {what} .*: no descriptor to spare for it, or more than one came\n\Z",
                )
                self.assertEqual((read(port_file), os.path.exists(ran)), ("", False))
        server = self.serve()
        self.serving(server.pid)


class Keeps(KeptPort):
    """Rows where the keeper keeps the port for a server that has not started yet or still serves."""

    def test_a_connection_made_before_the_first_server_waits_for_it(self):
        with socket.create_connection(("127.0.0.1", self.port)) as early:
            server = self.serve()
            self.assertEqual(received(early), f"served by {server.pid}\n")

    def test_a_server_that_forks_and_leaves_its_child_serving_keeps_the_port(self):
        child_file, go, gate = (os.path.join(self.dir, name) for name in ("child", "go", "gate"))
        parent = self.start(*PYTHON, "-c", FORK, child_file, go, gated(gate))
        child = int(until(lambda: read(child_file), "the child's pid", parent))
        self.pids.append(child)
        self.assertEqual(self.events("handed"), ["handed 1"])
        self.held_back(go, "closed pidfd 1", gate, child)
        self.assertTrue(alive(child))
        for _ in range(3):
            self.serving(child)
        os.kill(child, signal.SIGTERM)
        self.assertEqual(self.events("closed"), ["closed mark 0"])
        self.assertEqual(ask(self.port), "reset")
        self.assertEqual(self.events("reset"), ["reset"])

    def test_a_server_that_is_not_the_keepers_peer_keeps_the_port(self):
        child_file, go, gate = (os.path.join(self.dir, name) for name in ("child", "go", "gate"))
        connector = subprocess.Popen(
            [*PYTHON, "-c", HANDED, SCRIPT, self.socket, child_file, go, gated(gate)]
        )
        self.addCleanup(self.stop, connector)
        child = int(until(lambda: read(child_file), "the child's pid", connector))
        self.pids.append(child)
        self.assertEqual(self.events("handed", connector), ["handed 1"])
        self.held_back(go, "closed pidfd 1", gate, child)
        for _ in range(3):
            self.serving(child)
        os.kill(child, signal.SIGTERM)
        self.assertEqual(self.events("closed"), ["closed mark 0"])
        self.assertEqual(ask(self.port), "reset")
        self.assertEqual(self.events("reset"), ["reset"])

    def test_a_server_that_takes_no_mark_keeps_the_port_while_it_runs(self):
        held_file, go, gate = (os.path.join(self.dir, name) for name in ("held", "go", "gate"))
        server = subprocess.Popen([*PYTHON, "-c", OLDER, self.socket, held_file, go, gated(gate)])
        self.addCleanup(self.stop, server)
        self.assertEqual(self.events("handed", server), ["handed 1"])
        until(lambda: read(held_file), "the server holds the socket", server)
        self.held_back(go, "closed mark 1", gate, server.pid)
        for _ in range(3):
            self.serving(server.pid)
        server.terminate()
        server.wait()
        self.assertEqual(self.events("closed"), ["closed pidfd 0"])
        self.assertEqual(ask(self.port), "reset")
        self.assertEqual(self.events("reset"), ["reset"])


class OlderKeeper(Processes):
    def test_a_server_gets_the_socket_from_a_keeper_that_sends_no_mark(self):
        # A keeper as held-port.py keep was before it sent a mark, in a thread: it answers a
        # connection to its unix socket with one descriptor, the held socket, and closes it.
        held = socket.create_server(("127.0.0.1", 0))
        self.addCleanup(held.close)
        keeper = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
        self.addCleanup(keeper.close)
        keeper.bind(self.socket)
        keeper.listen()

        def hand_out():
            connection, _ = keeper.accept()
            with connection:
                socket.send_fds(connection, [b"\0"], [held.fileno()])

        threading.Thread(target=hand_out, daemon=True).start()
        server = self.serve()
        self.assertEqual(ask(held.getsockname()[1]), f"served by {server.pid}\n")
        marks = [fd for fd, target in descriptors(server.pid).items() if fd > 3 and target.startswith("pipe:")]
        self.assertEqual(marks, [], "the server holds a pipe besides the socket")


if __name__ == "__main__":
    unittest.main()
