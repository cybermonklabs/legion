#!/usr/bin/env python3
"""held-port.py: start a server on a port the OS chose, held from the choice until it serves.

usage:
  held-port.py exec [--host H | --from SOCKPATH] [--port-file F] --fd-env NAME
                    [--env K=V]... [--pass NAME]... -- CMD [ARG]...
  held-port.py keep [--host H] --port-file F --socket SOCKPATH [--remove-socket-dir] [--events E]

exec
  Opens a listening TCP socket on H:0 (default 127.0.0.1; an IPv6 address such as ::1 works),
  so the kernel chooses the port, or with --from receives one already listening from the keeper
  serving the unix socket SOCKPATH. It puts the socket on descriptor 3, inheritable, and closes
  every other copy it holds. It replaces {port} in each --env value and in CMD and its ARGs
  with the socket's port, sets each --env K=V and NAME=3 in the environment, writes the port
  and a newline to F (atomically: a temporary file in F's directory, then a rename) and executes
  CMD in its own process. The PID stays the same, so a shell's $! is the server's PID. With
  --from it also passes CMD, on an inheritable descriptor above 3, the keeper's mark of this
  server: the keeper takes the server for gone once the process that asked for the socket has
  exited and no process holds that descriptor any more, so a server's children that inherit it
  count as the server. A mark this process has no descriptor to spare for is refused, like any
  failure before CMD runs.

  With --pass, CMD's environment is exactly each NAME of this process's environment, each --env
  K=V and NAME=3, and nothing else: no other variable of this process's environment, and nothing
  Python adds to its own (PEP 538's LC_CTYPE). A caller that must keep a setting out of every
  process's arguments (a database URL's password) exports it to this process and names it here.
  A NAME this process's environment lacks is refused before CMD runs.

  CMD must adopt the socket NAME names (ENVOY_LISTEN_FD, DISPATCH_LISTEN_FD, LEGION_LISTEN_FD):
  a server that binds the port itself fails with "address already in use".

  Any failure before CMD runs exits non-zero, naming what failed on stderr, and the socket closes
  with the process. A CMD that cannot be executed exits 127 (not found) or 126 after F was
  written; the port is free again once the process exits.

keep
  Opens one listening TCP socket on H:0 and holds it for its whole life. It serves the unix
  socket SOCKPATH, answering each connection with a copy of the held socket (SCM_RIGHTS), then
  writes the port to F, so a reader of F can connect at once. Each server started with
  `exec --from SOCKPATH` serves the same port, and a restart cannot lose it to another process.
  It runs until killed: SIGTERM or SIGINT exits 0 and removes SOCKPATH. With --remove-socket-dir
  it also removes SOCKPATH's directory, made for it alone, on every exit: a caller keeps the
  socket in a short directory of its own (a unix socket path holds at most 107 bytes) and the
  keeper's stop cleans it up.

  Until the first server starts, a connection to the port waits in the kernel's queue, and that
  server answers it. Once every server handed the socket is gone (see exec), the keeper accepts
  each connection and resets it at once (SO_LINGER 0), until the next server asks for the
  socket: a caller that checks whether the server is down sees a reset, not a hang. A server
  counts as gone only when the process that asked for the socket has exited and no process
  holds the mark exec passed it, so a server that forks its worker and exits, or whose process
  the keeper cannot watch, keeps the port. A server that closes the mark and also leaves the
  socket to a process outliving the one that asked is taken for gone while it serves. Where the
  kernel offers the keeper no pidfd, a server counts by its mark alone, so one started by an
  older exec --from, which drops the mark, is taken for gone at once. A server the keeper can
  watch neither way (it had no descriptor to spare) keeps the port until the keeper stops.

  With --events, the keeper appends one line to E for each thing it does to a server or a
  connection, in the order it does them: "handed N" when it hands a server the socket, "closed
  pidfd N" once the process that asked for the socket has exited, "closed mark N" once no process
  holds a server's mark, and "reset" when it resets a connection. N is how many servers hold the
  port after it. In one step the keeper resets before it closes what it saw go, so a reader that
  sees a close has seen every reset before it. A reader can so tell what the keeper did not do
  from what it wrote, without waiting for it.

This replaces picking a free port and passing its number: a port that was free a moment ago can
be taken before the server binds it, and a held one cannot.
"""

import argparse
import errno
import fcntl
import os
import select
import signal
import socket
import struct
import sys
import time

FD = 3
USAGE = __doc__.split("\n\n", 2)[1]


class Refusal(Exception):
    """A failure the helper reports on stderr and exits 1 for."""


def listen(host):
    """Return a socket listening on host and a port the kernel chooses."""
    try:
        family, kind, proto, _, address = socket.getaddrinfo(
            host, 0, type=socket.SOCK_STREAM, flags=socket.AI_PASSIVE
        )[0]
        held = socket.socket(family, kind, proto)
    except OSError as error:
        raise Refusal(f"open a TCP socket on {host}: {error}") from error
    try:
        held.bind(address)
        held.listen(socket.SOMAXCONN)
    except OSError as error:
        held.close()
        raise Refusal(f"listen on {host} port 0: {error}") from error
    return held


# Why a control message comes cut (MSG_CTRUNC): this process had no descriptor to spare for what
# it carried, or the keeper sent more descriptors than the one each message holds.
CUT = "no descriptor to spare for it, or more than one came"


def received_fds(keeper, cloexec):
    _, fds, flags, _ = socket.recv_fds(keeper, 1, 1, cloexec)
    if not cloexec:
        for fd in fds:
            os.set_inheritable(fd, False)
    return fds, flags


def receive(path):
    """Return the listening socket the keeper serving the unix socket path hands over, and the
    keeper's mark of this server: a descriptor, or None from a keeper that sends none. A socket or
    a mark this process had no descriptor for is a refusal: without the mark the keeper could take
    a server that forks and exits for gone while its child serves."""
    try:
        with socket.socket(socket.AF_UNIX, socket.SOCK_STREAM) as keeper:
            keeper.connect(path)
            cloexec = getattr(socket, "MSG_CMSG_CLOEXEC", 0)
            fds, flags = received_fds(keeper, cloexec)
            try:
                marks, mark_flags = received_fds(keeper, cloexec)
            except OSError:
                marks, mark_flags = [], 0
    except OSError as error:
        raise Refusal(f"receive the held socket from the keeper at {path}: {error}") from error
    if (flags | mark_flags) & socket.MSG_CTRUNC:
        for fd in fds + marks:
            os.close(fd)
        if flags & socket.MSG_CTRUNC:
            raise Refusal(f"receive the held socket from the keeper at {path}: {CUT}")
        raise Refusal(f"receive the keeper's mark from {path}: {CUT}")
    mark = None
    if len(marks) == 1:
        mark = marks[0]
    else:
        for fd in marks:
            os.close(fd)
    if len(fds) != 1:
        for fd in fds + ([mark] if mark is not None else []):
            os.close(fd)
        raise Refusal(f"the keeper at {path} sent {len(fds)} descriptors, not one socket")
    try:
        held = socket.socket(fileno=fds[0])
    except OSError as error:
        os.close(fds[0])
        if mark is not None:
            os.close(mark)
        raise Refusal(f"the keeper at {path} sent no socket: {error}") from error
    if (
        held.family not in (socket.AF_INET, socket.AF_INET6)
        or held.type != socket.SOCK_STREAM
        or held.getsockopt(socket.SOL_SOCKET, socket.SO_ACCEPTCONN) == 0
    ):
        held.close()
        if mark is not None:
            os.close(mark)
        raise Refusal(f"the keeper at {path} sent a socket that is not a listening TCP socket")
    return held, mark


def port_of(held):
    return held.getsockname()[1]


def write_port(path, port):
    """Write port to path through a temporary file in its directory and a rename."""
    temporary = os.path.join(
        os.path.dirname(os.path.abspath(path)), f".{os.path.basename(path)}.{os.getpid()}.tmp"
    )
    try:
        with open(temporary, "w", encoding="ascii") as file:
            file.write(f"{port}\n")
        os.replace(temporary, path)
    except OSError as error:
        try:
            os.unlink(temporary)
        except OSError:
            pass
        raise Refusal(f"write the port file {path}: {error}") from error


def environment_pair(value):
    key, separator, _ = value.partition("=")
    if not separator or not key:
        raise argparse.ArgumentTypeError(f"--env takes K=V, not {value!r}")
    return value


def run_exec(args, command):
    if not command:
        raise Refusal("exec takes a command after --")
    if not args.fd_env or "=" in args.fd_env:
        raise Refusal(f"--fd-env takes a variable name, not {args.fd_env!r}")
    held, mark = receive(args.source) if args.source else (listen(args.host), None)
    if mark is not None:
        # Above FD, so that putting the socket on FD cannot close it; inheritable, so that CMD
        # and the children it does not close it in hold it.
        try:
            moved = fcntl.fcntl(mark, fcntl.F_DUPFD, FD + 1)
        except OSError as error:
            raise Refusal(f"keep the keeper's mark on a descriptor above {FD}: {error}") from error
        finally:
            os.close(mark)
        os.set_inheritable(moved, True)
    port = port_of(held)
    fd = held.detach()
    if fd == FD:
        os.set_inheritable(FD, True)
    else:
        os.dup2(fd, FD, inheritable=True)
        os.close(fd)

    def substitute(text):
        return text.replace("{port}", str(port))

    if args.passed:
        missing = [name for name in args.passed if name not in os.environ]
        if missing:
            raise Refusal(f"--pass names variables this process's environment lacks: {', '.join(missing)}")
        env = {name: os.environ[name] for name in args.passed}
    else:
        env = dict(os.environ)
    for pair in args.env:
        key, _, value = pair.partition("=")
        env[key] = substitute(value)
    env[args.fd_env] = str(FD)
    argv = [substitute(word) for word in command]
    if args.port_file:
        write_port(args.port_file, port)

    signal.signal(signal.SIGPIPE, signal.SIG_DFL)
    signal.signal(signal.SIGXFSZ, signal.SIG_DFL)
    try:
        os.execvpe(argv[0], argv, env)
    except OSError as error:
        print(f"held-port: execute {argv[0]}: {error}", file=sys.stderr)
        sys.exit(127 if isinstance(error, FileNotFoundError) else 126)


def stop(signum, frame):
    raise SystemExit(0)


def run_keep(args):
    try:
        keep(args)
    finally:
        if args.remove_socket_dir:
            try:
                os.rmdir(os.path.dirname(args.socket))
            except OSError:
                pass


class Server:
    """A server the keeper handed the socket: the process that asked for it (a pidfd, or None
    where the keeper cannot see that process) and the read end of the pipe whose write end,
    the mark, went with the socket (None once every copy of the mark is closed). A server the
    keeper could watch neither way (it had no descriptor to spare) counts as live for the
    keeper's whole life: taking it for gone would reset connections it may still serve."""

    def __init__(self, pidfd, mark):
        self.pidfd = pidfd
        self.mark = mark
        self.unwatched = pidfd is None and mark is None

    def watched(self):
        return [fd for fd in (self.pidfd, self.mark) if fd is not None]

    def live(self, ready, closed):
        """Note what poll found ready, append the kind of each descriptor closed to closed, and
        return whether the server may still serve."""
        if self.pidfd is not None and ready.get(self.pidfd, 0):
            os.close(self.pidfd)
            self.pidfd = None
            closed.append("pidfd")
        if self.mark is not None and ready.get(self.mark, 0):
            gone = ready[self.mark] & (select.POLLHUP | select.POLLERR)
            if not gone:
                try:
                    gone = not os.read(self.mark, 4096)
                except OSError:
                    gone = True
            if gone:
                os.close(self.mark)
                self.mark = None
                closed.append("mark")
        return self.unwatched or self.pidfd is not None or self.mark is not None


# SO_PEERPIDFD (Linux 6.5): a pidfd of the process at the other end of a unix socket. Python 3.13
# has no name for it; 77 is its number in <asm-generic/socket.h>, which these machines use.
PEER_PIDFD = getattr(socket, "SO_PEERPIDFD", None)
if PEER_PIDFD is None and sys.platform == "linux" and os.uname().machine in ("x86_64", "aarch64", "riscv64"):
    PEER_PIDFD = 77
# What SO_PEERPIDFD fails with when the process has exited and been reaped (EINVAL, ESRCH), when
# the socket records no process (ENODATA), or when the keeper has no descriptor to spare: the
# fallback would fail too, or open whatever process took the id.
NO_PEER = (errno.EINVAL, errno.ESRCH, errno.ENODATA, errno.EMFILE, errno.ENFILE)
PAUSE = 0.1


def asker_pidfd(connection):
    """Return a pidfd of the process that connected, or None where the keeper cannot see it.

    SO_PEERPIDFD opens that very process. Where the kernel lacks it, the fallback reads the
    process's id (SO_PEERCRED) and opens that id (pidfd_open): if the process exited in between
    and another took its id, that opens the other process."""
    if PEER_PIDFD is not None:
        try:
            return connection.getsockopt(socket.SOL_SOCKET, PEER_PIDFD)
        except OSError as error:
            if error.errno in NO_PEER:
                return None
    option = getattr(socket, "SO_PEERCRED", None)
    if option is None or not hasattr(os, "pidfd_open"):
        return None
    try:
        pid, _, _ = struct.unpack("3i", connection.getsockopt(socket.SOL_SOCKET, option, struct.calcsize("3i")))
        return os.pidfd_open(pid) if pid > 0 else None
    except OSError:
        return None


def hand_out(connection, held):
    """Send the held socket, then the mark; return the Server, or None if the socket did not go."""
    pidfd = asker_pidfd(connection)
    try:
        mark, given = os.pipe()
    except OSError as error:
        # No descriptor to spare: the server goes without a mark.
        print(f"held-port: make the mark of a server: {error}", file=sys.stderr)
        mark = given = None
    try:
        socket.send_fds(connection, [b"\0"], [held.fileno()])
    except OSError as error:
        print(f"held-port: hand the held socket to a server: {error}", file=sys.stderr)
        for fd in (pidfd, mark, given):
            if fd is not None:
                os.close(fd)
        return None
    if given is not None:
        try:
            # An exec of an older held-port reads one descriptor and closes the connection, which
            # closes the mark in flight: that server then counts by its process alone.
            socket.send_fds(connection, [b"\0"], [given])
        except OSError:
            pass
        finally:
            os.close(given)
    return Server(pidfd, mark)


def refuse(held):
    """Accept one connection on the held socket, if one still waits, and reset it (SO_LINGER 0);
    return whether it reset one.

    The accept does not wait: a server the keeper takes for gone while it serves (see keep) can
    take the connection first, and a keeper waiting in accept would hand the socket to no next
    server until another connection came. O_NONBLOCK is a flag of the open socket, which every
    server shares, so the keeper sets it for this one accept alone, and only while it takes every
    server for gone; such a server that calls accept in that moment gets EAGAIN. SIGTERM and SIGINT
    wait until the flags are restored and the connection is reset, so the keeper never exits on
    either with the flag set."""
    blocked = signal.pthread_sigmask(signal.SIG_BLOCK, {signal.SIGTERM, signal.SIGINT})
    try:
        flags = fcntl.fcntl(held, fcntl.F_GETFL)
        fcntl.fcntl(held, fcntl.F_SETFL, flags | os.O_NONBLOCK)
        try:
            connection, _ = held.accept()
        finally:
            fcntl.fcntl(held, fcntl.F_SETFL, flags)
        with connection:
            connection.setsockopt(socket.SOL_SOCKET, socket.SO_LINGER, struct.pack("ii", 1, 0))
    except BlockingIOError:
        return False
    except OSError as error:
        # No descriptor to spare, say: the connection waits, and the keeper pauses, not to spin.
        print(f"held-port: take a connection to reset it: {error}", file=sys.stderr)
        failed = True
    else:
        failed = False
    finally:
        signal.pthread_sigmask(signal.SIG_SETMASK, blocked)
    if failed:
        time.sleep(PAUSE)
    return not failed


def drain(fd):
    try:
        while os.read(fd, 4096):
            pass
    except BlockingIOError:
        pass


def events_of(path):
    """Return a function that appends one line to the file path, or one that does nothing."""
    if path is None:
        return lambda line: None
    try:
        fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_APPEND | os.O_CLOEXEC, 0o644)
    except OSError as error:
        raise Refusal(f"open the events file {path}: {error}") from error

    def note(line):
        try:
            os.write(fd, f"{line}\n".encode())
        except OSError as error:
            print(f"held-port: write the events file {path}: {error}", file=sys.stderr)

    return note


def keep(args):
    note = events_of(args.events)
    held = listen(args.host)
    server = socket.socket(socket.AF_UNIX, socket.SOCK_STREAM)
    # Python runs a signal's handler between two of its own steps, so a SIGTERM that lands after
    # the loop's last step and before poll() starts would wait inside poll() for the next event.
    # The signal also writes a byte to this pipe, which every poll() watches, so poll() returns.
    woken, wake = os.pipe()
    os.set_blocking(woken, False)
    os.set_blocking(wake, False)
    signal.set_wakeup_fd(wake, warn_on_full_buffer=False)
    signal.signal(signal.SIGTERM, stop)
    signal.signal(signal.SIGINT, stop)
    try:
        server.bind(args.socket)
    except OSError as error:
        raise Refusal(f"serve the unix socket {args.socket}: {error}") from error
    try:
        try:
            server.listen(socket.SOMAXCONN)
        except OSError as error:
            raise Refusal(f"serve the unix socket {args.socket}: {error}") from error
        write_port(args.port_file, port_of(held))
        servers, handed = [], False
        while True:
            # Only between servers does the keeper accept on the held socket, so it never takes
            # a connection a live server would have answered.
            refusing = handed and not servers
            poll = select.poll()
            poll.register(woken, select.POLLIN)
            poll.register(server, select.POLLIN)
            for each in servers:
                for fd in each.watched():
                    poll.register(fd, select.POLLIN)
            if refusing:
                poll.register(held, select.POLLIN)
            ready = dict(poll.poll())
            if ready.get(woken, 0):
                drain(woken)
            if ready.get(server.fileno(), 0):
                try:
                    connection, _ = server.accept()
                except OSError as error:
                    # No descriptor to spare, say: the asker waits, and the keeper pauses, not to spin.
                    print(f"held-port: take a connection on {args.socket}: {error}", file=sys.stderr)
                    time.sleep(PAUSE)
                    continue
                with connection:
                    given = hand_out(connection, held)
                if given is not None:
                    servers.append(given)
                    handed = True
                    note(f"handed {len(servers)}")
                continue
            # Reset before noting closes: a reader that sees a close has then seen each reset before it.
            if refusing and ready.get(held.fileno(), 0) and refuse(held):
                note("reset")
            closed = []
            servers = [each for each in servers if each.live(ready, closed)]
            for kind in closed:
                note(f"closed {kind} {len(servers)}")
    finally:
        server.close()
        try:
            os.unlink(args.socket)
        except FileNotFoundError:
            pass


def parser(name):
    commands = argparse.ArgumentParser(prog=f"held-port.py {name}", add_help=False, allow_abbrev=False)
    commands.add_argument("--port-file", required=name == "keep")
    if name == "exec":
        source = commands.add_mutually_exclusive_group()
        source.add_argument("--host", default="127.0.0.1")
        source.add_argument("--from", dest="source")
        commands.add_argument("--fd-env", required=True)
        commands.add_argument("--env", action="append", default=[], type=environment_pair)
        commands.add_argument("--pass", dest="passed", action="append", default=[])
    else:
        commands.add_argument("--host", default="127.0.0.1")
        commands.add_argument("--socket", required=True)
        commands.add_argument("--remove-socket-dir", action="store_true")
        commands.add_argument("--events")
    return commands


def main(argv):
    if argv[:1] in (["-h"], ["--help"]):
        print(__doc__, end="")
        return 0
    if argv[:1] not in (["exec"], ["keep"]):
        print(USAGE, file=sys.stderr)
        return 2
    name, rest = argv[0], argv[1:]
    options, command = rest, []
    if name == "exec" and "--" in rest:
        split = rest.index("--")
        options, command = rest[:split], rest[split + 1 :]
    if "-h" in options or "--help" in options:
        print(__doc__, end="")
        return 0
    args = parser(name).parse_args(options)
    try:
        if name == "exec":
            run_exec(args, command)
        else:
            run_keep(args)
    except Refusal as refusal:
        print(f"held-port: {refusal}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    sys.exit(main(sys.argv[1:]))
