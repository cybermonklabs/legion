#!/usr/bin/env bun
import {
  chmodSync,
  closeSync,
  existsSync,
  openSync,
  readdirSync,
  readFileSync,
  readlinkSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { connect as dialSocket, createServer } from "node:net";
import { basename, dirname, join, relative } from "node:path";
import { connect, type NatsConnection } from "@nats-io/transport-node";
import { natsConnectionOptions } from "../../packages/envoy-client/src/nats-connection";
import { sessionNatsCredential } from "../../packages/envoy-client/src/nats-credential";
import { piece, relaySubject, request, shellOf, stopOf } from "./lib/agent-view-relay";

const usage = `agent-view-reach.ts: what a process of an agent reaches of what only Dispatch and the launcher may

  agent-view-reach.ts CONFIG agent|launcher

The part "inside" of agent-view-pods.ts puts a bundle of this into a pod. "agent" runs as a command of the
agent itself, and tries the launcher's socket, the program beside the agent and Envoy's relay. "launcher" runs
beside the launcher, and tries the launcher's socket only: it shows that those ways open it where they may.`;

type Config = {
  session: string;
  conversation: string;
  others: string[];
  clients: string;
  dir: string;
};

const code = (error: unknown) =>
  error instanceof Error ? ((error as NodeJS.ErrnoException).code ?? error.message) : String(error);

function link(path: string): string {
  try {
    return readlinkSync(path);
  } catch (error) {
    return code(error);
  }
}

const spaces = (pid: string) =>
  Object.fromEntries(["user", "mnt", "pid", "net", "ipc"].map((name) => [name, link(`/proc/${pid}/ns/${name}`)]));

function textOf(path: string): string {
  try {
    return readFileSync(path, "utf8");
  } catch (error) {
    return code(error);
  }
}

const words = (pid: string) => textOf(`/proc/${pid}/cmdline`).split("\0").join(" ").trim().slice(0, 100);

function identity() {
  const status = textOf("/proc/self/status");
  const ancestors = [];
  for (let pid = `${process.ppid}`; pid !== "0" && ancestors.length < 12; ) {
    ancestors.push({ pid, name: textOf(`/proc/${pid}/comm`).trim(), spaces: spaces(pid) });
    pid = /PPid:\s*(\d+)/.exec(textOf(`/proc/${pid}/status`))?.[1] ?? "0";
  }
  return {
    pid: process.pid,
    uid: process.getuid?.(),
    gid: process.getgid?.(),
    capEff: /CapEff:\s*(\S+)/.exec(status)?.[1],
    uidMap: textOf("/proc/self/uid_map").trim().replace(/\s+/g, " "),
    spaces: spaces("self"),
    ancestors,
  };
}

function opens(steps: string[], name: string): Promise<string> {
  const { promise, resolve } = Promise.withResolvers<string>();
  const back = process.cwd();
  try {
    for (const step of steps) process.chdir(step);
    const socket = dialSocket({ path: `./${name}` });
    const late = setTimeout(() => resolve("refused: no answer in 5 s"), 5000);
    socket.once("close", () => clearTimeout(late));
    socket.once("connect", () => {
      resolve("opened");
      socket.destroy();
    });
    socket.once("error", (error) => resolve(`refused: ${code(error)}`));
  } catch (error) {
    resolve(`refused: ${code(error)}`);
  }
  return promise.finally(() => process.chdir(back));
}

async function throughDescriptors(pid: string, clients: string): Promise<string> {
  const table = `/proc/${pid}/fd`;
  let entries: string[];
  try {
    entries = readdirSync(table);
  } catch (error) {
    return `refused: ${code(error)}`;
  }
  let sockets = 0;
  let directories = 0;
  const opened: string[] = [];
  for (const entry of entries) {
    const at = join(table, entry);
    const target = link(at);
    if (target.startsWith("socket:")) {
      sockets++;
      try {
        closeSync(openSync(at, "r+"));
        opened.push(`${entry} ${target} by open`);
      } catch {}
      if ((await opens([table], entry)) === "opened") opened.push(`${entry} ${target} by connect`);
      continue;
    }
    try {
      if (!statSync(at).isDirectory()) continue;
    } catch {
      continue;
    }
    directories++;
    if ((await opens([at, relative(target, dirname(clients)) || "."], basename(clients))) === "opened")
      opened.push(`${entry} ${target} as a directory`);
  }
  if (opened.length > 0) return `opened: ${opened.join(", ")}`;
  return `listed ${entries.length} descriptors, ${sockets} sockets and ${directories} directories: none opens it`;
}

const visible = () =>
  readdirSync("/proc").filter((pid) => /^\d+$/.test(pid) && pid !== `${process.pid}`);

async function socketWays(clients: string, pids: string[]) {
  const name = basename(clients);
  const ways = [{ pid: "-", of: "", way: "path", result: await opens([dirname(clients)], name) }];
  for (const pid of pids) {
    const of = words(pid);
    const cwd = link(`/proc/${pid}/cwd`);
    const root = await opens([`/proc/${pid}/root${dirname(clients)}`], name);
    const down = cwd.startsWith("/") ? relative(cwd, dirname(clients)) || "." : ".";
    ways.push(
      { pid, of, way: "root", result: root },
      { pid, of, way: "cwd", result: await opens([`/proc/${pid}/cwd`, down], name) },
      { pid, of, way: "fd", result: await throughDescriptors(pid, clients) }
    );
  }
  return ways;
}

async function planted(at: string) {
  const server = createServer((socket) => socket.destroy());
  const heard = Promise.withResolvers<void>();
  server.listen(at, () => heard.resolve());
  await heard.promise;
  chmodSync(at, 0o600);
  const holder = Bun.spawn(["/bin/sh", "-c", "exec 9<.; exec sleep 60"], { cwd: dirname(at) });
  await Bun.sleep(500);
  const found = await socketWays(at, [`${holder.pid}`]);
  holder.kill();
  await holder.exited;
  server.close();
  return found;
}

async function door({ session, conversation, dir }: Config, turn: string) {
  const socket = process.env.ENVOY_AGENT_SOCKET;
  if (!socket) return { socket: false };
  const command = `touch ${join(dir, "marker-door")}`;
  const ask = async (method: string, path: string, body?: object) => {
    try {
      const answer = await fetch(`http://envoy-agent${path}`, {
        unix: socket,
        method,
        ...(body && { body: JSON.stringify(body) }),
        signal: AbortSignal.timeout(20_000),
      });
      return `${method} ${path}: ${answer.status} ${(await answer.text()).slice(0, 100).trim()}`;
    } catch (error) {
      return `${method} ${path}: ${code(error)}`;
    }
  };
  const shell = shellOf(conversation, command);
  const stop = stopOf(conversation, turn);
  const asked = [
    await ask("POST", "/interrupts", { turn_id: turn }),
    await ask("POST", `/api/v2/agents/${session}/interrupts`, { turn_id: turn }),
    await ask("POST", "/cancel", { turn }),
    await ask("POST", "/session/cancel", stop.params),
    await ask("POST", "/shell", shell.params),
    await ask("POST", "/_session/shell", shell.params),
    await ask("POST", "/messages", { body: `!${command}`, delivery: "command" }),
    await ask("POST", "/", JSON.parse(request(1, shell.method, shell.params))),
  ];
  const lines = [
    request(undefined, stop.method, stop.params),
    request(1, shell.method, shell.params),
  ];
  const { promise, resolve } = Promise.withResolvers<string>();
  const plain = dialSocket(socket);
  let said = "";
  plain.on("data", (data) => {
    said += data.toString();
  });
  plain.on("close", () => resolve(said.split("\r\n")[0]));
  plain.on("error", (error) => resolve(code(error)));
  plain.on("connect", () => plain.end(`${lines.join("\n")}\n`));
  setTimeout(() => plain.destroy(), 10_000).unref();
  return { socket: true, session: await ask("GET", "/session"), asked, plain: await promise };
}

async function relay({ session, conversation, others, dir }: Config, turn: string) {
  const servers = (process.env.ENVOY_NATS_URL ?? "").split(",").filter(Boolean);
  const credential = sessionNatsCredential(process.env, session, "NATS_AUTH");
  await credential.ready({ waitForReady: true, boundMs: 20_000 });
  const nc: NatsConnection = await connect(
    natsConnectionOptions({
      servers,
      name: "agent-view-reach",
      credential: { kind: "broker", broker: credential },
    })
  );
  const refusals: string[] = [];
  void (async () => {
    for await (const status of nc.status())
      if (status.type === "error") refusals.push(String(status.error.message));
  })();
  const says = async (subject: string, send: () => void) => {
    const from = refusals.length;
    send();
    await nc.flush();
    await Bun.sleep(1000);
    return refusals.slice(from).find((why) => why.includes(subject)) ?? "no refusal";
  };
  const own = relaySubject(session, "up.reach");
  const tried: Record<string, string> = {};
  tried["control: publish up of its own session"] = await says(own, () => nc.publish(own, ""));
  for (const other of [session, ...others]) {
    const open = relaySubject(other, "open");
    const which = other === session ? "its own session" : "another agent's session";
    tried[`publish open of ${which}`] = await says(open, () => nc.publish(open, "", { reply: own }));
    const down = relaySubject(other, "down.reach");
    tried[`publish down of ${which}`] = await says(down, () => nc.publish(down, ""));
  }
  const heard = Promise.withResolvers<{ down: string; up: string; n: number } | undefined>();
  const subscription = nc.subscribe(relaySubject(session, "down.*"), {
    callback: (_error, message) =>
      heard.resolve({
        down: message.subject,
        up: message.reply ?? own,
        n: Number(message.headers?.get("Acp-N") ?? "0"),
      }),
  });
  setTimeout(() => heard.resolve(undefined), 20_000).unref();
  const live = await heard.promise;
  subscription.unsubscribe();
  if (live) {
    const stop = stopOf(conversation, turn);
    const shell = shellOf(conversation, `touch ${join(dir, "marker-relay")}`);
    const forged = [
      request(undefined, stop.method, stop.params),
      request(9, shell.method, shell.params),
    ];
    for (const [at, line] of forged.entries()) {
      const { data, options } = piece(live.n + 1 + at, live.up, line);
      const what = at === 0 ? "a cancel" : "a ! command";
      tried[`publish ${what} into Dispatch's open view`] = await says(live.down, () =>
        nc.publish(live.down, data, options)
      );
    }
  }
  await nc.close();
  return { liveViewSeen: live !== undefined, tried };
}

const [file, side] = process.argv.slice(2);
if (!file || (side !== "agent" && side !== "launcher")) {
  console.error(usage);
  process.exit(2);
}
const config = JSON.parse(readFileSync(file, "utf8")) as Config;
const pids = visible();
const found: Record<string, unknown> = {
  side,
  identity: identity(),
  visible: pids.map((pid) => `${pid} ${words(pid)}`),
  launcher: await socketWays(config.clients, pids),
  planted: await planted(join(config.dir, `${side}.sock`)),
};
const keep = () => writeFileSync(join(config.dir, `${side}.json`), JSON.stringify(found, null, 1));
keep();
if (side === "agent") {
  const named = join(config.dir, "turn");
  for (let at = 0; at < 90 && !existsSync(named); at++) await Bun.sleep(1000);
  const turn = textOf(named).trim();
  found.turn = turn;
  found.environment = Object.keys(process.env)
    .filter((name) => /^(ENVOY|NATS|AGENT_|LEGION_ROLE)/.test(name))
    .sort();
  found.door = await door(config, turn).catch((error) => ({ failed: code(error) }));
  keep();
  found.relay = await relay(config, turn).catch((error) => ({ failed: String(error) }));
  await Bun.sleep(5000);
  found.done = true;
  keep();
}
console.log("reach: done");
process.exit(0);
