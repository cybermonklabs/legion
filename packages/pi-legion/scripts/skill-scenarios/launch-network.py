import asyncio
import ctypes
import fcntl
import ipaddress
import json
import os
import re
import select
import signal
import socket
import struct
import sys
import time
from pathlib import Path
from urllib.parse import urlsplit

LOCAL_ENDPOINTS = ("DISPATCH_URL", "ENVOY_URL", "ENVOY_NATS_URL", "LEGION_DAEMON_URL")
DEFAULT_PORT = {"http": 80, "https": 443, "nats": 4222, "tls": 4222}


def prepare(pane, command_log, manifest):
    env = dict(
        line.split("=", 1) for line in Path(pane).read_text().splitlines() if line
    )
    local_urls = [(key, env[key]) for key in LOCAL_ENDPOINTS if env.get(key)]
    if command_log:
        command = re.search(
            r"^listening on (127\.0\.0\.1:\d+)$",
            Path(command_log).read_text(),
            re.MULTILINE,
        )
        if command is None:
            raise ValueError("the command service did not report its loopback port")
        local_urls.append(("command service", "http://" + command[1]))
    aliases = {}
    routes = {}
    for name, url in local_urls + [("model", url) for url in json.load(sys.stdin)]:
        if name == "ENVOY_NATS_URL" and "://" not in url:
            url = "nats://" + url.strip()
        endpoint = urlsplit(url)
        host = endpoint.hostname
        if host is None or endpoint.scheme not in DEFAULT_PORT:
            raise ValueError(f"{name} does not name a supported network endpoint")
        port = endpoint.port or DEFAULT_PORT[endpoint.scheme]
        if host == "localhost":
            addresses = ("127.0.0.1", "::1")
        else:
            try:
                address = ipaddress.ip_address(host)
            except ValueError:
                if name != "model" or re.fullmatch(r"[a-z0-9.-]+", host) is None:
                    raise ValueError(
                        f"{name} does not name a loopback endpoint"
                    ) from None
                aliases.setdefault(host, f"127.1.0.{len(aliases) + 1}")
                addresses = (aliases[host],)
            else:
                if not address.is_loopback:
                    raise ValueError(
                        f"{name} uses a non-loopback IP address; configure the model gateway by hostname"
                        if name == "model"
                        else f"{name} must use a loopback address"
                    )
                addresses = (host,)
        if port == 1 and name == "ENVOY_URL":
            continue
        for address in addresses:
            if routes.setdefault((address, port), host) != host:
                raise ValueError(
                    f"two destinations share loopback address {address}:{port}"
                )
    manifest_data = [aliases, [[ip, port, host] for (ip, port), host in routes.items()]]
    Path(manifest).write_text(json.dumps(manifest_data))


def wait_for_loopback():
    deadline = time.monotonic() + 2
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as probe:
        while True:
            flags = fcntl.ioctl(probe, 0x8913, struct.pack("40s", b"lo"))
            if struct.unpack_from("H", flags, 16)[0] & 1:
                return
            if time.monotonic() >= deadline:
                raise OSError("the sandbox's loopback interface did not come up")
            time.sleep(0.01)


def namespace_listeners(pid, routes):
    with (
        open(f"/proc/{pid}/ns/user", "rb") as user,
        open(f"/proc/{pid}/ns/net", "rb") as network,
    ):
        if os.fstat(network.fileno()).st_ino == os.stat("/proc/self/ns/net").st_ino:
            raise ValueError("bubblewrap did not create a private network namespace")
        receive, send = socket.socketpair()
        setup = os.fork()
        if setup == 0:
            receive.close()
            try:
                setns = ctypes.CDLL(None, use_errno=True).setns
                for namespace in (user, network):
                    if setns(namespace.fileno(), 0) < 0:
                        error = ctypes.get_errno()
                        raise OSError(
                            error,
                            f"cannot enter {namespace.name}: {os.strerror(error)}",
                        )
                wait_for_loopback()
                listeners = []
                for address, port, _ in routes:
                    family = socket.AF_INET6 if ":" in address else socket.AF_INET
                    listener = socket.socket(family)
                    if family == socket.AF_INET6:
                        listener.setsockopt(socket.IPPROTO_IPV6, socket.IPV6_V6ONLY, 1)
                    listener.bind((address, port))
                    listener.listen()
                    listeners.append(listener)
                socket.send_fds(
                    send, [b"ready"], [listener.fileno() for listener in listeners]
                )
            except OSError as error:
                print(
                    f"skill-scenarios: network setup: {error}",
                    file=sys.stderr,
                    flush=True,
                )
                os._exit(1)
            os._exit(0)
    send.close()
    with receive:
        _, fds, _, _ = socket.recv_fds(receive, 5, len(routes))
    _, status = os.waitpid(setup, 0)
    if status or len(fds) != len(routes):
        for fd in fds:
            os.close(fd)
        raise ValueError("could not open the sandbox's loopback listeners")
    return [socket.socket(fileno=fd) for fd in fds]


async def copy(reader, writer):
    while data := await reader.read(65536):
        writer.write(data)
        await writer.drain()
    writer.write_eof()


def relay(host, port):
    async def connected(reader, writer):
        try:
            remote, upstream = await asyncio.wait_for(
                asyncio.open_connection(host, port), 10
            )
            try:
                await asyncio.gather(copy(reader, upstream), copy(remote, writer))
            finally:
                upstream.close()
        except (TimeoutError, OSError):
            pass
        finally:
            writer.close()

    return connected


async def run(manifest, bwrap, options):
    divider = options.index("--")
    aliases, routes = json.loads(Path(manifest).read_text())
    info, sandbox_info = os.pipe()
    sandbox_gate, gate = os.pipe()
    hosts = os.memfd_create("hosts")
    try:
        lines = "".join(f"{address} {name}\n" for name, address in aliases.items())
        os.write(hosts, lines.encode() + Path("/etc/hosts").read_bytes())
        os.lseek(hosts, 0, os.SEEK_SET)
        sandbox = await asyncio.create_subprocess_exec(
            bwrap,
            "--info-fd",
            str(sandbox_info),
            "--block-fd",
            str(sandbox_gate),
            *options[:divider],
            "--ro-bind-data",
            str(hosts),
            "/etc/hosts",
            *options[divider:],
            env={},
            pass_fds=(3, 4, sandbox_info, sandbox_gate, hosts),
        )
    finally:
        for fd in (sandbox_info, sandbox_gate, hosts):
            os.close(fd)
    listeners = []
    servers = []
    sandbox_child = None
    try:
        with os.fdopen(info) as report:
            pid = json.load(report)["child-pid"]
        sandbox_child = os.pidfd_open(pid)
        listeners = namespace_listeners(pid, routes)
        for listener, (_, port, host) in zip(listeners, routes):
            servers.append(await asyncio.start_server(relay(host, port), sock=listener))
        os.write(gate, b"1")
        status = await sandbox.wait()
        return status if status >= 0 else 128 - status
    finally:
        try:
            if sandbox.returncode is None:
                if sandbox_child is not None:
                    try:
                        signal.pidfd_send_signal(sandbox_child, signal.SIGKILL)
                    except ProcessLookupError:
                        pass
                    gone = select.poll()
                    gone.register(sandbox_child, select.POLLIN)
                    gone.poll()
                await sandbox.wait()
        finally:
            os.close(gate)
            if sandbox_child is not None:
                os.close(sandbox_child)
            for server in servers:
                server.close()
            for listener in listeners:
                listener.close()


if __name__ == "__main__":
    try:
        if sys.argv[1] == "prepare":
            prepare(*sys.argv[2:])
        else:
            sys.exit(asyncio.run(run(sys.argv[2], sys.argv[3], sys.argv[4:])))
    except (OSError, ValueError, KeyError) as error:
        sys.exit(f"skill-scenarios: network setup: {error}")
