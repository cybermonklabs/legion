import { afterEach, beforeAll, expect } from "bun:test";
import { readFileSync } from "node:fs";
import net, { type AddressInfo } from "node:net";
import { join } from "node:path";
import tls from "node:tls";
import { hostGate } from "@legion/test-fixtures/host-tools";
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories";

const probe = join(import.meta.dir, "h2-settings.ts");
const scratch = temporaryDirectory("h2-settings");
const certFile = join(scratch, "cert.pem");
const keyFile = join(scratch, "key.pem");
const closers: (() => void)[] = [];
let tlsFiles: { readonly cert: Buffer; readonly key: Buffer };

const host = hostGate({ programs: ["openssl"] });

beforeAll(() => {
  if (host.missing) return;
  const made = Bun.spawnSync([
    "openssl",
    "req",
    "-x509",
    "-newkey",
    "ec",
    "-pkeyopt",
    "ec_paramgen_curve:prime256v1",
    "-nodes",
    "-keyout",
    keyFile,
    "-out",
    certFile,
    "-days",
    "1",
    "-subj",
    "/CN=localhost",
    "-addext",
    "subjectAltName=DNS:localhost,IP:127.0.0.1",
  ]);
  if (made.exitCode !== 0) throw new Error(`openssl: ${made.stderr.toString()}`);
  tlsFiles = { cert: readFileSync(certFile), key: readFileSync(keyFile) };
}, 200_000);

afterEach(() => {
  for (const close of closers.splice(0)) close();
}, 200_000);

async function listen(server: net.Server): Promise<number> {
  const listening = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", () => listening.resolve());
  await listening.promise;
  closers.push(() => server.close());
  return (server.address() as AddressInfo).port;
}

async function run(args: readonly string[]) {
  const child = Bun.spawn([process.execPath, probe, ...args], {
    env: { PATH: process.env.PATH ?? "", HOME: scratch, NODE_EXTRA_CA_CERTS: certFile },
    stderr: "pipe",
    stdout: "pipe",
  });
  const [code, stdout, stderr] = await Promise.all([
    child.exited,
    new Response(child.stdout).text(),
    new Response(child.stderr).text(),
  ]);
  return { code, stderr, stdout };
}

// The handshake and the server's first SETTINGS share one 10 s deadline: a server that chooses h2
// and then sends nothing, and one that accepts the connection and never answers the handshake, are
// no answer. Both run at once, so the row waits the deadline once. The probes go to 127.0.0.1, where
// the servers listen: `localhost` can also name ::1, where another process may hold the same port
// and take the probe's connection.
host.test(
  "a server that sends no SETTINGS within 10 s is no answer, exit 2",
  async () => {
    const handshake = Promise.withResolvers<string | false>();
    const silentH2 = tls.createServer({ ...tlsFiles, ALPNProtocols: ["h2"] });
    // Holds the connection and writes nothing on it: no SETTINGS, no close.
    silentH2.on("secureConnection", (socket) => handshake.resolve(socket.alpnProtocol ?? false));
    const silentTcp = net.createServer();
    const ports = [await listen(silentH2), await listen(silentTcp)];

    const runs = await Promise.all(
      ports.map(async (port) => {
        const started = Date.now();
        const result = await run([`https://127.0.0.1:${port}`]);
        return { ...result, ms: Date.now() - started, port };
      })
    );
    for (const result of runs) {
      expect(result.code).toBe(2);
      expect(result.stdout).toBe("");
      expect(result.stderr).toBe(
        `h2-settings: https://127.0.0.1:${result.port} sent no SETTINGS within 10s\n`
      );
      expect(result.ms).toBeGreaterThanOrEqual(10_000);
      expect(result.ms).toBeLessThan(15_000);
    }
    // The probe offered h2 and the silent server chose it, so its wait was for the SETTINGS alone.
    // The server's record is an event of this process, so the row waits for it with a bound of its
    // own rather than reading it at the moment the probes exit.
    let bound: ReturnType<typeof setTimeout> | undefined;
    const chosen = await Promise.race([
      handshake.promise,
      new Promise<"no handshake">((resolve) => {
        bound = setTimeout(() => resolve("no handshake"), 5_000);
      }),
    ]);
    clearTimeout(bound);
    expect(chosen).toBe("h2");
  },
  20_000
);
