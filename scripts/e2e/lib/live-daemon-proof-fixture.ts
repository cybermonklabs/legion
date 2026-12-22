import { chmodSync, mkdirSync, writeFileSync } from "node:fs";
import { join } from "node:path";

/**
 * The line lib/run-verdict.sh prints above the FAIL line of a run that ended with status 0 before
 * its end, as a signal or an exit of its own ends it.
 */
export const stopped =
  "the run stopped before its end, by a signal or an exit of its own: its status 0 is no pass";

/**
 * Lays out in DIR the commands lib/live-daemon-proof.sh's run reaches, and returns the environment
 * a fixture proof runs the real lib in, so a test drives the real run, its end mark and its last
 * line on a host with no nats-server, no libpq and no time for a Go build:
 *
 *   - `go` answers `go version`; for the build of internal/testnats/cmd/loopbackhost, which
 *     packages/envoy/scripts/lib/nats-host.sh's claim_nats_host makes, writes to its -o FILE a
 *     loopbackhost that claims 127.0.0.1, the address the stand-in nats-server names, and releases
 *     nothing; and for `go … test -c … -o FILE` writes the stand-in driver to FILE;
 *   - `python3` answers lib/loopback-dsn.py with 127.0.0.1, the host a loopback DSN names;
 *   - `jj` answers `jj --version` with the oldest release the daemon's boot starts with, which
 *     lib/live-daemon-proof.sh's check_jj reads, on a host that has no jj;
 *   - the nats-server LEGION_E2E_NATS_BIN names logs the two lines the `broker` check reads, then
 *     waits to be stopped;
 *   - the driver prints `driverOutput`.
 */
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
