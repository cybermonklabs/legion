import { appendFileSync, readdirSync, readFileSync, readlinkSync, realpathSync } from "node:fs";
import { basename, dirname } from "node:path";
import { envValue } from "./no-native-ask-common";

const root = envValue("XDG_RUNTIME_DIR");
const prefix = "ws+unix://";
const suffix = ":/";
const socketTrace = process.env.CODEX_PROOF_SOCKET_TRACE;

function recordSocketOwner(output: string, advertised: string) {
  const errors: { path: string; error: string }[] = [];
  const probe = <T>(path: string, read: (path: string) => T) => {
    try {
      return read(path);
    } catch (error) {
      errors.push({ path, error: String(error) });
      return undefined;
    }
  };
  const resolved = probe(advertised, realpathSync);
  const unix = probe("/proc/self/net/unix", (path) => readFileSync(path, "utf8"));
  const listeners = new Map<string, string>();
  for (const line of unix?.split("\n") ?? []) {
    const row = /^\s*\S+\s+\S+\s+\S+\s+00010000\s+0001\s+\S+\s+(\d+) (.+)$/u.exec(line);
    if (row?.[1] && row[2]) listeners.set(`socket:[${row[1]}]`, row[2]);
  }
  const processes = [];
  const descendants = new Set([process.pid]);
  for (const pid of descendants) {
    const proc = `/proc/${pid}`;
    const tasks = probe(`${proc}/task`, (path) => readdirSync(path)) ?? [];
    const children = [];
    for (const task of tasks) {
      const text = probe(`${proc}/task/${task}/children`, (path) => readFileSync(path, "utf8"));
      for (const child of (text ?? "").trim().split(/\s+/u).map(Number)) {
        if (child > 1) {
          descendants.add(child);
          children.push(child);
        }
      }
    }
    const descriptors = probe(`${proc}/fd`, (path) => readdirSync(path)) ?? [];
    const sockets = descriptors.flatMap((fd) => {
      const descriptor = probe(`${proc}/fd/${fd}`, (path) => readlinkSync(path));
      const path = descriptor ? listeners.get(descriptor) : undefined;
      return path ? [{ fd, descriptor, path }] : [];
    });
    const args = probe(`${proc}/cmdline`, (path) => readFileSync(path, "utf8").split("\0"));
    processes.push({
      pid,
      children,
      stat: probe(`${proc}/stat`, (path) => readFileSync(path, "utf8").trim()),
      executable: probe(`${proc}/exe`, readlinkSync),
      listenArgs: args?.filter(
        (arg, index) =>
          index === 0 ||
          arg === "app-server" ||
          arg.startsWith("model_catalog_json=") ||
          arg === "--listen" ||
          args[index - 1] === "--listen"
      ),
      sockets,
    });
  }
  const requested = Array.from(listeners, ([descriptor, path]) => ({ descriptor, path })).filter(
    ({ path }) => path === advertised || path === resolved || path === `${advertised}.tap`
  );
  appendFileSync(
    output,
    `${JSON.stringify({ observedAtMs: Date.now(), launcherPid: process.pid, advertised, resolved, requested, processes, errors })}\n`
  );
}

globalThis.WebSocket = new Proxy(WebSocket, {
  construct(target, args, newTarget) {
    const url: unknown = args[0];
    if (typeof url === "string" && url.startsWith(prefix) && url.endsWith(suffix)) {
      const socket = url.slice(prefix.length, -suffix.length);
      const launch = dirname(socket);
      if (
        dirname(launch) === root &&
        basename(launch).startsWith("dispatch-codex-") &&
        basename(socket) === "sock"
      ) {
        args[0] = `${prefix}${socket}.tap${suffix}`;
        const connection: WebSocket = Reflect.construct(target, args, newTarget);
        if (socketTrace) {
          connection.addEventListener("open", () => recordSocketOwner(socketTrace, socket), {
            once: true,
          });
        }
        return connection;
      }
    }
    return Reflect.construct(target, args, newTarget);
  },
});
