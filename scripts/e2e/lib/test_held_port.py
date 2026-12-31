"""Tests of held-port.py keep and exec --from: what a client of the kept port sees."""

import importlib.machinery
import os
import signal
import socket
import subprocess
import sys
import tempfile
import time
import unittest

HERE = os.path.dirname(os.path.abspath(__file__))
SCRIPT = os.path.join(HERE, "held-port.py")
# A server for exec --from: it answers each connection on descriptor 3 with "served by <pid>".
SERVE = """
import os, socket
held = socket.socket(fileno=int(os.environ["SERVER_FD"]))
while True:
    connection, _ = held.accept()
    connection.sendall(f"served by {os.getpid()}\\n".encode())
    connection.close()
"""
# The same server in a child: the process that exec --from started forks, writes the child's pid
# to the file it is given, and exits, as a server that forks its worker and leaves would.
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
# process that connected exits. The keeper's peer is then not the server, as it is not when
# the server runs in a process namespace the keeper cannot see.
HANDED = """
import importlib.machinery, os, socket, sys, types
held_port = importlib.machinery.SourceFileLoader("held_port", sys.argv[1]).load_module()
keeper = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
keeper.connect(sys.argv[2])
child = os.fork()
if child:
    with open(sys.argv[3], "w") as file:
        file.write(str(child))
    os._exit(0)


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


def ask(port):
    """Return what the kept port answers one connection, or the error a client sees."""
    with socket.create_connection(("127.0.0.1", port), timeout=ANSWER) as client:
        try:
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
    except FileNotFoundError:
        return False


class KeptPort(unittest.TestCase):
    def setUp(self):
        self.dir = tempfile.mkdtemp(prefix="held-port-test-")
        self.socket = os.path.join(self.dir, "keeper.sock")
        port_file = os.path.join(self.dir, "port")
        self.keeper = subprocess.Popen(
            [sys.executable, SCRIPT, "keep", "--port-file", port_file, "--socket", self.socket]
        )
        self.addCleanup(self.stop, self.keeper)

        self.port = int(wait_for(lambda: read(port_file).strip(), "the keeper writes its port file"))
        self.pids = []
        self.addCleanup(self.kill_pids)

    def stop(self, process):
        if process.poll() is None:
            process.terminate()
            process.wait(WAIT)

    def kill_pids(self):
        for pid in self.pids:
            try:
                os.kill(pid, signal.SIGKILL)
            except ProcessLookupError:
                pass

    def start(self, *command, wait=True):
        """Start command with exec --from; with wait, return once it holds the socket."""
        port_file = tempfile.mktemp(dir=self.dir, suffix=".port")
        server = subprocess.Popen(
            [sys.executable, SCRIPT, "exec", "--from", self.socket, "--port-file", port_file]
            + ["--fd-env", "SERVER_FD", "--", *command]
        )
        self.addCleanup(self.stop, server)
        if wait:
            wait_for(lambda: read(port_file), "the server holds the socket")
        return server

    def serving(self, pid):
        self.assertEqual(ask(self.port), f"served by {pid}\n")

    def test_a_connection_made_before_the_first_server_waits_for_it(self):
        with socket.create_connection(("127.0.0.1", self.port), timeout=WAIT) as early:
            server = self.start(sys.executable, "-c", SERVE, wait=False)
            self.assertEqual(early.recv(100).decode(), f"served by {server.pid}\n")

    def test_the_port_of_a_stopped_server_resets_each_connection_at_once(self):
        server = self.start(sys.executable, "-c", SERVE)
        self.serving(server.pid)
        server.terminate()
        server.wait(WAIT)
        started = time.monotonic()
        self.assertEqual(ask(self.port), "reset")
        self.assertLess(time.monotonic() - started, ANSWER / 2)

    def test_the_next_server_serves_the_same_port(self):
        first = self.start(sys.executable, "-c", SERVE)
        self.serving(first.pid)
        first.terminate()
        first.wait(WAIT)
        self.assertEqual(ask(self.port), "reset")
        second = self.start(sys.executable, "-c", SERVE)
        self.serving(second.pid)

    def test_a_server_that_forks_and_leaves_its_child_serving_keeps_the_port(self):
        child_file = os.path.join(self.dir, "child")
        parent = self.start(sys.executable, "-c", FORK, child_file, SERVE)
        parent.wait(WAIT)
        child = int(wait_for(lambda: read(child_file), "the child's pid"))
        self.pids.append(child)
        self.assertTrue(alive(child))
        for _ in range(3):
            self.serving(child)
        os.kill(child, signal.SIGTERM)
        wait_for(lambda: not alive(child), "the child exits")
        self.assertEqual(wait_for(lambda: ask(self.port) == "reset" and "reset", "a reset"), "reset")

    def test_a_server_that_is_not_the_keepers_peer_keeps_the_port(self):
        child_file = os.path.join(self.dir, "child")
        connector = subprocess.Popen([sys.executable, "-c", HANDED, SCRIPT, self.socket, child_file, SERVE])
        self.addCleanup(self.stop, connector)
        connector.wait(WAIT)
        child = int(wait_for(lambda: read(child_file), "the child's pid"))
        self.pids.append(child)
        for _ in range(3):
            self.serving(child)
        os.kill(child, signal.SIGTERM)
        wait_for(lambda: not alive(child), "the child exits")
        self.assertEqual(wait_for(lambda: ask(self.port) == "reset" and "reset", "a reset"), "reset")

    def test_a_server_that_takes_no_mark_keeps_the_port_while_it_runs(self):
        held_file = os.path.join(self.dir, "held")
        server = subprocess.Popen([sys.executable, "-c", OLDER, self.socket, held_file, SERVE])
        self.addCleanup(self.stop, server)
        wait_for(lambda: read(held_file), "the server holds the socket")
        for _ in range(3):
            self.serving(server.pid)
        server.terminate()
        server.wait(WAIT)
        self.assertEqual(wait_for(lambda: ask(self.port) == "reset" and "reset", "a reset"), "reset")


if __name__ == "__main__":
    unittest.main()
