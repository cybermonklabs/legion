"""Tests of held-port.py keep and exec --from: what a client of the kept port sees."""

import collections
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
SERVE = """
import os, socket
held = socket.socket(fileno=int(os.environ["SERVER_FD"]))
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
# file it is given, and exits, as a server that forks its worker and leaves would.
FORK = """
import os, sys
child = os.fork()
if child:
    with open(sys.argv[1], "w") as file:
        file.write(str(child))
    os._exit(0)
exec(compile(sys.argv[2], "serve", "exec"))
"""
# A server whose connection to the keeper another process made: the process that connects
# forks, and the child receives the socket through that connection and serves it, while the
# process that connected exits once the child has it. The keeper's peer is then not the server,
# as it is not when the server runs in a process namespace the keeper cannot see.
HANDED = """
import importlib.machinery, os, socket, sys, types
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
exec(compile(sys.argv[4], "serve", "exec"))
"""
# A server that asks for the socket as an older exec --from did: it reads one descriptor and
# closes the connection, so the keeper's mark never reaches it, and it serves in the process
# that asked.
OLDER = """
import os, socket, sys
with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as keeper:
    keeper.connect(sys.argv[1])
    _, fds, _, _ = socket.recv_fds(keeper, 1, 1)
os.environ["SERVER_FD"] = str(fds[0])
with open(sys.argv[2], "w") as file:
    file.write("held")
exec(compile(sys.argv[3], "serve", "exec"))
"""
WAIT = 5.0
ANSWER = 2.0
# How long a connection made while the server holds back must go unanswered. The keeper took
# the step it would reset the connection after before the connection is made, so a keeper that
# takes a live server for gone resets it within this time.
QUIET = 0.5


def ask(port):
    """Return what the kept port answers one connection, or the error a client sees."""
    try:
        with socket.create_connection(("127.0.0.1", port), timeout=ANSWER) as client:
            return client.recv(100).decode()
    except ConnectionResetError:
        return "reset"
    except socket.timeout:
        return "no answer"


def wait_for(read, what):
    deadline = time.monotonic() + WAIT
    while time.monotonic() < deadline:
        value = read()
        if value:
            return value
        time.sleep(0.02)
    raise AssertionError(f"{what} within {WAIT} s")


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


def kinds(pid):
    """Count pid's pidfds and pipes."""
    counted = collections.Counter()
    for target in descriptors(pid).values():
        if target == "anon_inode:[pidfd]" or target.startswith("pidfd:"):
            counted["pidfd"] += 1
        elif target.startswith("pipe:"):
            counted["pipe"] += 1
    return counted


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
            try:
                process.wait(WAIT)
            except subprocess.TimeoutExpired:
                process.kill()
                process.wait()
                raise

    def start(self, *command, wait=True):
        """Start command with exec --from; with wait, return once it holds the socket."""
        port_file = tempfile.mktemp(dir=self.dir, suffix=".port")
        server = subprocess.Popen(
            [*PYTHON, SCRIPT, "exec", "--from", self.socket, "--port-file", port_file]
            + ["--fd-env", "SERVER_FD", "--", *command]
        )
        self.addCleanup(self.stop, server)
        if wait:
            wait_for(lambda: read(port_file), "the server holds the socket")
        return server


class KeptPort(Processes):
    def setUp(self):
        super().setUp()
        port_file = os.path.join(self.dir, "port")
        self.keeper = subprocess.Popen([*PYTHON, SCRIPT, "keep", "--port-file", port_file, "--socket", self.socket])
        self.addCleanup(self.stop, self.keeper)
        self.port = int(wait_for(lambda: read(port_file).strip(), "the keeper writes its port file"))
        # The keeper holds a pidfd of each server's asker and the read end of each mark, and
        # closes the one it sees go. Before the first server it holds no pidfd.
        self.before = kinds(self.keeper.pid)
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

    def saw(self, kind, what):
        """Wait until the keeper holds no more descriptors of kind than before the first server:
        it has closed the one it watched go, and so acted on it."""
        wait_for(lambda: kinds(self.keeper.pid)[kind] <= self.before[kind], what)

    def held_back(self, gate, pid):
        """A connection made while the server waits at gate goes unanswered for QUIET seconds;
        once the gate opens, the server answers it."""
        try:
            with socket.create_connection(("127.0.0.1", self.port), timeout=QUIET) as waiting:
                try:
                    early = waiting.recv(100).decode()
                except socket.timeout:
                    early = None
                self.assertIsNone(early, "an answer came while the server held back")
                with open(gate, "w"):
                    pass
                waiting.settimeout(ANSWER)
                self.assertEqual(waiting.recv(100).decode(), f"served by {pid}\n")
        except ConnectionResetError:
            self.fail("the keeper reset a connection while the server it handed the socket lived")


# BUILD.bazel names each test class below in one of the two held_port targets: a class that no
# target names runs in no test.
class Resets(KeptPort):
    """Rows where the port resets a connection, or exec --from refuses, as no server can take it."""

    def test_the_port_of_a_stopped_server_resets_each_connection_until_the_next_server_serves(self):
        first = self.start(*PYTHON, "-c", SERVE)
        self.serving(first.pid)
        first.terminate()
        first.wait(WAIT)
        self.assertEqual(ask(self.port), "reset")
        self.assertEqual(ask(self.port), "reset")
        second = self.start(*PYTHON, "-c", SERVE)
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
                    capture_output=True, text=True, timeout=WAIT,
                )
                self.assertEqual(refused.returncode, 1, refused.stderr)
                self.assertRegex(
                    refused.stderr, rf"\Aheld-port: receive {what} .*: no descriptor to spare for it\n\Z"
                )
                self.assertEqual((read(port_file), os.path.exists(ran)), ("", False))
        server = self.start(*PYTHON, "-c", SERVE)
        self.serving(server.pid)


class Keeps(KeptPort):
    """Rows where the keeper keeps the port for a server that has not started yet or still serves."""

    def test_a_connection_made_before_the_first_server_waits_for_it(self):
        with socket.create_connection(("127.0.0.1", self.port), timeout=WAIT) as early:
            server = self.start(*PYTHON, "-c", SERVE, wait=False)
            self.assertEqual(early.recv(100).decode(), f"served by {server.pid}\n")

    def test_a_server_that_forks_and_leaves_its_child_serving_keeps_the_port(self):
        child_file = os.path.join(self.dir, "child")
        gate = os.path.join(self.dir, "gate")
        parent = self.start(*PYTHON, "-c", FORK, child_file, gated(gate))
        parent.wait(WAIT)
        child = int(wait_for(lambda: read(child_file), "the child's pid"))
        self.pids.append(child)
        self.assertTrue(alive(child))
        self.saw("pidfd", "the keeper sees the process that asked for the socket exit")
        self.held_back(gate, child)
        for _ in range(3):
            self.serving(child)
        os.kill(child, signal.SIGTERM)
        wait_for(lambda: not alive(child), "the child exits")
        self.assertEqual(wait_for(lambda: ask(self.port) == "reset" and "reset", "a reset"), "reset")

    def test_a_server_that_is_not_the_keepers_peer_keeps_the_port(self):
        child_file = os.path.join(self.dir, "child")
        gate = os.path.join(self.dir, "gate")
        connector = subprocess.Popen(
            [*PYTHON, "-c", HANDED, SCRIPT, self.socket, child_file, gated(gate)]
        )
        self.addCleanup(self.stop, connector)
        connector.wait(WAIT)
        child = int(wait_for(lambda: read(child_file), "the child's pid"))
        self.pids.append(child)
        self.saw("pidfd", "the keeper sees the process that asked for the socket exit")
        self.held_back(gate, child)
        for _ in range(3):
            self.serving(child)
        os.kill(child, signal.SIGTERM)
        wait_for(lambda: not alive(child), "the child exits")
        self.assertEqual(wait_for(lambda: ask(self.port) == "reset" and "reset", "a reset"), "reset")

    def test_a_server_that_takes_no_mark_keeps_the_port_while_it_runs(self):
        held_file = os.path.join(self.dir, "held")
        gate = os.path.join(self.dir, "gate")
        server = subprocess.Popen([*PYTHON, "-c", OLDER, self.socket, held_file, gated(gate)])
        self.addCleanup(self.stop, server)
        wait_for(lambda: read(held_file), "the server holds the socket")
        self.saw("pipe", "the keeper sees the mark that never reached the server close")
        self.held_back(gate, server.pid)
        for _ in range(3):
            self.serving(server.pid)
        server.terminate()
        server.wait(WAIT)
        self.assertEqual(wait_for(lambda: ask(self.port) == "reset" and "reset", "a reset"), "reset")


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
        server = self.start(*PYTHON, "-c", SERVE)
        self.assertEqual(ask(held.getsockname()[1]), f"served by {server.pid}\n")
        marks = [fd for fd, target in descriptors(server.pid).items() if fd > 3 and target.startswith("pipe:")]
        self.assertEqual(marks, [], "the server holds a pipe besides the socket")


if __name__ == "__main__":
    unittest.main()
