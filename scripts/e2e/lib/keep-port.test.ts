import { describe, expect, test } from "bun:test";
import { mkdirSync } from "node:fs";
import { join } from "node:path";
import { requireHostTools } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

// lib/rig.sh's keep_port and start_kept, driven as a proof drives them, from a work directory
// whose path is long: a unix socket path holds at most 107 bytes, and a keeper's socket under such
// a work directory would be refused (`AF_UNIX path too long`), as a gVisor pod's 54-byte TMPDIR did
// for the two-builds proofs. The keeper must hold its port, a server started on it must serve that
// port, and once the keeper is stopped its socket and the directory made for it must be gone.
const root = join(import.meta.dir, "..", "..", "..");
const scratch = temporaryDirectory("keep-port");

function run(body: string) {
  requireHostTools("bash", "python3");
  // A work directory well past the limit on its own: 120 bytes or more of path.
  const work = join(scratch, `w-${"x".repeat(Math.max(0, 120 - scratch.length))}`);
  mkdirSync(join(work, "logs"), { recursive: true });
  // The trap stops the keeper and the kept server however the body ends, so a failed case leaves no
  // keeper holding its port; the timeout bounds a body that hangs.
  const ran = Bun.spawnSync(
    [
      "bash",
      "-c",
      `set -u
root=${JSON.stringify(root)} work=${JSON.stringify(work)} timeout_hook=
evidence=$work
note() { :; }
fail() { echo "fail: $*" >&2; exit 1; }
. "$root/scripts/e2e/lib/rig.sh"
trap 'stop_pid "\${kept_pid:-}"; stop_pid "\${server_pid:-}"' EXIT
${body}`,
    ],
    {
      env: { PATH: process.env.PATH ?? "/usr/bin:/bin", HOME: scratch, TMPDIR: scratch },
      timeout: 60_000,
    }
  );
  return { code: ran.exitCode, out: ran.stdout.toString(), err: ran.stderr.toString(), work };
}

describe("keep_port under a long work directory", () => {
  test("the keeper holds its port, a kept server serves it, and stopping the keeper removes its socket directory", () => {
    const ran = run(`
keep_port kept port
echo "work ${"$"}{#work} bytes"
echo "port $port"
socket=${"$"}{rig_keeper_socket[kept]}
echo "socket ${"$"}{#socket} bytes"
[ -S "$socket" ] && echo "socket present"
start_kept server kept DISPATCH_LISTEN_FD -- python3 -c '
import os, socket
s = socket.socket(fileno=int(os.environ["DISPATCH_LISTEN_FD"]))
c, _ = s.accept()
c.sendall(b"served\\n")
c.close()'
answer=$(python3 -c 'import socket,sys; c=socket.create_connection(("127.0.0.1", int(sys.argv[1])), 5); print(c.recv(64).decode().strip())' "$port")
echo "answer $answer"
wait "$server_pid" 2>/dev/null || true
stop_pid "$kept_pid"
for _ in $(seq 1 50); do [ -e "$(dirname "$socket")" ] || break; sleep 0.1; done
[ -e "$(dirname "$socket")" ] && echo "socket directory left" || echo "socket directory gone"
`);
    expect(ran.err).not.toContain("AF_UNIX path too long");
    expect(ran.code).toBe(0);
    expect(Number(/work (\d+) bytes/.exec(ran.out)?.[1])).toBeGreaterThan(107);
    expect(Number(/socket (\d+) bytes/.exec(ran.out)?.[1])).toBeLessThanOrEqual(107);
    expect(ran.out).toContain("socket present");
    expect(ran.out).toMatch(/port [1-9][0-9]*/);
    expect(ran.out).toContain("answer served");
    expect(ran.out).toContain("socket directory gone");
  });
});
