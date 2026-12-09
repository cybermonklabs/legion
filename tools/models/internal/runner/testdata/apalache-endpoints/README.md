# Apalache owned-endpoint procfs fixtures

Each case directory holds `/proc/<pid>/fd` link targets (`proc-fd-links.txt`) alongside the raw `/proc/<pid>/net/tcp` (`proc-net-tcp.raw`) and `/proc/<pid>/net/tcp6` (`proc-net-tcp6.raw`) tables.

## Real Linux kernel captures

Captured on Linux 6.18.55+ from live processes:

- `jvm-port0`: pinned Apalache 0.62.4 on JRE 21.0.13.1 started with `server --port=0`; owns wildcard LISTEN port 37661 (`0x931D`).

- `foreign-beside-owned`: one owned LISTEN socket on port 39161 (`0x98F9`) beside a foreign process's LISTEN socket on port 37299 (`0x91B3`).

- `non-listen-connected`: two owned TCP sockets in ESTABLISHED (`01`) state and no LISTEN socket.

- `no-listener`: live process holding no sockets at all.

- `multiple-owned-ports`: one process owning two distinct LISTEN ports, 38107 (`0x94DB`) and 45271 (`0xB0D7`).

## Synthetic fixtures

- `tcp4-tcp6-same-port`: minimal synthetic fixture (IPv6 loopback was unavailable on the capture host) representing one process with both IPv4 and IPv6 LISTEN sockets bound to the same port 41234 (`0xA112`).
