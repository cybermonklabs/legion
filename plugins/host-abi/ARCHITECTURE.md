# host-abi architecture

`host-abi` is the typed local interface between a Claude Code or Codex Envoy plugin process and that host's other plugin processes (Dispatch and Legion).

## Parts

- The server (`src/server.ts`): runs in the Envoy plugin's process, listens on a Unix domain socket via `node:net`, registers sessions, dispatches method calls and validates callers by kernel peer credentials.

- The client (`src/client.ts`): runs in each Dispatch or Legion plugin process.
  Each connection binds to exactly one session at connect time.
  The kernel identifies the caller via `SO_PEERCRED` on the Unix socket -- no PID header is used.

- The peer credential reader (`src/peercred.ts`): reads peer credentials via `getsockopt(2)` through `bun:ffi`, lazy-loaded on first call.
  On Linux, `SO_PEERCRED` returns the peer's PID, UID and GID in one call.
  On macOS, `LOCAL_PEERPID` returns the PID and `LOCAL_PEERCRED` returns UID and GID (two calls).
  Both platforms provide the peer PID for process ancestry checking.
  On unsupported platforms, `getPeerCredentials` returns undefined and the server refuses all connections with `UNAUTHORIZED_CALLER`.

- The peer check (`src/peer-check.ts`): verifies that a caller process is a descendant of the host
  process that started the Envoy plugin, by walking `/proc/<pid>/stat` or falling back to `ps`.

- The pointer discovery (`src/discover.ts`): locates the host-abi socket path using per-pid pointer files.
  Each server writes a pointer file named `host-abi.<hostPid>.pointer` in its data directory.
  Discovery scans the directory for matching pointer files and selects the one whose embedded pid
  is an ancestor of the calling process, via `isDescendantOf`.
  Discovery order: `HOST_ABI_SOCKET` env var, `HOST_ABI_POINTER_FILE` env var, ancestor pointer file
  in the same data directory (Claude Code convention), sibling directory walk (Codex convention).
  When two host processes share one data directory, each writes its own pointer file and discovery
  chooses the correct host by process ancestry; stopping a host removes its pointer file.

## Invariants

- Each connection binds to one session at connect time.
  The session key is the session id on Claude Code, the thread id on Codex.
  The server refuses a bind that names an unregistered session or a different major, with a reason that names both sides.
  Once bound, all calls on that connection go through the bound session -- a connection cannot switch sessions.

- The server reads the caller's PID from the kernel at connect time: `SO_PEERCRED` on Linux, `LOCAL_PEERPID` on macOS.
  A process that is not a descendant of the host process is refused at bind time.
  On unsupported platforms, `getPeerCredentials` returns undefined and the server refuses all bind attempts with `UNAUTHORIZED_CALLER`.

- Session IDs are identifiers, not secrets.
  On Codex, one app server process serves all threads and can legitimately bind any of them.
  On Claude Code, each plugin MCP server process runs in its own process and receives its session ID via environment variable.
  Caller isolation comes from SO_PEERCRED ancestry, not from session ID secrecy.

- The socket lives in a temporary directory with a random name, so only processes that know the path can connect.
  The pointer file, written at startup, gives other plugin processes the path.
  `discoverSocketPath()` provides a shared discovery contract for sibling processes on both
  Claude Code and Codex: it reads env vars first, then checks the calling plugin's data directory
  and its siblings under the same parent.

- On Codex, where one app server serves many threads, the session key is the thread id.
  Each thread registers independently and gets its own session record.

## Decisions

- The server uses `node:net` with peer credentials (via `bun:ffi`, lazy-loaded) for caller identity.
  The JSON-lines protocol over raw Unix socket provides kernel-verified peer credentials and per-connection session binding.
  Linux uses `SO_PEERCRED`; macOS uses `LOCAL_PEERPID` and `LOCAL_PEERCRED`.
  Both provide full PID ancestry checking.
  No UID-only fallback.
