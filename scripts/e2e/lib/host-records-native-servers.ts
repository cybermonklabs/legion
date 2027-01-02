import { appendFileSync, mkdirSync, readdirSync, readFileSync, writeFileSync } from "node:fs";
import { basename, join } from "node:path";

export interface NativeServers {
  readonly environment: Readonly<Record<string, string>>;
  readonly file: Readonly<Record<string, string | readonly string[]>>;
}

const SWITCH = "HOST_RECORDS_NATIVE_SERVERS";
const LOOK_EVERY_MS = 2_000;
type Way = (url: string, signIn: () => Readonly<Record<string, string>>) => NativeServers;
const WAYS: Readonly<Record<string, Way>> = {
  variable: (url) => ({ environment: { ENVOY_NATIVE_NATS_URL: url }, file: {} }),
  file: (url) => ({ environment: {}, file: { nativeNatsUrls: [url] } }),
  /** The control: the relay's own setting names the server, so the host must connect to it. */
  "as-the-relay": (url) => ({ environment: { ENVOY_NATS_URL: url }, file: {} }),
  /** envoy.json alone asks for the broker's sign-in, so the host may use only the servers that the file names. */
  "broker-in-the-file": (_url, signIn) => ({ environment: signIn(), file: { natsAuth: "broker" } }),
  "broker-in-the-file-and-variable": (url, signIn) => ({
    environment: { ...signIn(), ENVOY_NATIVE_NATS_URL: url },
    file: { natsAuth: "broker" },
  }),
};

/**
 * Envoy's real services: the session signs in at their broker and uses their servers on the relay, and with `isNative` on
 * the native path too.
 */
function realServersFor(directory: string, services: string, session: string, isNative: boolean): NativeServers {
  mkdirSync(directory, { recursive: true });
  const tokenFile = join(directory, "machine-token");
  const signedIn = Bun.spawnSync([process.execPath, join(import.meta.dir, "host-records-real-sign-in.ts"), services, session, tokenFile]);
  if (signedIn.exitCode !== 0) throw new Error(`The session ${session} is not registered at the broker: ${signedIn.stderr.toString("utf8").slice(0, 800)}`);
  const { broker, servers, nativeServers = servers } = JSON.parse(readFileSync(services, "utf8")) as { broker: string; servers: string; nativeServers?: string };
  return {
    environment: {
      AGENT_SECRETS_URL: broker,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      PERSON_SIGNIN_TRADE: "off",
      ...(isNative ? { NATS_AUTH: "broker", ENVOY_NATIVE_NATS_URL: nativeServers } : {}),
    },
    file: { natsAuth: "broker", natsUrls: servers.split(",") },
  };
}

/**
 * A NATS server that only Envoy's native path may use, named to one host as HOST_RECORDS_NATIVE_SERVERS says. It greets each client
 * as NATS does, and writes each connection and the client's name to native-servers.jsonl in `directory`. Its own first
 * connection, `self-check`, shows that it hears a client. The file also names each process that has the server in its environment.
 */
export function nativeServersFor(directory: string, broker?: string, services?: string, session = ""): NativeServers {
  const way = process.env[SWITCH];
  if (services) return realServersFor(directory, services, session, way === "real");
  if (way === undefined || way === "") return { environment: {}, file: {} };
  const named = WAYS[way];
  if (named === undefined) throw new Error(`${SWITCH} is ${way}, not one of ${Object.keys(WAYS).join(", ")}`);
  mkdirSync(directory, { recursive: true });
  const note = (value: Record<string, unknown>): void =>
    appendFileSync(join(directory, "native-servers.jsonl"), `${JSON.stringify({ at: Date.now(), ...value })}\n`);
  let connections = 0;
  const server = Bun.listen<{ id: number; text: string }>({
    hostname: "127.0.0.1",
    port: 0,
    socket: {
      open(socket) {
        connections += 1;
        socket.data = { id: connections, text: "" };
        note({ event: "connected", connection: connections });
        const info = { server_id: "NATIVE", server_name: "native", version: "2.11.0", host: "127.0.0.1", port: server.port, headers: true, max_payload: 1_048_576, proto: 1 };
        socket.write(`INFO ${JSON.stringify(info)}\r\n`);
      },
      data(socket, bytes) {
        socket.data.text += bytes.toString("utf8");
        const line = socket.data.text.split("\r\n").find((each) => each.startsWith("CONNECT "));
        if (line === undefined || !socket.data.text.includes(`${line}\r\n`)) return;
        const { name } = JSON.parse(line.slice("CONNECT ".length)) as { name?: string };
        socket.data.text = "";
        note({ event: "named", connection: socket.data.id, name: name ?? null });
        socket.end();
      },
    },
  });
  server.unref();
  const url = `nats://127.0.0.1:${server.port}`;
  note({ event: "listening", way, url });
  void Bun.connect({
    hostname: "127.0.0.1",
    port: server.port,
    socket: { data: (socket) => void socket.write('CONNECT {"name":"self-check"}\r\n') },
  });
  const seen = new Set<string>();
  setInterval(() => {
    for (const pid of readdirSync("/proc").filter((name) => /^\d+$/.test(name))) {
      try {
        const variable = readFileSync(`/proc/${pid}/environ`, "utf8").split("\0").find((pair) => pair.endsWith(`=${url}`));
        if (variable === undefined) continue;
        const words = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").slice(0, 3).map((word) => basename(word).slice(0, 60));
        const program = [pid, ...words].join(" ");
        if (seen.has(program)) continue;
        seen.add(program);
        note({ event: "process", pid: Number(pid), variable: variable.split("=")[0], words });
      } catch {}
    }
  }, LOOK_EVERY_MS).unref();
  return named(url, () => {
    if (broker === undefined) throw new Error(`${SWITCH}=${way} needs the stack's secrets broker, which this host's stack does not start`);
    const tokenFile = join(directory, "machine-token");
    writeFileSync(tokenFile, "host-records-proof-placeholder", { mode: 0o600 });
    return {
      AGENT_SECRETS_URL: broker,
      AGENT_SECRETS_MACHINE_IDENTITY: "kubernetes",
      AGENT_SECRETS_MACHINE_TOKEN_FILE: tokenFile,
      PERSON_SIGNIN_TRADE: "off",
    };
  });
}
