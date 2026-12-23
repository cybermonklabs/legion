import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

export const stopped =
  "the run stopped before its end, by a signal or an exit of its own: its status 0 is no pass";

export function liveDaemonStandIns(
  dir: string,
  driverOutput: readonly string[]
): Record<string, string> {
  const bin = join(dir, "bin");
  mkdirSync(bin, { recursive: true });
  mkdirSync(join(dir, "tmp"), { recursive: true });
  const script = (path: string, body: string) => {
    writeFileSync(path, `#!/usr/bin/env bash\n${body}\n`);
    chmodSync(path, 0o755);
  };
  script(
    join(bin, "go"),
    `if [ "$1" = version ]; then echo "go version go1.25.0 linux/amd64"; exit 0; fi
loopbackhost=''
case " $* " in *" ./internal/testnats/cmd/loopbackhost "*) loopbackhost=1 ;; esac
out=''
while [ $# -gt 0 ]; do
  [ "$1" != -o ] || out=$2
  shift
done
if [ -n "$loopbackhost" ]; then
  printf '%s\\n' '#!/usr/bin/env bash' 'case "$*" in *-release*) ;; *) echo 127.0.0.1 ;; esac' >"$out"
  chmod +x "$out"
  exit 0
fi
cp "$LIVE_DAEMON_STAND_IN_DIR/driver" "$out"`
  );
  script(join(bin, "python3"), "echo 127.0.0.1");
  script(
    join(bin, "jj"),
    `[ "$1" = --version ] || { echo "the fixture's jj answers --version alone" >&2; exit 1; }
echo "jj 0.38.0"`
  );
  script(
    join(dir, "nats-server"),
    `if [ "\${1:-}" = --version ]; then echo "nats-server: v2.15.1"; exit 0; fi
echo "[1] Listening for client connections on 127.0.0.1:4222"
echo "[1] Server is ready"
exec sleep 60`
  );
  script(join(dir, "driver"), `cat "$LIVE_DAEMON_STAND_IN_DIR/driver-output"`);
  writeFileSync(join(dir, "driver-output"), driverOutput.map((line) => `${line}\n`).join(""));
  return {
    ...(process.env as Record<string, string>),
    PATH: `${bin}:${process.env.PATH ?? ""}`,
    TMPDIR: join(dir, "tmp"),
    LEGION_TEST_PG_DSN: "postgres://fixture@127.0.0.1:1/fixture?sslmode=disable",
    LEGION_E2E_NATS_BIN: join(dir, "nats-server"),
    LIVE_DAEMON_STAND_IN_DIR: dir,
  };
}
