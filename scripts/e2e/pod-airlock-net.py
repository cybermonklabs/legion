"""Run the airlock stack on private loopback, with only its PostgreSQL port forwarded."""

import fcntl
import os
from pathlib import Path
import select
import shutil
import socket
import struct
import subprocess
import sys
import tempfile
import threading
from urllib.parse import urlsplit


def inside(script, port, channel, directory):
    # SIOCGIFFLAGS / SIOCSIFFLAGS: bring up lo without installing iproute2.
    with socket.socket(socket.AF_INET, socket.SOCK_DGRAM) as control:
        flags = bytearray(struct.pack('16sH22x', b'lo', 0))
        fcntl.ioctl(control, 0x8913, flags)
        flags[16] |= 1  # IFF_UP on linux/amd64
        fcntl.ioctl(control, 0x8914, flags)

    hosts = directory / 'hosts'
    hosts.write_text('127.0.0.1 localhost\n127.0.0.7 github.com api.github.com uploads.github.com\n')
    bundle = '/etc/ssl/certs/ca-certificates.crt'
    authority = directory / 'certificates'
    shutil.copyfile(bundle, authority)
    for source, target in ((hosts, '/etc/hosts'), (authority, bundle)):
        subprocess.run(['mount', '--bind', source, target], check=True)
    os.environ['POD_AIRLOCK_CA_FILE'] = str(authority)
    # The socket retains this network namespace after the parent receives it.
    with socket.socket(fileno=channel) as sender, socket.socket() as listener:
        listener.bind(('127.0.0.1', port))
        listener.listen()
        socket.send_fds(sender, [b'pg'], [listener.fileno()])
    os.execlp('bash', 'bash', script)


def forward(connection, port):
    with connection, socket.create_connection(('127.0.0.1', port)) as postgres:
        peers = {connection: postgres, postgres: connection}
        while peers:
            for reader in select.select(list(peers), [], [])[0]:
                data = reader.recv(65536)
                if data:
                    peers[reader].sendall(data)
                else:
                    peers.pop(reader).shutdown(socket.SHUT_WR)


def run(script, port, directory):
    receiver, sender = socket.socketpair()
    command = ['unshare', '--map-root-user', '--mount', '--net', '--propagation', 'private',
               sys.executable, __file__, script, str(sender.fileno()), directory]
    with receiver, sender, subprocess.Popen(command, pass_fds=(sender.fileno(),)) as stack:
        sender.close()
        _, descriptors, _, _ = socket.recv_fds(receiver, 2, 1)
        if not descriptors:
            return stack.wait() or 1
        with (socket.socket(fileno=descriptors[0]) as listener,
              os.fdopen(os.pidfd_open(stack.pid), 'rb', buffering=0) as done):
            while True:
                ready, _, _ = select.select([listener, done], [], [])
                if done in ready:
                    return stack.wait()
                connection, _ = listener.accept()
                threading.Thread(target=forward, args=(connection, port), daemon=True).start()


if __name__ == '__main__':
    endpoint = urlsplit(os.environ['LEGION_TEST_PG_DSN'])
    if endpoint.hostname != '127.0.0.1' or not endpoint.port:
        sys.exit('pod-airlock needs the test PostgreSQL service on 127.0.0.1')
    if len(sys.argv) == 4:
        inside(sys.argv[1], endpoint.port, int(sys.argv[2]), Path(sys.argv[3]))
    with tempfile.TemporaryDirectory() as work:
        sys.exit(run(sys.argv[1], endpoint.port, work))
