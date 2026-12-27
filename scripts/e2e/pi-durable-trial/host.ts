import { type ChildProcess, spawn } from "node:child_process";
import { createHash } from "node:crypto";
import { mkdirSync, openSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { type AddressInfo, connect, createServer, type Socket } from "node:net";
import { hostname } from "node:os";
import { dirname, join, normalize } from "node:path";
import { setTimeout } from "node:timers/promises";
import { appendLine, argument, type Json, serveJson } from "./server.ts";

interface Program {
  readonly child: ChildProcess;
  readonly exited: Promise<void>;
}

interface Link {
  port: number;
  readonly near: Set<Socket>;
  readonly far: Set<Socket>;
  readonly stopped: Set<Set<Socket>>;
  dropsReplies: boolean;
}

const directory = argument("dir");
const log = join(directory, "host.jsonl");
const programs = new Map<string, Program>();
const links = new Map<string, Link>();

mkdirSync(directory, { recursive: true, mode: 0o700 });

function start(name: string, input: Json): Program {
  const argv = input["argv"] as string[];
  const given = input["env"] as Record<string, string>;
  const cwd = join(directory, name);
  mkdirSync(cwd, { recursive: true });
  rmSync(join(cwd, "port"), { force: true });
  const output = openSync(join(cwd, "output.log"), "a");
  const child = spawn(argv[0] as string, argv.slice(1), {
    cwd,
    detached: true,
    env: { PATH: process.env["PATH"], HOME: cwd, LANG: "C.UTF-8", ...given },
    stdio: ["ignore", output, output],
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  child.once("error", (error) => {
    appendLine(log, { event: "start failed", name, error: String(error) });
    resolve();
  });
  child.once("exit", (code, signal) => {
    appendLine(log, { event: "exited", name, pid: child.pid, code, signal });
    resolve();
  });
  appendLine(log, { event: "started", name, pid: child.pid, machine: hostname(), argv });
  return { child, exited: promise };
}

function runs(program: Program | undefined): program is Program {
  const child = program?.child;
  return child?.pid !== undefined && child.exitCode === null && child.signalCode === null;
}

function family(root: number): number[] {
  const parents = new Map<number, number>();
  for (const entry of readdirSync("/proc")) {
    if (!/^\d+$/.test(entry)) continue;
    try {
      const stat = readFileSync(`/proc/${entry}/stat`, "utf8");
      const [state, parent] = stat.slice(stat.lastIndexOf(")") + 2).split(" ");
      if (state !== "Z") parents.set(Number(entry), Number(parent));
    } catch {}
  }
  const found = [root];
  for (const pid of found) {
    for (const [child, parent] of parents) if (parent === pid) found.push(child);
  }
  return found.filter((pid) => parents.has(pid));
}

async function kill(name: string): Promise<void> {
  const program = programs.get(name);
  if (!runs(program)) return;
  const root = program.child.pid as number;
  const pids = family(root);
  appendLine(log, { event: "killing", name, pid: root, family: pids });
  for (const pid of pids) {
    try {
      process.kill(pid, "SIGKILL");
    } catch {}
  }
  await program.exited;
  while (pids.some((pid) => family(pid).length > 0)) await setTimeout(50);
  appendLine(log, { event: "killed", name, pid: root, family: pids });
}

async function stop(name: string): Promise<void> {
  const program = programs.get(name);
  if (!runs(program)) return;
  appendLine(log, { event: "stopping", name, pid: program.child.pid });
  program.child.kill("SIGTERM");
  await Promise.race([program.exited, setTimeout(60_000)]);
  await kill(name);
}

async function openLink(name: string, host: string, port: number): Promise<Link> {
  const link: Link = {
    port: 0,
    near: new Set(),
    far: new Set(),
    stopped: new Set(),
    dropsReplies: false,
  };
  const pass = (from: Socket, to: Socket, side: Set<Socket>) => {
    side.add(from);
    if (link.stopped.has(side)) from.pause();
    from.on("data", (chunk) => {
      if (link.dropsReplies && side === link.far) {
        appendLine(log, { event: "reply dropped", name, bytes: chunk.length });
        return;
      }
      if (!to.write(chunk)) from.pause();
    });
    to.on("drain", () => {
      if (!link.stopped.has(side)) from.resume();
    });
    from.on("error", () => from.destroy());
    from.once("close", () => {
      side.delete(from);
      if (!link.stopped.has(side)) to.end();
    });
  };
  const server = createServer((near) => {
    const far = connect(port, host);
    pass(near, far, link.near);
    pass(far, near, link.far);
  });
  const { promise, resolve } = Promise.withResolvers<void>();
  server.listen(0, "127.0.0.1", resolve);
  await promise;
  link.port = (server.address() as AddressInfo).port;
  appendLine(log, { event: "link opened", name, port: link.port, target: `${host}:${port}` });
  return link;
}

function status(name: string): Json {
  const program = programs.get(name);
  const child = program?.child;
  return {
    running: runs(program),
    code: child?.exitCode ?? null,
    signal: child?.signalCode ?? null,
  };
}

serveJson(async ({ method, path, body }) => {
  const [root, name, action] = path;
  if (root === "machine") return { status: 200, body: { hostname: hostname(), directory } };
  if (root === "hashes") {
    const hashes = (body["files"] as string[]).map((file) => [
      file,
      createHash("sha256").update(readFileSync(file)).digest("hex"),
    ]);
    return { status: 200, body: Object.fromEntries(hashes) };
  }
  if (root === "files" && method === "GET") {
    const file = normalize(path.slice(1).join("/"));
    if (file.startsWith("..")) return { status: 404, body: { error: "no such file" } };
    try {
      return { status: 200, body: { text: readFileSync(join(directory, file), "utf8") } };
    } catch {
      return { status: 200, body: { text: null } };
    }
  }
  if (root === "inputs" && method === "POST") {
    for (const [path, { text, mode }] of Object.entries(
      body as Record<string, { text: string; mode: number }>
    )) {
      const file = join(directory, "inputs", path);
      mkdirSync(dirname(file), { recursive: true });
      writeFileSync(file, text, { mode });
    }
    return { status: 200, body: {} };
  }
  if (name === undefined) return { status: 404, body: { error: "no such path" } };
  switch (`${method} ${root} ${action ?? ""}`) {
    case "POST programs ": {
      await kill(name);
      const program = start(name, body);
      programs.set(name, program);
      return { status: 201, body: { pid: program.child.pid } };
    }
    case "GET programs ":
      return { status: 200, body: status(name) };
    case "POST programs kill":
      await kill(name);
      return { status: 200, body: status(name) };
    case "POST programs stop":
      await stop(name);
      return { status: 200, body: status(name) };
    case "POST links ": {
      const link = await openLink(name, String(body["host"]), Number(body["port"]));
      links.set(name, link);
      return { status: 201, body: { port: link.port } };
    }
    case "POST links cut": {
      const link = links.get(name);
      if (link === undefined) break;
      if (body["direction"] === "replies") {
        link.dropsReplies = true;
      } else {
        for (const side of [link.near, link.far]) {
          link.stopped.add(side);
          for (const socket of side) socket.pause();
        }
      }
      appendLine(log, {
        event: "link cut",
        name,
        direction: body["direction"],
        connections: link.near.size,
      });
      return { status: 200, body: {} };
    }
  }
  return { status: 404, body: { error: "no such path" } };
});

process.once("SIGTERM", () => {
  void Promise.all([...programs.keys()].map(kill)).then(() => process.exit(0));
});
